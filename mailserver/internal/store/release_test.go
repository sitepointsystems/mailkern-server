package store

import (
	"errors"
	"io"
	"strings"
	"testing"
)

// M1.11 part 3: a released message goes into the Inbox once, and leaves the quarantine.
func TestRelease(t *testing.T) {
	s := newTestStore(t, nil)
	if _, err := s.Release(mbA, blob); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("nothing held: %v", err)
	}
	if _, err := s.Quarantine(mbA, blob, []byte("X-Mailkern-Spam: yes\r\n"), strings.NewReader("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(mbB, blob); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("another mailbox released A's message: %v", err)
	}
	m, err := s.Release(mbA, blob)
	if err != nil {
		t.Fatal(err)
	}
	if held, _ := s.Quarantined(mbA, blob); held {
		t.Fatal("still held after the release")
	}
	h := open(t, s, mbA)
	msgs, _ := h.Messages(h.Inbox())
	if len(msgs) != 1 || msgs[0].UID != m.UID || msgs[0].Blob != blob {
		t.Fatalf("Inbox %+v, released %+v", msgs, m)
	}
	rc, err := h.OpenMessage(msgs[0])
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "X-Mailkern-Spam: yes\r\nSubject: hi\r\n\r\nbody\r\n" {
		t.Fatalf("%q", b)
	}
	// a repeat answers the same copy and makes no second one
	again, err := s.Release(mbA, blob)
	if err != nil || again.UID != m.UID {
		t.Fatalf("%+v %v", again, err)
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 {
		t.Fatalf("two copies: %+v", msgs)
	}
	// once expunged, a release has nothing to give
	if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(mbA, blob); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("after the expunge: %v", err)
	}
}

// A release that stopped between the Inbox's record and the removal finishes on the next call.
func TestReleaseAfterACrash(t *testing.T) {
	s := newTestStore(t, nil)
	if _, err := s.Quarantine(mbA, blob, nil, strings.NewReader("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	h := open(t, s, mbA)
	p, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mbA, Blob: blob})
	f, _ := s.fs.Open(p)
	if _, err := s.Deliver(mbA, blob, nil, f); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	first, err := h.AddBlob(h.Inbox(), blob, s.now(), 0, nil, releaseRef(blob))
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Release(mbA, blob)
	if err != nil || m.UID != first.UID {
		t.Fatalf("%+v %v", m, err)
	}
	if held, _ := s.Quarantined(mbA, blob); held {
		t.Fatal("still held")
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 {
		t.Fatalf("%+v", msgs)
	}
}

// A message that does not fit the mailbox stays held.
func TestReleaseOverQuota(t *testing.T) {
	s := newTestStore(t, nil)
	s.SetQuotas(&quotaMap{m: map[Mailbox]Quota{mbA: {Bytes: 10}}})
	if _, err := s.Quarantine(mbA, blob, nil, strings.NewReader("Subject: too large\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Release(mbA, blob); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("%v", err)
	}
	if held, _ := s.Quarantined(mbA, blob); !held {
		t.Fatal("no longer held")
	}
	if ids, _, _ := s.Blobs(mbA); len(ids) != 0 {
		t.Fatalf("a copy was left: %v", ids)
	}
}

func TestDeleteHeld(t *testing.T) {
	s := newTestStore(t, nil)
	if gone, err := s.DeleteHeld(mbA, blob); gone || err != nil {
		t.Fatalf("%v %v", gone, err)
	}
	if _, err := s.Quarantine(mbA, blob, nil, strings.NewReader("x\r\n")); err != nil {
		t.Fatal(err)
	}
	if gone, err := s.DeleteHeld(mbB, blob); gone || err != nil {
		t.Fatalf("B removed A's: %v %v", gone, err)
	}
	if gone, err := s.DeleteHeld(mbA, blob); !gone || err != nil {
		t.Fatalf("%v %v", gone, err)
	}
	if held, _ := s.Quarantined(mbA, blob); held {
		t.Fatal("still held")
	}
	if _, err := s.Release(mbA, blob); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("released after the removal: %v", err)
	}
}

// M6.3: the quarantine screen reads the start of a held message, and only of one the mailbox's quarantine holds.
func TestReadHeld(t *testing.T) {
	s := newTestStore(t, nil)
	if _, err := s.ReadHeld(mbA, blob, 64); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("nothing held: %v", err)
	}
	if _, err := s.Quarantine(mbA, blob, []byte("X-Mailkern-Spam: yes\r\n"), strings.NewReader("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	b, err := s.ReadHeld(mbA, blob, 1<<10)
	if err != nil || string(b) != "X-Mailkern-Spam: yes\r\nSubject: hi\r\n\r\nbody\r\n" {
		t.Fatalf("%q %v", b, err)
	}
	if b, err := s.ReadHeld(mbA, blob, 5); err != nil || string(b) != "X-Mai" {
		t.Fatalf("not cut at the limit: %q %v", b, err)
	}
	if _, err := s.ReadHeld(mbA, blob, 0); err == nil {
		t.Fatal("a limit of 0 was taken")
	}
	if _, err := s.ReadHeld(mbB, blob, 64); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("another mailbox read A's message: %v", err)
	}
	if _, err := s.Release(mbA, blob); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadHeld(mbA, blob, 64); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("released, still read: %v", err)
	}
}
