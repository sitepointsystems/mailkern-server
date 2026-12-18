// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending as another mailbox (M8.2d, work item #943). viewer may send as a mailbox, or on its behalf, when it holds
// "p" (Post) on that mailbox's Inbox: a shared mailbox's members have it with their full access, and a mailbox
// grants it to another of its tenant like any right (IMAP SETACL INBOX <address> +p, JMAP shareWith's maySubmit).
// Only the mailbox's own address counts, never one of its aliases, and never a mailbox of another tenant. The right is
// read again at every question, so a member taken off or a "p" taken away counts at the next message.

// SendAs finds the mailbox at address and reports whether viewer may send as it. It answers false for an unknown
// address, viewer's own mailbox, a mailbox of another tenant and one that gives viewer no "p" alike.
func (s *Service) SendAs(viewer store.Mailbox, address string) (Principal, bool) {
	if !viewer.Valid() {
		return Principal{}, false
	}
	p, ok := s.Principal(address)
	if !ok || !strings.EqualFold(p.Address, address) || p.Mailbox == viewer || p.Mailbox.Tenant != viewer.Tenant {
		return Principal{}, false
	}
	if !s.maySendAs(viewer, p) {
		return Principal{}, false
	}
	return p, true
}

// SendAsOwners are the mailboxes viewer may send as, by address: JMAP's Identities besides the account's own.
func (s *Service) SendAsOwners(viewer store.Mailbox) []Principal {
	var out []Principal
	for _, p := range s.Owners(viewer) {
		if s.maySendAs(viewer, p) {
			out = append(out, p)
		}
	}
	return out
}

// maySendAs is "p" on the Inbox of p's mailbox. A store that cannot be opened leaves only a member's rights, which do
// not depend on a folder.
func (s *Service) maySendAs(viewer store.Mailbox, p Principal) bool {
	inbox := ""
	if h, err := s.st.Open(p.Mailbox); err == nil {
		inbox = h.Inbox()
	}
	return s.Rights(viewer, p.Mailbox, inbox).Has(Post)
}
