// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A target file another user owns is refused; this user's and root's are accepted.
func TestATargetFileOfAnotherUserIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(p, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	me := uint32(os.Getuid())
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateMode(p, info, me); err != nil {
		t.Fatal(err)
	}
	other := me + 1
	if me == 0 {
		// root: hand the file to another user, and check as root
		if err := os.Chown(p, 12345, 12345); err != nil {
			t.Fatal(err)
		}
		if info, err = os.Stat(p); err != nil {
			t.Fatal(err)
		}
		other = 0
	}
	if err := checkPrivateMode(p, info, other); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Fatal(err)
	}
}
