package mimeparse

import (
	"strings"
	"testing"
	"time"
)

// Real-world shaped messages: each parses without a defect (none is invented), and the description says what
// a reader of the message would say.

func parseFile(t *testing.T, name string) ([]byte, *Message) {
	t.Helper()
	data := loadMessage(t, name)
	m, err := parseBytes(t, data, DefaultLimits())
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	wantNoDefects(t, m)
	sameDescription(t, data, DefaultLimits())
	return data, m
}

func wantAddresses(t *testing.T, l *AddressList, want ...string) {
	t.Helper()
	if l == nil || l.Malformed {
		t.Fatalf("address list %+v", l)
	}
	var got []string
	for _, a := range l.Addresses {
		if a.Name != nil {
			got = append(got, a.Name.Decoded+" <"+a.Addr+">")
		} else {
			got = append(got, a.Addr)
		}
	}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("addresses %q, want %q", got, want)
	}
}

func wantParam(t *testing.T, mt *MediaType, name, value string) {
	t.Helper()
	if mt == nil {
		t.Fatalf("no media type for %s", name)
	}
	if v, ok := mt.Param(name); !ok || v != value {
		t.Fatalf("parameter %s = %q (%v), want %q; all %+v", name, v, ok, value, mt.Params)
	}
}

func TestPlainMessage(t *testing.T) {
	data, m := parseFile(t, "plain.eml")
	var names []string
	for _, f := range m.Fields {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, " "); got != "Received Date From To Subject Message-ID MIME-Version Content-Type Content-Transfer-Encoding" {
		t.Fatalf("fields %s", got)
	}
	received := string(data[m.Fields[0].Range.Start:m.Fields[0].Range.End])
	if !strings.HasPrefix(received, "Received: from mail.example.org") || !strings.HasSuffix(received, "10:15:02 +0000\r\n") {
		t.Fatalf("the folded Received field's range: %q", received)
	}
	if m.Date == nil || !m.Date.Valid || !m.Date.Time.Equal(time.Date(2026, 12, 5, 10, 15, 0, 0, time.UTC)) {
		t.Fatalf("date %+v", m.Date)
	}
	wantAddresses(t, m.From, "Example Shop <orders@example.org>")
	wantAddresses(t, m.To, "support@example.com")
	if m.FromFields != 1 || m.Subject.Decoded != "Your order 1042" || m.MessageID.ID != "20261205101500.1042@mail.example.org" || *m.MIMEVersion != "1.0" {
		t.Fatalf("fields: %d From, %+v, %+v, %v", m.FromFields, m.Subject, m.MessageID, *m.MIMEVersion)
	}
	if len(m.Parts) != 1 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	p := m.Parts[0]
	if p.Kind != KindLeaf || contentType(p) != "text/plain" || p.TransferEncoding != "7bit" || p.ContentType.Defaulted {
		t.Fatalf("part %+v", p)
	}
	wantParam(t, &p.ContentType, "charset", "utf-8")
	wantParam(t, &p.ContentType, "format", "flowed")
	if body(data, p) != "Hello,\r\n\r\nyour order 1042 has been sent.\r\n\r\n--\r\nExample Shop\r\n" {
		t.Fatalf("body %q", body(data, p))
	}
	if !strings.HasSuffix(header(data, p), "Content-Transfer-Encoding: 7bit\r\n") {
		t.Fatalf("header block %q", header(data, p))
	}
}

func TestAlternative(t *testing.T) {
	data, m := parseFile(t, "alternative.eml")
	wantAddresses(t, m.From, "Newsletter, Example <news@example.net>")
	if len(m.Parts) != 3 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	root := m.Parts[0]
	if root.Kind != KindMultipart || contentType(root) != "multipart/alternative" || !root.Terminated || len(root.Children) != 2 {
		t.Fatalf("root %+v", root)
	}
	wantParam(t, &root.ContentType, "boundary", "=_alt_7f3a9c")
	if pre := string(data[root.Preamble.Start:root.Preamble.End]); pre != "This is a multi-part message in MIME format.\r\n" {
		t.Fatalf("preamble %q", pre)
	}
	if root.Epilogue.Start != m.Size || root.Epilogue.End != m.Size || root.Body.End != m.Size {
		t.Fatalf("epilogue %+v, body %+v, size %d", *root.Epilogue, root.Body, m.Size)
	}
	text, html := m.Parts[1], m.Parts[2]
	if contentType(text) != "text/plain" || body(data, text) != "Hello in text." || text.TransferEncoding != "quoted-printable" {
		t.Fatalf("text part %+v %q", text, body(data, text))
	}
	if contentType(html) != "text/html" || body(data, html) != "<p>Hello in <b>HTML</b>.</p>" || html.Depth != 1 || html.Parent != 0 {
		t.Fatalf("html part %+v %q", html, body(data, html))
	}
}

func TestMixedWithAttachments(t *testing.T) {
	data, m := parseFile(t, "mixed-attachments.eml")
	wantAddresses(t, m.To, "Accounts <accounts@example.com>", "archive@example.com")
	wantAddresses(t, m.Cc, "Office (copy) <office@example.com>")
	if len(m.Parts) != 4 || len(m.Parts[0].Children) != 3 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	wantParam(t, &m.Parts[0].ContentType, "boundary", "----=_Part_118_2001.1764752400000")
	text, pdf, csv := m.Parts[1], m.Parts[2], m.Parts[3]
	if body(data, text) != "Please find the invoice attached." || text.TransferEncoding != "8bit" {
		t.Fatalf("text %q", body(data, text))
	}
	wantParam(t, &text.ContentType, "charset", "UTF-8")
	if contentType(pdf) != "application/pdf" || pdf.TransferEncoding != "base64" || pdf.Disposition == nil || pdf.Disposition.Type != "attachment" {
		t.Fatalf("pdf %+v", pdf)
	}
	wantParam(t, pdf.Disposition, "filename", "invoice-2026-118.pdf")
	wantParam(t, &pdf.ContentType, "name", "invoice-2026-118.pdf")
	if b := body(data, pdf); !strings.HasPrefix(b, "JVBERi0xLjQK") || !strings.HasSuffix(b, "\r\nZT4+CnN0cmVhbQp4nCvkMlAwUDAz1DMyUUjO5SrkAgAgNgP3CmVuZHN0cmVhbQplbmRvYmoK") {
		t.Fatalf("pdf body %q", b)
	}
	wantParam(t, csv.Disposition, "filename", "übersicht.csv")
	if csv.Disposition.Params[0].Charset != "utf-8" || body(data, csv) != "YSxiLGMKMSwyLDMK" {
		t.Fatalf("csv %+v %q", csv.Disposition, body(data, csv))
	}
}

func TestSigned(t *testing.T) {
	data, m := parseFile(t, "signed.eml")
	if len(m.Parts) != 5 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	root, alt, sig := m.Parts[0], m.Parts[1], m.Parts[4]
	wantParam(t, &root.ContentType, "protocol", "application/pkcs7-signature")
	wantParam(t, &root.ContentType, "micalg", "sha-256")
	wantParam(t, &root.ContentType, "boundary", "sig-boundary-01")
	if contentType(alt) != "multipart/alternative" || !alt.Terminated || len(alt.Children) != 2 || alt.Children[0] != 2 {
		t.Fatalf("alternative %+v", alt)
	}
	// the signed content is the first part, header included, up to the line break before the delimiter
	signed := string(data[alt.Header.Start:alt.Body.End])
	if !strings.HasPrefix(signed, "Content-Type: multipart/alternative;") || !strings.HasSuffix(signed, "--alt-boundary-02--\r\n") {
		t.Fatalf("signed content %q", signed)
	}
	if m.Parts[2].Depth != 2 || body(data, m.Parts[3]) != "<p>The notice in HTML.</p>" {
		t.Fatalf("nested parts %+v", m.Parts[2:4])
	}
	if contentType(sig) != "application/pkcs7-signature" || sig.Parent != 0 || sig.Disposition.Type != "attachment" {
		t.Fatalf("signature %+v", sig)
	}
	wantParam(t, sig.Disposition, "filename", "smime.p7s")
}

func TestForwardedMessage(t *testing.T) {
	data, m := parseFile(t, "forwarded.eml")
	if len(m.Parts) != 4 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	fwd, inner := m.Parts[2], m.Parts[3]
	if fwd.Kind != KindMessage || contentType(fwd) != "message/rfc822" || fwd.Disposition.Type != "inline" || len(fwd.Children) != 1 || fwd.Lines != 7 {
		t.Fatalf("forwarded part %+v", fwd)
	}
	b := body(data, fwd)
	if !strings.HasPrefix(b, "Date: Mon, 30 Nov 2026 17:00:00 +0000\r\n") || !strings.HasSuffix(b, "\r\n\r\nWhen will it arrive?") {
		t.Fatalf("attached message %q", b)
	}
	// the attached message is part 3: its header and its own body, read as a text/plain message
	if !strings.HasPrefix(header(data, inner), "Date: Mon,") || body(data, inner) != "When will it arrive?" || !inner.ContentType.Defaulted || inner.Lines != 1 {
		t.Fatalf("inner %+v %q", inner, body(data, inner))
	}
	env, err := m.Envelope(strings.NewReader(string(data)), 3, DefaultLimits())
	if err != nil || *env.Subject != "Question about delivery" || *env.From[0].Mailbox != "customer" || *env.From[0].Name != "Customer" || *env.MessageID != "<q-77@example.net>" || env.Sender[0] != env.From[0] {
		t.Fatalf("envelope %+v, %v", env, err)
	}
	if _, err := m.Envelope(strings.NewReader(string(data)), 2, DefaultLimits()); err == nil {
		t.Fatal("an envelope for a part that is not a message")
	}
	// the attached message's fields are not the top level's
	if m.Subject.Decoded != "Fwd: Question about delivery" || len(m.Fields) != 7 {
		t.Fatalf("top level %+v, %d fields", m.Subject, len(m.Fields))
	}
}

func TestFoldedAndEncodedHeaders(t *testing.T) {
	_, m := parseFile(t, "encoded-headers.eml")
	if m.From.Addresses[0].Name.Raw != "=?UTF-8?Q?B=C3=BCro_Nord?=" {
		t.Fatalf("raw display name %q", m.From.Addresses[0].Name.Raw)
	}
	wantAddresses(t, m.From, "Büro Nord <buero@example.de>")
	wantAddresses(t, m.To, "Sales Team <sales@example.com>", "Support, First Line <first-line@example.com>")
	if m.Subject.Decoded != "Übersicht für Dezember – Teil 2" {
		t.Fatalf("subject %q", m.Subject.Decoded)
	}
	if m.Subject.Raw != "=?UTF-8?B?w5xiZXJzaWNodCBmw7xyIERlemVtYmVy?= =?UTF-8?B?IOKAkyBUZWlsIDI=?=" {
		t.Fatalf("raw subject %q", m.Subject.Raw)
	}
	if *m.MIMEVersion != "1.0 (generated by a mail client)" || len(m.Fields) != 9 {
		t.Fatalf("MIME-Version %q, %d fields", *m.MIMEVersion, len(m.Fields))
	}
	wantParam(t, &m.Parts[0].ContentType, "charset", "iso-8859-1")
}

func TestBounce(t *testing.T) {
	data, m := parseFile(t, "bounce.eml")
	wantAddresses(t, m.From, "Mail Delivery System <MAILER-DAEMON@mail.example.org>")
	if len(m.Parts) != 4 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	root := m.Parts[0]
	wantParam(t, &root.ContentType, "report-type", "delivery-status")
	wantParam(t, &root.ContentType, "boundary", "ABC123.1764936005/mail.example.org")
	var types []string
	for _, p := range m.Parts[1:] {
		types = append(types, contentType(p)+":"+string(p.Kind))
	}
	if got := strings.Join(types, " "); got != "text/plain:leaf message/delivery-status:leaf text/rfc822-headers:leaf" {
		t.Fatalf("parts %s", got)
	}
	status := body(data, m.Parts[2])
	if !strings.HasPrefix(status, "Reporting-MTA: dns; mail.example.org\r\n") || !strings.HasSuffix(status, "Recipient address rejected\r\n") {
		t.Fatalf("delivery status %q", status)
	}
	if h := body(data, m.Parts[3]); !strings.HasSuffix(h, "Subject: Hello\r\n") {
		t.Fatalf("returned headers %q", h)
	}
}

// ParseFile reads from the file, as the pipeline will read the spool entry.
func TestParseFile(t *testing.T) {
	data := loadMessage(t, "alternative.eml")
	path := t.TempDir() + "/mailkern-message.eml"
	writeFile(t, path, data)
	m, err := ParseFile(path, DefaultLimits())
	if err != nil || len(m.Parts) != 3 || m.Size != int64(len(data)) {
		t.Fatalf("%v, %+v", err, m)
	}
	if _, err := ParseFile(path+".missing", DefaultLimits()); err == nil {
		t.Fatal("a missing file parsed")
	}
	if _, err := ParseFile(path, Limits{}); err == nil {
		t.Fatal("zero limits accepted")
	}
}
