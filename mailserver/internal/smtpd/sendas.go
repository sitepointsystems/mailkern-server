// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"bytes"
	"context"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/sendas"
)

// Sending as or on behalf of another mailbox (M8.2d, work item #943), on the submission path that port 587 and 465,
// JMAP's EmailSubmission and the extensions share.
//
//   - The envelope sender may be the address of a mailbox the account may send as (Delegation.MaySendAs: a shared
//     mailbox it is a member of, or a mailbox that grants it "p" on its Inbox). Anyone else gets the answer an address
//     the account does not own gets, 553 5.7.1, so the answer never tells whether that mailbox exists.
//   - A mailbox's message is then held to package sendas's rule at the end of DATA: From and Sender are its own
//     addresses (as before), or with that envelope sender From is the other mailbox's address alone and Sender is
//     absent (send as) or the account's own address (on behalf of). A From or Sender the rule refuses, or one that
//     cannot be read, gets the same 553 5.7.1 and nothing is sent. A message without From from the account's own
//     envelope sender passes, as before; with another mailbox's it does not.
//   - What was sent as or on behalf of another mailbox is put, as sent (with the Date and Message-ID the header fixer
//     added, without Bcc), into that mailbox's Sent folder (Delegation.KeepSent), read; the account's own copy is its
//     client's to save, as always. The trace's submitted event says send_mode (the address is mail_from's), the log
//     line "mail sent as another mailbox" names the account and the mailbox, and the control plane's outbound call
//     carries Mailkern-Sent-As, so it sends as that mailbox while the limits stay the account's.
//   - The right is asked again for every message, so a member taken off or a "p" taken away counts at once.

// Delegation answers who may send as another mailbox and keeps the copy of what was sent. In mk-mail it is
// acl.Service over the mail store.
type Delegation interface {
	// MaySendAs reports whether the mailbox that logged in may send as the mailbox at address.
	MaySendAs(acc Account, address string) bool
	// KeepSent puts msg, a message the account sent as or on behalf of the mailbox at address, into that mailbox's
	// Sent folder. A failure is logged: the message is sent.
	KeepSent(acc Account, address string, msg []byte) error
}

// SetDelegation lets a submission server's mailboxes send as or on behalf of other mailboxes. Call it before the
// server serves. Without it, a mailbox sends only as its own addresses.
func (s *Server) SetDelegation(d Delegation) { s.delegation = d }

// replySenderNotOwned is the answer to a sender the account may not use, at MAIL FROM and at the end of DATA.
var replySenderNotOwned = Reply{553, "5.7.1", "Sender address is not owned by the logged-in account"}

// sentAs is the other mailbox's address when the account may give from as its envelope sender through delegation,
// lower case; "" when it may not or from is the account's own.
func (s *Server) sentAs(acc Account, from Path) string {
	if s.delegation == nil || acc.APIKey != "" || acc.Address == "" || from.Null || acc.ownsAddress(from.Address()) {
		return ""
	}
	if !s.delegation.MaySendAs(acc, strings.ToLower(from.Address())) {
		return ""
	}
	return strings.ToLower(from.Address())
}

// senderCheck keeps the header section a mailbox submits, so its From and Sender are checked once the message is
// whole, and when the envelope sender is another mailbox's, the whole message for that mailbox's Sent folder.
type senderCheck struct {
	d      Delivery
	acc    Account
	sentAs string
	keep   Delegation
	max    int64

	hdr     bytes.Buffer
	hdrDone bool
	hdrOver bool
	copy    bytes.Buffer
	over    bool

	decision sendas.Decision
}

func newSenderCheck(d Delivery, acc Account, sentAs string, keep Delegation, max int64) *senderCheck {
	return &senderCheck{d: d, acc: acc, sentAs: sentAs, keep: keep, max: max}
}

func (c *senderCheck) Write(p []byte) (int, error) {
	if !c.hdrDone {
		c.keepHeader(p)
	}
	if c.sentAs != "" && !c.over {
		if int64(c.copy.Len()+len(p)) > c.max {
			c.over, c.copy = true, bytes.Buffer{}
		} else {
			c.copy.Write(p)
		}
	}
	if c.d == nil {
		return len(p), nil
	}
	return c.d.Write(p)
}

// keepHeader keeps the bytes of the header section until its blank line, at most the parser's MaxHeaderBytes.
func (c *senderCheck) keepHeader(p []byte) {
	if c.hdr.Len() == 0 && bytes.HasPrefix(p, crlf) {
		c.hdrDone = true
		return
	}
	from := max(c.hdr.Len()-3, 0)
	c.hdr.Write(p)
	if i := bytes.Index(c.hdr.Bytes()[from:], []byte("\r\n\r\n")); i >= 0 {
		c.hdr.Truncate(from + i + 2)
		c.hdrDone = true
	}
	if c.hdr.Len() > mimeparse.DefaultLimits().MaxHeaderBytes {
		c.hdr = bytes.Buffer{}
		c.hdrDone, c.hdrOver = true, true
	}
}

// decide checks the message's From and Sender, once it is whole. false: refused with replySenderNotOwned.
func (c *senderCheck) decide() bool {
	if c.hdrOver {
		return false
	}
	d, ok := decideSenders(c.hdr.Bytes(), c.acc, c.sentAs)
	c.decision = d
	return ok
}

// decideSenders is the rule for one header section: the account's own senders, or with sentAs the delegated forms.
func decideSenders(header []byte, acc Account, sentAs string) (sendas.Decision, bool) {
	from, sender, err := sendas.Senders(header)
	if err != nil {
		return sendas.Decision{}, false
	}
	if len(from) == 0 && sentAs == "" && len(sender) == 0 {
		return sendas.Decision{Mode: sendas.Own}, true // nothing claimed: as before M8.2d
	}
	d, ok := sendas.Decide(from, sender, acc.ownsAddress, func(a string) bool { return sentAs != "" && strings.EqualFold(a, sentAs) })
	switch {
	case !ok:
		return sendas.Decision{}, false
	case sentAs != "" && (!d.Delegated() || d.Address != sentAs):
		return sendas.Decision{}, false // another mailbox's envelope sender with the account's own From
	}
	return d, true
}

// logSentAs writes the audit line of a message sent as or on behalf of another mailbox: who sent, as whom, how.
func (s *Server) logSentAs(traceID string, acc Account, d sendas.Decision) {
	if !d.Delegated() {
		return
	}
	s.log.Info("mail sent as another mailbox", "message_trace_id", traceID, "account", acc.Address, "tenant", acc.Tenant,
		"sent_as", d.Address, "send_mode", string(d.Mode))
}

func (c *senderCheck) Commit(ctx context.Context) error {
	if c.d != nil {
		if err := c.d.Commit(ctx); err != nil {
			return err
		}
	}
	if c.decision.Delegated() && c.keep != nil && !c.over {
		_ = c.keep.KeepSent(c.acc, c.decision.Address, c.copy.Bytes())
	}
	c.copy = bytes.Buffer{}
	return nil
}

func (c *senderCheck) Abort() {
	c.copy = bytes.Buffer{}
	if c.d != nil {
		c.d.Abort()
	}
}
