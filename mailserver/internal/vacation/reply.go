// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package vacation

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"html"
	"mime/quotedprintable"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
)

// Incoming is what Reason reads of a message filed into a mailbox.
type Incoming struct {
	// MailFrom is the envelope sender, "" for the null sender; Recipient the envelope recipient the copy came to.
	MailFrom, Recipient string
	// Authenticated is set when the sender is known to be who it says: a mailbox of this server that logged in to
	// send, or an SPF pass for MailFrom, where the reply goes. A DMARC pass does not count: it vouches for the From
	// domain, not for MailFrom.
	Authenticated bool
	Mail          *sieve.Mail
}

// The local parts that never get a reply (RFC 5230, 4.6, and the common no-reply names), compared in lower case.
var (
	systemSenders  = map[string]bool{"mailer-daemon": true, "postmaster": true, "listserv": true, "majordomo": true, "noreply": true, "no-reply": true, "donotreply": true, "do-not-reply": true, "bounce": true, "bounces": true}
	systemPrefixes = []string{"owner-", "bounce-", "bounces-", "noreply-", "no-reply-"}
	systemSuffixes = []string{"-request", "-owner", "-bounces", "-noreply"}
)

// listFields mark mail sent through a list or a bulk sender (RFC 2369, RFC 2919, RFC 8058).
var listFields = []string{"List-Id", "List-Unsubscribe", "List-Post", "List-Help", "List-Owner", "List-Subscribe", "List-Archive"}

// Reason is why a message gets no reply from a response that is on, or "" when it gets one. Its text is for the
// log: it names no address.
func Reason(in Incoming) string {
	sender := strings.ToLower(in.MailFrom)
	local, _, ok := strings.Cut(sender, "@")
	switch {
	case sender == "" || !ok:
		return "the null sender"
	case !in.Authenticated:
		return "the sender is not authenticated"
	case sameAddress(sender, in.Recipient):
		return "the sender is the mailbox itself"
	case isSystem(local):
		return "a system or no-reply sender"
	}
	m := in.Mail
	for _, v := range m.Header("Auto-Submitted") {
		if !strings.EqualFold(strings.TrimSpace(strings.SplitN(v, ";", 2)[0]), "no") {
			return "automatic mail (Auto-Submitted)"
		}
	}
	for _, v := range m.Header("Precedence") {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "bulk", "list", "junk":
			return "bulk or list mail (Precedence)"
		}
	}
	for _, f := range listFields {
		if len(m.Header(f)) > 0 {
			return "list mail (" + f + ")"
		}
	}
	for _, v := range m.Header("X-Auto-Response-Suppress") {
		for _, w := range strings.Split(v, ",") {
			switch strings.ToLower(strings.TrimSpace(w)) {
			case "all", "oof", "autoreply":
				return "the sender asked for no automatic reply"
			}
		}
	}
	if ct := m.ContentType(); ct == "multipart/report" || strings.HasPrefix(ct, "message/delivery-status") || strings.HasPrefix(ct, "message/disposition-notification") {
		return "a report"
	}
	named := false
	for _, f := range []string{"To", "Cc", "Bcc", "Resent-To", "Resent-Cc", "Resent-Bcc"} {
		for _, a := range m.Addresses(f) {
			if sameAddress(a, in.Recipient) {
				named = true
			}
		}
	}
	if !named {
		return "the recipient is not named in To or Cc"
	}
	return ""
}

func isSystem(local string) bool {
	if systemSenders[local] {
		return true
	}
	for _, p := range systemPrefixes {
		if strings.HasPrefix(local, p) {
			return true
		}
	}
	for _, s := range systemSuffixes {
		if strings.HasSuffix(local, s) {
			return true
		}
	}
	return false
}

// Base is an address without its subaddress ("user+tag@example.com" is "user@example.com", RFC 5233), in lower
// case: the address the reply is sent from, and the one a sender is remembered by.
func Base(addr string) string {
	addr = strings.ToLower(addr)
	at := strings.LastIndexByte(addr, '@')
	if at < 0 {
		return addr
	}
	local, domain := addr[:at], addr[at:]
	if plus := strings.IndexByte(local, '+'); plus > 0 {
		local = local[:plus]
	}
	return local + domain
}

func sameAddress(a, b string) bool { return Base(a) == Base(b) }

// maxReferences bounds the message ids carried into the reply's References.
const maxReferences = 10

// Message is the reply to in from the address from, at now: RFC 3834's Auto-Submitted: auto-replied, In-Reply-To
// and References to the message, the response's subject (or "Auto: " and the message's), and its bodies, text and
// HTML as multipart/alternative. A missing text body is made from the HTML. host names the Message-ID's domain.
func Message(r Response, from, to string, in *sieve.Mail, now time.Time, host string) []byte {
	var b bytes.Buffer
	b.WriteString("From: <" + from + ">\r\n")
	b.WriteString("To: <" + to + ">\r\n")
	subject := ""
	if r.Subject != nil {
		subject = *r.Subject
	}
	if strings.TrimSpace(subject) == "" {
		orig := ""
		if s := in.Header("Subject"); len(s) > 0 {
			orig = s[0]
		}
		subject = strings.TrimSpace("Auto: " + orig)
	}
	b.WriteString("Subject: " + headerText(subject) + "\r\n")
	b.WriteString("Date: " + now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + randomID() + "@" + host + ">\r\n")
	if id := in.MessageID(); id != "" && safeID(id) {
		b.WriteString("In-Reply-To: <" + id + ">\r\n")
		var refs []string
		for _, v := range in.Header("References") {
			for _, f := range strings.Fields(v) {
				f = strings.TrimSuffix(strings.TrimPrefix(f, "<"), ">")
				if f != "" && safeID(f) && f != id {
					refs = append(refs, f)
				}
			}
		}
		if len(refs) > maxReferences-1 {
			refs = refs[len(refs)-(maxReferences-1):]
		}
		refs = append(refs, id)
		b.WriteString("References: <" + strings.Join(refs, ">\r\n <") + ">\r\n")
	}
	b.WriteString("Auto-Submitted: auto-replied (vacation)\r\n")
	b.WriteString("X-Auto-Response-Suppress: All\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	text := ""
	switch {
	case r.TextBody != nil:
		text = *r.TextBody
	case r.HTMLBody != nil:
		text = HTMLText(*r.HTMLBody)
	}
	if r.HTMLBody == nil {
		writePart(&b, "text/plain", text)
		return b.Bytes()
	}
	boundary := "=_mk_" + randomID()
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("--" + boundary + "\r\n")
	writePart(&b, "text/plain", text)
	b.WriteString("\r\n--" + boundary + "\r\n")
	writePart(&b, "text/html", *r.HTMLBody)
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes()
}

// writePart writes a part's Content-Type and body, UTF-8 in quoted-printable.
func writePart(b *bytes.Buffer, typ, body string) {
	b.WriteString("Content-Type: " + typ + "; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	w := quotedprintable.NewWriter(b)
	_, _ = w.Write([]byte(strings.ToValidUTF8(body, "�")))
	_ = w.Close()
	b.WriteString("\r\n")
}

// headerText is a header value without line breaks of its own: control characters made spaces, and RFC 2047
// encoded words, folded between words, when it is not plain ASCII or is too long for one line.
func headerText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "�"))
	encode := len(s) > 900
	for i := 0; i < len(s) && !encode; i++ {
		encode = s[i] >= 0x80
	}
	if !encode {
		return s
	}
	return encodedWords(s)
}

// encodedWords writes s as RFC 2047 "Q" encoded words of whole characters, one to a folded line, so no line of the
// field is long whatever s is.
func encodedWords(s string) string {
	const maxWord = 60 // encoded bytes in one word, within RFC 2047's 75 with "=?utf-8?q?" and "?="
	var words []string
	var cur strings.Builder
	for _, r := range s {
		var enc string
		switch {
		case r == ' ':
			enc = "_"
		case r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!*+-/", r)):
			enc = string(r)
		default:
			var buf [utf8.UTFMax]byte
			n := utf8.EncodeRune(buf[:], r)
			for _, c := range buf[:n] {
				enc += "=" + strings.ToUpper(hex.EncodeToString([]byte{c}))
			}
		}
		if cur.Len()+len(enc) > maxWord {
			words = append(words, cur.String())
			cur.Reset()
		}
		cur.WriteString(enc)
	}
	words = append(words, cur.String())
	return "=?utf-8?q?" + strings.Join(words, "?=\r\n =?utf-8?q?") + "?="
}

// safeID reports whether a message id can be written between angle brackets as it is: printable ASCII without
// spaces, brackets or quotes.
func safeID(id string) bool {
	if id == "" || len(id) > 250 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= 0x20 || c >= 0x7f || c == '<' || c == '>' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func randomID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var (
	paragraphEnd = regexp.MustCompile(`(?i)<\s*/\s*(p|h[1-6]|blockquote|pre|table|ul|ol)\s*>`)
	lineEnd      = regexp.MustCompile(`(?i)<\s*(/\s*(div|li|tr)\s*|br\b[^>]*)>`)
	skipBlock    = regexp.MustCompile(`(?is)<\s*(script|style|head)\b.*?<\s*/\s*(script|style|head)\s*>`)
	anyTag       = regexp.MustCompile(`(?s)<[^>]*>`)
	manyBlank    = regexp.MustCompile(`\n{3,}`)
	spaces       = regexp.MustCompile(`[ \t]+`)
)

// HTMLText is the plain text of an HTML body, for the text part of a reply whose owner gave only HTML: a blank line
// after a paragraph, heading, list or table, a line break after a line, list item, table row or br, the other tags
// dropped and entities decoded. It is not a renderer.
func HTMLText(h string) string {
	if !utf8.ValidString(h) {
		h = strings.ToValidUTF8(h, "�")
	}
	h = skipBlock.ReplaceAllString(h, "")
	h = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(h)
	h = paragraphEnd.ReplaceAllString(h, "\n\n")
	h = lineEnd.ReplaceAllString(h, "\n")
	h = anyTag.ReplaceAllString(h, "")
	h = html.UnescapeString(h)
	lines := strings.Split(h, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(spaces.ReplaceAllString(l, " "))
	}
	h = strings.Join(lines, "\n")
	h = manyBlank.ReplaceAllString(h, "\n\n")
	return strings.TrimSpace(h)
}
