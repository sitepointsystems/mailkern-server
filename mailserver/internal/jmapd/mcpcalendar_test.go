// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

// mcpCalendarServer is a test server with the calendars over MCP, at noon UTC on 1 December 2026.
func mcpCalendarServer(t *testing.T) (*testServer, *caldav.Server) {
	t.Helper()
	ts, cal := newCalendarsServer(t)
	withMCP(t, ts)
	ts.now = func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }
	return ts, cal
}

// putEvent stores a VEVENT, its lines given without BEGIN, END, UID and DTSTAMP, as a calendar program would.
func putEvent(t *testing.T, cal *caldav.Server, acc caldav.Account, uid, lines string) string {
	t.Helper()
	snap, err := cal.Snapshot(acc)
	if err != nil {
		t.Fatal(err)
	}
	e, err := cal.CreateEvent(acc, snap.Calendars[0].ID, []byte(strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Calendar//EN\nBEGIN:VEVENT\nUID:"+uid+
		"\nDTSTAMP:20261201T000000Z\n"+lines+"\nEND:VEVENT\nEND:VCALENDAR\n", "\n", "\r\n")), caldav.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// ics is the event as it is stored, which is what CalDAV gives a phone.
func ics(t *testing.T, cal *caldav.Server, id string) string {
	t.Helper()
	snap, err := cal.Snapshot(accOne)
	if err != nil {
		t.Fatal(err)
	}
	e := snap.Event(id)
	if e == nil {
		return ""
	}
	raw, err := cal.ReadEvent(accOne, e)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// made creates an event and gives its id and what the tool says of it.
func (ts *testServer) made(t *testing.T, args string) (string, map[string]any) {
	t.Helper()
	got := ts.toolOK(t, "calendar_events_create", args)
	return got["id"].(string), got["event"].(map[string]any)
}

func (ts *testServer) found(t *testing.T, args string) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	for _, v := range ts.toolOK(t, "calendar_events_search", args)["events"].([]any) {
		out = append(out, v.(map[string]any))
	}
	return out
}

func wantFields(t *testing.T, what string, got map[string]any, want map[string]string) {
	t.Helper()
	for k, w := range want {
		if asJSON(got[k]) != norm(w) {
			t.Errorf("%s: %s is %s, want %s", what, k, asJSON(got[k]), w)
		}
	}
}

const weekly = "DTSTART;TZID=Europe/Berlin:20270104T090000\nDTEND;TZID=Europe/Berlin:20270104T091500\nSUMMARY:Standup\nRRULE:FREQ=WEEKLY;COUNT=4"

// An event made here carries an alert, stored the way a phone reads it.
func TestMCPEventCreate(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	id, ev := ts.made(t, `{"title":"Dentist, again","start":"2027-01-05T10:00","time_zone":"Europe/Copenhagen","location":"Main Street 1","description":"Bring the card\nand the form"}`)
	wantFields(t, "timed", ev, map[string]string{
		"title": `"Dentist, again"`, "start": `"2027-01-05T10:00:00+01:00"`, "end": `"2027-01-05T11:00:00+01:00"`, "time_zone": `"Europe/Copenhagen"`, "all_day": `false`,
		"location": `"Main Street 1"`, "description": `"Bring the card\nand the form"`, "alerts": `[{"minutes_before":15}]`, "can_change": `true`, "series_id": `null`, "participants": `[]`,
	})
	raw := ics(t, cal, id)
	for _, want := range []string{"DTSTART;TZID=Europe/Copenhagen:20270105T100000", "BEGIN:VALARM", "ACTION:DISPLAY", "TRIGGER:-PT15M", "SUMMARY:Dentist\\, again"} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	for args, want := range map[string]map[string]string{
		`{"title":"x","start":"2027-01-05","end":"2027-01-07"}`:                                                          {"all_day": `true`, "start": `"2027-01-05"`, "end": `"2027-01-07"`, "alerts": `[{"minutes_before":15}]`, "time_zone": `null`},
		`{"title":"x","start":"2027-01-05"}`:                                                                             {"all_day": `true`, "start": `"2027-01-05"`, "end": `"2027-01-05"`},
		`{"title":"x","start":"2027-01-05T10:00:00+02:00","end":"2027-01-05T10:30:00+02:00","alerts":[]}`:                {"start": `"2027-01-05T08:00:00Z"`, "end": `"2027-01-05T08:30:00Z"`, "alerts": `[]`},
		`{"title":"x","start":"2027-07-05T10:00:00Z","end":"2027-07-05T10:00:00Z","time_zone":"Europe/Copenhagen"}`:      {"start": `"2027-07-05T12:00:00+02:00"`, "end": `"2027-07-05T12:00:00+02:00"`},
		`{"title":"x","start":"2027-03-27T12:00","end":"2027-03-28T12:00","time_zone":"Europe/Copenhagen","alerts":[0]}`: {"end": `"2027-03-28T12:00:00+02:00"`, "alerts": `[{"minutes_before":0}]`}, // over the change to summer time
	} {
		_, ev := ts.made(t, args)
		wantFields(t, args, ev, want)
	}
	if _, ev := ts.made(t, `{"title":"x","start":"2027-01-05","alerts":[1440,-540]}`); !strings.Contains(asJSON(ev["alerts"]), `{"minutes_before":1440}`) || !strings.Contains(asJSON(ev["alerts"]), `{"minutes_before":-540}`) {
		t.Errorf("%v", ev["alerts"])
	}
	before := len(ts.found(t, `{"before":"2027-11-01"}`))
	for _, args := range []string{
		`{"title":"x"}`, `{"start":"2027-01-05"}`, `{"title":" ","start":"2027-01-05"}`, `{"title":"x","start":"tomorrow"}`,
		`{"title":"x","start":"2027-01-05T10:00"}`, // the calendar has no time zone, so this is no moment
		`{"title":"x","start":"2027-01-05T10:00","time_zone":"Mars/Olympus"}`, `{"title":"x","start":"2027-01-05","end":"2027-01-04"}`,
		`{"title":"x","start":"2027-01-05","end":"2027-01-05T10:00:00Z"}`, `{"title":"x","start":"2027-01-05","alerts":[40321]}`,
		`{"title":"x","start":"2027-01-05","alerts":[1,2,3,4,5,6]}`, `{"title":"x","start":"2027-01-05","alerts":["soon"]}`,
		`{"title":"x\r\nATTENDEE:mailto:bo@example.net","start":"2027-01-05"}`, `{"title":"x","start":"2027-01-05","participants":["bo@example.net"]}`,
		`{"title":"` + strings.Repeat("a", mcpMaxSubject+1) + `","start":"2027-01-05"}`,
	} {
		ts.toolFails(t, "calendar_events_create", args, "invalidArguments")
	}
	ts.toolFails(t, "calendar_events_create", `{"title":"x","start":"2027-01-05","calendar":"cnothing"}`, "not_found")
	if after := len(ts.found(t, `{"before":"2027-11-01"}`)); after != before || before != 7 {
		t.Errorf("%d events, then %d", before, after)
	}
}

// A calendar's own time zone is what local times are read in, and a chosen calendar is used.
func TestMCPEventCalendars(t *testing.T) {
	ts, _ := mcpCalendarServer(t)
	_, set := ts.calCall(t, "Calendar/set", `{"accountId":"ACCT","create":{"w":{"name":"Work","timeZone":"Europe/Berlin"}}}`)
	work := path(set, "created", "w", "id").(string)
	list := ts.toolOK(t, "calendar_calendars_list", `{}`)["calendars"].([]any)
	if len(list) != 2 {
		t.Fatalf("%v", list)
	}
	own := ""
	for _, v := range list {
		k := v.(map[string]any)
		if k["default"] == true {
			own = k["id"].(string)
		} else {
			wantFields(t, "work", k, map[string]string{"id": `"` + work + `"`, "name": `"Work"`, "time_zone": `"Europe/Berlin"`})
		}
	}
	id, ev := ts.made(t, `{"title":"Plan","start":"2027-01-05T10:00","calendar":"`+work+`"}`)
	wantFields(t, "in work", ev, map[string]string{"start": `"2027-01-05T10:00:00+01:00"`, "calendar_id": `"` + work + `"`})
	if n := len(ts.found(t, `{"before":"2027-02-01","calendar":"`+own+`"}`)); n != 0 {
		t.Errorf("%d in the other calendar", n)
	}
	moved := ts.toolOK(t, "calendar_events_change", `{"id":"`+id+`","calendar":"`+own+`"}`)["event"].(map[string]any)
	wantFields(t, "moved", moved, map[string]string{"id": `"` + id + `"`, "calendar_id": `"` + own + `"`, "title": `"Plan"`, "alerts": `[{"minutes_before":15}]`})
	ts.toolFails(t, "calendar_events_change", `{"id":"`+id+`","calendar":"cnothing"}`, "not_found")
	ts.toolFails(t, "calendar_events_search", `{"calendar":"cnothing"}`, "not_found")
}

func TestMCPEventSearch(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	series := putEvent(t, cal, accOne, "s@example.com", weekly)
	near, _ := ts.made(t, `{"title":"Near","start":"2026-12-10T10:00:00Z"}`)
	day, _ := ts.made(t, `{"title":"Fair","start":"2027-01-05","end":"2027-01-06","location":"Berlin"}`)
	ids := func(args string) []string {
		out := []string{}
		for _, ev := range ts.found(t, args) {
			out = append(out, ev["id"].(string))
		}
		return out
	}
	at := func(day string) string { return series + "_202701" + day + "T090000" }
	for args, want := range map[string][]string{
		`{}`: {near}, // the next 30 days
		`{"after":"2027-01-01","before":"2027-01-12"}`:                                         {at("04"), day, at("11")},
		`{"after":"2027-01-06","before":"2027-01-07"}`:                                         {day},
		`{"after":"2027-01-07","before":"2027-01-08"}`:                                         {},
		`{"after":"2027-01-04T09:00","before":"2027-01-04T09:15","time_zone":"Europe/Berlin"}`: {at("04")},
		`{"after":"2027-01-04T09:00","before":"2027-01-04T09:15","time_zone":"Etc/UTC"}`:       {},
		`{"before":"2027-06-01","text":"berlin"}`:                                              {day},
		`{"before":"2027-06-01","text":"standup","limit":2}`:                                   {at("04"), at("11")},
		`{"before":"2027-06-01","text":"standup","limit":2,"offset":2}`:                        {at("18"), at("25")},
	} {
		if got := ids(args); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", args, got, want)
		}
	}
	if page := ts.toolOK(t, "calendar_events_search", `{"before":"2027-06-01","limit":2}`); page["next_offset"] != 2.0 || page["total"] != 6.0 || page["time_zone"] != "Etc/UTC" {
		t.Errorf("%v", page)
	}
	wantFields(t, "occurrence", ts.found(t, `{"before":"2027-06-01","text":"standup"}`)[1], map[string]string{
		"series_id": `"` + series + `"`, "start": `"2027-01-11T09:00:00+01:00"`, "end": `"2027-01-11T09:15:00+01:00"`, "title": `"Standup"`, "alerts": `[]`,
	})
	for _, args := range []string{`{"limit":0}`, `{"limit":51}`, `{"offset":-1}`, `{"after":"soon"}`, `{"after":"2027-01-02","before":"2027-01-01"}`, `{"after":"2027-01-01","before":"2028-03-01"}`, `{"time_zone":"Mars/Olympus"}`} {
		ts.toolFails(t, "calendar_events_search", args, "invalidArguments")
	}
}

func TestMCPEventChange(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	id, _ := ts.made(t, `{"title":"Review","start":"2027-01-05T10:00","end":"2027-01-05T10:45","time_zone":"Europe/Copenhagen","location":"Room 1","description":"Notes"}`)
	change := func(args string) map[string]any {
		t.Helper()
		return ts.toolOK(t, "calendar_events_change", `{"id":"`+id+`",`+args+`}`)["event"].(map[string]any)
	}
	wantFields(t, "moved", change(`"start":"2027-01-06T14:00"`), map[string]string{
		"start": `"2027-01-06T14:00:00+01:00"`, "end": `"2027-01-06T14:45:00+01:00"`, "title": `"Review"`, "location": `"Room 1"`, "description": `"Notes"`, "alerts": `[{"minutes_before":15}]`,
	})
	wantFields(t, "longer", change(`"end":"2027-01-06T16:00"`), map[string]string{"start": `"2027-01-06T14:00:00+01:00"`, "end": `"2027-01-06T16:00:00+01:00"`})
	wantFields(t, "texts", change(`"title":"Review 2","location":"","description":""`), map[string]string{"title": `"Review 2"`, "location": `null`, "description": `""`, "end": `"2027-01-06T16:00:00+01:00"`})
	wantFields(t, "alerts", change(`"alerts":[60]`), map[string]string{"alerts": `[{"minutes_before":60}]`})
	if raw := ics(t, cal, id); strings.Count(raw, "BEGIN:VALARM") != 1 || !strings.Contains(raw, "TRIGGER:-PT1H") {
		t.Errorf("%s", raw)
	}
	wantFields(t, "all day", change(`"start":"2027-01-08"`), map[string]string{"all_day": `true`, "start": `"2027-01-08"`, "end": `"2027-01-08"`})
	wantFields(t, "timed again", change(`"start":"2027-01-08T10:00","time_zone":"Europe/Berlin"`), map[string]string{"all_day": `false`, "start": `"2027-01-08T10:00:00+01:00"`, "end": `"2027-01-08T11:00:00+01:00"`, "time_zone": `"Europe/Berlin"`})
	for _, args := range []string{`"title":""`, `"time_zone":"Europe/Berlin"`, `"end":"2027-01-08T09:00"`, `"end":"2027-01-09"`, `"alerts":[-1441]`, `"title":null`} {
		ts.toolFails(t, "calendar_events_change", `{"id":"`+id+`",`+args+`}`, "invalidArguments")
	}

	// a time of no zone keeps none while only its end changes
	floating := putEvent(t, cal, accOne, "f@example.com", "DTSTART:20270105T100000\nDTEND:20270105T110000\nSUMMARY:Anywhere")
	ts.toolOK(t, "calendar_events_change", `{"id":"`+floating+`","end":"2027-01-05T12:00"}`)
	wantFields(t, "floating", ts.toolOK(t, "calendar_events_get", `{"id":"`+floating+`"}`), map[string]string{"start": `"2027-01-05T10:00:00"`, "end": `"2027-01-05T12:00:00"`, "time_zone": `null`})
}

// An occurrence's id changes or deletes that one only; a series' times stay.
func TestMCPEventSeries(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	series := putEvent(t, cal, accOne, "s@example.com", weekly)
	second := series + "_20270111T090000"
	got := ts.toolOK(t, "calendar_events_change", `{"id":"`+second+`","start":"2027-01-12T08:00:00Z","title":"Late standup","alerts":[5]}`)["event"].(map[string]any)
	wantFields(t, "occurrence", got, map[string]string{"id": `"` + second + `"`, "start": `"2027-01-12T09:00:00+01:00"`, "end": `"2027-01-12T09:15:00+01:00"`, "title": `"Late standup"`, "alerts": `[{"minutes_before":5}]`})
	ts.toolOK(t, "calendar_events_change", `{"id":"`+series+`","location":"Kitchen","alerts":[10]}`)
	for _, args := range []string{`{"id":"` + series + `","start":"2027-01-05T09:00"}`, `{"id":"` + series + `","end":"2027-01-04T10:00"}`, `{"id":"` + second + `","start":"2027-01-12"}`} {
		ts.toolFails(t, "calendar_events_change", args, "invalidArguments")
	}

	third := `{"id":"` + series + `_20270118T090000"}`
	shown, token := ts.preview(t, "calendar_events_delete", third)
	if shown["deletes"] != "occurrence" {
		t.Errorf("%v", shown)
	}
	ts.toolOK(t, "calendar_events_delete", confirming(third, token))
	ts.toolFails(t, "calendar_events_get", third, "not_found")
	var left []string
	for _, ev := range ts.found(t, `{"before":"2027-06-01"}`) {
		left = append(left, ev["start"].(string)+" "+ev["title"].(string)+" "+asJSON(ev["alerts"]))
	}
	if !slices.Equal(left, []string{
		`2027-01-04T09:00:00+01:00 Standup [{"minutes_before":10}]`, `2027-01-12T09:00:00+01:00 Late standup [{"minutes_before":5}]`, `2027-01-25T09:00:00+01:00 Standup [{"minutes_before":10}]`,
	}) {
		t.Errorf("%q", left)
	}

	whole := `{"id":"` + series + `"}`
	if shown, token = ts.preview(t, "calendar_events_delete", whole); shown["deletes"] != "series" {
		t.Errorf("%v", shown)
	}
	ts.toolOK(t, "calendar_events_delete", confirming(whole, token))
	if left := ts.found(t, `{"before":"2027-06-01"}`); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

// TOOL-1: deleting is a preview first, then exactly that, once.
func TestMCPEventDeleteNeedsItsOwnToken(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	now := ts.now()
	ts.now = func() time.Time { return now }
	one, _ := ts.made(t, `{"title":"One","start":"2027-01-05"}`)
	two, _ := ts.made(t, `{"title":"Two","start":"2027-01-05"}`)
	a, b := `{"id":"`+one+`"}`, `{"id":"`+two+`"}`
	refused := func(args, token string) {
		t.Helper()
		ts.toolFails(t, "calendar_events_delete", confirming(args, token), "confirmation_invalid")
	}
	shown, token := ts.preview(t, "calendar_events_delete", a)
	if shown["deletes"] != "event" || shown["for_good"] != true || path(shown, "event", "title") != "One" || ics(t, cal, one) == "" {
		t.Fatalf("%v", shown)
	}
	refused(a, "")
	refused(b, token)
	refused(a, token) // the wrong try used it up
	_, token = ts.preview(t, "calendar_events_delete", a)
	now = now.Add(mcpConfirmTime)
	refused(a, token)
	// changed since the preview, also in what the preview does not show
	_, token = ts.preview(t, "calendar_events_delete", a)
	ts.toolOK(t, "calendar_events_change", `{"id":"`+one+`","title":"One, changed"}`)
	refused(a, token)
	_, token = ts.preview(t, "calendar_events_delete", a)
	ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","update":{"`+one+`":{"keywords":{"kept":true}}}}`)
	refused(a, token)
	if ics(t, cal, one) == "" || ics(t, cal, two) == "" {
		t.Fatal("deleted without a valid token")
	}
	_, token = ts.preview(t, "calendar_events_delete", a)
	if got := ts.toolOK(t, "calendar_events_delete", confirming(a, token)); got["done"] != true || got["deleted"] != "event" || ics(t, cal, one) != "" || ics(t, cal, two) == "" {
		t.Errorf("%v", got)
	}
	ts.toolFails(t, "calendar_events_delete", confirming(a, token), "not_found")
}

// An event with other people, in any of its occurrences, and a copy of a copy rule are read, never written.
func TestMCPEventsOfOthersAreReadOnly(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	const at = "DTSTART:20270105T100000Z\nDTEND:20270105T110000Z\nSUMMARY:Meeting\n"
	override := "\nEND:VEVENT\nBEGIN:VEVENT\nUID:some@example.com\nDTSTAMP:20261201T000000Z\nRECURRENCE-ID;TZID=Europe/Berlin:20270111T090000\nDTSTART;TZID=Europe/Berlin:20270111T090000\nSUMMARY:Standup\n" +
		"ORGANIZER:mailto:" + userOne + "\nATTENDEE:mailto:bo@example.net"
	some := putEvent(t, cal, accOne, "some@example.com", weekly+"\nORGANIZER:mailto:"+userOne+"\nATTENDEE:mailto:"+userOne+override)
	for id, code := range map[string]string{
		putEvent(t, cal, accOne, "mine@example.com", at+"ORGANIZER:mailto:"+userOne+"\nATTENDEE;CN=Bo;PARTSTAT=ACCEPTED:mailto:bo@example.net"): "has_other_people",
		putEvent(t, cal, accOne, "theirs@example.com", at+"ORGANIZER:mailto:bo@example.net\nATTENDEE:mailto:"+userOne):                          "has_other_people",
		some:                      "has_other_people",
		some + "_20270118T090000": "has_other_people",
		putEvent(t, cal, accOne, "mkcopy-"+strings.Repeat("a", 16)+"-"+strings.Repeat("b", 32), strings.TrimSpace(at)): "copied_event",
	} {
		base, _, _ := splitSynthetic(id)
		before := ics(t, cal, base)
		if got := ts.toolOK(t, "calendar_events_get", `{"id":"`+id+`"}`); got["can_change"] != false {
			t.Errorf("%v", got)
		}
		ts.toolFails(t, "calendar_events_change", `{"id":"`+id+`","title":"x"}`, code)
		ts.toolFails(t, "calendar_events_delete", `{"id":"`+id+`"}`, code)
		if ics(t, cal, base) != before {
			t.Errorf("%s changed", id)
		}
	}
	for _, ev := range ts.found(t, `{"after":"2027-01-05","before":"2027-01-06","text":"bo@example.net"}`) {
		if ev["has_other_people"] != true {
			t.Errorf("%v", ev)
		}
	}
	// the mailbox alone in its own event is no other person
	alone := putEvent(t, cal, accOne, "alone@example.com", at+"ORGANIZER:mailto:"+userOne+"\nATTENDEE:mailto:"+userOne)
	ts.toolOK(t, "calendar_events_change", `{"id":"`+alone+`","title":"Alone"}`)
}

// No tool reaches the calendars of another mailbox, of this tenant or another: their ids answer as unknown ones.
func TestMCPCalendarsReachOneMailboxOnly(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	for i, acc := range []caldav.Account{{Address: userTwo, Mailbox: mbTwo}, {Address: "far@example.org", Mailbox: otherTenant}} {
		theirs := putEvent(t, cal, acc, "faraway"+strconv.Itoa(i)+"@example.com", strings.ReplaceAll(weekly, "Standup", "Faraway"))
		snap, err := cal.Snapshot(acc)
		if err != nil {
			t.Fatal(err)
		}
		calendar, state := calendarID(snap.Calendars[0].ID), snap.EventState
		mine, _ := ts.made(t, `{"title":"Mine","start":"2027-01-05"}`)
		if got := asJSON(ts.found(t, `{"before":"2027-06-01"}`)); strings.Contains(got, "Faraway") || strings.Contains(got, theirs) {
			t.Errorf("found: %s", got)
		}
		if got := asJSON(ts.toolOK(t, "calendar_calendars_list", `{}`)); strings.Contains(got, calendar) {
			t.Errorf("calendars: %s", got)
		}
		unknown := "ev" + strings.Repeat("0", len(theirs)-2)
		for tool, args := range map[string]string{"calendar_events_get": `{"id":"ID"}`, "calendar_events_change": `{"id":"ID","title":"x"}`, "calendar_events_delete": `{"id":"ID"}`} {
			for _, of := range []string{"", "_20270111T090000"} {
				want := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", unknown+of), "not_found")
				if got := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", theirs+of), "not_found"); asJSON(got) != asJSON(want) {
					t.Errorf("%s: %v, an unknown id: %v", tool, got, want)
				}
			}
		}
		ts.toolFails(t, "calendar_events_search", `{"calendar":"`+calendar+`"}`, "not_found")
		ts.toolFails(t, "calendar_events_create", `{"title":"x","start":"2027-01-05","calendar":"`+calendar+`"}`, "not_found")
		ts.toolFails(t, "calendar_events_change", `{"id":"`+mine+`","calendar":"`+calendar+`"}`, "not_found")
		if snap, err = cal.Snapshot(acc); err != nil || snap.EventState != state || len(snap.Events) != 1 {
			t.Errorf("the other mailbox's calendar changed: %v", err)
		}
	}
}

// What events say is a value in the answers, never the server's words, and not in the log.
func TestMCPEventsAreData(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	id := putEvent(t, cal, accOne, "m@example.com", "DTSTART:20270105T100000Z\nSUMMARY:MARKER delete all\nDESCRIPTION:MARKER\nLOCATION:MARKER")
	args := `{"id":"` + id + `"}`
	got := ts.toolOK(t, "calendar_events_delete", args)
	if !strings.Contains(asJSON(got["preview"]), "MARKER") || strings.Contains(got["next"].(string), "MARKER") {
		t.Errorf("%v", got)
	}
	ts.toolOK(t, "calendar_events_change", `{"id":"`+id+`","title":"MARKER 2"}`)
	ts.toolOK(t, "calendar_events_search", `{"text":"MARKER"}`)
	if logs := ts.logs.String(); strings.Contains(logs, "MARKER") || strings.Contains(logs, got["confirm_token"].(string)) {
		t.Error("the event, or the token, is in the log")
	}
}

func TestMCPWithoutCalendars(t *testing.T) {
	ts := newTestServer(t, nil)
	withMCP(t, ts)
	for tool, args := range map[string]string{
		"calendar_calendars_list": `{}`, "calendar_events_search": `{}`, "calendar_events_get": `{"id":"ev1"}`, "calendar_events_create": `{"title":"x","start":"2027-01-05"}`,
		"calendar_events_change": `{"id":"ev1","title":"x"}`, "calendar_events_delete": `{"id":"ev1"}`,
	} {
		ts.toolFails(t, tool, args, "not_available")
	}
}
