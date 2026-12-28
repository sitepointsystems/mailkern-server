// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	mainOrigin  = "microsoft365:shared:support@source.example"
	aliasOrigin = "microsoft365:shared:info@source.example"
	sharedName  = "microsoft365:shared"
)

func familyJob(src Source, origin string) Job {
	return Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Family: sharedName, Source: src, CatchUp: true}
}

// inboxOf is a source of one Inbox. Its bodies carry each message's Message-ID.
func inboxOf(messages ...Message) *fakeSource {
	s := newFake()
	s.folder("in", "", "Inbox", KindInbox)
	for _, m := range messages {
		s.add("in", m)
	}
	return s
}

func finish(t *testing.T, e *Engine, j Job) {
	t.Helper()
	if p, err := e.Run(ctx, j); err != nil || p.State != StateFinished {
		t.Fatalf("%s: %+v %v", j.Origin, p, err)
	}
}

// Copies inside one import are all kept, and the other address then brings neither.
func TestAFamilyKeepsTheCopiesOfOneImport(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := inboxOf(Message{ID: "a", MessageID: "<one@source.example>", Received: t0}, Message{ID: "b", MessageID: "<ONE@source.example>", Received: t0})
	finish(t, e, familyJob(src, mainOrigin))
	if got := total(t, st); got != 2 {
		t.Fatalf("%d messages, want both copies", got)
	}
	finish(t, e, familyJob(src, aliasOrigin))
	if got := total(t, st); got != 2 {
		t.Fatalf("%d messages after the other address", got)
	}
}

// Two different shared mailboxes keep their own mail: another Message-ID, second or folder is another message.
func TestAFamilyKeepsTwoMailboxesApart(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	finish(t, e, familyJob(inboxOf(Message{ID: "a", MessageID: "<one@source.example>", Received: t0}), mainOrigin))
	other := inboxOf(
		Message{ID: "x", MessageID: "<two@source.example>", Received: t0},
		Message{ID: "y", MessageID: "<one@source.example>", Received: t0.Add(time.Second)})
	other.folder("else", "", "Else", KindOther)
	other.add("else", Message{ID: "z", MessageID: "<one@source.example>", Received: t0})
	finish(t, e, familyJob(other, aliasOrigin))
	if got := total(t, st); got != 4 {
		t.Fatalf("%d messages, want 4", got)
	}
}

// Two imports of a family into one mailbox do not run at once; into two mailboxes they do.
func TestAFamilyRunsOneAtATime(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	other := store.Mailbox{Tenant: mb.Tenant, ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	j := familyJob(inboxOf(Message{ID: "a", Received: t0}), mainOrigin)
	ran := false
	j.Between = func(context.Context) error {
		if ran {
			return nil
		}
		ran = true
		if _, err := e.Run(ctx, familyJob(inboxOf(), aliasOrigin)); !errors.Is(err, ErrBusy) {
			t.Errorf("the same mailbox: %v", err)
		}
		k := familyJob(inboxOf(), aliasOrigin)
		k.Mailbox = other
		if _, err := e.Run(ctx, k); err != nil {
			t.Errorf("another mailbox: %v", err)
		}
		return nil
	}
	finish(t, e, j)
	if !ran {
		t.Fatal("nothing ran meanwhile")
	}
	finish(t, e, familyJob(inboxOf(), aliasOrigin)) // free again
}

// A damaged log ends the import: it is never guessed.
func TestADamagedFamilyLogEndsTheImport(t *testing.T) {
	for _, bad := range []string{`{"q":1}`, `{"o":"short","k":"0123456789abcdef0123456789abcdef"}`, `{"h":"x"}`, `[]`, `{}`} {
		st := newStore(t)
		e, _ := newEngine(t, st)
		if err := st.AppendImportLog(mb, familyKey(mb, sharedName), []byte(bad+"\n")); err != nil {
			t.Fatal(err)
		}
		p, err := e.Run(ctx, familyJob(inboxOf(Message{ID: "a", Received: t0}), mainOrigin))
		if err != nil || p.State != StateFailed || p.Reason != ReasonLedgerDamaged || total(t, st) != 0 {
			t.Errorf("%s: %+v %v", bad, p, err)
		}
	}
}

func TestPlaceOf(t *testing.T) {
	folders := []store.FolderInfo{{ID: "1", Name: "INBOX", Role: "inbox"}, {ID: "2", Name: "INBOX/Projects"},
		{ID: "3", Name: "Sendt post", Role: "sent"}, {ID: "4", Name: "Sendt post/2025"}, {ID: "5", Name: "Sendt postkort"}}
	for id, want := range map[string]string{"1": "INBOX", "2": "INBOX/Projects", "3": "Sent", "4": "Sent/2025", "5": "Sendt postkort", "9": ""} {
		if got := placeOf(folders, id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}

func TestOnlyASharedMailboxHasAFamily(t *testing.T) {
	if got := familyOf(Queued{Source: "microsoft_365", Account: "one@source.example"}); got != "" {
		t.Error(got)
	}
	if got := familyOf(Queued{Source: "microsoft_365", SharedMailbox: "support@source.example"}); got != sharedName {
		t.Error(got)
	}
}
