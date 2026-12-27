// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The continuous pull of the linked accounts (work item #1032, slice L2; docs/MAILSERVER.md section 7).
//
//   - The control plane lists the linked accounts (Control.Accounts), asked every Interval. Each active one is pulled
//     by a worker of its own into the account's own store mailbox (Account.Store), which the JMAP session of the
//     mailbox that linked it serves as a mail account of its own (Directory).
//   - A pull is the import engine's catch-up over the IMAP source (package migrate, migrate/imap), as a dedupe job:
//     every folder from where its listing stopped, the virtual folders (Gmail's All Mail, Starred, Important) left
//     out, a message in several folders (Gmail labels) stored once by its Gmail message id or its Message-ID, and
//     only the messages of the window (Account.HistoryMonths, from the day the listing began; a wider window later
//     lists again from the start). The ledger is in the store, so a restart goes on where the last pull stopped and
//     stores nothing twice.
//   - Between two pulls the worker waits in the INBOX with IDLE where the server offers it (at most IdleFor, then a
//     pull of every folder), or else PollEvery. New mail in the INBOX is pulled within moments, in other folders
//     within IdleFor or PollEvery.
//   - The password is asked of the control plane (Control.Secret) each time the worker signs in, kept in memory for
//     that connection only, never logged. A change of the account (its version) starts the worker again. An account
//     that signs in with Google (#1036) is given an access token instead, for SASL XOAUTH2: Gmail ends the connection
//     when the token does, and the worker signs in again with a new one. Once Google no longer takes the sign-in, the
//     control plane pauses the account (sign_in_again) and has no secret for it.
//   - A refused sign-in, a certificate or TLS refused, an address not on the internet, a full mailbox (quota_full: the
//     account's quota is the mailbox's), a damaged ledger or too many folders pause the account at the control plane
//     with that reason (Control.Report): a person signs in again (a new password) or makes room, then resumes it. It
//     never stops in silence. A server that cannot be reached is tried again after a backoff that doubles from
//     BaseDelay to MaxDelay; the account stays active.
//   - After each pull the two sides are made the same (slice L3, sync.go): changes at the other server to mail pulled
//     already (flags, moves, deletions) are done here, and changes made here go back to it. A change made here wakes
//     the worker, so it is there within moments. Mail sent as the linked address goes through its own SMTP (send.go).
//   - While a long pull is under way (the first one of years of mail takes hours) the sync runs between two of its
//     pages too (#1155): at the first page that ends SyncDuring or more after the pull began or the last sync during it
//     ended, so a pull of only what came since has none. It is a partial sync over the folders pulled so far, which
//     removes nothing here for a message it does not find, as it may be in a folder not listed yet, and nothing there
//     for good (syncer.sync). One that fails is logged and the pull goes on; only a fatal error (a sign-in refused)
//     or the end of the worker stops the pull.

// Account is a linked account as the control plane lists it for the pull: never its password.
type Account struct {
	// ID is the control plane's id (lnk_...).
	ID string
	// Owner is the mailbox that linked it; Store is the store mailbox its mail is kept in (the owner's tenant).
	Owner, Store store.Mailbox
	// Address is the linked mailbox's own address, the name of its JMAP account.
	Address string
	// Name is the display name of mail sent from it, "" for none.
	Name string
	// IMAP is where its mail is read, and SMTP where mail is sent through, both without the password.
	IMAP imap.Account
	SMTP SMTPAccount
	// Here is an account on this installation itself (#1840): its servers are this installation's own as they are now,
	// so its host or port may change without a new Version.
	Here bool
	// Auth is how it signs in: AuthPassword (an app password) or AuthOAuth (Google, #1036).
	Auth string
	// HistoryMonths is how far back the pull goes; 0 for all of the mail.
	HistoryMonths int
	// Active is false for a paused account: its mail is served, nothing is pulled.
	Active bool
	// Version changes with every change of the account.
	Version int
	// Quota is the allowance that the copies of all the owner mailbox's linked accounts share (#1199): the control
	// plane's limit, never more than the mailbox's own quota.
	Quota store.Quota
}

// The ways an account signs in.
const (
	AuthPassword = "password"
	AuthOAuth    = "oauth"
)

// Secret is what an account signs in with: its password, or an OAuth access token. Exactly one is set.
type Secret struct{ Password, AccessToken string }

// LogValue keeps a Secret out of the log.
func (Secret) LogValue() slog.Value { return slog.StringValue("[secret]") }

// String keeps a Secret out of any formatted text.
func (Secret) String() string { return "[secret]" }

// GoString does the same for %#v.
func (Secret) GoString() string { return "[secret]" }

// Control is the control plane, for the pull.
type Control interface {
	// Accounts lists every linked account of the installation's live mailboxes.
	Accounts(ctx context.Context) ([]Account, error)
	// Secret is an active account's password, opened, or its access token, for the sign-in about to happen.
	// ErrNoSecret when it has none (it was paused or removed meanwhile, or Google no longer takes its sign-in).
	Secret(ctx context.Context, id string) (Secret, error)
	// Report pauses an account for reason (a Fatal reason of the source, quota_full, ledger_damaged,
	// too_many_folders); the answer is whether it is still active.
	Report(ctx context.Context, id, reason string) (active bool, err error)
}

// ErrNoSecret is an account the control plane holds no password for now.
var ErrNoSecret = errors.New("linked: the account holds no password")

// The reasons the pull pauses an account with, besides the IMAP source's (sign_in_refused, certificate_refused,
// tls_unavailable, address_refused).
const (
	ReasonQuotaFull      = migrate.ReasonQuotaFull
	ReasonLedgerDamaged  = migrate.ReasonLedgerDamaged
	ReasonTooManyFolders = migrate.ReasonTooManyFolders
)

// Puller pulls the linked accounts' mail.
type Puller struct {
	control Control
	st      *store.Store
	engine  *migrate.Engine
	log     *slog.Logger

	// Interval is how often the accounts are listed (30 s); IdleFor the longest IDLE (10 minutes; RFC 2177 asks for
	// less than 29); PollEvery the wait between two pulls of a server without IDLE (1 minute). BaseDelay and MaxDelay
	// bound the backoff after a pull that failed (1 minute, 1 hour). MaxWorkers is the most accounts pulled at once
	// (DefaultMaxWorkers; the daemon's MK_MAIL_LINKED_MAX_SYNCED, #2240): each holds one connection to its server. The
	// active accounts past it wait for a place, which Status counts.
	Interval, IdleFor, PollEvery time.Duration
	BaseDelay, MaxDelay          time.Duration
	MaxWorkers                   int
	// SentGrace, ScanEvery and SyncAgain are the sync's (sync.go): how long a provider has to keep a sent message
	// itself, how often flags are read again where the server does not tell of them, and the first wait before a sync
	// that left something to do is done again.
	SentGrace, ScanEvery, SyncAgain time.Duration
	// CheckEvery is the most time a worker waits (IDLE or a poll) before it pulls and syncs again (1 minute, #1155 S2):
	// with CONDSTORE a change of flags in any folder is here within it, without it one in the Inbox; the other folders
	// are listed again every ScanEvery. 0 leaves the wait at IdleFor and PollEvery.
	CheckEvery time.Duration
	// RescanEvery is how often a folder is listed whole on a server with CONDSTORE, whose counter otherwise spares
	// that (1 hour): a server whose HIGHESTMODSEQ does not move for some change is caught within it.
	RescanEvery time.Duration
	// MinuteInbox is the largest Inbox listed whole every CheckEvery on a server without CONDSTORE (5,000 messages); a
	// larger one is listed every ScanEvery, as the other folders, so its listings do not spend the provider's daily
	// download limit.
	MinuteInbox int
	// SyncDuring is the least time between the start of a pull, or a sync during it, and the next sync during it (1
	// minute, #1155): a first pull of years of mail takes hours, and the changes at both sides go on meanwhile. The
	// sync runs at the next page after it: the time between two is SyncDuring and at most one page more. 0 is a sync
	// after every page (tests).
	SyncDuring time.Duration
	// duringHook, when set, is called between two pages of a pull before the sync there may run (tests: they hold the
	// pull there, or stand in for a sync that fails). An error from it counts as that sync's.
	duringHook func(ctx context.Context) error
	// IMAP are the source's options and SMTP those of the sending (tests); Now the clock.
	IMAP, SMTP imap.Options
	Now        func() time.Time
	// Changed is told of a mailbox whose linked accounts changed (one added, removed, paused, resumed or renamed), so
	// its open pages learn of it. It must not block.
	Changed func(owner store.Mailbox)

	// listing is held from asking for the list to having it, so an older answer never replaces a newer one
	listing sync.Mutex

	mu       sync.Mutex
	base     context.Context    // the workers' context, of the first Tick
	listed   bool               // the accounts are known
	accounts map[string]Account // by id, as last listed
	byOwner  map[store.Mailbox][]Account
	byStore  map[store.Mailbox]Account
	workers  map[string]*worker
	waiting  int                     // the active accounts the last list had no place for (status.go)
	removing map[string]bool         // the accounts being removed: not served, pulled or sent from any more
	removed  map[string]Account      // those whose copy is removed, until the start
	progress map[string]*runProgress // how far each account's pull has got (progress.go)
	wg       sync.WaitGroup

	stateMu sync.Mutex
	states  map[string]*syncState // by syncKey
}

type worker struct {
	version int
	server  imap.Account // where it reads: an account on this installation follows its host and port (#1840)
	cancel  context.CancelFunc
	wake    chan struct{} // something changed here
	done    chan struct{} // closed once it has ended
}

// DefaultMaxWorkers is the most accounts pulled at once unless the daemon's settings say otherwise (#2240).
const DefaultMaxWorkers = 500

// NewPuller makes the pull over the store.
func NewPuller(control Control, st *store.Store, log *slog.Logger) (*Puller, error) {
	if control == nil || st == nil || log == nil {
		return nil, errors.New("linked: a pull needs the control plane, a store and a logger")
	}
	p := &Puller{control: control, st: st, log: log, Interval: 30 * time.Second, IdleFor: 10 * time.Minute,
		PollEvery: time.Minute, BaseDelay: time.Minute, MaxDelay: time.Hour, MaxWorkers: DefaultMaxWorkers, Now: time.Now,
		accounts: map[string]Account{}, byOwner: map[store.Mailbox][]Account{}, byStore: map[store.Mailbox]Account{},
		workers: map[string]*worker{}, removing: map[string]bool{}, removed: map[string]Account{}, states: map[string]*syncState{}, progress: map[string]*runProgress{},
		SentGrace: sentGrace, ScanEvery: scanEvery, SyncAgain: 2 * time.Second, SyncDuring: time.Minute,
		CheckEvery: checkEvery, RescanEvery: rescanEvery, MinuteInbox: minuteInbox}
	engine, err := migrate.New(st, reporter{p}, log)
	if err != nil {
		return nil, err
	}
	p.engine = engine
	st.OnChange(func(mb store.Mailbox) { // called with the mailbox locked: nothing here may ask the store
		p.mu.Lock()
		defer p.mu.Unlock()
		if a, ok := p.byStore[mb]; ok {
			p.wakeLocked(a.ID)
		}
	})
	return p, nil
}

// wake has an account's worker pull and sync now.
func (p *Puller) wake(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wakeLocked(id)
}

func (p *Puller) wakeLocked(id string) {
	if w := p.workers[id]; w != nil {
		select {
		case w.wake <- struct{}{}:
		default: // it will look anyway
		}
	}
}

// Run lists the accounts every Interval and keeps a worker on each active one until ctx ends, then waits for them.
func (p *Puller) Run(ctx context.Context) {
	p.mu.Lock()
	p.base = ctx
	p.mu.Unlock()
	p.resumeRemovals(ctx)
	t := time.NewTicker(max(p.Interval, time.Second))
	defer t.Stop()
	for {
		p.Tick(ctx)
		select {
		case <-ctx.Done():
			p.wg.Wait()
			return
		case <-t.C:
		}
	}
}

// Wait waits for the workers Tick started (after their ctx ended).
func (p *Puller) Wait() { p.wg.Wait() }

// Tick lists the accounts once: it keeps the list for the JMAP session and the quotas, stops the workers of accounts
// that are paused, removed or changed, and starts one on each active account that has none, within MaxWorkers.
func (p *Puller) Tick(ctx context.Context) {
	p.mu.Lock()
	if p.base == nil || p.base.Err() != nil {
		p.base = ctx
	}
	p.mu.Unlock()
	p.Refresh(ctx)
}

// Refresh is Tick from a request: right after a person changed a linked account, so their session and its Identities
// are as they are now. Workers it starts live on when ctx ends.
func (p *Puller) Refresh(ctx context.Context) {
	p.listing.Lock()
	defer p.listing.Unlock()
	list, err := p.control.Accounts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("linked accounts: the list could not be read", "error", err.Error())
		}
		return
	}
	changed := p.take(list)
	if p.Changed != nil {
		for _, owner := range changed {
			p.Changed(owner)
		}
	}
}

// take makes list the accounts, and answers the mailboxes whose linked accounts changed.
func (p *Puller) take(list []Account) (changed []store.Mailbox) {
	p.mu.Lock()
	defer p.mu.Unlock()
	before, known := p.byOwner, p.listed
	defer func() {
		if !known {
			return
		}
		shown := func(a, b Account) bool {
			return a.ID == b.ID && a.Store == b.Store && a.Address == b.Address && a.Name == b.Name && a.Active == b.Active
		}
		for owner, old := range before {
			if !slices.EqualFunc(old, p.byOwner[owner], shown) {
				changed = append(changed, owner)
			}
		}
		for owner := range p.byOwner {
			if _, had := before[owner]; !had {
				changed = append(changed, owner)
			}
		}
	}()
	p.listed = true
	p.accounts = map[string]Account{}
	p.byOwner = map[store.Mailbox][]Account{}
	p.byStore = map[store.Mailbox]Account{}
	for _, a := range list {
		if _, seen := p.accounts[a.ID]; seen || !a.Owner.Valid() || !a.Store.Valid() || a.Owner == a.Store || p.removing[a.ID] || p.st.Gone(a.Store) {
			continue
		}
		p.accounts[a.ID] = a
		p.byOwner[a.Owner] = append(p.byOwner[a.Owner], a)
		p.byStore[a.Store] = a
	}
	for id, w := range p.workers {
		if a, ok := p.accounts[id]; !ok || !a.Active || a.Version != w.version || a.IMAP.Host != w.server.Host || a.IMAP.Port != w.server.Port {
			w.cancel()
			delete(p.workers, id)
		}
	}
	if p.base == nil || p.base.Err() != nil {
		return nil // not started yet, or stopped
	}
	waiting := 0
	defer func() { p.waitingLocked(waiting) }()
	for _, a := range list {
		if !a.Active || p.workers[a.ID] != nil || p.accounts[a.ID].Store != a.Store {
			continue
		}
		if len(p.workers) >= p.ceiling() {
			waiting++
			continue
		}
		wctx, cancel := context.WithCancel(p.base)
		w := &worker{version: a.Version, server: a.IMAP, cancel: cancel, wake: make(chan struct{}, 1), done: make(chan struct{})}
		p.workers[a.ID] = w
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer close(w.done)
			p.pull(wctx, a, w.wake)
			cancel()
			p.mu.Lock()
			if p.workers[a.ID] == w {
				delete(p.workers, a.ID)
			}
			p.mu.Unlock()
		}()
	}
	return nil
}

// Of lists the linked accounts of a mailbox, as last listed: the JMAP session serves each as a mail account.
func (p *Puller) Of(owner store.Mailbox) []Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Account(nil), p.byOwner[owner]...)
}

// Quota is a linked account's quota, for the store: ok is false for a store mailbox that is not a linked account's.
// The copies of all linked accounts of one mailbox, paused ones included, share it as one pool (#1199); the
// mailbox's own mail is not in it.
func (p *Puller) Quota(mb store.Mailbox) (store.Quota, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.byStore[mb]
	if !ok {
		return store.Quota{}, false
	}
	q := a.Quota
	q.Pool = nil
	for _, o := range p.byOwner[a.Owner] {
		q.Pool = append(q.Pool, o.Store)
	}
	return q, true
}

// active reports whether the account is still listed active, as the engine's reports ask.
func (p *Puller) active(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.accounts[id]
	return ok && a.Active
}

// Origin is the ledger's origin of an account's pull: its server and login, so a changed server starts a new ledger
// (and the mail pulled before stays). An account on this installation keeps its ledger when the host or the port changes
// (#1840): it is the same mailbox, and a new ledger would store all of its mail a second time. "here" has no dot, so it
// is no other server's name.
func Origin(a Account) string {
	if a.Here {
		return "linked:here/" + a.IMAP.Username
	}
	return "linked:" + a.IMAP.Name()
}

// window is the first day an account's pull takes, zero for all of the mail.
func (p *Puller) window(a Account) time.Time {
	if a.HistoryMonths <= 0 {
		return time.Time{}
	}
	return p.Now().AddDate(0, -a.HistoryMonths, 0)
}

// pull is one account's worker: sign in, pull, wait for new mail, pull again, until ctx ends or the account pauses.
func (p *Puller) pull(ctx context.Context, a Account, wake <-chan struct{}) {
	delay := max(p.BaseDelay, time.Second)
	for ctx.Err() == nil {
		again, ok := p.session(ctx, a, wake)
		if !ok {
			return // paused, or no longer to be pulled
		}
		if again {
			delay = max(p.BaseDelay, time.Second)
			continue
		}
		if !sleep(ctx, delay) {
			return
		}
		delay = min(delay*2, max(p.MaxDelay, p.BaseDelay))
	}
}

// session signs in once and pulls over that connection for as long as it lasts. again: the connection was lost
// after a pull that went well, so sign in again at once; ok false: the worker ends.
func (p *Puller) session(ctx context.Context, a Account, wake <-chan struct{}) (again, ok bool) {
	if a.Auth != AuthPassword && a.Auth != AuthOAuth {
		p.log.Warn("linked account: a sign-in this mail server does not know", "linked_account", a.ID)
		return false, false
	}
	secret, err := p.control.Secret(ctx, a.ID)
	if errors.Is(err, ErrNoSecret) {
		return false, false
	}
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("linked account: its password or access token could not be asked for", "linked_account", a.ID, "error", err.Error())
		}
		return false, ctx.Err() == nil
	}
	acct := a.IMAP
	acct.Password, acct.AccessToken = secret.Password, secret.AccessToken
	opts := p.IMAP
	opts.Since = p.window(a)
	if secret.AccessToken != "" {
		opts.Token = func(ctx context.Context) (string, error) {
			s, err := p.control.Secret(ctx, a.ID)
			return s.AccessToken, err
		}
	}
	src, err := imap.New(acct, opts)
	if err != nil {
		p.log.Warn("linked account: its server does not read", "linked_account", a.ID, "error", err.Error())
		return false, p.pause(ctx, a, "source_unavailable")
	}
	defer src.Close()
	sy, err := p.newSyncer(a, src)
	if err != nil {
		p.log.Error("linked account: its mailbox or the sync's state cannot be read", "linked_account", a.ID, "error", err.Error())
		return false, true
	}
	pulled, told := false, false
	soon := p.SyncAgain
	p.countTotal(ctx, a, src) // while it copies: the "of about" of its progress (progress.go)
	// between two pages of a long pull, a partial sync once SyncDuring has passed since the pull began or the last
	// sync during it ended (syncer.sync); a pull of only what came since is over before that
	between := func(ctx context.Context) error {
		var err error
		if p.duringHook != nil {
			err = p.duringHook(ctx)
		}
		if err == nil {
			if time.Since(sy.synced) < p.SyncDuring {
				return nil
			}
			_, err = sy.sync(ctx, true)
			sy.synced = time.Now()
			if err == nil {
				p.noted(a.ID, func(r *runProgress) { r.lastSync = p.Now() })
			}
		}
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil || migrate.FatalReason(err) != "":
			return err // the worker ends, or the account is paused (session)
		}
		// the pull does not wait for the sync: it goes on, and the sync after it, or the next one during it, does
		// what this one did not
		p.log.Warn("linked account: a sync during the pull failed; the pull goes on", "linked_account", a.ID, "error", err.Error())
		return nil
	}
	for ctx.Err() == nil {
		select { // what changed until now is read by this pull and sync
		case <-wake:
		default:
		}
		sy.synced = time.Now() // the first sync during this pull, if any, is SyncDuring into it
		// a folder renamed there is renamed here before the pull places the folders (#1155, S3a)
		if err := sy.followRenames(ctx); err != nil {
			if ctx.Err() != nil {
				return false, false
			}
			p.log.Warn("linked account: the folders renamed at the other server could not be followed now", "linked_account", a.ID, "error", err.Error())
		}
		p.noted(a.ID, func(r *runProgress) { r.begun = true })
		prog, err := p.engine.Run(ctx, migrate.Job{ID: a.ID, Mailbox: a.Store, Origin: Origin(a), Source: src, CatchUp: true, Dedupe: true, Between: between, Place: sy.place})
		if reason := migrate.FatalReason(err); reason != "" {
			p.log.Warn("linked account: the pull cannot go on", "linked_account", a.ID, "reason", reason)
			return false, p.pause(ctx, a, reason)
		}
		switch {
		case prog.State == migrate.StatePaused || prog.State == migrate.StateFailed:
			return false, false // reported (reporter): the account is paused with the reason
		case !p.active(a.ID):
			return false, false
		case errors.Is(err, migrate.ErrBusy):
			return false, true
		case err != nil && !errors.Is(err, migrate.ErrIncomplete):
			if ctx.Err() == nil {
				p.log.Warn("linked account: the pull stopped and is tried again", "linked_account", a.ID, "error", err.Error())
			}
			return pulled, ctx.Err() == nil
		}
		if err == nil {
			p.noted(a.ID, func(r *runProgress) { r.done = true }) // the pull reached the end of the mail there
		}
		if !told {
			// once a sign-in: what the server offers after it (Gmail's list shows only then), no secret in it
			told = true
			p.log.Info("linked account: its server's capabilities", "linked_account", a.ID, "capabilities", strings.Join(src.Capabilities(), " "), "condstore", src.Condstore())
		}
		more, err := sy.run(ctx)
		if reason := migrate.FatalReason(err); reason != "" {
			p.log.Warn("linked account: the sync cannot go on", "linked_account", a.ID, "reason", reason)
			return false, p.pause(ctx, a, reason)
		}
		if err != nil {
			if ctx.Err() == nil {
				p.log.Warn("linked account: the sync stopped and is tried again", "linked_account", a.ID, "error", err.Error())
			}
			return pulled, ctx.Err() == nil
		}
		p.noted(a.ID, func(r *runProgress) { r.lastSync = p.Now() })
		// a folder deleted there goes here once the sync has seen to its mail (#1155, S3a)
		if err := sy.followDeletes(); err != nil {
			p.log.Warn("linked account: the folders deleted at the other server could not be followed now", "linked_account", a.ID, "error", err.Error())
		}
		// a folder made, renamed or deleted here follows there (#1155, S3b)
		if err := sy.followHere(ctx); err != nil {
			if ctx.Err() != nil {
				return pulled, false
			}
			p.log.Warn("linked account: the folders changed here could not be followed at the other server now", "linked_account", a.ID, "error", err.Error())
		}
		pulled = true
		idle, poll := p.IdleFor, p.PollEvery
		if p.CheckEvery > 0 {
			idle, poll = min(idle, p.CheckEvery), min(poll, p.CheckEvery)
		}
		switch {
		case more: // something waits: look again after a while that doubles
			idle, poll = min(idle, soon), min(poll, soon)
			soon = min(2*soon, 2*time.Minute)
		case sy.changedHere():
			if !sleep(ctx, changeSettle) {
				return false, false
			}
			continue
		default:
			soon = p.SyncAgain
		}
		if !p.wait(ctx, src, wake, idle, poll) {
			return ctx.Err() == nil, ctx.Err() == nil
		}
		// a person who marks a few messages, or files them, is one sync
		if !sleep(ctx, changeSettle) {
			return false, false
		}
	}
	return false, false
}

// changeSettle is how long after a change here the sync starts.
const changeSettle = 300 * time.Millisecond

// wait waits for new mail, or a change here: IDLE where the server offers it, at most idle, else poll. false: the
// connection was lost (after a wait of PollEvery).
func (p *Puller) wait(ctx context.Context, src *imap.Source, wake <-chan struct{}, idle, poll time.Duration) bool {
	if src.CanIdle() {
		_, err := src.IdleOr(ctx, max(idle, time.Second), wake)
		if err == nil {
			return true
		}
		if !errors.Is(err, imap.ErrNoIdle) {
			sleep(ctx, max(p.PollEvery, time.Second)) // a server that keeps ending its IDLE is not dialled in a loop
			return false
		}
	}
	t := time.NewTimer(max(poll, time.Second))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
	case <-t.C:
	}
	return true
}

// pause asks the control plane to pause the account; ok is whether the worker goes on (it does not: a paused account
// has no worker, and one the control plane could not be told of is told again at the next pull).
func (p *Puller) pause(ctx context.Context, a Account, reason string) bool {
	_, err := p.control.Report(ctx, a.ID, reason)
	if err == nil || ctx.Err() != nil {
		return false
	}
	p.log.Warn("linked account: its pause was not reported; it is tried again", "linked_account", a.ID, "reason", reason, "error", err.Error())
	return true
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// reporter is the engine's Reporter for the pull: a pause or an end the engine decided (quota_full, ledger_damaged,
// too_many_folders) pauses the account at the control plane; every other report is answered from the list, so a
// paused or removed account stops at the next report.
type reporter struct{ p *Puller }

func (r reporter) Report(ctx context.Context, id string, prog migrate.Progress) (bool, error) {
	if prog.State == migrate.StatePaused || prog.State == migrate.StateFailed {
		reason := prog.Reason
		if reason == "" || strings.ContainsFunc(reason, func(c rune) bool { return (c < 'a' || c > 'z') && c != '_' }) {
			reason = "source_unavailable"
		}
		_, err := r.p.control.Report(ctx, id, reason)
		return false, err
	}
	return r.p.active(id), nil
}
