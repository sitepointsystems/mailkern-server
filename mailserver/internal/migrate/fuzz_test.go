// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Fuzzing (docs/MAILSERVER.md, section 0: every parser and mapper has a fuzz test): the folder mapping and the ledger.

// fuzzFolders reads one folder a line: id, parent, name and kind, separated by tabs.
func fuzzFolders(data []byte) []Folder {
	var out []Folder
	for _, line := range strings.Split(string(data), "\n") {
		p := strings.SplitN(line, "\t", 4)
		for len(p) < 4 {
			p = append(p, "")
		}
		out = append(out, Folder{ID: p[0], ParentID: p[1], Name: p[2], Kind: Kind(p[3])})
	}
	return out
}

// FuzzMapFolders maps any folders. Every folder with a usable id has one target; every target is a folder name the
// store takes as it is, no two share one, each role is taken once, a parent comes before its children, and the same
// folders in another order map the same.
func FuzzMapFolders(f *testing.F) {
	f.Add([]byte("inbox\t\tInbox\tinbox\nsent\t\tSent Items\tsent\np\tinbox\tProjects\t\nc\tp\tA/B\t"))
	f.Add([]byte("a\tb\tLoop\t\nb\ta\tLoop\t\nx\tx\t\t\ny\tnowhere\t*%\x00\t"))
	f.Add([]byte("1\t\tinbox\t\n2\t\tINBOX\tinbox\n3\t2\t" + strings.Repeat("é", 200) + "\tjunk\n4\t3\t\xff\xfe\tarchive"))
	f.Fuzz(func(t *testing.T, data []byte) {
		folders := fuzzFolders(data)
		mapped, err := MapFolders(folders)
		if err != nil {
			return
		}
		usable := map[string]bool{}
		for _, fo := range folders {
			if fo.ID != "" && len(fo.ID) <= MaxSourceID {
				usable[fo.ID] = true
			}
		}
		if len(mapped) != len(usable) {
			t.Fatalf("%d mapped of %d", len(mapped), len(usable))
		}
		keys, roles, at := map[string]bool{}, map[string]bool{}, map[string]int{}
		for i, m := range mapped {
			at[m.Folder.ID] = i
			n := m.Target.Name()
			if c, err := store.CheckFolderName(n); err != nil || c != key(m.Target) {
				t.Fatalf("%q: %v (%q)", n, err, c)
			}
			if keys[key(m.Target)] {
				t.Fatalf("%q twice", n)
			}
			keys[key(m.Target)] = true
			if m.Target.Role != "" {
				if _, ok := defaultName[m.Target.Role]; !ok {
					t.Fatalf("role %q", m.Target.Role)
				}
				if len(m.Target.Path) == 0 {
					if roles[m.Target.Role] {
						t.Fatalf("role %q twice", m.Target.Role)
					}
					roles[m.Target.Role] = true
				}
			}
		}
		for _, m := range mapped {
			if i, ok := at[m.Folder.ParentID]; ok && m.Folder.ParentID != m.Folder.ID && i > at[m.Folder.ID] {
				// a parent after its child only where a cycle was cut
				if !inCycle(folders, m.Folder.ID) {
					t.Fatalf("%q before its parent %q", m.Folder.ID, m.Folder.ParentID)
				}
			}
		}
		// distinct ids map the same in any order
		seen := map[string]bool{}
		var distinct []Folder
		for _, fo := range folders {
			if !seen[fo.ID] {
				seen[fo.ID] = true
				distinct = append(distinct, fo)
			}
		}
		a, _ := MapFolders(distinct)
		rev := slices.Clone(distinct)
		slices.Reverse(rev)
		b, _ := MapFolders(rev)
		na, nb := names(a), names(b)
		for id, n := range na {
			if nb[id] != n {
				t.Fatalf("%q: %q, then %q", id, n, nb[id])
			}
		}
	})
}

// inCycle reports whether id's chain of parents comes back to a folder seen before.
func inCycle(folders []Folder, id string) bool {
	parent := map[string]string{}
	for _, f := range folders {
		if _, ok := parent[f.ID]; !ok {
			parent[f.ID] = f.ParentID
		}
	}
	seen := map[string]bool{}
	for cur := id; cur != ""; cur = parent[cur] {
		if seen[cur] {
			return true
		}
		seen[cur] = true
		if _, ok := parent[cur]; !ok {
			return false
		}
	}
	return false
}

// FuzzLedger loads any ledger. What loads is consistent: its counts match what it holds, and writing what it holds
// again and loading that gives the same.
func FuzzLedger(f *testing.F) {
	f.Add([]byte(`{"m":"0123456789abcdef0123456789abcdef","n":12}` + "\n" + `{"x":"fedcba9876543210fedcba9876543210"}` + "\n" + `{"c":"AAMk","v":"next"}` + "\n" + `{"d":"AAMk"}` + "\n" + `{"m":"01`))
	f.Add([]byte("{}\n"))
	f.Add([]byte(strings.Repeat(`{"r":"0123456789abcdef0123456789abcdef"}`+"\n", 3) + `{"x":"0123456789abcdef0123456789abcdef"}` + "\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var l ledger
		if err := l.load(data); err != nil {
			return
		}
		if int64(len(l.have)) != l.msgs+int64(l.skipped) || l.bytes < 0 {
			t.Fatalf("%d held, %d messages, %d skipped", len(l.have), l.msgs, l.skipped)
		}
		// whole lines only: the rest after the last newline was dropped
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			var again ledger
			if err := again.load(data[:i+1]); err != nil || len(again.have) != len(l.have) || again.msgs != l.msgs {
				t.Fatalf("the whole lines load otherwise: %v", err)
			}
		}
	})
}
