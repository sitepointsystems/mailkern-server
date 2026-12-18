// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package retention

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const tenant = "11111111-1111-4111-8111-111111111111"

var (
	mbA = store.Mailbox{Tenant: tenant, ID: "22222222-2222-4222-8222-222222222222"}
	mbB = store.Mailbox{Tenant: tenant, ID: "33333333-3333-4333-8333-333333333333"}
)

type fakeSource struct {
	mu    sync.Mutex
	p     Policy
	found bool
	err   error
	asked int
}

func (f *fakeSource) Policy(_ context.Context, storeTenant string) (Policy, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if storeTenant != tenant {
		return Policy{}, false, nil
	}
	return f.p, f.found, f.err
}

func (f *fakeSource) set(p Policy, found bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.p, f.found, f.err = p, found, err
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func fixture(t *testing.T, p Policy) (*Service, *store.Store, *fakeSource, *clock) {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "store"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{p: p, found: true}
	svc, err := New(st, src, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	// the store records when a message came into its folder by the real clock, so the sweep's starts there
	c := &clock{t: time.Now().UTC()}
	svc.now = c.now
	st.SetHolds(svc)
	return svc, st, src, c
}

func open(t *testing.T, st *store.Store, mb store.Mailbox) *store.Handle {
	t.Helper()
	h, err := st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func appendTo(t *testing.T, h *store.Handle, folder string, date time.Time, subject string) store.Message {
	t.Helper()
	m, err := h.Append(folder, strings.NewReader("Subject: "+subject+"\r\n\r\nbody\r\n"), date, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func folderID(t *testing.T, h *store.Handle, name string) string {
	t.Helper()
	fi, ok := h.FolderByName(name)
	if !ok {
		t.Fatalf("no folder %s", name)
	}
	return fi.ID
}

func subjects(t *testing.T, st *store.Store, h *store.Handle, folder string) []string {
	t.Helper()
	msgs, err := h.Messages(folder)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		rc, err := h.OpenMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		line, _, _ := strings.Cut(string(b), "\r\n")
		out = append(out, strings.TrimPrefix(line, "Subject: "))
	}
	return out
}

// Trash and Junk lose what has been in them longer than their days, counted from when it came in, not from the
// message's date; other folders keep everything while MailDays is 0.
func TestSweepTrashAndJunk(t *testing.T) {
	svc, st, _, c := fixture(t, Policy{TrashDays: 30, JunkDays: 7})
	h := open(t, st, mbA)
	trash, junk := folderID(t, h, "Trash"), folderID(t, h, "Junk")
	old := c.t.AddDate(-2, 0, 0)

	// an old message moved into the Trash today stays: its 30 days start now
	moved := appendTo(t, h, h.Inbox(), old, "moved today")
	if _, err := h.Move(h.Inbox(), moved.UID, trash); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, h.Inbox(), old, "old in the inbox")

	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if got := subjects(t, st, h, trash); len(got) != 1 || got[0] != "moved today" {
		t.Fatalf("trash: %v", got)
	}
	if got := subjects(t, st, h, h.Inbox()); len(got) != 1 {
		t.Fatalf("inbox: %v", got)
	}

	// 31 days on, the Trash's message is past its 30 days; Junk's after 8
	appendTo(t, h, junk, old, "spam")
	c.t = c.t.AddDate(0, 0, 8)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if got := subjects(t, st, h, junk); len(got) != 0 {
		t.Fatalf("junk: %v", got)
	}
	if got := subjects(t, st, h, trash); len(got) != 1 {
		t.Fatalf("trash after 8 days: %v", got)
	}
	c.t = c.t.AddDate(0, 0, 23)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if got := subjects(t, st, h, trash); len(got) != 0 {
		t.Fatalf("trash after 31 days: %v", got)
	}
	if got := subjects(t, st, h, h.Inbox()); len(got) != 1 {
		t.Fatalf("the inbox lost mail without MailDays: %v", got)
	}
	// nothing is on hold, so nothing was kept
	if held, _ := st.HeldMailboxes(tenant); len(held) != 0 {
		t.Fatalf("kept without a hold: %v", held)
	}
}

// #969: a message indexed before M8.3 has no time it came into its folder. In Trash and Junk its days count from the
// mailbox's first sweep, not from its date, so old mail there does not go at once; without a first sweep time it
// stays. A message with its time, and MailDays, are as before.
func TestExpiredMailFromBeforeM83(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	p := Policy{TrashDays: 30}
	legacy := store.Message{InternalDate: now.AddDate(-2, 0, 0)}
	for _, tc := range []struct {
		name  string
		first time.Time
		m     store.Message
		role  string
		want  bool
	}{
		{"first sweep today", now, legacy, "trash", false},
		{"first sweep 29 days ago", now.AddDate(0, 0, -29), legacy, "trash", false},
		{"first sweep 31 days ago", now.AddDate(0, 0, -31), legacy, "trash", true},
		{"no first sweep time", time.Time{}, legacy, "trash", false},
		{"a date after the first sweep", now.AddDate(0, 0, -40), store.Message{InternalDate: now.AddDate(0, 0, -10)}, "trash", false},
		{"with its time, 31 days in", now, store.Message{InternalDate: legacy.InternalDate, Added: now.AddDate(0, 0, -31)}, "trash", true},
		{"not trash", now.AddDate(0, 0, -400), legacy, "", false},
	} {
		if got := expired(p, tc.role, tc.m, now, tc.first); got != tc.want {
			t.Errorf("%s: expired %v, want %v", tc.name, got, tc.want)
		}
	}
	if !expired(Policy{MailDays: 365}, "trash", legacy, now, time.Time{}) {
		t.Error("MailDays counts from the date, as before")
	}
}

// #969: the first sweep keeps when it saw the mailbox; a later sweep, and a new service after a restart, read it.
func TestFirstSweepIsKept(t *testing.T) {
	svc, st, _, c := fixture(t, Policy{TrashDays: 30})
	open(t, st, mbA)
	start := c.t.Truncate(time.Second)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if got := svc.firstSweep(mbA, c.t.AddDate(0, 0, 5)); !got.Equal(start) {
		t.Fatalf("first sweep %v, want %v", got, start)
	}
	again, err := New(st, &fakeSource{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if got := again.firstSweep(mbA, c.t.AddDate(1, 0, 0)); !got.Equal(start) {
		t.Fatalf("after a restart %v, want %v", got, start)
	}
	// a mailbox the policy never asks about gets none
	svc2, st2, _, _ := fixture(t, Policy{MailDays: 30})
	open(t, st2, mbB)
	svc2.Refresh(context.Background())
	svc2.Sweep(context.Background())
	if _, err := st2.ReadSetting(mbB, clockSetting); err == nil {
		t.Fatal("a first sweep time without Trash or Junk days")
	}
}

// MailDays takes every folder's messages older than it, by their date.
func TestSweepMailDays(t *testing.T) {
	svc, st, _, c := fixture(t, Policy{MailDays: 365})
	h := open(t, st, mbA)
	archive := folderID(t, h, "Archive")
	appendTo(t, h, archive, c.t.AddDate(-2, 0, 0), "two years")
	appendTo(t, h, h.Inbox(), c.t.AddDate(0, -6, 0), "six months")
	appendTo(t, h, folderID(t, h, "Sent"), c.t.AddDate(-1, 0, -1), "a year and a day")
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if got := subjects(t, st, h, archive); len(got) != 0 {
		t.Fatalf("archive: %v", got)
	}
	if got := subjects(t, st, h, folderID(t, h, "Sent")); len(got) != 0 {
		t.Fatalf("sent: %v", got)
	}
	if got := subjects(t, st, h, h.Inbox()); len(got) != 1 {
		t.Fatalf("inbox: %v", got)
	}
}

// A mailbox on hold is swept like any other, but what it loses is kept; one not on hold in the same tenant keeps
// nothing. A tenant-wide hold holds every mailbox.
func TestHoldKeepsWhatTheSweepRemoves(t *testing.T) {
	svc, st, src, c := fixture(t, Policy{MailDays: 30, Held: map[string]bool{mbA.ID: true}})
	ha, hb := open(t, st, mbA), open(t, st, mbB)
	appendTo(t, ha, ha.Inbox(), c.t.AddDate(0, -2, 0), "held")
	appendTo(t, hb, hb.Inbox(), c.t.AddDate(0, -2, 0), "not held")
	svc.Refresh(context.Background())
	if !svc.Held(mbA) || svc.Held(mbB) {
		t.Fatal("the wrong mailbox is on hold")
	}
	svc.Sweep(context.Background())
	if got := subjects(t, st, ha, ha.Inbox()); len(got) != 0 {
		t.Fatalf("a hold stopped the retention: %v", got)
	}
	kept, _, err := st.HeldCopies(mbA)
	if err != nil || len(kept) != 1 || kept[0].Folder != "INBOX" {
		t.Fatalf("%+v %v", kept, err)
	}
	if kept, _, _ := st.HeldCopies(mbB); len(kept) != 0 {
		t.Fatalf("kept without a hold: %+v", kept)
	}

	src.set(Policy{Hold: true}, true, nil)
	svc.Refresh(context.Background())
	if !svc.Held(mbB) {
		t.Fatal("a tenant-wide hold does not hold every mailbox")
	}
}

// While the policy is unknown or stale, or no live tenant has the store, every mailbox is on hold and nothing is
// swept.
func TestUnknownMeansHeld(t *testing.T) {
	svc, st, src, c := fixture(t, Policy{MailDays: 1})
	if !svc.Held(mbA) {
		t.Fatal("not held before the first reading")
	}
	h := open(t, st, mbA)
	appendTo(t, h, h.Inbox(), c.t.AddDate(-1, 0, 0), "old")
	svc.Refresh(context.Background())
	if svc.Held(mbA) {
		t.Fatal("held after a reading that says not")
	}
	src.set(Policy{}, false, errors.New("control plane down"))
	c.t = c.t.Add(StaleAfter + time.Second)
	svc.Refresh(context.Background())
	if !svc.Held(mbA) {
		t.Fatal("not held with a stale policy")
	}
	svc.Sweep(context.Background())
	if got := subjects(t, st, h, h.Inbox()); len(got) != 1 {
		t.Fatalf("swept with a stale policy: %v", got)
	}
	src.set(Policy{MailDays: 1}, false, nil) // a store no live tenant has
	svc.Refresh(context.Background())
	if !svc.Held(mbA) {
		t.Fatal("not held without a tenant")
	}
	svc.Sweep(context.Background())
	if got := subjects(t, st, h, h.Inbox()); len(got) != 1 {
		t.Fatalf("swept without a tenant: %v", got)
	}
	// a policy out of its limits is not taken
	src.set(Policy{MailDays: -1}, true, nil)
	svc.Refresh(context.Background())
	if !svc.Held(mbA) {
		t.Fatal("a bad policy was taken")
	}
}

// A lifted hold's area goes only after the policy said for ReleaseAfter, without a break, that the mailbox is not
// on hold.
func TestReleaseAfterALiftedHold(t *testing.T) {
	svc, st, src, c := fixture(t, Policy{Held: map[string]bool{mbA.ID: true}})
	h := open(t, st, mbA)
	m := appendTo(t, h, h.Inbox(), c.t, "evidence")
	svc.Refresh(context.Background())
	if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	kept := func() int {
		k, _, _ := st.HeldCopies(mbA)
		return len(k)
	}
	src.set(Policy{}, true, nil) // lifted
	svc.Refresh(context.Background())
	svc.Sweep(context.Background()) // the wait starts
	if kept() != 1 {
		t.Fatal("released at once")
	}
	c.t = c.t.Add(12 * time.Hour)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if kept() != 1 {
		t.Fatal("released before ReleaseAfter")
	}
	// a break: the control plane could not answer once; the wait starts again
	src.set(Policy{}, true, errors.New("down"))
	svc.Refresh(context.Background())
	src.set(Policy{}, true, nil)
	svc.Refresh(context.Background())
	c.t = c.t.Add(13 * time.Hour)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if kept() != 1 {
		t.Fatal("released across a break")
	}
	// on hold again for a moment: the wait starts again too
	src.set(Policy{Hold: true}, true, nil)
	svc.Refresh(context.Background())
	src.set(Policy{}, true, nil)
	c.t = c.t.Add(25 * time.Hour)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if kept() != 1 {
		t.Fatal("released though it was on hold again")
	}
	c.t = c.t.Add(ReleaseAfter)
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if kept() != 0 {
		t.Fatal("not released after ReleaseAfter")
	}
}

// One sweep expunges at most MaxExpungePerMailbox of a mailbox; the next goes on.
func TestSweepIsBounded(t *testing.T) {
	defer func(n int) { maxExpungePerMailbox = n }(maxExpungePerMailbox)
	maxExpungePerMailbox = 20
	svc, st, _, c := fixture(t, Policy{MailDays: 1})
	h := open(t, st, mbA)
	for i := range maxExpungePerMailbox + 10 {
		appendTo(t, h, h.Inbox(), c.t.AddDate(0, 0, -2), "n"+strings.Repeat("x", i%7))
	}
	svc.Refresh(context.Background())
	svc.Sweep(context.Background())
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 10 {
		t.Fatalf("%d left", len(msgs))
	}
	svc.Sweep(context.Background())
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 0 {
		t.Fatalf("%d left", len(msgs))
	}
}

func TestPolicyValid(t *testing.T) {
	for _, p := range []Policy{{TrashDays: -1}, {JunkDays: MaxDays + 1}, {MailDays: -5}} {
		if p.Valid() {
			t.Fatalf("%+v", p)
		}
	}
	if !(Policy{TrashDays: 30, JunkDays: 30, MailDays: MaxDays}).Valid() {
		t.Fatal("a good policy is not valid")
	}
	if _, err := New(nil, nil, nil); err == nil {
		t.Fatal("made without a store")
	}
}
