// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The change feed (work item #1548, slices S3 and S4; docs/MAILSERVER.md, section 1):
//
//	GET /internal/v1/changes?after={cursor|latest}&limit={1..500}
//	200 {"changes": [{id, kind, tenant_store_id, mailbox_store_id, domain, address}], "next_cursor", "more", "reset"}
//
// The poller asks every PollInterval and drops the cached answers each change names, so a new password, a paused
// mailbox or a removed alias counts within seconds instead of when its entry runs out. A change says only what
// changed, never to what: the next lookup asks the control plane again.
//
// The feed only ever drops entries earlier (decision C1): while it cannot be read, the caches keep their times and
// their stale-if-error window, exactly as without it. A control plane without the feed (404) is "no feed".

// The kinds of change, as the control plane writes them (MailServer\MailChanges::KINDS).
const (
	ChangeMailboxCredentials = "mailbox.credentials"
	ChangeMailboxAccess      = "mailbox.access"
	ChangeMailboxChanged     = "mailbox.changed"
	ChangeMailboxCreated     = "mailbox.created"
	ChangeMailboxDeleted     = "mailbox.deleted"
	ChangeMailboxRestored    = "mailbox.restored"
	ChangeAliasAdded         = "alias.added"
	ChangeDomainChanged      = "domain.changed"
	ChangeDKIMChanged        = "dkim.changed"
	ChangeTenantChanged      = "tenant.changed"
	ChangeSharingChanged     = "sharing.changed"
)

// changeShape says, per kind, whether a change names a mailbox, a domain and an address (each required where true and
// absent where false), as the control plane's MailChanges::KINDS.
var changeShape = map[string][3]bool{
	ChangeMailboxCredentials: {true, false, false},
	ChangeMailboxAccess:      {true, false, false},
	ChangeMailboxChanged:     {true, false, false},
	ChangeMailboxCreated:     {true, false, true},
	ChangeMailboxDeleted:     {true, false, false},
	ChangeMailboxRestored:    {true, false, false},
	ChangeAliasAdded:         {true, false, true},
	ChangeDomainChanged:      {false, true, false},
	ChangeDKIMChanged:        {false, true, false},
	ChangeTenantChanged:      {false, false, false},
	ChangeSharingChanged:     {false, false, false},
}

// Limits and times of the feed.
const (
	MaxChanges       = 500
	PollInterval     = 5 * time.Second // decision C4
	MaxPagesPerPoll  = 20
	ChangesLagAlarm  = 60 * time.Second // decision C6: a feed behind by more is worth a look
	maxChangesAnswer = 512 << 10        // 500 changes of at most about 700 bytes
)

// ErrNoFeed: the control plane has no change feed (an older one answers 404). The caches then work as before.
var ErrNoFeed = errors.New("controlplane: the control plane has no change feed")

// Change is one row of the feed. Mailbox is set for the mailbox.* and alias.added kinds, Domain for domain.changed
// and dkim.changed, Address for mailbox.created and alias.added.
type Change struct {
	ID      int64
	Kind    string
	Tenant  string // the tenant's store id
	Mailbox store.Mailbox
	Domain  string
	Address string
}

// ChangesPage is one answer of the feed.
type ChangesPage struct {
	Changes    []Change
	NextCursor int64
	More       bool
	Reset      bool
}

type wireChanges struct {
	Changes []struct {
		ID      *int64  `json:"id"`
		Kind    string  `json:"kind"`
		Tenant  string  `json:"tenant_store_id"`
		Mailbox *string `json:"mailbox_store_id"`
		Domain  *string `json:"domain"`
		Address *string `json:"address"`
	} `json:"changes"`
	NextCursor *int64 `json:"next_cursor"`
	More       *bool  `json:"more"`
	Reset      *bool  `json:"reset"`
}

// DecodeChanges reads and checks a feed answer asked with cursor after (-1 for latest): known kinds only, store ids
// in their form, lower-case domains and addresses, at most MaxChanges, ids rising after the cursor, and a next cursor
// that is the last id (or, with none, not behind the cursor unless reset says so). Anything else is ErrUnavailable,
// and the poller changes nothing on it.
func DecodeChanges(data []byte, after int64) (ChangesPage, error) {
	var w wireChanges
	if err := decodeStrict(data, &w); err != nil {
		return ChangesPage{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if w.Changes == nil || w.NextCursor == nil || w.More == nil || w.Reset == nil || len(w.Changes) > MaxChanges || *w.NextCursor < 0 {
		return ChangesPage{}, fmt.Errorf("%w: a bad change feed answer", ErrUnavailable)
	}
	p := ChangesPage{NextCursor: *w.NextCursor, More: *w.More, Reset: *w.Reset, Changes: make([]Change, 0, len(w.Changes))}
	if p.Reset && len(w.Changes) > 0 {
		return ChangesPage{}, fmt.Errorf("%w: a reset with changes", ErrUnavailable)
	}
	last := after
	for _, c := range w.Changes {
		shape, ok := changeShape[c.Kind]
		if !ok || c.ID == nil || *c.ID <= last || !store.ValidStoreID(c.Tenant) {
			return ChangesPage{}, fmt.Errorf("%w: a bad change in the feed", ErrUnavailable)
		}
		last = *c.ID
		ch := Change{ID: *c.ID, Kind: c.Kind, Tenant: c.Tenant}
		if shape[0] != (c.Mailbox != nil) || shape[1] != (c.Domain != nil) || shape[2] != (c.Address != nil) {
			return ChangesPage{}, fmt.Errorf("%w: a change of kind %s with the wrong fields", ErrUnavailable, c.Kind)
		}
		if c.Mailbox != nil {
			ch.Mailbox = store.Mailbox{Tenant: c.Tenant, ID: *c.Mailbox}
			if !ch.Mailbox.Valid() {
				return ChangesPage{}, fmt.Errorf("%w: a bad mailbox store id in the feed", ErrUnavailable)
			}
		}
		if c.Domain != nil {
			if !validDomain(*c.Domain) {
				return ChangesPage{}, fmt.Errorf("%w: a bad domain in the feed", ErrUnavailable)
			}
			ch.Domain = *c.Domain
		}
		if c.Address != nil {
			if !validAddress(*c.Address) {
				return ChangesPage{}, fmt.Errorf("%w: a bad address in the feed", ErrUnavailable)
			}
			ch.Address = *c.Address
		}
		p.Changes = append(p.Changes, ch)
	}
	switch {
	case p.Reset:
	case len(p.Changes) > 0 && p.NextCursor != last:
		return ChangesPage{}, fmt.Errorf("%w: the next cursor is not the last change", ErrUnavailable)
	case len(p.Changes) == 0 && after >= 0 && p.NextCursor != after:
		return ChangesPage{}, fmt.Errorf("%w: the cursor moved without a change", ErrUnavailable)
	}
	return p, nil
}

func validDomain(d string) bool {
	if d == "" || len(d) > 253 || d != strings.ToLower(d) || !printable(d) || strings.ContainsAny(d, "@/") || !strings.Contains(d, ".") {
		return false
	}
	return true
}

// Changes asks the feed for the changes after the cursor; after < 0 asks for latest (no changes, the head).
func (c *Client) Changes(ctx context.Context, after int64, limit int) (ChangesPage, error) {
	if limit < 1 || limit > MaxChanges {
		limit = MaxChanges
	}
	cursor := "latest"
	if after >= 0 {
		cursor = strconv.FormatInt(after, 10)
	}
	status, body, err := c.doLimited(ctx, http.MethodGet, "/internal/v1/changes?after="+cursor+"&limit="+strconv.Itoa(limit), maxChangesAnswer)
	switch {
	case err != nil:
		return ChangesPage{}, err
	case status == http.StatusNotFound:
		return ChangesPage{}, ErrNoFeed
	case status != http.StatusOK:
		return ChangesPage{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return DecodeChanges(body, after)
}

// ChangeListener is told of each change, after the client's own caches dropped what it names: the JMAP and DAV
// login caches, and the open sessions (S5). Reset is the feed's reset: forget everything.
type ChangeListener interface {
	MailChanged(Change)
	MailReset()
}

// Forget drops what the change names from the client's caches.
//
//	mailbox.credentials                  the mailbox's logins
//	mailbox.access, .changed             its logins and recipient answers
//	mailbox.created, .deleted, .restored those, the address's negative answer, and the tenant's principals
//	alias.added                          the address's negative answer
//	domain.changed                       the domain's answer and every recipient and login answer in it
//	dkim.changed                         the domain's DKIM keys
//	tenant.changed                       every answer of the tenant, its principals included
//	sharing.changed                      the tenant's principals
func (c *Client) Forget(ch Change) {
	m := tagMailbox + ch.Mailbox.ID
	switch ch.Kind {
	case ChangeMailboxCredentials:
		c.auth.dropTag(m)
	case ChangeMailboxAccess, ChangeMailboxChanged:
		c.auth.dropTag(m)
		c.recipients.dropTag(m)
	case ChangeMailboxCreated, ChangeMailboxDeleted, ChangeMailboxRestored:
		c.auth.dropTag(m)
		c.recipients.dropTag(m)
		if ch.Address != "" {
			c.recipients.drop(ch.Address)
		}
		c.principals.drop(ch.Tenant)
	case ChangeAliasAdded:
		c.recipients.drop(ch.Address)
	case ChangeDomainChanged:
		d := tagDomain + ch.Domain
		c.domains.drop(ch.Domain)
		c.recipients.dropTag(d)
		c.auth.dropTag(d)
	case ChangeDKIMChanged:
		c.dkim.drop(ch.Domain)
	case ChangeTenantChanged:
		t := tagTenant + ch.Tenant
		c.auth.dropTag(t)
		c.recipients.dropTag(t)
		c.domains.dropTag(t)
		c.principals.drop(ch.Tenant)
	case ChangeSharingChanged:
		c.principals.drop(ch.Tenant)
	}
}

// ForgetAll drops every cached answer: the feed's reset.
func (c *Client) ForgetAll() {
	c.auth.dropAll()
	c.recipients.dropAll()
	c.domains.dropAll()
	c.dkim.dropAll()
	c.principals.dropAll()
}

// The tags of the caches' second index.
const (
	tagMailbox = "m:"
	tagTenant  = "t:"
	tagDomain  = "d:"
)

func domainOf(address string) string {
	if i := strings.LastIndexByte(address, '@'); i >= 0 {
		return address[i+1:]
	}
	return ""
}

// mailboxTags files a mailbox answer under its mailbox, its tenant and the domain of key (a recipient's address) or
// of the mailbox's address (a login, whose key is an HMAC).
func mailboxTags(keyIsAddress bool) func(string, entry[Mailbox]) []string {
	return func(key string, e entry[Mailbox]) []string {
		var tags []string
		if keyIsAddress {
			tags = append(tags, tagDomain+domainOf(key))
		}
		if e.err != nil {
			return tags
		}
		tags = append(tags, tagMailbox+e.val.Store.ID, tagTenant+e.val.Store.Tenant)
		if !keyIsAddress {
			tags = append(tags, tagDomain+domainOf(e.val.Address))
		}
		return tags
	}
}

func domainTags(key string, e entry[Domain]) []string {
	if e.err != nil || e.val.TenantStoreID == "" {
		return []string{tagDomain + key}
	}
	return []string{tagDomain + key, tagTenant + e.val.TenantStoreID}
}

// FeedStatus is the feed's part of /healthz.
type FeedStatus struct {
	State       string `json:"state"` // starting, ok, failing, no_feed
	Cursor      int64  `json:"cursor"`
	LastOK      string `json:"last_ok,omitempty"`
	LagSeconds  int64  `json:"lag_seconds"`
	Behind      bool   `json:"behind"` // lag over ChangesLagAlarm
	Failures    int64  `json:"failures"`
	Resets      int64  `json:"resets"`
	Applied     int64  `json:"applied"`
	LastProblem string `json:"last_problem,omitempty"`
}

// Poller follows the feed and drops cached answers. It keeps no cursor on disk: the caches are in memory only, so
// a fresh mk-mail has nothing stale and starts from latest.
type Poller struct {
	client    *Client
	log       *slog.Logger
	now       func() time.Time
	listeners []ChangeListener

	mu       sync.Mutex
	started  bool // the head is known
	cursor   int64
	lastOK   time.Time
	since    time.Time // the poller's start, for the lag before a first good poll
	failures int64
	resets   int64
	applied  int64
	noFeed   bool
	problem  string
}

// NewPoller makes the poller for the client; listeners are told of each change after the client's caches.
func NewPoller(client *Client, log *slog.Logger, listeners ...ChangeListener) *Poller {
	return &Poller{client: client, log: log, now: time.Now, listeners: listeners, since: time.Now()}
}

// Listen adds a listener; call it before Run.
func (p *Poller) Listen(l ChangeListener) {
	p.mu.Lock()
	p.listeners = append(p.listeners, l)
	p.mu.Unlock()
}

// Run polls every PollInterval until ctx ends.
func (p *Poller) Run(ctx context.Context) {
	t := time.NewTicker(PollInterval)
	defer t.Stop()
	for {
		p.Poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll is one tick: the head at the first, then the pages after the cursor, at most MaxPagesPerPoll. The cursor
// moves only on a good answer, after its changes were applied; a bad one changes nothing and counts as a failure.
func (p *Poller) Poll(ctx context.Context) {
	p.mu.Lock()
	started, cursor, listeners := p.started, p.cursor, p.listeners
	p.mu.Unlock()
	if !started {
		page, err := p.client.Changes(ctx, -1, 1)
		if err != nil {
			p.failed(err)
			return
		}
		p.mu.Lock()
		p.started, p.cursor, p.lastOK, p.noFeed, p.problem = true, page.NextCursor, p.now(), false, ""
		p.mu.Unlock()
		return
	}
	for range MaxPagesPerPoll {
		page, err := p.client.Changes(ctx, cursor, MaxChanges)
		if err != nil {
			p.failed(err)
			return
		}
		if page.Reset {
			p.client.ForgetAll()
			for _, l := range listeners {
				l.MailReset()
			}
			p.log.Warn("the change feed was reset: every cached answer is dropped", "cursor", cursor, "head", page.NextCursor)
		}
		for _, ch := range page.Changes {
			p.client.Forget(ch)
			for _, l := range listeners {
				l.MailChanged(ch)
			}
		}
		cursor = page.NextCursor
		p.mu.Lock()
		p.cursor, p.lastOK, p.noFeed, p.problem = cursor, p.now(), false, ""
		p.applied += int64(len(page.Changes))
		if page.Reset {
			p.resets++
		}
		p.mu.Unlock()
		if !page.More {
			return
		}
	}
}

func (p *Poller) failed(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if errors.Is(err, ErrNoFeed) {
		p.noFeed, p.problem = true, "no_feed"
		return
	}
	p.failures++
	p.problem = "unavailable"
	if p.failures == 1 || p.failures%60 == 0 {
		p.log.Warn("the change feed could not be read; cached answers keep their times", "failures", p.failures, "error", err.Error())
	}
}

// Status is the feed's state for /healthz.
func (p *Poller) Status() FeedStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := FeedStatus{Cursor: p.cursor, Failures: p.failures, Resets: p.resets, Applied: p.applied, LastProblem: p.problem}
	from := p.since
	if !p.lastOK.IsZero() {
		from = p.lastOK
		s.LastOK = p.lastOK.UTC().Format(time.RFC3339)
	}
	s.LagSeconds = int64(p.now().Sub(from) / time.Second)
	switch {
	case p.noFeed:
		s.State = "no_feed"
	case !p.started:
		s.State = "starting"
	case p.problem != "":
		s.State = "failing"
	default:
		s.State = "ok"
	}
	s.Behind = !p.noFeed && p.now().Sub(from) > ChangesLagAlarm
	return s
}
