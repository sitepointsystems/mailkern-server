package store

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func moveFixture(t *testing.T) (*Store, *Handle, FolderInfo) {
	t.Helper()
	s := newTestStore(t, nil)
	h, err := s.Open(Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	arch, err := h.CreateFolder("Archive/2026")
	if err != nil {
		t.Fatal(err)
	}
	return s, h, arch
}

func readAll(t *testing.T, h *Handle, m Message) string {
	t.Helper()
	rc, err := h.OpenMessage(m)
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

// A moved message keeps its file, flags, keywords and date, gets the next UID of its new folder, and is gone
// from the old one; it is there after the store is opened again.
func TestMoveKeepsTheBlob(t *testing.T) {
	s, h, arch := moveFixture(t)
	date := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: a\r\n\r\nbody\r\n"), date, FlagSeen, []string{"work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(arch.ID, strings.NewReader("Subject: b\r\n\r\nother\r\n"), date, 0, nil); err != nil {
		t.Fatal(err)
	}
	before, _ := h.Status(arch.ID)
	moved, err := h.Move(h.Inbox(), m.UID, arch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if moved.Blob != m.Blob || moved.UID != before.UIDNext || moved.Flags != FlagSeen || len(moved.Keywords) != 1 || !moved.InternalDate.Equal(date) {
		t.Fatalf("%+v", moved)
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 0 {
		t.Fatalf("%+v", msgs)
	}
	if got := readAll(t, h, moved); got != "Subject: a\r\n\r\nbody\r\n" {
		t.Fatalf("%q", got)
	}
	if b, n := h.Usage(); n != 2 || b <= 0 {
		t.Fatalf("usage %d %d", b, n)
	}

	s2, err := newStore(s.root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	h2, err := s2.Open(h.mb)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := h2.Messages(arch.ID)
	if err != nil || len(msgs) != 2 || msgs[1].Blob != m.Blob {
		t.Fatalf("%+v %v", msgs, err)
	}
	if in, _ := h2.Messages(h2.Inbox()); len(in) != 0 {
		t.Fatalf("%+v", in)
	}

	// The same folder is no move; an unknown message or folder is an error.
	if same, err := h.Move(arch.ID, moved.UID, arch.ID); err != nil || same.UID != moved.UID {
		t.Fatalf("%+v %v", same, err)
	}
	if _, err := h.Move(arch.ID, 999, h.Inbox()); !errors.Is(err, ErrNoMessage) {
		t.Fatal(err)
	}
	if _, err := h.Move(arch.ID, moved.UID, "nope"); !errors.Is(err, ErrNoFolder) {
		t.Fatal(err)
	}
}

// After a crash between a move's two records the message is in both folders on one file: expunging either copy,
// or deleting its folder, leaves the file for the other.
func TestASharedBlobOutlivesOneCopy(t *testing.T) {
	_, h, arch := moveFixture(t)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: a\r\n\r\nbody\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The crash: the destination's record is written, the source's expunge is not.
	copyInArchive, err := h.AddBlob(arch.ID, m.Blob, m.InternalDate, 0, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, h, copyInArchive); !strings.HasPrefix(got, "Subject: a") {
		t.Fatalf("%q", got)
	}
	// Back in two folders; deleting one folder keeps the file too.
	if _, err := h.AddBlob(h.Inbox(), m.Blob, m.InternalDate, 0, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteFolder(arch.ID); err != nil {
		t.Fatal(err)
	}
	in, _ := h.Messages(h.Inbox())
	if len(in) != 1 {
		t.Fatalf("%+v", in)
	}
	if got := readAll(t, h, in[0]); !strings.HasPrefix(got, "Subject: a") {
		t.Fatalf("%q", got)
	}
	// The last copy takes the file with it.
	if _, err := h.Expunge(h.Inbox(), []uint32{in[0].UID}); err != nil {
		t.Fatal(err)
	}
	if have, err := h.s.Has(h.mb, m.Blob); err != nil || have {
		t.Fatalf("the file stayed: %v %v", have, err)
	}
}
