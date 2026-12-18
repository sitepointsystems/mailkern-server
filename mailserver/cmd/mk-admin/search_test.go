// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// search-check tells a missing, a whole and a damaged index apart and changes none; search-rebuild makes it whole.
func TestSearchCheckAndRebuild(t *testing.T) {
	root := mailStore(t)
	line := "search " + adminTenant + " " + adminMB.ID + " "
	run := func(want int, has string, args ...string) {
		t.Helper()
		code, out, errOut := runAdmin(t, append(args, "-store", root)...)
		if code != want || !strings.Contains(out+errOut, has) {
			t.Fatalf("%v: exit %d, not %d with %q:\n%s%s", args, code, want, has, out, errOut)
		}
	}
	dir, err := store.Path(root, store.Loc{Kind: store.KindSearch, Mailbox: adminMB})
	if err != nil {
		t.Fatal(err)
	}

	run(0, line+"exists=false messages=3 indexed=0 ", "search-check")
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("search-check made an index: %v", err)
	}
	run(0, line+"exists=true messages=3 indexed=3 dead=0 segments=1 fresh=0 ", "search-rebuild")
	run(0, line+"exists=true messages=3 indexed=3 dead=0 segments=1 fresh=0 ", "search-check", "-tenant", adminTenant, "-mailbox", adminMB.ID)

	segs, _ := filepath.Glob(filepath.Join(dir, "seg-*.six"))
	if len(segs) != 1 {
		t.Fatalf("%v", segs)
	}
	data, err := os.ReadFile(segs[0])
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] ^= 1
	if err := os.WriteFile(segs[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
	run(1, "the segment is damaged", "search-check")
	if now, _ := os.ReadFile(segs[0]); string(now) != string(data) {
		t.Fatal("search-check changed the index")
	}
	run(0, "indexed=3 dead=0 segments=1 ", "search-rebuild", "-tenant", adminTenant)
	run(0, "damaged=0", "search-check")

	run(1, "no such mailbox", "search-check", "-tenant", adminTenant, "-mailbox", adminTenant)
	run(2, "[-tenant ID [-mailbox ID]]", "search-rebuild", "-mailbox", adminMB.ID)
	run(2, "[-tenant ID [-mailbox ID]]", "search-rebuild", "-tenant", "..")
	run(2, "[-tenant ID [-mailbox ID]]", "search-check", "more")
}
