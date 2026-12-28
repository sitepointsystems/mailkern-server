// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The reasons the Runner ends an import with.
const (
	// ReasonIncomplete is an import whose runs kept leaving messages behind (a folder that stays full, messages the
	// source keeps failing to give), MaxAttempts runs in a row.
	ReasonIncomplete = "incomplete"
	// ReasonSourceUnavailable is a source that could not be read, MaxAttempts runs in a row.
	ReasonSourceUnavailable = "source_unavailable"
)

// Queued is an import the control plane has ready to run: queued, or running (picked up again after a restart).
type Queued struct {
	ID      string
	Source  string // the source's kind, as the control plane names it (microsoft_365)
	Mailbox store.Mailbox
	// Account is the source account, as the sign-in named it; "" when it did not.
	Account string
	// App is the app a Microsoft 365 import signed in with, which its token refresh needs; nil is the mail server's own.
	App *App
	// Contacts is an import that brings the source's contacts too, after the mail (#1147).
	Contacts bool
	// Calendar is an import that brings the source's calendars too, after the mail (#1697).
	Calendar bool
	// Notes is an import that brings the source's notes too, after the mail (#1697).
	Notes bool
	// Archive is a Microsoft 365 import that reads the Online Archive too (#1116), a Microsoft preview.
	Archive bool
	// SharedMailbox is the address of the shared mailbox a Microsoft 365 import reads (#1855), with the sign-in of
	// Account; "" is Account's own mailbox. Such an import brings the mail only.
	SharedMailbox string
}

// App is an app registered in Microsoft Entra. It is not checked here: the source's opener refuses a bad one, which
// ends that import only.
type App struct{ ClientID, Tenant string }

// Queue is where the Runner finds the imports to run: the control plane.
type Queue interface {
	Runnable(ctx context.Context) ([]Queued, error)
}

// Opener makes the source of a queued import (for Microsoft 365: its refresh token from the control plane, and the
// Graph source over it). An error that is Fatal ends the import; any other is tried again later.
type Opener func(ctx context.Context, q Queued) (Source, error)

// Runner runs the imports the control plane has ready, a few at once, each again until it pauses or ends. A run
// that stops for an error (ErrIncomplete, a source that cannot be reached) is tried again after a backoff that
// doubles from BaseDelay to MaxDelay; after MaxAttempts such runs in a row the import is ended as failed
// (ReasonIncomplete, ReasonSourceUnavailable), so a folder that stays full does not repeat for ever. A Fatal error
// ends it at once. The backoff is kept in memory: a restart of mk-mail starts it again from the first try.
type Runner struct {
	engine *Engine
	queue  Queue
	open   Opener
	log    *slog.Logger

	// Interval is how often the queue is asked (30 s unless set); Concurrent how many imports run at once (2).
	Interval   time.Duration
	Concurrent int
	// MaxAttempts runs in a row that stop for an error end the import (8); BaseDelay and MaxDelay bound the
	// backoff between them (1 minute, 1 hour).
	MaxAttempts         int
	BaseDelay, MaxDelay time.Duration
	// Now is the clock, time.Now unless set.
	Now func() time.Time

	mu     sync.Mutex
	active map[string]bool
	tries  map[string]*attempts
	wg     sync.WaitGroup
}

type attempts struct {
	n    int
	next time.Time
}

// NewRunner makes a runner over the engine.
func NewRunner(e *Engine, q Queue, open Opener, log *slog.Logger) (*Runner, error) {
	if e == nil || q == nil || open == nil || log == nil {
		return nil, errors.New("migrate: a runner needs an engine, a queue, an opener and a logger")
	}
	return &Runner{engine: e, queue: q, open: open, log: log, Interval: 30 * time.Second, Concurrent: 2, MaxAttempts: 8,
		BaseDelay: time.Minute, MaxDelay: time.Hour, Now: time.Now, active: map[string]bool{}, tries: map[string]*attempts{}}, nil
}

// Run asks the queue every Interval until ctx ends, then waits for the runs under way to stop.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(max(r.Interval, time.Second))
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			r.Wait()
			return
		case <-t.C:
		}
	}
}

// Wait waits for the runs Tick started.
func (r *Runner) Wait() { r.wg.Wait() }

// Tick asks the queue once and starts the imports that are due, within Concurrent.
func (r *Runner) Tick(ctx context.Context) {
	queued, err := r.queue.Runnable(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Warn("imports: the queue could not be read", "error", err.Error())
		}
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	listed := map[string]bool{}
	for _, q := range queued {
		listed[q.ID] = true
	}
	for id := range r.tries {
		if !listed[id] && !r.active[id] {
			delete(r.tries, id) // paused, cancelled or ended: a resume starts from the first try
		}
	}
	now := r.Now()
	for _, q := range queued {
		if len(r.active) >= max(r.Concurrent, 1) {
			return
		}
		if r.active[q.ID] {
			continue
		}
		if a := r.tries[q.ID]; a != nil && now.Before(a.next) {
			continue
		}
		r.active[q.ID] = true
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.one(ctx, q)
			r.mu.Lock()
			delete(r.active, q.ID)
			r.mu.Unlock()
		}()
	}
}

// Origin is the ledger's origin of a queued import: its source and account, so an import repeated for the same
// account stores nothing twice; without an account, the import itself. A shared mailbox's (#1855) is the mailbox and
// not who signed in, so another person can catch up. It is never the origin of an account of the same address: a
// ledger keeps the source's links to go on from, and those of a person's own mailbox (Graph's /me) would read the
// mailbox of whoever signed in.
func Origin(q Queued) string {
	kind := strings.ReplaceAll(q.Source, "_", "")
	if m := strings.ToLower(strings.TrimSpace(q.SharedMailbox)); m != "" {
		return kind + ":shared:" + m
	}
	if a := strings.ToLower(strings.TrimSpace(q.Account)); a != "" {
		return kind + ":" + a
	}
	return kind + ":import:" + q.ID
}

// familyOf is the family of a queued import (Job.Family): the shared mailboxes of a source, because two addresses can
// be one of them (#2219); "" for any other import.
func familyOf(q Queued) string {
	if strings.TrimSpace(q.SharedMailbox) == "" {
		return ""
	}
	return strings.ReplaceAll(q.Source, "_", "") + ":shared"
}

// one runs one import once and decides what comes next.
func (r *Runner) one(ctx context.Context, q Queued) {
	origin := Origin(q)
	src, err := r.open(ctx, q)
	var p Progress
	if err == nil {
		if c, ok := src.(io.Closer); ok {
			defer c.Close() // a source over a connection (IMAP) logs out after its run
		}
		p, err = r.engine.Run(ctx, Job{ID: q.ID, Mailbox: q.Mailbox, Origin: origin, Family: familyOf(q), Source: src, CatchUp: true,
			Contacts: q.Contacts, Calendar: q.Calendar, Notes: q.Notes, Account: q.Account})
	} else {
		p = r.engine.counted(q.Mailbox, origin, q)
	}
	switch {
	case err == nil:
		r.forget(q.ID)
		return
	case errors.Is(err, ErrBusy), ctx.Err() != nil:
		return
	}
	if reason := fatalReason(err); reason != "" {
		r.log.Warn("import: it cannot go on", "import", q.ID, "reason", reason, "error", err.Error())
		r.end(ctx, q, p, reason, fatalWhy(reason))
		return
	}
	reason, why := ReasonSourceUnavailable, "the source could not be read"
	if errors.Is(err, ErrIncomplete) {
		reason, why = ReasonIncomplete, "messages were left behind each time"
	} else {
		r.log.Warn("import: the run stopped and is tried again", "import", q.ID, "error", err.Error())
	}
	r.mu.Lock()
	a := r.tries[q.ID]
	if a == nil {
		a = &attempts{}
		r.tries[q.ID] = a
	}
	a.n++
	n := a.n
	a.next = r.Now().Add(r.delay(n))
	r.mu.Unlock()
	if n >= max(r.MaxAttempts, 1) {
		r.forget(q.ID)
		r.end(ctx, q, p, reason, why+" after "+strconv.Itoa(n)+" runs; the import was stopped")
	}
}

func (r *Runner) forget(id string) {
	r.mu.Lock()
	delete(r.tries, id)
	r.mu.Unlock()
}

// delay is the wait after the n-th run in a row that stopped for an error.
func (r *Runner) delay(n int) time.Duration {
	d := max(r.BaseDelay, time.Second)
	for i := 1; i < min(n, 20) && (r.MaxDelay <= 0 || d < r.MaxDelay); i++ {
		d *= 2
	}
	if r.MaxDelay > 0 {
		d = min(d, r.MaxDelay)
	}
	return d
}

// end reports an import failed with its counts.
func (r *Runner) end(ctx context.Context, q Queued, p Progress, reason, why string) {
	p.State, p.Reason, p.LastError = StateFailed, reason, why
	if _, err := r.engine.reporter.Report(ctx, q.ID, p); err != nil {
		r.log.Warn("import: its end was not reported; it is tried again", "import", q.ID, "error", err.Error())
	}
}

var reasonForm = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)

// fatalWhy is what the import's last error says when a Fatal error ended it.
func fatalWhy(reason string) string {
	switch reason {
	case "sign_in_refused":
		return "the source refused the login: start a new import with the right user name and password"
	case "mailbox_refused":
		return "the shared mailbox does not open for the person who signed in: they need full access to it, and its address must be right"
	case "certificate_refused":
		return "the source's certificate is not valid for its name; the import does not connect without one"
	case "tls_unavailable":
		return "the source does not speak TLS on this port; the import connects over TLS only"
	case "address_refused":
		return "the source's address is not on the internet; the import does not connect there"
	}
	return "the sign-in at the source is no longer valid: start a new import and sign in again"
}

// FatalReason is the reason of a Fatal error in err's chain, "" when there is none (or its reason is not a short
// code): the linked accounts' pull (package linked) pauses an account with it.
func FatalReason(err error) string { return fatalReason(err) }

// fatalReason is the reason of a Fatal error in err's chain, "" when there is none.
func fatalReason(err error) string {
	var f Fatal
	if !errors.As(err, &f) {
		return ""
	}
	if reason := f.FatalReason(); reasonForm.MatchString(reason) {
		return reason
	}
	return ""
}

// counted is the progress of an origin in a mailbox from its ledger, for a report of an import that did not run.
func (e *Engine) counted(mb store.Mailbox, origin string, q Queued) Progress {
	p := Progress{State: StateRunning}
	if led, err := openLedger(e.store, mb, origin); err == nil {
		p.Messages, p.Bytes, p.Errors = led.msgs, led.bytes, led.skipped
		p.PartMessages = led.parts
	}
	if q.Contacts {
		p.Contacts = &ContactCounts{}
		if led, err := openContactLedger(e.store, mb, origin); err == nil {
			*p.Contacts = led.counts()
		}
	}
	if q.Calendar {
		p.Calendar = &CalendarCounts{}
		if led, err := openCalendarLedger(e.store, mb, origin); err == nil {
			p.Calendar = led.counts()
		}
	}
	if q.Notes {
		p.Notes = &NoteCounts{}
		if led, err := openNoteLedger(e.store, mb, origin); err == nil {
			p.Notes = noteCounts(led)
		}
	}
	return p
}
