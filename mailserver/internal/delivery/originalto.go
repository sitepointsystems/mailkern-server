// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import "strings"

// The original recipient on every delivered copy (#1695, gap G3; docs/MAILSERVER.md section 4, "Headers we write"):
// right after Return-Path, X-Original-To names the address the message was sent to (RCPT TO, as accepted) and
// Delivered-To the mailbox's own address, as Postfix and Dovecot write them. For mail to an alias the two differ; for
// a copy a mail rule forwards, X-Original-To is the original recipient and Delivered-To the receiving mailbox.
//
// Fields of the same names the sender wrote stay where they are (the owner's decision D-6 on plan #1695): ours come
// first, so a reader that takes the first match finds ours.

// MailboxAddresses gives the own address of the mailbox a recipient address delivers into (#1695): the address itself
// for a mailbox, the mailbox's for an alias, or "" when it cannot be told now. The Resolver may implement it; without
// it (the mailbox-file mode) Delivered-To is the recipient address.
type MailboxAddresses interface {
	MailboxAddress(recipient string) string
}

// Addressed is who a copy is for, as its X-Original-To and Delivered-To fields name it.
type Addressed struct {
	// Original is the address the message was sent to: X-Original-To.
	Original string
	// Mailbox is the receiving mailbox's own address: Delivered-To.
	Mailbox string
}

// addressed is who rcpt's copy is for: the original recipient and the own address of the mailbox it delivers into,
// which is rcpt itself when the resolver cannot tell.
func (a *Agent) addressed(original, rcpt string) Addressed {
	to := Addressed{Original: strings.ToLower(original), Mailbox: strings.ToLower(rcpt)}
	if m, ok := a.resolver.(MailboxAddresses); ok {
		if own := m.MailboxAddress(rcpt); own != "" {
			to.Mailbox = own
		}
	}
	return to
}

// writeAddressed writes X-Original-To and Delivered-To; an empty value falls back to rcpt. Every value is an envelope
// address checked when the envelope was read, or one the control plane's answer was checked for: printable ASCII
// without spaces, so nothing can break the field.
func writeAddressed(b *strings.Builder, rcpt string, to Addressed) {
	if to.Original == "" {
		to.Original = strings.ToLower(rcpt)
	}
	if to.Mailbox == "" {
		to.Mailbox = strings.ToLower(rcpt)
	}
	b.WriteString("X-Original-To: " + to.Original + "\r\n")
	b.WriteString("Delivered-To: " + to.Mailbox + "\r\n")
}
