// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package extensions_test

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The guard (#1491, #1427 S5, #2873): the core knows no extension by name, so a build can leave the device sync
// extension out. Every file of the module is read, whatever its kind, and outside the paths in unguarded none may name
// the protocol, its binary format, its code pages, the path its clients use, the Autodiscover schema that points at
// it, or the Apple payload that sets it up.
//
// The words are put together here so this file does not hold them itself.
var guarded = []string{
	"active" + "sync",
	"wb" + "xml",
	"air" + "sync",
	"folder" + "hierarchy",
	"mobile" + "sync",
	"com.apple." + "eas",
	"microsoft-server-" + "active" + "sync",
}

// unguarded are the paths that may hold them: the extension's own folder, and the main package that builds it in.
var unguarded = []string{"extensions/" + "active" + "sync/", "cmd/mk-mail/main.go"}

// guardFindings reads every file under root and reports each that holds a guarded word, as "file: word".
func guardFindings(t *testing.T, root string, skip []string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (strings.HasPrefix(d.Name(), ".") || slices.Contains(skip, rel+"/")) {
				return filepath.SkipDir
			}
			return nil
		}
		if slices.Contains(skip, rel) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lower := bytes.ToLower(data)
		for _, w := range guarded {
			if bytes.Contains(lower, []byte(w)) {
				out = append(out, rel+": "+w)
			}
		}
		lowerName := strings.ToLower(rel)
		for _, w := range guarded {
			if strings.Contains(lowerName, w) {
				out = append(out, rel+": the name holds "+w)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The core's module holds none of the guarded words outside the extension and the main package that builds it in.
func TestTheCoreHoldsNoDeviceSyncCode(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if v := guardFindings(t, root, unguarded); len(v) > 0 {
		t.Fatalf("the core holds what belongs to the extension:\n%s", strings.Join(v, "\n"))
	}
}

// The guard bites: a planted handler for the protocol's path, a code page table, a fixture of the binary format and
// a doc, in any case and in a file of any kind, are each found, and so is a copy of the extension's folder elsewhere;
// the extension's own folder and the main package that builds it in are not.
func TestTheGuardFindsWhatIsPlanted(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("server/planted.go", "package server\n\nconst path = \"/Microsoft-Server-"+"Active"+"Sync\"\n")
	write("internal/codepages.go", "package internal\n\nvar pages = []string{\"Air"+"Sync\", \"Folder"+"Hierarchy\"}\n")
	write("internal/testdata/sync.wb"+"xml", "\x03\x01\x6a\x00")
	write("docs/notes.md", "The WB"+"XML parser.\n")
	write("fine/fine.go", "package fine\n")
	write("extensions/"+"active"+"sync/handler.go", "package x\n\nconst p = \"/Microsoft-Server-"+"Active"+"Sync\"\n")
	write("cmd/mk-mail/main.go", "package main\n\nimport _ \"x/"+"active"+"sync\"\n")
	write("internal/"+"active"+"sync/handler.go", "package x\n\nconst p = \"/Microsoft-Server-"+"Active"+"Sync\"\n")
	got := guardFindings(t, root, unguarded)
	slices.Sort(got)
	want := []string{
		"docs/notes.md: " + guarded[1],
		"internal/codepages.go: " + guarded[2],
		"internal/codepages.go: " + guarded[3],
		"internal/testdata/sync.wb" + "xml: the name holds " + guarded[1],
		"server/planted.go: " + guarded[0],
		"server/planted.go: " + guarded[6],
		"internal/" + "active" + "sync/handler.go: " + guarded[0],
		"internal/" + "active" + "sync/handler.go: " + guarded[6],
		"internal/" + "active" + "sync/handler.go: the name holds " + guarded[0],
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
