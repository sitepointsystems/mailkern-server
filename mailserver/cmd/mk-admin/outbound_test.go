// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// #1553: outbound-damaged lists what mk-mail moved to damaged/, in name order, and removes nothing.
func TestOutboundDamaged(t *testing.T) {
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	if code := run([]string{"outbound-damaged", "-dir", dir}, nil, &out, &errOut); code != 0 || out.String() != "outbound-damaged files=0\n" {
		t.Fatalf("no damaged/: %d %q %q", code, out.String(), errOut.String())
	}
	damaged := filepath.Join(dir, "damaged")
	if err := os.MkdirAll(damaged, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"b.json": "{", "a.eml": "Subject: x\r\n\r\n", "a.json": "{}"} {
		if err := os.WriteFile(filepath.Join(damaged, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if code := run([]string{"outbound-damaged", "-dir", dir}, nil, &out, &errOut); code != 0 {
		t.Fatalf("%d %q", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "damaged a.eml bytes=14 ") || !strings.HasPrefix(lines[1], "damaged a.json bytes=2 ") ||
		!strings.HasPrefix(lines[2], "damaged b.json bytes=1 ") || lines[3] != "outbound-damaged files=3" {
		t.Fatalf("listing: %q", out.String())
	}
	if left, _ := os.ReadDir(damaged); len(left) != 3 {
		t.Fatalf("files removed: %d left", len(left))
	}
	if code := run([]string{"outbound-damaged", "extra"}, nil, &out, &errOut); code != 2 {
		t.Fatalf("an extra argument: %d", code)
	}
}
