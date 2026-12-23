// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A revoked login (#1548 S5) ends its session with BYE, while it waits for a command and while it idles; another
// mailbox's session stays.
func TestARevokedSessionGetsBye(t *testing.T) {
	srv := newTestServer(t, nil)
	reg := sessions.New()
	srv.SetSessions(reg)
	one := loggedIn(t, srv)
	two, _ := greeted(t, srv)
	two.ok("LOGIN " + userTwo + " " + passTwo)
	if reg.Len() != 2 {
		t.Fatalf("%d open sessions", reg.Len())
	}
	open := reg.Of(func(m store.Mailbox) bool { return m.ID == mailboxOne })
	if len(open) != 1 || open[0].Protocol != "imap" || open[0].Address != userOne || open[0].Selector != "" {
		t.Fatalf("%+v", open)
	}
	open[0].End()
	lines := one.expectClosed()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "* BYE [UNAVAILABLE] This login is no longer valid") {
		t.Fatalf("%q", lines)
	}
	two.ok("NOOP")
	if reg.Len() != 1 {
		t.Fatalf("the ended session is still open: %d", reg.Len())
	}
	if srv.Counters()[CountRevoked] != 1 {
		t.Fatal(srv.Counters())
	}

	// in IDLE
	two.ok("SELECT INBOX")
	two.send("i1 IDLE\r\n")
	if l := two.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatal(l)
	}
	time.Sleep(20 * time.Millisecond)
	for _, s := range reg.Of(func(store.Mailbox) bool { return true }) {
		s.End()
	}
	lines = two.expectClosed()
	if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "* BYE [UNAVAILABLE]") {
		t.Fatalf("%q", lines)
	}
	if reg.Len() != 0 {
		t.Fatal(reg.Len())
	}
}

// Without a registry nothing is kept, and a session goes on as before.
func TestNoRegistryKeepsNothing(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	c.ok("NOOP")
}
