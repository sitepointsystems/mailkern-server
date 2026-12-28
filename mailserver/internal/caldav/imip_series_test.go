// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
)

const orgOutside = "org@elsewhere.example"

// oneInstance is a message of the organizer outside about the instance of 21 December only, moved to 12:00.
func oneInstance(method, uid, rid string, extra ...string) string {
	return strings.NewReplacer("DTSTART:20261214T09", "DTSTART:20261221T12", "DTEND:20261214T10", "DTEND:20261221T13").Replace(
		outside(method, uid, append([]string{rid}, extra...)...))
}

const (
	weekly = "RRULE:FREQ=WEEKLY;COUNT=5"
	rid21  = "RECURRENCE-ID:20261221T090000Z"
)

// events are the VEVENTs of an object, unfolded: the series first, then the instances.
func events(obj string) []string {
	parts := strings.Split(unfold(obj), "BEGIN:VEVENT")[1:]
	for i, p := range parts {
		if !strings.Contains(p, "RECURRENCE-ID") {
			parts[0], parts[i] = parts[i], parts[0]
		}
	}
	return parts
}

// acceptedSeries is a server where b accepted a weekly series of an organizer outside, with an alarm.
func acceptedSeries(t *testing.T, uid string) (*testServer, string) {
	t.Helper()
	ts, _ := newMailServer(t)
	if got := receive(t, ts, accB, orgOutside, outside("REQUEST", uid, weekly), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	name, obj := only(t, stored(t, ts, accB, "calendar"))
	path := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/" + name
	mine := strings.Replace(unfold(obj), "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)
	mine = strings.Replace(mine, "END:VEVENT", "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\nDESCRIPTION:Soon\r\nEND:VALARM\r\nEND:VEVENT", 1)
	expect(t, ts.put(path, mine, "user: b"), http.StatusNoContent)
	return ts, path
}

func theSeries(t *testing.T, ts *testServer, instances int) []string {
	t.Helper()
	_, obj := only(t, stored(t, ts, accB, "calendar"))
	ev := events(obj)
	if len(ev) != instances+1 {
		t.Fatalf("%d events, want the series and %d instances:\n%s", len(ev), instances, obj)
	}
	mustContain(t, ev[0], weekly, "PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:b@example.com", "TRIGGER:-PT15M", "DTSTART:20261214T090000Z")
	return ev
}

// The owner's case (#2490): the organizer changes one occurrence of an accepted series. The series stays, accepted,
// and only that occurrence is changed; it used to replace the whole series.
func TestChangeOfOneOccurrenceKeepsTheSeries(t *testing.T) {
	ts, _ := acceptedSeries(t, "s1")
	step := func(obj string) {
		t.Helper()
		if got := receive(t, ts, accB, orgOutside, obj, imip.TrustPass); got != Applied {
			t.Fatalf("outcome %s", got)
		}
	}
	step(oneInstance("REQUEST", "s1", rid21, "SEQUENCE:1"))
	ev := theSeries(t, ts, 1)
	// the organizer's copy has b's answer: b accepted the series, so also this occurrence
	mustContain(t, ev[1], rid21, "DTSTART:20261221T120000Z", "PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:b@example.com")

	// asked again for that one: only that one waits for an answer
	ask := strings.Replace(oneInstance("REQUEST", "s1", rid21, "SEQUENCE:2"), "PARTSTAT=ACCEPTED;RSVP", "PARTSTAT=NEEDS-ACTION;RSVP", 1)
	step(strings.Replace(ask, "SUMMARY:Review", "SUMMARY:Review again", 1))
	ev = theSeries(t, ts, 1)
	mustContain(t, ev[1], "SUMMARY:Review again", "PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:b@example.com")

	// the same occurrence in another time zone is the same one, and the zone comes along; another one is added
	zone := "BEGIN:VTIMEZONE\r\nTZID:Example/Two\r\nBEGIN:STANDARD\r\nDTSTART:19700101T000000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0200\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nBEGIN:VEVENT"
	step(strings.Replace(oneInstance("REQUEST", "s1", "RECURRENCE-ID;TZID=Example/Two:20261221T110000", "SEQUENCE:3"), "BEGIN:VEVENT", zone, 1))
	ev = theSeries(t, ts, 1)
	mustContain(t, ev[1], "RECURRENCE-ID;TZID=Example/Two:20261221T110000", "SEQUENCE:3", "PARTSTAT=NEEDS-ACTION")
	_, obj := only(t, stored(t, ts, accB, "calendar"))
	mustContain(t, obj, "TZID:Example/Two")
	step(oneInstance("REQUEST", "s1", "RECURRENCE-ID:20261228T090000Z", "SEQUENCE:4"))
	theSeries(t, ts, 2)

	// cancelled, then invited again: it is back, once
	step(oneInstance("CANCEL", "s1", "RECURRENCE-ID:20261228T090000Z", "SEQUENCE:5"))
	mustContain(t, theSeries(t, ts, 1)[0], "EXDATE:20261228T090000Z")
	step(oneInstance("REQUEST", "s1", "RECURRENCE-ID:20261228T090000Z", "SEQUENCE:6"))
	mustNotContain(t, theSeries(t, ts, 2)[0], "EXDATE")

	// an update of the series is still the whole of it
	step(outside("REQUEST", "s1", weekly, "SEQUENCE:7"))
	theSeries(t, ts, 0)
}

// Someone invited to single occurrences only has each of them.
func TestSingleOccurrencesAddUp(t *testing.T) {
	ts, _ := newMailServer(t)
	for _, rid := range []string{rid21, "RECURRENCE-ID:20261228T090000Z"} {
		if got := receive(t, ts, accB, orgOutside, oneInstance("REQUEST", "s2", rid), imip.TrustPass); got != Applied {
			t.Fatalf("outcome %s", got)
		}
	}
	_, obj := only(t, stored(t, ts, accB, "calendar"))
	if ev := events(obj); len(ev) != 2 {
		t.Fatalf("%d occurrences:\n%s", len(ev), obj)
	}
}

// Mail that does not prove its organizer changes nothing a proven one made, in a series that holds both.
func TestUnverifiedMailLeavesAProvenOccurrence(t *testing.T) {
	ts, _ := newMailServer(t)
	send := func(obj string, trust imip.Trust, want Outcome) {
		t.Helper()
		if got := receive(t, ts, accB, orgOutside, obj, trust); got != want {
			t.Fatalf("outcome %s, want %s", got, want)
		}
	}
	forged := func(s string) string { return strings.Replace(s, "SUMMARY:Review", "SUMMARY:Forged", 1) }
	send(outside("REQUEST", "s3", weekly), imip.TrustNone, AppliedUnverified)
	send(oneInstance("REQUEST", "s3", rid21, "SEQUENCE:1"), imip.TrustPass, Applied)
	_, obj := only(t, stored(t, ts, accB, "calendar"))
	ev := events(obj)
	mustContain(t, ev[0], unverifiedProp)
	mustNotContain(t, ev[1], unverifiedProp, "could not verify")

	send(forged(oneInstance("REQUEST", "s3", rid21, "SEQUENCE:2")), imip.TrustNone, Refused)
	send(oneInstance("CANCEL", "s3", rid21, "SEQUENCE:2"), imip.TrustNone, Refused)
	send(forged(outside("REQUEST", "s3", weekly, "SEQUENCE:2")), imip.TrustNone, Refused)
	send(outside("CANCEL", "s3", "SEQUENCE:2"), imip.TrustNone, Refused)
	if _, now := only(t, stored(t, ts, accB, "calendar")); now != obj {
		t.Fatalf("changed by unverified mail:\n%s", now)
	}
	// another occurrence of the unverified series is taken, marked, and marked once
	send(oneInstance("REQUEST", "s3", "RECURRENCE-ID:20261228T090000Z", "SEQUENCE:2"), imip.TrustNone, AppliedUnverified)
	_, obj = only(t, stored(t, ts, accB, "calendar"))
	if n := strings.Count(unfold(obj), "could not verify"); n != 2 {
		t.Fatalf("%d notices, want the series' and the new occurrence's:\n%s", n, obj)
	}
	// a proven series stays closed to all of it
	ts2, _ := acceptedSeries(t, "s4")
	if got := receive(t, ts2, accB, orgOutside, forged(oneInstance("REQUEST", "s4", rid21)), imip.TrustNone); got != Refused {
		t.Fatalf("outcome %s", got)
	}
	theSeries(t, ts2, 0)
}

// Inside the server the organizer's message names every occurrence that is the attendee's: one taken off the series
// but kept on one occurrence has that one only.
func TestTakenOffTheSeriesInsideTheServer(t *testing.T) {
	ts := newTestServer(t, nil)
	b := "ATTENDEE:mailto:b@example.com"
	series := meeting("s5", "20261214T090000Z", "20261214T100000Z", weekly, b)
	expect(t, ts.put(defCal+"s5.ics", series), http.StatusCreated)
	only(t, stored(t, ts, accB, "calendar"))
	inst := meeting("s5", "20261221T120000Z", "20261221T130000Z", rid21, b)
	inst = inst[strings.Index(inst, "BEGIN:VEVENT"):strings.Index(inst, "END:VCALENDAR")]
	expect(t, ts.put(defCal+"s5.ics", strings.Replace(dropLine(series, b), "END:VCALENDAR", inst+"END:VCALENDAR", 1)), http.StatusNoContent)
	_, obj := only(t, stored(t, ts, accB, "calendar"))
	if strings.Contains(obj, "RRULE") {
		t.Fatalf("b still has the series:\n%s", obj)
	}
	mustContain(t, obj, rid21)
}

// A new invitation goes into the calendar set as the default one (#2486), as events made elsewhere do; when that takes
// no events, into the first that does.
func TestInvitationGoesIntoTheDefaultCalendar(t *testing.T) {
	ts, _ := newMailServer(t)
	name := "Second"
	c, err := ts.srv.CreateCalendar(accB, CalendarProps{DisplayName: &name})
	if err != nil {
		t.Fatal(err)
	}
	where := func(uid string) string {
		t.Helper()
		receive(t, ts, accB, orgOutside, outside("REQUEST", uid), imip.TrustPass)
		snap, err := ts.srv.Snapshot(accB)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range snap.Events {
			if e.UID == uid {
				return e.Calendar
			}
		}
		t.Fatalf("%s is in no calendar", uid)
		return ""
	}
	first := where("d1")
	if first == c.ID {
		t.Fatal("the first calendar was not the default before")
	}
	if err := ts.srv.SetDefaultCalendar(accB, c.ID); err != nil {
		t.Fatal(err)
	}
	if got := where("d2"); got != c.ID {
		t.Fatalf("in %s, want the default %s", got, c.ID)
	}
	body := expect(t, ts.do("PROPFIND", "/dav/calendars/"+accB.Mailbox.ID+"/inbox/",
		`<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:schedule-default-calendar-URL/></D:prop></D:propfind>`, "Depth: 0", "user: b"), http.StatusMultiStatus)
	snap, err := ts.srv.Snapshot(accB)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range snap.Calendars {
		if in := strings.Contains(body, "/"+k.Name+"/</D:href></C:schedule-default-calendar-URL>"); in != (k.ID == c.ID) {
			t.Errorf("%s named as the default: %v\n%s", k.Name, in, body)
		}
	}
	// an update of an event stays where the event is
	if got := where("d1"); got != first {
		t.Fatalf("an update moved the event to %s", got)
	}

	// a default calendar for to-dos only takes no invitation
	cals := &calendarList{Default: "todo", Calendars: []*Calendar{{ID: "todo", Components: []string{"VTODO"}}, {ID: "x", Components: []string{"VEVENT"}}}}
	if got := calendarFor(cals, "VEVENT"); got == nil || got.ID != "x" {
		t.Errorf("%+v", got)
	}
	if got := calendarFor(cals, "VJOURNAL"); got != nil {
		t.Errorf("a journal goes into %+v", got)
	}
}
