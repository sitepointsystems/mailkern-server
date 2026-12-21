// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package dsn

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"mime"
	"mime/quotedprintable"
	"strings"
	"time"
)

// The "Not sent" report (#1553, decision O5 of its plan): a message a mailbox submitted while the sending path did
// not answer waited in mk-mail's outbound spool, its client already had 250, and then it was not sent: the control
// plane refused it when it was handed over (a paused mailbox, a suspended tenant, a suppressed recipient, ...), or it
// waited past the spool's age. The sender's own mailbox gets this RFC 3464 report, naming every outside recipient
// and the reason.

// NotSent is what BuildNotSent writes about.
type NotSent struct {
	// ID is the report's own id (its trace id): its Message-ID.
	ID string
	// Sender is the mailbox that sent the message, who gets the report.
	Sender     string
	Recipients []string
	// Expired: the message waited past the spool's age (Waited); otherwise the control plane refused it, and Reason
	// is its explanation (printable ASCII, may be empty) and Code its problem code.
	Expired      bool
	Waited       time.Duration
	Reason, Code string
	Subject      string
	MessageID    string
	SpooledAt    time.Time
	Headers      string
}

// BuildNotSent writes the report. hostname is our name, in From (MAILER-DAEMON@hostname), Reporting-MTA and the
// Message-ID.
func BuildNotSent(n NotSent, hostname string, now time.Time) ([]byte, error) {
	if hostname == "" || strings.ContainsAny(hostname, " \t\r\n<>@;()\"") || !ascii(hostname) {
		return nil, errors.New("dsn: a bad hostname")
	}
	if !address(n.Sender) || len(n.Recipients) == 0 || n.ID == "" || !ascii(n.ID) || strings.ContainsAny(n.ID, " \r\n\t<>@") {
		return nil, errors.New("dsn: a bad report")
	}
	for _, r := range n.Recipients {
		if !address(r) {
			return nil, errors.New("dsn: a bad recipient")
		}
	}
	reason := cleanText(n.Reason, 200)
	code := n.Code
	if len(code) > 64 || !token(strings.ReplaceAll(code, "_", "-")) {
		code = ""
	}
	headers := cutHeaders(n.Headers)
	subject := cleanText(n.Subject, maxSubjectRunes)
	human := notSentText(n, subject, reason)
	var boundary string
	for range 8 {
		var rnd [12]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, err
		}
		boundary = "mk-report-" + hex.EncodeToString(rnd[:])
		if !strings.Contains(headers, boundary) && !strings.Contains(human, boundary) && !strings.Contains(subject, boundary) {
			break
		}
		boundary = ""
	}
	if boundary == "" {
		return nil, errors.New("dsn: no boundary found")
	}
	what := "Not sent"
	if subject != "" {
		what += ": " + subject
	}
	var b bytes.Buffer
	b.WriteString("From: Mail Delivery System <MAILER-DAEMON@" + hostname + ">\r\n")
	b.WriteString("To: <" + n.Sender + ">\r\n")
	b.WriteString("Subject: " + strings.ReplaceAll(mime.QEncoding.Encode("utf-8", what), "?= =?", "?=\r\n =?") + "\r\n")
	b.WriteString("Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + n.ID + "@" + hostname + ">\r\n")
	if id := messageID(n.MessageID); id != "" {
		b.WriteString("In-Reply-To: " + id + "\r\nReferences: " + id + "\r\n")
	}
	b.WriteString("Auto-Submitted: auto-replied\r\nMIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/report; report-type=delivery-status;\r\n\tboundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("This is a delivery status notification in MIME format.\r\n\r\n")
	b.WriteString("--" + boundary + "\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(human))
	_ = qp.Close()
	b.WriteString("\r\n--" + boundary + "\r\nContent-Type: message/delivery-status\r\n\r\n")
	b.WriteString("Reporting-MTA: dns; " + hostname + "\r\n")
	if !n.SpooledAt.IsZero() {
		b.WriteString("Arrival-Date: " + n.SpooledAt.UTC().Format(time.RFC1123Z) + "\r\n")
	}
	for _, r := range n.Recipients {
		b.WriteString("\r\nFinal-Recipient: rfc822; " + r + "\r\nAction: failed\r\n")
		if n.Expired {
			b.WriteString("Status: 4.4.7\r\nDiagnostic-Code: X-Mailkern; 451 4.4.7 The sending service did not answer in time\r\n")
		} else {
			diag := "550 5.7.1 Refused by the sending service"
			if code != "" {
				diag += " (" + code + ")"
			}
			if reason != "" && ascii(reason) {
				diag += ": " + reason
			}
			b.WriteString("Status: 5.7.1\r\nDiagnostic-Code: X-Mailkern; " + diag + "\r\n")
		}
		b.WriteString("Last-Attempt-Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	}
	if headers != "" {
		kind := "text/rfc822-headers"
		if !ascii(headers) {
			kind = "message/global-headers"
		}
		b.WriteString("\r\n--" + boundary + "\r\nContent-Type: " + kind + "\r\n\r\n")
		b.WriteString(headers)
	}
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

func notSentText(n NotSent, subject, reason string) string {
	about := "Your message"
	if subject != "" {
		about += " \"" + subject + "\""
	}
	if !n.SpooledAt.IsZero() {
		about += ", sent " + n.SpooledAt.UTC().Format("2 January 2006 15:04 MST") + ","
	}
	to := strings.Join(n.Recipients, ", ")
	if n.Expired {
		hours := int(n.Waited.Round(time.Hour) / time.Hour)
		waited := itoa(hours) + " hours"
		if hours == 1 {
			waited = "1 hour"
		}
		return about + " was not sent to " + to + ". The sending service did not answer for " + waited +
			", so it was not handed over and will not be tried again. Send it again later.\r\n"
	}
	text := about + " was not sent to " + to + ". The sending service refused it when it was handed over"
	if reason != "" {
		text += ": " + reason
	}
	return text + ". Nothing was sent.\r\n"
}
