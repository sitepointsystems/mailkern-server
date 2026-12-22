// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"mime"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dsn"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/forward"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// The forwards to an outside address (#1755, slice S3 of the plan #1718), joined: the delivery queues them here, package
// forward sends them, and what becomes of each is told to the message's trace, /healthz and, when it fails for good,
// the mailbox. Only with the control plane: a mailbox's outside address is its setting there.

// forwardAlarmFor is how long /healthz's forward alarm stays on after a forward failed for good.
const forwardAlarmFor = 24 * time.Hour

// newForwardWorker makes the sender; the tests give it a route to a mail server on loopback.
var newForwardWorker = forward.New

// localMail puts a message into a mailbox here, from the null sender (the bounce mailer's Local).
type localMail interface {
	Local(ctx context.Context, traceID, to string, msg []byte) error
}

// forwards is the delivery's queue (delivery.ForwardQueue) and the sender's observer (forward.Observer).
type forwards struct {
	spool    *spool.Forward
	worker   *forward.Worker // nil when nothing can be sent, and off says why
	off      string
	tracer   trace.Recorder
	mail     localMail
	hostname string
	log      *slog.Logger
	now      func() time.Time

	mu                    sync.Mutex
	sent, failed, skipped uint64
	lastFailed            time.Time
	failures              map[string]failure // the last day's, by reference: each is counted once and told once
}

type failure struct {
	at   time.Time
	told bool
}

// openForwards opens the forward spool next to the inbound one and makes the worker. A host name that no mail server
// would take does not stop the daemon: the forwards then wait, and /healthz says why.
func openForwards(inboundDir string, client *controlplane.Client, mail localMail, dns dnsq.Resolver, journal *trace.Journal, hostname string, log *slog.Logger) (*forwards, error) {
	sp, err := spool.NewForward(spool.DefaultForwardConfig(filepath.Join(filepath.Dir(inboundDir), "forward")), log)
	if err != nil {
		return nil, err
	}
	f := &forwards{spool: sp, tracer: trace.Discard{}, mail: mail, hostname: hostname, log: log, now: time.Now, failures: map[string]failure{}}
	if journal != nil {
		f.tracer = journal
	}
	if f.worker, err = newForwardWorker(sp, forwardTargets{client}, f, dns, hostname, log); err != nil {
		f.worker, f.off = nil, err.Error()
		log.Error("forwards to outside addresses cannot be sent; they wait", "setting", envHostname, "error", f.off)
	}
	return f, nil
}

// Run sends until ctx ends.
func (f *forwards) Run(ctx context.Context) {
	if f.worker != nil {
		f.worker.Run(ctx)
	}
}

// forwardTargets asks the control plane, never the kept answers, where a mailbox forwards its mail now.
type forwardTargets struct{ client *controlplane.Client }

// ForwardTarget is the mailbox's outside address. It is "" when the mailbox is gone, when another one has its address
// now, when its tenant is suspended, and when the control plane leaves the address out: none is set, or its domain is
// not on the operators' list.
func (t forwardTargets) ForwardTarget(ctx context.Context, m forward.Mailbox) (string, error) {
	mb, err := t.client.RecipientNow(ctx, m.Address)
	switch {
	case errors.Is(err, controlplane.ErrNotLocal) || errors.Is(err, controlplane.ErrUnknownRecipient):
		return "", nil
	case err != nil:
		return "", err
	case mb.Store.Tenant != m.StoreTenant || mb.Store.ID != m.StoreMailbox || mb.Via != controlplane.ViaMailbox || !mb.AcceptsMail:
		return "", nil
	}
	return mb.ForwardTo, nil
}

// Queue puts a forward into the spool. One the spool can never take has failed at once: the mailbox's own copy must not
// wait for it.
func (f *forwards) Queue(e spool.ForwardEntry, fields, msg []byte) (bool, error) {
	_, err := f.spool.Put(e, fields, msg)
	switch {
	case errors.Is(err, spool.ErrForwardTooLarge):
		e.Last.Reason = forward.ReasonTooLarge
	case errors.Is(err, spool.ErrForwardInvalid):
		e.Last.Reason = forward.ReasonBadAddress
	default:
		return err == nil, err
	}
	f.log.Error("forward failed: it cannot be queued", "message_trace_id", e.TraceID, "domain", e.Domain, "error", err.Error())
	return false, f.fail(context.Background(), e, msg)
}

func (f *forwards) record(e spool.ForwardEntry, slot int, name string, data map[string]any) {
	data["domain"] = e.Domain
	f.tracer.Record(trace.Event{TraceID: e.TraceID, Seq: trace.ForwardSeq(e.Rcpt, slot), At: f.now().UTC(), Name: name, Tenant: e.StoreTenant, Data: data})
}

// lastTry is what the last try gave, for an event; what it did not give is left out.
func lastTry(e spool.ForwardEntry) map[string]any {
	data := map[string]any{"attempts": e.Attempts}
	for k, v := range map[string]string{"host": e.Last.Host, "tls": e.Last.TLS, "status": e.Last.Status, "reason": e.Last.Reason} {
		if v != "" {
			data[k] = v
		}
	}
	if e.Last.Code != 0 {
		data["code"] = e.Last.Code
	}
	return data
}

// Sent is told of a forward the other server took.
func (f *forwards) Sent(e spool.ForwardEntry) {
	f.mu.Lock()
	f.sent++
	f.mu.Unlock()
	data := lastTry(e)
	data["waited_s"] = int64(f.now().Sub(e.QueuedAt) / time.Second)
	f.record(e, trace.ForwardEnd, trace.ForwardSent, data)
}

// Waiting is told after each try that did not send it.
func (f *forwards) Waiting(e spool.ForwardEntry) {
	data := lastTry(e)
	data["next_at"] = e.NextAt.UTC().Format(time.RFC3339)
	f.record(e, min(e.Attempts, trace.ForwardEnd-1), trace.ForwardWaiting, data)
}

// Skipped is told of a forward that is dropped because it is no longer allowed.
func (f *forwards) Skipped(e spool.ForwardEntry, reason string) {
	f.mu.Lock()
	f.skipped++
	f.mu.Unlock()
	f.record(e, trace.ForwardEnd, trace.ForwardSkipped, map[string]any{"reason": reason})
}

// Failed is told of a forward that failed for good, and again until it returns nil.
func (f *forwards) Failed(ctx context.Context, e spool.ForwardEntry) error {
	msg, err := f.spool.Read(e.ID)
	switch {
	case errors.Is(err, spool.ErrNoEntry):
		return nil // its mailbox was erased meanwhile
	case err != nil:
		msg = nil // the notice then names the mail by its time alone
	}
	return f.fail(ctx, e, msg)
}

// fail records and counts a failure once, and puts the notice into the mailbox. An error is a notice that is not there
// yet.
func (f *forwards) fail(ctx context.Context, e spool.ForwardEntry, msg []byte) error {
	now := f.now()
	f.mu.Lock()
	for ref, x := range f.failures {
		if now.Sub(x.at) > 2*forwardAlarmFor {
			delete(f.failures, ref)
		}
	}
	x, again := f.failures[e.Ref]
	if !again {
		x.at = now
		f.failures[e.Ref] = x
		f.failed++
		f.lastFailed = now
	}
	f.mu.Unlock()
	if x.told {
		return nil
	}
	if !again {
		f.record(e, trace.ForwardEnd, trace.ForwardFailed, lastTry(e))
	}
	n := dsn.NotForwarded{ID: traceid.Message(traceid.New(), 1), Mailbox: e.Mailbox, Domain: e.Domain, Why: whyNot(e), QueuedAt: e.QueuedAt}
	n.From, n.Subject, n.MessageID = namesOf(msg)
	notice, err := dsn.BuildNotForwarded(n, f.hostname, now)
	if err != nil {
		// it never can be written: the trace and the alarm have told the failure
		f.log.Error("the notice about a failed forward cannot be written", "message_trace_id", e.TraceID, "error", err.Error())
	} else if err := f.mail.Local(ctx, n.ID, e.Mailbox, notice); err != nil {
		return err
	}
	x.told = true
	f.mu.Lock()
	f.failures[e.Ref] = x
	f.mu.Unlock()
	return nil
}

// whyNot is the reason a forward failed, in words that end a sentence.
func whyNot(e spool.ForwardEntry) string {
	reply := ""
	if e.Last.Code != 0 {
		reply = " (" + strings.TrimSpace(strconv.Itoa(e.Last.Code)+" "+e.Last.Status) + ")"
	}
	switch e.Last.Reason {
	case forward.ReasonRefused:
		return "the receiving mail server refused it" + reply
	case forward.ReasonExpired:
		return "the receiving mail server could not take it for three days" + reply
	case forward.ReasonNoMX:
		return "the domain has no mail server"
	case forward.ReasonBadAddress:
		return "the saved outside address is not one that mail can be sent to"
	case forward.ReasonBadMessage:
		return "the message has line ends that mail servers do not accept"
	case forward.ReasonTooLarge:
		return "it is larger than can be forwarded"
	case forward.ReasonNo8Bit:
		return "it has text that the receiving mail server does not accept"
	}
	return "it could not be sent" + reply
}

// namesOf reads the From address, the Subject (decoded) and the Message-ID of a message; what cannot be read is empty.
func namesOf(msg []byte) (from, subject, messageID string) {
	end := bytes.Index(msg, []byte("\r\n\r\n"))
	if end < 0 || end > 1<<20 {
		return "", "", ""
	}
	mail, err := sieve.NewMail(bytes.NewReader(msg[:end+4]), int64(end+4))
	if err != nil {
		return "", "", ""
	}
	if a := mail.Addresses("From"); len(a) > 0 {
		from = a[0]
	}
	if s := mail.Header("Subject"); len(s) > 0 {
		subject = s[0]
		if d, err := new(mime.WordDecoder).DecodeHeader(subject); err == nil {
			subject = d
		}
	}
	if id := mail.MessageID(); id != "" {
		messageID = "<" + id + ">"
	}
	return from, subject, messageID
}

// forwardStatus is /healthz's spool.forward: what waits and the oldest of it, and since the start what was sent,
// dropped and failed. Alarm is on for a day after a failure, and while the spool's own alarm is.
type forwardStatus struct {
	spool.ForwardStatus
	Error        string `json:"error,omitempty"`
	Alarm        bool   `json:"alarm"`
	Sent         uint64 `json:"sent"`
	Skipped      uint64 `json:"skipped"`
	Failed       uint64 `json:"failed"`
	LastFailedAt string `json:"last_failed_at,omitempty"`
}

// Status reports the forwards.
func (f *forwards) Status() forwardStatus {
	st := forwardStatus{ForwardStatus: f.spool.Status()}
	f.mu.Lock()
	defer f.mu.Unlock()
	st.Error, st.Alarm = st.ForwardStatus.Error, st.ForwardStatus.Alarm
	st.Sent, st.Skipped, st.Failed = f.sent, f.skipped, f.failed
	if f.worker == nil {
		st.Error = f.off
		st.Alarm = st.Alarm || st.Files > 0
	}
	if !f.lastFailed.IsZero() {
		st.LastFailedAt = f.lastFailed.UTC().Format(time.RFC3339)
		st.Alarm = st.Alarm || f.now().Sub(f.lastFailed) < forwardAlarmFor
	}
	return st
}

// removeWaiting removes an erased mailbox's or tenant's mail from the outbound and the forward spool; either may be
// nil. It is what erasure.SetWaiting takes.
func removeWaiting(out *spool.Outbound, fwd *forwards) func(tenant, mailbox string) (int, error) {
	return func(tenant, mailbox string) (int, error) {
		n := 0
		var errs []error
		if out != nil {
			removed, err := out.RemoveStore(tenant, mailbox)
			n, errs = n+removed, append(errs, err)
		}
		if fwd != nil {
			removed, err := fwd.spool.RemoveStore(tenant, mailbox)
			n, errs = n+removed, append(errs, err)
		}
		return n, errors.Join(errs...)
	}
}
