// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package domainicons looks up the icons of the domains a tenant gets mail from, at logo.dev, with the tenant's
// own key (work item #1480, slice S2 of the plan "Mailkern: domain icons from logo.dev"; docs/MAILSERVER.md).
//
//   - Every Interval (15 minutes) the control plane lists the tenants to run for (Control.Tenants): live and
//     active, the setting on, a key logo.dev has not refused, a mail store. A tenant not listed is not run, and
//     nothing at all is sent to logo.dev for it.
//   - The domains are gathered (gather.go) and only the missing ones are asked: one without an icon or an answer,
//     one whose "no logo" is older than RetryAfter (90 days), an icon older than RefreshAfter (a year, downloaded
//     again only when its etag changed). Newest-seen first, at most MaxPerRun a run, one request at a time. A
//     domain on the tenant's own "never look up" list (Tenant.Never, #1492) is never asked, in either source.
//   - The key is asked of the control plane (Control.Key) only when there is something to ask, kept in memory for
//     that run, never logged.
//   - Source "api" (logo.dev's API, the secret key): GET /v2/account first, which is not billed. Credits below 2
//     pause the tenant until they renew; the tenant's monthly cap reached pauses it until the 1st of next month
//     (UTC). The lookups then go at most 30 a minute (APIPace), and stop before the credits left or the cap would be
//     passed. 402 pauses it until the credits renew, 401 and 403 mark the key refused, 429 waits RateLimit-Reset
//     (at most an hour) or slows down, 5xx and the network back off for 1, 2, 4 and then 6 hours.
//   - Source "cdn_test" (the owner's test mode of 2026-12-18, the publishable key): GET img.logo.dev per domain, at
//     most 60 a minute (CDNPace), the monthly cap counting requests. As the CDN answers a monogram for a domain it
//     has no logo for, which cannot be told from a logo, each domain is fetched once and again only after
//     CDNRefetchAfter (30 days).
//   - After each run the status goes back (Control.Report): the icons held, the domains without a logo, what the
//     run spent, a pause and why, a refused key, and for the API what /v2/account answered. A paused tenant is listed
//     with its pause and not run until it ends; then /v2/account is asked once more, so it resumes by itself.
//   - The icons are PNGs in the store of the key's account (store.IconStore): the CDN's JPEG is converted. They
//     stay when the setting is turned off or the key removed.
//   - One store per logo.dev account (#1498, shared.go): a tenant with its own key has its own store, as above. The
//     tenants without one that the control plane puts on the platform operator's key (Tenant.Account) are run as one
//     job on one shared store, with one cap and one pause: a domain one of them already has an icon for is not asked
//     again for another.
package domainicons

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The sources.
const (
	SourceAPI = "api"
	SourceCDN = "cdn_test"
)

// The reasons of a pause.
const (
	PauseCredits = "credits"
	PauseCap     = "cap"
	PauseRate    = "rate"
	PauseBackoff = "backoff"
)

// The accounts a tenant runs on (#1498): its own logo.dev key, or the platform operator's.
const (
	AccountTenant   = "tenant"
	AccountOperator = "operator"
)

// Tenant is a tenant the control plane lists for the lookups. It holds no key.
type Tenant struct {
	// ID is the tenant's public id, Store its store id.
	ID, Store string
	// Account is whose logo.dev key the tenant runs on (#1498): AccountTenant (its own, and its own store) or
	// AccountOperator (the operator key, and the shared store). Source, Cap, Spent and the pause below are the
	// account's: for the operator key the same on every tenant on it.
	Account string
	Source  string
	// Cap is the monthly cap of the source (credits, or CDN requests), nil for up to what logo.dev allows; Spent is
	// what was spent of it this month (UTC).
	Cap   *int
	Spent int
	// PausedUntil is a pause still running (zero for none), and PausedReason why.
	PausedUntil  time.Time
	PausedReason string
	// Own are the tenant's own mail domains, never looked up.
	Own []string
	// Never is the tenant's own "never look up" list (#1492), set on its Domain icons page: never looked up, in
	// either source, as they are and as the domain they are registered under, as Own is.
	Never []string
}

// Report is what a run found, for the control plane.
type Report struct {
	IconsFound, WithoutLogo, Spent int
	KeyRefused                     bool
	PausedUntil                    time.Time // zero for none
	PausedReason                   string
	// Account is what /v2/account answered (the API only), nil when it was not asked.
	Account *Account
}

// Control is the control plane, for the lookups.
type Control interface {
	// Tenants lists the tenants to run for.
	Tenants(ctx context.Context) ([]Tenant, error)
	// Key is a tenant's logo.dev key for the run about to happen; ErrNoKey when it has none to run with now.
	Key(ctx context.Context, tenant string) (Key, error)
	// Report writes a run back.
	Report(ctx context.Context, tenant string, r Report) error
	// OperatorKey is the platform operator's logo.dev key for the run about to happen (#1498); ErrNoKey when there is
	// none to run with now.
	OperatorKey(ctx context.Context) (Key, error)
	// OperatorReport writes the operator key's run back: what it spent, its pause, a refusal, its account.
	OperatorReport(ctx context.Context, r Report) error
}

// ErrNoKey is a tenant the control plane has no key for now (it was turned off, or the key removed or refused).
var ErrNoKey = errors.New("domainicons: the tenant has no key to run with")

// Runner runs the lookups.
type Runner struct {
	control  Control
	store    *store.Store
	contacts Contacts
	client   *Client
	log      *slog.Logger

	// Interval is how often the tenants are run (15 minutes). MaxPerRun is the most lookups of a tenant in a run
	// (100). APIPace and CDNPace are the least time between two requests of a tenant (2 s, 30 a minute: a third of
	// logo.dev's smallest API limit; 1 s, 60 a minute, for the CDN). MaxConcurrent is the most tenants run at once (4).
	Interval, APIPace, CDNPace time.Duration
	MaxPerRun, MaxConcurrent   int
	// Window is how far back delivered mail counts (90 days); RetryAfter when a domain without a logo is asked again
	// (90 days), RefreshAfter when an icon is (a year), CDNRefetchAfter when the CDN is asked again for any (30 days),
	// UnusableAfter when an answer that was not taken is (30 days).
	Window, RetryAfter, RefreshAfter, CDNRefetchAfter, UnusableAfter time.Duration
	// PendingFor is how long a domain logo.dev is still indexing is asked again within a run (5 minutes); MaxWait the
	// longest wait within a run for a rate limit (1 minute: a longer one pauses the tenant), and MaxRateWait the
	// longest pause for it (1 hour).
	PendingFor, MaxWait, MaxRateWait time.Duration
	// MaxReads is the most messages read for their From field in a run of a tenant (20,000); ContactsEvery how often
	// the contacts are read (6 hours).
	MaxReads      int
	ContactsEvery time.Duration
	// Now is the clock and Sleep the wait (tests: a clock of their own, so nothing waits).
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	mu      sync.Mutex
	running map[string]bool
	// jobs are the jobs running now, by their running mark: how to stop one and when it is done (Remove, remove.go).
	jobs map[string]*jobRun
	// removeMu keeps removals one at a time. seq counts the removals done, and removed says after which a tenant's
	// store was last removed (by store id), so a tick whose list was asked for before it does not run that tenant.
	removeMu sync.Mutex
	seq      uint64
	removed  map[string]uint64
}

// jobRun is one running job: cancel stops it, done is closed once it has written what it had and ended.
type jobRun struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// NewRunner makes the lookups over the control plane and the store; contacts may be nil (no address books here).
func NewRunner(control Control, st *store.Store, contacts Contacts, client *Client, log *slog.Logger) (*Runner, error) {
	if control == nil || st == nil || client == nil || log == nil {
		return nil, errors.New("domainicons: the lookups need the control plane, a store, a client and a logger")
	}
	return &Runner{control: control, store: st, contacts: contacts, client: client, log: log,
		Interval: 15 * time.Minute, APIPace: 2 * time.Second, CDNPace: time.Second, MaxPerRun: 100, MaxConcurrent: 4,
		Window: 90 * 24 * time.Hour, RetryAfter: 90 * 24 * time.Hour, RefreshAfter: 365 * 24 * time.Hour,
		CDNRefetchAfter: 30 * 24 * time.Hour, UnusableAfter: 30 * 24 * time.Hour,
		PendingFor: 5 * time.Minute, MaxWait: time.Minute, MaxRateWait: time.Hour,
		MaxReads: 20_000, ContactsEvery: 6 * time.Hour,
		Now: time.Now, Sleep: sleep, running: map[string]bool{}, jobs: map[string]*jobRun{}, removed: map[string]uint64{}}, nil
}

// SetContacts gives the lookups the address books, once they are open; before Run.
func (r *Runner) SetContacts(c Contacts) { r.contacts = c }

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Run runs the lookups every Interval until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	for {
		r.Tick(ctx)
		if r.Sleep(ctx, r.Interval) != nil {
			return
		}
	}
}

// Tick runs every listed tenant once, at most MaxConcurrent at a time, and returns when all are done.
func (r *Runner) Tick(ctx context.Context) {
	// A tenant removed after the list was asked for (#1495) is not run from it: the list may still have its setting on.
	r.mu.Lock()
	listed := r.seq
	r.mu.Unlock()
	tenants, err := r.control.Tenants(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("domain icons: the control plane did not list the tenants", "error", err.Error())
		}
		return
	}
	// The tenants on the operator key are one job (#1498): one account, one store, one cap.
	// Each job has a context of its own, so Remove icons (#1495) can stop the one it waits for.
	type job struct {
		name string // the running mark: a tenant's store id, or sharedJob
		run  func(ctx context.Context)
	}
	var jobs []job
	var shared []Tenant
	for _, t := range tenants {
		if t.Account == AccountOperator {
			shared = append(shared, t)
			continue
		}
		jobs = append(jobs, job{t.Store, func(ctx context.Context) { r.runTenant(ctx, t) }})
	}
	if len(shared) > 0 {
		jobs = append(jobs, job{sharedJob, func(ctx context.Context) {
			r.mu.Lock()
			var still []Tenant
			for _, t := range shared {
				if r.removed[t.Store] <= listed {
					still = append(still, t)
				}
			}
			r.mu.Unlock()
			if len(still) > 0 {
				r.runShared(ctx, still)
			}
		}})
	}
	sem := make(chan struct{}, max(r.MaxConcurrent, 1))
	var wg sync.WaitGroup
	for _, j := range jobs {
		if ctx.Err() != nil {
			break
		}
		jctx, cancel := context.WithCancel(ctx)
		jr := &jobRun{cancel: cancel, done: make(chan struct{})}
		r.mu.Lock()
		// running from an earlier tick, held by a removal, or removed since the list was asked for
		busy := r.running[j.name] || r.removed[j.name] > listed
		if !busy {
			r.running[j.name] = true
			r.jobs[j.name] = jr
		}
		r.mu.Unlock()
		if busy {
			cancel()
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				cancel()
				r.mu.Lock()
				delete(r.running, j.name)
				delete(r.jobs, j.name)
				r.mu.Unlock()
				close(jr.done)
				<-sem
				wg.Done()
			}()
			j.run(jctx)
		}()
	}
	wg.Wait()
}

// sharedJob is the running mark of the operator key's job; no store id has this form.
const sharedJob = "\x00shared"

// run is one tenant's run.
type run struct {
	r      *Runner
	t      Tenant
	s      *tenantState
	key    Key
	report Report
	last   time.Time // the last request
	pace   time.Duration
	// never is the tenant's "never look up" list, as looked up (#1492). Its domains are still gathered, so taking one
	// off the list lets it be asked at the next run without waiting for new mail from it; they are only never due.
	never map[string]bool
	// icons is the store of the key's account (#1498): the tenant's own, or the shared one for the operator key; keyOf
	// asks the control plane for that key.
	icons store.IconStore
	keyOf func(ctx context.Context) (Key, error)
}

func (r *Runner) runTenant(ctx context.Context, t Tenant) {
	now := r.Now()
	if !t.PausedUntil.IsZero() && t.PausedUntil.After(now) {
		return // paused: nothing is sent until it ends
	}
	if t.Source != SourceAPI && t.Source != SourceCDN || !store.ValidStoreID(t.Store) {
		return
	}
	ids, err := r.store.MailboxIDs(t.Store)
	if err != nil || len(ids) == 0 {
		return // no mail here yet
	}
	s, err := loadState(r.store, t.Store)
	if err != nil {
		r.log.Warn("domain icons: the state cannot be read", "tenant", t.ID, "error", err.Error())
		return
	}
	if s.Account == AccountOperator {
		// Back on a key of its own (#1498): the key owner is the store owner, so what the operator key found is not
		// taken into the tenant's store. Every domain is asked again, with the tenant's key, from its own store.
		s.forgetAnswers()
		s.Account = ""
	}
	r.gather(t, s, now)
	x := &run{r: r, t: t, s: s, never: ownSet(t.Never), icons: r.store.TenantIcons(t.Store),
		keyOf: func(ctx context.Context) (Key, error) { return r.control.Key(ctx, t.ID) }}
	x.do(ctx, now)
	if err := s.save(r.store, t.Store); err != nil {
		r.log.Warn("domain icons: the state cannot be written", "tenant", t.ID, "error", err.Error())
	}
	x.report.IconsFound, x.report.WithoutLogo = s.counts()
	if err := r.control.Report(context.WithoutCancel(ctx), t.ID, x.report); err != nil {
		r.log.Warn("domain icons: the status did not reach the control plane", "tenant", t.ID, "error", err.Error())
	}
}

// gather brings a tenant's own references up to date: the domains of its mail and its contacts, never its own
// domains, and pruned.
func (r *Runner) gather(t Tenant, s *tenantState, now time.Time) {
	own := ownSet(t.Own)
	if _, err := r.gatherMail(t.Store, s, own, now); err != nil {
		r.log.Warn("domain icons: the mail cannot be read", "tenant", t.ID, "error", err.Error())
	}
	if err := r.gatherContacts(t.Store, s, own, now); err != nil {
		r.log.Warn("domain icons: the contacts cannot be read", "tenant", t.ID, "error", err.Error())
	}
	for d := range s.Domains {
		if own[d] {
			delete(s.Domains, d) // a domain the tenant took on since
		}
	}
	s.prune(now, r.Window)
}

// due are the domains to ask now, newest seen first (those only in the contacts last).
func (x *run) due(now time.Time) []string {
	r := x.r
	cut := now.Add(-r.Window).Unix()
	var out []string
	for d, rec := range x.s.Domains {
		if x.never[d] || !rec.Contact && rec.Seen < cut {
			continue
		}
		age := time.Duration(now.Unix()-rec.Checked) * time.Second
		switch {
		case rec.State == "" || rec.State == statePending:
		case rec.State == stateUnusable:
			if age < r.UnusableAfter {
				continue
			}
		case x.t.Source == SourceCDN || rec.Source == SourceCDN:
			if age < r.CDNRefetchAfter {
				continue
			}
		case rec.State == stateNoLogo:
			if age < r.RetryAfter {
				continue
			}
		case rec.State == stateFound:
			if age < r.RefreshAfter {
				continue
			}
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b string) int {
		if sa, sb := x.s.Domains[a].Seen, x.s.Domains[b].Seen; sa != sb {
			if sa > sb {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return out
}

func (x *run) pause(until time.Time, reason string) {
	x.report.PausedUntil, x.report.PausedReason = until.UTC().Truncate(time.Second), reason
}

// backoff is a run that met a failure of logo.dev or the network: 1, 2, 4 and then 6 hours.
func (x *run) backoff(now time.Time) {
	step := min(x.s.BackoffStep, 3)
	d := []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 6 * time.Hour}[step]
	x.s.BackoffStep++
	until := now.Add(d)
	x.s.BackoffUntil = until.Unix()
	x.pause(until, PauseBackoff)
}

func nextMonth(now time.Time) time.Time {
	u := now.UTC()
	return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
}

// wait keeps the pace: the least time between two requests.
func (x *run) wait(ctx context.Context) error {
	if x.last.IsZero() {
		return nil
	}
	if d := x.last.Add(x.pace).Sub(x.r.Now()); d > 0 {
		return x.r.Sleep(ctx, d)
	}
	return nil
}

func (x *run) do(ctx context.Context, now time.Time) {
	r := x.r
	if x.s.BackoffUntil > now.Unix() {
		x.pause(time.Unix(x.s.BackoffUntil, 0), PauseBackoff)
		return
	}
	due := x.due(now)
	if len(due) == 0 {
		return // nothing missing: no key is asked for and nothing is sent
	}
	capLeft := -1 // no cap
	if x.t.Cap != nil {
		capLeft = max(*x.t.Cap-x.t.Spent, 0)
		if capLeft == 0 {
			x.pause(nextMonth(now), PauseCap)
			return
		}
	}
	key, err := x.keyOf(ctx)
	switch {
	case errors.Is(err, ErrNoKey):
		return
	case err != nil:
		r.log.Warn("domain icons: the key could not be had", "tenant", x.t.ID, "error", err.Error())
		return
	case key.Empty():
		return
	}
	x.key = key
	defer func() { x.key = Key{} }()

	perLookup := 1
	budget := capLeft // what may be spent in this run, -1 for no bound
	if x.t.Source == SourceAPI {
		perLookup = 2
		x.pace = r.APIPace
		acct, res := r.client.AccountCheck(ctx, key)
		x.last = r.Now()
		if !x.answered(ctx, res, now) {
			return
		}
		x.s.BackoffStep = 0
		x.report.Account = &acct
		if acct.Remaining != nil {
			if *acct.Remaining < 2 {
				x.pause(renewal(acct, now), PauseCredits)
				return
			}
			if budget < 0 || *acct.Remaining < budget {
				budget = *acct.Remaining
			}
		}
	} else {
		x.pace = r.CDNPace
	}
	for i, d := range due {
		if i >= r.MaxPerRun || ctx.Err() != nil {
			break
		}
		if budget >= 0 && x.report.Spent+perLookup > budget {
			if capLeft >= 0 && x.report.Spent+perLookup > capLeft {
				x.pause(nextMonth(now), PauseCap)
			}
			break
		}
		if !x.lookup(ctx, d) {
			return
		}
	}
	if capLeft >= 0 && x.report.Spent >= capLeft && x.report.PausedUntil.IsZero() {
		x.pause(nextMonth(now), PauseCap)
	}
}

// renewal is when the credits come back: renews_at, else a day from now.
func renewal(a Account, now time.Time) time.Time {
	if !a.RenewsAt.IsZero() && a.RenewsAt.After(now) {
		return a.RenewsAt
	}
	return now.Add(24 * time.Hour)
}

// answered handles the outcomes that end a run; true when the run goes on.
func (x *run) answered(ctx context.Context, res Result, now time.Time) bool {
	switch res.Outcome {
	case Refused:
		x.report.KeyRefused = true
		x.r.log.Warn("domain icons: logo.dev refused the key", "tenant", x.t.ID, "source", x.t.Source)
		return false
	case Credits:
		acct, ares := x.r.client.AccountCheck(ctx, x.key)
		if ares.Outcome == Found {
			x.report.Account = &acct
		}
		x.pause(renewal(acct, x.r.Now()), PauseCredits)
		return false
	case Failed:
		x.backoff(x.r.Now())
		return false
	case Rate:
		x.pause(x.r.Now().Add(x.rateWait(res)), PauseRate)
		return false
	}
	return true
}

// rateWait is the wait after a 429: RateLimit-Reset when no request is left, else the pace doubled, with jitter;
// at most MaxRateWait.
func (x *run) rateWait(res Result) time.Duration {
	var d time.Duration
	if res.Exhausted && res.Wait > 0 {
		d = res.Wait
	} else {
		x.pace *= 2
		d = max(x.pace, res.Wait) + time.Duration(rand.Int64N(int64(x.pace)+1))
	}
	return min(d, x.r.MaxRateWait)
}

// lookup asks for one domain; false ends the run.
func (x *run) lookup(ctx context.Context, d string) bool {
	r := x.r
	rec := x.s.Domains[d]
	first := r.Now()
	for tries := 0; ; tries++ {
		if err := x.wait(ctx); err != nil {
			return false
		}
		var res Result
		etag := ""
		if rec.State == stateFound && rec.Source == SourceAPI {
			etag = rec.ETag
		}
		if x.t.Source == SourceAPI {
			res = r.client.Logo(ctx, x.key, d, etag)
		} else {
			res = r.client.CDN(ctx, x.key, d)
		}
		x.last = r.Now()
		x.report.Spent += res.Charged
		switch res.Outcome {
		case Found:
			if !res.Unchanged {
				if err := x.icons.Write(d, res.PNG); err != nil {
					r.log.Warn("domain icons: an icon cannot be written", "tenant", x.t.ID, "error", err.Error())
					return true // asked again next run
				}
			}
			x.s.BackoffStep = 0
			x.settle(rec, stateFound, res.ETag)
			return true
		case NoLogo:
			x.s.BackoffStep = 0
			if rec.State == stateFound {
				if err := x.icons.Remove(d); err != nil {
					r.log.Warn("domain icons: an icon cannot be removed", "tenant", x.t.ID, "error", err.Error())
				}
			}
			x.settle(rec, stateNoLogo, "")
			return true
		case Unusable:
			x.s.BackoffStep = 0
			if rec.State == stateFound {
				rec.Checked = r.Now().Unix() // the icon held stays
				return true
			}
			x.settle(rec, stateUnusable, "")
			return true
		case Pending:
			x.s.BackoffStep = 0
			wait := min(max(res.Wait, time.Second), r.MaxWait)
			if r.Now().Add(wait).Sub(first) > r.PendingFor {
				if rec.State != stateFound {
					rec.State, rec.Checked, rec.Source = statePending, r.Now().Unix(), x.t.Source
				}
				return true // asked again next run, not remembered as not found
			}
			if r.Sleep(ctx, wait) != nil {
				return false
			}
			continue
		case Rate:
			wait := x.rateWait(res)
			if wait <= r.MaxWait && tries < 5 {
				if r.Sleep(ctx, wait) != nil {
					return false
				}
				continue
			}
			x.pause(r.Now().Add(wait), PauseRate)
			return false
		}
		return x.answered(ctx, res, r.Now())
	}
}

func (x *run) settle(rec *domainRec, state, etag string) {
	rec.State, rec.Checked, rec.Source, rec.ETag = state, x.r.Now().Unix(), x.t.Source, etag
}
