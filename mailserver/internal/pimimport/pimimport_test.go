// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pimimport

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

// An export as calendar programs write it: METHOD:PUBLISH, a name, a time zone, a recurring event with an
// instance changed on its own, a to-do, an all-day event without a UID, and a free-busy block.
const export = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example Corp.//Calendar 1.0//EN
CALSCALE:GREGORIAN
METHOD:PUBLISH
X-WR-CALNAME:Team\, work
BEGIN:VTIMEZONE
TZID:Europe/Copenhagen
BEGIN:STANDARD
DTSTART:19701025T030000
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:19700329T020000
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
END:DAYLIGHT
END:VTIMEZONE
BEGIN:VTIMEZONE
TZID:America/New_York
BEGIN:STANDARD
DTSTART:19701101T020000
TZOFFSETFROM:-0400
TZOFFSETTO:-0500
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:weekly@example.com
DTSTAMP:20270101T000000Z
DTSTART;TZID=Europe/Copenhagen:20270104T090000
DTEND;TZID=Europe/Copenhagen:20270104T093000
RRULE:FREQ=WEEKLY;COUNT=10
SUMMARY:Weekly
BEGIN:VALARM
ACTION:DISPLAY
DESCRIPTION:Soon
TRIGGER:-PT10M
END:VALARM
END:VEVENT
BEGIN:VTODO
UID:task@example.com
DTSTAMP:20270101T000000Z
SUMMARY:A long summary that is folded over more than one physical line because it is longer than seve
 nty-five octets
END:VTODO
BEGIN:VEVENT
UID:weekly@example.com
DTSTAMP:20270101T000000Z
RECURRENCE-ID;TZID=Europe/Copenhagen:20270111T090000
DTSTART;TZID=Europe/Copenhagen:20270111T100000
DTEND;TZID=Europe/Copenhagen:20270111T103000
SUMMARY:Weekly, moved
END:VEVENT
BEGIN:VEVENT
DTSTAMP:20270101T000000Z
DTSTART;VALUE=DATE:20270201
SUMMARY:No UID
END:VEVENT
BEGIN:VFREEBUSY
UID:fb@example.com
DTSTAMP:20270101T000000Z
END:VFREEBUSY
END:VCALENDAR
`

func TestSplitCalendar(t *testing.T) {
	for _, form := range []string{export, crlf(export)} {
		cal, err := SplitCalendar([]byte("\xef\xbb\xbf" + form))
		if err != nil {
			t.Fatal(err)
		}
		if cal.Name != "Team, work" || cal.Timezones != 2 || len(cal.Items) != 4 {
			t.Fatalf("name %q, zones %d, items %d", cal.Name, cal.Timezones, len(cal.Items))
		}
		weekly, task, noUID, fb := cal.Items[0], cal.Items[1], cal.Items[2], cal.Items[3]
		if weekly.UID != "weekly@example.com" || weekly.Comp != "VEVENT" || weekly.Position != 3 || weekly.Line != 30 || weekly.Problem != "" {
			t.Fatalf("weekly at %d, line %d: %q %q %q", weekly.Position, weekly.Line, weekly.UID, weekly.Comp, weekly.Problem)
		}
		obj, err := ical.Parse(weekly.Data)
		if err != nil {
			t.Fatal(err)
		}
		if err := ical.Validate(obj); err != nil {
			t.Fatal(err)
		}
		if obj.Prop("METHOD") != nil || obj.Prop("CALSCALE").Value != "GREGORIAN" || obj.Prop("PRODID").Value != "-//Example Corp.//Calendar 1.0//EN" {
			t.Fatalf("calendar properties %+v", obj.Props)
		}
		// Only the zone it uses, then the series and its override.
		if n := len(obj.Children); n != 3 || obj.Children[0].Name != "VTIMEZONE" || obj.Children[0].Prop("TZID").Value != "Europe/Copenhagen" ||
			obj.Children[1].Prop("RECURRENCE-ID") != nil || obj.Children[2].Prop("RECURRENCE-ID") == nil || len(obj.Children[1].ChildrenNamed("VALARM")) != 1 {
			t.Fatalf("weekly's components %d", n)
		}
		if task.UID != "task@example.com" || task.Comp != "VTODO" || task.Problem != "" || !strings.Contains(string(task.Data), "SUMMARY:A long") {
			t.Fatalf("task %+v", task)
		}
		if t2, _ := ical.Parse(task.Data); t2 == nil || len(t2.ChildrenNamed("VTIMEZONE")) != 0 || !strings.HasSuffix(t2.ChildrenNamed("VTODO")[0].Prop("SUMMARY").Value, "seventy-five octets") {
			t.Fatalf("task data %q", task.Data)
		}
		if !strings.HasPrefix(noUID.UID, "urn:uuid:") || noUID.Problem != "" || !strings.Contains(string(noUID.Data), "UID:"+noUID.UID) {
			t.Fatalf("no UID %+v", noUID)
		}
		if fb.Comp != "VFREEBUSY" || fb.Problem != ProblemUnsupported || fb.Data != nil {
			t.Fatalf("free-busy %+v", fb)
		}
	}
	// The UID made for an event without one is the same at a second import, and another for other content.
	a, _ := SplitCalendar([]byte(export))
	b, _ := SplitCalendar([]byte(crlf(export)))
	c, _ := SplitCalendar([]byte(strings.Replace(export, "SUMMARY:No UID", "SUMMARY:No UID either", 1)))
	if a.Items[2].UID != b.Items[2].UID || a.Items[2].UID == c.Items[2].UID {
		t.Fatalf("derived UIDs %q %q %q", a.Items[2].UID, b.Items[2].UID, c.Items[2].UID)
	}
}

// A component that is not valid is reported and the rest are read; two VCALENDARs in one file are both read.
func TestSplitCalendarPieces(t *testing.T) {
	file := `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//EN
BEGIN:VEVENT
UID:one
DTSTAMP:20270101T000000Z
DTSTART:20270105T090000Z
END:VEVENT
BEGIN:VEVENT
UID:bad
DTSTAMP;=x:nope
END:VEVENT
BEGIN:X-SOMETHING
UID:x
END:X-SOMETHING
END:VCALENDAR
BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//EN
X-WR-CALNAME:Second
BEGIN:VJOURNAL
UID:journal
DTSTAMP:20270101T000000Z
END:VJOURNAL
END:VCALENDAR
`
	cal, err := SplitCalendar([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if cal.Name != "Second" || len(cal.Items) != 4 {
		t.Fatalf("%q, %+v", cal.Name, cal.Items)
	}
	want := []struct {
		comp, problem string
		pos           int
	}{{"VEVENT", "", 1}, {"VEVENT", ProblemInvalid, 2}, {"X-SOMETHING", ProblemUnsupported, 3}, {"VJOURNAL", "", 4}}
	for i, w := range want {
		if it := cal.Items[i]; it.Comp != w.comp || it.Problem != w.problem || it.Position != w.pos || (it.Data == nil) != (w.problem != "") {
			t.Fatalf("item %d: %+v", i, it)
		}
	}
}

// An event and a to-do of one UID are no one calendar object: the UID's object is not valid.
func TestSplitCalendarMixedUID(t *testing.T) {
	file := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\n" +
		"BEGIN:VEVENT\nUID:same\nDTSTAMP:20270101T000000Z\nDTSTART:20270105T090000Z\nEND:VEVENT\n" +
		"BEGIN:VTODO\nUID:same\nDTSTAMP:20270101T000000Z\nEND:VTODO\n" +
		"END:VCALENDAR\n"
	cal, err := SplitCalendar([]byte(file))
	if err != nil || len(cal.Items) != 1 || cal.Items[0].Problem != ProblemInvalid || cal.Items[0].Data != nil {
		t.Fatalf("%v %+v", err, cal)
	}
	// Many components of one UID, each small, that together are more than an object may hold.
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\n")
	for i := range ical.MaxComponents + 1 {
		fmt.Fprintf(&b, "BEGIN:VEVENT\nUID:u\nRECURRENCE-ID:2027%04dT090000Z\nEND:VEVENT\n", i)
	}
	b.WriteString("END:VCALENDAR\n")
	cal, err = SplitCalendar([]byte(b.String()))
	if err != nil || len(cal.Items) != 1 || cal.Items[0].Data != nil || cal.Items[0].Problem == "" {
		t.Fatalf("%v, %d items", err, len(cal.Items))
	}
}

// A file that breaks the frame is refused as a whole, without quoting it.
func TestSplitCalendarRefuses(t *testing.T) {
	head := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\n"
	ev := "BEGIN:VEVENT\nUID:a\nDTSTAMP:20270101T000000Z\nEND:VEVENT\n"
	for name, file := range map[string]string{
		"empty":          " \n\n",
		"not a calendar": "BEGIN:VCARD\nEND:VCARD\n",
		"text before":    "secret text\n" + head + "END:VCALENDAR\n",
		"no end":         head + ev,
		"inside":         head + "BEGIN:VEVENT\nUID:a\n",
		"wrong end":      head + "BEGIN:VEVENT\nEND:VTODO\nEND:VCALENDAR\n",
		"stray end":      head + "END:VEVENT\n",
		"fold first":     " secret\n" + head + "END:VCALENDAR\n",
		"not utf-8":      head + "SUMMARY:\xff\nEND:VCALENDAR\n",
		"too deep":       head + strings.Repeat("BEGIN:X\n", 8) + strings.Repeat("END:X\n", 8) + "END:VCALENDAR\n",
		"long header":    head + "X-A:" + strings.Repeat("a", maxHeaderBytes) + "\nEND:VCALENDAR\n",
		"too large":      head + strings.Repeat("X", MaxFileBytes) + "\nEND:VCALENDAR\n",
	} {
		_, err := SplitCalendar([]byte(file))
		var e *Error
		if !errors.As(err, &e) {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s: the refusal quotes the file: %v", name, err)
		}
	}
	// The counts.
	many := head + strings.Repeat("BEGIN:VTIMEZONE\nTZID:z\nEND:VTIMEZONE\n", MaxTimezones+1) + "END:VCALENDAR\n"
	if _, err := SplitCalendar([]byte(many)); err == nil {
		t.Fatal("more time zones than a file may hold")
	}
	many = head + strings.Repeat("BEGIN:X-A\nEND:X-A\n", MaxItems+1) + "END:VCALENDAR\n"
	if _, err := SplitCalendar([]byte(many)); err == nil {
		t.Fatal("more components than a file may hold")
	}
	// A piece larger than MaxPieceBytes is reported, not read.
	big := head + "BEGIN:VEVENT\nUID:big\nDESCRIPTION:" + strings.Repeat("a\n ", MaxPieceBytes/3+1) + "x\nEND:VEVENT\n" + ev + "END:VCALENDAR\n"
	cal, err := SplitCalendar([]byte(big))
	if err != nil || len(cal.Items) != 2 || cal.Items[0].Problem != ProblemTooLarge || cal.Items[1].Problem != "" {
		t.Fatalf("a large piece: %v %+v", err, cal)
	}
}

const cards = `BEGIN:VCARD
VERSION:3.0
FN:Ann Example
N:Example;Ann;;;
EMAIL;TYPE=INTERNET:ann@example.com
UID:ann-1
END:VCARD

BEGIN:VCARD
VERSION:4.0
FN:Bo Example
EMAIL:bo@example.com
END:VCARD
BEGIN:VCARD
VERSION:2.1
N:Old;Card
TEL;HOME:123
END:VCARD
BEGIN:VCARD
VERSION:3.0
FN;=x:broken
END:VCARD
`

func TestSplitContacts(t *testing.T) {
	for _, form := range []string{cards, crlf(cards)} {
		items, err := SplitContacts([]byte(form))
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 4 {
			t.Fatalf("%d items", len(items))
		}
		ann, bo, old, broken := items[0], items[1], items[2], items[3]
		if ann.UID != "ann-1" || ann.Problem != "" || ann.Position != 1 || ann.Line != 1 || !strings.HasPrefix(string(ann.Data), "BEGIN:VCARD") || !strings.Contains(string(ann.Data), "FN:Ann Example") {
			t.Fatalf("ann %+v", ann)
		}
		if !bytes.Contains([]byte(form), ann.Data) {
			t.Fatal("a card with a UID is not given as written")
		}
		c, err := vcard.Parse(bo.Data)
		if err != nil || bo.Problem != "" || !strings.HasPrefix(bo.UID, "urn:uuid:") || c.Prop("UID").Value != bo.UID || c.Props[1].Name != "UID" {
			t.Fatalf("bo %+v, %v", bo, err)
		}
		if err := vcard.Validate(c); err != nil {
			t.Fatal(err)
		}
		if old.Problem != ProblemVersion21 || broken.Problem != ProblemInvalid || old.Data != nil || broken.Data != nil {
			t.Fatalf("old %+v, broken %+v", old, broken)
		}
	}
	// The made UID is the same for the same card, whatever its line ends and folds, and another for another card.
	a, _ := SplitContacts([]byte(cards))
	b, _ := SplitContacts([]byte(crlf(cards)))
	c, _ := SplitContacts([]byte(strings.Replace(cards, "FN:Bo Example", "FN:Bo Other", 1)))
	if a[1].UID != b[1].UID || a[1].UID == c[1].UID {
		t.Fatalf("made UIDs %q %q %q", a[1].UID, b[1].UID, c[1].UID)
	}
}

func TestSplitContactsRefuses(t *testing.T) {
	card := "BEGIN:VCARD\nVERSION:4.0\nFN:A\nEND:VCARD\n"
	for name, file := range map[string]string{
		"empty":        "\n",
		"text outside": "secret\n" + card,
		"no end":       "BEGIN:VCARD\nVERSION:4.0\n",
		"nested":       "BEGIN:VCARD\nBEGIN:VCARD\nEND:VCARD\nEND:VCARD\n",
		"wrong end":    "BEGIN:VCARD\nEND:VCALENDAR\n",
		"not utf-8":    "BEGIN:VCARD\nFN:\xc3\nEND:VCARD\n",
		"calendar":     "BEGIN:VCALENDAR\nEND:VCALENDAR\n",
	} {
		_, err := SplitContacts([]byte(file))
		var e *Error
		if !errors.As(err, &e) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := SplitContacts([]byte(strings.Repeat(card, MaxItems+1))); err == nil {
		t.Fatal("more cards than a file may hold")
	}
	items, err := SplitContacts([]byte(strings.Repeat(card, 3)))
	if err != nil || len(items) != 3 || items[0].UID != items[2].UID {
		t.Fatalf("three equal cards: %v %+v", err, items)
	}
}

// A file at the limits is read in bounded time and memory: as many events as a file may hold.
func TestSplitCalendarAtTheLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\n")
	n := 0
	for b.Len() < MaxFileBytes-400 && n < MaxItems {
		fmt.Fprintf(&b, "BEGIN:VEVENT\r\nUID:e%d\r\nDTSTAMP:20270101T000000Z\r\nDTSTART:20270105T090000Z\r\nEND:VEVENT\r\n", n)
		n++
	}
	b.WriteString("END:VCALENDAR\r\n")
	cal, err := SplitCalendar([]byte(b.String()))
	if err != nil || len(cal.Items) != n {
		t.Fatalf("%v, %d of %d", err, len(cal.Items), n)
	}
}
