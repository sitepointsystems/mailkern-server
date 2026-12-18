// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

const ruleID = "0f0f0f0f-0f0f-4f0f-8f0f-0f0f0f0f0f0f"

// copyServer is a test server whose clock is 2027-01-01, with the account's first calendar (A) and a second (B).
func copyServer(t *testing.T) (*testServer, *fakeMailer, string, string) {
	t.Helper()
	ts, m := newMailServer(t)
	ts.srv.now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	a := snapshot(t, ts, accA).Calendars[0].ID
	b, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Other")})
	if err != nil {
		t.Fatal(err)
	}
	return ts, m, a, b.ID
}

func runRule(t *testing.T, ts *testServer, r CopyRule) CopyReport {
	t.Helper()
	rep, err := ts.srv.SyncCopyRule(accA, r)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func create(t *testing.T, ts *testServer, cal, data string) EventEntry {
	t.Helper()
	e, err := ts.srv.CreateEvent(accA, cal, []byte(data), PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// eventsIn is the events of a calendar, read and parsed.
func eventsIn(t *testing.T, ts *testServer, cal string) []*ical.Component {
	t.Helper()
	snap := snapshot(t, ts, accA)
	var out []*ical.Component
	for i := range snap.Events {
		e := &snap.Events[i]
		if e.Calendar != cal {
			continue
		}
		data, err := ts.srv.ReadEvent(accA, e)
		if err != nil {
			t.Fatal(err)
		}
		obj, err := ical.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, obj)
	}
	return out
}

func onlyEvent(t *testing.T, ts *testServer, cal string) *ical.Component {
	t.Helper()
	evs := eventsIn(t, ts, cal)
	if len(evs) != 1 {
		t.Fatalf("%d events in the calendar, want 1", len(evs))
	}
	return evs[0]
}

func encoded(t *testing.T, c *ical.Component) string {
	t.Helper()
	data, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func uidOf(c *ical.Component) string { return c.ChildrenNamed("VEVENT")[0].Prop("UID").Value }

func entryIn(t *testing.T, ts *testServer, cal string) EventEntry {
	t.Helper()
	snap := snapshot(t, ts, accA)
	for _, e := range snap.Events {
		if e.Calendar == cal {
			return e
		}
	}
	t.Fatal("no event in the calendar")
	return EventEntry{}
}

func wantReport(t *testing.T, got, want CopyReport) {
	t.Helper()
	if got != want {
		t.Fatalf("report %+v, want %+v", got, want)
	}
}

// A rule A to B, busy only: an event of A shows in B as "Busy" under another UID; an edit moves the copy, a delete
// removes it; an edit or removal of the copy is put back; B does not feed A; a second run changes nothing.
func TestCopyRuleBusyOneWay(t *testing.T) {
	ts, mailer, a, b := copyServer(t)
	r := CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB}
	orig := create(t, ts, a, event("lunch", "20270105T110000Z", "20270105T120000Z",
		"SUMMARY:Lunch with a client", "LOCATION:Somewhere", "DESCRIPTION:Notes", "ORGANIZER:mailto:a@example.com",
		"ATTENDEE:mailto:b@example.com", "ATTENDEE:mailto:someone@example.org",
		"BEGIN:VALARM", "ACTION:DISPLAY", "DESCRIPTION:Soon", "TRIGGER:-PT10M", "END:VALARM"))
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 1})

	cp := onlyEvent(t, ts, b)
	text := encoded(t, cp)
	mustContain(t, text, "SUMMARY:Busy", "DTSTART:20270105T110000Z", "DTEND:20270105T120000Z", "TRANSP:OPAQUE")
	mustNotContain(t, text, "Lunch", "Somewhere", "Notes", "ATTENDEE", "ORGANIZER", "VALARM", "lunch")
	if uid := uidOf(cp); uid == "lunch" || !IsCopyUID(uid) {
		t.Fatalf("copy UID %q", uid)
	}
	if len(mailer.got) != 0 || len(snapshot(t, ts, accB).Events) != 0 {
		t.Fatal("a copy sent something")
	}
	origin, ok, err := ts.srv.CopyOf(accA, uidOf(cp))
	if err != nil || !ok || origin.Event != orig.ID || origin.Calendar != a || origin.Rule != ruleID {
		t.Fatalf("CopyOf %+v %v %v", origin, ok, err)
	}

	// a second run changes nothing, not even the calendar's CTag
	idx, _ := ts.st.index(accA.Mailbox, b, 100)
	seq := idx.Seq
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 1})
	if idx, _ := ts.st.index(accA.Mailbox, b, 100); idx.Seq != seq {
		t.Fatal("a second run wrote the calendar")
	}

	// an edit of the original moves the copy
	if _, err := ts.srv.UpdateEvent(accA, orig.ID, []byte(event("lunch", "20270105T130000Z", "20270105T140000Z", "SUMMARY:Lunch")), "", PutOptions{}); err != nil {
		t.Fatal(err)
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Updated: 1})
	mustContain(t, encoded(t, onlyEvent(t, ts, b)), "DTSTART:20270105T130000Z")

	// an edit of the copy is put back
	c := entryIn(t, ts, b)
	if _, err := ts.srv.UpdateEvent(accA, c.ID, []byte(event(c.UID, "20270105T150000Z", "20270105T160000Z", "SUMMARY:Mine now")), "", PutOptions{}); err != nil {
		t.Fatal(err)
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Updated: 1})
	text = encoded(t, onlyEvent(t, ts, b))
	mustContain(t, text, "DTSTART:20270105T130000Z", "SUMMARY:Busy")
	if entryIn(t, ts, b).ID != c.ID {
		t.Fatal("the copy put back has another id")
	}

	// a copy removed by hand comes back
	if err := ts.srv.DestroyEvent(accA, c.ID, PutOptions{}); err != nil {
		t.Fatal(err)
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 1})

	// B does not feed A
	create(t, ts, b, event("only-b", "20270106T090000Z", "20270106T100000Z", "SUMMARY:B's own"))
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 1})
	if n := len(eventsIn(t, ts, a)); n != 1 {
		t.Fatalf("%d events in A, want 1", n)
	}

	// a delete of the original removes its copy, and the B event stays
	if err := ts.srv.DestroyEvent(accA, orig.ID, PutOptions{}); err != nil {
		t.Fatal(err)
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Removed: 1})
	if uid := uidOf(onlyEvent(t, ts, b)); uid != "only-b" {
		t.Fatalf("B holds %q", uid)
	}
	if len(mailer.got) != 0 {
		t.Fatal("something was sent")
	}
}

// A rule both ways copies each calendar's events into the other, never a copy, so a second and third run change
// nothing.
func TestCopyRuleBothWays(t *testing.T) {
	ts, _, a, b := copyServer(t)
	r := CopyRule{ID: ruleID, A: a, B: b, Direction: CopyBoth}
	create(t, ts, a, event("in-a", "20270105T090000Z", "20270105T100000Z"))
	create(t, ts, b, event("in-b", "20270106T090000Z", "20270106T100000Z"))
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 2})
	for _, cal := range []string{a, b} {
		evs := eventsIn(t, ts, cal)
		copies := 0
		for _, e := range evs {
			if IsCopyUID(uidOf(e)) {
				copies++
			}
		}
		if len(evs) != 2 || copies != 1 {
			t.Fatalf("%d events, %d copies; want 2 and 1", len(evs), copies)
		}
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 2})
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 2})

	// a second rule from B to a third calendar takes B's own event, not the copy of A's
	c, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Third")})
	if err != nil {
		t.Fatal(err)
	}
	r2 := CopyRule{ID: "1e1e1e1e-1e1e-4e1e-8e1e-1e1e1e1e1e1e", A: b, B: c.ID, Direction: CopyAToB}
	wantReport(t, runRule(t, ts, r2), CopyReport{Created: 1})
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 2})
}

// A weekly series with one moved instance and one declined is one series in the copy: the moved instance an
// override, the declined one an EXDATE.
func TestCopyRuleSeries(t *testing.T) {
	ts, _, a, b := copyServer(t)
	series := crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\n" +
		"BEGIN:VEVENT\nUID:weekly\nDTSTAMP:20261201T000000Z\nDTSTART;TZID=Europe/Copenhagen:20270104T090000\nDTEND;TZID=Europe/Copenhagen:20270104T100000\n" +
		"RRULE:FREQ=WEEKLY;COUNT=10\nSUMMARY:Weekly\nORGANIZER:mailto:boss@example.org\nATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:weekly\nDTSTAMP:20261201T000000Z\nRECURRENCE-ID;TZID=Europe/Copenhagen:20270111T090000\nDTSTART;TZID=Europe/Copenhagen:20270112T140000\nDTEND;TZID=Europe/Copenhagen:20270112T150000\n" +
		"SUMMARY:Weekly, moved\nORGANIZER:mailto:boss@example.org\nATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com\nEND:VEVENT\n" +
		"BEGIN:VEVENT\nUID:weekly\nDTSTAMP:20261201T000000Z\nRECURRENCE-ID;TZID=Europe/Copenhagen:20270118T090000\nDTSTART;TZID=Europe/Copenhagen:20270118T090000\nDTEND;TZID=Europe/Copenhagen:20270118T100000\n" +
		"SUMMARY:Weekly\nORGANIZER:mailto:boss@example.org\nATTENDEE;PARTSTAT=DECLINED:mailto:a@example.com\nEND:VEVENT\n" +
		"END:VCALENDAR\n")
	create(t, ts, a, series)
	r := CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB}
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 1})
	cp := onlyEvent(t, ts, b)
	evs := cp.ChildrenNamed("VEVENT")
	if len(evs) != 2 || evs[0].Prop("RRULE") == nil || evs[1].Prop("RECURRENCE-ID") == nil {
		t.Fatalf("the copy is not one series with one override:\n%s", encoded(t, cp))
	}
	mustContain(t, encoded(t, cp), "RRULE:FREQ=WEEKLY;COUNT=10", "EXDATE;TZID=Europe/Copenhagen:20270118T090000",
		"RECURRENCE-ID;TZID=Europe/Copenhagen:20270111T090000", "DTSTART;TZID=Europe/Copenhagen:20270112T140000")
	mustNotContain(t, encoded(t, cp), "Weekly", "ATTENDEE", "ORGANIZER")
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 1})
}

// Which events take time: not cancelled, not free, not declined; all-day ones only when marked busy and the rule
// takes them; and only in the window.
func TestCopyRuleWhichEvents(t *testing.T) {
	ts, _, a, b := copyServer(t)
	create(t, ts, a, event("timed", "20270105T090000Z", "20270105T100000Z"))
	create(t, ts, a, event("tentative", "20270105T110000Z", "20270105T120000Z", "STATUS:TENTATIVE"))
	create(t, ts, a, event("cancelled", "20270105T090000Z", "20270105T100000Z", "STATUS:CANCELLED"))
	create(t, ts, a, event("free", "20270105T090000Z", "20270105T100000Z", "TRANSP:TRANSPARENT"))
	create(t, ts, a, event("declined", "20270105T090000Z", "20270105T100000Z", "ORGANIZER:mailto:boss@example.org", "ATTENDEE;PARTSTAT=DECLINED:mailto:a@example.com"))
	allDayEvent := func(uid string, extra ...string) string {
		return crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nBEGIN:VEVENT\nUID:" + uid +
			"\nDTSTAMP:20261201T000000Z\nDTSTART;VALUE=DATE:20270107\nDTEND;VALUE=DATE:20270108\n" + strings.Join(extra, "\n") + "\nEND:VEVENT\nEND:VCALENDAR\n")
	}
	create(t, ts, a, allDayEvent("allday-busy", "TRANSP:OPAQUE"))
	create(t, ts, a, allDayEvent("allday-unmarked", "SUMMARY:Holiday"))
	create(t, ts, a, event("past", "20261201T090000Z", "20261201T100000Z"))
	create(t, ts, a, event("far", "20290105T090000Z", "20290105T100000Z"))

	r := CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB}
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 3})
	var days, timed int
	for _, e := range eventsIn(t, ts, b) {
		if allDay(e.ChildrenNamed("VEVENT")[0]) {
			days++
		} else {
			timed++
		}
	}
	if days != 1 || timed != 2 {
		t.Fatalf("%d all-day and %d timed copies, want 1 and 2", days, timed)
	}

	// leaving all-day events out removes the copy of the busy one
	r.SkipAllDay = true
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 2, Removed: 1})

	// an event that stops taking time loses its copy
	e := entryOfUID(t, ts, "timed")
	if _, err := ts.srv.UpdateEvent(accA, e.ID, []byte(event("timed", "20270105T090000Z", "20270105T100000Z", "TRANSP:TRANSPARENT")), "", PutOptions{}); err != nil {
		t.Fatal(err)
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Unchanged: 1, Removed: 1})
}

func entryOfUID(t *testing.T, ts *testServer, uid string) EventEntry {
	t.Helper()
	for _, e := range snapshot(t, ts, accA).Events {
		if e.UID == uid {
			return e
		}
	}
	t.Fatalf("no event %q", uid)
	return EventEntry{}
}

// A whole-event copy shows the title, place, description and video link, never the attendees; a private event is
// copied busy only. Changing the rule's detail writes the copies again.
func TestCopyRuleWholeEvent(t *testing.T) {
	ts, _, a, b := copyServer(t)
	create(t, ts, a, event("meet", "20270105T090000Z", "20270105T100000Z", "SUMMARY:Planning", "LOCATION:Online",
		"DESCRIPTION:Agenda", "CONFERENCE;VALUE=URI:https://meet.example.com/abc", "ORGANIZER:mailto:a@example.com",
		"ATTENDEE:mailto:someone@example.org"))
	create(t, ts, a, event("secret", "20270106T090000Z", "20270106T100000Z", "SUMMARY:Doctor", "CLASS:PRIVATE"))
	r := CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB, Detail: CopyWhole}
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 2})
	var all string
	for _, e := range eventsIn(t, ts, b) {
		all += encoded(t, e)
	}
	mustContain(t, all, "SUMMARY:Planning", "LOCATION:Online", "DESCRIPTION:Agenda", "https://meet.example.com/abc", "SUMMARY:Busy")
	mustNotContain(t, all, "Doctor", "ATTENDEE", "ORGANIZER", "CLASS")

	r.Detail = CopyBusy
	wantReport(t, runRule(t, ts, r), CopyReport{Updated: 1, Unchanged: 1})
	mustNotContain(t, encoded(t, eventsIn(t, ts, b)[0])+encoded(t, eventsIn(t, ts, b)[1]), "Planning", "meet.example.com")
}

// A copy moved by hand to another calendar is taken back to the rule's.
func TestCopyRuleMovedCopy(t *testing.T) {
	ts, _, a, b := copyServer(t)
	c, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Third")})
	if err != nil {
		t.Fatal(err)
	}
	create(t, ts, a, event("one", "20270105T090000Z", "20270105T100000Z"))
	r := CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB}
	runRule(t, ts, r)
	cp := entryIn(t, ts, b)
	if _, err := ts.srv.moveEvent(accA, cp.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	wantReport(t, runRule(t, ts, r), CopyReport{Created: 1})
	if len(eventsIn(t, ts, c.ID)) != 0 || len(eventsIn(t, ts, b)) != 1 {
		t.Fatal("the moved copy was not taken back")
	}
}

// A rule that is not one is refused.
func TestCopyRuleRefused(t *testing.T) {
	ts, _, a, b := copyServer(t)
	for _, r := range []CopyRule{
		{ID: "x", A: a, B: b, Direction: CopyAToB},
		{ID: ruleID, A: a, B: a, Direction: CopyAToB},
		{ID: ruleID, A: a, B: b, Direction: "sideways"},
		{ID: ruleID, A: a, B: b, Direction: CopyAToB, Detail: "some"},
		{ID: ruleID, A: a, B: b, Direction: CopyAToB, From: 10, To: 5},
	} {
		if _, err := ts.srv.SyncCopyRule(accA, r); !errors.Is(err, ErrBadRule) {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	// a calendar of another mailbox is not the account's
	other := snapshot(t, ts, accB).Calendars[0].ID
	if _, err := ts.srv.SyncCopyRule(accA, CopyRule{ID: ruleID, A: a, B: other, Direction: CopyAToB}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if IsCopyUID("mkcopy-xyz") || !IsCopyUID(copyUID("l", "u")) {
		t.Fatal("IsCopyUID")
	}
}
