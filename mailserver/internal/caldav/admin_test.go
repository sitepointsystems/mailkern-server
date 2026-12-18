package caldav

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// unix is a UTC time in Unix seconds.
func unix(y int, m time.Month, d, h int) int64 {
	return time.Date(y, m, d, h, 0, 0, 0, time.UTC).Unix()
}

// calendarID is the store id of acc's calendar called name.
func calendarID(t testing.TB, ts *testServer, acc Account, name string) string {
	t.Helper()
	list, err := ts.srv.Calendars(acc)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Name == name {
			return c.ID
		}
	}
	t.Fatalf("no calendar %q in %+v", name, list)
	return ""
}

// lineWith is the unfolded content line of data that contains every part, or "".
func lineWith(data string, parts ...string) string {
	for _, l := range strings.Split(unfold(data), "\r\n") {
		all := true
		for _, p := range parts {
			all = all && strings.Contains(l, p)
		}
		if all {
			return l
		}
	}
	return ""
}

func TestAdminCalendarsAndEvents(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"one.ics", event("one", "20270105T090000Z", "20270105T100000Z", `SUMMARY:Review\, Q1`, "LOCATION:Room 2", "DESCRIPTION:Line one\\nLine two")), http.StatusCreated)
	expect(t, ts.put(defCal+"weekly.ics", event("weekly", "20270104T080000Z", "20270104T083000Z", "SUMMARY:Stand-up", "RRULE:FREQ=WEEKLY;COUNT=3")), http.StatusCreated)
	expect(t, ts.put(defCal+"day.ics", crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nBEGIN:VEVENT\nUID:day\nDTSTAMP:20261201T000000Z\nDTSTART;VALUE=DATE:20270110\nSUMMARY:Holiday\nEND:VEVENT\nEND:VCALENDAR\n")), http.StatusCreated)
	expect(t, ts.put(defCal+"later.ics", event("later", "20270301T090000Z", "20270301T100000Z", "SUMMARY:Later")), http.StatusCreated)
	expect(t, ts.put(defCal+"task.ics", todo("task", "20270106T090000Z")), http.StatusCreated)

	cals, err := ts.srv.Calendars(accA)
	if err != nil || len(cals) != 1 || cals[0].Name != "calendar" || cals[0].DisplayName != "Calendar" || cals[0].Objects != 5 {
		t.Fatalf("calendars %+v, %v", cals, err)
	}
	id := cals[0].ID

	list, err := ts.srv.Events(accA, id, unix(2027, 1, 1, 0), unix(2027, 2, 1, 0), 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, in := range list.Instances {
		got = append(got, in.Summary)
	}
	// the stand-up three times, the review, the holiday; neither the to-do nor the event of March
	if strings.Join(got, "|") != "Stand-up|Review, Q1|Holiday|Stand-up|Stand-up" || list.Truncated {
		t.Fatalf("instances %q, truncated %v", got, list.Truncated)
	}
	review := list.Instances[1]
	if review.Event != EventID("one.ics") || review.Start != unix(2027, 1, 5, 9) || review.End != unix(2027, 1, 5, 10) || review.Location != "Room 2" || review.Recurring || review.Floating || review.AllDay {
		t.Fatalf("review %+v", review)
	}
	if su := list.Instances[3]; !su.Recurring || su.RecurrenceID != "20270111T080000Z" {
		t.Fatalf("second stand-up %+v", su)
	}
	if hol := list.Instances[2]; !hol.AllDay || !hol.Floating {
		t.Fatalf("holiday %+v: a date without a zone is all day and floating", hol)
	}

	cutList, err := ts.srv.Events(accA, id, unix(2027, 1, 1, 0), unix(2027, 2, 1, 0), 2)
	if err != nil || len(cutList.Instances) != 2 || !cutList.Truncated {
		t.Fatalf("cut list %+v, %v", cutList, err)
	}
	for _, bad := range [][2]int64{{10, 10}, {20, 10}, {0, MaxRangeSeconds + 1}} {
		if _, err := ts.srv.Events(accA, id, bad[0], bad[1], 10); err == nil {
			t.Fatalf("range %v was taken", bad)
		}
	}
	if _, err := ts.srv.Events(accA, "00000000-0000-4000-8000-00000000abcd", 0, 100, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown calendar: %v", err)
	}

	ev, err := ts.srv.Event(accA, id, EventID("one.ics"))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Summary != "Review, Q1" || ev.Description != "Line one\nLine two" || ev.UID != "one" || ev.ETag == "" || ev.Role != "" || ev.Organizer != nil {
		t.Fatalf("event %+v", ev)
	}
	weekly, err := ts.srv.Event(accA, id, EventID("weekly.ics"))
	if err != nil || weekly.Recurrence != "FREQ=WEEKLY;COUNT=3" || weekly.Start != unix(2027, 1, 4, 8) {
		t.Fatalf("weekly %+v, %v", weekly, err)
	}
	for _, bad := range []string{"", "!!", EventID("missing.ics"), EventID("task.ics"), EventID("a/b")} {
		if _, err := ts.srv.Event(accA, id, bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("event id %q: %v", bad, err)
		}
	}
	// another account, even of the same tenant, never reaches this calendar by its id
	if _, err := ts.srv.Event(accB, id, EventID("one.ics")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account read the event: %v", err)
	}
}

func TestAdminInvitationAnswered(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"plan.ics", meeting("plan", "20990105T090000Z", "20990105T100000Z", "ATTENDEE;CN=B;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:b@example.com", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:d@example.com")), http.StatusCreated)
	// an event of the past waits for nobody
	expect(t, ts.put(defCal+"old.ics", meeting("old", "20200105T090000Z", "20200105T100000Z", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:b@example.com")), http.StatusCreated)

	inv, err := ts.srv.Invitations(accB, ts.srv.Now())
	if err != nil || len(inv.Invitations) != 1 {
		t.Fatalf("invitations %+v, %v", inv, err)
	}
	it := inv.Invitations[0]
	if it.Summary != "Planning" || it.Role != "attendee" || it.Partstat != "NEEDS-ACTION" || it.Organizer == nil || it.Organizer.Address != "a@example.com" || it.Organizer.Name != "A" || it.Waiting != 1 || len(it.Attendees) != 3 {
		t.Fatalf("invitation %+v", it)
	}
	var self []string
	for _, a := range it.Attendees {
		if a.Self {
			self = append(self, a.Address+" "+a.Name+" "+a.Partstat)
		}
	}
	if strings.Join(self, ",") != "b@example.com B NEEDS-ACTION" {
		t.Fatalf("self %q", self)
	}
	calB := it.Calendar

	if _, err := ts.srv.Answer(accB, calB, it.Event.Event, "maybe", ""); !errors.Is(err, ErrBadAnswer) {
		t.Fatalf("maybe: %v", err)
	}
	if _, err := ts.srv.Answer(accB, calB, it.Event.Event, "accepted", "0123"); !errors.Is(err, ErrChanged) {
		t.Fatalf("an old version: %v", err)
	}
	if _, err := ts.srv.Answer(accB, calB, EventID("nothing.ics"), "accepted", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such event: %v", err)
	}
	if _, err := ts.srv.Answer(accC, calB, it.Event.Event, "accepted", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant answered: %v", err)
	}
	// the organizer is no attendee to answer
	if _, err := ts.srv.Answer(accA, calendarID(t, ts, accA, "calendar"), EventID("plan.ics"), "declined", ""); !errors.Is(err, ErrNotInvited) {
		t.Fatalf("the organizer answered: %v", err)
	}

	got, err := ts.srv.Answer(accB, calB, it.Event.Event, "tentative", it.ETag)
	if err != nil {
		t.Fatal(err)
	}
	if got.RepliedTo != "a@example.com" || got.Event.Partstat != "TENTATIVE" || got.Event.ETag == it.ETag {
		t.Fatalf("answered %+v", got)
	}
	// the organizer's copy has the answer, through the same reply a calendar program's PUT sends
	plan := stored(t, ts, accA, "calendar")["plan.ics"]
	if l := lineWith(plan, "mailto:b@example.com"); !strings.Contains(l, "PARTSTAT=TENTATIVE") {
		t.Fatalf("organizer's line for b: %q", l)
	}
	if l := lineWith(plan, "mailto:d@example.com"); !strings.Contains(l, "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("organizer's line for d: %q", l)
	}
	if inv, _ := ts.srv.Invitations(accB, ts.srv.Now()); len(inv.Invitations) != 0 {
		t.Fatalf("still waiting: %+v", inv)
	}
	if inv, _ := ts.srv.Invitations(accD, ts.srv.Now()); len(inv.Invitations) != 1 {
		t.Fatalf("d's invitation: %+v", inv)
	}
	// and the answer can change again
	if again, err := ts.srv.Answer(accB, calB, it.Event.Event, "DECLINED", ""); err != nil || again.Event.Partstat != "DECLINED" {
		t.Fatalf("declined %+v, %v", again, err)
	}
}

func TestAdminAnswerWithoutServerScheduling(t *testing.T) {
	ts := newTestServer(t, nil)
	// b's own copy of an invitation its program schedules itself: stored as it is, no reply goes out
	copyB := event("own", "20990105T090000Z", "20990105T100000Z", "SUMMARY:Own", "ORGANIZER;SCHEDULE-AGENT=CLIENT:mailto:x@example.org", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:b@example.com")
	expect(t, ts.put("/dav/calendars/"+accB.Mailbox.ID+"/calendar/own.ics", copyB, "user: b"), http.StatusCreated)
	cal := calendarID(t, ts, accB, "calendar")
	got, err := ts.srv.Answer(accB, cal, EventID("own.ics"), "accepted", "")
	if err != nil || got.RepliedTo != "" || got.Event.Partstat != "ACCEPTED" {
		t.Fatalf("answered %+v, %v", got, err)
	}
}
