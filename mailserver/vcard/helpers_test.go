package vcard

import (
	"strings"
	"testing"
)

// sample4LF is a version 4.0 card shaped like RFC 6350's own example and what current clients write: a
// structured name and address, typed and preferred telephone numbers, escaped text, a birthday without a
// year, a PID with its CLIENTPIDMAP, and parameters with quotes and RFC 6868 encoding. Tests use it with CRLF.
const sample4LF = `BEGIN:VCARD
VERSION:4.0
UID:urn:uuid:4fbe8971-0bc3-424c-9c26-36c3e1eff6b1
FN:Example Person
N:Person;Example;Middle,Second;Dr.;Jr.
NICKNAME:Ex,Exa
GENDER:F;she\, her
BDAY:--0415
ANNIVERSARY:19960415
ORG:Example Ltd.;Unit\; one
TITLE:Größe der Räume
EMAIL;TYPE=work;PREF=1;PID=1.1:person@example.com
TEL;VALUE=uri;TYPE="voice,cell";PREF=1:tel:+1-555-555-5555
ADR;TYPE=work;LABEL="1 Example Street\nExample City":;;1 Example Street;Example City;;12345;Example Country
NOTE:Line one\nLine two\, with a comma
CATEGORIES:Work,Friends
X-NOTE;X-SAY="Say ^'hi^'";X-BREAK=line^nbreak:x
CLIENTPIDMAP:1;urn:uuid:3df403f4-5924-4bb7-b077-3c711d9eb34b
REV:20261208T120000Z
END:VCARD
`

// sample3LF is a version 3.0 card shaped like what phone and desktop clients still write: grouped
// properties with a label, TYPE given more than once, an embedded photo, extended dates and a time stamp.
const sample3LF = `BEGIN:VCARD
VERSION:3.0
PRODID:-//Example//Contacts 1.0//EN
N:Person;Other;;;
FN:Other Person
ORG:Example Ltd.;
item1.EMAIL;type=INTERNET;type=HOME;type=pref:other@example.com
item1.X-ABLabel:_$!<HomePage>!$_
TEL;type=CELL;type=VOICE:+1 555 555 0100
BDAY;VALUE=date:1990-01-15
PHOTO;ENCODING=b;TYPE=GIF:R0lGODlhAQABAIAAAP///wAAACH5BAEAAAAALAAAAAABAAEAAAICRAEAOw==
REV:2026-12-08T12:00:00Z
UID:other-1@example.com
END:VCARD
`

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

func sample4() string { return crlf(sample4LF) }

func sample3() string { return crlf(sample3LF) }

// wrap puts body (lines in CRLF) into a VCARD.
func wrap(body string) string { return "BEGIN:VCARD\r\n" + body + "END:VCARD\r\n" }

// minimal is the smallest valid 4.0 card, with body (lines in CRLF) added.
func minimal(body string) string { return wrap("VERSION:4.0\r\nFN:x\r\n" + body) }

func mustReplace(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("the sample has no %q", old)
	}
	return strings.Replace(s, old, new, 1)
}

func mustParse(t testing.TB, s string) *Card {
	t.Helper()
	c, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
