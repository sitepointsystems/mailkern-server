// Package controlplane is mk-mail's client of the PHP control plane's internal API, /internal/v1
// (docs/MAILSERVER.md, section 1; the contract is openapi/internal.yaml at the repository's root).
//
// It asks four things: whether a login is right (Auth), whether an address is a mailbox here (Recipient),
// whether a domain receives mail here (Domain), and a domain's DKIM signing keys (DKIMKeys, dkim.go); and it hands
// submitted messages for other domains to the sending path (Outbound, outbound.go). Every call carries the service
// token as a bearer token, never follows a redirect, never goes through a proxy, has a time budget, and reads at
// most 64 KiB of answer. An answer
// is checked field by field before it is used: store ids in their form, a quota within its ceilings, known
// protocols, and the address it is about.
//
// Answers are cached in memory only, for the times section 1 gives, so a control plane that is down for a while
// does not stop mail:
//
//   - a login that was right: 5 minutes, and up to 60 minutes while the control plane does not answer. The cache key
//     is an HMAC of the username, the password and the protocol under a key made at start and never stored, so the
//     password itself is never kept. An API key's login on submission (M2.8) is never cached;
//   - a recipient: 60 seconds; an unknown or non-local address 30 seconds; a known one up to 60 minutes while the
//     control plane does not answer;
//   - a domain: 5 minutes, a non-local one 30 seconds, a known one up to 60 minutes while the control plane does
//     not answer.
//
// A wrong login is never cached, and it drops a cached right one for the same key. Each cache holds at most
// MaxEntries answers.
//
// The change feed that drops entries at once (a password changed, a mailbox deleted) is a later slice; until it
// exists a change reaches mk-mail within the times above.
package controlplane

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Limits and cache times.
const (
	MaxAnswerBytes = 64 << 10
	MinTokenLength = 32
	DefaultTimeout = 3 * time.Second
	MaxEntries     = 100_000

	authFresh      = 5 * time.Minute
	recipientFresh = 60 * time.Second
	domainFresh    = 5 * time.Minute
	negativeFresh  = 30 * time.Second
	staleMax       = 60 * time.Minute

	maxQuotaBytes    = 1 << 40
	maxQuotaMessages = 10_000_000
	maxAddress       = 254
	maxPassword      = 1024
)

// The answers that are not a mailbox or a domain.
var (
	// ErrUnavailable: the control plane did not answer, or not in the contract's form. Mail waits (451) and a
	// login gets "try again later", never "wrong password".
	ErrUnavailable = errors.New("controlplane: the control plane is not available")
	// ErrNotLocal: the domain does not receive mail here.
	ErrNotLocal = errors.New("controlplane: not a local domain")
	// ErrUnknownRecipient: the domain is local, the address is not a mailbox.
	ErrUnknownRecipient = errors.New("controlplane: no such mailbox")
	// ErrBadLogin: the address or the password is wrong.
	ErrBadLogin = errors.New("controlplane: the address or the password is wrong")
)

// Refused is a login the control plane refused although the password was right: the tenant suspended, the mailbox
// paused, or the protocol not allowed. Code is the problem's code.
type Refused struct{ Code string }

func (r *Refused) Error() string { return "controlplane: login refused: " + r.Code }

// Protocols a mailbox may be allowed to use: the core's, and those the extensions declare (AllowProtocol).
var protocols = map[string]bool{"imap": true, "pop3": true, "smtp": true, "jmap": true, "caldav": true}

// protocolsMu guards protocols, which AllowProtocol adds to while the daemon starts.
var protocolsMu sync.RWMutex

// AllowProtocol adds a protocol an extension declares (package ext, #1427 S2), so its logins can be checked with Auth
// and a mailbox answer that names it is read. A protocol already known is no error.
func AllowProtocol(name string) {
	protocolsMu.Lock()
	defer protocolsMu.Unlock()
	protocols[name] = true
}

// maxProtocols is the most protocols a mailbox answer may name: the core's five and the extensions' (ext.Manifest).
const maxProtocols = 32

// validProtocolName is the form of a protocol's name, as package ext's ValidName: a lower-case letter, then
// lower-case letters and digits, at most 32 bytes.
func validProtocolName(s string) bool {
	if len(s) == 0 || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// knownProtocol reports whether a mailbox may be allowed the protocol, and how many protocols there are.
func knownProtocol(name string) (bool, int) {
	protocolsMu.RLock()
	defer protocolsMu.RUnlock()
	return protocols[name], len(protocols)
}

// Mailbox is a mailbox as the control plane describes it.
type Mailbox struct {
	Address     string
	TenantID    string // the public id, for logs and the trace
	MailboxID   string
	Store       store.Mailbox // the store's directory ids
	Quota       store.Quota
	Protocols   []string
	Paused      bool
	AcceptsMail bool // false while the tenant is suspended: mail waits (451)
	// Spam is the tenant's spam policy (M1.11 part 2): the thresholds its recipients' mail is judged by. A control
	// plane that does not send one yet gives spam.DefaultThresholds.
	Spam spam.Thresholds
	// SubjectTag is the text put in front of the Subject of a copy whose verdict is tag (#1555), such as [SPAM]; empty
	// when the tenant does not tag, and from a control plane that does not send it yet.
	SubjectTag string
	// Virus is the tenant's virus policy for received mail (V3). A control plane that does not send one yet is read as
	// scanning off, so an mk-mail newer than its control plane changes nothing.
	Virus scan.Policy
	// VirusSent is the tenant's policy for the mail its mailboxes send (V4): virus_outbound and virus_unscanned. Off
	// from a control plane that does not send virus_outbound yet.
	VirusSent scan.Sender
	// Lists are the mailbox's and its tenant's allow and block lists (M1.11 part 3); none from an older control plane.
	Lists spam.Lists
	// Aliases are the mailbox's live aliases, lower case (M5.2b): the other addresses it may send as, on submission
	// and as JMAP identities. None from a control plane before it.
	Aliases []string
	// QuarantineCapBytes is the tenant's quarantine cap (#1549); 0 is no cap (a control plane before it). Above 1.5
	// times it, mk-mail's backstop files a spam copy into Junk and refuses a virus copy (QuarantineBackstop).
	QuarantineCapBytes int64
	// TenantStorage is the tenant's cap on all the mail in its mailboxes (#1550); zero fields are no cap (a control
	// plane before it). A message must fit the mailbox's own quota and this cap (store.TenantUsage).
	TenantStorage store.Quota
	// SendLimitHour is the mailbox's own hourly send limit (#1553), 0 for none and from a control plane before it: the
	// outbound spool's local cap while the control plane is away uses the lower of it and its own.
	SendLimitHour int
	// MailboxAddress is the mailbox's own address (#1695): Address itself, except in an answer about an alias or a
	// catch-all, where Address is the one asked for. The delivery writes it into Delivered-To. Address from a control
	// plane before it.
	MailboxAddress string
	// Via is how the answer about Address was found (#1695): ViaMailbox, ViaAlias or ViaCatchAll; ViaMailbox from a
	// control plane before it.
	Via string
	// ForwardTo is the one outside address the mailbox's mail is also sent to (#1754), its domain in lower case; empty
	// for none. The control plane leaves it out while the domain is not on the operators' list.
	ForwardTo string
}

// QuarantineBackstop is the held total at which mk-mail stops holding copies for the tenant (#1549, K3): 1.5 times the
// cap; 0 when there is no cap. The control plane evicts the oldest copies above the cap itself, so mk-mail only
// reaches this while it is away or behind.
func (m Mailbox) QuarantineBackstop() int64 {
	return m.QuarantineCapBytes + m.QuarantineCapBytes/2
}

// MaxAliases is the most aliases a mailbox answer may name (MailRules::MAX_ALIASES in the control plane).
const MaxAliases = 20

// Allows reports whether the mailbox may use the protocol.
func (m Mailbox) Allows(protocol string) bool {
	for _, p := range m.Protocols {
		if p == protocol {
			return true
		}
	}
	return false
}

// Domain is a local mail domain.
type Domain struct {
	Name          string
	MailDomainID  string
	TenantID      string
	TenantStoreID string
	AcceptsMail   bool
}

// Config is where the control plane is and how to prove who we are.
type Config struct {
	// BaseURL is the internal API's origin, such as http://web:8081, without a path.
	BaseURL string
	// Token is the service token, MAILSERVER_SERVICE_TOKEN.
	Token string
	// Timeout is each call's budget; 0 is DefaultTimeout.
	Timeout time.Duration
}

// Client asks the control plane and caches its answers. It is safe for concurrent use.
type Client struct {
	base    *url.URL
	token   string
	http    *http.Client
	now     func() time.Time
	authKey []byte

	// outboundHTTP carries the outbound call (outbound.go): a message of up to 10 MiB and the sending path's
	// work take longer than a lookup.
	outboundHTTP *http.Client
	// aiHTTP carries the AI calls (ai.go, #1467): the model may take up to a minute, and the control plane its time.
	aiHTTP *http.Client

	auth       *cache[Mailbox]
	recipients *cache[Mailbox]
	domains    *cache[Domain]
	dkim       *cache[[]dkim.Key]
	principals *cache[*PrincipalSet]

	// seen are the domains the control plane last said are ours, and when (#1553, localseen.go)
	seen seenDomains
}

// New checks the configuration and makes the client. Errors never show the token.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("controlplane: the URL must be http:// or https:// with a host and no path, query or credentials")
	}
	u.Path = ""
	if len(cfg.Token) < MinTokenLength || !printable(cfg.Token) {
		return nil, fmt.Errorf("controlplane: the service token must be at least %d printable characters without spaces", MinTokenLength)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("controlplane: %w", err)
	}
	transport := &http.Transport{
		Proxy:                 nil, // the token never goes through a proxy
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: timeout,
		TLSHandshakeTimeout:   timeout,
	}
	outboundTransport := transport.Clone()
	outboundTransport.ResponseHeaderTimeout = OutboundTimeout
	aiTransport := transport.Clone()
	aiTransport.ResponseHeaderTimeout = AITimeout
	return &Client{
		aiHTTP: &http.Client{
			Transport:     aiTransport,
			Timeout:       AITimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base:  u,
		token: cfg.Token,
		http: &http.Client{
			Transport:     transport,
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		outboundHTTP: &http.Client{
			Transport:     outboundTransport,
			Timeout:       OutboundTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now:        time.Now,
		authKey:    key,
		auth:       newTaggedCache(MaxEntries, mailboxTags(false)),
		recipients: newTaggedCache(MaxEntries, mailboxTags(true)),
		domains:    newTaggedCache(MaxEntries, domainTags),
		dkim:       newCache[[]dkim.Key](MaxEntries),
		principals: newCache[*PrincipalSet](maxPrincipalTenants),
	}, nil
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Recipient asks whether address (local@domain) is a mailbox here.
func (c *Client) Recipient(ctx context.Context, address string) (Mailbox, error) {
	address = strings.ToLower(address)
	now := c.now()
	if e, ok := c.recipients.get(address); ok && now.Sub(e.at) < e.fresh {
		return e.val, e.err
	}
	m, err := c.RecipientNow(ctx, address)
	if err != nil && !errors.Is(err, ErrNotLocal) && !errors.Is(err, ErrUnknownRecipient) {
		if e, ok := c.recipients.get(address); ok && e.err == nil && now.Sub(e.at) < staleMax {
			return e.val, nil // the control plane is down: a mailbox seen in the last hour still gets its mail
		}
	}
	return m, err
}

// RecipientNow is Recipient without the kept answers: the control plane is asked, and when it does not answer that is
// an error, never an older answer. The check before each try of a forward (#1755) needs that.
func (c *Client) RecipientNow(ctx context.Context, address string) (Mailbox, error) {
	address = strings.ToLower(address)
	now := c.now()
	if len(address) > maxAddress || !strings.Contains(address, "@") {
		return Mailbox{}, ErrNotLocal
	}
	status, body, err := c.do(ctx, http.MethodGet, "/internal/v1/recipients/"+url.PathEscape(address), nil)
	var m Mailbox
	switch {
	case err == nil && status == http.StatusOK:
		if m, err = DecodeMailbox(body); err == nil && m.Address != address {
			err = fmt.Errorf("%w: the answer is about another address", ErrUnavailable)
		}
	case err == nil && status == http.StatusNotFound:
		err = problemError(body, map[string]error{"not_local": ErrNotLocal, "unknown_recipient": ErrUnknownRecipient})
	case err == nil:
		err = fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	switch {
	case err == nil:
		c.recipients.put(address, entry[Mailbox]{val: m, at: now, fresh: recipientFresh})
		c.seen.mark(domainOf(address), now)
	case errors.Is(err, ErrNotLocal) || errors.Is(err, ErrUnknownRecipient):
		c.recipients.put(address, entry[Mailbox]{err: err, at: now, fresh: negativeFresh})
		if errors.Is(err, ErrUnknownRecipient) {
			c.seen.mark(domainOf(address), now)
		} else {
			c.seen.forget(domainOf(address))
		}
	}
	return m, err
}

// Domain asks whether a domain receives mail here.
func (c *Client) Domain(ctx context.Context, name string) (Domain, error) {
	name = strings.ToLower(name)
	now := c.now()
	if e, ok := c.domains.get(name); ok && now.Sub(e.at) < e.fresh {
		return e.val, e.err
	}
	status, body, err := c.do(ctx, http.MethodGet, "/internal/v1/domains/"+url.PathEscape(name), nil)
	var d Domain
	switch {
	case err == nil && status == http.StatusOK:
		if d, err = DecodeDomain(body); err == nil && d.Name != name {
			err = fmt.Errorf("%w: the answer is about another domain", ErrUnavailable)
		}
	case err == nil && status == http.StatusNotFound:
		err = problemError(body, map[string]error{"not_local": ErrNotLocal})
	case err == nil:
		err = fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	switch {
	case err == nil:
		c.domains.put(name, entry[Domain]{val: d, at: now, fresh: domainFresh})
		c.seen.mark(name, now)
	case errors.Is(err, ErrNotLocal):
		c.domains.put(name, entry[Domain]{err: err, at: now, fresh: negativeFresh})
		c.seen.forget(name)
	default:
		if e, ok := c.domains.get(name); ok && e.err == nil && now.Sub(e.at) < staleMax {
			return e.val, nil
		}
	}
	return d, err
}

// Auth checks a mail client's login for a protocol. remoteIP is only passed on, for the control plane's records.
func (c *Client) Auth(ctx context.Context, username, password, protocol, remoteIP string) (Mailbox, error) {
	m, _, err := c.login(ctx, username, password, protocol, remoteIP, false, false)
	return m, err
}

// AppPasswordAuth is Auth where only one of the mailbox's app passwords counts (#2268, the mailbox over MCP): the
// mailbox's own password is ErrBadLogin, and a login that Auth cached is never taken for one.
func (c *Client) AppPasswordAuth(ctx context.Context, username, password, protocol, remoteIP string) (Mailbox, error) {
	m, _, err := c.login(ctx, username, password, protocol, remoteIP, false, true)
	return m, err
}

// SubmissionAuth checks a login on 587 or 465 (protocol "smtp"): a mailbox's, or an API key with smtp:send as the
// password (M2.8, docs/MAILSERVER.md section 5), which then gives a KeyLogin and an empty Mailbox. A key's login is
// never cached, right or not: a key deleted in the API stops working at the next login, and while the control
// plane does not answer a key gets "try again later", as it did from Haraka.
func (c *Client) SubmissionAuth(ctx context.Context, username, password, remoteIP string) (Mailbox, *KeyLogin, error) {
	return c.login(ctx, username, password, "smtp", remoteIP, true, false)
}

func (c *Client) login(ctx context.Context, username, password, protocol, remoteIP string, keys, appOnly bool) (Mailbox, *KeyLogin, error) {
	if known, _ := knownProtocol(protocol); !known {
		return Mailbox{}, nil, fmt.Errorf("controlplane: unknown protocol %q", protocol)
	}
	if username == "" || password == "" || len(username) > maxAddress || len(password) > maxPassword {
		return Mailbox{}, nil, ErrBadLogin
	}
	mac := hmac.New(sha256.New, c.authKey)
	if appOnly {
		mac.Write([]byte("app-password-only\x00")) // no protocol has a hyphen: never the key of a login of Auth's
	}
	mac.Write([]byte(protocol + "\x00" + strings.ToLower(username) + "\x00" + password))
	key := hex.EncodeToString(mac.Sum(nil))
	now := c.now()
	if e, ok := c.auth.get(key); ok && now.Sub(e.at) < authFresh {
		return e.val, nil, nil
	}
	ask := map[string]any{"username": username, "password": password, "protocol": protocol, "remote_ip": remoteIP}
	if appOnly {
		ask["app_password_only"] = true // a control plane from before #2268 refuses the field: nobody gets in
	}
	body, _ := json.Marshal(ask)
	status, answer, err := c.do(ctx, http.MethodPost, "/internal/v1/auth", body)
	var m Mailbox
	switch {
	case err == nil && status == http.StatusOK && keys && isKeyLogin(answer):
		k, kerr := DecodeKeyLogin(answer)
		if kerr != nil {
			return Mailbox{}, nil, kerr
		}
		return Mailbox{}, &k, nil
	case err == nil && status == http.StatusOK:
		if m, err = DecodeMailbox(answer); err == nil && !m.Allows(protocol) {
			err = fmt.Errorf("%w: the answer does not allow the protocol", ErrUnavailable)
		}
	case err == nil && status == http.StatusUnauthorized:
		err = ErrBadLogin
	case err == nil && status == http.StatusForbidden:
		code, perr := problemCode(answer)
		if perr != nil {
			err = perr
		} else {
			err = &Refused{Code: code}
		}
	case err == nil:
		err = fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	var refused *Refused
	switch {
	case err == nil:
		c.auth.put(key, entry[Mailbox]{val: m, at: now})
		c.seen.mark(strings.ToLower(domainOf(m.Address)), now) // a mailbox's own domain is ours (an API key's answer has no address)
	case errors.Is(err, ErrBadLogin) || errors.As(err, &refused):
		c.auth.drop(key)
	default:
		if e, ok := c.auth.get(key); ok && now.Sub(e.at) < staleMax {
			return e.val, nil, nil // the control plane is down: a login seen right in the last hour still works
		}
	}
	return m, nil, err
}

// KeyLogin is an API key with smtp:send that logged in to submit (M2.8).
type KeyLogin struct {
	KeyID    string // the key's public id
	TenantID string // its tenant's public id
	// AnyDomain: the key may send from any of the tenant's sending domains; otherwise only from Domains, lower case.
	AnyDomain bool
	Domains   []string
	// VirusSent is the tenant's policy for the mail the key sends (V4), as a mailbox's VirusSent; off from a control
	// plane that does not send virus_policy with a key's answer yet.
	VirusSent scan.Sender
}

// MaxKeyDomains is the most domains a key's answer may name.
const MaxKeyDomains = 1000

type wireKeyLogin struct {
	APIKeyID    string          `json:"api_key_id"`
	TenantID    string          `json:"tenant_id"`
	Domains     json.RawMessage `json:"domains"`
	VirusPolicy *wireVirus      `json:"virus_policy"`
}

// isKeyLogin reports whether a 200 answer of /internal/v1/auth is about an API key: it has api_key_id at its top.
func isKeyLogin(data []byte) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		return false
	}
	_, ok := top["api_key_id"]
	return ok
}

// DecodeKeyLogin reads and checks a key's login answer: its id, its tenant's, and its domains (null for any).
func DecodeKeyLogin(data []byte) (KeyLogin, error) {
	var w wireKeyLogin
	if err := decodeStrict(data, &w); err != nil {
		return KeyLogin{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if !validID(w.APIKeyID, "key") || !validID(w.TenantID, "tnt") || len(w.Domains) == 0 {
		return KeyLogin{}, fmt.Errorf("%w: a bad key answer", ErrUnavailable)
	}
	_, sent, err := decodeVirusPolicy(w.VirusPolicy)
	if err != nil {
		return KeyLogin{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	k := KeyLogin{KeyID: w.APIKeyID, TenantID: w.TenantID, VirusSent: sent}
	if string(w.Domains) == "null" {
		k.AnyDomain = true
		return k, nil
	}
	var domains []string
	if err := json.Unmarshal(w.Domains, &domains); err != nil || domains == nil || len(domains) > MaxKeyDomains {
		return KeyLogin{}, fmt.Errorf("%w: bad domains in the key answer", ErrUnavailable)
	}
	for _, d := range domains {
		if d == "" || len(d) > 253 || d != strings.ToLower(d) || !printable(d) || strings.Contains(d, "@") {
			return KeyLogin{}, fmt.Errorf("%w: a bad domain in the key answer", ErrUnavailable)
		}
	}
	k.Domains = domains
	return k, nil
}

// do makes one call. Any failure to get an answer in the contract's form is ErrUnavailable; the error never holds
// the token or the body sent.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	return c.call(ctx, method, path, body, MaxAnswerBytes)
}

// doLimited is a GET whose answer may be up to limit bytes (the principals of a tenant, M8.2b).
func (c *Client) doLimited(ctx context.Context, method, path string, limit int) (int, []byte, error) {
	return c.call(ctx, method, path, nil, limit)
}

func (c *Client) call(ctx context.Context, method, path string, body []byte, limit int) (int, []byte, error) {
	u := *c.base
	// path segments come escaped, so a literal "?" can only start the query
	path, u.RawQuery, _ = strings.Cut(path, "?")
	u.RawPath = path
	p, err := url.PathUnescape(path)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: a bad path", ErrUnavailable)
	}
	u.Path = p
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.sendLimited(c.http, req, limit)
}

// send adds the token, makes the call with hc and reads the answer: at most 64 KiB of JSON, or nothing for a 204.
func (c *Client) send(hc *http.Client, req *http.Request) (int, []byte, error) {
	return c.sendLimited(hc, req, MaxAnswerBytes)
}

// sendLimited is send with an answer of at most limit bytes.
func (c *Client) sendLimited(hc *http.Client, req *http.Request, limit int) (int, []byte, error) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // the URL is ours and harmless, but keep errors short
		}
		return 0, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return resp.StatusCode, nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if len(data) > limit {
		return 0, nil, fmt.Errorf("%w: the answer is larger than %d KiB", ErrUnavailable, limit>>10)
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != "application/json" && mt != "application/problem+json" {
		return 0, nil, fmt.Errorf("%w: %w", ErrUnavailable, notJSON{resp.StatusCode})
	}
	return resp.StatusCode, data, nil
}

// notJSON is an answer whose body is not JSON, with its status for a caller that asks (TraceEvents).
type notJSON struct{ status int }

func (e notJSON) Error() string { return fmt.Sprintf("status %d, not JSON", e.status) }

type wireMailbox struct {
	Address   string `json:"address"`
	TenantID  string `json:"tenant_id"`
	MailboxID string `json:"mailbox_id"`
	Store     struct {
		Tenant  string `json:"tenant"`
		Mailbox string `json:"mailbox"`
	} `json:"store"`
	Quota struct {
		Bytes    int64 `json:"bytes"`
		Messages int   `json:"messages"`
	} `json:"quota"`
	Protocols   []string `json:"protocols"`
	State       string   `json:"state"`
	AcceptsMail *bool    `json:"accepts_mail"`
	// SpamPolicy holds tag, quarantine and reject in tenths of a point, each null when off; all three are required.
	SpamPolicy map[string]*int `json:"spam_policy"`
	// SubjectTag is the tenant's subject tag (#1555), null when off; absent from a control plane before it: none.
	SubjectTag *string `json:"subject_tag"`
	// VirusPolicy is the tenant's virus policy (V3); absent from a control plane before it: scanning off.
	VirusPolicy *wireVirus `json:"virus_policy"`
	// SenderRules are the allow and block lists of the mailbox and its tenant (M1.11 part 3); absent from a control
	// plane before it: none.
	SenderRules *wireRules `json:"sender_rules"`
	// Aliases are the mailbox's live aliases (M5.2b); absent from a control plane before it: none.
	Aliases []string `json:"aliases"`
	// SendLimitHour is the mailbox's own hourly send limit (#1553), null for none; absent from a control plane before it.
	SendLimitHour *int `json:"send_limit_hour"`
	// QuarantineCapBytes is the tenant's quarantine cap (#1549); absent from a control plane before it: no cap.
	QuarantineCapBytes *int64 `json:"quarantine_cap_bytes"`
	// TenantStorage is the tenant's cap on all the mail in its mailboxes (#1550); absent from a control plane before
	// it, or 0: no cap.
	TenantStorage *struct {
		Bytes    int64 `json:"bytes"`
		Messages int64 `json:"messages"`
	} `json:"tenant_storage"`
	// MailboxAddress is the mailbox's own address (#1695); absent from a control plane before it: the address.
	MailboxAddress *string `json:"mailbox_address"`
	// Via is how the answer was found (#1695): mailbox, alias or catch_all; absent from a control plane before it:
	// mailbox.
	Via *string `json:"via"`
	// ForwardTo is the outside address its mail is also sent to (#1754); absent for none.
	ForwardTo *string `json:"forward_to"`
}

// How a recipient answer was found (#1695): the mailbox's own address, one of its aliases, or its mail domain's
// catch-all.
const (
	ViaMailbox  = "mailbox"
	ViaAlias    = "alias"
	ViaCatchAll = "catch_all"
)

// The largest tenant storage cap (#1550, Tenant::STORAGE_CAP_BYTES_MAX and _MESSAGES_MAX in the control plane).
const (
	maxStorageCapBytes    = 1 << 50
	maxStorageCapMessages = 1_000_000_000
	// maxSendLimitHour is the largest hourly send limit (SendLimits in the control plane, #1553).
	maxSendLimitHour = 10_000
)

// The range of a tenant's quarantine cap (#1549, Tenant::QUARANTINE_CAP_MIN and _MAX in the control plane).
const (
	minQuarantineCap = 1 << 20
	maxQuarantineCap = 1 << 40
)

// checkAliases checks an aliases answer: at most MaxAliases distinct lower-case addresses local@domain.
func checkAliases(aliases []string) error {
	if len(aliases) > MaxAliases {
		return errors.New("too many aliases")
	}
	seen := map[string]bool{}
	for _, a := range aliases {
		local, domain, ok := strings.Cut(a, "@")
		if !ok || local == "" || domain == "" || strings.Contains(domain, "@") || len(a) > maxAddress || a != strings.ToLower(a) || !printable(a) || seen[a] {
			return errors.New("a bad alias")
		}
		seen[a] = true
	}
	return nil
}

type wireRules struct {
	Mailbox *wireList `json:"mailbox"`
	Tenant  *wireList `json:"tenant"`
}

type wireList struct {
	Allow []string `json:"allow"`
	Block []string `json:"block"`
}

// decodeLists reads a sender_rules answer: both levels with both lists, checked by spam.CheckLists.
func decodeLists(w *wireRules) (spam.Lists, error) {
	if w == nil {
		return spam.Lists{}, nil
	}
	if w.Mailbox == nil || w.Tenant == nil || w.Mailbox.Allow == nil || w.Mailbox.Block == nil || w.Tenant.Allow == nil || w.Tenant.Block == nil {
		return spam.Lists{}, errors.New("sender rules have mailbox and tenant, each with allow and block")
	}
	l := spam.Lists{Mailbox: spam.List{Allow: w.Mailbox.Allow, Block: w.Mailbox.Block}, Tenant: spam.List{Allow: w.Tenant.Allow, Block: w.Tenant.Block}}
	if err := spam.CheckLists(l); err != nil {
		return spam.Lists{}, err
	}
	return l, nil
}

// decodePolicy reads a spam_policy answer: exactly tag, quarantine and reject, each null (off) or a threshold
// spam.Thresholds.Validate accepts. Absent (nil), as from a control plane before M1.11 part 2: the defaults.
func decodePolicy(p map[string]*int) (spam.Thresholds, error) {
	if p == nil {
		return spam.DefaultThresholds, nil
	}
	if len(p) != 3 {
		return spam.Thresholds{}, errors.New("a spam policy has tag, quarantine and reject")
	}
	var out [3]spam.Score
	for i, name := range []string{"tag", "quarantine", "reject"} {
		v, ok := p[name]
		switch {
		case !ok:
			return spam.Thresholds{}, errors.New("a spam policy has tag, quarantine and reject")
		case v == nil:
			out[i] = spam.Off
		case *v < 1 || *v > int(spam.MaxThreshold):
			return spam.Thresholds{}, errors.New("a spam threshold is out of range") // -1 would read as Off
		default:
			out[i] = spam.Score(*v)
		}
	}
	t := spam.Thresholds{Tag: out[0], Quarantine: out[1], Reject: out[2]}
	if err := t.Validate(); err != nil {
		return spam.Thresholds{}, err
	}
	return t, nil
}

type wireVirus struct {
	Scan      string `json:"scan"`
	Action    string `json:"action"`
	Unscanned string `json:"unscanned"`
	// Outbound is virus_outbound (V4): whether the mail the tenant's mailboxes send is scanned. Absent, as from a
	// control plane before V4: off.
	Outbound *string `json:"outbound"`
}

// decodeVirusPolicy reads a virus_policy answer (docs/VIRUS-SCANNING.md, section 3): scan on or off, action reject or
// quarantine, and unscanned defer or accept, all three, and outbound on or off when given. It gives the policy for
// received mail and the one for sent mail. Absent (nil), as from a control plane before V3: scanning off for both.
func decodeVirusPolicy(w *wireVirus) (scan.Policy, scan.Sender, error) {
	if w == nil {
		return scan.Policy{}, scan.Sender{}, nil
	}
	p := scan.Policy{Scan: w.Scan == "on", Action: scan.Action(w.Action), Unscanned: scan.OnUnscanned(w.Unscanned)}
	switch {
	case w.Scan != "on" && w.Scan != "off":
		return scan.Policy{}, scan.Sender{}, errors.New("a virus policy's scan is on or off")
	case p.Action != scan.Reject && p.Action != scan.Quarantine:
		return scan.Policy{}, scan.Sender{}, errors.New("a virus policy's action is reject or quarantine")
	case p.Unscanned != scan.Defer && p.Unscanned != scan.Accept:
		return scan.Policy{}, scan.Sender{}, errors.New("a virus policy's unscanned is defer or accept")
	case w.Outbound != nil && *w.Outbound != "on" && *w.Outbound != "off":
		return scan.Policy{}, scan.Sender{}, errors.New("a virus policy's outbound is on or off")
	}
	return p, scan.Sender{Scan: w.Outbound != nil && *w.Outbound == "on", Unscanned: p.Unscanned}, nil
}

type wireDomain struct {
	Domain        string `json:"domain"`
	MailDomainID  string `json:"mail_domain_id"`
	TenantID      string `json:"tenant_id"`
	TenantStoreID string `json:"tenant_store_id"`
	AcceptsMail   *bool  `json:"accepts_mail"`
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the object")
	}
	return nil
}

func validID(s, prefix string) bool {
	if len(s) != len(prefix)+27 || !strings.HasPrefix(s, prefix+"_") {
		return false
	}
	for _, r := range s[len(prefix)+1:] {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// DecodeMailbox reads and checks a mailbox answer.
func DecodeMailbox(data []byte) (Mailbox, error) {
	var w wireMailbox
	if err := decodeStrict(data, &w); err != nil {
		return Mailbox{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	local, domain, ok := strings.Cut(w.Address, "@")
	mb := store.Mailbox{Tenant: w.Store.Tenant, ID: w.Store.Mailbox}
	switch {
	case !ok || local == "" || domain == "" || len(w.Address) > maxAddress || w.Address != strings.ToLower(w.Address) || !printable(w.Address):
		return Mailbox{}, fmt.Errorf("%w: a bad address", ErrUnavailable)
	case !validID(w.TenantID, "tnt") || !validID(w.MailboxID, "mbx"):
		return Mailbox{}, fmt.Errorf("%w: bad public ids", ErrUnavailable)
	case !mb.Valid():
		return Mailbox{}, fmt.Errorf("%w: bad store ids", ErrUnavailable)
	case w.Quota.Bytes < 0 || w.Quota.Bytes > maxQuotaBytes || w.Quota.Messages < 0 || w.Quota.Messages > maxQuotaMessages:
		return Mailbox{}, fmt.Errorf("%w: a quota out of range", ErrUnavailable)
	case w.State != "active" && w.State != "paused":
		return Mailbox{}, fmt.Errorf("%w: an unknown state", ErrUnavailable)
	case w.AcceptsMail == nil || w.Protocols == nil:
		return Mailbox{}, fmt.Errorf("%w: missing fields", ErrUnavailable)
	}
	// A protocol of an extension this mk-mail does not have (#1427 S4: a core built without it) is left
	// out: the mailbox may not use it here, and its mail and its other protocols go on. A name not in a protocol's
	// form, a repeat, or more than maxProtocols is still a bad answer.
	if len(w.Protocols) > maxProtocols {
		return Mailbox{}, fmt.Errorf("%w: too many protocols", ErrUnavailable)
	}
	seen := map[string]bool{}
	protocols := make([]string, 0, len(w.Protocols))
	for _, p := range w.Protocols {
		if !validProtocolName(p) || seen[p] {
			return Mailbox{}, fmt.Errorf("%w: a bad protocol", ErrUnavailable)
		}
		seen[p] = true
		if known, _ := knownProtocol(p); known {
			protocols = append(protocols, p)
		}
	}
	policy, err := decodePolicy(w.SpamPolicy)
	if err != nil {
		return Mailbox{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	virus, sent, err := decodeVirusPolicy(w.VirusPolicy)
	if err != nil {
		return Mailbox{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	lists, err := decodeLists(w.SenderRules)
	if err != nil {
		return Mailbox{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := checkAliases(w.Aliases); err != nil {
		return Mailbox{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var quarantineCap int64
	if w.QuarantineCapBytes != nil {
		if *w.QuarantineCapBytes < minQuarantineCap || *w.QuarantineCapBytes > maxQuarantineCap {
			return Mailbox{}, fmt.Errorf("%w: a quarantine cap out of range", ErrUnavailable)
		}
		quarantineCap = *w.QuarantineCapBytes
	}
	sendLimit := 0
	if w.SendLimitHour != nil {
		if *w.SendLimitHour < 1 || *w.SendLimitHour > maxSendLimitHour {
			return Mailbox{}, fmt.Errorf("%w: a send limit out of range", ErrUnavailable)
		}
		sendLimit = *w.SendLimitHour
	}
	var storageCap store.Quota
	if w.TenantStorage != nil {
		if w.TenantStorage.Bytes < 0 || w.TenantStorage.Bytes > maxStorageCapBytes || w.TenantStorage.Messages < 0 || w.TenantStorage.Messages > maxStorageCapMessages {
			return Mailbox{}, fmt.Errorf("%w: a tenant storage cap out of range", ErrUnavailable)
		}
		storageCap = store.Quota{Bytes: w.TenantStorage.Bytes, Messages: int(w.TenantStorage.Messages)}
	}
	tag := ""
	if w.SubjectTag != nil {
		if !spam.ValidSubjectTag(*w.SubjectTag) {
			return Mailbox{}, fmt.Errorf("%w: a bad subject tag", ErrUnavailable)
		}
		tag = *w.SubjectTag
	}
	own := w.Address
	if w.MailboxAddress != nil {
		l, d, ok := strings.Cut(*w.MailboxAddress, "@")
		if !ok || l == "" || d == "" || strings.Contains(d, "@") || len(*w.MailboxAddress) > maxAddress ||
			*w.MailboxAddress != strings.ToLower(*w.MailboxAddress) || !printable(*w.MailboxAddress) || strings.ContainsAny(*w.MailboxAddress, " \t") {
			return Mailbox{}, fmt.Errorf("%w: a bad mailbox address", ErrUnavailable)
		}
		own = *w.MailboxAddress
	}
	via := ViaMailbox
	if w.Via != nil {
		switch *w.Via {
		case ViaMailbox, ViaAlias, ViaCatchAll:
			via = *w.Via
		default:
			return Mailbox{}, fmt.Errorf("%w: an unknown via", ErrUnavailable)
		}
	}
	forward := ""
	if w.ForwardTo != nil {
		// The local part keeps its case; only the domain is in lower case.
		l, d, ok := strings.Cut(*w.ForwardTo, "@")
		if !ok || l == "" || d == "" || strings.Contains(d, "@") || d != strings.ToLower(d) || len(*w.ForwardTo) > maxAddress ||
			!printable(*w.ForwardTo) || strings.ContainsAny(*w.ForwardTo, " \t") {
			return Mailbox{}, fmt.Errorf("%w: a bad forward address", ErrUnavailable)
		}
		forward = *w.ForwardTo
	}
	return Mailbox{
		Address: w.Address, TenantID: w.TenantID, MailboxID: w.MailboxID, Store: mb,
		Quota:     store.Quota{Bytes: w.Quota.Bytes, Messages: w.Quota.Messages},
		Protocols: protocols, Paused: w.State == "paused", AcceptsMail: *w.AcceptsMail,
		Spam: policy, SubjectTag: tag, Virus: virus, VirusSent: sent, Lists: lists, Aliases: w.Aliases,
		QuarantineCapBytes: quarantineCap, TenantStorage: storageCap, SendLimitHour: sendLimit,
		MailboxAddress: own, Via: via, ForwardTo: forward,
	}, nil
}

// DecodeDomain reads and checks a domain answer.
func DecodeDomain(data []byte) (Domain, error) {
	var w wireDomain
	if err := decodeStrict(data, &w); err != nil {
		return Domain{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	switch {
	case w.Domain == "" || len(w.Domain) > 253 || w.Domain != strings.ToLower(w.Domain) || !printable(w.Domain) || strings.Contains(w.Domain, "@"):
		return Domain{}, fmt.Errorf("%w: a bad domain", ErrUnavailable)
	case !validID(w.TenantID, "tnt") || !validID(w.MailDomainID, "mdm"):
		return Domain{}, fmt.Errorf("%w: bad public ids", ErrUnavailable)
	case !store.ValidStoreID(w.TenantStoreID):
		return Domain{}, fmt.Errorf("%w: a bad store id", ErrUnavailable)
	case w.AcceptsMail == nil:
		return Domain{}, fmt.Errorf("%w: missing fields", ErrUnavailable)
	}
	return Domain{Name: w.Domain, MailDomainID: w.MailDomainID, TenantID: w.TenantID, TenantStoreID: w.TenantStoreID, AcceptsMail: *w.AcceptsMail}, nil
}

// problemCode reads an RFC 9457 problem's code.
func problemCode(data []byte) (string, error) {
	var p struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(data, &p); err != nil || p.Code == "" || len(p.Code) > 64 || !printable(p.Code) {
		return "", fmt.Errorf("%w: not a problem answer", ErrUnavailable)
	}
	return p.Code, nil
}

func problemError(data []byte, known map[string]error) error {
	code, err := problemCode(data)
	if err != nil {
		return err
	}
	if e, ok := known[code]; ok {
		return e
	}
	return fmt.Errorf("%w: unexpected problem %q", ErrUnavailable, code)
}
