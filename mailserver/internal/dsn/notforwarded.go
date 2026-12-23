// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package dsn

import (
	"bytes"
	"errors"
	"mime"
	"mime/quotedprintable"
	"strings"
	"time"
)

// The "Not forwarded" notice (#1755, decision 5 of the plan #1718): a mailbox's mail could not be sent on to its
// outside address, and will not be tried again. The mailbox has its copy; the notice, in the same mailbox, names the
// mail and the reason. Its sender is told nothing. It is a plain message and no delivery report: a mail app must not
// take it for mail the mailbox sent.
//
// It carries the mailbox's own Delivered-To, so it is never forwarded itself: a notice about a forward that fails
// would otherwise make the next one.

// NotForwarded is what BuildNotForwarded writes about.
type NotForwarded struct {
	// ID is the notice's own id (its trace id): its Message-ID.
	ID string
	// Mailbox is the forwarding mailbox's own address, which gets the notice.
	Mailbox string
	// Domain is the outside address's domain.
	Domain string
	// Why is the reason, as the end of a sentence: "its mail server refused the message (550 5.7.1)".
	Why string
	// From, Subject and MessageID are the mail's own, each may be empty; QueuedAt is when it came.
	From, Subject, MessageID string
	QueuedAt                 time.Time
}

// BuildNotForwarded writes the notice. hostname is our name, in From (MAILER-DAEMON@hostname) and the Message-ID.
func BuildNotForwarded(n NotForwarded, hostname string, now time.Time) ([]byte, error) {
	if hostname == "" || strings.ContainsAny(hostname, " \t\r\n<>@;()\"") || !ascii(hostname) {
		return nil, errors.New("dsn: a bad hostname")
	}
	if !address(n.Mailbox) || n.ID == "" || !ascii(n.ID) || strings.ContainsAny(n.ID, " \r\n\t<>@") {
		return nil, errors.New("dsn: a bad notice")
	}
	subject := cleanText(n.Subject, maxSubjectRunes)
	what := "Not forwarded"
	if subject != "" {
		what += ": " + subject
	}
	var b bytes.Buffer
	b.WriteString("Delivered-To: " + n.Mailbox + "\r\n")
	b.WriteString("From: Mail Delivery System <MAILER-DAEMON@" + hostname + ">\r\n")
	b.WriteString("To: <" + n.Mailbox + ">\r\n")
	b.WriteString("Subject: " + strings.ReplaceAll(mime.QEncoding.Encode("utf-8", what), "?= =?", "?=\r\n =?") + "\r\n")
	b.WriteString("Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + n.ID + "@" + hostname + ">\r\n")
	if id := messageID(n.MessageID); id != "" {
		b.WriteString("In-Reply-To: " + id + "\r\nReferences: " + id + "\r\n")
	}
	b.WriteString("Auto-Submitted: auto-generated\r\nMIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(notForwardedText(n, subject)))
	_ = qp.Close()
	b.WriteString("\r\n")
	return b.Bytes(), nil
}

func notForwardedText(n NotForwarded, subject string) string {
	about := "A message"
	if subject != "" {
		about = "The message \"" + subject + "\""
	}
	if from := cleanText(n.From, 254); from != "" {
		about += " from " + from
	}
	if !n.QueuedAt.IsZero() {
		about += ", received " + n.QueuedAt.UTC().Format("2 January 2006 15:04 MST") + ","
	}
	to := "the outside address"
	if d := cleanText(n.Domain, 253); d != "" {
		to += " at " + d
	}
	return about + " was not forwarded to " + to + ": " + cleanText(n.Why, 300) + ".\r\n\r\n" +
		"It is not tried again. This mailbox has its own copy of the message, and its sender was not told.\r\n"
}
