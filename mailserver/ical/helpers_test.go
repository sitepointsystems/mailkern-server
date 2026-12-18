package ical

import (
	"strings"
	"testing"
)

// sampleLF is a calendar shaped like what desktop and web clients write: a time zone with two observances, a
// weekly meeting with exceptions, attendees, escaped text and an alarm, and a task. Tests use it with CRLF.
const sampleLF = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Calendar 1.0//EN
CALSCALE:GREGORIAN
BEGIN:VTIMEZONE
TZID:Europe/Berlin
BEGIN:DAYLIGHT
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
TZNAME:CEST
DTSTART:19700329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
TZNAME:CET
DTSTART:19701025T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:20261208T120000Z-1@example.com
DTSTAMP:20261208T120000Z
DTSTART;TZID=Europe/Berlin:20261210T100000
DTEND;TZID=Europe/Berlin:20261210T110000
RRULE:FREQ=WEEKLY;BYDAY=TH;UNTIL=20270311T090000Z
EXDATE;TZID=Europe/Berlin:20261224T100000,20261231T100000
SUMMARY:Weekly planning\, team A
DESCRIPTION:Agenda:\n1. Status\n2. Größe der Räume
LOCATION:Room 1\; second floor
ORGANIZER;CN="Organiser, Example":mailto:organiser@example.com
ATTENDEE;CN=Attendee One;ROLE=REQ-PARTICIPANT;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:one@example.com
ATTENDEE;CN="Say ^'hi^'";X-NOTE=line^nbreak;DELEGATED-FROM="mailto:a@example.com","mailto:b@example.com":mailto:two@example.com
CATEGORIES:Work,Planning
BEGIN:VALARM
ACTION:DISPLAY
DESCRIPTION:Reminder
TRIGGER:-PT15M
END:VALARM
END:VEVENT
BEGIN:VTODO
UID:todo-1@example.com
DTSTAMP:20261208T120000Z
DUE;VALUE=DATE:20261215
STATUS:NEEDS-ACTION
PERCENT-COMPLETE:0
PRIORITY:1
SUMMARY:Book the rooms
END:VTODO
END:VCALENDAR
`

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

func sample() string { return crlf(sampleLF) }

// wrap puts body (lines in CRLF) into a VCALENDAR.
func wrap(body string) string { return "BEGIN:VCALENDAR\r\n" + body + "END:VCALENDAR\r\n" }

func mustReplace(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("the sample has no %q", old)
	}
	return strings.Replace(s, old, new, 1)
}

func mustParse(t testing.TB, s string) *Component {
	t.Helper()
	c, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
