// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func snapshot(t testing.TB, ts *testServer, acc Account) *Snapshot {
	t.Helper()
	snap, err := ts.srv.Snapshot(acc)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func eventChanges(t testing.TB, ts *testServer, acc Account, since string) Changes {
	t.Helper()
	ch, err := ts.srv.Storage().EventChanges(acc.Mailbox, since, 100)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// An event keeps its JMAP id through CalDAV and direct writes and a move, and the change log tells each write.
func TestDirectEventIDsAndChanges(t *testing.T) {
	ts := newTestServer(t, nil)
	start := snapshot(t, ts, accA) // makes the first calendar
	_, state := ts.srv.Storage().States(accA.Mailbox)
	if start.EventState != state || len(start.Calendars) != 1 || !start.Calendars[0].Default || !start.Calendars[0].Events {
		t.Fatalf("first snapshot %+v", start)
	}
	expect(t, ts.put(defCal+"one.ics", event("one", "20270105T090000Z", "20270105T100000Z", "SUMMARY:One")), http.StatusCreated)
	expect(t, ts.put(defCal+"task.ics", todo("task", "20270106T090000Z")), http.StatusCreated) // not an event

	snap := snapshot(t, ts, accA)
	if len(snap.Events) != 1 || snap.Events[0].UID != "one" || !validEventID(snap.Events[0].ID) {
		t.Fatalf("events %+v", snap.Events)
	}
	id := snap.Events[0].ID
	if ch := eventChanges(t, ts, accA, state); !slices.Equal(ch.Created, []string{id}) || len(ch.Updated)+len(ch.Destroyed) != 0 {
		t.Fatalf("changes after a CalDAV PUT: %+v", ch)
	}

	// A direct update keeps the id; a stale If-Match is refused.
	if _, err := ts.srv.UpdateEvent(accA, id, []byte(event("one", "20270105T090000Z", "20270105T110000Z", "SUMMARY:One, longer")), "", PutOptions{IfMatch: "nope"}); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale If-Match: %v", err)
	}
	e, err := ts.srv.UpdateEvent(accA, id, []byte(event("one", "20270105T090000Z", "20270105T110000Z", "SUMMARY:One, longer")), "", PutOptions{})
	if err != nil || e.ID != id || e.ETag == snap.Events[0].ETag {
		t.Fatalf("update: %+v, %v", e, err)
	}
	raw, err := ts.srv.ReadEvent(accA, &e)
	if err != nil || !strings.Contains(string(raw), "One, longer") {
		t.Fatalf("read back %q, %v", raw, err)
	}

	// A move to another calendar keeps the id, and is told as an update.
	other, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Work")})
	if err != nil || other.Default || other.DisplayName != "Work" || !other.Subscribed || !other.Visible || other.Availability != "all" {
		t.Fatalf("create calendar: %+v, %v", other, err)
	}
	_, before := ts.srv.Storage().States(accA.Mailbox)
	moved, err := ts.srv.UpdateEvent(accA, id, raw, other.ID, PutOptions{})
	if err != nil || moved.ID != id || moved.Calendar != other.ID {
		t.Fatalf("move: %+v, %v", moved, err)
	}
	if ch := eventChanges(t, ts, accA, before); !slices.Equal(ch.Updated, []string{id}) || len(ch.Created)+len(ch.Destroyed) != 0 {
		t.Fatalf("changes after a move: %+v", ch)
	}
	snap = snapshot(t, ts, accA)
	if len(snap.Events) != 1 || snap.Event(id) == nil || snap.Event(id).Calendar != other.ID {
		t.Fatalf("after the move %+v", snap.Events)
	}

	// A CalDAV PUT over it keeps the id too.
	path := "/dav/calendars/" + accA.Mailbox.ID + "/" + other.Name + "/" + snap.Event(id).Name
	expect(t, ts.put(path, event("one", "20270105T090000Z", "20270105T120000Z", "SUMMARY:One again")), http.StatusNoContent)
	if snap = snapshot(t, ts, accA); snap.Event(id) == nil {
		t.Fatalf("the id changed with a CalDAV PUT: %+v", snap.Events)
	}

	// Destroyed, it is told as destroyed; made and destroyed since a state, it is not told at all.
	_, before = ts.srv.Storage().States(accA.Mailbox)
	if err := ts.srv.DestroyEvent(accA, id, PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if ch := eventChanges(t, ts, accA, before); !slices.Equal(ch.Destroyed, []string{id}) {
		t.Fatalf("changes after a destroy: %+v", ch)
	}
	if ch := eventChanges(t, ts, accA, state); len(ch.Created)+len(ch.Updated)+len(ch.Destroyed) != 0 {
		t.Fatalf("an event made and destroyed since the state is told: %+v", ch)
	}
	if err := ts.srv.DestroyEvent(accA, id, PutOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("destroyed twice: %v", err)
	}

	// A state of another epoch, or no state, cannot be told.
	for _, bad := range []string{"", "x", "0000000000000000-0", strings.Split(state, "-")[0] + "-99999"} {
		if _, err := ts.srv.Storage().EventChanges(accA.Mailbox, bad, 10); !errors.Is(err, ErrStateUnknown) {
			t.Fatalf("state %q: %v", bad, err)
		}
	}
	// Another account's log is its own.
	if _, err := ts.srv.Storage().EventChanges(accB.Mailbox, state, 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatalf("another account's state: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// An object stored before M7.9 has no id in the index: its id is made from its calendar and name, and stays when
// it is replaced.
func TestDirectLegacyObjectID(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"old.ics", event("old", "20270105T090000Z", "20270105T100000Z")), http.StatusCreated)
	snap := snapshot(t, ts, accA)
	cal := snap.Calendars[0].ID
	idx, err := ts.srv.st.index(accA.Mailbox, cal, 100)
	if err != nil {
		t.Fatal(err)
	}
	idx.Objects["old.ics"].ID = "" // as an index written before M7.9
	if err := ts.srv.st.writeIndex(accA.Mailbox, cal, idx); err != nil {
		t.Fatal(err)
	}
	want := EventObjectID(cal, "old.ics", nil)
	if snap = snapshot(t, ts, accA); snap.Events[0].ID != want {
		t.Fatalf("legacy id %q, want %q", snap.Events[0].ID, want)
	}
	expect(t, ts.put(defCal+"old.ics", event("old", "20270105T090000Z", "20270105T110000Z")), http.StatusNoContent)
	if snap = snapshot(t, ts, accA); snap.Events[0].ID != want {
		t.Fatalf("the legacy id changed with a PUT: %q", snap.Events[0].ID)
	}
}

// A UID is one event's in the whole account; the PUT's own checks still apply.
func TestDirectCreateChecks(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxResourceSize = 4096 })
	cal := snapshot(t, ts, accA).Calendars[0].ID
	other, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Other")})
	if err != nil {
		t.Fatal(err)
	}
	e, err := ts.srv.CreateEvent(accA, cal, []byte(event("same", "20270105T090000Z", "20270105T100000Z")), PutOptions{})
	if err != nil || e.Calendar != cal || e.UID != "same" {
		t.Fatalf("create: %+v, %v", e, err)
	}
	var conflict *UIDConflict
	if _, err := ts.srv.CreateEvent(accA, other.ID, []byte(event("same", "20270106T090000Z", "20270106T100000Z")), PutOptions{}); !errors.As(err, &conflict) || conflict.Other != e.ID {
		t.Fatalf("a second event of the uid in another calendar: %v", err)
	}
	if _, err := ts.srv.CreateEvent(accA, cal, []byte(event("big", "20270105T090000Z", "20270105T100000Z", "DESCRIPTION:"+strings.Repeat("x", 5000))), PutOptions{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, err := ts.srv.CreateEvent(accA, cal, []byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n"), PutOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("not valid: %v", err)
	}
	if _, err := ts.srv.CreateEvent(accA, cal, []byte(todo("t", "20270106T090000Z")), PutOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a to-do: %v", err)
	}
	if _, err := ts.srv.CreateEvent(accA, "00000000-0000-4000-8000-000000000001", []byte(event("x", "20270105T090000Z", "20270105T100000Z")), PutOptions{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such calendar: %v", err)
	}
}

// Scheduling messages go out only when the JMAP client asks for them.
func TestDirectScheduling(t *testing.T) {
	ts := newTestServer(t, nil)
	cal := snapshot(t, ts, accA).Calendars[0].ID
	invite := func(uid string) []byte {
		return []byte(event(uid, "20270105T090000Z", "20270105T100000Z", "SUMMARY:Planning", "ORGANIZER;CN=A:mailto:a@example.com",
			"ATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com", "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:b@example.com"))
	}
	if _, err := ts.srv.CreateEvent(accA, cal, invite("quiet"), PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := len(snapshot(t, ts, accB).Events); n != 0 {
		t.Fatalf("b got %d events without sendSchedulingMessages", n)
	}
	e, err := ts.srv.CreateEvent(accA, cal, invite("sent"), PutOptions{Schedule: true})
	if err != nil {
		t.Fatal(err)
	}
	snapB := snapshot(t, ts, accB)
	if len(snapB.Events) != 1 || snapB.Events[0].UID != "sent" {
		t.Fatalf("b's events %+v", snapB.Events)
	}
	// Destroyed without messages, b keeps the event; with them, b's copy is cancelled.
	if err := ts.srv.DestroyEvent(accA, e.ID, PutOptions{Schedule: true}); err != nil {
		t.Fatal(err)
	}
	snapB = snapshot(t, ts, accB)
	if len(snapB.Events) == 1 {
		raw, err := ts.srv.ReadEvent(accB, &snapB.Events[0])
		if err != nil || !strings.Contains(string(raw), "STATUS:CANCELLED") {
			t.Fatalf("b's copy after the cancel: %q, %v", raw, err)
		}
	}
}

// Calendars are made, changed, made the default and destroyed, with their changes logged.
func TestDirectCalendars(t *testing.T) {
	ts := newTestServer(t, nil)
	// The first snapshot makes the first calendar, after the state it read; the second's state is after it.
	snapshot(t, ts, accA)
	snap := snapshot(t, ts, accA)
	first := snap.Calendars[0].ID
	state := snap.CalendarState
	alerts := json.RawMessage(`{"a1":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT15M"}}}`)
	c, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Team"), Color: ptr("#336699"), SortOrder: ptr(uint32(3)), TimeZoneID: ptr("Europe/Copenhagen"), AlertsTimed: &alerts})
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.srv.UpdateCalendar(accA, c.ID, CalendarProps{Visible: ptr(false), Availability: ptr("attending"), Description: ptr("Shared plans")}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []CalendarProps{{DisplayName: ptr("")}, {Color: ptr("red")}, {Availability: ptr("some")}, {TimeZoneID: ptr("Mars/Olympus")}, {SortOrder: ptr(uint32(1 << 31))}} {
		if err := ts.srv.UpdateCalendar(accA, c.ID, bad); !errors.Is(err, ErrBadProperty) {
			t.Fatalf("%+v: %v", bad, err)
		}
	}
	if err := ts.srv.SetDefaultCalendar(accA, c.ID); err != nil {
		t.Fatal(err)
	}
	snap = snapshot(t, ts, accA)
	got := snap.Calendar(c.ID)
	if got == nil || !got.Default || got.Visible || got.Availability != "attending" || got.TimeZoneID != "Europe/Copenhagen" || got.SortOrder != 3 ||
		got.Color != "#336699" || got.Description != "Shared plans" || string(got.AlertsTimed) != string(alerts) || snap.Calendar(first).Default {
		t.Fatalf("calendar %+v", got)
	}
	ch, err := ts.srv.Storage().CalendarChanges(accA.Mailbox, state, 10)
	if err != nil || !slices.Equal(ch.Created, []string{c.ID}) || !slices.Equal(ch.Updated, []string{first}) {
		t.Fatalf("calendar changes %+v, %v", ch, err)
	}

	// A calendar with events is destroyed only with its contents, and the next becomes the default.
	e, err := ts.srv.CreateEvent(accA, c.ID, []byte(event("in-team", "20270105T090000Z", "20270105T100000Z")), PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.srv.DestroyCalendar(accA, c.ID, false); !errors.Is(err, ErrCalendarHasEvents) {
		t.Fatalf("destroy with events: %v", err)
	}
	_, evState := ts.srv.Storage().States(accA.Mailbox)
	if err := ts.srv.DestroyCalendar(accA, c.ID, true); err != nil {
		t.Fatal(err)
	}
	if ch := eventChanges(t, ts, accA, evState); !slices.Equal(ch.Destroyed, []string{e.ID}) {
		t.Fatalf("event changes after the calendar went: %+v", ch)
	}
	snap = snapshot(t, ts, accA)
	if len(snap.Calendars) != 1 || !snap.Calendars[0].Default || len(snap.Events) != 0 {
		t.Fatalf("after the destroy %+v", snap)
	}
	if err := ts.srv.DestroyCalendar(accA, c.ID, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("destroyed twice: %v", err)
	}
}

// A CalDAV MKCALENDAR, PROPPATCH and DELETE are logged as calendar changes.
func TestCalDAVCalendarWritesLogged(t *testing.T) {
	ts := newTestServer(t, nil)
	snapshot(t, ts, accA) // the first calendar
	state := snapshot(t, ts, accA).CalendarState
	expect(t, ts.do("MKCALENDAR", home+"work/", ""), http.StatusCreated)
	expect(t, ts.do("PROPPATCH", home+"work/", `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:"><D:set><D:prop><D:displayname>Work</D:displayname></D:prop></D:set></D:propertyupdate>`), http.StatusMultiStatus)
	snap := snapshot(t, ts, accA)
	var work string
	for _, c := range snap.Calendars {
		if c.Name == "work" {
			work = c.ID
		}
	}
	ch, err := ts.srv.Storage().CalendarChanges(accA.Mailbox, state, 10)
	if err != nil || !slices.Equal(ch.Created, []string{work}) {
		t.Fatalf("after MKCALENDAR and PROPPATCH %+v, %v", ch, err)
	}
	mid := snap.CalendarState
	expect(t, ts.do(http.MethodDelete, home+"work/", ""), http.StatusNoContent)
	if ch, err = ts.srv.Storage().CalendarChanges(accA.Mailbox, mid, 10); err != nil || !slices.Equal(ch.Destroyed, []string{work}) {
		t.Fatalf("after DELETE %+v, %v", ch, err)
	}
}
