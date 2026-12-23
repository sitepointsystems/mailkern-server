// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A session open while its mailbox is erased (#1570): from the beginning of the erasure on it gets an error, and no
// byte of a message comes out of it.

func TestASessionOpenDuringAnErasureReadsNothingMore(t *testing.T) {
	srv, c := fetchSetup(t)
	c.ok("UID FETCH 1 (BODY.PEEK[])") // it reads, before
	mb := store.Mailbox{Tenant: tenantStore, ID: mailboxOne}
	if err := srv.store.BeginRemoval(mb, store.Removal{Erase: true, Erasure: "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"}); err != nil {
		t.Fatal(err)
	}
	lines, status := c.run("UID FETCH 1:* (BODY.PEEK[])")
	if strings.HasPrefix(status, "OK") {
		t.Errorf("FETCH after the erasure began: %q %q", status, lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "Just text") || strings.Contains(l, "BODY[]") {
			t.Errorf("a message came out: %q", l)
		}
	}
	if err := srv.store.FinishRemoval(mb); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"UID FETCH 1 (BODY.PEEK[])", "SELECT INBOX", "APPEND INBOX {5+}\r\nhello"} {
		lines, status := c.run(cmd)
		if strings.HasPrefix(status, "OK") {
			t.Errorf("%s after the erasure: %q %q", cmd, status, lines)
		}
		for _, l := range lines {
			if strings.Contains(l, "Just text") {
				t.Errorf("a message came out: %q", l)
			}
		}
	}
}
