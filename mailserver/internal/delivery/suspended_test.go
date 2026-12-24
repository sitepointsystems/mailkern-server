// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const day = 24 * time.Hour

// #1776: mail accepted before a suspension is held past the three days, counted on /healthz, and delivered when the
// suspension ends, also after a restart.
func TestSuspendedForTenDaysThenDelivered(t *testing.T) {
	e, r, b, rec := lookups(t)
	r.suspended[two.Tenant] = true
	id, _ := e.putWith(t, msg, withLogin, rcpt("two@example.com"))
	for _, at := range []time.Duration{time.Hour, BounceAfter, 10 * day} {
		e.now = received.Add(at)
		if n := e.agent.RunOnce(); n != 0 || len(e.spool.Pending()) != 1 {
			t.Fatalf("after %s the message is gone", at)
		}
	}
	if _, has, err := e.spool.ReadBounce(id); has || err != nil {
		t.Fatalf("a recipient expired: %v", err)
	}
	if st := e.agent.Status(); st.Waiting != 1 || st.WaitingSuspended != 1 || st.WaitingLookup != 0 || !strings.Contains(st.LastError, "suspended") {
		t.Fatalf("%+v", st)
	}

	delete(r.suspended, two.Tenant)
	e.restart(t)
	e.rewire()
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if len(e.mailbox(t, two)) != 1 || len(e.spool.Pending()) != 0 || len(b.got()) != 0 || len(rec.bounced()) != 0 {
		t.Fatalf("not delivered after the suspension: %s", e.logs)
	}
	if st := e.agent.Status(); st.WaitingSuspended != 0 {
		t.Fatalf("%+v", st)
	}
}

// #1776: at thirty days, and not before, a held copy expires, and a sender with a mailbox here gets the notification.
func TestSuspendedForThirtyOneDaysExpiresWithANotice(t *testing.T) {
	e, r, b, rec := lookups(t)
	e.res.set("sender@example.org", one)
	r.suspended[two.Tenant] = true
	e.putWith(t, msg, withLogin, rcpt("two@example.com"))
	e.now = received.Add(SuspendedAfter - time.Minute)
	if n := e.agent.RunOnce(); n != 0 || len(b.got()) != 0 {
		t.Fatal("expired before thirty days")
	}
	e.now = received.Add(31 * day)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 1 || calls[0].kind != "local" || calls[0].to != "sender@example.org" || !strings.Contains(calls[0].msg, "Status: 5.2.1") {
		t.Fatalf("%+v", calls)
	}
	ev := rec.bounced()
	if len(ev) != 1 || ev[0].Data["status"] != "5.2.1" || ev[0].Data["reason"] != "tenant_suspended" || ev[0].Data["sent"] != "local" || ev[0].Tenant != two.Tenant {
		t.Fatalf("%+v", ev)
	}
	if len(e.mailbox(t, two)) != 0 || len(e.spool.Pending()) != 0 || e.agent.Status().WaitingSuspended != 0 {
		t.Fatal("the entry stayed, or was delivered")
	}
}

// #1776: a sender in the suspended tenant itself still has its mailbox here, so its notification is no outside mail.
func TestASenderOfTheSuspendedTenantIsLocal(t *testing.T) {
	e, r, b, _ := lookups(t)
	e.res.set("sender@example.org", two)
	r.suspended[two.Tenant] = true
	e.putWith(t, msg, withLogin, rcpt("two@example.com"))
	e.now = received.Add(SuspendedAfter)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if calls := b.got(); len(calls) != 1 || calls[0].kind != "local" {
		t.Fatalf("%+v", calls)
	}
}

// #1776, #1779: when the control plane refuses a suspended tenant's notification for good (no verified domain, say),
// the copy goes with sent: none. TestAnOutsideSenderOfASuspendedTenantGetsOneNotice has the notification it takes.
func TestARefusedNoticeOfASuspendedTenantIsDropped(t *testing.T) {
	e, r, b, rec := lookups(t)
	r.suspended[two.Tenant] = true
	b.set(ErrBounceRefused)
	e.putWith(t, msg, withLogin, rcpt("two@example.com"))
	e.now = received.Add(SuspendedAfter)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if calls := b.got(); len(calls) != 1 || calls[0].kind != "outbound" || calls[0].account != "two@example.com" {
		t.Fatalf("%+v", calls)
	}
	if ev := rec.bounced(); len(ev) != 1 || ev[0].Data["sent"] != "none" || ev[0].Data["why"] != "refused" || ev[0].Tenant != two.Tenant {
		t.Fatalf("%+v", ev)
	}
}

// #1776: in one message the unknown recipient expires after three days as before, the held one after thirty, and the
// one notification, which names both, still has its two days to be sent.
func TestAnUnknownRecipientExpiresBesideAHeldOne(t *testing.T) {
	e, r, b, _ := lookups(t)
	e.res.set("sender@example.org", one)
	r.suspended[two.Tenant] = true
	id, _ := e.putWith(t, msg, withLogin, rcpt("gone@example.com"), rcpt("two@example.com"))
	e.now = received.Add(BounceAfter)
	e.agent.RunOnce()
	if record, has, err := e.spool.ReadBounce(id); err != nil || !has || !record.Has(0) || record.Has(1) {
		t.Fatalf("%+v %v %v", record, has, err)
	}
	if st := e.agent.Status(); st.WaitingSuspended != 1 || len(b.got()) != 0 {
		t.Fatalf("%+v", st)
	}
	b.set(errors.New("away"))
	e.now = received.Add(SuspendedAfter)
	if n := e.agent.RunOnce(); n != 0 || len(e.spool.Pending()) != 1 {
		t.Fatal("the notification was given up at the first failure")
	}
	b.set(nil)
	e.now = e.now.Add(time.Hour)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	calls := b.got()
	if len(calls) != 2 || strings.Count(calls[1].msg, "Final-Recipient:") != 2 {
		t.Fatalf("%+v", calls)
	}
}
