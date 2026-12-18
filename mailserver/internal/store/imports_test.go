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
	"testing"
	"time"
)

var importDate = time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)

// An imported message goes into its folder with its date and flags, once: a write repeated (after a crash, before the
// ledger knew) answers the copy it made, and one expunged since is not brought back.
func TestImportMessageOnce(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	sent, _ := h.FolderByName("Sent")
	m, repeated, err := s.ImportMessage(mbA, sent.ID, blob, importDate, FlagSeen|FlagFlagged, 0, strings.NewReader("Subject: one\r\n\r\nbody\r\n"))
	if err != nil || repeated {
		t.Fatalf("%v %v", repeated, err)
	}
	if m.UID != 1 || !m.InternalDate.Equal(importDate) || m.Flags != FlagSeen|FlagFlagged || m.Size != 22 {
		t.Fatalf("%+v", m)
	}
	again, repeated, err := s.ImportMessage(mbA, sent.ID, blob, importDate, 0, 0, strings.NewReader("not read"))
	if err != nil || !repeated || again.UID != 1 {
		t.Fatalf("%+v %v %v", again, repeated, err)
	}
	if msgs, _ := h.Messages(sent.ID); len(msgs) != 1 {
		t.Fatalf("%d messages", len(msgs))
	}
	// a file written before a crash, without its record: the repeat finishes it with that file
	other := "fedcba9876543210fedcba9876543210"
	if _, err := s.Deliver(mbA, other, nil, strings.NewReader("first")); err != nil {
		t.Fatal(err)
	}
	m2, _, err := s.ImportMessage(mbA, sent.ID, other, importDate, 0, 0, strings.NewReader("second"))
	if err != nil || m2.Size != 5 {
		t.Fatalf("%+v %v", m2, err)
	}
	// the person deleted it since: the repeat leaves it deleted
	if _, err := h.Expunge(sent.ID, []uint32{1}); err != nil {
		t.Fatal(err)
	}
	if m, repeated, err := s.ImportMessage(mbA, sent.ID, blob, importDate, 0, 0, strings.NewReader("x")); err != nil || !repeated || m.UID != 0 {
		t.Fatalf("%+v %v %v", m, repeated, err)
	}
	if msgs, _ := h.Messages(sent.ID); len(msgs) != 1 {
		t.Fatalf("%d messages after the repeat", len(msgs))
	}
}

// A full mailbox takes nothing and keeps nothing: before the download when the size is known, after it otherwise.
func TestImportMessageQuotaAndSize(t *testing.T) {
	s := newTestStore(t, nil)
	s.SetQuotas(&quotaMap{m: map[Mailbox]Quota{mbA: {Bytes: 10}}})
	h := open(t, s, mbA)
	inbox := h.Inbox()
	read := false
	body := readFunc(func(p []byte) (int, error) { read = true; return 0, io.EOF })
	if _, _, err := s.ImportMessage(mbA, inbox, blob, importDate, 0, 11, body); !errors.Is(err, ErrOverQuota) || read {
		t.Fatalf("%v read %v", err, read)
	}
	if _, _, err := s.ImportMessage(mbA, inbox, blob, importDate, 0, 0, strings.NewReader("0123456789x")); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("unknown size: %v", err)
	}
	if have, _ := s.Has(mbA, blob); have {
		t.Fatal("the refused message's file is kept")
	}
	if _, _, err := s.ImportMessage(mbA, inbox, blob, importDate, 0, MaxImportedMessage+1, strings.NewReader("")); !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("too large by its size: %v", err)
	}
	s.SetQuotas(nil)
	huge := io.LimitReader(zeros{}, MaxImportedMessage+10)
	if _, _, err := s.ImportMessage(mbA, inbox, blob, importDate, 0, 0, huge); !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("too large as read: %v", err)
	}
	if have, _ := s.Has(mbA, blob); have {
		t.Fatal("the part of a message too large is kept")
	}
	if _, _, err := s.ImportMessage(mbA, inbox, "not-a-blob", importDate, 0, 0, strings.NewReader("x")); err == nil {
		t.Fatal("a bad id was taken")
	}
}

// The cap lets a message of exactly the limit through and fails one byte more.
func TestCapped(t *testing.T) {
	for _, n := range []int64{0, 1, 4095, 4096} {
		c := &capped{r: io.LimitReader(zeros{}, n), left: 4096}
		if got, err := io.Copy(io.Discard, c); err != nil || got != n {
			t.Errorf("%d: %d %v", n, got, err)
		}
	}
	c := &capped{r: io.LimitReader(zeros{}, 4097), left: 4096}
	if _, err := io.Copy(io.Discard, c); !errors.Is(err, ErrImportTooLarge) {
		t.Errorf("one more: %v", err)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// The ledger: whole lines appended, read back as written, inside the mailbox, refused outside its form.
func TestImportLog(t *testing.T) {
	s := newTestStore(t, nil)
	key := "00112233445566778899aabbccddeeff"
	if data, err := s.ReadImportLog(mbA, key); err != nil || data != nil {
		t.Fatalf("%q %v", data, err)
	}
	for _, l := range []string{"{\"m\":\"a\"}\n", "{\"d\":\"b\"}\n{\"d\":\"c\"}\n"} {
		if err := s.AppendImportLog(mbA, key, []byte(l)); err != nil {
			t.Fatal(err)
		}
	}
	data, err := s.ReadImportLog(mbA, key)
	if err != nil || string(data) != "{\"m\":\"a\"}\n{\"d\":\"b\"}\n{\"d\":\"c\"}\n" {
		t.Fatalf("%q %v", data, err)
	}
	p, _ := Path(s.root, Loc{Kind: KindImportLog, Mailbox: mbA, Blob: key})
	mbDir, _ := Path(s.root, Loc{Kind: KindMailbox, Mailbox: mbA})
	if filepath.Dir(filepath.Dir(p)) != mbDir {
		t.Fatalf("the ledger is not in the mailbox: %s", p)
	}
	if err := s.AppendImportLog(mbA, key, []byte("half")); err == nil {
		t.Fatal("half a line was taken")
	}
	if err := s.AppendImportLog(mbA, "../x", []byte("x\n")); err == nil {
		t.Fatal("a bad key was taken")
	}
	if _, err := s.ReadImportLog(mbB, key); err != nil {
		t.Fatal(err)
	}
	// a link in its place is refused
	other := "ffeeddccbbaa99887766554433221100"
	q, _ := Path(s.root, Loc{Kind: KindImportLog, Mailbox: mbA, Blob: other})
	if err := os.Symlink(p, q); err == nil {
		if _, err := s.ReadImportLog(mbA, other); err == nil {
			t.Fatal("a link was read")
		}
		if err := s.AppendImportLog(mbA, other, []byte("x\n")); err == nil {
			t.Fatal("a link was written")
		}
	}
	if !bytes.Equal(data, mustRead(t, p)) {
		t.Fatal("the ledger changed")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
