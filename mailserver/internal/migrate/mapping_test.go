// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func names(m []Mapped) map[string]string {
	out := map[string]string{}
	for _, x := range m {
		out[x.Folder.ID] = x.Target.Name()
	}
	return out
}

// A part of the source (the Online Archive, #1116) is mapped by itself: its folders merge with the mailbox's of the
// same names and roles, never with one another's, after the mailbox's own; a parent is looked for in the part only.
func TestMapFoldersParts(t *testing.T) {
	folders := []Folder{
		{ID: "a:inbox", Name: "Inbox", Kind: KindInbox, Part: "archive"},
		{ID: "a:p", ParentID: "a:inbox", Name: "Projects", Part: "archive"},
		{ID: "a:old", Name: "Old", Part: "archive"},
		{ID: "a:old2", Name: "Old", Part: "archive"},
		{ID: "a:orphan", ParentID: "inbox", Name: "Orphan", Part: "archive"},
		{ID: "inbox", Name: "Inbox", Kind: KindInbox},
		{ID: "p", ParentID: "inbox", Name: "Projects"},
		{ID: "old", Name: "Old"},
	}
	mapped, err := MapFolders(folders)
	if err != nil {
		t.Fatal(err)
	}
	got := names(mapped)
	want := map[string]string{"inbox": "INBOX", "p": "INBOX/Projects", "old": "Old",
		"a:inbox": "INBOX", "a:p": "INBOX/Projects", "a:old": "Old", "a:old2": "Old (2)", "a:orphan": "Orphan"}
	for id, n := range want {
		if got[id] != n {
			t.Errorf("%s: %q, want %q", id, got[id], n)
		}
	}
	for i, m := range mapped {
		if (i < 3) != (m.Folder.Part == "") {
			t.Fatalf("the mailbox's folders are not first: %+v", mapped)
		}
	}
}

func TestMapFolders(t *testing.T) {
	folders := []Folder{
		{ID: "c", ParentID: "b", Name: "Child"},
		{ID: "b", ParentID: "inbox", Name: "Projects"},
		{ID: "inbox", Name: "Inbox", Kind: KindInbox},
		{ID: "sent", Name: "Sent Items", Kind: KindSent},
		{ID: "sent2", Name: "Sent", Kind: KindSent},  // two of a kind: the first by name takes the role, the other is mapped by its name
		{ID: "sentx", Name: "Sent", Kind: KindOther}, // a folder named like a role's
		{ID: "odd", Name: " a/b*c%d\x01e\u0085f� ", Kind: KindOther},
		{ID: "empty", Name: "   "},
		{ID: "orphan", ParentID: "nowhere", Name: "Orphan"},
		{ID: "self", ParentID: "self", Name: "Self"},
		{ID: "loop1", ParentID: "loop2", Name: "Loop"},
		{ID: "loop2", ParentID: "loop1", Name: "Loop"},
		{ID: "", Name: "no id"},
		{ID: "inbox", Name: "a repeated id"},
		{ID: "lower", Name: "inbox"},
	}
	mapped, err := MapFolders(folders)
	if err != nil {
		t.Fatal(err)
	}
	got := names(mapped)
	want := map[string]string{
		"inbox": "INBOX", "b": "INBOX/Projects", "c": "INBOX/Projects/Child",
		"sent2": "Sent", "sent": "Sent Items", "sentx": "Sent (2)",
		"odd": "a-b-c-d e f", "empty": "Folder", "orphan": "Orphan", "self": "Self",
		"loop1": "Loop", "loop2": "Loop/Loop", "lower": "inbox (2)",
	}
	for id, n := range want {
		if got[id] != n {
			t.Errorf("%s: %q, want %q", id, got[id], n)
		}
	}
	if len(got) != len(want) {
		t.Errorf("mapped %v", got)
	}
	// parents before their children
	at := map[string]int{}
	for i, m := range mapped {
		at[m.Folder.ID] = i
	}
	if at["inbox"] > at["b"] || at["b"] > at["c"] {
		t.Errorf("order %v", mapped)
	}
	// the roles
	for _, m := range mapped {
		if (m.Target.Role == "sent" && len(m.Target.Path) == 0) != (m.Folder.ID == "sent2") {
			t.Errorf("%s has role %q", m.Folder.ID, m.Target.Role)
		}
	}
	// the same in any order
	rev := slices.Clone(folders[:13])
	slices.Reverse(rev)
	again, _ := MapFolders(rev)
	g2 := names(again)
	for id, n := range want {
		if id != "lower" && g2[id] != n {
			t.Errorf("reversed %s: %q, want %q", id, g2[id], n)
		}
	}
}

func TestMapFoldersLimits(t *testing.T) {
	// deeper than the store allows: a sibling of its parent at the last level
	var deep []Folder
	parent := ""
	for i := range 20 {
		id := "d" + string(rune('a'+i))
		deep = append(deep, Folder{ID: id, ParentID: parent, Name: strings.Repeat("n", 200)})
		parent = id
	}
	mapped, err := MapFolders(deep)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range mapped {
		n := m.Target.Name()
		if c, err := store.CheckFolderName(n); err != nil || c != n {
			t.Fatalf("%q: %v", n, err)
		}
		if seen[n] {
			t.Fatalf("%q twice", n)
		}
		seen[n] = true
	}
	// a long name is cut on a character's boundary
	long, _ := MapFolders([]Folder{{ID: "l", Name: strings.Repeat("ø", 300)}})
	if n := long[0].Target.Name(); len(n) > store.MaxNamePart || !strings.HasPrefix(n, "øøø") {
		t.Errorf("%d bytes", len(n))
	}
	// more folders than a mailbox holds
	many := make([]Folder, MaxSourceFolders+1)
	for i := range many {
		many[i] = Folder{ID: strings.Repeat("x", i%7+1) + string(rune(0x100+i)), Name: "F"}
	}
	if _, err := MapFolders(many); err == nil {
		t.Error("too many folders were mapped")
	}
}

func TestFlags(t *testing.T) {
	if Flags(Message{}) != 0 || Flags(Message{Read: true, Flagged: true}) != store.FlagSeen|store.FlagFlagged || Flags(Message{Answered: true, Draft: true}) != store.FlagAnswered|store.FlagDraft {
		t.Fatal("flags")
	}
}
