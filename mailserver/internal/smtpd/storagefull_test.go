// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"context"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// storageRecipients: full@ is in a full mailbox, cap@ in a tenant at its storage cap (#1550); the rest as fakeRecipients.
type storageRecipients struct{ fakeRecipients }

func (r storageRecipients) Lookup(ctx context.Context, p Path) RecipientVerdict {
	switch {
	case p.Domain == "example.com" && p.Local == "full":
		return RecipientOverQuota
	case p.Domain == "example.com" && p.Local == "cap":
		return RecipientStorageFull
	}
	return r.fakeRecipients.Lookup(ctx, p)
}

// #1550: a recipient whose tenant is at its storage cap gets 452 4.2.2, worded apart from a full mailbox, is counted
// on its own, and its RCPT event says tenant_storage_full; a full mailbox's does not.
func TestATenantAtItsStorageCapDefersTheRecipient(t *testing.T) {
	srv, _ := newTestServer(t, nil, storageRecipients{}, nil)
	m := &trace.Memory{}
	srv.SetTrace(m)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<cap@example.com>", 452, "4.2.2", "organisation's mail storage is full")
	c.cmd("RCPT TO:<full@example.com>", 452, "4.2.2", "Mailbox full")
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("QUIT", 221)
	counts := srv.Counters()
	if counts[CountTenantStorageFull] != 1 || counts[CountRecipientOverQuota] != 1 {
		t.Fatalf("counters: %v", counts)
	}
	var rcpts []string
	for _, e := range m.Events("") {
		if e.Name == trace.Rcpt {
			rcpts = append(rcpts, data(t, e))
		}
	}
	if len(rcpts) != 3 || !strings.Contains(rcpts[0], `"why":"tenant_storage_full"`) || strings.Contains(rcpts[1], `"why"`) || strings.Contains(rcpts[2], `"why"`) {
		t.Fatalf("rcpt events: %v", rcpts)
	}
}
