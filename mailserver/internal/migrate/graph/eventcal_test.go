// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The event corpus: Graph's event resource as the reader asks for it (times in UTC, Prefer: outlook.timezone="UTC"),
// one of each shape the converter must handle (#1697 S3a). Names and addresses are made up.
var eventCorpus = map[string]string{
	// A weekly meeting on Mondays at 09:00 in Berlin: the second one moved to Tuesday afternoon, the third cancelled.
	"weekly-moved-cancelled": `{
		"id": "AAMkAGI1-weekly", "type": "seriesMaster", "iCalUId": "040000008200E00074C5B7101A82E00800000000A1B2C3D4",
		"subject": "Weekly planning", "body": {"contentType": "html", "content": "<p>Agenda</p><p>Notes &amp; actions</p>"},
		"start": {"dateTime": "2026-01-05T08:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-01-05T09:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "W. Europe Standard Time", "originalEndTimeZone": "W. Europe Standard Time",
		"showAs": "busy", "importance": "normal", "sensitivity": "normal",
		"createdDateTime": "2025-12-01T10:00:00.1234567Z", "lastModifiedDateTime": "2025-12-20T11:30:00Z",
		"recurrence": {
			"pattern": {"type": "weekly", "interval": 1, "daysOfWeek": ["monday"], "firstDayOfWeek": "monday", "index": "first"},
			"range": {"type": "numbered", "startDate": "2026-01-05", "recurrenceTimeZone": "W. Europe Standard Time", "numberOfOccurrences": 6}
		},
		"cancelledOccurrences": ["OID.AAMkAGI1-weekly.2026-01-19"],
		"exceptionOccurrences": [{
			"id": "AAMkAGI1-weekly-x1", "type": "exception", "subject": "Weekly planning (moved)",
			"originalStart": "2026-01-12T08:00:00Z",
			"start": {"dateTime": "2026-01-13T13:00:00.0000000", "timeZone": "UTC"},
			"end": {"dateTime": "2026-01-13T14:00:00.0000000", "timeZone": "UTC"},
			"originalStartTimeZone": "W. Europe Standard Time", "lastModifiedDateTime": "2025-12-21T09:00:00Z"
		}]
	}`,
	"all-day": `{
		"id": "AAMkAGI1-allday", "type": "singleInstance", "iCalUId": "allday-1@example.com", "subject": "Conference",
		"isAllDay": true, "showAs": "free", "categories": ["Travel", "Work, external"],
		"start": {"dateTime": "2026-05-13T22:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-05-15T22:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "W. Europe Standard Time", "originalEndTimeZone": "W. Europe Standard Time"
	}`,
	// 01:30 EST to 03:30 EDT on the night the clocks go forward in New York: one hour.
	"across-daylight-change": `{
		"id": "AAMkAGI1-dst", "type": "singleInstance", "iCalUId": "dst-1@example.com", "subject": "Night shift",
		"start": {"dateTime": "2026-03-08T06:30:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-03-08T07:30:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "Eastern Standard Time", "originalEndTimeZone": "Eastern Standard Time"
	}`,
	"daily-across-daylight-change": `{
		"id": "AAMkAGI1-daily", "type": "seriesMaster", "iCalUId": "daily-1@example.com", "subject": "Stand-up",
		"start": {"dateTime": "2026-03-06T14:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-03-06T14:15:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "Eastern Standard Time", "originalEndTimeZone": "Eastern Standard Time",
		"recurrence": {
			"pattern": {"type": "daily", "interval": 1},
			"range": {"type": "endDate", "startDate": "2026-03-06", "endDate": "2026-03-09", "recurrenceTimeZone": "Eastern Standard Time"}
		}
	}`,
	"meeting": `{
		"id": "AAMkAGI1-meeting", "type": "singleInstance", "iCalUId": "meeting-1@example.com", "subject": "Review; budget, Q3",
		"body": {"contentType": "text", "content": "Line one\r\nLine two"},
		"start": {"dateTime": "2026-02-10T13:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-02-10T14:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "GMT Standard Time", "originalEndTimeZone": "GMT Standard Time",
		"importance": "high", "showAs": "tentative",
		"organizer": {"emailAddress": {"name": "Alex Example", "address": "alex@example.com"}},
		"attendees": [
			{"type": "required", "status": {"response": "accepted"}, "emailAddress": {"name": "Sam \"S\" Example", "address": "sam@example.com"}},
			{"type": "optional", "status": {"response": "tentativelyAccepted"}, "emailAddress": {"name": "Kim, Example", "address": "kim@example.com"}},
			{"type": "resource", "status": {"response": "none"}, "emailAddress": {"name": "Room 1", "address": "room1@example.com"}},
			{"type": "required", "status": {"response": "declined"}, "emailAddress": {"name": "No address", "address": "not an address"}}
		],
		"onlineMeeting": {"joinUrl": "https://teams.example.com/l/meetup-join/abc"}
	}`,
	"private-with-reminder": `{
		"id": "AAMkAGI1-private", "type": "singleInstance", "iCalUId": "private-1@example.com", "subject": "Doctor",
		"sensitivity": "private", "isReminderOn": true, "reminderMinutesBeforeStart": 15,
		"location": {"displayName": "Clinic"},
		"start": {"dateTime": "2026-04-02T07:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-04-02T07:30:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "Romance Standard Time", "originalEndTimeZone": "Romance Standard Time"
	}`,
	"custom-zone-series": `{
		"id": "AAMkAGI1-custom", "type": "seriesMaster", "iCalUId": "custom-1@example.com", "subject": "Odd zone",
		"start": {"dateTime": "2026-01-07T10:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-01-07T11:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "tzone://Microsoft/Custom", "originalEndTimeZone": "tzone://Microsoft/Custom",
		"recurrence": {
			"pattern": {"type": "weekly", "interval": 2, "daysOfWeek": ["wednesday"], "firstDayOfWeek": "sunday"},
			"range": {"type": "noEnd", "startDate": "2026-01-07", "recurrenceTimeZone": "tzone://Microsoft/Custom"}
		}
	}`,
	"attachments": `{
		"id": "AAMkAGI1-att", "type": "singleInstance", "iCalUId": "att-1@example.com", "subject": "With files",
		"hasAttachments": true,
		"start": {"dateTime": "2026-06-01T08:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-06-01T09:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "UTC"
	}`,
	"no-ical-uid": `{
		"id": "AAMkAGI1-nouid", "type": "singleInstance", "subject": "Made by an app",
		"start": {"dateTime": "2026-06-02T08:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-06-02T08:00:00.0000000", "timeZone": "UTC"}
	}`,
	"cancelled": `{
		"id": "AAMkAGI1-cancel", "type": "singleInstance", "iCalUId": "cancel-1@example.com", "subject": "Called off",
		"isCancelled": true,
		"start": {"dateTime": "2026-06-03T08:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-06-03T09:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "Tokyo Standard Time", "originalEndTimeZone": "Tokyo Standard Time"
	}`,
	"all-day-series-cancelled": `{
		"id": "AAMkAGI1-adseries", "type": "seriesMaster", "iCalUId": "adseries-1@example.com", "subject": "Bins out",
		"isAllDay": true,
		"start": {"dateTime": "2026-01-05T08:00:00.0000000", "timeZone": "UTC"},
		"end": {"dateTime": "2026-01-06T08:00:00.0000000", "timeZone": "UTC"},
		"originalStartTimeZone": "Pacific Standard Time",
		"recurrence": {
			"pattern": {"type": "weekly", "interval": 1, "daysOfWeek": ["monday"]},
			"range": {"type": "endDate", "startDate": "2026-01-05", "endDate": "2026-01-26", "recurrenceTimeZone": "Pacific Standard Time"}
		},
		"cancelledOccurrences": ["OID.x.2026-01-12"],
		"exceptionOccurrences": [{"originalStart": "2026-01-19T08:00:00Z", "isCancelled": true}]
	}`,
}

// convertJSON converts one corpus entry.
func convertJSON(t *testing.T, name string, attachments int) (*eventObject, *ical.Component) {
	t.Helper()
	obj, err := eventFromJSON([]byte(eventCorpus[name]), attachments)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	cal, err := ical.Parse(obj.Data)
	if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, obj.Data)
	}
	if err := ical.Validate(cal); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, obj.Data)
	}
	return obj, cal
}

// lines is the object's content lines, unfolded.
func lines(data []byte) []string {
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n ", ""), "\r\n"), "\r\n")
}

func mustHaveLines(t *testing.T, data []byte, want ...string) {
	t.Helper()
	got := lines(data)
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("no line %q in\n%s", w, data)
		}
	}
}

func mustLackPrefix(t *testing.T, data []byte, prefixes ...string) {
	t.Helper()
	for _, l := range lines(data) {
		for _, p := range prefixes {
			if strings.HasPrefix(l, p) {
				t.Errorf("a line %q in\n%s", l, data)
			}
		}
	}
}

// instants is every instance's start and end, by its start.
func instants(t *testing.T, cal *ical.Component) [][2]time.Time {
	t.Helper()
	var out [][2]time.Time
	err := ical.Expand(cal, "VEVENT", ical.ExpandOptions{From: ical.AllFrom, To: ical.AllTo}, func(in ical.Instance) bool {
		if !in.Exact {
			t.Errorf("an instance that is not exact: %+v", in)
		}
		out = append(out, [2]time.Time{time.Unix(in.From, 0).UTC(), time.Unix(in.To, 0).UTC()})
		return len(out) < 100
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(out, func(a, b [2]time.Time) int { return a[0].Compare(b[0]) })
	return out
}

func utcAt(s string) time.Time {
	t, err := time.Parse("2006-01-02T15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

// Every entry of the corpus converts, reads back and is valid, and the same event makes the same bytes.
func TestEventCorpusConverts(t *testing.T) {
	for name := range eventCorpus {
		obj, cal := convertJSON(t, name, 0)
		again, _ := eventFromJSON([]byte(eventCorpus[name]), 0)
		if !bytes.Equal(obj.Data, again.Data) {
			t.Errorf("%s: two conversions differ", name)
		}
		if cal.Prop("METHOD") != nil {
			t.Errorf("%s: a METHOD", name)
		}
		uids := map[string]bool{}
		for _, c := range cal.ChildrenNamed("VEVENT") {
			uids[c.Prop("UID").Value] = true
		}
		if len(uids) != 1 || !uids[obj.UID] {
			t.Errorf("%s: UIDs %v, want only %q", name, uids, obj.UID)
		}
	}
}

func TestEventWeeklySeriesWithMovedAndCancelled(t *testing.T) {
	obj, cal := convertJSON(t, "weekly-moved-cancelled", 0)
	if obj.UID != "040000008200E00074C5B7101A82E00800000000A1B2C3D4" {
		t.Errorf("the series' UID: %q", obj.UID)
	}
	mustHaveLines(t, obj.Data,
		"DTSTART;TZID=Europe/Berlin:20260105T090000",
		"DTEND;TZID=Europe/Berlin:20260105T100000",
		"RRULE:FREQ=WEEKLY;INTERVAL=1;BYDAY=MO;WKST=MO;COUNT=6",
		"EXDATE;TZID=Europe/Berlin:20260119T090000",
		"RECURRENCE-ID;TZID=Europe/Berlin:20260112T090000",
		"DTSTART;TZID=Europe/Berlin:20260113T140000",
		"SUMMARY:Weekly planning (moved)",
		"DTSTAMP:20251220T113000Z",
		"CREATED:20251201T100000Z",
		"LAST-MODIFIED:20251220T113000Z",
		"TRANSP:OPAQUE",
		"X-MICROSOFT-CDO-BUSYSTATUS:BUSY",
	)
	desc := cal.ChildrenNamed("VEVENT")[0].Prop("DESCRIPTION")
	if desc == nil || !strings.Contains(ical.UnescapeText(desc.Value), "Agenda") || strings.Contains(desc.Value, "<p>") ||
		!strings.Contains(ical.UnescapeText(desc.Value), "Notes & actions") {
		t.Errorf("the description from HTML: %+v", desc)
	}
	if len(obj.Lost) != 0 {
		t.Errorf("lost: %v", obj.Lost)
	}
	// Five instances: the 12th moved to the 13th at 14:00, the 19th gone.
	want := []time.Time{utcAt("2026-01-05T08:00"), utcAt("2026-01-13T13:00"), utcAt("2026-01-26T08:00"),
		utcAt("2026-02-02T08:00"), utcAt("2026-02-09T08:00")}
	got := instants(t, cal)
	if len(got) != len(want) {
		t.Fatalf("instances: %v", got)
	}
	for i := range want {
		if !got[i][0].Equal(want[i]) || got[i][1].Sub(got[i][0]) != time.Hour {
			t.Errorf("instance %d: %v, want %v", i, got[i], want[i])
		}
	}
}

func TestEventAllDay(t *testing.T) {
	obj, _ := convertJSON(t, "all-day", 0)
	mustHaveLines(t, obj.Data,
		"DTSTART;VALUE=DATE:20260514",
		"DTEND;VALUE=DATE:20260516",
		"TRANSP:TRANSPARENT",
		"X-MICROSOFT-CDO-BUSYSTATUS:FREE",
		`CATEGORIES:Travel,Work\, external`,
	)
	// The same with a zone Mailkern cannot resolve: the date still comes out right, and the zone is named.
	var e wireEvent
	if err := json.Unmarshal([]byte(eventCorpus["all-day"]), &e); err != nil {
		t.Fatal(err)
	}
	e.OriginalStartTimeZone = "tzone://Microsoft/Custom"
	o2, err := eventCalendar(&e, 0)
	if err != nil {
		t.Fatal(err)
	}
	mustHaveLines(t, o2.Data, "DTSTART;VALUE=DATE:20260514", "DTEND;VALUE=DATE:20260516")
	if o2.Lost[lossZone] != 1 {
		t.Errorf("lost: %v", o2.Lost)
	}
}

func TestEventAllDaySeriesCancelled(t *testing.T) {
	obj, cal := convertJSON(t, "all-day-series-cancelled", 0)
	mustHaveLines(t, obj.Data,
		"DTSTART;VALUE=DATE:20260105",
		"DTEND;VALUE=DATE:20260106",
		"RRULE:FREQ=WEEKLY;INTERVAL=1;BYDAY=MO;WKST=SU;UNTIL=20260126",
		"EXDATE;VALUE=DATE:20260112",
		"EXDATE;VALUE=DATE:20260119",
	)
	z := ical.NewZones(nil, time.UTC)
	var days []string
	err := ical.Expand(cal, "VEVENT", ical.ExpandOptions{Zones: z, From: ical.AllFrom, To: ical.AllTo}, func(in ical.Instance) bool {
		days = append(days, in.Start.String())
		return true
	})
	if err != nil || !slices.Equal(days, []string{"20260105", "20260126"}) {
		t.Errorf("days: %v %v", days, err)
	}
}

// A single event in New York across the night the clocks go forward: its wall times are kept, its length is exact.
func TestEventAcrossDaylightChange(t *testing.T) {
	obj, cal := convertJSON(t, "across-daylight-change", 0)
	mustHaveLines(t, obj.Data,
		"DTSTART;TZID=America/New_York:20260308T013000",
		"DTEND;TZID=America/New_York:20260308T033000",
	)
	got := instants(t, cal)
	if len(got) != 1 || !got[0][0].Equal(utcAt("2026-03-08T06:30")) || got[0][1].Sub(got[0][0]) != time.Hour {
		t.Errorf("instances: %v", got)
	}

	// A daily series in the same zone keeps 09:00 local before and after the change.
	obj, cal = convertJSON(t, "daily-across-daylight-change", 0)
	mustHaveLines(t, obj.Data,
		"DTSTART;TZID=America/New_York:20260306T090000",
		"RRULE:FREQ=DAILY;INTERVAL=1;UNTIL=20260310T035959Z",
	)
	want := []time.Time{utcAt("2026-03-06T14:00"), utcAt("2026-03-07T14:00"), utcAt("2026-03-08T13:00"), utcAt("2026-03-09T13:00")}
	got = instants(t, cal)
	if len(got) != len(want) {
		t.Fatalf("instances: %v", got)
	}
	for i := range want {
		if !got[i][0].Equal(want[i]) {
			t.Errorf("instance %d: %v, want %v", i, got[i][0], want[i])
		}
	}
}

// Each of Microsoft's six recurrence patterns, with the dates the series falls on.
func TestEventRecurrencePatterns(t *testing.T) {
	for _, c := range []struct {
		name, start, pattern, rangeJSON, rule string
		dates                                 []string
	}{
		{"daily", "2026-01-01T09:00", `{"type":"daily","interval":2}`, `{"type":"numbered","numberOfOccurrences":3}`,
			"FREQ=DAILY;INTERVAL=2;COUNT=3", []string{"2026-01-01", "2026-01-03", "2026-01-05"}},
		{"weekly, several days", "2026-01-05T09:00", `{"type":"weekly","interval":1,"daysOfWeek":["monday","wednesday","friday"],"firstDayOfWeek":"sunday"}`,
			`{"type":"numbered","numberOfOccurrences":4}`,
			"FREQ=WEEKLY;INTERVAL=1;BYDAY=MO,WE,FR;WKST=SU;COUNT=4", []string{"2026-01-05", "2026-01-07", "2026-01-09", "2026-01-12"}},
		{"absolute monthly on the 31st", "2026-01-31T09:00", `{"type":"absoluteMonthly","interval":1,"dayOfMonth":31}`,
			`{"type":"numbered","numberOfOccurrences":4}`,
			"FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1;COUNT=4", []string{"2026-01-31", "2026-02-28", "2026-03-31", "2026-04-30"}},
		{"relative monthly, one day", "2026-01-13T09:00", `{"type":"relativeMonthly","interval":1,"daysOfWeek":["tuesday"],"index":"second"}`,
			`{"type":"numbered","numberOfOccurrences":3}`,
			"FREQ=MONTHLY;INTERVAL=1;BYDAY=2TU;COUNT=3", []string{"2026-01-13", "2026-02-10", "2026-03-10"}},
		{"relative monthly, several days", "2026-01-30T09:00",
			`{"type":"relativeMonthly","interval":1,"daysOfWeek":["monday","tuesday","wednesday","thursday","friday"],"index":"last"}`,
			`{"type":"numbered","numberOfOccurrences":3}`,
			"FREQ=MONTHLY;INTERVAL=1;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1;COUNT=3", []string{"2026-01-30", "2026-02-27", "2026-03-31"}},
		{"absolute yearly on the 29th of February", "2028-02-29T09:00", `{"type":"absoluteYearly","interval":1,"month":2,"dayOfMonth":29}`,
			`{"type":"numbered","numberOfOccurrences":3}`,
			"FREQ=YEARLY;INTERVAL=1;BYMONTH=2;BYMONTHDAY=28,29;BYSETPOS=-1;COUNT=3", []string{"2028-02-29", "2029-02-28", "2030-02-28"}},
		{"relative yearly", "2026-09-07T09:00", `{"type":"relativeYearly","interval":1,"month":9,"daysOfWeek":["monday"],"index":"first"}`,
			`{"type":"numbered","numberOfOccurrences":3}`,
			"FREQ=YEARLY;INTERVAL=1;BYMONTH=9;BYDAY=1MO;COUNT=3", []string{"2026-09-07", "2027-09-06", "2028-09-04"}},
		{"until a date", "2026-01-01T09:00", `{"type":"daily","interval":1}`, `{"type":"endDate","endDate":"2026-01-03"}`,
			"FREQ=DAILY;INTERVAL=1;UNTIL=20260103T235959Z", []string{"2026-01-01", "2026-01-02", "2026-01-03"}},
	} {
		start := utcAt(c.start)
		data := `{"id":"x","type":"seriesMaster","iCalUId":"p@example.com","originalStartTimeZone":"UTC",
			"start":{"dateTime":"` + start.Format("2006-01-02T15:04:05") + `","timeZone":"UTC"},
			"end":{"dateTime":"` + start.Add(time.Hour).Format("2006-01-02T15:04:05") + `","timeZone":"UTC"},
			"recurrence":{"pattern":` + c.pattern + `,"range":` + c.rangeJSON + `}}`
		obj, err := eventFromJSON([]byte(data), 0)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		mustHaveLines(t, obj.Data, "RRULE:"+c.rule)
		cal, _ := ical.Parse(obj.Data)
		var dates []string
		for _, in := range instants(t, cal) {
			dates = append(dates, in[0].Format("2006-01-02"))
		}
		if !slices.Equal(dates, c.dates) {
			t.Errorf("%s: %v, want %v", c.name, dates, c.dates)
		}
	}
}

// A pattern that cannot be converted leaves the series' first occurrence, named in Lost.
func TestEventUnconvertiblePattern(t *testing.T) {
	for _, pattern := range []string{`{"type":"weekly","interval":1}`, `{"type":"hourly","interval":1}`,
		`{"type":"absoluteYearly","interval":1,"month":2,"dayOfMonth":30}`, `{"type":"relativeMonthly","daysOfWeek":["monday"],"index":"fifth"}`} {
		data := `{"id":"x","type":"seriesMaster","iCalUId":"p@example.com","originalStartTimeZone":"UTC",
			"start":{"dateTime":"2026-01-01T09:00:00","timeZone":"UTC"},"end":{"dateTime":"2026-01-01T10:00:00","timeZone":"UTC"},
			"recurrence":{"pattern":` + pattern + `,"range":{"type":"noEnd"}},
			"cancelledOccurrences":["OID.x.2026-01-08"]}`
		obj, err := eventFromJSON([]byte(data), 0)
		if err != nil {
			t.Fatalf("%s: %v", pattern, err)
		}
		if obj.Lost[lossPattern] != 1 {
			t.Errorf("%s: lost %v", pattern, obj.Lost)
		}
		mustLackPrefix(t, obj.Data, "RRULE", "EXDATE")
		mustHaveLines(t, obj.Data, "DTSTART:20260101T090000Z")
	}
}

func TestEventMeeting(t *testing.T) {
	obj, cal := convertJSON(t, "meeting", 0)
	mustHaveLines(t, obj.Data,
		"DTSTART;TZID=Europe/London:20260210T130000",
		`SUMMARY:Review\; budget\, Q3`,
		"LOCATION:https://teams.example.com/l/meetup-join/abc",
		"PRIORITY:1",
		"X-MICROSOFT-CDO-BUSYSTATUS:TENTATIVE",
		"ORGANIZER;CN=Alex Example:mailto:alex@example.com",
		"ATTENDEE;CN=Sam ^'S^' Example;ROLE=REQ-PARTICIPANT;PARTSTAT=ACCEPTED:mailto:sam@example.com",
		`ATTENDEE;CN="Kim, Example";ROLE=OPT-PARTICIPANT;PARTSTAT=TENTATIVE:mailto:kim@example.com`,
		"ATTENDEE;CN=Room 1;CUTYPE=RESOURCE;ROLE=NON-PARTICIPANT;PARTSTAT=NEEDS-ACTION:mailto:room1@example.com",
	)
	ev := cal.ChildrenNamed("VEVENT")[0]
	if n := len(ev.PropsNamed("ATTENDEE")); n != 3 {
		t.Errorf("attendees: %d (the one without an address is left out)", n)
	}
	if d := ical.UnescapeText(ev.Prop("DESCRIPTION").Value); d != "Line one\nLine two\n\nOnline meeting: https://teams.example.com/l/meetup-join/abc" {
		t.Errorf("description: %q", d)
	}
	mustLackPrefix(t, obj.Data, "METHOD", "RSVP")
}

func TestEventPrivateWithReminder(t *testing.T) {
	obj, cal := convertJSON(t, "private-with-reminder", 0)
	mustHaveLines(t, obj.Data, "CLASS:PRIVATE", "LOCATION:Clinic", "DTSTART;TZID=Europe/Paris:20260402T090000")
	alarms := cal.ChildrenNamed("VEVENT")[0].ChildrenNamed("VALARM")
	if len(alarms) != 1 || alarms[0].Prop("TRIGGER").Value != "-PT15M" || alarms[0].Prop("ACTION").Value != "DISPLAY" {
		t.Errorf("alarms: %+v", alarms)
	}
}

// A series in Outlook's custom zone is stored at its instants in UTC and the zone is named.
func TestEventCustomZone(t *testing.T) {
	obj, _ := convertJSON(t, "custom-zone-series", 0)
	mustHaveLines(t, obj.Data, "DTSTART:20260107T100000Z", "RRULE:FREQ=WEEKLY;INTERVAL=2;BYDAY=WE;WKST=SU")
	mustLackPrefix(t, obj.Data, "DTSTART;TZID")
	if obj.Lost[lossZone] != 1 || len(obj.Lost) != 1 {
		t.Errorf("lost: %v", obj.Lost)
	}
}

func TestEventAttachments(t *testing.T) {
	obj, cal := convertJSON(t, "attachments", 3)
	d := ical.UnescapeText(cal.ChildrenNamed("VEVENT")[0].Prop("DESCRIPTION").Value)
	if d != "3 attachments of this event were not brought across from Microsoft 365." || obj.Lost[lossAttachments] != 3 {
		t.Errorf("%q %v", d, obj.Lost)
	}
	obj, cal = convertJSON(t, "attachments", 0)
	d = ical.UnescapeText(cal.ChildrenNamed("VEVENT")[0].Prop("DESCRIPTION").Value)
	if !strings.HasPrefix(d, "The attachments") || obj.Lost[lossAttachments] != 1 {
		t.Errorf("%q %v", d, obj.Lost)
	}
	mustLackPrefix(t, obj.Data, "ATTACH")
}

func TestEventUIDAndStatus(t *testing.T) {
	obj, _ := convertJSON(t, "no-ical-uid", 0)
	if obj.UID != eventUID("AAMkAGI1-nouid") || len(obj.UID) != 36 {
		t.Errorf("UID: %q", obj.UID)
	}
	obj, _ = convertJSON(t, "cancelled", 0)
	mustHaveLines(t, obj.Data, "STATUS:CANCELLED", "DTSTART;TZID=Asia/Tokyo:20260603T170000")
}

// What cannot be converted at all is refused with a named reason.
func TestEventRefused(t *testing.T) {
	for _, c := range []struct{ data, reason string }{
		{`{"id":`, reasonMalformed},
		{`[]`, reasonMalformed},
		{`{"id":"x","iCalUId":"u"}`, reasonMalformed},
		{`{"id":"x","start":{"dateTime":"2026-13-01T00:00:00","timeZone":"UTC"}}`, reasonMalformed},
		{`{"id":"x","start":{"dateTime":"2026-01-01T00:00:00","timeZone":"Nowhere Standard Time"}}`, reasonMalformed},
		{`{"start":{"dateTime":"2026-01-01T00:00:00","timeZone":"UTC"}}`, reasonMalformed},
		{`{"id":"x","type":"occurrence","start":{"dateTime":"2026-01-01T00:00:00","timeZone":"UTC"}}`, reasonOccurrence},
		{`{"id":"x","type":"exception","start":{"dateTime":"2026-01-01T00:00:00","timeZone":"UTC"}}`, reasonOccurrence},
	} {
		_, err := eventFromJSON([]byte(c.data), 0)
		var ee *eventError
		if !errors.As(err, &ee) || ee.Reason != c.reason {
			t.Errorf("%s: %v, want %s", c.data, err, c.reason)
		}
	}
}

// A description beyond the limit is cut and named; a bad exception and an unreadable cancelled occurrence are named.
func TestEventLossesNamed(t *testing.T) {
	var e wireEvent
	if err := json.Unmarshal([]byte(eventCorpus["weekly-moved-cancelled"]), &e); err != nil {
		t.Fatal(err)
	}
	e.Body = &wireBody{ContentType: "text", Content: strings.Repeat("ab, ", maxEventDescription)}
	e.CancelledOccurrences = append(e.CancelledOccurrences, "OID.no-date")
	e.ExceptionOccurrences = append(e.ExceptionOccurrences, wireEvent{OriginalStart: "not a time"},
		wireEvent{OriginalStart: "2026-01-26T08:00:00Z"}) // no start of its own
	obj, err := eventCalendar(&e, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[eventLoss]int{lossDescription: 1, lossCancelled: 1, lossException: 2}
	for k, v := range want {
		if obj.Lost[k] != v {
			t.Errorf("lost %s: %d, want %d (%v)", k, obj.Lost[k], v, obj.Lost)
		}
	}
	if _, err := ical.Parse(obj.Data); err != nil {
		t.Fatal(err)
	}
}

func TestGraphZone(t *testing.T) {
	for _, c := range [][2]string{
		{"W. Europe Standard Time", "Europe/Berlin"},
		{"Europe/Copenhagen", "Europe/Copenhagen"},
		{"UTC", ""},
		{"tzone://Microsoft/Utc", ""},
		{"Etc/GMT", ""},
	} {
		z, ok := graphZone(c[0])
		got := ""
		if z.loc != nil {
			got = z.loc.String()
		}
		if !ok || !z.exact || got != c[1] {
			t.Errorf("%q: %q %v", c[0], got, ok)
		}
	}
	for _, name := range []string{"", "tzone://Microsoft/Custom", "Customized Time Zone", "Local"} {
		if _, ok := graphZone(name); ok {
			t.Errorf("%q resolves", name)
		}
	}
}

func FuzzEventCalendar(f *testing.F) {
	for _, v := range eventCorpus {
		f.Add([]byte(v), 0)
	}
	f.Add([]byte(`{"id":"x","isAllDay":true,"start":{"dateTime":"9999-12-31T23:59:59","timeZone":"Line Islands Standard Time"},"recurrence":{"pattern":{"type":"daily","interval":-5},"range":{"type":"endDate","endDate":"0001-01-01"}}}`), 1)
	f.Add([]byte(`{"id":"\u0000","subject":"\r\n;,\\","start":{"dateTime":"0001-01-01T00:00:00","timeZone":"UTC"},"attendees":[{"emailAddress":{"name":"\"^\n","address":"a@b"}}],"cancelledOccurrences":["."]}`), 2)
	f.Fuzz(func(t *testing.T, data []byte, attachments int) {
		obj, err := eventFromJSON(data, attachments%1000)
		if err != nil {
			var ee *eventError
			if !errors.As(err, &ee) || ee.Reason == reasonInvalid {
				t.Fatalf("refused with %v", err)
			}
			return
		}
		cal, err := ical.Parse(obj.Data)
		if err != nil {
			t.Fatalf("an object that does not read: %v\n%s", err, obj.Data)
		}
		if err := ical.Validate(cal); err != nil {
			t.Fatalf("an object that is not valid: %v\n%s", err, obj.Data)
		}
		for _, c := range cal.ChildrenNamed("VEVENT") {
			if c.Prop("UID").Value != obj.UID {
				t.Fatalf("a second UID: %s", obj.Data)
			}
		}
	})
}
