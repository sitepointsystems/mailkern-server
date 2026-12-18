// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

const kelvin = "K" // 3 bytes, and its lower case is the 1-byte "k"

func read(t testing.TB, raw string) *Message {
	t.Helper()
	m, err := Read(strings.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const mixedMessage = "From: \"Ada Lovelace\" <ada@example.com>\r\n" +
	"To: Team: bo@example.net, cy@example.org;\r\n" +
	"Cc: =?UTF-8?Q?J=C3=B6rg?= <jo@example.org>\r\n" +
	"Subject: Re: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= and Budget\r\n" +
	"Date: Tue, 01 Dec 2026 10:00:00 +0100\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=m\r\n\r\n" +
	"--m\r\nContent-Type: multipart/alternative; boundary=a\r\n\r\n" +
	"--a\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nSm=C3=B8rrebr=C3=B8d\r\n" +
	"--a\r\nContent-Type: text/html\r\n\r\n<style>p{color:red}</style><p>Fish &amp; <b>chips</b></p>\r\n--a--\r\n" +
	"--m\r\nContent-Type: text/csv\r\n\r\nsecret;cells\r\n" +
	"--m\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\nQUJD\r\n--m--\r\n"

func TestMessage(t *testing.T) {
	m := read(t, mixedMessage)
	if got, want := m.Text(), "Smørrebrød\n  Fish &  chips  \n"; got != want {
		t.Errorf("text %q, want %q", got, want)
	}
	s := m.Summary()
	sent := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if !s.HasSent || !s.Sent.Equal(sent) {
		t.Errorf("sent %v", s.Sent)
	}
	s.Sent = time.Time{}
	if want := (Summary{From: "ada lovelace ada@example.com, ", FromKey: "ada lovelace", To: "bo@example.net, cy@example.org, ", ToKey: "bo@example.net",
		Cc: "jörg jo@example.org, ", Subject: "re: grüße and budget", SubjectKey: "grüße and budget", HasSent: true, HasAttachment: true}); s != want {
		t.Errorf("%+v\nwant %+v", s, want)
	}
	if got, want := m.Words().Keys(), []string{"b chips", "b fish", "b smørrebrød", "c example", "c jo", "c jörg", "c org",
		"f ada", "f com", "f example", "f lovelace", "s and", "s budget", "s grüße", "s re",
		"t bo", "t cy", "t example", "t net", "t org"}; !slices.Equal(got, want) {
		t.Errorf("%q\nwant %q", got, want)
	}
}

// A message beyond the parser's limits reads as an empty one.
func TestRefusedMessage(t *testing.T) {
	m := read(t, strings.Repeat("X: y\r\n", mimeparse.DefaultLimits().MaxFields+1)+"\r\nbody")
	text, html, attachments := m.BodyLists()
	if m.Parsed != nil || m.Text() != "" || m.Summary() != (Summary{}) || len(m.Words().Keys()) != 0 || text != nil || html != nil || attachments != nil {
		t.Fatalf("%+v", m)
	}
}

type brokenReader struct{}

func (brokenReader) ReadAt([]byte, int64) (int, error) { return 0, io.ErrClosedPipe }

func TestUnreadableMessage(t *testing.T) {
	if m, err := Read(brokenReader{}, 10); m != nil || err == nil {
		t.Fatalf("%+v, %v", m, err)
	}
}

// The text stops at MaxPartText for a part and at MaxText for the message.
func TestTextLimits(t *testing.T) {
	var b strings.Builder
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n")
	for range 6 {
		b.WriteString("--b\r\n\r\n" + strings.Repeat(strings.Repeat("word ", 15)+"\r\n", 20_000))
	}
	b.WriteString("--b--\r\n")
	if got := len(read(t, b.String()).Text()); got < MaxText || got > MaxText+1 {
		t.Fatalf("%d bytes of text", got)
	}
}

// An alternative inside one branch of another has no list for the kind its branch is not: RFC 8621's algorithm has
// null there, and the part goes to the attachments rather than nowhere.
func TestNestedAlternative(t *testing.T) {
	for name, types := range map[string][3]string{
		"html in the text branch": {"text/plain", "text/html", "text/plain"},
		"text in the html branch": {"text/html", "text/plain", "text/html"},
	} {
		raw := "MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=a\r\n\r\n" +
			"--a\r\nContent-Type: multipart/mixed; boundary=m\r\n\r\n" +
			"--m\r\nContent-Type: " + types[0] + "\r\n\r\none\r\n" +
			"--m\r\nContent-Type: multipart/alternative; boundary=n\r\n\r\n" +
			"--n\r\nContent-Type: " + types[1] + "\r\n\r\ntwo\r\n" +
			"--n\r\nContent-Type: " + types[2] + "\r\n\r\nthree\r\n--n--\r\n--m--\r\n--a--\r\n"
		_, _, attachments := read(t, raw).BodyLists()
		if len(attachments) != 1 || attachments[0].Type != types[1] {
			t.Errorf("%s: %d attachments", name, len(attachments))
		}
	}
}

func TestHTMLToText(t *testing.T) {
	for _, c := range []struct{ in, text, lines string }{
		{"<p>Hi<br>there</p>", " Hi there ", "\nHi\nthere\n"},
		{"a <b>b</b> &amp; c", "a  b  & c", "a  b  & c"},
		{"x<STYLE>p{}</style>y", "x y", "x y"},
		{"open <b", "open ", "open "},
		{strings.Repeat(kelvin, 3) + "<P>Hi</P>", kelvin + kelvin + kelvin + " Hi ", kelvin + kelvin + kelvin + "\nHi\n"},
		{strings.Repeat(kelvin, 10) + "<script>alert(1)</script>after", strings.Repeat(kelvin, 10) + " after", strings.Repeat(kelvin, 10) + " after"},
		{"İ<script>x</script>y", "İ y", "İ y"},
		{strings.Repeat(kelvin, 4) + "<SCRIPT>never", strings.Repeat(kelvin, 4), strings.Repeat(kelvin, 4)},
	} {
		if text, lines := HTMLToText(c.in), HTMLToLines(c.in); text != c.text || lines != c.lines {
			t.Errorf("%q: %q and %q, want %q and %q", c.in, text, lines, c.text, c.lines)
		}
	}
}

// FuzzHTMLToText: no input panics, and the text of a script element after plain text never reaches the output.
func FuzzHTMLToText(f *testing.F) {
	for _, s := range []string{strings.Repeat(kelvin, 3) + "<p>Hi</p>", strings.Repeat(kelvin, 10) + "<script>alert(1)</script>after",
		"İ<script>x</script>y", "<br><div>a</div>", "<", "a<b", "&amp;<", kelvin + "<scr" + kelvin + "pt>"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, convert := range []func(string) string{HTMLToText, HTMLToLines} {
			_ = convert(s)
			const marker = "mkfuzzsecret"
			if strings.ContainsAny(s, "<>&") || strings.Contains(s, marker) {
				continue
			}
			for _, tag := range []string{"script", "STYLE"} {
				wrapped := s + "<" + tag + ">" + marker + "</" + tag + ">" + s
				if out := convert(wrapped); strings.Contains(out, marker) || strings.Contains(out, "<") {
					t.Fatalf("tag text reached the output: %q gave %q", wrapped, out)
				}
			}
		}
	})
}
