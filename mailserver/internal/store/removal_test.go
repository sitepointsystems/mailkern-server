// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The removal of a linked account's copy (#1033): its messages go into the person's own mailbox or are deleted, once,
// whatever stops it on the way, and nothing of the copy is left on disk.

var (
	remOwner = Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}
	remCopy  = Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"}
	remOther = Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "44444444-4444-4444-8444-444444444444"}
)

type heldBoxes map[Mailbox]bool

func (h heldBoxes) Held(mb Mailbox) bool { return h[mb] }

type oneQuota struct {
	mb Mailbox
	q  Quota
}

func (o oneQuota) Quota(mb Mailbox) Quota {
	if mb == o.mb {
		return o.q
	}
	return Quota{}
}

func putMail(t *testing.T, s *Store, mb Mailbox, folder, subject string, flags Flag, keywords ...string) {
	t.Helper()
	h, err := s.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := h.FolderByName(folder)
	if !ok {
		if f, err = h.CreateFolder(folder); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Append(f.ID, strings.NewReader("Subject: "+subject+"\r\n\r\nx\r\n"), time.Unix(1_700_000_000, 0), flags, keywords); err != nil {
		t.Fatal(err)
	}
}

// mailOf is a mailbox's messages as "folder: subject", sorted.
func mailOf(t *testing.T, s *Store, mb Mailbox) []string {
	t.Helper()
	h, err := s.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range h.Folders() {
		msgs, err := h.Messages(f.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			r, err := h.OpenMessage(m)
			if err != nil {
				t.Fatal(err)
			}
			b := make([]byte, 200)
			n, _ := r.Read(b)
			_ = r.Close()
			subject, _, _ := strings.Cut(strings.TrimPrefix(string(b[:n]), "Subject: "), "\r\n")
			out = append(out, f.Name+": "+subject)
		}
	}
	slices.Sort(out)
	return out
}

// leftOf are the paths under the root with the mailbox's id in them.
func leftOf(t *testing.T, root string, mb Mailbox) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if strings.Contains(p, mb.ID) {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func removalStore(t *testing.T) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	s, err := New(root, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	putMail(t, s, remOwner, "INBOX", "mine", 0)
	putMail(t, s, remOther, "INBOX", "another's", 0)
	putMail(t, s, remCopy, "INBOX", "one", FlagSeen|FlagFlagged, "work")
	putMail(t, s, remCopy, "INBOX", "two", 0)
	putMail(t, s, remCopy, "Projects/New", "three", 0)
	putMail(t, s, remCopy, "Sent", "four", FlagSeen)
	if _, err := s.PutUpload(remCopy, strings.NewReader("an upload"), 100); err != nil {
		t.Fatal(err)
	}
	return s, root
}

const under = "person@gmail.example"

var keptMail = []string{"INBOX: mine", under + "/Inbox: one", under + "/Inbox: two", under + "/Projects/New: three", under + "/Sent: four"}

func TestARemovedCopyIsKeptOrDeletedAndNothingOfItIsLeft(t *testing.T) {
	for _, keep := range []bool{true, false} {
		s, root := removalStore(t)
		old, _ := s.Open(remCopy)
		if err := s.BeginRemoval(remCopy, Removal{Owner: remOwner, Keep: keep, Folder: under}); err != nil {
			t.Fatal(err)
		}
		// closed at once, for a handle in a session's hands too
		if _, err := s.Open(remCopy); !errors.Is(err, ErrGone) {
			t.Errorf("Open: %v", err)
		}
		if _, err := old.Append(old.Inbox(), strings.NewReader("Subject: late\r\n\r\n"), time.Now(), 0, nil); err == nil {
			t.Error("a message went into a mailbox being removed")
		}
		if _, err := old.CreateFolder("late"); !errors.Is(err, ErrGone) {
			t.Errorf("CreateFolder: %v", err)
		}
		for range 2 { // a second time is no error
			if err := s.FinishRemoval(remCopy); err != nil {
				t.Fatal(err)
			}
		}
		if left := leftOf(t, root, remCopy); len(left) != 0 {
			t.Errorf("keep %v: left on disk: %v", keep, left)
		}
		want := []string{"INBOX: mine"}
		if keep {
			want = keptMail
		}
		if got := mailOf(t, s, remOwner); !slices.Equal(got, want) {
			t.Errorf("keep %v: the own mailbox has %v, want %v", keep, got, want)
		}
		if got := mailOf(t, s, remOther); !slices.Equal(got, []string{"INBOX: another's"}) {
			t.Errorf("another mailbox: %v", got)
		}
		if keep {
			h, _ := s.Open(remOwner)
			f, _ := h.FolderByName(under + "/Inbox")
			msgs, _ := h.Messages(f.ID)
			if m := msgs[0]; m.Flags != FlagSeen|FlagFlagged || !slices.Equal(m.Keywords, []string{"work"}) || m.InternalDate.Unix() != 1_700_000_000 {
				t.Errorf("flags, keywords and date: %+v", m)
			}
		}
		if list, err := s.PendingRemovals(); err != nil || len(list) != 0 {
			t.Errorf("pending %v %v", list, err)
		}
	}
}

func TestARemovalCutShortGoesOnAfterARestart(t *testing.T) {
	for _, keep := range []bool{true, false} {
		s, root := removalStore(t)
		if err := s.BeginRemoval(remCopy, Removal{Owner: remOwner, Keep: keep, Folder: under}); err != nil {
			t.Fatal(err)
		}
		if keep { // half of it is done when mk-mail stops
			r, _ := s.readRemoval(remCopy)
			h, err := s.openClosed(remCopy)
			if err != nil {
				t.Fatal(err)
			}
			owner, _ := s.Open(remOwner)
			to, err := owner.CreateFolder(r.Folder + "/Inbox")
			if err != nil {
				t.Fatal(err)
			}
			f, err := h.load(h.Inbox())
			if err != nil {
				t.Fatal(err)
			}
			if err := s.takeOver(remCopy, owner, to.ID, f.msgs[0]); err != nil {
				t.Fatal(err)
			}
		}
		again, err := New(root, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := again.Open(remCopy); !errors.Is(err, ErrGone) {
			t.Errorf("open after the restart: %v", err)
		}
		list, err := again.PendingRemovals()
		if err != nil || !slices.Equal(list, []Mailbox{remCopy}) {
			t.Fatalf("pending %v %v", list, err)
		}
		if err := again.FinishRemoval(remCopy); err != nil {
			t.Fatal(err)
		}
		want := []string{"INBOX: mine"}
		if keep {
			want = keptMail
		}
		if got := mailOf(t, again, remOwner); !slices.Equal(got, want) {
			t.Errorf("keep %v: %v, want %v", keep, got, want)
		}
		if left := leftOf(t, root, remCopy); len(left) != 0 {
			t.Errorf("left on disk: %v", left)
		}
	}
}

func TestARemovalThatDoesNotFitChangesNothing(t *testing.T) {
	s, _ := removalStore(t)
	s.SetQuotas(oneQuota{remOwner, Quota{Messages: 3}})
	if err := s.BeginRemoval(remCopy, Removal{Owner: remOwner, Keep: true, Folder: under}); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("%v, want ErrOverQuota", err)
	}
	if got := mailOf(t, s, remCopy); len(got) != 4 {
		t.Errorf("the copy: %v", got)
	}
	if got := mailOf(t, s, remOwner); !slices.Equal(got, []string{"INBOX: mine"}) {
		t.Errorf("the own mailbox: %v", got)
	}
	// deleting needs no room
	if err := s.BeginRemoval(remCopy, Removal{Owner: remOwner, Folder: under}); err != nil {
		t.Error(err)
	}
	// into another tenant, or itself: never
	for _, owner := range []Mailbox{{Tenant: remOther.ID, ID: remOwner.ID}, remOther} {
		if err := s.BeginRemoval(remOther, Removal{Owner: owner, Keep: true, Folder: under}); err == nil {
			t.Errorf("a removal into %v", owner)
		}
	}
}

func TestALitigationHoldKeepsWhatARemovalDeletes(t *testing.T) {
	s, root := removalStore(t)
	held := heldBoxes{remCopy: true}
	s.SetHolds(held)
	h, _ := s.Open(remCopy)
	msgs, _ := h.Messages(h.Inbox())
	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[0].UID}); err != nil { // in the copy's own hold area
		t.Fatal(err)
	}
	delete(held, remCopy)
	held[remOwner] = true
	if err := s.BeginRemoval(remCopy, Removal{Owner: remOwner, Folder: under}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRemoval(remCopy); err != nil {
		t.Fatal(err)
	}
	copies, _, err := s.HeldCopies(remOwner)
	if err != nil || len(copies) != 4 {
		t.Fatalf("kept %v %v, want all 4", copies, err)
	}
	folders := map[string]int{}
	for _, c := range copies {
		folders[c.Folder]++
		r, err := s.OpenHeldCopy(remOwner, c.Blob)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
	}
	if folders[under+"/Inbox"] != 1 || folders[under+"/INBOX"] != 1 || folders[under+"/Sent"] != 1 || folders[under+"/Projects/New"] != 1 {
		t.Errorf("%v", folders)
	}
	if left := leftOf(t, root, remCopy); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
}
