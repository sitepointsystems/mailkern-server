// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jscalendar

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

func crlf(s string) string { return strings.ReplaceAll(strings.TrimLeft(s, "\n"), "\n", "\r\n") }

func parse(t testing.TB, s string) *ical.Component {
	t.Helper()
	c, err := ical.Parse([]byte(crlf(s)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ical.Validate(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// viaJSON is a value as a JMAP client sends it back.
func viaJSON(t testing.TB, v map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// write writes ev, encodes, parses and validates it.
func write(t testing.TB, ev map[string]any, old *ical.Component) (*ical.Component, string) {
	t.Helper()
	c, err := ToICal(viaJSON(t, ev), old, Options{Now: time.Unix(1800000000, 0), Self: "mailto:me@example.com"})
	if err != nil {
		t.Fatalf("ToICal: %v", err)
	}
	b, err := c.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	back, err := ical.Parse(b)
	if err == nil {
		err = ical.Validate(back)
	}
	if err != nil {
		t.Fatalf("not valid: %v\n%s", err, b)
	}
	return back, string(b)
}

func get(t testing.TB, v any, path string) any {
	t.Helper()
	for _, p := range strings.Split(path, "/") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func canonOf(v any) string { return Canon(v) }

const meeting = `
BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Calendar//EN
X-WR-CALNAME:kept
BEGIN:VEVENT
UID:meet-1@example.com
DTSTAMP:20270101T120000Z
CREATED:20261230T080000Z
LAST-MODIFIED:20270101T110000Z
SEQUENCE:2
DTSTART;TZID=Europe/Berlin:20270105T090000
DTEND;TZID=Europe/Berlin:20270105T103000
SUMMARY:Planning\, Q1
DESCRIPTION:Agenda:\n1. Budget
LOCATION:Room 4
GEO:52.52;13.40
STATUS:CONFIRMED
TRANSP:OPAQUE
CLASS:PRIVATE
PRIORITY:5
CATEGORIES:work,planning
COLOR:teal
ORGANIZER;CN=Organiser:mailto:boss@example.com
ATTENDEE;CN=Organiser;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:boss@example.com
ATTENDEE;CN=Guest;PARTSTAT=NEEDS-ACTION;RSVP=TRUE;SCHEDULE-STATUS=1.2:mailto:guest@example.com
ATTENDEE;CUTYPE=ROOM;ROLE=NON-PARTICIPANT:mailto:room4@example.com
X-VENDOR-THING:keep me
BEGIN:VALARM
UID:al1
ACTION:DISPLAY
DESCRIPTION:Soon
TRIGGER:-PT15M
X-APPLE-DEFAULT-ALARM:TRUE
END:VALARM
END:VEVENT
END:VCALENDAR
`

func TestFromICalMeeting(t *testing.T) {
	ev, err := FromICal(parse(t, meeting))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"@type": "Event", "version": "2.0", "uid": "meet-1@example.com", "prodId": "-//Example//Calendar//EN",
		"title": "Planning, Q1", "description": "Agenda:\n1. Budget", "start": "2027-01-05T09:00:00",
		"timeZone": "Europe/Berlin", "duration": "PT1H30M", "status": "confirmed", "freeBusyStatus": "busy",
		"privacy": "private", "priority": 5, "sequence": 2, "color": "teal", "created": "2026-12-30T08:00:00Z",
		"updated": "2027-01-01T11:00:00Z", "keywords": map[string]any{"work": true, "planning": true},
		"organizerCalendarAddress": "mailto:boss@example.com",
	}
	for k, v := range want {
		if canonOf(ev[k]) != canonOf(v) {
			t.Errorf("%s = %v, want %v", k, ev[k], v)
		}
	}
	if loc := get(t, ev, "locations/1"); canonOf(loc) != `{"@type":"Location","coordinates":"geo:52.52,13.40","name":"Room 4"}` {
		t.Errorf("locations %v", canonOf(ev["locations"]))
	}
	boss := get(t, ev, "participants/"+ParticipantID("mailto:boss@example.com"))
	if canonOf(boss) != `{"@type":"Participant","calendarAddress":"mailto:boss@example.com","email":"boss@example.com","isOwner":true,"name":"Organiser","participationStatus":"accepted","role":"chair"}` {
		t.Errorf("organizer %s", canonOf(boss))
	}
	guest := get(t, ev, "participants/"+ParticipantID("mailto:guest@example.com"))
	if get(t, guest, "expectReply") != true || get(t, guest, "participationStatus") != "needs-action" || get(t, guest, "isOwner") != nil {
		t.Errorf("guest %s", canonOf(guest))
	}
	room := get(t, ev, "participants/"+ParticipantID("mailto:room4@example.com"))
	if get(t, room, "kind") != "location" || get(t, room, "role") != "informational" {
		t.Errorf("room %s", canonOf(room))
	}
	if a := get(t, ev, "alerts/al1"); canonOf(a) != `{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT15M"}}` {
		t.Errorf("alert %s", canonOf(a))
	}
}

// What JSCalendar does not show survives a JMAP update; what it shows is written back as it was.
func TestRoundTripKeepsWhatDoesNotMap(t *testing.T) {
	old := parse(t, meeting)
	ev, _ := FromICal(old)
	ev["title"] = "Planning, Q1 (moved)"
	back, text := write(t, ev, old)
	for _, s := range []string{"X-WR-CALNAME:kept", "X-VENDOR-THING:keep me", "X-APPLE-DEFAULT-ALARM:TRUE", "SCHEDULE-STATUS=1.2", "SUMMARY:Planning\\, Q1 (moved)", "DTEND;TZID=Europe/Berlin:20270105T103000", "CLASS:PRIVATE", "GEO:52.52;13.40"} {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in\n%s", s, text)
		}
	}
	if strings.Contains(text, "JSPROP") || strings.Contains(text, "X-JMAP-ID") {
		t.Errorf("a JSPROP or X-JMAP-ID where none is needed:\n%s", text)
	}
	again, err := FromICal(back)
	if err != nil {
		t.Fatal(err)
	}
	if d := Diff(viaJSON(t, ev), viaJSON(t, again)); len(d) != 0 {
		t.Fatalf("changed in the round: %s", canonOf(d))
	}
}

const weekly = `
BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Calendar//EN
BEGIN:VEVENT
UID:weekly-1
DTSTAMP:20270101T120000Z
DTSTART;TZID=America/New_York:20270104T100000
DURATION:PT1H
SUMMARY:Standup
RRULE:FREQ=WEEKLY;UNTIL=20270301T150000Z;BYDAY=MO,WE;WKST=MO
EXDATE;TZID=America/New_York:20270111T100000
RDATE;TZID=America/New_York:20270116T100000
ATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com
ORGANIZER:mailto:a@example.com
END:VEVENT
BEGIN:VEVENT
UID:weekly-1
DTSTAMP:20270101T120000Z
RECURRENCE-ID;TZID=America/New_York:20270118T100000
DTSTART;TZID=America/New_York:20270118T113000
DURATION:PT1H
SUMMARY:Standup (late)
ATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com
ORGANIZER:mailto:a@example.com
END:VEVENT
END:VCALENDAR
`

func TestRecurrence(t *testing.T) {
	old := parse(t, weekly)
	ev, err := FromICal(old)
	if err != nil {
		t.Fatal(err)
	}
	rule := canonOf(ev["recurrenceRule"])
	if rule != `{"@type":"RecurrenceRule","byDay":[{"@type":"NDay","day":"mo"},{"@type":"NDay","day":"we"}],"firstDayOfWeek":"mo","frequency":"weekly","until":"2027-03-01T10:00:00"}` {
		t.Errorf("rule %s", rule)
	}
	ro := canonOf(ev["recurrenceOverrides"])
	if ro != `{"2027-01-11T10:00:00":{"excluded":true},"2027-01-16T10:00:00":{},"2027-01-18T10:00:00":{"start":"2027-01-18T11:30:00","title":"Standup (late)"}}` {
		t.Errorf("overrides %s", ro)
	}
	inst, ok := Instance(ev, "2027-01-18T10:00:00")
	if !ok || inst["start"] != "2027-01-18T11:30:00" || inst["title"] != "Standup (late)" || inst["recurrenceRule"] != nil {
		t.Errorf("instance %v", inst)
	}
	if _, ok := Instance(ev, "2027-01-11T10:00:00"); ok {
		t.Error("an excluded instance")
	}

	// A JMAP client moves one more instance and changes the series' title.
	ev["title"] = "Daily standup"
	ev["recurrenceOverrides"].(map[string]any)["2027-01-20T10:00:00"] = map[string]any{"start": "2027-01-20T09:00:00"}
	back, text := write(t, ev, old)
	for _, s := range []string{"RRULE:FREQ=WEEKLY;UNTIL=20270301T150000Z;BYDAY=MO,WE;WKST=MO", "EXDATE;TZID=America/New_York:20270111T100000", "RDATE;TZID=America/New_York:20270116T100000", "RECURRENCE-ID;TZID=America/New_York:20270120T100000", "SUMMARY:Standup (late)"} {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in\n%s", s, text)
		}
	}
	again, _ := FromICal(back)
	if d := Diff(viaJSON(t, ev), viaJSON(t, again)); len(d) != 0 {
		t.Fatalf("changed in the round: %s", canonOf(d))
	}
	// the expansion agrees: the moved instance is at 09:00 New York time
	found := false
	_ = ical.Expand(back, "VEVENT", ical.ExpandOptions{From: ical.AllFrom, To: ical.AllTo}, func(in ical.Instance) bool {
		if in.Override && LocalString(in.RecurrenceID) == "2027-01-20T10:00:00" {
			found = in.Start.Hour == 9
		}
		return true
	})
	if !found {
		t.Error("the new override is not an instance")
	}
}

func TestAllDayAndFloating(t *testing.T) {
	ev := map[string]any{"@type": "Event", "uid": "u1", "title": "Holiday", "start": "2027-05-01T00:00:00", "showWithoutTime": true, "duration": "P2D"}
	_, text := write(t, ev, nil)
	if !strings.Contains(text, "DTSTART;VALUE=DATE:20270501") || !strings.Contains(text, "DTEND;VALUE=DATE:20270503") {
		t.Fatalf("all-day:\n%s", text)
	}
	ev = map[string]any{"uid": "u2", "start": "2027-05-01T08:00:00", "duration": "PT30M", "recurrenceRule": map[string]any{"frequency": "daily", "count": 3}}
	back, text := write(t, ev, nil)
	if !strings.Contains(text, "DTSTART:20270501T080000\r\n") || !strings.Contains(text, "DTEND:20270501T083000\r\n") || !strings.Contains(text, "RRULE:FREQ=DAILY;COUNT=3") {
		t.Fatalf("floating:\n%s", text)
	}
	got, _ := FromICal(back)
	if got["timeZone"] != nil || got["duration"] != "PT30M" {
		t.Fatalf("floating back: %v", got)
	}
	// UTC, and an end in another zone
	ev = map[string]any{"uid": "u3", "start": "2027-05-01T08:00:00", "timeZone": "Europe/London", "duration": "PT11H", "endTimeZone": "Asia/Tokyo"}
	back, text = write(t, ev, nil)
	if !strings.Contains(text, "DTEND;TZID=Asia/Tokyo:20270502T030000") {
		t.Fatalf("end zone:\n%s", text)
	}
	got, _ = FromICal(back)
	if got["endTimeZone"] != "Asia/Tokyo" || got["duration"] != "PT11H" {
		t.Fatalf("end zone back: %v", got)
	}
}

// Participants and alerts made over JMAP: ids kept, the organizer set, and properties iCalendar has no place for
// kept in JSPROP.
func TestCreateFromJMAP(t *testing.T) {
	ev := map[string]any{
		"@type": "Event", "uid": "new-1", "title": "Review", "start": "2027-02-01T14:00:00", "timeZone": "Europe/Paris",
		"duration": "PT45M", "organizerCalendarAddress": "mailto:me@example.com",
		"participants": map[string]any{
			"me":  map[string]any{"@type": "Participant", "calendarAddress": "mailto:me@example.com", "name": "Me", "isOwner": true, "participationStatus": "accepted"},
			"bob": map[string]any{"calendarAddress": "mailto:bob@example.com", "email": "bob@example.com", "expectReply": true, "participationStatus": "needs-action", "role": "optional"},
		},
		"alerts": map[string]any{
			"a1": map[string]any{"trigger": map[string]any{"@type": "OffsetTrigger", "offset": "-PT10M", "relativeTo": "start"}},
			"a2": map[string]any{"trigger": map[string]any{"@type": "AbsoluteTrigger", "when": "2027-02-01T12:00:00Z"}, "action": "email", "acknowledged": "2027-02-01T12:00:05Z"},
		},
		"virtualLocations": map[string]any{"v1": map[string]any{"@type": "VirtualLocation", "uri": "https://example.com/meet/1"}},
		"locations": map[string]any{
			"main": map[string]any{"name": "Office"},
			"aux":  map[string]any{"name": "Overflow room", "locationTypes": map[string]any{"office": true}},
		},
		"mainLocationId": "main",
	}
	back, text := write(t, ev, nil)
	for _, s := range []string{"ORGANIZER;CN=Me;X-JMAP-ID=me:mailto:me@example.com", "ROLE=OPT-PARTICIPANT", "RSVP=TRUE", "X-JMAP-ID=bob", "TRIGGER:-PT10M", "TRIGGER;VALUE=DATE-TIME:20270201T120000Z", "ACTION:EMAIL", "ATTENDEE:mailto:me@example.com", "LOCATION;X-JMAP-ID=main:Office", "JSPROP;JSPTR=virtualLocations"} {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in\n%s", s, text)
		}
	}
	got, err := FromICal(back)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"participants", "alerts", "virtualLocations", "locations", "mainLocationId", "organizerCalendarAddress", "duration", "timeZone"} {
		if canonOf(got[k]) != canonOf(viaJSON(t, ev)[k]) && k != "participants" && k != "alerts" {
			t.Errorf("%s: %s, want %s", k, canonOf(got[k]), canonOf(ev[k]))
		}
	}
	if get(t, got, "participants/bob/role") != "optional" || get(t, got, "participants/me/isOwner") != true || get(t, got, "participants/bob/email") != "bob@example.com" {
		t.Errorf("participants %s", canonOf(got["participants"]))
	}
	if get(t, got, "alerts/a2/action") != "email" || get(t, got, "alerts/a2/acknowledged") != "2027-02-01T12:00:05Z" || get(t, got, "alerts/a1/trigger/offset") != "-PT10M" {
		t.Errorf("alerts %s", canonOf(got["alerts"]))
	}
	// and once more: nothing changes in a second round
	_, text2 := write(t, got, back)
	again, _ := FromICal(parse(t, strings.ReplaceAll(text2, "\r\n", "\n")))
	if d := Diff(viaJSON(t, got), viaJSON(t, again)); len(d) != 0 {
		t.Fatalf("changed in the second round: %s", canonOf(d))
	}
}

func TestInstanceOnly(t *testing.T) {
	old := parse(t, `
BEGIN:VCALENDAR
VERSION:2.0
PRODID:x
BEGIN:VEVENT
UID:inv
DTSTAMP:20270101T000000Z
RECURRENCE-ID;TZID=Europe/Rome:20270301T100000
DTSTART;TZID=Europe/Rome:20270301T100000
SUMMARY:One time
END:VEVENT
BEGIN:VEVENT
UID:inv
DTSTAMP:20270101T000000Z
RECURRENCE-ID;TZID=Europe/Rome:20270308T100000
DTSTART;TZID=Europe/Rome:20270308T100000
SUMMARY:Another time
END:VEVENT
END:VCALENDAR
`)
	ev, err := FromICal(old)
	if err != nil || ev["recurrenceId"] != "2027-03-01T10:00:00" || ev["recurrenceIdTimeZone"] != "Europe/Rome" || ev["title"] != "One time" {
		t.Fatalf("%v %v", ev, err)
	}
	ev["title"] = "One time, changed"
	_, text := write(t, ev, old)
	if !strings.Contains(text, "SUMMARY:Another time") || !strings.Contains(text, "SUMMARY:One time\\, changed") || strings.Count(text, "RECURRENCE-ID") != 2 {
		t.Fatalf("instances:\n%s", text)
	}
}

func TestToICalRefuses(t *testing.T) {
	base := func() map[string]any {
		return map[string]any{"uid": "x", "start": "2027-01-01T10:00:00", "timeZone": "Europe/Berlin"}
	}
	cases := []struct {
		path string
		edit func(map[string]any)
	}{
		{"start", func(e map[string]any) { delete(e, "start") }},
		{"start", func(e map[string]any) { e["start"] = "2027-01-01 10:00" }},
		{"uid", func(e map[string]any) { delete(e, "uid") }},
		{"timeZone", func(e map[string]any) { e["timeZone"] = "Mars/Olympus" }},
		{"duration", func(e map[string]any) { e["duration"] = "1 hour" }},
		{"duration", func(e map[string]any) {
			e["duration"] = "PT1H"
			e["showWithoutTime"] = true
			e["start"] = "2027-01-01T00:00:00"
		}},
		{"status", func(e map[string]any) { e["status"] = "maybe" }},
		{"priority", func(e map[string]any) { e["priority"] = 12 }},
		{"title", func(e map[string]any) { e["title"] = "a\x00b" }},
		{"participants/p1/participationStatus", func(e map[string]any) {
			e["participants"] = map[string]any{"p1": map[string]any{"calendarAddress": "mailto:a@example.com", "participationStatus": "perhaps"}}
		}},
		{"participants/p1/calendarAddress", func(e map[string]any) {
			e["participants"] = map[string]any{"p1": map[string]any{"calendarAddress": "mailto:a@example.com\r\nX:y"}}
		}},
		{"alerts/a1/trigger", func(e map[string]any) { e["alerts"] = map[string]any{"a1": map[string]any{}} }},
		{"recurrenceRule/frequency", func(e map[string]any) { e["recurrenceRule"] = map[string]any{"interval": 2} }},
		{"recurrenceRule/byMonth", func(e map[string]any) {
			e["recurrenceRule"] = map[string]any{"frequency": "yearly", "byMonth": []any{"13"}}
		}},
		{"recurrenceOverrides/2027-01-08T10:00:00/uid", func(e map[string]any) {
			e["recurrenceOverrides"] = map[string]any{"2027-01-08T10:00:00": map[string]any{"uid": "other"}}
		}},
		{"recurrenceOverrides/2027-01-08T10:00:00/locations~1x~1name", func(e map[string]any) {
			e["recurrenceOverrides"] = map[string]any{"2027-01-08T10:00:00": map[string]any{"locations/x/name": "y"}}
		}},
		{"recurrenceOverrides/tomorrow", func(e map[string]any) {
			e["recurrenceOverrides"] = map[string]any{"tomorrow": map[string]any{}}
		}},
	}
	for _, c := range cases {
		ev := base()
		c.edit(ev)
		_, err := ToICal(viaJSON(t, ev), nil, Options{})
		var inv *Invalid
		if !errors.As(err, &inv) || inv.Path != c.path {
			t.Errorf("%s: %v", c.path, err)
		}
	}
	// a value that would break a line never reaches one
	ev := base()
	ev["participants"] = map[string]any{"p1": map[string]any{"calendarAddress": "mailto:a@example.com", "name": "a\nb"}}
	if _, err := ToICal(ev, nil, Options{}); err == nil {
		t.Error("a line feed in a name")
	}
}

func TestDurations(t *testing.T) {
	for s, want := range map[string]string{"PT1H": "PT1H", "P1D": "P1D", "P1W": "P7D", "P1W2DT3H4M5S": "P9DT3H4M5S", "PT0S": "PT0S", "P0D": "PT0S", "PT90M": "PT1H30M"} {
		d, ok := parseDuration(s, false)
		if !ok || d.String() != want {
			t.Errorf("%s: %v %q", s, ok, d.String())
		}
	}
	for _, s := range []string{"", "P", "PT", "1H", "P1H", "PT1D", "P1DT", "PT1M1H", "P1D1W", "-PT1H", "P1.5D", "PT1234567890S"} {
		if _, ok := parseDuration(s, false); ok {
			t.Errorf("%q accepted", s)
		}
	}
	if d, ok := parseDuration("-PT15M", true); !ok || d.String() != "-PT15M" {
		t.Errorf("signed %v %s", ok, d.String())
	}
	if _, ok := ParseUTC("2027-01-01T10:00:00.250Z"); !ok {
		t.Error("a fraction")
	}
	for _, s := range []string{"2027-01-01T10:00:00", "2027-13-01T10:00:00Z", "2027-01-01T10:00:00+01:00"} {
		if _, ok := ParseUTC(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
}
