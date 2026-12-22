// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package forward sends a mailbox's mail on to its one outside address, straight to the mail servers of that address's
// domain (#1718, gap G1 of the go-live plan). It is the only code in Mailkern that connects to another mail server;
// all other outgoing mail goes through the control plane's sending path.
//
// What keeps it narrow: the recipient comes only from Targets, which answers the mailbox's saved address while its
// domain is on the operators' list, and is asked again before every try. Nothing else in the package's API takes a
// recipient, the forward spool holds none, and a test fails when another package starts to use this one. Without an
// answer from Targets the forward waits.
//
// The message goes out as it is in the spool (our added fields, then the original byte for byte) with the original
// envelope sender, over TLS with a certificate that is valid for the mail server's name, and never in clear text. A
// 4xx reply, a lost connection, a DNS or a TLS problem is tried again after 1, 5, 15 and 30 minutes and then every
// hour; a 5xx reply, or three days, ends it.
//
// No log line and no error of this package holds an email address or anything of a message: the domain, the mail
// server's name, the reply code and a fixed reason are all that is told.
package forward

import (
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
)

// The limits and waits (decisions 5 and 9 of the plan).
const (
	// MaxAge is how long a forward is tried.
	MaxAge = 3 * 24 * time.Hour
	// HourCap is the most forwards a mailbox sends in an hour; what is over it waits.
	HourCap = 200
	// DomainConns is the most connections to one domain at a time.
	DomainConns = 2

	maxRunning    = 8 // tries at a time in all: each holds its message in memory
	lookupTimeout = 10 * time.Second
	pauseFirst    = 5 * time.Second // Targets does not answer
	pauseMax      = 5 * time.Minute
	repeatWait    = time.Minute    // a failure that could not be told, an entry that could not be read or removed
	tellFor       = 24 * time.Hour // how long a failure is tried to be told
	idleWait      = time.Minute
)

// retryAfter is the wait after the n-th try.
func retryAfter(n int) time.Duration {
	waits := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}
	if n >= 1 && n <= len(waits) {
		return waits[n-1]
	}
	return time.Hour
}

// SkippedNotAllowed is Skipped's reason for a mailbox that no longer forwards, or a domain no longer on the list.
const SkippedNotAllowed = "not_allowed"

// Mailbox names a forwarding mailbox: its tenant's public id, its own address and its store ids.
type Mailbox struct {
	Tenant, Address           string
	StoreTenant, StoreMailbox string
}

// Targets answers a mailbox's saved outside address, or "" when it has none or its domain is not allowed now. It must
// ask afresh every time: an error makes the forward wait, an old answer would send it.
type Targets interface {
	ForwardTarget(ctx context.Context, m Mailbox) (string, error)
}

// Observer is told what becomes of each forward; the entry's Last and Attempts say how. It is called from several
// goroutines.
type Observer interface {
	Sent(e spool.ForwardEntry)
	// Waiting: not sent, tried again at e.NextAt.
	Waiting(e spool.ForwardEntry)
	// Failed: never sent. After an error it is called again for up to a day, and after a crash it may be repeated.
	Failed(ctx context.Context, e spool.ForwardEntry) error
	// Skipped: dropped without a failure.
	Skipped(e spool.ForwardEntry, reason string)
}

// Worker sends the forward spool's messages.
type Worker struct {
	spool   *spool.Forward
	targets Targets
	tell    Observer
	send    *sender
	log     *slog.Logger
	now     func() time.Time

	mu         sync.Mutex
	running    map[string]bool // entries in work
	domains    map[string]int  // connections by domain
	sent       map[string]bool // sent, but not yet out of the spool
	hour       hourly
	pause      time.Duration // while Targets does not answer
	pauseUntil time.Time
	wake       chan struct{}
	wg         sync.WaitGroup
}

// New makes the worker; hostname is the mail host's name, given in EHLO.
func New(sp *spool.Forward, targets Targets, tell Observer, dns dnsq.Resolver, hostname string, log *slog.Logger) (*Worker, error) {
	if sp == nil || targets == nil || tell == nil || dns == nil || log == nil {
		return nil, errors.New("forward: the spool, the targets, the observer, the DNS and the log are required")
	}
	if !hostName(hostname) {
		return nil, errors.New("forward: the host name is not a full domain name")
	}
	return &Worker{spool: sp, targets: targets, tell: tell, log: log, now: time.Now,
		send:    &sender{dns: dns, hostname: hostname, port: 25, times: defaultTimeouts},
		running: map[string]bool{}, domains: map[string]int{}, sent: map[string]bool{}, hour: hourly{}, wake: make(chan struct{}, 1)}, nil
}

// Route is where a test's tries go, in the place of port 25 at a public address and the system's root certificates.
type Route struct {
	Port  uint16
	Allow func(netip.Addr) bool
	Roots *x509.CertPool
}

// SetRoute is for the daemon's own tests: a test fails when any other code calls it. Call it before Run.
func (w *Worker) SetRoute(r Route) {
	w.send.port, w.send.allow, w.send.roots = r.Port, r.Allow, r.Roots
}

// Run sends until ctx ends, and returns once every try has stopped.
func (w *Worker) Run(ctx context.Context) {
	defer w.wg.Wait()
	for ctx.Err() == nil {
		t := time.NewTimer(w.dispatch(ctx))
		select {
		case <-ctx.Done():
		case <-w.spool.Notify():
		case <-w.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// dispatch starts every try that is due and within the limits, oldest first, and returns how long until the next may
// be. A try that ends wakes Run.
func (w *Worker) dispatch(ctx context.Context) time.Duration {
	now := w.now()
	next := now.Add(idleWait)
	until := func(t time.Time) {
		if t.Before(next) {
			next = t
		}
	}
	entries := w.spool.Entries()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range entries {
		if len(w.running) >= maxRunning {
			break
		}
		if w.running[e.ID] {
			continue
		}
		if e.NextAt.After(now) {
			until(e.NextAt)
			continue
		}
		if w.sent[e.ID] || e.FailedAt != nil || expired(e, now) {
			w.start(e.ID, func() { w.settle(ctx, e.ID) })
			continue
		}
		if now.Before(w.pauseUntil) {
			until(w.pauseUntil)
			continue
		}
		if w.domains[e.Domain] >= DomainConns {
			continue
		}
		box := e.StoreTenant + "\x00" + e.StoreMailbox
		if at, ok := w.hour.take(box, now); !ok {
			until(at)
			continue
		}
		w.domains[e.Domain]++
		w.start(e.ID, func() {
			handed := w.try(ctx, e.ID, e.Domain)
			w.mu.Lock()
			defer w.mu.Unlock()
			if !handed {
				w.hour.give(box, now)
			}
			if w.domains[e.Domain]--; w.domains[e.Domain] == 0 {
				delete(w.domains, e.Domain)
			}
		})
	}
	return max(next.Sub(now), time.Millisecond)
}

// start runs f for the entry. The caller holds w.mu.
func (w *Worker) start(id string, f func()) {
	w.running[id] = true
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		f()
		w.mu.Lock()
		delete(w.running, id)
		w.mu.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}()
}

// expired: tried, and past its age. One never tried (mk-mail was down for days) still gets its one try.
func expired(e spool.ForwardEntry, now time.Time) bool {
	return e.Attempts > 0 && now.Sub(e.QueuedAt) >= MaxAge
}

// settle ends an entry that is not sent any more: one that was sent, that failed, or that is past its age.
func (w *Worker) settle(ctx context.Context, id string) {
	e, ok := w.spool.Get(id) // as it is now: the one dispatch saw may have been worked on since
	if !ok || e.NextAt.After(w.now()) {
		w.forgetSent(id)
		return
	}
	w.mu.Lock()
	sent := w.sent[id]
	w.mu.Unlock()
	switch {
	case sent:
		w.finish(e)
	case e.FailedAt != nil:
		w.failed(ctx, e)
	case expired(e, w.now()):
		e.Last.Reason = ReasonExpired
		w.fail(ctx, e)
	}
}

// try is one try at an entry whose domain has a free connection. It reports whether the message went over, for the
// hourly limit.
func (w *Worker) try(ctx context.Context, id, domain string) bool {
	e, ok := w.spool.Get(id) // as it is now, as in settle
	if !ok || e.NextAt.After(w.now()) || e.FailedAt != nil || e.Domain != domain {
		return false
	}
	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	address, err := w.targets.ForwardTarget(lctx, Mailbox{Tenant: e.Tenant, Address: e.Mailbox, StoreTenant: e.StoreTenant, StoreMailbox: e.StoreMailbox})
	cancel()
	if ctx.Err() != nil {
		return false
	}
	w.mu.Lock()
	if err != nil {
		if now := w.now(); !now.Before(w.pauseUntil) { // tries that ran together count once
			w.pause = min(max(2*w.pause, pauseFirst), pauseMax)
			w.pauseUntil = now.Add(w.pause)
		}
		wait := w.pause
		w.mu.Unlock()
		w.log.Warn("forward: whether it is still allowed cannot be checked; it waits", "message_trace_id", e.TraceID, "domain", e.Domain, "retry_in", wait.String())
		return false
	}
	w.pause, w.pauseUntil = 0, time.Time{}
	w.mu.Unlock()
	if address == "" {
		if w.finish(e) {
			w.log.Info("forward skipped", "message_trace_id", e.TraceID, "domain", e.Domain, "reason", SkippedNotAllowed)
			w.tell.Skipped(e, SkippedNotAllowed)
		}
		return false
	}
	to, ok := parseTarget(address)
	if !ok {
		e.Attempts, e.Last = e.Attempts+1, spool.ForwardTry{Reason: ReasonBadAddress}
		w.fail(ctx, e)
		return false
	}
	if to.domain != e.Domain {
		// the mailbox's address changed: this try holds a connection of the old domain, so it starts over
		e.Domain = to.domain
		w.update(e)
		return false
	}
	msg, err := w.spool.Read(id)
	if err != nil {
		if !errors.Is(err, spool.ErrForwardDamaged) && !errors.Is(err, spool.ErrNoEntry) {
			w.log.Error("forward: the message cannot be read; it waits", "message_trace_id", e.TraceID, "error", err.Error())
			e.NextAt = w.now().Add(repeatWait)
			w.update(e)
		}
		return false
	}
	o := w.send.send(ctx, to, e.From, msg)
	if ctx.Err() != nil && !o.sent {
		return o.handed // mk-mail is stopping: not a try
	}
	e.Attempts, e.Last = e.Attempts+1, o.ForwardTry
	now := w.now()
	switch {
	case o.sent:
		w.mu.Lock()
		w.sent[id] = true
		w.mu.Unlock()
		w.finish(e)
		w.log.Info("forward sent", w.attrs(e, "waited_s", int64(now.Sub(e.QueuedAt)/time.Second))...)
		w.tell.Sent(e)
	case o.final:
		w.fail(ctx, e)
	case expired(e, now):
		e.Last.Reason = ReasonExpired
		w.fail(ctx, e)
	default:
		e.NextAt = now.Add(retryAfter(e.Attempts))
		if end := e.QueuedAt.Add(MaxAge); e.NextAt.After(end) {
			e.NextAt = end
		}
		if w.update(e) {
			w.log.Info("forward waits", w.attrs(e, "retry_in", e.NextAt.Sub(now).String())...)
			w.tell.Waiting(e)
		}
	}
	return o.handed
}

func (w *Worker) attrs(e spool.ForwardEntry, more ...any) []any {
	return append([]any{"message_trace_id", e.TraceID, "domain", e.Domain, "host", e.Last.Host, "tls", e.Last.TLS,
		"code", e.Last.Code, "status", e.Last.Status, "reason", e.Last.Reason, "attempts", e.Attempts}, more...)
}

// fail ends a forward for good: that is written first, so it is never sent again, and then told.
func (w *Worker) fail(ctx context.Context, e spool.ForwardEntry) {
	now := w.now().UTC()
	e.FailedAt, e.NextAt = &now, now
	if !w.update(e) {
		return // erased meanwhile
	}
	w.log.Warn("forward failed", w.attrs(e)...)
	w.failed(ctx, e)
}

// failed tells the failure and lets the entry go. One that cannot be told is tried again for a day.
func (w *Worker) failed(ctx context.Context, e spool.ForwardEntry) {
	if err := w.tell.Failed(ctx, e); err != nil {
		if ctx.Err() != nil {
			return
		}
		if now := w.now(); now.Sub(*e.FailedAt) < tellFor {
			w.log.Error("forward: the failure could not be told; tried again", "message_trace_id", e.TraceID, "domain", e.Domain)
			e.NextAt = now.Add(repeatWait)
			w.update(e)
			return
		}
		w.log.Error("forward: the failure could not be told for a day; the forward is removed", "message_trace_id", e.TraceID, "domain", e.Domain)
	}
	w.finish(e)
}

// finish takes an entry out of the spool, and reports whether it did. One that stays (the disk) is not sent again
// while mk-mail runs.
func (w *Worker) finish(e spool.ForwardEntry) bool {
	err := w.spool.Remove(e.ID)
	if err != nil && !errors.Is(err, spool.ErrNoEntry) {
		w.log.Error("forward: the entry was not removed; tried again", "message_trace_id", e.TraceID, "error", err.Error())
		e.NextAt = w.now().Add(repeatWait)
		w.update(e)
		return false
	}
	w.forgetSent(e.ID)
	return err == nil
}

func (w *Worker) forgetSent(id string) {
	if _, ok := w.spool.Get(id); ok {
		return
	}
	w.mu.Lock()
	delete(w.sent, id)
	w.mu.Unlock()
}

// update writes the entry's state, and reports false when the entry is gone (its mailbox was erased).
func (w *Worker) update(e spool.ForwardEntry) bool {
	err := w.spool.Update(e)
	if errors.Is(err, spool.ErrNoEntry) {
		return false
	}
	if err != nil {
		w.log.Error("forward: the entry's state was not written", "message_trace_id", e.TraceID, "error", err.Error())
	}
	return true
}

// hourly counts each mailbox's forwards of the last hour.
type hourly map[string][]time.Time

// take counts one for box, or says when the next may be.
func (h hourly) take(box string, now time.Time) (time.Time, bool) {
	seen := h[box]
	for len(seen) > 0 && now.Sub(seen[0]) >= time.Hour {
		seen = seen[1:]
	}
	if len(seen) >= HourCap {
		h[box] = seen
		return seen[0].Add(time.Hour), false
	}
	h[box] = append(seen, now)
	return time.Time{}, true
}

// give takes back the one counted at at.
func (h hourly) give(box string, at time.Time) {
	for i, t := range h[box] {
		if t.Equal(at) {
			h[box] = append(append([]time.Time(nil), h[box][:i]...), h[box][i+1:]...)
			break
		}
	}
	if len(h[box]) == 0 {
		delete(h, box)
	}
}
