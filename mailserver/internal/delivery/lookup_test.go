// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"strings"
	"testing"
	"time"
)

// lookups is the bounce test's setup over a resolver whose lookups can fail (catchAllResolver's down).
func lookups(t *testing.T) (*env, catchAllResolver, *bouncer, *recorder) {
	t.Helper()
	e, r := catching(t)
	b, rec := &bouncer{}, &recorder{}
	catch := e.rewire
	e.rewire = func() {
		catch()
		e.agent.since = time.Time{}
		e.agent.SetBounces(b)
		e.agent.SetTrace(rec)
		e.store.SetQuotas(quotas{one: {Bytes: 1000}})
	}
	e.rewire()
	return e, r, b, rec
}

// #1773: a control plane that is away past the deadline expires nothing: the message stays in the spool, health and
// the log say why, and it is delivered once the control plane answers, also after a restart.
func TestAnOutagePastTheDeadlineKeepsTheMessage(t *testing.T) {
	e, r, b, rec := lookups(t)
	r.down["two@example.com"] = true
	id, _ := e.put(t, msg, rcpt("two@example.com"))
	for _, at := range []time.Duration{time.Hour, BounceAfter, BounceAfter + 10*24*time.Hour} {
		e.now = received.Add(at)
		if n := e.agent.RunOnce(); n != 0 || len(e.spool.Pending()) != 1 {
			t.Fatalf("after %s the message is gone", at)
		}
	}
	if _, has, err := e.spool.ReadBounce(id); has || err != nil {
		t.Fatalf("a recipient expired: %v", err)
	}
	if st := e.agent.Status(); st.Waiting != 1 || st.WaitingLookup != 1 || !strings.Contains(st.LastError, "cannot be looked up") || st.Bounced != 0 {
		t.Fatalf("%+v", st)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "cannot be looked up") || strings.Contains(logs, "two@example.com") {
		t.Fatalf("the log: %s", logs)
	}

	delete(r.down, "two@example.com")
	e.restart(t)
	e.rewire()
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if len(e.mailbox(t, two)) != 1 || len(e.spool.Pending()) != 0 || len(b.got()) != 0 || len(rec.bounced()) != 0 {
		t.Fatalf("not delivered after the outage: %s", e.logs)
	}
	if st := e.agent.Status(); st.WaitingLookup != 0 {
		t.Fatalf("%+v", st)
	}
}

// #1773: in one message, the unknown recipient expires as before and the one without an answer still waits.
func TestAnUnknownRecipientExpiresBesideOneWithoutAnAnswer(t *testing.T) {
	e, r, b, rec := lookups(t)
	e.res.set("sender@example.org", three)
	r.down["two@example.com"] = true
	id, _ := e.putWith(t, msg, withLogin, rcpt("gone@example.com"), rcpt("two@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 0 || len(b.got()) != 0 {
		t.Fatal("the entry went, or bounced before every recipient was done")
	}
	if record, has, err := e.spool.ReadBounce(id); err != nil || !has || !record.Has(0) || record.Has(1) {
		t.Fatalf("%+v %v %v", record, has, err)
	}
	delete(r.down, "two@example.com")
	e.now = e.now.Add(time.Hour)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 1 || calls[0].kind != "local" || strings.Count(calls[0].msg, "Final-Recipient:") != 1 || len(e.mailbox(t, two)) != 1 {
		t.Fatalf("%+v", calls)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["reason"] != "unknown_recipient" {
		t.Fatalf("%+v", ev)
	}
}

// A truly unknown recipient of an outside sender is dropped at the deadline, as before #1773.
func TestAnUnknownRecipientOfAnOutsideSenderIsDroppedAsBefore(t *testing.T) {
	e, _, b, rec := lookups(t)
	e.putWith(t, msg, withLogin, rcpt("gone@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 1 || len(b.got()) != 0 || len(e.spool.Pending()) != 0 {
		t.Fatal(e.agent.Status().LastError)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["why"] != "no_tenant" {
		t.Fatalf("%+v", ev)
	}
}

// #1773: a bounce waits while its sender's own lookup gets no answer, because the sender may have a mailbox here.
func TestABounceWaitsForTheLookupOfItsSender(t *testing.T) {
	e, r, b, _ := lookups(t)
	e.res.set("sender@example.org", two)
	r.down["sender@example.org"] = true
	e.putWith(t, msg, withLogin, rcpt("gone@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 0 || len(e.spool.Pending()) != 1 || e.agent.Status().WaitingLookup != 1 {
		t.Fatalf("dropped while the sender could not be looked up: %+v", e.agent.Status())
	}
	delete(r.down, "sender@example.org")
	e.now = e.now.Add(time.Hour)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if calls := b.got(); len(calls) != 1 || calls[0].kind != "local" {
		t.Fatalf("%+v", calls)
	}
}

// That wait ends after two days, as for a sending path that is away: the copy has expired already.
func TestABounceWhoseSenderIsNeverLookedUpGivesUpAfterTwoDays(t *testing.T) {
	e, r, b, rec := lookups(t)
	r.down["sender@example.org"] = true
	e.putWith(t, big, withLogin, rcpt("one@example.com"))
	e.now = received.Add(BounceAfter)
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("gave up at once")
	}
	e.now = received.Add(BounceAfter + bounceRetryFor)
	if n := e.agent.RunOnce(); n != 1 || len(b.got()) != 0 {
		t.Fatal(e.agent.Status().LastError)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["why"] != "unavailable" {
		t.Fatalf("%+v", ev)
	}
}
