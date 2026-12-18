package mimeparse

import (
	"bytes"
	"strings"
	"testing"
)

func str(p *string) string {
	if p == nil {
		return "NIL"
	}
	return `"` + *p + `"`
}

// envelopeText writes an address list roughly as IMAP does, to compare in one line.
func envelopeText(l []EnvelopeAddress) string {
	if l == nil {
		return "NIL"
	}
	var parts []string
	for _, a := range l {
		parts = append(parts, "("+str(a.Name)+" "+str(a.Route)+" "+str(a.Mailbox)+" "+str(a.Host)+")")
	}
	return "(" + strings.Join(parts, "") + ")"
}

func TestEnvelope(t *testing.T) {
	data, m := parseFile(t, "forwarded-nested.eml")
	r := bytes.NewReader(data)
	e, err := m.Envelope(r, 0, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ got, want string }{
		{str(e.Date), `"Sat, 5 Dec 2026 09:00:00 +0000"`},
		{str(e.Subject), `"Fwd: Report with attachments"`},
		{envelopeText(e.From), `(("Helpdesk" NIL "helpdesk" "example.com"))`},
		{envelopeText(e.Sender), `(("Helpdesk" NIL "helpdesk" "example.com"))`}, // no Sender: From
		{envelopeText(e.ReplyTo), `(("Helpdesk" NIL "helpdesk" "example.com"))`},
		{envelopeText(e.To), `((NIL NIL "Team" NIL)(NIL NIL "first" "example.com")(NIL NIL "second" "example.com")(NIL NIL NIL NIL)(NIL NIL "undisclosed-recipients" NIL)(NIL NIL NIL NIL))`},
		{envelopeText(e.Cc), `(("Quoted, Name" NIL "quoted" "example.com"))`},
		{envelopeText(e.Bcc), `NIL`}, // empty Bcc
		{str(e.InReplyTo), `"<earlier-1@example.com>"`},
		{str(e.MessageID), `"<fwd-nested-1@example.com>"`},
	} {
		if c.got != c.want {
			t.Fatalf("got %s, want %s", c.got, c.want)
		}
	}
	// the attached message's envelope, read from its header range: names stay RFC 2047 encoded
	inner, err := m.Envelope(r, 3, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if envelopeText(inner.From) != `(("=?UTF-8?Q?B=C3=BCro_Nord?=" NIL "buero" "example.de"))` || str(inner.Subject) != `"=?UTF-8?Q?Bericht_f=C3=BCr_Dezember?="` || inner.InReplyTo != nil || inner.Cc != nil {
		t.Fatalf("inner envelope %s %s", envelopeText(inner.From), str(inner.Subject))
	}
	for _, part := range []int{1, 2, 4, 99, -1} {
		if _, err := m.Envelope(r, part, DefaultLimits()); err == nil {
			t.Fatalf("an envelope for part %d", part)
		}
	}
}

func TestNestedMessageTree(t *testing.T) {
	data, m := parseFile(t, "forwarded-nested.eml")
	var shape []string
	for _, p := range m.Parts {
		shape = append(shape, strings.Repeat(" ", p.Depth)+contentType(p)+":"+string(p.Kind))
	}
	want := "multipart/mixed:multipart| text/plain:leaf| message/rfc822:message|  multipart/alternative:multipart|   text/plain:leaf|   text/html:leaf| application/pdf:leaf"
	if got := strings.Join(shape, "|"); got != want {
		t.Fatalf("tree\n%s\nwant\n%s", got, want)
	}
	r := bytes.NewReader(data)
	for _, c := range []struct {
		part int
		text string
	}{{1, "See the report below. Grüße"}, {4, "Der Bericht für Dezember."}, {5, "<p>Hi</p>"}} {
		got, err := DecodeText(r, m.Parts[c.part], 1000)
		if err != nil || got.Text != c.text {
			t.Fatalf("part %d: %q %v", c.part, got.Text, err)
		}
	}
	pdf, _ := DecodeBody(r, m.Parts[6], 100)
	if string(pdf.Data) != "%PDF-1.4\n" {
		t.Fatalf("pdf %q", pdf.Data)
	}
}

func TestBodyStructure(t *testing.T) {
	data, m := parseFile(t, "forwarded-nested.eml")
	b, err := m.BodyStructure(bytes.NewReader(data), 0, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if b.Type != "multipart" || b.Subtype != "mixed" || len(b.Parts) != 3 || b.Lines != nil {
		t.Fatalf("top %+v", b)
	}
	text, msg, pdf := b.Parts[0], b.Parts[1], b.Parts[2]
	if text.Encoding != "QUOTED-PRINTABLE" || text.Size != int64(len("See the report below. Gr=C3=BC=C3=9Fe")) || *text.Lines != 1 || text.ID != nil {
		t.Fatalf("text %+v", text)
	}
	if msg.Type != "message" || msg.Encoding != "7BIT" || *msg.Lines != 21 || str(msg.Description) != `"Forwarded message"` || msg.Envelope == nil || msg.Message == nil {
		t.Fatalf("message %+v", msg)
	}
	if str(msg.Envelope.MessageID) != `"<report-12@example.de>"` || msg.Message.Subtype != "alternative" || len(msg.Message.Parts) != 2 {
		t.Fatalf("attached %+v", msg.Message)
	}
	if msg.Size != m.Parts[2].Body.End-m.Parts[2].Body.Start || !strings.HasPrefix(string(data[m.Parts[2].Body.Start:]), "Date: Fri") {
		t.Fatalf("message size %d", msg.Size)
	}
	html := msg.Message.Parts[1]
	if str(html.ID) != `"<html-part@example.de>"` || strings.Join(html.Language, ",") != "de,en" || html.Encoding != "BASE64" || *html.Lines != 1 {
		t.Fatalf("html %+v", html)
	}
	if str(pdf.MD5) != `"Q2hlY2sgSW50ZWdyaXR5IQ=="` || str(pdf.Location) != `"https://www.example.com/report.pdf"` || pdf.Disposition.Type != "attachment" || pdf.Lines != nil {
		t.Fatalf("pdf %+v", pdf)
	}
	// a message with no MIME fields is text/plain, US-ASCII, 7BIT
	plain := "Subject: x\r\n\r\none\r\ntwo\r\n"
	b, _ = mustParse(t, plain).BodyStructure(strings.NewReader(plain), 0, DefaultLimits())
	if b.Type != "text" || b.Subtype != "plain" || b.Encoding != "7BIT" || *b.Lines != 2 || b.Size != 10 || b.Params[0] != (Param{Name: "charset", Value: "us-ascii"}) {
		t.Fatalf("%+v", b)
	}
}

// Lines as IMAP counts them: the line break before a delimiter belongs to the delimiter.
func TestLines(t *testing.T) {
	msg := mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\n\r\n" + // no body
		"--b\r\n\r\none" + "\r\n" +
		"--b\r\n\r\none\r\ntwo\r\n\r\n" + // ends in a blank line
		"--b\r\n\r\nlast\r\nno end" + "\r\n--b--\r\n"
	m := mustParse(t, msg)
	for i, want := range []int64{0, 1, 2, 2} { // part 3's body is "one\r\ntwo\r\n": two lines
		if got := m.Parts[i+1].Lines; got != want {
			t.Fatalf("part %d: %d lines, want %d (%q)", i+1, got, want, body([]byte(msg), m.Parts[i+1]))
		}
	}
	// at the end of the file every line counts, with or without its line break
	if got := mustParse(t, "Subject: x\r\n\r\na\r\nb").Parts[0].Lines; got != 2 {
		t.Fatalf("%d lines", got)
	}
	if got := mustParse(t, "Subject: x\r\n\r\na\r\nb\r\n").Parts[0].Lines; got != 2 {
		t.Fatalf("%d lines", got)
	}
}

// Many addresses are parsed, but only so many kept; an envelope never grows with the field.
func TestAddressBounds(t *testing.T) {
	to := strings.TrimSuffix(strings.Repeat("a@example.com, ", 4000), ", ")
	msg := "To: " + to + "\r\nCc: " + to + "\r\n\r\nb\r\n"
	m := mustParse(t, msg)
	if len(m.To.Addresses) != maxAddresses || m.To.Dropped != 4000-maxAddresses || m.To.Malformed {
		t.Fatalf("to: %d kept, %d dropped", len(m.To.Addresses), m.To.Dropped)
	}
	// a broken address after the kept ones still makes the list malformed
	m = mustParse(t, "To: "+to+", broken@\r\n\r\nb\r\n")
	if !m.To.Malformed {
		t.Fatal("a bad address beyond the kept ones was not found")
	}
	wantDefect(t, m, DefectBadTo, 0)
	// the total over all fields is bounded too
	var b strings.Builder
	for _, f := range []string{"To", "Cc", "Bcc", "Reply-To", "From", "Sender"} {
		b.WriteString(f + ": " + to + "\r\n")
	}
	m = mustParse(t, b.String()+"\r\nb\r\n")
	kept := 0
	for _, l := range []*AddressList{m.To, m.Cc, m.Bcc, m.ReplyTo, m.From, m.Sender} {
		kept += len(l.Addresses)
	}
	if kept != maxTotalAddresses {
		t.Fatalf("%d kept", kept)
	}
}
