// Package directory is mk-mail's map from addresses to mailboxes until the control plane's lookup takes its
// place (docs/MAILSERVER.md, section 1; work item #417). It is read from one JSON file, the mailbox file:
//
//	{
//	  "version": 1,
//	  "postmaster": "one@example.com",
//	  "default_quota": {"bytes": 1073741824, "messages": 100000},
//	  "mailboxes": [
//	    {"address": "one@example.com", "tenant": "<uuid>", "mailbox": "<uuid>", "password_hash": "$pbkdf2-sha256$...",
//	     "quota": {"bytes": 5368709120}},
//	    {"address": "team@example.com", "tenant": "<uuid>", "mailbox": "<uuid>", "shared": true,
//	     "members": ["one@example.com"]}
//	  ]
//	}
//
// An entry with "shared" is a shared mailbox (M8.2, package acl): it receives mail like any other but has no
// password and never logs in; each of its members, another entry of the same tenant that is not shared, reaches
// its folders with every right but changing them. A shared entry has no password_hash, every other entry must.
//
// A quota (bytes and messages, either optional, zero for no limit) is the mailbox's own, else default_quota,
// else none. The tenant's total cap of docs/MAILSERVER.md section 2 comes with the control plane (#416).
//
// The file holds password hashes, never passwords: a value that is not a hash in a known form (package
// passhash) makes the whole file refused. `mk-admin hash-password` makes a hash from a password read on
// standard input. The file must not be writable by group or others.
//
// It is the SMTP server's Recipients (a mailbox's address is accepted, another address in one of the file's
// domains gets 550 5.1.1, any other domain is not local), the delivery's map from a spool recipient to a store
// mailbox, and the login check the IMAP and submission slices will use.
package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Limits of the mailbox file.
const (
	MaxFileBytes = 1 << 20
	MaxMailboxes = 10_000
	maxAddress   = 254
	maxLocal     = 64
	maxDomain    = 253
	maxLabel     = 63
	// MaxMembers is the most members a shared mailbox lists.
	MaxMembers = 1000
)

// Version is the mailbox file's format version.
const Version = 1

type fileEntry struct {
	Address      string     `json:"address"`
	Tenant       string     `json:"tenant"`
	Mailbox      string     `json:"mailbox"`
	PasswordHash string     `json:"password_hash"`
	Quota        *fileQuota `json:"quota,omitempty"`
	Shared       bool       `json:"shared,omitempty"`
	Members      []string   `json:"members,omitempty"`
}

// fileQuota is a mailbox's quota; a missing or zero field has no limit.
type fileQuota struct {
	Bytes    int64 `json:"bytes"`
	Messages int   `json:"messages"`
}

// Ceilings of a quota in the file.
const (
	maxQuotaBytes    = 1 << 40
	maxQuotaMessages = 10_000_000
)

func (q *fileQuota) check() error {
	if q != nil && (q.Bytes < 0 || q.Bytes > maxQuotaBytes || q.Messages < 0 || q.Messages > maxQuotaMessages) {
		return errors.New("a quota is negative or above its ceiling (1 TiB, 10,000,000 messages)")
	}
	return nil
}

type fileFormat struct {
	Version    int    `json:"version"`
	Postmaster string `json:"postmaster"`
	// DefaultQuota is every mailbox's quota unless the mailbox names its own.
	DefaultQuota *fileQuota  `json:"default_quota,omitempty"`
	Mailboxes    []fileEntry `json:"mailboxes"`
}

type account struct {
	mailbox store.Mailbox
	hash    string
	shared  bool
}

// Directory is a loaded mailbox file. It does not change after loading and is safe for concurrent use.
type Directory struct {
	accounts   map[string]account
	domains    map[string]bool
	postmaster string
	quotas     map[store.Mailbox]store.Quota
	// byMailbox maps a mailbox back to its address; members are each shared mailbox's members, sorted
	byMailbox map[store.Mailbox]string
	members   map[store.Mailbox][]string
	// dummy is verified against when an address is unknown, so a login takes as long either way. It is made on
	// first use.
	dummyOnce sync.Once
	dummy     string
}

// Load reads and checks the mailbox file at path.
func Load(path string) (*Directory, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("mailbox file: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("mailbox file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("mailbox file: not a regular file")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("mailbox file: writable by group or others")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("mailbox file: %w", err)
	}
	return Parse(data)
}

// Parse checks a mailbox file's contents. Errors name the entry, never a hash.
func Parse(data []byte) (*Directory, error) {
	if len(data) > MaxFileBytes {
		return nil, errors.New("mailbox file: larger than 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var ff fileFormat
	if err := dec.Decode(&ff); err != nil {
		return nil, fmt.Errorf("mailbox file: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("mailbox file: data after the object")
	}
	if ff.Version != Version {
		return nil, fmt.Errorf("mailbox file: version %d, want %d", ff.Version, Version)
	}
	if len(ff.Mailboxes) > MaxMailboxes {
		return nil, fmt.Errorf("mailbox file: more than %d mailboxes", MaxMailboxes)
	}
	if err := ff.DefaultQuota.check(); err != nil {
		return nil, fmt.Errorf("mailbox file: default_quota: %v", err)
	}
	d := &Directory{accounts: map[string]account{}, domains: map[string]bool{}, quotas: map[store.Mailbox]store.Quota{},
		byMailbox: map[store.Mailbox]string{}, members: map[store.Mailbox][]string{}}
	ids := map[string]bool{}
	for i, e := range ff.Mailboxes {
		_, domain, ok := splitAddress(e.Address)
		if err := e.Quota.check(); err != nil {
			return nil, fmt.Errorf("mailbox file: entry %d: %v", i+1, err)
		}
		switch {
		case !ok:
			return nil, fmt.Errorf("mailbox file: entry %d: the address is not lower-case local@domain", i+1)
		case d.accounts[e.Address] != (account{}):
			return nil, fmt.Errorf("mailbox file: entry %d: %s is listed twice", i+1, e.Address)
		case !store.ValidStoreID(e.Tenant) || !store.ValidStoreID(e.Mailbox):
			return nil, fmt.Errorf("mailbox file: entry %d: tenant and mailbox must be lower-case UUIDs", i+1)
		case ids[e.Mailbox]:
			return nil, fmt.Errorf("mailbox file: entry %d: the mailbox id is listed twice", i+1)
		case e.Shared && e.PasswordHash != "":
			return nil, fmt.Errorf("mailbox file: entry %d: a shared mailbox has no password_hash; its members log in as themselves", i+1)
		case !e.Shared && len(e.Members) > 0:
			return nil, fmt.Errorf("mailbox file: entry %d: only a shared mailbox has members", i+1)
		case len(e.Members) > MaxMembers:
			return nil, fmt.Errorf("mailbox file: entry %d: more than %d members", i+1, MaxMembers)
		case !e.Shared && passhash.Check(e.PasswordHash) != nil:
			return nil, fmt.Errorf("mailbox file: entry %d: password_hash is not a password hash (make one with mk-admin hash-password)", i+1)
		}
		ids[e.Mailbox] = true
		mb := store.Mailbox{Tenant: e.Tenant, ID: e.Mailbox}
		d.accounts[e.Address] = account{mailbox: mb, hash: e.PasswordHash, shared: e.Shared}
		d.byMailbox[mb] = e.Address
		d.domains[domain] = true
		if q := e.Quota; q != nil || ff.DefaultQuota != nil {
			if q == nil {
				q = ff.DefaultQuota
			}
			d.quotas[mb] = store.Quota{Bytes: q.Bytes, Messages: q.Messages}
		}
	}
	for i, e := range ff.Mailboxes {
		if !e.Shared {
			continue
		}
		mb := d.accounts[e.Address].mailbox
		seen := map[string]bool{}
		for _, m := range e.Members {
			acc, ok := d.accounts[m]
			switch {
			case !ok:
				return nil, fmt.Errorf("mailbox file: entry %d: a member is not one of the mailboxes", i+1)
			case acc.shared || acc.mailbox.Tenant != mb.Tenant:
				return nil, fmt.Errorf("mailbox file: entry %d: a member must be a mailbox of the same tenant that is not shared", i+1)
			case seen[m]:
				return nil, fmt.Errorf("mailbox file: entry %d: a member is listed twice", i+1)
			}
			seen[m] = true
		}
		members := slices.Clone(e.Members)
		slices.Sort(members)
		d.members[mb] = members
	}
	if ff.Postmaster != "" {
		if _, ok := d.accounts[ff.Postmaster]; !ok {
			return nil, errors.New("mailbox file: postmaster is not one of the mailboxes")
		}
		d.postmaster = ff.Postmaster
	}
	return d, nil
}

// splitAddress checks a stored address: a dot-atom local part of at most 64 characters and a domain name, both
// lower case.
func splitAddress(a string) (local, domain string, ok bool) {
	if len(a) > maxAddress {
		return "", "", false
	}
	local, domain, ok = strings.Cut(a, "@")
	if !ok || !validLocal(local) || !ValidDomain(domain) {
		return "", "", false
	}
	return local, domain, true
}

func validLocal(s string) bool {
	if s == "" || len(s) > maxLocal || s[0] == '.' || s[len(s)-1] == '.' || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte(".!#$&'*+-/=?^_`{|}~", c) >= 0 {
			continue
		}
		return false
	}
	return true
}

// ValidDomain reports whether s is a lower-case domain name of at least two labels: letters, digits and
// hyphens, no label longer than 63 or starting or ending with a hyphen.
func ValidDomain(s string) bool {
	if len(s) > maxDomain || !strings.Contains(s, ".") {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > maxLabel || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			if c := l[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// Domains returns the domains of the file's mailboxes.
func (d *Directory) Domains() []string {
	out := make([]string, 0, len(d.domains))
	for n := range d.domains {
		out = append(out, n)
	}
	return out
}

// Quota is a mailbox's quota (store.QuotaSource): its own, else the file's default, else none.
func (d *Directory) Quota(mb store.Mailbox) store.Quota { return d.quotas[mb] }

// Len is the number of mailboxes.
func (d *Directory) Len() int { return len(d.accounts) }

// key is the address an SMTP recipient is looked up by: the local part lower-cased (the stored addresses are
// lower case), "postmaster" in any case going to the postmaster.
func (d *Directory) key(local, domain string) (string, bool) {
	local = strings.ToLower(local)
	if domain == "" {
		if local == "postmaster" && d.postmaster != "" {
			return d.postmaster, true
		}
		return "", false
	}
	a := local + "@" + domain
	if _, ok := d.accounts[a]; ok {
		return a, true
	}
	if local == "postmaster" && d.domains[domain] && d.postmaster != "" {
		return d.postmaster, true
	}
	return "", false
}

// Lookup is the SMTP server's recipient check.
func (d *Directory) Lookup(_ context.Context, rcpt smtpd.Path) smtpd.RecipientVerdict {
	switch {
	case rcpt.Postmaster:
		if d.postmaster == "" {
			// RFC 5321 wants postmaster accepted; with nowhere to put it, the sender is asked to retry
			return smtpd.RecipientTempFail
		}
		return smtpd.RecipientAccept
	case rcpt.Literal || !d.domains[rcpt.Domain]:
		return smtpd.RecipientNotLocal
	}
	if _, ok := d.key(rcpt.Local, rcpt.Domain); ok {
		return smtpd.RecipientAccept
	}
	return smtpd.RecipientUnknown
}

// Resolve maps a recipient as the spool records it (local@domain, or the bare local part of <Postmaster>) to
// its mailbox.
func (d *Directory) Resolve(recipient string) (store.Mailbox, bool) {
	local, domain, _ := strings.Cut(recipient, "@")
	if !strings.Contains(recipient, "@") && !strings.EqualFold(recipient, "postmaster") {
		return store.Mailbox{}, false
	}
	a, ok := d.key(local, strings.ToLower(domain))
	if !ok {
		return store.Mailbox{}, false
	}
	return d.accounts[a].mailbox, true
}

// OwnAddresses are the addresses of the mailbox the recipient delivers into (#2509): its one address, as the file knows
// no aliases. ok is false for a recipient without a mailbox.
func (d *Directory) OwnAddresses(recipient string) (own []string, ok bool) {
	mb, ok := d.Resolve(recipient)
	if !ok {
		return nil, false
	}
	return []string{d.byMailbox[mb]}, true
}

// Authenticate checks a login: the address (any case) and its password. An unknown address costs the same
// hash as a known one, so the answer's timing does not tell which addresses exist.
func (d *Directory) Authenticate(address, password string) (store.Mailbox, bool) {
	acc, ok := d.accounts[strings.ToLower(address)]
	ok = ok && !acc.shared // a shared mailbox never logs in, and answers as an unknown address does
	hash := acc.hash
	if !ok {
		d.dummyOnce.Do(func() { d.dummy, _ = passhash.Default.Hash("mailkern-no-such-account") })
		hash = d.dummy
	}
	match, err := passhash.Verify(password, hash)
	if !ok || err != nil || !match {
		return store.Mailbox{}, false
	}
	return acc.mailbox, true
}

// Principal finds a mailbox by its lower-case address, for sharing (acl.Directory).
func (d *Directory) Principal(address string) (acl.Principal, bool) {
	acc, ok := d.accounts[address]
	if !ok {
		return acl.Principal{}, false
	}
	return d.principal(address, acc), true
}

// PrincipalIn is Principal among one tenant's mailboxes (acl.Directory).
func (d *Directory) PrincipalIn(tenant, address string) (acl.Principal, bool) {
	p, ok := d.Principal(address)
	if !ok || p.Mailbox.Tenant != tenant {
		return acl.Principal{}, false
	}
	return p, true
}

// PrincipalOf finds a mailbox by where it is stored (acl.Directory).
func (d *Directory) PrincipalOf(mb store.Mailbox) (acl.Principal, bool) {
	a, ok := d.byMailbox[mb]
	if !ok {
		return acl.Principal{}, false
	}
	return d.principal(a, d.accounts[a]), true
}

// Principals are a tenant's mailboxes, by address (acl.Directory).
func (d *Directory) Principals(tenant string) []acl.Principal {
	var out []acl.Principal
	for a, acc := range d.accounts {
		if acc.mailbox.Tenant == tenant {
			out = append(out, d.principal(a, acc))
		}
	}
	slices.SortFunc(out, func(x, y acl.Principal) int { return strings.Compare(x.Address, y.Address) })
	return out
}

func (d *Directory) principal(address string, acc account) acl.Principal {
	return acl.Principal{Address: address, Mailbox: acc.mailbox, Shared: acc.shared, Members: slices.Clone(d.members[acc.mailbox])}
}
