// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func notesReaderFixture(t *testing.T) (*Notes, *store.Handle) {
	t.Helper()
	st, err := store.New(t.TempDir(), slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	n, err := NewNotes(st, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(mbOne)
	if err != nil {
		t.Fatal(err)
	}
	return n, h
}

func appendNote(t *testing.T, h *store.Handle, folder string, note applenote.Note) {
	t.Helper()
	raw, err := applenote.Build(note)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(notesFolderOf(t, h, folder), strings.NewReader(string(raw)), note.Updated, 0, nil); err != nil {
		t.Fatal(err)
	}
}

// The control plane's reader gives the same notes as Note/get, the last changed first, searched by title or folder,
// paged; one note as text with its attachments named, never as HTML.
func TestNotesReaderListsAndReads(t *testing.T) {
	n, h := notesReaderFixture(t)
	if _, err := NewNotes(nil, slog.Default()); err == nil {
		t.Fatal("a reader without a store")
	}
	empty, err := n.List(mbOne, "", 0, 50)
	if err != nil || empty.Total != 0 || len(empty.Notes) != 0 || empty.Next != -1 {
		t.Fatalf("no notes: %+v %v", empty, err)
	}
	// the iPhone's own note, as captured, in "Notes"
	if _, err := h.Append(notesFolderOf(t, h, "Notes"), strings.NewReader(appleNote), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	appendNote(t, h, "Notes/Work", applenote.Note{UID: "W-1", Title: "Plan", HTML: "<div>Plan</div><div>Step <b>one</b> &amp; two</div><script>x()</script>", Created: day, Updated: day, From: "one@example.com", Domain: "example.com"})
	// an edit of the same note: the newer version counts
	appendNote(t, h, "Notes/Work", applenote.Note{UID: "W-1", Title: "Plan v2", HTML: "<div>Plan v2</div>", Created: day, Updated: day.Add(time.Hour), From: "one@example.com", Domain: "example.com"})
	// a plain message in a Notes folder is not a note, nor is a note-shaped message outside the Notes folders
	if _, err := h.Append(notesFolderOf(t, h, "Notes"), strings.NewReader("Subject: hi\r\n\r\nplain\r\n"), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	inbox, _ := h.FolderByName("INBOX")
	if _, err := h.Append(inbox.ID, strings.NewReader(appleNote), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}

	list, err := n.List(mbOne, "", 0, 50)
	if err != nil || list.Total != 2 || len(list.Notes) != 2 || list.Next != -1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	first, second := list.Notes[0], list.Notes[1]
	if first.Title != "Plan v2" || first.Folder != "Notes/Work" || first.UID != "W-1" || first.Note != applenote.NoteID("uid:W-1") || first.Modified != day.Add(time.Hour).Unix() || first.Created != day.Unix() {
		t.Fatalf("the newest: %+v", first)
	}
	if second.Title != "Shopping" || second.Folder != "Notes" || second.UID != appleUID || second.Size <= 0 {
		t.Fatalf("the Apple note: %+v", second)
	}
	// the id is the JMAP Note id: applenote.NoteID of the identifier
	if second.Note != applenote.NoteID("uid:"+appleUID) {
		t.Fatalf("the Apple note's id %q", second.Note)
	}

	for q, want := range map[string]int{"SHOP": 1, "work": 1, "plan": 1, "nothing": 0, "  ": 2} {
		if l, err := n.List(mbOne, q, 0, 50); err != nil || l.Total != want {
			t.Fatalf("query %q: %+v %v", q, l, err)
		}
	}
	page, err := n.List(mbOne, "", 0, 1)
	if err != nil || len(page.Notes) != 1 || page.Next != 1 || page.Total != 2 {
		t.Fatalf("page 1: %+v %v", page, err)
	}
	if page, err = n.List(mbOne, "", 1, 1); err != nil || len(page.Notes) != 1 || page.Next != -1 || page.Notes[0].Title != "Shopping" {
		t.Fatalf("page 2: %+v %v", page, err)
	}
	if page, err = n.List(mbOne, "", 9, 1); err != nil || len(page.Notes) != 0 {
		t.Fatalf("past the end: %+v %v", page, err)
	}
	for _, bad := range []struct{ off, max int }{{-1, 1}, {0, 0}, {0, MaxNotesPage + 1}} {
		if _, err := n.List(mbOne, "", bad.off, bad.max); err == nil {
			t.Fatalf("offset %d max %d", bad.off, bad.max)
		}
	}
	if _, err := n.List(mbOne, strings.Repeat("x", MaxNoteQuery+1), 0, 1); err == nil {
		t.Fatal("a long query")
	}

	d, err := n.Note(mbOne, first.Note)
	if err != nil || d.Title != "Plan v2" || d.Text != "Plan v2" || d.Truncated || len(d.Attachments) != 0 {
		t.Fatalf("the edited note: %+v %v", d, err)
	}
	d, err = n.Note(mbOne, second.Note)
	if err != nil || d.Text != "Shopping\nMilk" || strings.Contains(d.Text, "<") {
		t.Fatalf("the Apple note: %+v %v", d, err)
	}
	for _, id := range []string{"", "n", "N" + strings.Repeat("0", 24), "n" + strings.Repeat("0", 24), "../etc/passwd"} {
		if _, err := n.Note(mbOne, id); !errors.Is(err, ErrNoteNotFound) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
	if _, err := n.List(store.Mailbox{Tenant: "x", ID: "y"}, "", 0, 1); err == nil {
		t.Fatal("ids that are not store ids")
	}
}

// A long note is cut at MaxNoteText and says so.
func TestNotesReaderCutsALongNote(t *testing.T) {
	n, h := notesReaderFixture(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	appendNote(t, h, "Notes", applenote.Note{UID: "L-1", Title: "Long", HTML: "<div>" + strings.Repeat("abcdé ", MaxNoteText/5) + "</div>", Created: now, Updated: now, From: "one@example.com", Domain: "example.com"})
	d, err := n.Note(mbOne, applenote.NoteID("uid:L-1"))
	if err != nil || !d.Truncated || len(d.Text) > MaxNoteText || !strings.HasPrefix(d.Text, "abcdé") {
		t.Fatalf("long: truncated %v, %d bytes, %v", d.Truncated, len(d.Text), err)
	}
}
