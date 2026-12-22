// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package applenote

import (
	"bytes"
	"errors"
	"io"
	"mime/quotedprintable"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	zone    = time.FixedZone("", 3600)
	created = time.Date(2026, 12, 9, 12, 0, 0, 0, zone)
	updated = time.Date(2026, 12, 10, 8, 30, 15, 0, zone)
)

// A note in ASCII is written as the Notes app writes one: the header set in its order, the body as it is, CRLF.
func TestBuildASCII(t *testing.T) {
	got, err := Build(Note{UID: "5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01", Title: "Shopping", HTML: "<div>Shopping</div><div>Milk</div>",
		Created: created, Updated: updated, From: "one@example.com", Domain: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Date: Thu, 10 Dec 2026 08:30:15 +0100\r\n" +
		"From: one@example.com\r\n" +
		"X-Uniform-Type-Identifier: com.apple.mail-note\r\n" +
		"Content-Type: text/html;\r\n\tcharset=utf-8\r\n" +
		"Content-Transfer-Encoding: 7bit\r\n" +
		"Mime-Version: 1.0\r\n" +
		"X-Universally-Unique-Identifier: 5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01\r\n" +
		"X-Mail-Created-Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
		"Subject: Shopping\r\n" +
		"Message-Id: <5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01@example.com>\r\n" +
		"\r\n" +
		"<html><head></head><body><div>Shopping</div><div>Milk</div></body></html>\r\n"
	if string(got) != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

// Text that is not ASCII goes quoted-printable with an RFC 2047 title, and decodes to what was given.
func TestBuildUTF8(t *testing.T) {
	title := "Einkäufe für die Woche " + strings.Repeat("und mehr ", 8)
	body := "<div>Käse</div>\n<div>" + strings.Repeat("ü", 600) + "</div>"
	got, err := Build(Note{UID: "A-1", Title: title, HTML: body, Created: created, Updated: updated})
	if err != nil {
		t.Fatal(err)
	}
	head, rest, _ := strings.Cut(string(got), "\r\n\r\n")
	if !strings.Contains(head, "Content-Transfer-Encoding: quoted-printable") || !strings.Contains(head, "Subject: =?utf-8?q?") || strings.Contains(head, "From:") {
		t.Fatalf("%s", head)
	}
	// Encoded words are at most 75 characters (RFC 2047), so a Subject line is at most "Subject: " and one; the
	// quoted-printable body keeps to 76.
	for _, line := range strings.Split(string(got), "\r\n") {
		if len(line) > len("Subject: ")+75 || !isASCII(line) {
			t.Fatalf("line %q", line)
		}
	}
	for _, line := range strings.Split(rest, "\r\n") {
		if len(line) > 76 {
			t.Fatalf("body line %q", line)
		}
	}
	dec, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(rest)))
	if err != nil {
		t.Fatal(err)
	}
	if want := Document(strings.ReplaceAll(body, "\n", "\r\n")) + "\r\n"; string(dec) != want {
		t.Fatalf("%q\n%q", dec, want)
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func TestBuildRefuses(t *testing.T) {
	ok := Note{UID: "U", Created: created, Updated: updated}
	for name, c := range map[string]struct {
		change func(*Note)
		err    error
	}{
		"no uid":         {func(n *Note) { n.UID = "" }, ErrUID},
		"uid with space": {func(n *Note) { n.UID = "a b" }, ErrUID},
		"long uid":       {func(n *Note) { n.UID = strings.Repeat("a", MaxUID+1) }, ErrUID},
		"title line":     {func(n *Note) { n.Title = "a\r\nBcc: x@example.com" }, ErrTitle},
		"long title":     {func(n *Note) { n.Title = strings.Repeat("a", MaxTitle+1) }, ErrTitle},
		"bad title":      {func(n *Note) { n.Title = "\xff" }, ErrTitle},
		"long html":      {func(n *Note) { n.HTML = strings.Repeat("a", MaxHTML+1) }, ErrHTML},
		"bad html":       {func(n *Note) { n.HTML = "\xff" }, ErrHTML},
	} {
		n := ok
		c.change(&n)
		if _, err := Build(n); !errors.Is(err, c.err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	n := ok
	n.From, n.Domain = "a@example.com\r\nBcc: x@example.com", "x\r\nBcc: y"
	got, err := Build(n)
	if err != nil || bytes.Contains(got, []byte("Bcc")) || !bytes.Contains(got, []byte("Message-Id: <U@mailkern.invalid>")) {
		t.Fatalf("%v %q", err, got)
	}
}

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"<html><head><title>x</title></head><body><div>Shopping</div><div>Milk</div></body></html>": "Shopping\nMilk",
		"<div>a</div><div><br></div><div>b</div>":                                                   "a\n\nb",
		"<div>one<br>two</div>": "one\ntwo",
		"<p>R&amp;D&nbsp;plan</p><ul><li>x</li><li><b>y</b>z</li></ul>": "R&D plan\nx\nyz",
		"<style>p{}</style><script>alert(1)</script>plain":              "plain",
		"no tags\r\nat all\r\n":                                         "no tags\nat all",
		"<div>cut":                                                      "cut",
		"a < b":                                                         "a < b",
		"":                                                              "",
		// letters whose lower case has another length: an index into the one is not one into the other
		strings.Repeat("\u212a", 20) + "<div>x</div>":            strings.Repeat("\u212a", 20) + "\nx",
		strings.Repeat("\u023a", 20) + "<STYLE>p{}</Style>after": strings.Repeat("\u023a", 20) + "after",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFromTextAndTitle(t *testing.T) {
	if got := FromText("Shopping\r\n\r\n<Milk> & eggs"); got != "<div>Shopping</div><div><br></div><div>&lt;Milk&gt; &amp; eggs</div>" {
		t.Fatal(got)
	}
	if got := Text(FromText("a\n\nb & c")); got != "a\n\nb & c" {
		t.Fatal(got)
	}
	if got := TitleOf("\n  \n  First line\tof it \nsecond"); got != "First line of it" {
		t.Fatalf("%q", got)
	}
	if got := TitleOf(strings.Repeat("ä", 150)); utf8.RuneCountInString(got) != 100 {
		t.Fatal(got)
	}
}

func TestNamesAndIDs(t *testing.T) {
	for name, want := range map[string]bool{"Notes": true, "Notes/Work": true, "Notes/Work/2026": true, "NotesX": false, "INBOX/Notes": false, "notes": false} {
		if InNotes(name) != want {
			t.Errorf("InNotes(%q)", name)
		}
	}
	if !IsNoteType(" com.apple.Mail-Note ") || IsNoteType("com.apple.mail-note2") {
		t.Fatal("type")
	}
	a, b := NoteID("uid:ABC"), NoteID("uid:ABC")
	if a != b || a == NoteID("uid:abc") || len(a) != 25 || a[0] != 'n' {
		t.Fatalf("%s %s", a, b)
	}
}

// FuzzBuild: any input is refused or written within the limits of a message: CRLF lines of at most 998 bytes,
// ASCII, the header fields once each, and a body that decodes to the document given.
func FuzzBuild(f *testing.F) {
	f.Add("ABC-1", "Shopping", "<div>Milk</div>")
	f.Add("x", "Grüße\tx", "ä\r\n\rb\n"+strings.Repeat("y", 1200))
	f.Add("u.v_w", "", "\x00<html>")
	f.Fuzz(func(t *testing.T, uid, title, html string) {
		msg, err := Build(Note{UID: uid, Title: title, HTML: html, Created: created, Updated: updated, From: "a@example.com", Domain: "example.com"})
		if err != nil {
			return
		}
		s := string(msg)
		if !strings.HasSuffix(s, "\r\n") {
			t.Fatal("no CRLF at the end")
		}
		for _, line := range strings.Split(strings.TrimSuffix(s, "\r\n"), "\r\n") {
			if len(line) > 998 || strings.ContainsAny(line, "\r\n") || !isASCII(line) {
				t.Fatalf("line %q", line)
			}
		}
		head, body, ok := strings.Cut(s, "\r\n\r\n")
		if !ok || strings.Count(head, "\r\nSubject:") != 1 || strings.Count(head, UIDField+": "+uid+"\r\n") != 1 {
			t.Fatalf("%q", head)
		}
		want := crlf(Document(html)) + "\r\n"
		if strings.Contains(head, "quoted-printable") {
			dec, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
			if err != nil || string(dec) != want {
				t.Fatalf("%v %q != %q", err, dec, want)
			}
		} else if body != want {
			t.Fatalf("%q != %q", body, want)
		}
	})
}

// keywordsOf is the unfolded value of a message's Keywords field, and whether it has one.
func keywordsOf(msg []byte) (string, bool) {
	head, _, _ := strings.Cut(string(msg), "\r\n\r\n")
	lines := strings.Split(head, "\r\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, KeywordsField+":") {
			continue
		}
		v := strings.TrimPrefix(l, KeywordsField+":")
		for _, more := range lines[i+1:] {
			if more == "" || (more[0] != ' ' && more[0] != '\t') {
				break
			}
			v += more
		}
		return v, true
	}
	return "", false
}

// Categories go in the Keywords field after the Subject: plain ones as they are, others encoded; they read back as
// they were given, cleaned. No categories, no field.
func TestCategories(t *testing.T) {
	cats := []string{" Work ", "Big project", "Käse", "a, b", `say "hi"`, "Work", "", "=?x?", strings.Repeat("é", 100)}
	msg, err := Build(Note{UID: "C-1", Title: "T", HTML: "x", Created: created, Updated: updated, Categories: cats})
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(msg), "\r\n\r\n")
	if !strings.Contains(head, "Subject: T\r\nKeywords: Work, Big project, =?utf-8?b?") {
		t.Fatalf("%s", head)
	}
	for _, l := range strings.Split(head, "\r\n") {
		if len(l) > 78 || !isASCII(l) {
			t.Fatalf("line %q", l)
		}
	}
	v, ok := keywordsOf(msg)
	want, _ := CleanCategories(cats)
	if got := ParseCategories(v); !ok || strings.Join(got, "|") != strings.Join(want, "|") || len(want) != 7 {
		t.Fatalf("%q -> %q, want %q", v, got, want)
	}
	msg, _ = Build(Note{UID: "C-2", Title: "T", HTML: "x", Created: created, Updated: updated})
	if _, ok := keywordsOf(msg); ok {
		t.Fatalf("%s", msg)
	}
	// Refused: too many, too long, a control character.
	many := make([]string, MaxCategories+1)
	for i := range many {
		many[i] = "c" + strings.Repeat("x", i)
	}
	for _, bad := range [][]string{many, {strings.Repeat("x", MaxCategory+1)}, {"a\tb"}, {"\xff"}} {
		if _, err := Build(Note{UID: "C-3", Created: created, Updated: updated, Categories: bad}); !errors.Is(err, ErrCategories) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	// Fields written by others: quoted strings, encoded words, empty entries.
	if got := ParseCategories(` "a, b" ,, =?utf-8?q?K=C3=A4se?= , plain ,plain`); strings.Join(got, "|") != "a, b|Käse|plain" {
		t.Fatalf("%q", got)
	}
}

// FuzzCategories: whatever categories Build takes read back from its Keywords field as CleanCategories gives them,
// and ParseCategories of any value gives clean categories.
func FuzzCategories(f *testing.F) {
	f.Add("Work", "Käse, und \"mehr\"", "=?utf-8?q?x?=")
	f.Add("", " ", strings.Repeat("ü", 200))
	f.Fuzz(func(t *testing.T, a, b, c string) {
		cats := []string{a, b, c}
		for _, got := range [][]string{ParseCategories(a + "," + b + "," + c)} {
			if again, ok := CleanCategories(got); !ok || strings.Join(again, "\x00") != strings.Join(got, "\x00") {
				t.Fatalf("not clean: %q", got)
			}
		}
		msg, err := Build(Note{UID: "F-1", Created: created, Updated: updated, Categories: cats})
		if err != nil {
			return
		}
		want, _ := CleanCategories(cats)
		v, _ := keywordsOf(msg)
		if got := ParseCategories(v); strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("%q -> %q -> %q", cats, v, got)
		}
		head, _, _ := strings.Cut(string(msg), "\r\n\r\n")
		for _, l := range strings.Split(head, "\r\n") {
			if len(l) > 998 || !isASCII(l) {
				t.Fatalf("line %q", l)
			}
		}
	})
}

// FuzzText: the projection never panics and has no CR and no trailing line break.
func FuzzText(f *testing.F) {
	f.Add("<div>a</div><div><br></div>")
	f.Add("<head><script>")
	f.Add("<<>>&amp;&#0;<br/>")
	f.Fuzz(func(t *testing.T, s string) {
		out := Text(s)
		if strings.Contains(out, "\r") || strings.HasSuffix(out, "\n") {
			t.Fatalf("%q", out)
		}
	})
}
