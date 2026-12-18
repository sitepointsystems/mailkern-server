// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package extensions_test keeps the line between the core and the extensions built in this repository (#1427 S3):
// the core imports nothing of an extension, and an extension reaches the core only through its public packages (the
// extension API, package ext, and the public formats), never an internal one, so it can live in a module of its own
// (S5).
package extensions_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/sitepointsystems/mailkern-server/mailserver"

// distributions are the main packages that may import extensions: they choose what a binary is built with.
var distributions = []string{"cmd/mk-mail"}

// violations reads the imports of every Go file under root (the module's folder) and reports each that crosses the
// line, as "file: import".
func violations(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) && path != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		inExtension := strings.HasPrefix(rel, "extensions/")
		distribution := slices.Contains(distributions, filepath.ToSlash(filepath.Dir(rel)))
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			switch {
			case !inExtension && !distribution && strings.HasPrefix(p, module+"/extensions/"):
				out = append(out, rel+": the core imports "+p)
			case inExtension && strings.HasPrefix(p, module+"/internal/"):
				out = append(out, rel+": the extension imports "+p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The core packages import nothing of an extension, and an extension imports no internal package of the core: it
// uses only ext.Host and the public packages.
func TestTheCoreAndTheExtensionsKeepTheirLine(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if v := violations(t, root); len(v) > 0 {
		t.Fatalf("the line is crossed:\n%s", strings.Join(v, "\n"))
	}
}

// The check bites: a core package that imports an extension, and an extension that imports an internal package, are
// each found; the distribution's import is not.
func TestTheLineCheckFindsWhatCrossesIt(t *testing.T) {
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
	write("server/planted.go", "package server\n\nimport _ \""+module+"/extensions/sample\"\n")
	write("internal/jmapd/planted_test.go", "package jmapd\n\nimport _ \""+module+"/extensions/sample\"\n")
	write("extensions/sample/planted.go", "package sample\n\nimport _ \""+module+"/internal/store\"\n")
	write("cmd/mk-mail/main.go", "package main\n\nimport _ \""+module+"/extensions/sample\"\n")
	write("extensions/sample/fine.go", "package sample\n\nimport _ \""+module+"/ext\"\n")
	got := violations(t, root)
	slices.Sort(got)
	want := []string{
		"extensions/sample/planted.go: the extension imports " + module + "/internal/store",
		"internal/jmapd/planted_test.go: the core imports " + module + "/extensions/sample",
		"server/planted.go: the core imports " + module + "/extensions/sample",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
}
