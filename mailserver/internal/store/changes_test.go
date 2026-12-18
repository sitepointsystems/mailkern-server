package store

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func changesHandle(t *testing.T) (*Store, *Handle) {
	t.Helper()
	s, err := New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.Open(Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"})
	if err != nil {
		t.Fatal(err)
	}
	return s, h
}

func mustChanges(t *testing.T, h *Handle, since string, limit int) FolderChanges {
	t.Helper()
	c, err := h.FolderChanges(since, limit)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every change of a mailbox moves its state, and the changes since a state name the folders: made, changed
// (with whether only the messages changed) and removed.
func TestFolderChanges(t *testing.T) {
	_, h := changesHandle(t)
	s0 := h.State()
	if c := mustChanges(t, h, s0, 10); c.NewState != s0 || c.HasMore || len(c.Created)+len(c.Updated)+len(c.Destroyed) != 0 || c.CountsOnly {
		t.Fatalf("no change: %+v", c)
	}
	inbox := h.Inbox()
	m, err := h.Append(inbox, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	s1 := h.State()
	if s1 == s0 {
		t.Fatal("an append left the state")
	}
	if c := mustChanges(t, h, s0, 10); !slices.Equal(c.Updated, []string{inbox}) || !c.CountsOnly || c.NewState != s1 {
		t.Fatalf("append: %+v", c)
	}
	work, err := h.CreateFolder("Work")
	if err != nil {
		t.Fatal(err)
	}
	if c := mustChanges(t, h, s1, 10); !slices.Equal(c.Created, []string{work.ID}) || len(c.Updated) != 0 || c.CountsOnly {
		t.Fatalf("create: %+v", c)
	}
	s2 := h.State()
	if err := h.Subscribe(work.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.AddFlags(inbox, m.UID, FlagSeen); err != nil {
		t.Fatal(err)
	}
	c := mustChanges(t, h, s2, 10)
	slices.Sort(c.Updated)
	want := []string{inbox, work.ID}
	slices.Sort(want)
	if !slices.Equal(c.Updated, want) || c.CountsOnly {
		t.Fatalf("subscribe and flag: %+v", c)
	}
	s3 := h.State()
	if err := h.DeleteFolder(work.ID); err != nil {
		t.Fatal(err)
	}
	if c := mustChanges(t, h, s3, 10); !slices.Equal(c.Destroyed, []string{work.ID}) || len(c.Updated)+len(c.Created) != 0 {
		t.Fatalf("delete: %+v", c)
	}
	// Made and removed since the state: not told at all.
	if c := mustChanges(t, h, s1, 10); len(c.Created)+len(c.Destroyed) != 0 || !slices.Equal(c.Updated, []string{inbox}) {
		t.Fatalf("made and removed: %+v", c)
	}
	// A move renames a folder and the folders below it, with one change.
	a, _ := h.CreateFolder("A/B")
	s4 := h.State()
	parent, _ := h.FolderByName("A")
	if err := h.RenameFolder(parent.ID, "C"); err != nil {
		t.Fatal(err)
	}
	c = mustChanges(t, h, s4, 10)
	slices.Sort(c.Updated)
	want = []string{a.ID, parent.ID}
	slices.Sort(want)
	if !slices.Equal(c.Updated, want) {
		t.Fatalf("rename: %+v", c)
	}
	// ... which cannot be cut in two.
	if _, err := h.FolderChanges(s4, 1); !errors.Is(err, ErrStateUnknown) {
		t.Fatalf("cut a single change: %v", err)
	}
}

// With more changes than asked for, the changes come oldest first up to an intermediate state, and the rest
// from there.
func TestFolderChangesInSteps(t *testing.T) {
	_, h := changesHandle(t)
	s0 := h.State()
	var made []string
	for i := range 5 {
		fi, err := h.CreateFolder("F" + strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, fi.ID)
	}
	var got []string
	state := s0
	for range 10 {
		c := mustChanges(t, h, state, 2)
		if len(c.Created) > 2 {
			t.Fatalf("%+v", c)
		}
		got = append(got, c.Created...)
		state = c.NewState
		if !c.HasMore {
			break
		}
	}
	if !slices.Equal(got, made) || state != h.State() {
		t.Fatalf("%v %v", got, made)
	}
}

// A state from another epoch (a restart, another mailbox), from the future, or not a state, is unknown.
func TestUnknownStates(t *testing.T) {
	s, h := changesHandle(t)
	other, err := s.Open(Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "44444444-4444-4444-8444-444444444444"})
	if err != nil {
		t.Fatal(err)
	}
	epoch, seq, _ := strings.Cut(h.State(), "-")
	n, _ := strconv.ParseUint(seq, 10, 64)
	for _, st := range []string{
		"", "x", other.State(), epoch + "-" + strconv.FormatUint(n+1, 10), epoch + "-", epoch + "-+1", epoch + "-0" + seq,
		epoch + "--1", epoch + "-99999999999999999999999",
	} {
		if _, err := h.FolderChanges(st, 10); !errors.Is(err, ErrStateUnknown) {
			t.Fatalf("%q: %v", st, err)
		}
	}
	if _, err := h.FolderChanges(h.State(), 0); !errors.Is(err, ErrStateUnknown) {
		t.Fatal("limit 0")
	}
	reopened := reopenStore(t, s)
	h2 := open(t, reopened, h.mb)
	if _, err := h2.FolderChanges(h.State(), 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatal("a state from before a restart")
	}
}

// Removed folders are remembered up to a bound; a state older than what was forgotten is unknown.
func TestTombstonesAreBounded(t *testing.T) {
	var c changeLog = newChangeLog()
	list := []FolderInfo{{ID: "a"}}
	c.list(nil, list)
	old := c.state()
	for i := range maxTombstones + 1 {
		next := []FolderInfo{{ID: "a"}, {ID: "x" + strconv.Itoa(i)}}
		c.list(list, next)
		c.list(next, list)
	}
	if len(c.destroyed) != maxTombstones {
		t.Fatal(len(c.destroyed))
	}
	if _, ok := c.parse(old); ok {
		t.Fatal("a state older than the kept tombstones")
	}
	if _, ok := c.parse(c.state()); !ok {
		t.Fatal("the current state")
	}
}

// Summaries counts every folder's messages and unseen ones; DeleteEmptyFolder keeps a folder with messages.
func TestSummariesAndDeleteEmptyFolder(t *testing.T) {
	_, h := changesHandle(t)
	work, _ := h.CreateFolder("Work")
	m, _ := h.Append(work.ID, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if _, err := h.Append(work.ID, strings.NewReader("Subject: y\r\n\r\ny\r\n"), time.Now(), FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	sums, state := h.Summaries()
	if state != h.State() || len(sums) != len(h.Folders()) {
		t.Fatal(state)
	}
	i := slices.IndexFunc(sums, func(s FolderSummary) bool { return s.ID == work.ID })
	if i < 0 || sums[i].Messages != 2 || sums[i].Unseen != 1 || sums[i].Name != "Work" {
		t.Fatalf("%+v", sums)
	}
	if err := h.DeleteEmptyFolder(work.ID); !errors.Is(err, ErrFolderNotEmpty) {
		t.Fatal(err)
	}
	if _, err := h.Expunge(work.ID, []uint32{m.UID, m.UID + 1}); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteEmptyFolder(work.ID); err != nil {
		t.Fatal(err)
	}
	if err := h.DeleteEmptyFolder(h.Inbox()); !errors.Is(err, ErrNotAllowed) {
		t.Fatal(err)
	}
}
