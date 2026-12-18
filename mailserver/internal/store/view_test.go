// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A view's state moves only with a change about one of its folders, and its changes leave out the others': a
// message, a thread, a folder made, renamed or removed. A move counts in both folders.
func TestViewStateAndChanges(t *testing.T) {
	_, h := changesHandle(t)
	shown, err := h.CreateFolder("Shown")
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := h.CreateFolder("Hidden")
	if err != nil {
		t.Fatal(err)
	}
	view := func(f string) bool { return f == shown.ID }
	s0 := h.ViewState(view)
	add := func(folder string) Message {
		t.Helper()
		m, err := h.Append(folder, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	inHidden := add(hidden.ID)
	if _, err := h.SetFlags(hidden.ID, inHidden.UID, FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.CreateFolder("Hidden/Below"); err != nil {
		t.Fatal(err)
	}
	if s := h.ViewState(view); s != s0 {
		t.Fatalf("hidden changes moved the view's state: %s %s", s0, s)
	}
	if h.State() == s0 {
		t.Fatal("the mailbox's own state did not move")
	}
	for name, get := range map[string]func() ([]string, string, error){
		"emails": func() ([]string, string, error) {
			c, err := h.EmailChangesIn(s0, 100, view)
			return slices.Concat(c.Created, c.Updated, c.Destroyed), c.NewState, err
		},
		"threads": func() ([]string, string, error) {
			c, err := h.ThreadChangesIn(s0, 100, view)
			return slices.Concat(c.Created, c.Updated, c.Destroyed), c.NewState, err
		},
		"folders": func() ([]string, string, error) {
			c, err := h.FolderChangesIn(s0, 100, view)
			return slices.Concat(c.Created, c.Updated, c.Destroyed), c.NewState, err
		},
	} {
		got, ns, err := get()
		if err != nil || len(got) != 0 || ns != s0 {
			t.Fatalf("%s: %v %s %v", name, got, ns, err)
		}
	}

	inShown := add(shown.ID)
	s1 := h.ViewState(view)
	if s1 == s0 {
		t.Fatal("a shown change did not move the view's state")
	}
	c, err := h.EmailChangesIn(s0, 100, view)
	if err != nil || !slices.Equal(c.Created, []string{inShown.Blob}) || c.NewState != s1 {
		t.Fatalf("%+v %v", c, err)
	}
	fc, err := h.FolderChangesIn(s0, 100, view)
	if err != nil || !slices.Equal(fc.Updated, []string{shown.ID}) || len(fc.Created) != 0 || fc.NewState != s1 {
		t.Fatalf("%+v %v", fc, err)
	}

	// Moved to the hidden folder: an update in the view (the caller sees it is gone), and the thread's too.
	if _, err := h.Move(shown.ID, inShown.UID, hidden.ID); err != nil {
		t.Fatal(err)
	}
	s2 := h.ViewState(view)
	c, err = h.EmailChangesIn(s1, 100, view)
	if err != nil || !slices.Equal(c.Updated, []string{inShown.Blob}) || c.NewState != s2 {
		t.Fatalf("moved: %+v %v", c, err)
	}
	tc, err := h.ThreadChangesIn(s1, 100, view)
	if err != nil || !slices.Equal(tc.Updated, []string{inShown.Thread}) {
		t.Fatalf("its thread: %+v %v", tc, err)
	}
	// Paging stops at the last change taken, so the next page starts after it.
	add(shown.ID)
	add(hidden.ID)
	last := add(shown.ID)
	c, err = h.EmailChangesIn(s2, 1, view)
	if err != nil || !c.HasMore || len(c.Created) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = h.EmailChangesIn(c.NewState, 1, view)
	if err != nil || c.HasMore || !slices.Equal(c.Created, []string{last.Blob}) {
		t.Fatalf("the second page: %+v %v", c, err)
	}

	// A shown folder removed is a change of the view; the state never passes the mailbox's.
	s3 := h.ViewState(view)
	if err := h.DeleteFolder(shown.ID); err != nil {
		t.Fatal(err)
	}
	fc, err = h.FolderChangesIn(s3, 100, view)
	if err != nil || !slices.Equal(fc.Destroyed, []string{shown.ID}) || fc.NewState == s3 {
		t.Fatalf("removed: %+v %v", fc, err)
	}
	if _, err := h.EmailChangesIn(h.State(), 1, view); err != nil {
		t.Fatalf("the mailbox's state is one the view can be asked from: %v", err)
	}
	if v, ok := h.changes.parse(h.ViewState(view)); !ok || v > h.changes.seq {
		t.Fatalf("%d", v)
	}
}

// A view with no folder still has a state the logs can bring forward, after the logs have dropped old changes.
func TestViewStateAfterTheLogsForget(t *testing.T) {
	old := maxObjEvents
	maxObjEvents = 4
	t.Cleanup(func() { maxObjEvents = old })
	_, h := changesHandle(t)
	for range 10 {
		if _, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	none := func(string) bool { return false }
	s := h.ViewState(none)
	if _, err := h.EmailChangesIn(s, 10, none); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	if _, err := h.ThreadChangesIn(s, 10, none); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
}
