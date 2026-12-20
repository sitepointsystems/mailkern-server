package caldav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// meeting is an event organized by a@example.com with the attendee lines given (each "ATTENDEE...:mailto:x").
func meeting(uid, start, end string, lines ...string) string {
	return event(uid, start, end, append([]string{"SUMMARY:Planning", "ORGANIZER;CN=A:mailto:a@example.com", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com"}, lines...)...)
}

// stored is the content of every object of acc's calendar (or "inbox"), read from the storage.
func stored(t testing.TB, ts *testServer, acc Account, cal string) map[string]string {
	t.Helper()
	id, max := inboxID, ts.srv.cfg.MaxInboxItems
	if cal != inboxName {
		cals, err := ts.st.calendars(acc.Mailbox)
		if err != nil {
			t.Fatal(err)
		}
		c := cals.byName(cal)
		if c == nil {
			t.Fatalf("no calendar %q", cal)
		}
		id, max = c.ID, ts.srv.cfg.MaxObjects
	}
	idx, err := ts.st.index(acc.Mailbox, id, max)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for name, o := range idx.Objects {
		data, err := ts.st.readObject(acc.Mailbox, id, o, 1<<22)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = string(data)
	}
	return out
}

// only is the one value of m.
func only(t testing.TB, m map[string]string) (string, string) {
	t.Helper()
	if len(m) != 1 {
		t.Fatalf("%d objects, want 1: %v", len(m), m)
	}
	for k, v := range m {
		return k, v
	}
	return "", ""
}

// unfold joins folded lines, so a test can look for a whole content line.
func unfold(s string) string { return strings.ReplaceAll(s, "\r\n ", "") }

// dropLine removes every content line of an unfolded object that contains part.
func dropLine(s, part string) string {
	lines := strings.Split(s, "\r\n")
	kept := lines[:0]
	for _, l := range lines {
		if !strings.Contains(l, part) {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\r\n")
}

func TestSchedulingDiscovery(t *testing.T) {
	ts := newTestServer(t, nil)
	w := ts.do(http.MethodOptions, defCal, "")
	if !strings.Contains(w.Header().Get("DAV"), "calendar-auto-schedule") {
		t.Fatalf("DAV: %q", w.Header().Get("DAV"))
	}
	body := expect(t, ts.do("PROPFIND", "/dav/principals/"+accA.Mailbox.ID+"/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:schedule-inbox-URL/><C:schedule-outbox-URL/><C:calendar-user-type/><C:calendar-user-address-set/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<C:schedule-inbox-URL><D:href>"+home+"inbox/</D:href>", "<C:schedule-outbox-URL><D:href>"+home+"outbox/</D:href>", "<C:calendar-user-type>INDIVIDUAL<", "mailto:a@example.com")

	body = expect(t, ts.do("PROPFIND", home+"inbox/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:resourcetype/><C:schedule-default-calendar-URL/><D:current-user-privilege-set/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<C:schedule-inbox/>", "<C:schedule-default-calendar-URL><D:href>"+defCal+"</D:href>", "<C:schedule-deliver/>")
	mustNotContain(t, body, "<C:calendar/>")

	body = expect(t, ts.do("PROPFIND", home+"outbox/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:resourcetype/><D:current-user-privilege-set/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<C:schedule-outbox/>", "<C:schedule-send/>")

	body = expect(t, ts.do("PROPFIND", home, `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:resourcetype/><C:schedule-calendar-transp/></D:prop></D:propfind>`, "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+home+"inbox/</D:href>", "<D:href>"+home+"outbox/</D:href>", "<C:opaque/>")

	// The scheduling collections are the server's.
	expect(t, ts.do("MKCALENDAR", home+"inbox/", ""), http.StatusMethodNotAllowed)
	expect(t, ts.do("MKCALENDAR", home+"outbox/", ""), http.StatusMethodNotAllowed)
	expect(t, ts.do(http.MethodDelete, home+"inbox/", ""), http.StatusMethodNotAllowed)
	expect(t, ts.put(home+"inbox/x.ics", event("x", "20261210T100000Z", "20261210T110000Z")), http.StatusMethodNotAllowed)
	expect(t, ts.do(http.MethodGet, home+"outbox/x.ics", ""), http.StatusNotFound)
	body = expect(t, ts.do("PROPPATCH", home+"inbox/", `<D:propertyupdate xmlns:D="DAV:"><D:set><D:prop><D:displayname>X</D:displayname></D:prop></D:set></D:propertyupdate>`), http.StatusMultiStatus)
	mustContain(t, body, "403 Forbidden")

	// A calendar can be made transparent for free-busy.
	body = expect(t, ts.do("PROPPATCH", defCal, `<D:propertyupdate xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><C:schedule-calendar-transp><C:transparent/></C:schedule-calendar-transp></D:prop></D:set></D:propertyupdate>`), http.StatusMultiStatus)
	mustContain(t, body, "200 OK")
	body = expect(t, ts.do("PROPFIND", defCal, `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:schedule-calendar-transp/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<C:transparent/>")
}

func TestInvitationLandsInCalendar(t *testing.T) {
	ts := newTestServer(t, nil)
	inv := meeting("m1", "20261210T100000Z", "20261210T110000Z",
		"ATTENDEE;PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:B@example.com", // the organizer cannot answer for b
		"ATTENDEE:mailto:nobody@example.com",
		"ATTENDEE:mailto:x@elsewhere.example",
		"ATTENDEE:mailto:c@example.net", // another tenant of this server
		"ATTENDEE;SCHEDULE-AGENT=CLIENT:mailto:d@example.com",
	)
	w := ts.put(defCal+"m1.ics", inv)
	expect(t, w, http.StatusCreated)
	if w.Header().Get("ETag") != "" {
		t.Fatal("an object the server changed was answered with an ETag")
	}
	stag := w.Header().Get("Schedule-Tag")
	if stag == "" {
		t.Fatal("no Schedule-Tag")
	}

	// The organizer's copy records what happened to each attendee.
	_, org := only(t, stored(t, ts, accA, "calendar"))
	org = unfold(org)
	mustContain(t, org,
		"ATTENDEE;PARTSTAT=ACCEPTED;RSVP=TRUE;SCHEDULE-STATUS=1.2:mailto:B@example.com",
		"ATTENDEE;SCHEDULE-STATUS=3.7:mailto:nobody@example.com",
		"ATTENDEE;SCHEDULE-STATUS=5.1:mailto:x@elsewhere.example",
		"ATTENDEE;SCHEDULE-STATUS=5.1:mailto:c@example.net",
		"ATTENDEE;SCHEDULE-AGENT=CLIENT:mailto:d@example.com")

	// The invitation is in b's calendar at once, waiting for an answer, and in b's inbox.
	name, copyB := only(t, stored(t, ts, accB, "calendar"))
	copyB = unfold(copyB)
	mustContain(t, copyB, "UID:m1", "SUMMARY:Planning", "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:B@example.com")
	mustNotContain(t, copyB, "METHOD", "SCHEDULE-STATUS")
	_, inB := only(t, stored(t, ts, accB, inboxName))
	mustContain(t, inB, "METHOD:REQUEST", "UID:m1")
	// Nothing reached the other tenant or d, which schedules for itself.
	if len(stored(t, ts, accC, "calendar"))+len(stored(t, ts, accD, "calendar"))+len(stored(t, ts, accC, inboxName)) != 0 {
		t.Fatal("a message crossed to another tenant or to a client-scheduled attendee")
	}

	// b's calendar client finds it by a time-range query and reads it with its Schedule-Tag.
	pathB := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/" + name
	body := expect(t, ts.do("REPORT", "/dav/calendars/"+accB.Mailbox.ID+"/calendar/", query(`<C:comp-filter name="VEVENT"><C:time-range start="20261210T000000Z" end="20261211T000000Z"/></C:comp-filter>`), "user: b", "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, name)
	g := ts.do(http.MethodGet, pathB, "", "user: b")
	expect(t, g, http.StatusOK)
	tagB := g.Header().Get("Schedule-Tag")
	if tagB == "" {
		t.Fatal("the attendee's copy has no Schedule-Tag")
	}

	// b accepts: the reply updates a's copy, without changing a's Schedule-Tag, and lands in a's inbox.
	accepted := strings.Replace(g.Body.String(), "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)
	expect(t, ts.put(pathB, accepted, "user: b", "If-Schedule-Tag-Match: "+tagB), http.StatusNoContent)
	_, org = only(t, stored(t, ts, accA, "calendar"))
	mustContain(t, unfold(org), "ATTENDEE;PARTSTAT=ACCEPTED;SCHEDULE-STATUS=1.2:mailto:B@example.com")
	ga := ts.do(http.MethodGet, defCal+"m1.ics", "")
	if ga.Header().Get("Schedule-Tag") != stag {
		t.Fatalf("the organizer's Schedule-Tag changed with a reply: %s, was %s", ga.Header().Get("Schedule-Tag"), stag)
	}
	_, inA := only(t, stored(t, ts, accA, inboxName))
	mustContain(t, unfold(inA), "METHOD:REPLY", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:B@example.com")
	mustNotContain(t, inA, "nobody@example.com") // a reply names only the one who answers
	_, copyB = only(t, stored(t, ts, accB, "calendar"))
	mustContain(t, unfold(copyB), "ORGANIZER;CN=A;SCHEDULE-STATUS=1.2:mailto:a@example.com")

	// The inbox's messages can be listed, read and removed.
	body = expect(t, ts.do("PROPFIND", home+"inbox/", propfindAll, "Depth: 1"), http.StatusMultiStatus)
	inName, _ := only(t, stored(t, ts, accA, inboxName))
	mustContain(t, body, home+"inbox/"+inName)
	mustContain(t, expect(t, ts.do(http.MethodGet, home+"inbox/"+inName, ""), http.StatusOK), "METHOD:REPLY")
	body = expect(t, ts.do("REPORT", home+"inbox/", query(`<C:comp-filter name="VEVENT"/>`), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, inName)
	expect(t, ts.do(http.MethodDelete, home+"inbox/"+inName, ""), http.StatusNoContent)
	if len(stored(t, ts, accA, inboxName)) != 0 {
		t.Fatal("the inbox message was not removed")
	}
}

func TestOrganizerUpdatesAndCancels(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"m2.ics", meeting("m2", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com")), http.StatusCreated)
	name, copyB := only(t, stored(t, ts, accB, "calendar"))
	pathB := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/" + name

	// b accepts and adds an alarm of its own.
	mine := strings.Replace(copyB, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)
	mine = strings.Replace(mine, "END:VEVENT", "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\nDESCRIPTION:Soon\r\nEND:VALARM\r\nEND:VEVENT", 1)
	expect(t, ts.put(pathB, mine, "user: b"), http.StatusNoContent)

	// A change that does not matter to attendees sends nothing.
	inbox := len(stored(t, ts, accB, inboxName))
	_, org := only(t, stored(t, ts, accA, "calendar"))
	same := strings.Replace(org, "DTSTAMP:20261201T000000Z", "DTSTAMP:20261202T000000Z", 1)
	expect(t, ts.put(defCal+"m2.ics", same), http.StatusNoContent)
	if n := len(stored(t, ts, accB, inboxName)); n != inbox {
		t.Fatalf("%d inbox messages after a change of DTSTAMP, want %d", n, inbox)
	}

	// The organizer moves it: b's copy moves, keeps b's alarm and b's answer (the organizer's copy says ACCEPTED).
	moved := strings.Replace(same, "DTSTART:20261210T100000Z", "DTSTART:20261210T120000Z", 1)
	moved = strings.Replace(moved, "DTEND:20261210T110000Z", "DTEND:20261210T130000Z", 1)
	expect(t, ts.put(defCal+"m2.ics", moved), http.StatusNoContent)
	_, copyB = only(t, stored(t, ts, accB, "calendar"))
	copyB = unfold(copyB)
	mustContain(t, copyB, "DTSTART:20261210T120000Z", "TRIGGER:-PT15M", "PARTSTAT=ACCEPTED:mailto:b@example.com")

	// When the organizer asks again (NEEDS-ACTION), b must answer again.
	again := strings.Replace(unfold(moved), "PARTSTAT=ACCEPTED:mailto:b@example.com", "PARTSTAT=NEEDS-ACTION:mailto:b@example.com", 1)
	again = strings.Replace(again, "DTSTART:20261210T120000Z", "DTSTART:20261210T140000Z", 1)
	again = strings.Replace(again, "DTEND:20261210T130000Z", "DTEND:20261210T150000Z", 1)
	if !strings.Contains(again, "PARTSTAT=NEEDS-ACTION:mailto:b@example.com") {
		t.Fatalf("the organizer's copy is not as the test expects:\n%s", again)
	}
	expect(t, ts.put(defCal+"m2.ics", again), http.StatusNoContent)
	_, copyB = only(t, stored(t, ts, accB, "calendar"))
	mustContain(t, unfold(copyB), "PARTSTAT=NEEDS-ACTION:mailto:b@example.com")

	// Taking b off the event cancels it for b: the copy is gone and the inbox says CANCEL.
	without := dropLine(again, "mailto:b@example.com")
	if without == again {
		t.Fatal("the test did not remove the attendee")
	}
	expect(t, ts.put(defCal+"m2.ics", without), http.StatusNoContent)
	if n := len(stored(t, ts, accB, "calendar")); n != 0 {
		t.Fatalf("b still has %d objects", n)
	}
	cancels := 0
	for _, m := range stored(t, ts, accB, inboxName) {
		if strings.Contains(m, "METHOD:CANCEL") {
			cancels++
			mustContain(t, m, "STATUS:CANCELLED")
		}
	}
	if cancels != 1 {
		t.Fatalf("%d cancellations in b's inbox", cancels)
	}

	// Invited again, then the organizer deletes the event: b's copy goes with it.
	expect(t, ts.put(defCal+"m2.ics", again), http.StatusNoContent)
	only(t, stored(t, ts, accB, "calendar"))
	expect(t, ts.do(http.MethodDelete, defCal+"m2.ics", ""), http.StatusNoContent)
	if n := len(stored(t, ts, accB, "calendar")); n != 0 {
		t.Fatalf("b still has %d objects after the organizer deleted the event", n)
	}
}

func TestAttendeeDeleteDeclines(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"m3.ics", meeting("m3", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com", "ATTENDEE:mailto:d@example.com")), http.StatusCreated)
	nameB, _ := only(t, stored(t, ts, accB, "calendar"))
	nameD, _ := only(t, stored(t, ts, accD, "calendar"))
	expect(t, ts.do(http.MethodDelete, "/dav/calendars/"+accB.Mailbox.ID+"/calendar/"+nameB, "", "user: b"), http.StatusNoContent)
	expect(t, ts.do(http.MethodDelete, "/dav/calendars/"+accD.Mailbox.ID+"/calendar/"+nameD, "", "user: d", "Schedule-Reply: F"), http.StatusNoContent)
	_, org := only(t, stored(t, ts, accA, "calendar"))
	org = unfold(org)
	mustContain(t, org, "ATTENDEE;SCHEDULE-STATUS=1.2;PARTSTAT=DECLINED:mailto:b@example.com", "ATTENDEE;SCHEDULE-STATUS=1.2:mailto:d@example.com")
}

func TestSchedulingAuthority(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"m4.ics", meeting("m4", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com")), http.StatusCreated)
	_, before := only(t, stored(t, ts, accB, "calendar"))
	_, orgBefore := only(t, stored(t, ts, accA, "calendar"))

	// d organizes an event with a's UID for b: b's copy of a's event is not d's to change.
	dCal := "/dav/calendars/" + accD.Mailbox.ID + "/calendar/"
	forged := strings.Replace(meeting("m4", "20261211T100000Z", "20261211T110000Z", "ATTENDEE:mailto:b@example.com"), "mailto:a@example.com", "mailto:d@example.com", -1)
	expect(t, ts.put(dCal+"f.ics", forged, "user: d"), http.StatusCreated)
	_, after := only(t, stored(t, ts, accB, "calendar"))
	if after != before {
		t.Fatalf("another organizer changed b's copy:\n%s", after)
	}
	_, dCopy := only(t, stored(t, ts, accD, "calendar"))
	mustContain(t, unfold(dCopy), "SCHEDULE-STATUS=3.8:mailto:b@example.com")

	// d answers for an event of a's it is not invited to: a's copy does not change.
	reply := strings.Replace(event("m4", "20261210T100000Z", "20261210T110000Z", "ORGANIZER:mailto:a@example.com", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:d@example.com"), "UID:m4", "UID:m4", 1)
	expect(t, ts.put(dCal+"r.ics", reply, "user: d"), http.StatusForbidden) // the UID is d's own scheduling object already
	expect(t, ts.do(http.MethodDelete, dCal+"f.ics", "", "user: d"), http.StatusNoContent)
	expect(t, ts.put(dCal+"r.ics", reply, "user: d"), http.StatusCreated)
	_, orgAfter := only(t, stored(t, ts, accA, "calendar"))
	if orgAfter != orgBefore {
		t.Fatalf("a reply from someone not invited changed the organizer's copy:\n%s", orgAfter)
	}
	_, dCopy = only(t, stored(t, ts, accD, "calendar"))
	mustContain(t, unfold(dCopy), "ORGANIZER;SCHEDULE-STATUS=3.8:mailto:a@example.com")
}

func TestSchedulingPreconditions(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxAttendees = 3 })
	w := ts.put(defCal+"m5.ics", meeting("m5", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com"))
	expect(t, w, http.StatusCreated)
	tag := w.Header().Get("Schedule-Tag")

	// If-Schedule-Tag-Match.
	expect(t, ts.put(defCal+"m5.ics", meeting("m5", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com"), `If-Schedule-Tag-Match: "other"`), http.StatusPreconditionFailed)
	expect(t, ts.do(http.MethodDelete, defCal+"m5.ics", "", `If-Schedule-Tag-Match: "other"`), http.StatusPreconditionFailed)
	expect(t, ts.put(defCal+"m5.ics", meeting("m5", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com"), "If-Schedule-Tag-Match: "+tag), http.StatusNoContent)

	// The same scheduling object in a second calendar.
	expect(t, ts.do("MKCALENDAR", home+"work/", ""), http.StatusCreated)
	mustContain(t, expect(t, ts.put(home+"work/m5.ics", meeting("m5", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com")), http.StatusForbidden), "unique-scheduling-object-resource", defCal+"m5.ics")

	// Components with different organizers.
	two := meeting("m6", "20261210T100000Z", "20261210T110000Z", "RRULE:FREQ=DAILY;COUNT=3")
	two = strings.Replace(two, "END:VCALENDAR", "BEGIN:VEVENT\r\nUID:m6\r\nDTSTAMP:20261201T000000Z\r\nRECURRENCE-ID:20261211T100000Z\r\nDTSTART:20261211T110000Z\r\nDTEND:20261211T120000Z\r\nORGANIZER:mailto:d@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR", 1)
	mustContain(t, expect(t, ts.put(defCal+"m6.ics", two), http.StatusForbidden), "same-organizer-in-all-components")

	// Too many attendees (a itself, b, d and one more).
	many := meeting("m7", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com", "ATTENDEE:mailto:d@example.com", "ATTENDEE:mailto:x@elsewhere.example")
	mustContain(t, expect(t, ts.put(defCal+"m7.ics", many), http.StatusForbidden), "max-attendees-per-instance")

	// An event without ORGANIZER is no scheduling object: stored as sent, with an ETag and no Schedule-Tag.
	w = ts.put(defCal+"plain.ics", event("p1", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com"))
	expect(t, w, http.StatusCreated)
	if w.Header().Get("ETag") == "" || w.Header().Get("Schedule-Tag") != "" {
		t.Fatalf("headers %v", w.Header())
	}
}

func TestInboxFull(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxInboxItems = 1 })
	expect(t, ts.put(defCal+"i1.ics", meeting("i1", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com")), http.StatusCreated)
	expect(t, ts.put(defCal+"i2.ics", meeting("i2", "20261211T100000Z", "20261211T110000Z", "ATTENDEE:mailto:b@example.com")), http.StatusCreated)
	if n := len(stored(t, ts, accB, "calendar")); n != 2 {
		t.Fatalf("%d invitations in the calendar, want 2", n)
	}
	if n := len(stored(t, ts, accB, inboxName)); n != 1 {
		t.Fatalf("%d messages in the inbox, want 1", n)
	}
}

func TestCancelCopy(t *testing.T) {
	cal, err := ical.Parse([]byte(meeting("r1", "20261210T100000Z", "20261210T110000Z", "RRULE:FREQ=DAILY;COUNT=5", "ATTENDEE:mailto:b@example.com")))
	if err != nil {
		t.Fatal(err)
	}
	over := cloneComp(cal.Children[0])
	setProp(over, "RECURRENCE-ID", "20261212T100000Z")
	cal.Children = append(cal.Children, over)
	cancel := &ical.Component{Name: "VEVENT", Props: []ical.Property{{Name: "UID", Value: "r1"}, {Name: "RECURRENCE-ID", Value: "20261212T100000Z"}}}
	out := cancelCopy(cal, []*ical.Component{cancel})
	if out == nil || len(schedComps(out)) != 1 {
		t.Fatalf("an instance's cancel left %v", out)
	}
	data, _ := out.Encode()
	mustContain(t, string(data), "EXDATE:20261212T100000Z")
	if cancelCopy(cal, []*ical.Component{{Name: "VEVENT", Props: []ical.Property{{Name: "UID", Value: "r1"}}}}) != nil {
		t.Fatal("a cancel of the master left the object")
	}
}

func TestFreeBusy(t *testing.T) {
	ts := newTestServer(t, nil)
	bCal := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/"
	for name, body := range map[string]string{
		"busy.ics":      event("e1", "20261210T090000Z", "20261210T100000Z", "SUMMARY:Secret board meeting"),
		"tent.ics":      event("e2", "20261210T110000Z", "20261210T120000Z", "STATUS:TENTATIVE"),
		"free.ics":      event("e3", "20261210T130000Z", "20261210T140000Z", "TRANSP:TRANSPARENT"),
		"gone.ics":      event("e4", "20261210T150000Z", "20261210T160000Z", "STATUS:CANCELLED"),
		"no.ics":        event("e5", "20261210T170000Z", "20261210T180000Z", "ORGANIZER:mailto:x@elsewhere.example", "ATTENDEE;PARTSTAT=DECLINED:mailto:b@example.com"),
		"daily.ics":     event("e6", "20261209T070000Z", "20261209T073000Z", "RRULE:FREQ=DAILY"),
		"overlap.ics":   event("e7", "20261210T093000Z", "20261210T103000Z"),
		"elsewhen.ics":  event("e8", "20261220T090000Z", "20261220T100000Z"),
		"unanswer.ics":  event("e9", "20261210T190000Z", "20261210T200000Z", "ORGANIZER:mailto:x@elsewhere.example", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:b@example.com"),
		"oneday.ics":    event("e10", "20261210T210000Z", "20261210T210000Z"),
		"tentmine.ics":  event("e11", "20261210T220000Z", "20261210T230000Z", "ORGANIZER:mailto:x@elsewhere.example", "ATTENDEE;PARTSTAT=TENTATIVE:mailto:b@example.com"),
		"acceptedx.ics": event("e12", "20261210T230000Z", "20261210T233000Z", "ORGANIZER:mailto:x@elsewhere.example", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:b@example.com"),
	} {
		expect(t, ts.put(bCal+name, body, "user: b"), http.StatusCreated)
	}
	req := crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nMETHOD:REQUEST\nBEGIN:VFREEBUSY\nUID:fb1\nDTSTAMP:20261201T000000Z\nDTSTART:20261210T000000Z\nDTEND:20261211T000000Z\nORGANIZER:mailto:a@example.com\nATTENDEE:mailto:b@example.com\nATTENDEE:mailto:nobody@example.com\nATTENDEE:mailto:c@example.net\nATTENDEE:mailto:x@elsewhere.example\nATTENDEE:mailto:a@example.com\nEND:VFREEBUSY\nEND:VCALENDAR\n")
	post := func(body string) string {
		return expect(t, ts.do(http.MethodPost, home+"outbox/", body, ctCal), http.StatusOK)
	}
	body := unfold(strings.ReplaceAll(post(req), "&#xD;", "\r"))
	mustContain(t, body,
		"<C:schedule-response", "<D:href>mailto:b@example.com</D:href></C:recipient><C:request-status>2.0;Success</C:request-status>",
		"<D:href>mailto:nobody@example.com</D:href></C:recipient><C:request-status>3.7;Invalid calendar user",
		"<D:href>mailto:c@example.net</D:href></C:recipient><C:request-status>5.3;No scheduling support for user",
		"<D:href>mailto:x@elsewhere.example</D:href></C:recipient><C:request-status>5.3;",
		"METHOD:REPLY", "UID:fb1",
		"FREEBUSY;FBTYPE=BUSY:20261210T070000Z/20261210T073000Z",
		"FREEBUSY;FBTYPE=BUSY:20261210T090000Z/20261210T103000Z", // two events merged
		"FREEBUSY;FBTYPE=BUSY-TENTATIVE:20261210T110000Z/20261210T120000Z",
		"FREEBUSY;FBTYPE=BUSY-TENTATIVE:20261210T190000Z/20261210T200000Z",
		"FREEBUSY;FBTYPE=BUSY-TENTATIVE:20261210T220000Z/20261210T230000Z",
		"FREEBUSY;FBTYPE=BUSY:20261210T230000Z/20261210T233000Z",
	)
	mustNotContain(t, body, "Secret", "20261210T130000Z/", "20261210T150000Z/", "20261210T170000Z/", "20261220T090000Z/", "20261210T210000Z/") // the event outside the range, not the reply's DTSTAMP, which is the day the test runs

	// The organizer must be the sender; the range is bounded; only free-busy requests are taken.
	mustContain(t, expect(t, ts.do(http.MethodPost, home+"outbox/", strings.Replace(req, "ORGANIZER:mailto:a@", "ORGANIZER:mailto:b@", 1), ctCal), http.StatusForbidden), "valid-organizer")
	mustContain(t, expect(t, ts.do(http.MethodPost, home+"outbox/", strings.Replace(req, "DTEND:20261211T000000Z", "DTEND:20281211T000000Z", 1), ctCal), http.StatusForbidden), "valid-scheduling-message")
	mustContain(t, expect(t, ts.do(http.MethodPost, home+"outbox/", strings.Replace(req, "METHOD:REQUEST", "METHOD:PUBLISH", 1), ctCal), http.StatusForbidden), "valid-scheduling-message")
	mustContain(t, expect(t, ts.do(http.MethodPost, home+"outbox/", meeting("m", "20261210T100000Z", "20261210T110000Z"), ctCal), http.StatusForbidden), "valid-scheduling-message")
	mustContain(t, expect(t, ts.do(http.MethodPost, home+"outbox/", "x", ctCal), http.StatusForbidden), "valid-calendar-data")
	expect(t, ts.do(http.MethodPost, defCal, req, ctCal), http.StatusMethodNotAllowed)

	// A transparent calendar is left out of the outbox's answer.
	expect(t, ts.do("PROPPATCH", bCal, `<D:propertyupdate xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><C:schedule-calendar-transp><C:transparent/></C:schedule-calendar-transp></D:prop></D:set></D:propertyupdate>`, "user: b"), http.StatusMultiStatus)
	mustNotContain(t, post(req), "FREEBUSY;")

	// free-busy-query on one calendar (RFC 4791 section 7.10) counts it all the same.
	body = expect(t, ts.do("REPORT", bCal, `<C:free-busy-query xmlns:C="urn:ietf:params:xml:ns:caldav"><C:time-range start="20261210T000000Z" end="20261211T000000Z"/></C:free-busy-query>`, "user: b", "Depth: 1"), http.StatusOK)
	mustContain(t, body, "BEGIN:VFREEBUSY", "FREEBUSY;FBTYPE=BUSY:20261210T090000Z/20261210T103000Z")
	mustNotContain(t, body, "Secret", "METHOD")
	expect(t, ts.do("REPORT", bCal, `<C:free-busy-query xmlns:C="urn:ietf:params:xml:ns:caldav"><C:time-range start="20261210T000000Z"/></C:free-busy-query>`, "user: b"), http.StatusBadRequest)
	expect(t, ts.do("REPORT", bCal, `<C:free-busy-query xmlns:C="urn:ietf:params:xml:ns:caldav"/>`, "user: b"), http.StatusBadRequest)
	expect(t, ts.do("REPORT", bCal, `<C:free-busy-query xmlns:C="urn:ietf:params:xml:ns:caldav"><C:time-range start="20261210T000000Z" end="20281211T000000Z"/></C:free-busy-query>`, "user: b"), http.StatusForbidden)
}
