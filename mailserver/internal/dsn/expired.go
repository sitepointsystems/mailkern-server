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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The notification for mail that waited in the inbound spool past its deadline (#1547, decision B5 of its plan):
// a mailbox here stayed full for three days, the address is no longer known here, or its tenant stayed suspended
// (#1776; the notification only says that the mailbox takes no mail). One notification names every such recipient of
// one message, one per-recipient block each (RFC 3464, section 2.3).

// Reasons a recipient expired, as the spool records them.
const (
	ReasonMailboxFull      = "mailbox_full"
	ReasonUnknownRecipient = "unknown_recipient"
	ReasonTenantSuspended  = "tenant_suspended"
)

// MaxHeaders bounds the original header section a notification quotes.
const MaxHeaders = 64 << 10

// ExpiredRecipient is one recipient that will not get the message.
type ExpiredRecipient struct {
	// Address as it was given at RCPT.
	Address string
	Reason  string
	// Waited is how long this recipient's copy waited; zero is Expired.Waited.
	Waited time.Duration
}

// Expired is what BuildExpired writes about.
type Expired struct {
	// ID is the notification's own id (the bounce's trace id): its Message-ID, the same on every attempt.
	ID string
	// Sender is the original envelope sender, who gets the notification.
	Sender     string
	Recipients []ExpiredRecipient
	Subject    string
	MessageID  string
	ReceivedAt time.Time
	// Waited is how long the message waited (the deadline), for the text.
	Waited time.Duration
	// Headers is the original header section, at most MaxHeaders; longer is cut at a line end.
	Headers string
}

// BuildExpired writes the notification. hostname is our name, in Reporting-MTA and the Message-ID; fromDomain is
// the domain of its From (MAILER-DAEMON@fromDomain): a domain the sending service has verified when it leaves
// through it, else our hostname.
func BuildExpired(e Expired, hostname, fromDomain string, now time.Time) ([]byte, error) {
	for _, h := range []string{hostname, fromDomain} {
		if h == "" || strings.ContainsAny(h, " \t\r\n<>@;()\"") || !ascii(h) {
			return nil, errors.New("dsn: a bad hostname")
		}
	}
	if !anyAddress(e.Sender) || len(e.Recipients) == 0 || e.ID == "" || !ascii(e.ID) || strings.ContainsAny(e.ID, " \r\n\t<>@") {
		return nil, errors.New("dsn: a bad notification")
	}
	global := !ascii(e.Sender)
	for _, r := range e.Recipients {
		if !anyAddress(r.Address) || (r.Reason != ReasonMailboxFull && r.Reason != ReasonUnknownRecipient && r.Reason != ReasonTenantSuspended) {
			return nil, errors.New("dsn: a bad recipient")
		}
		if !ascii(r.Address) {
			global = true
		}
	}
	headers := cutHeaders(e.Headers)
	subject := cleanText(e.Subject, maxSubjectRunes)

	human := expiredText(e, subject)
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

	what := "Undelivered mail"
	if subject != "" {
		what += ": " + subject
	}
	var b bytes.Buffer
	b.WriteString("From: Mail Delivery System <MAILER-DAEMON@" + fromDomain + ">\r\n")
	b.WriteString("To: <" + e.Sender + ">\r\n")
	b.WriteString("Subject: " + strings.ReplaceAll(mime.QEncoding.Encode("utf-8", what), "?= =?", "?=\r\n =?") + "\r\n")
	b.WriteString("Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + e.ID + "@" + hostname + ">\r\n")
	if id := messageID(e.MessageID); id != "" {
		b.WriteString("In-Reply-To: " + id + "\r\nReferences: " + id + "\r\n")
	}
	b.WriteString("Auto-Submitted: auto-replied\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/report; report-type=delivery-status;\r\n\tboundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("This is a delivery status notification in MIME format.\r\n\r\n")

	b.WriteString("--" + boundary + "\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(human))
	_ = qp.Close()
	b.WriteString("\r\n")

	status, addrType := "message/delivery-status", "rfc822"
	if global {
		status, addrType = "message/global-delivery-status", "utf-8" // RFC 6533
	}
	b.WriteString("--" + boundary + "\r\nContent-Type: " + status + "\r\n\r\n")
	b.WriteString("Reporting-MTA: dns; " + hostname + "\r\n")
	if !e.ReceivedAt.IsZero() {
		b.WriteString("Arrival-Date: " + e.ReceivedAt.UTC().Format(time.RFC1123Z) + "\r\n")
	}
	for _, r := range e.Recipients {
		b.WriteString("\r\nFinal-Recipient: " + addrType + "; " + r.Address + "\r\n")
		b.WriteString("Action: failed\r\n")
		switch r.Reason {
		case ReasonMailboxFull:
			b.WriteString("Status: 5.2.2\r\nDiagnostic-Code: X-Mailkern; 552 5.2.2 Mailbox full\r\n")
		case ReasonTenantSuspended:
			b.WriteString("Status: 5.2.1\r\nDiagnostic-Code: X-Mailkern; 550 5.2.1 Mailbox not accepting mail\r\n")
		default:
			b.WriteString("Status: 5.1.1\r\nDiagnostic-Code: X-Mailkern; 550 5.1.1 No such recipient here\r\n")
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

func expiredText(e Expired, subject string) string {
	var t strings.Builder
	about := "Your message"
	if subject != "" {
		about += " \"" + subject + "\""
	}
	if !e.ReceivedAt.IsZero() {
		about += ", sent " + e.ReceivedAt.UTC().Format("2 January 2006 15:04 MST") + ","
	}
	waited := func(r ExpiredRecipient) string {
		d := r.Waited
		if d == 0 {
			d = e.Waited
		}
		if days := int(d.Round(time.Hour) / (24 * time.Hour)); days > 1 {
			return itoa(days) + " days"
		}
		return "1 day"
	}
	for _, r := range e.Recipients {
		switch r.Reason {
		case ReasonMailboxFull:
			t.WriteString(about + " could not be delivered to " + r.Address + ": the mailbox is full. It waited " + waited(r) +
				" for space and will not be tried again. Ask the recipient to make room, then send it again.\r\n\r\n")
		case ReasonTenantSuspended:
			t.WriteString(about + " could not be delivered to " + r.Address + ": the mailbox is not accepting mail. It waited " + waited(r) +
				" and will not be tried again.\r\n\r\n")
		default:
			t.WriteString(about + " could not be delivered to " + r.Address + ": this address no longer exists here. It will not be tried again.\r\n\r\n")
		}
	}
	return t.String()
}

func itoa(n int) string { return strconv.Itoa(n) }

// anyAddress is address with UTF-8 allowed in it (SMTPUTF8), but never a control character or a character that
// could end the value.
func anyAddress(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || domain == "" || len(s) > 254 || !utf8.ValidString(s) || strings.ContainsAny(s, " \t\r\n<>\"\\,;") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}

// cutHeaders keeps an original header section for quoting: at most MaxHeaders, cut after a whole line, valid
// UTF-8, every line ending in CRLF, and no empty line (which would end the part's own header early).
func cutHeaders(h string) string {
	if len(h) > MaxHeaders {
		h = h[:MaxHeaders]
		if i := strings.LastIndexByte(h, '\n'); i >= 0 {
			h = h[:i+1]
		} else {
			h = ""
		}
	}
	h = strings.ToValidUTF8(h, "")
	var b strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(h, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		b.WriteString(strings.ReplaceAll(line, "\r", "") + "\r\n")
	}
	return b.String()
}
