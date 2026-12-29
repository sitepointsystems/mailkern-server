package imip

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

// object is an iTIP object with the method and extra lines in its VEVENT.
func object(method string, extra ...string) string {
	s := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\n"
	if method != "" {
		s += "METHOD:" + method + "\n"
	}
	s += "BEGIN:VEVENT\nUID:u1@example.org\nDTSTAMP:20261201T000000Z\nDTSTART:20261210T100000Z\nDTEND:20261210T110000Z\nSUMMARY:Planning\nORGANIZER:mailto:org@example.org\nATTENDEE;RSVP=TRUE:mailto:b@example.com\n"
	for _, e := range extra {
		s += e + "\n"
	}
	return crlf(s + "END:VEVENT\nEND:VCALENDAR\n")
}

// mail is a message from "from" with a text part and the calendar part, base64, with the Content-Type params.
func mail(from, ctParams, cal string) string {
	return crlf("From: "+from+"\nTo: b@example.com\nSubject: Invitation\nMIME-Version: 1.0\nContent-Type: multipart/alternative; boundary=\"b1\"\n\n"+
		"--b1\nContent-Type: text/plain; charset=utf-8\n\nYou are invited.\n--b1\nContent-Type: text/calendar; charset=utf-8"+ctParams+"\nContent-Transfer-Encoding: base64\n\n") +
		base64.StdEncoding.EncodeToString([]byte(cal)) + crlf("\n--b1--\n")
}

func read(t *testing.T, m string) (*Message, error) {
	t.Helper()
	return Read(strings.NewReader(m), int64(len(m)))
}

func TestReadFindsTheInvitation(t *testing.T) {
	m, err := read(t, mail("Org <Org@Example.org>", "; method=REQUEST", object("REQUEST")))
	if err != nil {
		t.Fatal(err)
	}
	if m.Method != MethodRequest || m.From != "org@example.org" || m.Calendar.Children[0].Prop("UID").Value != "u1@example.org" {
		t.Fatalf("%+v", m)
	}
	for _, method := range []string{"cancel", "REPLY"} {
		m, err := read(t, mail("org@example.org", "", object(method)))
		if err != nil || m.Method != strings.ToUpper(method) {
			t.Fatalf("%s: %+v %v", method, m, err)
		}
	}
	// a plain text/calendar message with no multipart, quoted-printable
	plain := crlf("From: org@example.org\nMIME-Version: 1.0\nContent-Type: text/calendar; method=REQUEST\nContent-Transfer-Encoding: quoted-printable\n\n") + object("REQUEST")
	if m, err := read(t, plain); err != nil || m.Method != MethodRequest {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestReadLeavesOtherMailAlone(t *testing.T) {
	forwarded := crlf("From: friend@example.net\nMIME-Version: 1.0\nContent-Type: multipart/mixed; boundary=\"o\"\n\n--o\nContent-Type: text/plain\n\nSee below.\n--o\nContent-Type: message/rfc822\n\n") +
		mail("org@example.org", "; method=REQUEST", object("REQUEST")) + crlf("\n--o--\n")
	cases := map[string]string{
		"no calendar":          crlf("From: a@example.org\nSubject: Hi\n\nHello.\n"),
		"a calendar file":      mail("org@example.org", "", object("")),
		"publish":              mail("org@example.org", "; method=PUBLISH", object("PUBLISH")),
		"counter":              mail("org@example.org", "", object("COUNTER")),
		"forwarded invite":     forwarded,
		"not a message at all": "\x00\x01",
	}
	for name, m := range cases {
		if _, err := read(t, m); !errors.Is(err, ErrNone) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReadRefuses(t *testing.T) {
	big := object("REQUEST", "DESCRIPTION:"+strings.Repeat("x", 70)+"\n "+strings.Repeat(strings.Repeat("y", 70)+"\r\n ", MaxObject/70)+"z")
	twoUIDs := strings.Replace(object("REQUEST"), "END:VCALENDAR", "BEGIN:VEVENT\r\nUID:other\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:20261211T100000Z\r\nORGANIZER:mailto:org@example.org\r\nEND:VEVENT\r\nEND:VCALENDAR", 1)
	cases := map[string]string{
		"method differs":   mail("org@example.org", "; method=CANCEL", object("REQUEST")),
		"too large":        mail("org@example.org", "", big),
		"does not parse":   mail("org@example.org", "", "BEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\n"),
		"two UIDs":         mail("org@example.org", "", twoUIDs),
		"another charset":  strings.Replace(mail("org@example.org", "", object("REQUEST")), "text/calendar; charset=utf-8", "text/calendar; charset=iso-8859-1", 1),
		"only a time zone": mail("org@example.org", "", crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nMETHOD:REQUEST\nBEGIN:VTIMEZONE\nTZID:X\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0100\nEND:STANDARD\nEND:VTIMEZONE\nEND:VCALENDAR\n")),
	}
	for name, m := range cases {
		_, err := read(t, m)
		var ref *Refusal
		if !errors.As(err, &ref) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a bad part first does not hide a good one after it
	two := strings.Replace(mail("org@example.org", "; method=CANCEL", object("REQUEST")), "--b1--", "--b1\r\nContent-Type: text/calendar; method=REQUEST\r\n\r\n"+object("REQUEST")+"--b1--", 1)
	if m, err := read(t, two); err != nil || m.Method != MethodRequest {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestReadFromNeedsOneAddress(t *testing.T) {
	for from, want := range map[string]string{
		"org@example.org":                      "org@example.org",
		"A <a@example.org>, B <b@example.org>": "",
		"Undisclosed:;":                        "",
	} {
		m, err := read(t, mail(from, "", object("REQUEST")))
		if err != nil || m.From != want {
			t.Errorf("%q: %+v %v", from, m, err)
		}
	}
	twice := "From: x@example.org\r\n" + mail("org@example.org", "", object("REQUEST"))
	if m, err := read(t, twice); err != nil || m.From != "" {
		t.Fatalf("two From fields: %+v %v", m, err)
	}
}

func TestReadKnowsListMail(t *testing.T) {
	for header, want := range map[string]bool{
		"":                                            false,
		"List-Id: <team.example.net>\n":               true,
		"list-post: <mailto:t@example.net>\n":         true,
		"Precedence: list\n":                          true,
		"precedence:\n LIST (a list)\n":               true,
		"Precedence: bulk\nPrecedence: list\n":        true,
		"Precedence: bulk\n":                          false,
		"Precedence:\n":                               false,
		"List-Unsubscribe: <https://example.net/u>\n": false, // newsletters and calendar services have it too
		"X-List-Id: <team.example.net>\n":             false,
	} {
		m, err := read(t, crlf(header)+mail("org@example.org", "", object("REQUEST")))
		if err != nil || m.List != want {
			t.Errorf("%q: %+v %v", header, m, err)
		}
	}
	// a field of a part is not the message's
	part := strings.Replace(mail("org@example.org", "", object("REQUEST")), "Content-Type: text/calendar", "List-Id: <x.example.net>\r\nContent-Type: text/calendar", 1)
	if m, err := read(t, part); err != nil || m.List {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestJudge(t *testing.T) {
	pass := []DMARC{{Domain: "example.org", Result: "pass"}}
	cases := []struct {
		from, submitter, mailFrom string
		dmarc                     []DMARC
		want                      Trust
	}{
		{"org@example.org", "", "bounce@example.org", pass, TrustPass},
		{"org@example.org", "", "", []DMARC{{Domain: "EXAMPLE.org", Result: "PASS"}}, TrustPass},
		{"org@example.org", "", "", []DMARC{{Domain: "example.org", Result: "fail"}}, TrustFail},
		{"org@example.org", "", "", []DMARC{{Domain: "example.org", Result: "pass"}, {Domain: "example.org", Result: "fail"}}, TrustFail},
		{"org@example.org", "", "", []DMARC{{Domain: "example.org", Result: "none"}}, TrustNone},
		{"org@example.org", "", "", []DMARC{{Domain: "other.example", Result: "pass"}}, TrustNone},
		{"org@example.org", "", "", nil, TrustNone},
		{"org@example.org", "org@example.org", "org@example.org", nil, TrustPass},
		{"org@example.org", "someone@example.org", "someone@example.org", pass, TrustFail},
		{"", "", "", pass, TrustFail},
	}
	for i, c := range cases {
		if got := Judge(c.from, c.submitter, c.mailFrom, c.dmarc); got != c.want {
			t.Errorf("case %d: %v, want %v", i, got, c.want)
		}
	}
}

func parse(t *testing.T, s string) *ical.Component {
	t.Helper()
	c, err := ical.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBuildReadsBack(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		method, extra, from, subject string
	}{
		{"REQUEST", "SEQUENCE:0", "org@example.org", "Subject: Invitation: Planning"},
		{"REQUEST", "SEQUENCE:2", "org@example.org", "Subject: Updated invitation: Planning"},
		{"CANCEL", "STATUS:CANCELLED", "org@example.org", "Subject: Cancelled: Planning"},
	} {
		out, err := Build(Outgoing{From: c.from, To: "b@example.com", Calendar: parse(t, object(c.method, c.extra)), Now: now})
		if err != nil {
			t.Fatal(err)
		}
		checkLines(t, out)
		s := string(out)
		for _, want := range []string{"From: <" + c.from + ">\r\n", "To: <b@example.com>\r\n", c.subject + "\r\n", "Date: Wed, 09 Dec 2026 10:00:00 +0000\r\n",
			"Content-Type: text/calendar; charset=utf-8; method=" + c.method + "\r\n", "What: Planning", "When: 2026-12-10 10:00 UTC"} {
			if !strings.Contains(s, want) {
				t.Fatalf("missing %q in:\n%s", want, s)
			}
		}
		m, err := Read(bytes.NewReader(out), int64(len(out)))
		if err != nil || m.Method != c.method || m.From != c.from {
			t.Fatalf("%+v %v", m, err)
		}
	}
	reply := strings.Replace(object("REPLY"), "ATTENDEE;RSVP=TRUE:mailto:b@example.com", "ATTENDEE;PARTSTAT=TENTATIVE:mailto:b@example.com", 1)
	out, err := Build(Outgoing{From: "b@example.com", To: "org@example.org", Calendar: parse(t, reply), Now: now})
	if err != nil || !strings.Contains(string(out), "Subject: Tentative: Planning\r\n") || !strings.Contains(string(out), "has answered maybe") {
		t.Fatalf("%s %v", out, err)
	}
}

// A summary is never more than one header line and never a header of its own; a long one in many scripts is
// encoded and folded into short lines.
func TestBuildEncodesTheSubject(t *testing.T) {
	now := time.Now()
	for _, summary := range []string{`Hello\nBcc: x@example.net`, strings.Repeat("Møde i København ✓ ", 40)} {
		cal := parse(t, strings.Replace(object("REQUEST"), "SUMMARY:Planning", "SUMMARY:"+summary, 1))
		out, err := Build(Outgoing{From: "org@example.org", To: "b@example.com", Calendar: cal, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		checkLines(t, out)
		head, _, _ := strings.Cut(string(out), "\r\n\r\n")
		if strings.Contains(head, "\r\nBcc:") {
			t.Fatalf("a header was injected:\n%s", head)
		}
	}
	for _, bad := range []string{"", "a b@example.org", "a@b@example.org", "<a@example.org>", "a@example.org\r\nBcc: x@y"} {
		if _, err := Build(Outgoing{From: bad, To: "b@example.com", Calendar: parse(t, object("REQUEST")), Now: now}); err == nil {
			t.Errorf("%q was taken as an address", bad)
		}
	}
	if _, err := Build(Outgoing{From: "org@example.org", To: "b@example.com", Calendar: parse(t, object("")), Now: now}); err == nil {
		t.Error("an object without METHOD was built")
	}
}

// checkLines: CRLF line ends only, no line over 998 bytes, the header ASCII.
func checkLines(t *testing.T, out []byte) {
	t.Helper()
	head, _, _ := bytes.Cut(out, []byte("\r\n\r\n"))
	for _, c := range head {
		if c >= 0x80 {
			t.Fatalf("a header byte that is not ASCII:\n%s", head)
		}
	}
	for i, line := range bytes.Split(out, []byte("\r\n")) {
		if len(line) > 998 || bytes.ContainsAny(line, "\r\n") {
			t.Fatalf("line %d is %d bytes or holds a bare CR or LF", i, len(line))
		}
	}
}
