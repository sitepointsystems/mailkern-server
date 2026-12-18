// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// holdAll puts every mailbox on hold while on is true.
type holdAll struct{ on atomic.Bool }

func (h *holdAll) Held(Mailbox) bool { return h.on.Load() }

func (f *failFS) Link(o, n string) error {
	if err := f.step("link"); err != nil {
		return err
	}
	return f.osFS.Link(o, n)
}

var holdMailbox = Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}

func holdFixture(t *testing.T, fsys fileSystem, on bool) (*Store, *Handle, *holdAll) {
	t.Helper()
	s := newTestStore(t, fsys)
	holds := &holdAll{}
	holds.on.Store(on)
	s.SetHolds(holds)
	h, err := s.Open(holdMailbox)
	if err != nil {
		t.Fatal(err)
	}
	return s, h, holds
}

func readHeld(t *testing.T, s *Store, blob string) string {
	t.Helper()
	rc, err := s.OpenHeldCopy(holdMailbox, blob)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// On hold, an expunged message leaves its folder as always and is kept, with its folder, dates and size, where no
// client sees it; it is not counted in the quota.
func TestHoldKeepsAnExpungedMessage(t *testing.T) {
	s, h, _ := holdFixture(t, nil, true)
	date := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: kept\r\n\r\nbody\r\n"), date, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil || len(done) != 1 {
		t.Fatalf("%v %v", done, err)
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 0 {
		t.Fatalf("%+v", msgs)
	}
	if have, _ := s.Has(holdMailbox, m.Blob); have {
		t.Fatal("the message is still in the mailbox's blobs")
	}
	if _, n := h.Usage(); n != 0 {
		t.Fatalf("the kept message counts in the quota: %d", n)
	}
	held, unknown, err := s.HeldCopies(holdMailbox)
	if err != nil || unknown != 0 || len(held) != 1 {
		t.Fatalf("%+v %d %v", held, unknown, err)
	}
	c := held[0]
	if c.Blob != m.Blob || c.Folder != "INBOX" || !c.InternalDate.Equal(date) || c.Size != m.Size || c.Removed.IsZero() {
		t.Fatalf("%+v", c)
	}
	if got := readHeld(t, s, m.Blob); got != "Subject: kept\r\n\r\nbody\r\n" {
		t.Fatalf("%q", got)
	}
	if mbs, err := s.HeldMailboxes(holdMailbox.Tenant); err != nil || len(mbs) != 1 || mbs[0] != holdMailbox.ID {
		t.Fatalf("%v %v", mbs, err)
	}
}

// Without a hold, nothing is kept and no hold area is made.
func TestNoHoldKeepsNothing(t *testing.T) {
	s, h, _ := holdFixture(t, nil, false)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: gone\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	dir, _ := Path(s.root, Loc{Kind: KindHolds, Mailbox: holdMailbox})
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a hold area without a hold: %v", err)
	}
	// and a store without a HoldSource has no holds either
	s2 := newTestStore(t, nil)
	if s2.onHold(holdMailbox) {
		t.Fatal("on hold without a source")
	}
}

// A folder deleted on hold has every message kept, under the folder's name; a message moved first is kept once,
// under the folder it was last in.
func TestHoldKeepsADeletedFolder(t *testing.T) {
	s, h, _ := holdFixture(t, nil, true)
	f, err := h.CreateFolder("Projects/2026")
	if err != nil {
		t.Fatal(err)
	}
	var blobs []string
	for i := range 3 {
		m, err := h.Append(f.ID, strings.NewReader("Subject: "+strings.Repeat("x", i+1)+"\r\n\r\nb\r\n"), time.Now(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, m.Blob)
	}
	if err := h.DeleteFolder(f.ID); err != nil {
		t.Fatal(err)
	}
	held, _, err := s.HeldCopies(holdMailbox)
	if err != nil || len(held) != 3 {
		t.Fatalf("%+v %v", held, err)
	}
	for _, c := range held {
		if c.Folder != "Projects/2026" {
			t.Fatalf("%+v", c)
		}
	}
	// kept once: a message moved and then expunged again is not kept twice
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: twice\r\n\r\nb\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	trash, _ := h.FolderByName("Trash")
	moved, err := h.Move(h.Inbox(), m.UID, trash.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Expunge(trash.ID, []uint32{moved.UID}); err != nil {
		t.Fatal(err)
	}
	if held, _, _ := s.HeldCopies(holdMailbox); len(held) != 4 {
		t.Fatalf("%d kept", len(held))
	}
}

// A file system without hard links gets a copy; when the message cannot be kept at all, the removal fails and the
// message stays in its folder.
func TestHoldWithoutLinksAndWhenKeepingFails(t *testing.T) {
	ffs := &failFS{failOn: "link"}
	s, h, _ := holdFixture(t, ffs, true)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: copied\r\n\r\nb\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	if got := readHeld(t, s, m.Blob); got != "Subject: copied\r\n\r\nb\r\n" {
		t.Fatalf("%q", got)
	}

	m2, err := h.Append(h.Inbox(), strings.NewReader("Subject: stays\r\n\r\nb\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ffs.mu.Lock()
	ffs.failOn = "rename" // the link is made, the note cannot be written: the removal is refused all the same
	ffs.mu.Unlock()
	if _, err := h.Expunge(h.Inbox(), []uint32{m2.UID}); !errors.Is(err, ErrHoldFailed) {
		t.Fatalf("%v", err)
	}
	ffs.mu.Lock()
	ffs.failOn = ""
	ffs.mu.Unlock()
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 || msgs[0].Blob != m2.Blob {
		t.Fatalf("the message left its folder: %+v", msgs)
	}
	if have, _ := s.Has(holdMailbox, m2.Blob); !have {
		t.Fatal("the message's file is gone")
	}
	// tried again, it is kept and removed
	if _, err := h.Expunge(h.Inbox(), []uint32{m2.UID}); err != nil {
		t.Fatal(err)
	}
	held, _, _ := s.HeldCopies(holdMailbox)
	if len(held) != 2 {
		t.Fatalf("%+v", held)
	}
	for _, c := range held {
		if c.Folder != "INBOX" { // the note left out by the failure is written at the retry
			t.Fatalf("%+v", c)
		}
	}

	// neither a link nor a copy: the link fails and so does the copy's rename
	m3, err := h.Append(h.Inbox(), strings.NewReader("Subject: nowhere\r\n\r\nb\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.fs = linkAndCopyFail{&failFS{failOn: "link"}}
	if _, err := h.Expunge(h.Inbox(), []uint32{m3.UID}); !errors.Is(err, ErrHoldFailed) {
		t.Fatalf("%v", err)
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 || msgs[0].Blob != m3.Blob {
		t.Fatalf("the message left its folder: %+v", msgs)
	}
}

// linkAndCopyFail fails every hard link and every file it is asked to create.
type linkAndCopyFail struct{ *failFS }

func (l linkAndCopyFail) Create(string) (file, error) { return nil, errInjected }

// A folder whose index cannot be read is not deleted on hold: its messages are not known, so they cannot be kept.
func TestHoldRefusesToDeleteAnUnreadableFolder(t *testing.T) {
	s, h, _ := holdFixture(t, nil, true)
	f, err := h.CreateFolder("Broken")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(f.ID, strings.NewReader("Subject: x\r\n\r\nb\r\n"), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	logPath, _ := Path(s.root, Loc{Kind: KindLog, Mailbox: holdMailbox, Folder: f.ID})
	if err := os.WriteFile(logPath, []byte("not a journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := newStore(s.root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	holds := &holdAll{}
	holds.on.Store(true)
	s2.SetHolds(holds)
	h2, err := s2.Open(holdMailbox)
	if err != nil {
		t.Fatal(err)
	}
	if err := h2.DeleteFolder(f.ID); !errors.Is(err, ErrHoldFailed) {
		t.Fatalf("%v", err)
	}
	if _, ok := h2.FolderByName("Broken"); !ok {
		t.Fatal("the folder was deleted")
	}
	_ = h
}

// ReleaseHold does nothing while the mailbox is on hold; once it is lifted it removes what was kept, and the hold
// area with it.
func TestReleaseHold(t *testing.T) {
	s, h, holds := holdFixture(t, nil, true)
	for range 2 {
		m, err := h.Append(h.Inbox(), strings.NewReader("Subject: r\r\n\r\nb\r\n"), time.Now(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.ReleaseHold(holdMailbox); err != nil || n != 0 {
		t.Fatalf("released on hold: %d %v", n, err)
	}
	holds.on.Store(false)
	if n, err := s.ReleaseHold(holdMailbox); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	dir, _ := Path(s.root, Loc{Kind: KindHold, Mailbox: holdMailbox})
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the hold area stays: %v", err)
	}
	if n, err := s.ReleaseHold(holdMailbox); err != nil || n != 0 {
		t.Fatalf("again: %d %v", n, err)
	}
	if _, err := s.ReleaseHold(Mailbox{Tenant: "x", ID: "y"}); err == nil {
		t.Fatal("a bad mailbox was accepted")
	}
}

// What a hold kept is in the tenant's backup and comes back with a restore.
func TestBackupKeepsHeldMessages(t *testing.T) {
	s, h, _ := holdFixture(t, nil, true)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: in the backup\r\n\r\nb\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	st, err := s.BackupTenant(holdMailbox.Tenant, &buf)
	if err != nil || st.Held != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	root := filepath.Join(t.TempDir(), "restored")
	rep, err := RestoreTenant(root, bytes.NewReader(buf.Bytes()), quiet())
	if err != nil || rep.Held != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	s2, err := newStore(root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	held, _, err := s2.HeldCopies(holdMailbox)
	if err != nil || len(held) != 1 || held[0].Folder != "INBOX" {
		t.Fatalf("%+v %v", held, err)
	}
}

// The hold area's paths take ids only.
func TestHoldPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "s")
	p, err := Path(root, Loc{Kind: KindHeldCopy, Mailbox: holdMailbox, Blob: strings.Repeat("a", 32)})
	if err != nil || p != filepath.Join(root, "tenants", holdMailbox.Tenant, "holds", holdMailbox.ID, strings.Repeat("a", 32)+".eml") {
		t.Fatalf("%s %v", p, err)
	}
	for _, l := range []Loc{
		{Kind: KindHeldCopy, Mailbox: holdMailbox, Blob: "../x"},
		{Kind: KindHeldNote, Mailbox: holdMailbox, Blob: ""},
		{Kind: KindHold, Mailbox: Mailbox{Tenant: holdMailbox.Tenant, ID: ".."}},
		{Kind: KindHolds, Mailbox: Mailbox{Tenant: "../.."}},
	} {
		if _, err := Path(root, l); err == nil {
			t.Fatalf("%+v was accepted", l)
		}
	}
}

// A message records when it came into its folder: by append, and again by a move, and it survives a snapshot. A
// message from before has none, and InFolderSince falls back to its internal date.
func TestAddedIsRecorded(t *testing.T) {
	s := newTestStore(t, nil)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	h, err := s.Open(holdMailbox)
	if err != nil {
		t.Fatal(err)
	}
	date := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: a\r\n\r\nb\r\n"), date, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Added.Equal(now) || !m.InFolderSince().Equal(now) {
		t.Fatalf("%+v", m)
	}
	now = now.Add(48 * time.Hour)
	trash, _ := h.FolderByName("Trash")
	moved, err := h.Move(h.Inbox(), m.UID, trash.ID)
	if err != nil || !moved.Added.Equal(now) || !moved.InternalDate.Equal(date) {
		t.Fatalf("%+v %v", moved, err)
	}
	h.mu.Lock()
	f, _ := h.folder(trash.ID)
	err = h.snapshot(f)
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	s2, err := newStore(s.root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	h2, err := s2.Open(holdMailbox)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := h2.Messages(trash.ID)
	if err != nil || len(msgs) != 1 || !msgs[0].Added.Equal(now) {
		t.Fatalf("%+v %v", msgs, err)
	}
	old := Message{InternalDate: date}
	if !old.InFolderSince().Equal(date) {
		t.Fatal("no fallback to the internal date")
	}
}
