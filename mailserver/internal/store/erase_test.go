// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The erasure of an erased mailbox (#1546 S1): nothing under its store id is left, in the store or in the calendar
// and contacts storages, whatever stops it on the way; the mailbox's neighbours are not touched; a hold stops it.

const eraID = "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"

var eraOtherTenant = Mailbox{Tenant: "55555555-5555-4555-8555-555555555555", ID: "66666666-6666-4666-8666-666666666666"}

// fakeDAV is an account storage whose accounts are files under root/accounts/<tenant>/<mailbox>.
type fakeDAV struct{ root string }

func (f fakeDAV) dir(mb Mailbox) string { return filepath.Join(f.root, "accounts", mb.Tenant, mb.ID) }

func (f fakeDAV) put(t *testing.T, mb Mailbox, n int) {
	t.Helper()
	if err := os.MkdirAll(f.dir(mb), 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := os.WriteFile(filepath.Join(f.dir(mb), "object-"+strconv.Itoa(i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (f fakeDAV) CountAccount(mb Mailbox) (int, error) {
	entries, err := os.ReadDir(f.dir(mb))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	return len(entries), err
}

func (f fakeDAV) RemoveAccount(mb Mailbox) error { return os.RemoveAll(f.dir(mb)) }

func (f fakeDAV) CountTenant(tenant string) (int, error) {
	entries, err := os.ReadDir(filepath.Join(f.root, "accounts", tenant))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	n := 0
	for _, e := range entries {
		c, _ := f.CountAccount(Mailbox{Tenant: tenant, ID: e.Name()})
		n += c
	}
	return n, err
}

func (f fakeDAV) ListAccounts() ([]AccountDir, error) {
	var out []AccountDir
	tenants, _ := os.ReadDir(filepath.Join(f.root, "accounts"))
	for _, t := range tenants {
		ids, _ := os.ReadDir(filepath.Join(f.root, "accounts", t.Name()))
		for _, id := range ids {
			info, err := os.Lstat(filepath.Join(f.root, "accounts", t.Name(), id.Name()))
			if err != nil {
				return nil, err
			}
			out = append(out, AccountDir{Mailbox: Mailbox{Tenant: t.Name(), ID: id.Name()}, Modified: info.ModTime()})
		}
	}
	return out, nil
}

func (f fakeDAV) RemoveTenant(tenant string) error {
	return os.RemoveAll(filepath.Join(f.root, "accounts", tenant))
}

type eraseFixture struct {
	root       string
	cal, cards fakeDAV
}

// eraseStore is removalStore with all a mailbox can have: settings, quarantine, an import's ledger, a word index,
// calendars and contacts; and another tenant's mailbox.
func eraseStore(t *testing.T) (*Store, eraseFixture) {
	t.Helper()
	s, root := removalStore(t)
	dav := t.TempDir()
	fx := eraseFixture{root: root, cal: fakeDAV{filepath.Join(dav, "calendars")}, cards: fakeDAV{filepath.Join(dav, "contacts")}}
	s.SetAccountStorages(fx.cal, fx.cards)
	putMail(t, s, eraOtherTenant, "INBOX", "another tenant's", 0)
	for _, mb := range []Mailbox{remCopy, remOwner, eraOtherTenant} {
		if err := s.WriteSetting(mb, "labels", []byte(`{"labels":[]}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Quarantine(mb, newBlobID(), nil, strings.NewReader("Subject: held\r\n\r\nx\r\n")); err != nil {
			t.Fatal(err)
		}
		fx.cal.put(t, mb, 3)
		fx.cards.put(t, mb, 2)
		for _, l := range []Loc{{Kind: KindImportLog, Mailbox: mb, Blob: newBlobID()}, {Kind: KindSearchManifest, Mailbox: mb}} {
			p, _ := Path(root, l)
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s, fx
}

func (fx eraseFixture) reopen(t *testing.T) *Store {
	t.Helper()
	s, err := New(fx.root, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s.SetAccountStorages(fx.cal, fx.cards)
	return s
}

// left are the paths with mb's id in them under the store and both DAV roots, but its tombstone.
func (fx eraseFixture) left(t *testing.T, mb Mailbox) []string {
	t.Helper()
	tomb, _ := Path(fx.root, Loc{Kind: KindErased, Mailbox: mb})
	var out []string
	for _, r := range []string{fx.root, fx.cal.root, fx.cards.root} {
		for _, p := range leftOf(t, r, mb) {
			if p != tomb {
				out = append(out, p)
			}
		}
	}
	return out
}

// others is every file of the other mailboxes and tenants, by path, with a hash of its content.
func (fx eraseFixture) others(t *testing.T, erased Mailbox) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, r := range []string{fx.root, fx.cal.root, fx.cards.root} {
		err := filepath.WalkDir(r, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(r, p)
			parts := strings.Split(rel, string(filepath.Separator))
			if strings.Contains(p, erased.ID) || parts[0] == "tmp" || slices.Contains(parts, "removals") || slices.Contains(parts, "erased") {
				return nil
			}
			if d.IsDir() {
				out[p] = "dir"
				return nil
			}
			data, err := os.ReadFile(p)
			sum := sha256.Sum256(data)
			out[p] = hex.EncodeToString(sum[:])
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func erase(s *Store, mb Mailbox) error {
	if err := s.BeginRemoval(mb, Removal{Erase: true, Erasure: eraID}); err != nil {
		return err
	}
	return s.FinishRemoval(mb)
}

func TestAnErasureLeavesNothingOfTheMailboxAndTouchesNoOther(t *testing.T) {
	s, fx := eraseStore(t)
	old, _ := s.Open(remCopy)
	bytes, messages := old.Usage()
	folders := len(old.Folders())
	before := fx.others(t, remCopy)
	if len(fx.left(t, remCopy)) < 10 {
		t.Fatalf("the fixture has too little of the mailbox: %v", fx.left(t, remCopy))
	}
	if err := s.BeginRemoval(remCopy, Removal{Erase: true, Erasure: eraID}); err != nil {
		t.Fatal(err)
	}
	// closed at once, for a handle in a session's hands too
	if _, err := s.Open(remCopy); !errors.Is(err, ErrGone) {
		t.Errorf("Open: %v", err)
	}
	if _, err := old.CreateFolder("late"); !errors.Is(err, ErrGone) {
		t.Errorf("CreateFolder: %v", err)
	}
	for range 2 { // a second time is no error
		if err := s.FinishRemoval(remCopy); err != nil {
			t.Fatal(err)
		}
	}
	if left := fx.left(t, remCopy); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
	if after := fx.others(t, remCopy); !mapsEqual(before, after) {
		t.Errorf("another mailbox changed:\nbefore %v\nafter  %v", before, after)
	}
	e, err := s.Erased(remCopy)
	if err != nil {
		t.Fatal(err)
	}
	want := ErasureCounts{Messages: messages, Bytes: bytes, Folders: folders, Quarantined: 1, CalendarObjects: 3, Contacts: 2}
	got := e.Counts
	got.Seconds = 0
	if e.ID != eraID || got != want || e.Done.Before(e.Since) || messages != 4 {
		t.Errorf("tombstone %+v, want the counts %+v", e, want)
	}
	tomb, _ := Path(fx.root, Loc{Kind: KindErased, Mailbox: remCopy})
	data, _ := os.ReadFile(tomb)
	for _, word := range []string{"Subject", "four", "Projects", "person", "@"} {
		if strings.Contains(string(data), word) {
			t.Errorf("the tombstone holds %q: %s", word, data)
		}
	}

	// a second erasure is no error and changes nothing; nothing is made again under the id, before or after a start
	tombBefore := string(data)
	for _, st := range []*Store{s, fx.reopen(t)} {
		if err := erase(st, remCopy); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Open(remCopy); !errors.Is(err, ErrGone) {
			t.Errorf("Open: %v", err)
		}
		if _, err := st.Deliver(remCopy, newBlobID(), nil, strings.NewReader("x")); !errors.Is(err, ErrGone) {
			t.Errorf("Deliver: %v", err)
		}
		if _, err := st.Quarantine(remCopy, newBlobID(), nil, strings.NewReader("x")); !errors.Is(err, ErrGone) {
			t.Errorf("Quarantine: %v", err)
		}
		if err := st.WriteSetting(remCopy, "labels", []byte("{}")); !errors.Is(err, ErrGone) {
			t.Errorf("WriteSetting: %v", err)
		}
		if _, err := st.RebuildSearch(remCopy); !errors.Is(err, ErrGone) {
			t.Errorf("RebuildSearch: %v", err)
		}
		if list, err := st.PendingRemovals(); err != nil || len(list) != 0 {
			t.Errorf("pending %v %v", list, err)
		}
		if list, err := st.ErasedMailboxes(); err != nil || !slices.Equal(list, []Mailbox{remCopy}) {
			t.Errorf("erased %v %v", list, err)
		}
		if left := fx.left(t, remCopy); len(left) != 0 {
			t.Errorf("left on disk: %v", left)
		}
		if data, _ := os.ReadFile(tomb); string(data) != tombBefore {
			t.Errorf("the tombstone changed: %s", data)
		}
	}
	if got := mailOf(t, s, remOwner); !slices.Equal(got, []string{"INBOX: mine"}) {
		t.Errorf("the neighbour: %v", got)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A crash at any step, of the beginning or of the removal, and a start after it: the erasure, asked again, ends
// with nothing of the mailbox left and the others as they were.
func TestAnErasureCutShortAtAnyStepEndsAfterAStart(t *testing.T) {
	for at := 1; ; at++ {
		if at > 2000 {
			t.Fatal("no end to the steps")
		}
		first, fx := eraseStore(t)
		before := fx.others(t, remCopy)
		h, err := first.Open(remCopy)
		if err != nil {
			t.Fatal(err)
		}
		bytes, messages := h.Usage()
		f := &failFS{from: at}
		s, err := newStore(fx.root, crashFS{f}, slog.New(slog.DiscardHandler))
		if err == nil {
			s.SetAccountStorages(fx.cal, fx.cards)
			err = erase(s, remCopy)
		}
		if !f.failed {
			if err != nil {
				t.Fatalf("no failure injected, yet %v", err)
			}
			if at < 20 {
				t.Fatalf("only %d steps: %v", at-1, f.steps)
			}
			break
		}
		if err == nil {
			t.Fatalf("step %d (%s) failed and the erasure said it was done", at, f.steps[len(f.steps)-1])
		}
		again := fx.reopen(t)
		if err := erase(again, remCopy); err != nil {
			t.Fatalf("step %d (%s): after the start: %v", at, f.steps[len(f.steps)-1], err)
		}
		if left := fx.left(t, remCopy); len(left) != 0 {
			t.Fatalf("step %d (%s): left on disk: %v", at, f.steps[len(f.steps)-1], left)
		}
		if after := fx.others(t, remCopy); !mapsEqual(before, after) {
			t.Fatalf("step %d: another mailbox changed", at)
		}
		e, err := again.Erased(remCopy)
		if err != nil || e.Counts.Messages != messages || e.Counts.Bytes != bytes || e.Counts.Contacts != 2 {
			t.Fatalf("step %d (%s): tombstone %+v %v", at, f.steps[len(f.steps)-1], e, err)
		}
	}
}

func TestAnErasureRemovesALinkAndNotWhatItNames(t *testing.T) {
	s, fx := eraseStore(t)
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(keep, []byte("not the mailbox's"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, _ := Path(fx.root, Loc{Kind: KindSettings, Mailbox: remCopy})
	if err := os.Symlink(outside, filepath.Join(dir, "planted")); err != nil {
		t.Skipf("no links here: %v", err)
	}
	if err := os.Symlink(keep, filepath.Join(dir, "planted-file")); err != nil {
		t.Fatal(err)
	}
	if err := erase(s, remCopy); err != nil {
		t.Fatal(err)
	}
	if left := fx.left(t, remCopy); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "not the mailbox's" {
		t.Errorf("what the link named: %q %v", data, err)
	}
}

func TestAnErasureOfAMailboxOnHoldChangesNothing(t *testing.T) {
	s, fx := eraseStore(t)
	held := heldBoxes{remCopy: true}
	s.SetHolds(held)
	before := fx.left(t, remCopy)
	if err := s.BeginRemoval(remCopy, Removal{Erase: true, Erasure: eraID}); !errors.Is(err, ErrOnHold) {
		t.Fatalf("%v, want ErrOnHold", err)
	}
	// the hold is lifted, but its area still keeps a message: still no
	h, _ := s.Open(remCopy)
	msgs, _ := h.Messages(h.Inbox())
	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	delete(held, remCopy)
	if err := s.BeginRemoval(remCopy, Removal{Erase: true, Erasure: eraID}); !errors.Is(err, ErrOnHold) {
		t.Fatalf("%v, want ErrOnHold", err)
	}
	if _, err := s.Open(remCopy); err != nil {
		t.Errorf("the mailbox was closed: %v", err)
	}
	if got := mailOf(t, s, remCopy); len(got) != 3 {
		t.Errorf("the mailbox: %v", got)
	}
	if after := fx.left(t, remCopy); len(after) < len(before) {
		t.Errorf("files went: %d before, %d after", len(before), len(after))
	}
	if _, err := s.Erased(remCopy); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("tombstone: %v", err)
	}

	// a hold set between the beginning and the removal: nothing is removed
	s2, fx2 := eraseStore(t)
	held2 := heldBoxes{}
	s2.SetHolds(held2)
	if err := s2.BeginRemoval(remCopy, Removal{Erase: true, Erasure: eraID}); err != nil {
		t.Fatal(err)
	}
	held2[remCopy] = true
	n := len(fx2.left(t, remCopy))
	if err := s2.FinishRemoval(remCopy); !errors.Is(err, ErrOnHold) {
		t.Fatalf("%v, want ErrOnHold", err)
	}
	if blob, _ := Path(fx2.root, Loc{Kind: KindBlobs, Mailbox: remCopy}); !exists(blob) || len(fx2.left(t, remCopy)) < n {
		t.Error("a mailbox on hold lost files")
	}
	delete(held2, remCopy) // lifted: the erasure goes on
	if err := s2.FinishRemoval(remCopy); err != nil {
		t.Fatal(err)
	}
	if left := fx2.left(t, remCopy); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestAnErasureRefusesWhatIsNotInItsForm(t *testing.T) {
	s, _ := eraseStore(t)
	for _, r := range []Removal{
		{Erase: true, Erasure: "era_short"},
		{Erase: true, Erasure: "mbx_01JFZ8Q4X6V3M2N8B5C7D9E1F0"},
		{Erase: true, Erasure: "era_01JFZ8Q4X6V3M2N8B5C7D9E1FU"}, // not in the ULID alphabet
		{Erase: true, Erasure: eraID, Owner: remOwner},
		{Erase: true, Erasure: eraID, Keep: true},
	} {
		if err := s.BeginRemoval(remCopy, r); err == nil {
			t.Errorf("%+v began", r)
		}
	}
	if err := s.BeginRemoval(Mailbox{Tenant: remCopy.Tenant, ID: "../x"}, Removal{Erase: true, Erasure: eraID}); err == nil {
		t.Error("a bad mailbox id began")
	}
	if _, err := s.Open(remCopy); err != nil {
		t.Errorf("the mailbox was closed: %v", err)
	}
	// a mailbox the store never had gets its tombstone, and is never made
	never := Mailbox{Tenant: remCopy.Tenant, ID: "77777777-7777-4777-8777-777777777777"}
	if err := erase(s, never); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Erased(never); err != nil {
		t.Error(err)
	}
	if _, err := s.Open(never); !errors.Is(err, ErrGone) {
		t.Errorf("Open: %v", err)
	}
}
