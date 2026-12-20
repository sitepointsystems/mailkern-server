// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// bouncer is a fake sending path for the notifications.
type bouncer struct {
	mu    sync.Mutex
	calls []bounceCall
	err   error
}

type bounceCall struct {
	kind, trace, account, to string
	msg                      string
}

func (b *bouncer) Local(_ context.Context, traceID, to string, msg []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, bounceCall{"local", traceID, "", to, string(msg)})
	return b.err
}

func (b *bouncer) Outbound(_ context.Context, traceID, account, to string, msg []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, bounceCall{"outbound", traceID, account, to, string(msg)})
	return b.err
}

func (b *bouncer) set(err error) {
	b.mu.Lock()
	b.err = err
	b.mu.Unlock()
}

func (b *bouncer) got() []bounceCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bounceCall(nil), b.calls...)
}

// recorder keeps the trace events.
type recorder struct {
	mu     sync.Mutex
	events []trace.Event
}

func (r *recorder) Record(e trace.Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recorder) bounced() []trace.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []trace.Event
	for _, e := range r.events {
		if e.Name == trace.Bounced {
			out = append(out, e)
		}
	}
	return out
}

var received = time.Date(2026, 12, 5, 17, 59, 0, 0, time.UTC)

// bounceSetup is a full mailbox one, a fake bouncer and a trace, with no grace: the deadline is receipt + 72 h.
func bounceSetup(t *testing.T) (*env, *bouncer, *recorder) {
	t.Helper()
	e := setup(t)
	b, rec := &bouncer{}, &recorder{}
	wire := func() {
		e.agent.since = time.Time{}
		e.agent.SetBounces(b)
		e.agent.SetTrace(rec)
		e.store.SetQuotas(quotas{one: {Bytes: 1000}})
	}
	wire()
	t.Cleanup(func() {})
	e.rewire = wire
	return e, b, rec
}

var big = msg + strings.Repeat("x", 1000) + "\r\n"

// a login here: the sender is authenticated
func withLogin(se *smtpd.Envelope) { se.Auth = "sender@example.org" }

func TestNoBounceBeforeThreeDaysAndOneAtThree(t *testing.T) {
	e, b, rec := bounceSetup(t)
	e.putWith(t, big, withLogin, rcpt("one@example.com"), rcpt("two@example.com"))
	e.now = received.Add(BounceAfter - time.Minute)
	e.agent.RunOnce()
	if len(b.got()) != 0 || len(e.spool.Pending()) != 1 {
		t.Fatalf("bounced before the deadline: %v", b.got())
	}
	e.now = received.Add(BounceAfter)
	e.agent.waiting = map[string]retry{}
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 1 || calls[0].kind != "outbound" || calls[0].account != "one@example.com" || calls[0].to != "sender@example.org" {
		t.Fatalf("%+v", calls)
	}
	if !strings.Contains(calls[0].msg, "Final-Recipient: rfc822; one@example.com") || strings.Contains(calls[0].msg, "two@example.com\r\nAction") ||
		!strings.Contains(calls[0].msg, "MAILER-DAEMON@example.com") {
		t.Fatalf("the notification:\n%s", calls[0].msg)
	}
	if len(e.spool.Pending()) != 0 || len(e.mailbox(t, one)) != 0 || len(e.mailbox(t, two)) != 1 {
		t.Fatal("the entry stayed, or a copy is wrong")
	}
	ev := rec.bounced()
	if len(ev) != 1 || ev[0].Data["status"] != "5.2.2" || ev[0].Data["reason"] != "mailbox_full" || ev[0].Data["sent"] != "outbound" || ev[0].Tenant != one.Tenant {
		t.Fatalf("%+v", ev)
	}
	if e.agent.Status().Bounced != 1 {
		t.Fatalf("%+v", e.agent.Status())
	}
}

func TestTheGraceCountsFromTheMarker(t *testing.T) {
	e, b, _ := bounceSetup(t)
	e.agent.since = received.Add(10 * 24 * time.Hour)
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	e.now = received.Add(11 * 24 * time.Hour)
	e.agent.RunOnce()
	if len(b.got()) != 0 {
		t.Fatal("bounced inside the grace")
	}
	e.now = e.agent.since.Add(BounceAfter)
	e.agent.waiting = map[string]retry{}
	e.agent.RunOnce()
	if len(b.got()) != 1 {
		t.Fatal("no bounce once the grace passed")
	}
}

func TestNoBounceToAnUnauthenticatedOrNullOrAutomaticSender(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*smtpd.Envelope)
		body   string
		why    string
	}{
		"unauthenticated": {nil, big, "unauthenticated_sender"},
		"null sender":     {func(se *smtpd.Envelope) { se.From = smtpd.Path{Null: true} }, big, "null_sender"},
		"automatic":       {withLogin, "Auto-Submitted: auto-replied\r\n" + big, "automatic_mail"},
		"a report":        {withLogin, "Content-Type: multipart/report; report-type=delivery-status; boundary=x\r\n" + big, "report"},
	} {
		t.Run(name, func(t *testing.T) {
			e, b, rec := bounceSetup(t)
			e.putWith(t, c.body, c.change, rcpt("one@example.com"))
			e.now = received.Add(BounceAfter)
			if n := e.agent.RunOnce(); n != 1 {
				t.Fatal(e.agent.Status().LastError)
			}
			if len(b.got()) != 0 || len(e.spool.Pending()) != 0 || len(e.mailbox(t, one)) != 0 {
				t.Fatalf("calls %v", b.got())
			}
			ev := rec.bounced()
			if len(ev) != 1 || ev[0].Data["sent"] != "none" || ev[0].Data["why"] != c.why {
				t.Fatalf("%+v", ev)
			}
		})
	}
}

func TestALocalSenderGetsItInItsInbox(t *testing.T) {
	e, b, rec := bounceSetup(t)
	e.res.set("sender@example.org", two)
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	e.now = received.Add(BounceAfter)
	e.agent.RunOnce()
	if calls := b.got(); len(calls) != 1 || calls[0].kind != "local" || calls[0].to != "sender@example.org" || !strings.Contains(calls[0].msg, "MAILER-DAEMON@mx.example.com") {
		t.Fatalf("%+v", calls)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["sent"] != "local" {
		t.Fatalf("%+v", ev)
	}
}

func TestAnUnknownRecipientBouncesWith511(t *testing.T) {
	e, b, rec := bounceSetup(t)
	e.res.set("sender@example.org", two)
	e.putWith(t, msg, withLogin, rcpt("gone@example.com"), rcpt("two@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 1 || !strings.Contains(calls[0].msg, "Status: 5.1.1") {
		t.Fatalf("%+v", calls)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["reason"] != "unknown_recipient" {
		t.Fatalf("%+v", ev)
	}
}

// A recipient past the deadline is never delivered, even when room frees before the bounce goes; a crash between
// the record and the send gives the same bounce (the same trace id) again, and one notification in the end.
func TestPastTheDeadlineIsNeverDeliveredAndARepeatIsTheSameBounce(t *testing.T) {
	e, b, _ := bounceSetup(t)
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	b.set(errors.New("the control plane is away"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 0 || len(e.spool.Pending()) != 1 {
		t.Fatal("the entry went while the bounce was not handed on")
	}
	// a restart, room in the mailbox, the sending path back
	e.restart(t)
	e.rewire()
	e.store.SetQuotas(quotas{one: {Bytes: 1 << 20}})
	b.set(nil)
	e.now = e.now.Add(time.Hour)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 2 || calls[0].trace != calls[1].trace {
		t.Fatalf("not the same bounce: %+v", calls)
	}
	if len(e.mailbox(t, one)) != 0 {
		t.Fatal("delivered after its deadline")
	}
}

func TestARefusedBounceIsDroppedAndAnAbsentPathGivesUpAfterTwoDays(t *testing.T) {
	e, b, rec := bounceSetup(t)
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	b.set(ErrBounceRefused)
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["sent"] != "none" || ev[0].Data["why"] != "refused" {
		t.Fatalf("%+v", ev)
	}

	e, b, rec = bounceSetup(t)
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	b.set(errors.New("away"))
	e.now = received.Add(BounceAfter)
	e.agent.RunOnce()
	e.now = received.Add(BounceAfter + bounceRetryFor - time.Minute)
	e.agent.waiting = map[string]retry{}
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("gave up before two days")
	}
	e.now = received.Add(BounceAfter + bounceRetryFor)
	e.agent.waiting = map[string]retry{}
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["why"] != "unavailable" {
		t.Fatalf("%+v", ev)
	}
}

func TestTheHundredAndFirstBounceInAnHourWaits(t *testing.T) {
	e, b, _ := bounceSetup(t)
	e.agent.bounceHour = received.Add(BounceAfter).Truncate(time.Hour)
	e.agent.bounceCount = map[string]int{one.Tenant: bouncesPerHour}
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 0 || len(b.got()) != 0 {
		t.Fatal("sent past the cap")
	}
	e.now = e.now.Add(time.Hour)
	e.agent.waiting = map[string]retry{}
	if n := e.agent.RunOnce(); n != 1 || len(b.got()) != 1 {
		t.Fatal("not sent in the next hour")
	}
}

// One recipient still waiting for another reason holds the bounce, which then names every expired recipient once.
func TestOneNotificationPerEntry(t *testing.T) {
	e, b, _ := bounceSetup(t)
	three := store.Mailbox{Tenant: one.Tenant, ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd"}
	e.res.set("three@example.com", three)
	e.store.SetQuotas(quotas{one: {Bytes: 1000}, three: {Bytes: 1000}})
	e.putWith(t, big, withLogin, rcpt("one@example.com"), rcpt("three@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 1 || strings.Count(calls[0].msg, "Final-Recipient:") != 2 {
		t.Fatalf("%+v", calls)
	}
}
