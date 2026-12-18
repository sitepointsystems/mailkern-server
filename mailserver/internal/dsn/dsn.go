// Package dsn writes delivery status notifications (RFC 3464, with RFC 3462's multipart/report and RFC 6533's
// message/global-headers) for mailbox senders (M2.5, docs/MAILSERVER.md section 5, "Bounces and feedback").
//
// A notification has three parts: a short text for the person, the machine-readable delivery status, and the
// original message's header section when the control plane still had it. Every value that comes from outside (the
// recipient, the provider's diagnostic, the subject, the original header section) is checked or made safe before it
// is written, so nothing can add a header field or end a part early.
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
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
)

const (
	maxSubjectRunes = 200
	maxDiagnostic   = 900 // with "Diagnostic-Code: " and a type, still under 998 bytes a line
)

// Build writes the notification for a report, to be delivered to r.Mailbox. hostname is our name, in From,
// Reporting-MTA and the Message-ID.
func Build(r controlplane.Report, hostname string, now time.Time) ([]byte, error) {
	if hostname == "" || strings.ContainsAny(hostname, " \t\r\n<>@;()\"") || !ascii(hostname) {
		return nil, errors.New("dsn: a bad hostname")
	}
	if !address(r.Mailbox) || !address(r.Recipient) || !ascii(r.Status) || !ascii(r.ID) || strings.ContainsAny(r.ID+r.Status, " \r\n<>") {
		return nil, errors.New("dsn: a bad report")
	}
	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	boundary := "mk-report-" + hex.EncodeToString(rnd[:])
	subject := cleanText(r.Subject, maxSubjectRunes)

	var b bytes.Buffer
	what := "Undelivered mail"
	if !r.Failed {
		what = "Delayed mail (still trying)"
	}
	if subject != "" {
		what += ": " + subject
	}
	b.WriteString("From: Mail Delivery System <MAILER-DAEMON@" + hostname + ">\r\n")
	b.WriteString("To: <" + r.Mailbox + ">\r\n")
	// Encoded words are at most 75 characters; one per line keeps every line short (RFC 2047, section 2).
	b.WriteString("Subject: " + strings.ReplaceAll(mime.QEncoding.Encode("utf-8", what), "?= =?", "?=\r\n =?") + "\r\n")
	b.WriteString("Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + r.ID + "@" + hostname + ">\r\n")
	if id := messageID(r.MessageID); id != "" {
		b.WriteString("In-Reply-To: " + id + "\r\nReferences: " + id + "\r\n")
	}
	b.WriteString("Auto-Submitted: auto-replied\r\n") // RFC 3834: never answered automatically
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/report; report-type=delivery-status;\r\n\tboundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("This is a delivery status notification in MIME format.\r\n\r\n")

	// 1. For the person.
	b.WriteString("--" + boundary + "\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(humanText(r, subject)))
	_ = qp.Close()
	b.WriteString("\r\n")

	// 2. For the machine (RFC 3464, section 2).
	b.WriteString("--" + boundary + "\r\nContent-Type: message/delivery-status\r\n\r\n")
	b.WriteString("Reporting-MTA: dns; " + hostname + "\r\n")
	if !r.SentAt.IsZero() {
		b.WriteString("Arrival-Date: " + r.SentAt.UTC().Format(time.RFC1123Z) + "\r\n")
	}
	b.WriteString("\r\nFinal-Recipient: rfc822; " + r.Recipient + "\r\n")
	if r.Failed {
		b.WriteString("Action: failed\r\n")
	} else {
		b.WriteString("Action: delayed\r\n")
	}
	b.WriteString("Status: " + r.Status + "\r\n")
	if d := diagnostic(r.Diagnostic); d != "" {
		b.WriteString("Diagnostic-Code: " + d + "\r\n")
	}
	if !r.OccurredAt.IsZero() {
		b.WriteString("Last-Attempt-Date: " + r.OccurredAt.UTC().Format(time.RFC1123Z) + "\r\n")
	}

	// 3. The original header section, when there is one.
	if r.Headers != "" {
		kind := "text/rfc822-headers"
		if !ascii(r.Headers) {
			kind = "message/global-headers" // RFC 6533: a header section in UTF-8
		}
		b.WriteString("\r\n--" + boundary + "\r\nContent-Type: " + kind + "\r\n\r\n")
		b.WriteString(r.Headers)
	}
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

func humanText(r controlplane.Report, subject string) string {
	var t strings.Builder
	about := "Your message"
	if subject != "" {
		about += " \"" + subject + "\""
	}
	if !r.SentAt.IsZero() {
		about += ", sent " + r.SentAt.UTC().Format("2 January 2006 15:04 MST") + ","
	}
	if r.Failed {
		t.WriteString(about + " could not be delivered to " + r.Recipient + ".\r\n\r\n")
		t.WriteString("The receiving side or the sending service refused it, and it will not be tried again.\r\n")
	} else {
		t.WriteString(about + " has not reached " + r.Recipient + " yet.\r\n\r\n")
		t.WriteString("It is still being tried. You do not need to send it again; you will hear from us if it fails.\r\n")
	}
	if d := cleanText(r.Diagnostic, 1000); d != "" {
		t.WriteString("\r\nWhat was said: " + d + "\r\n")
	}
	t.WriteString("\r\nStatus: " + r.Status + "\r\n")
	return t.String()
}

// diagnostic writes the Diagnostic-Code value: "type; text" as the provider gave it when it has that form
// (SES gives "smtp; 550 …"), otherwise as X-Mailkern. Printable ASCII only, cut to maxDiagnostic.
func diagnostic(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < maxDiagnostic; i++ {
		if c := s[i]; c >= 0x20 && c <= 0x7e {
			b.WriteByte(c)
		}
	}
	d := strings.TrimSpace(b.String())
	if d == "" {
		return ""
	}
	if kind, _, ok := strings.Cut(d, ";"); ok && kind != "" && len(kind) <= 20 && token(kind) {
		return d
	}
	return "X-Mailkern; " + d
}

// cleanText keeps a value for a line of text: no control characters, invalid UTF-8 dropped, at most max runes.
func cleanText(s string, max int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= max {
			break
		}
		if r == utf8.RuneError || unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// messageID returns <id> when s is one Message-ID in angle brackets, printable ASCII; otherwise "".
func messageID(s string) string {
	if len(s) < 5 || len(s) > 255 || s[0] != '<' || s[len(s)-1] != '>' || strings.ContainsAny(s[1:len(s)-1], "<> \t\r\n") || !ascii(s) || !strings.Contains(s, "@") {
		return ""
	}
	return s
}

func address(s string) bool {
	local, domain, ok := strings.Cut(s, "@")
	return ok && local != "" && domain != "" && len(s) <= 254 && ascii(s) && !strings.ContainsAny(s, " \t\r\n<>\"\\,;")
}

// ascii: printable ASCII and, for header sections, CR, LF and tab.
func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c > 0x7e || (c < 0x20 && c != '\r' && c != '\n' && c != '\t') {
			return false
		}
	}
	return true
}

func token(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}
