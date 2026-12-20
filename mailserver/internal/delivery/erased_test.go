// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// A mailbox erased while mail for it waits in the spool (#1570): its copy is dropped for good with one discarded
// event, the other recipients get theirs, and the entry goes. A mailbox closed for another reason still waits.

const testErasure = "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"

func TestMailForAnErasedMailboxIsDiscardedAndTheOthersDelivered(t *testing.T) {
	for _, quarantined := range []bool{false, true} {
		e := setup(t)
		m := &trace.Memory{}
		e.agent.SetTrace(m)
		_, se := e.putWith(t, msg, func(se *smtpd.Envelope) {
			if quarantined {
				se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 120, Hits: []spam.Hit{{Rule: "a", Score: 120}}}, Outcome: spam.Quarantine}
			}
		}, rcpt("one@example.com"), rcpt("two@example.com"))
		if err := e.store.BeginRemoval(one, store.Removal{Erase: true, Erasure: testErasure}); err != nil {
			t.Fatal(err)
		}
		if n := e.agent.RunOnce(); n != 1 {
			t.Fatalf("quarantined %v: the entry stays: %s", quarantined, e.agent.Status().LastError)
		}
		if len(e.spool.Pending()) != 0 {
			t.Fatal("the spool is not empty")
		}
		if !quarantined && len(e.mailbox(t, two)) != 1 {
			t.Fatal("the other recipient has no copy")
		}
		var discarded []trace.Event
		for _, ev := range m.Events(se.TraceID) {
			if ev.Name == trace.Discarded {
				discarded = append(discarded, ev)
			}
		}
		if len(discarded) != 1 || discarded[0].Data["reason"] != "mailbox_erased" || discarded[0].Data["mailbox"] != one.ID ||
			discarded[0].Seq != trace.DeliverySeq || discarded[0].Address != "" {
			t.Fatalf("quarantined %v: %+v", quarantined, discarded)
		}
		if !strings.Contains(e.logs.String(), "the mailbox is erased") {
			t.Error("not logged")
		}
	}
}

func TestMailForAMailboxRemovedAsACopyStillWaits(t *testing.T) {
	e := setup(t)
	owner := store.Mailbox{Tenant: one.Tenant, ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}
	if _, err := e.store.Open(owner); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Open(one); err != nil {
		t.Fatal(err)
	}
	if err := e.store.BeginRemoval(one, store.Removal{Owner: owner, Folder: "Linked"}); err != nil {
		t.Fatal(err)
	}
	e.put(t, msg, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("a copy for a removed, not erased, mailbox was dropped")
	}
	e.now = e.now.Add(time.Hour)
	if len(e.spool.Pending()) != 1 {
		t.Fatal("the entry went")
	}
}
