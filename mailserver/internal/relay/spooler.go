// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dsn"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// The outbound spool's two halves in the relay (#1553, docs/MAILSERVER.md section 5, "When the control plane is
// down"). While the sending path does not answer, a message a mailbox submitted is kept in the outbound spool and the
// client gets 250 "Queued"; an API key's never is (its login is never cached, and a revoked key could not be told
// apart). Any real answer of the control plane (201, 403, 409, 413, 422, 429) still goes to the client as before.
// The Spooler hands the waiting messages over once the control plane answers again, under their own trace ids, so
// a hand-over repeated after a crash stores nothing new: the control plane answers Created: false. Every send rule
// is the control plane's and is checked again then; what it refuses, and what waits past the spool's age, is not
// sent, and the sender gets a "Not sent" report in their own Inbox.

// LocalHourCap is the most outside recipients a mailbox may put into the outbound spool in an hour (decision O4),
// or its own hourly send limit when that is lower: a stolen password cannot fill the spool while the control plane
// is away.
const LocalHourCap = 100

var (
	replySpoolFull    = smtpd.Reply{Code: 452, Status: "4.3.1", Text: "The sending service does not answer and the waiting room for outgoing mail is full; try again later"}
	replySpoolLimited = smtpd.Reply{Code: 452, Status: "4.5.3", Text: "This mailbox's send limit while the sending service does not answer is reached; try again later"}
)

// spoolMessage keeps msg (as out, with its Received field) in the outbound spool.
func (r *Relay) spoolMessage(msg smtpd.OutboundMessage, out []byte) error {
	limit := LocalHourCap
	if msg.SendLimitHour > 0 && msg.SendLimitHour < limit {
		limit = msg.SendLimitHour
	}
	account := strings.ToLower(msg.Account)
	if !r.sent.take(account, len(msg.To), limit, r.now()) {
		r.log.Info("outbound spool: the mailbox's local hourly cap is reached", "message_trace_id", msg.TraceID)
		return replySpoolLimited
	}
	e, err := r.spool.Put(spool.OutboundEntry{TraceID: msg.TraceID, Account: account, Tenant: msg.Tenant, StoreTenant: msg.StoreTenant, StoreMailbox: msg.StoreMailbox,
		From: msg.From, SentAs: msg.SentAs, To: msg.To}, out)
	switch {
	case errors.Is(err, spool.ErrOutboundFull) || errors.Is(err, spool.ErrOutboundMailboxFull):
		r.sent.give(account, len(msg.To))
		r.log.Warn("outbound spool full; message refused", "message_trace_id", msg.TraceID, "error", err.Error())
		return replySpoolFull
	case err != nil:
		r.sent.give(account, len(msg.To))
		return replyUnavailable
	}
	r.log.Info("outbound spooled", "message_trace_id", msg.TraceID, "spool_id", e.ID, "recipients", len(msg.To))
	return &smtpd.Spooled{Undo: func() {
		if err := r.spool.Remove(e.ID); err != nil {
			r.log.Error("outbound spool: the entry of a refused message was not removed", "message_trace_id", msg.TraceID, "spool_id", e.ID, "error", err.Error())
		}
		r.sent.give(account, len(msg.To))
	}}
}

// hourCounter counts the outside recipients each mailbox put into the spool in the last hour.
type hourCounter struct {
	mu   sync.Mutex
	seen map[string][]stamp
}

type stamp struct {
	at time.Time
	n  int
}

func newHourCounter() *hourCounter { return &hourCounter{seen: map[string][]stamp{}} }

// take counts n for account when the last hour's count stays within limit, and reports whether it did.
func (h *hourCounter) take(account string, n, limit int, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	kept, sum := h.seen[account][:0], 0
	for _, s := range h.seen[account] {
		if now.Sub(s.at) < time.Hour {
			kept, sum = append(kept, s), sum+s.n
		}
	}
	h.seen[account] = kept
	if sum+n > limit {
		if len(kept) == 0 {
			delete(h.seen, account)
		}
		return false
	}
	h.seen[account] = append(kept, stamp{at: now, n: n})
	return true
}

// give takes back the newest n counted for account (a message that was not spooled after all).
func (h *hourCounter) give(account string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.seen[account]; len(s) > 0 && s[len(s)-1].n == n {
		h.seen[account] = s[:len(s)-1]
	}
}

// Reporter puts a report into a mailbox here, from the null sender, through the inbound spool (the bounce mailer's
// Local).
type Reporter interface {
	Local(ctx context.Context, traceID, to string, msg []byte) error
}

// The worker's pace and waits (decisions O6 and section 4 of the plan).
const (
	drainEvery   = 100 * time.Millisecond // at most 10 hand-overs a second
	drainWorkers = 2                      // and 2 at a time
	backoffFirst = 5 * time.Second
	backoffMax   = 5 * time.Minute
	limitedWait  = 15 * time.Minute // a mailbox at its send limit (429)
	reportRetry  = time.Minute      // a report that could not be put into the Inbox
	reportGiveUp = 24 * time.Hour   // past the spool's age, how long a report is tried before the entry goes without it
	idleWait     = time.Minute
)

// Spooler hands the outbound spool's messages to the sending path: each mailbox's in the order they were spooled,
// the mailboxes in turn, at most 10 a second and 2 at a time.
type Spooler struct {
	spool    *spool.Outbound
	send     Sender
	report   Reporter
	tracer   trace.Recorder
	hostname string
	log      *slog.Logger
	now      func() time.Time
	every    time.Duration

	mu         sync.Mutex
	backoff    time.Duration
	pauseUntil time.Time
	held       map[string]time.Time // mailboxes at their send limit, until when
	wake       chan struct{}
}

// NewSpooler makes the worker. report puts the "Not sent" reports into the senders' Inboxes; tracer may be nil.
func NewSpooler(o *spool.Outbound, send Sender, report Reporter, tracer trace.Recorder, hostname string, log *slog.Logger) (*Spooler, error) {
	if o == nil || send == nil || report == nil || log == nil || hostname == "" {
		return nil, errors.New("relay: the spooler needs the spool, the sender, the reporter, the hostname and the log")
	}
	if tracer == nil {
		tracer = trace.Discard{}
	}
	return &Spooler{spool: o, send: send, report: report, tracer: tracer, hostname: hostname, log: log, now: time.Now,
		every: drainEvery, held: map[string]time.Time{}, wake: make(chan struct{}, 1)}, nil
}

// Run hands over until ctx ends.
func (s *Spooler) Run(ctx context.Context) {
	for {
		wait := s.Round(ctx)
		if ctx.Err() != nil {
			return
		}
		if wait <= 0 {
			continue
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.spool.Notify():
		case <-s.wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// Round does one round: it lets every expired message go with a report, then hands over the oldest due message of
// each mailbox. It returns how long to wait before the next round (0: at once).
func (s *Spooler) Round(ctx context.Context) time.Duration {
	now := s.now()
	s.mu.Lock()
	if now.Before(s.pauseUntil) {
		wait := s.pauseUntil.Sub(now)
		s.mu.Unlock()
		return wait
	}
	s.mu.Unlock()

	maxAge := s.spool.Config().MaxAge
	var heads []spool.OutboundEntry
	seen := map[string]bool{}
	next := now.Add(idleWait)
	for _, e := range s.spool.Entries() {
		if now.Sub(e.SpooledAt) >= maxAge {
			if e.NextAt.After(now) { // its report is tried again then
				next = minTime(next, e.NextAt)
				continue
			}
			s.expire(ctx, e)
			continue
		}
		if expires := e.SpooledAt.Add(maxAge); expires.Before(next) {
			next = expires
		}
		if seen[e.Account] {
			continue // only the oldest of a mailbox, so its mail goes out in the order it was sent
		}
		seen[e.Account] = true
		s.mu.Lock()
		until, held := s.held[e.Account]
		s.mu.Unlock()
		switch {
		case held && now.Before(until):
			if until.Before(next) {
				next = until
			}
		case e.NextAt.After(now):
			if e.NextAt.Before(next) {
				next = e.NextAt
			}
		default:
			heads = append(heads, e)
		}
	}
	if len(heads) == 0 {
		return max(next.Sub(now), time.Millisecond)
	}

	var (
		wg       sync.WaitGroup
		slots    = make(chan struct{}, drainWorkers)
		mu       sync.Mutex
		progress bool
	)
	tick := time.NewTicker(s.every)
	defer tick.Stop()
	for i, e := range heads {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
		if ctx.Err() != nil || s.paused() {
			break
		}
		slots <- struct{}{}
		wg.Add(1)
		go func(e spool.OutboundEntry) {
			defer wg.Done()
			defer func() { <-slots }()
			if s.handOver(ctx, e) {
				mu.Lock()
				progress = true
				mu.Unlock()
			}
		}(e)
	}
	wg.Wait()
	if progress {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.now().Before(s.pauseUntil) {
		return s.pauseUntil.Sub(s.now())
	}
	return max(next.Sub(s.now()), time.Millisecond)
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func (s *Spooler) paused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now().Before(s.pauseUntil)
}

// handOver hands one entry over and acts on the answer; it reports whether the entry is done with (removed).
func (s *Spooler) handOver(ctx context.Context, e spool.OutboundEntry) bool {
	msg, err := s.spool.Read(e.ID)
	if err != nil {
		return errors.Is(err, spool.ErrOutboundDamaged) // moved aside: the others go on
	}
	hctx, cancel := context.WithTimeout(ctx, controlplane.OutboundTimeout)
	res, err := s.send.Outbound(hctx, controlplane.OutboundRequest{TraceID: e.TraceID, Account: e.Account, From: e.From, SentAs: e.SentAs, To: e.To,
		Message: msg, SpooledAt: e.SpooledAt})
	cancel()
	var refused *controlplane.OutboundRefused
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusTooManyRequests:
		// the mailbox's send limit: its mail waits, the others go on
		until := s.now().Add(limitedWait)
		s.mu.Lock()
		s.held[e.Account] = until
		s.mu.Unlock()
		e.Attempts, e.NextAt, e.LastError = e.Attempts+1, until, "429 "+refused.Code
		s.update(e)
		s.log.Info("outbound spool: the mailbox's send limit is reached; its mail waits", "message_trace_id", e.TraceID, "code", refused.Code)
		return false
	case errors.As(err, &refused):
		s.log.Info("outbound spool: refused when handed over", "message_trace_id", e.TraceID, "status", refused.Status, "code", refused.Code)
		return s.notSent(ctx, e, msg, dsn.NotSent{Reason: refused.Detail, Code: refused.Code},
			trace.OutboundRefusedLater, map[string]any{"status": refused.Status, "code": refused.Code})
	case err != nil && !errors.Is(err, controlplane.ErrUnavailable):
		// a request the client will not send: it never will
		s.log.Error("outbound spool: the entry cannot be handed over", "message_trace_id", e.TraceID, "error", err.Error())
		return s.notSent(ctx, e, msg, dsn.NotSent{Reason: "the message cannot be sent"}, trace.OutboundRefusedLater, map[string]any{"status": 0, "code": "bad_request"})
	case err != nil:
		s.mu.Lock()
		s.backoff = min(max(s.backoff*2, backoffFirst), backoffMax)
		s.pauseUntil = s.now().Add(s.backoff)
		wait := s.backoff
		s.mu.Unlock()
		e.Attempts, e.NextAt, e.LastError = e.Attempts+1, s.now().Add(wait), err.Error()
		s.update(e)
		s.log.Warn("outbound spool: the sending path is still unavailable", "message_trace_id", e.TraceID, "retry_in", wait.String(), "error", err.Error())
		return false
	}
	s.mu.Lock()
	s.backoff, s.pauseUntil = 0, time.Time{}
	delete(s.held, e.Account)
	s.mu.Unlock()
	if len(res.Queued) == 0 {
		// every recipient is on the tenant's suppression list: nothing goes out, and the sender is told
		return s.notSent(ctx, e, msg, dsn.NotSent{Reason: "every recipient is on the suppression list", Code: "suppressed"},
			trace.OutboundRefusedLater, map[string]any{"status": http.StatusCreated, "code": "suppressed"})
	}
	if err := s.spool.Remove(e.ID); err != nil {
		// handed over again next round, and stored once: the control plane answers Created: false
		s.log.Error("outbound spool: a handed entry was not removed", "message_trace_id", e.TraceID, "error", err.Error())
		return false
	}
	s.record(e, trace.OutboundHanded, map[string]any{"recipients": len(e.To), "spooled": true, "queued": len(res.Queued), "suppressed": len(res.Suppressed)})
	s.log.Info("outbound handed", "message_trace_id", e.TraceID, "submission_id", res.SubmissionID, "created", res.Created, "spooled", true,
		"waited_s", int64(s.now().Sub(e.SpooledAt)/time.Second))
	return true
}

// expire lets an entry go that waited past the spool's age, with a report.
func (s *Spooler) expire(ctx context.Context, e spool.OutboundEntry) {
	msg, err := s.spool.Read(e.ID)
	if err != nil {
		return
	}
	s.log.Info("outbound spool: expired", "message_trace_id", e.TraceID, "attempts", e.Attempts)
	s.notSent(ctx, e, msg, dsn.NotSent{Expired: true, Waited: s.spool.Config().MaxAge}, trace.OutboundExpired, map[string]any{"recipients": len(e.To)})
}

// notSent puts the report into the sender's Inbox, then removes the entry and records the event. A report that
// cannot be put there keeps the entry, to try again in a minute.
func (s *Spooler) notSent(ctx context.Context, e spool.OutboundEntry, msg []byte, n dsn.NotSent, event string, data map[string]any) bool {
	n.ID = traceid.Message(traceid.New(), 1)
	n.Sender, n.Recipients, n.SpooledAt = e.Account, e.To, e.SpooledAt
	n.Subject, n.MessageID, n.Headers = headerFields(msg)
	report, err := dsn.BuildNotSent(n, s.hostname, s.now())
	if err == nil {
		err = s.report.Local(ctx, n.ID, e.Account, report)
	}
	if err != nil && s.now().Sub(e.SpooledAt) < s.spool.Config().MaxAge+reportGiveUp {
		s.log.Error("outbound spool: the report was not put into the sender's Inbox; tried again", "message_trace_id", e.TraceID, "error", err.Error())
		e.NextAt, e.LastError = s.now().Add(reportRetry), "report: "+err.Error()
		s.update(e)
		return false
	} else if err != nil {
		// a mailbox that can no longer take it (erased, or gone): the entry goes without its report
		s.log.Error("outbound spool: the report could not be put into the sender's Inbox for a day; the entry is removed", "message_trace_id", e.TraceID, "error", err.Error())
		data["report"] = "failed"
	}
	if err := s.spool.Remove(e.ID); err != nil {
		s.log.Error("outbound spool: a reported entry was not removed", "message_trace_id", e.TraceID, "error", err.Error())
		return false
	}
	data["report_trace_id"] = n.ID
	s.record(e, event, data)
	return true
}

func (s *Spooler) update(e spool.OutboundEntry) {
	if err := s.spool.Update(e); err != nil && !errors.Is(err, spool.ErrNoEntry) {
		s.log.Error("outbound spool: the entry's next attempt was not written", "message_trace_id", e.TraceID, "error", err.Error())
	}
}

// record adds the spool's last word to the message's trace, under OutboundSeq, so a repeat after a crash is the
// same event.
func (s *Spooler) record(e spool.OutboundEntry, name string, data map[string]any) {
	s.tracer.Record(trace.Event{TraceID: e.TraceID, Seq: trace.OutboundSeq, At: s.now().UTC(), Name: name, Tenant: e.Tenant, Data: data})
}

// headerFields reads a message's Subject (decoded), Message-ID and header section for the report.
func headerFields(msg []byte) (subject, messageID, headers string) {
	end := bytes.Index(msg, []byte("\r\n\r\n"))
	if end < 0 {
		end = len(msg)
	} else {
		end += 2
	}
	headers = string(msg[:end])
	m, err := mail.ReadMessage(bytes.NewReader(append(msg[:end:end], "\r\n"...)))
	if err != nil {
		return "", "", headers
	}
	subject = m.Header.Get("Subject")
	if dec, err := new(mime.WordDecoder).DecodeHeader(subject); err == nil {
		subject = dec
	}
	return subject, strings.TrimSpace(m.Header.Get("Message-Id")), headers
}
