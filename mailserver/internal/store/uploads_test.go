package store

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readUpload(t *testing.T, s *Store, mb Mailbox, id string) (string, error) {
	t.Helper()
	rc, size, err := s.OpenUpload(mb, id)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(b)) != size {
		t.Fatalf("size %d, read %d", size, len(b))
	}
	return string(b), nil
}

// An upload is stored outside the mailbox, read back by its own mailbox only, refused past its limit and gone
// after UploadTTL; the next upload sweeps the expired ones.
func TestUploads(t *testing.T) {
	s := newTestStore(t, nil)
	now := time.Now() // expiry compares the clock with the files' real modification times
	s.now = func() time.Time { return now }
	up, err := s.PutUpload(mbA, strings.NewReader("attachment bytes"), 100)
	if err != nil || up.Size != 16 || !ValidBlobID(up.ID) {
		t.Fatalf("%+v %v", up, err)
	}
	if got, err := readUpload(t, s, mbA, up.ID); err != nil || got != "attachment bytes" {
		t.Fatalf("%q %v", got, err)
	}
	p, _ := Path(s.root, Loc{Kind: KindUpload, Mailbox: mbA, Blob: up.ID})
	if !strings.Contains(p, filepath.Join("tenants", mbA.Tenant, "uploads", mbA.ID)) {
		t.Fatalf("not outside the mailbox: %s", p)
	}
	for _, other := range []Mailbox{mbB, {Tenant: mbB.Tenant, ID: mbA.ID}} {
		if _, err := readUpload(t, s, other, up.ID); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("another mailbox reads it: %v", err)
		}
	}
	for _, bad := range []string{"", "../x", strings.ToUpper(up.ID)} {
		if _, err := readUpload(t, s, mbA, bad); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%q: %v", bad, err)
		}
	}

	if _, err := s.PutUpload(mbA, strings.NewReader(strings.Repeat("x", 101)), 100); !errors.Is(err, ErrUploadTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, err := s.PutUpload(mbA, strings.NewReader(strings.Repeat("x", 100)), 100); err != nil {
		t.Fatalf("exactly the limit: %v", err)
	}
	if n := countFiles(t, filepath.Dir(p)); n != 2 {
		t.Fatalf("%d files: the refused upload left something", n)
	}
	tmp, _ := Path(s.root, Loc{Kind: KindTmpDir})
	if n := countFiles(t, tmp); n != 0 {
		t.Fatalf("%d files left in tmp", n)
	}

	now = now.Add(UploadTTL + time.Minute)
	if _, err := readUpload(t, s, mbA, up.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := s.PutUpload(mbA, strings.NewReader("new"), 100); err != nil {
		t.Fatal(err)
	}
	if n := countFiles(t, filepath.Dir(p)); n != 1 {
		t.Fatalf("%d files after the sweep", n)
	}
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// A mailbox holds at most MaxUploads uploads; a link at an upload's path is refused.
func TestUploadLimits(t *testing.T) {
	s := newTestStore(t, nil)
	var last Upload
	for i := 0; i < MaxUploads; i++ {
		up, err := s.PutUpload(mbA, strings.NewReader("x"), 10)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		last = up
	}
	if _, err := s.PutUpload(mbA, strings.NewReader("x"), 10); !errors.Is(err, ErrUploadsFull) {
		t.Fatalf("one more: %v", err)
	}
	if _, err := s.PutUpload(mbB, strings.NewReader("x"), 10); err != nil {
		t.Fatalf("another mailbox is not held up: %v", err)
	}

	p, _ := Path(s.root, Loc{Kind: KindUpload, Mailbox: mbA, Blob: last.ID})
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.root, "elsewhere"), p); err != nil {
		t.Skip("no symlinks here")
	}
	if _, _, err := s.OpenUpload(mbA, last.ID); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a link: %v", err)
	}
}

// OnChange hears every change of a mailbox, with its mailbox.
func TestOnChange(t *testing.T) {
	s := newTestStore(t, nil)
	var heard []Mailbox
	s.OnChange(func(mb Mailbox) { heard = append(heard, mb) })
	h := open(t, s, mbA)
	heard = nil
	m := appendText(t, h, h.Inbox(), "Subject: x\r\n\r\ny\r\n")
	if len(heard) == 0 || heard[0] != mbA {
		t.Fatalf("append: %v", heard)
	}
	heard = nil
	if _, err := h.SetFlags(h.Inbox(), m.UID, FlagSeen, nil); err != nil || len(heard) == 0 {
		t.Fatalf("flags: %v %v", heard, err)
	}
	heard = nil
	if _, err := h.CreateFolder("New"); err != nil || len(heard) == 0 {
		t.Fatalf("folder: %v %v", heard, err)
	}
}
