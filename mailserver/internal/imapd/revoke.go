// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
)

// CountRevoked counts the sessions ended because their login was revoked (#1548 S5).
const CountRevoked = "revoked"

// SetSessions makes the server keep its logged-in sessions in reg, so the control plane's change feed can end the ones
// whose login it revoked (#1548 S5): a password changed, an app password revoked, the mailbox paused or deleted,
// IMAP taken away, the tenant suspended. Call it before serving; listeners that share limits may share reg.
func (s *Server) SetSessions(reg *sessions.Registry) { s.open = reg }

// register adds the logged-in session to the open sessions, with how it logged in; never the password.
func (s *session) register(pass string) {
	if s.srv.open == nil {
		return
	}
	s.unregister = s.srv.open.Add(sessions.Info{
		Mailbox:  s.account.Mailbox,
		Address:  strings.ToLower(s.account.Address),
		Protocol: "imap",
		Selector: sessions.Selector(pass),
		LoginAt:  s.srv.now(),
	}, s.revoke)
}

// revoke ends the session from another goroutine: its wait for input ends now, and it says BYE.
func (s *session) revoke() {
	s.revoked.Store(true)
	_ = s.raw.SetReadDeadline(time.Now())
}

func (s *session) byeRevoked() {
	s.srv.counts.add(CountRevoked)
	s.srv.log.Info("imap session ended: its login was revoked", s.logAttrs("account", s.account.Address)...)
	s.untagged("BYE [UNAVAILABLE] This login is no longer valid; log in again")
}
