// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
)

const (
	oldAddress = "old@forwarded.example"
	myAlarm    = "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT15M\r\nDESCRIPTION:Mine\r\nEND:VALARM\r\nEND:VEVENT"
	mineOnB    = "ATTENDEE;PARTSTAT=ACCEPTED:mailto:b@example.com"
)

// toOld is a message of the organizer outside that names the old address in the place of b's.
func toOld(obj string) string { return strings.ReplaceAll(obj, "b@example.com", oldAddress) }

// at is obj written at the time stamp given.
func at(obj, stamp string) string {
	return strings.ReplaceAll(obj, "DTSTAMP:20261201T000000Z", "DTSTAMP:"+stamp)
}

func moved(obj string) string {
	return strings.NewReplacer("DTSTART:20261214T09", "DTSTART:20261214T15", "DTEND:20261214T10", "DTEND:20261214T16").Replace(obj)
}

// join puts the meeting obj, an invitation to the old address, into acc's calendar as the phone does when the person
// accepts it: with the lines given for the person, and an alarm.
func join(t *testing.T, ts *testServer, user string, acc Account, obj string, lines ...string) {
	t.Helper()
	obj = strings.Replace(dropLine(obj, "METHOD:"), "END:VEVENT", strings.Join(append(lines, myAlarm), "\r\n"), 1)
	expect(t, ts.put("/dav/calendars/"+acc.Mailbox.ID+"/calendar/joined.ics", obj, "user: "+user), http.StatusCreated)
}

func send(t *testing.T, ts *testServer, rcpt Account, obj string, trust imip.Trust, want Outcome) {
	t.Helper()
	if got := receive(t, ts, rcpt, orgOutside, obj, trust); got != want {
		t.Fatalf("outcome %s, want %s, of:\n%s", got, want, obj)
	}
}

func theCopy(t *testing.T, ts *testServer, acc Account) string {
	t.Helper()
	_, obj := only(t, stored(t, ts, acc, "calendar"))
	return unfold(obj)
}

func gone(t *testing.T, ts *testServer, acc Account) {
	t.Helper()
	if m := stored(t, ts, acc, "calendar"); len(m) != 0 {
		t.Fatalf("still in the calendar: %v", m)
	}
}

// A joined meeting follows its organizer: a new time and the cancellation; the own line, answer and alarm stay.
func TestAJoinedMeetingFollowsItsOrganizer(t *testing.T) {
	ts, _ := newMailServer(t)
	join(t, ts, "b", accB, toOld(outside("REQUEST", "j1")), mineOnB)
	upd := strings.Replace(moved(toOld(outside("REQUEST", "j1", "SEQUENCE:1"))), "END:VEVENT", "BEGIN:VALARM\r\nACTION:DISPLAY\r\nTRIGGER:-PT5M\r\nDESCRIPTION:Theirs\r\nEND:VALARM\r\nEND:VEVENT", 1)
	for range 2 { // offered again after a crash: the same
		send(t, ts, accB, upd, imip.TrustPass, Applied)
		got := theCopy(t, ts, accB)
		mustContain(t, got, "DTSTART:20261214T150000Z", mineOnB, "TRIGGER:-PT15M", oldAddress)
		mustNotContain(t, got, "Theirs", "METHOD")
		if strings.Count(got, "BEGIN:VALARM") != 1 || strings.Count(got, mineOnB) != 1 {
			t.Fatalf("doubled:\n%s", got)
		}
	}
	send(t, ts, accB, toOld(outside("CANCEL", "j1", "SEQUENCE:2", "STATUS:CANCELLED")), imip.TrustPass, Applied)
	gone(t, ts, accB)
}

// One occurrence of a joined series is moved, then cancelled; the series, its answer and its alarm stay.
func TestAJoinedSeriesFollowsOneOccurrence(t *testing.T) {
	ts, _ := newMailServer(t)
	join(t, ts, "b", accB, toOld(outside("REQUEST", "j2", weekly)), mineOnB)
	send(t, ts, accB, toOld(oneInstance("REQUEST", "j2", rid21, "SEQUENCE:1")), imip.TrustPass, Applied)
	ev := events(theCopy(t, ts, accB))
	if len(ev) != 2 {
		t.Fatalf("%d events: %v", len(ev), ev)
	}
	mustContain(t, ev[0], weekly, mineOnB, "TRIGGER:-PT15M", "DTSTART:20261214T090000Z")
	mustContain(t, ev[1], rid21, "DTSTART:20261221T120000Z", mineOnB, "TRIGGER:-PT15M")

	send(t, ts, accB, toOld(oneInstance("CANCEL", "j2", rid21, "SEQUENCE:2", "STATUS:CANCELLED")), imip.TrustPass, Applied)
	ev = events(theCopy(t, ts, accB))
	if len(ev) != 1 {
		t.Fatalf("%d events: %v", len(ev), ev)
	}
	mustContain(t, ev[0], "EXDATE:20261221T090000Z", mineOnB, "TRIGGER:-PT15M")
	// an occurrence that is not in the calendar does not come back by itself
	send(t, ts, accB, toOld(oneInstance("REQUEST", "j2", rid21, "SEQUENCE:3")), imip.TrustPass, Refused)
	if now := events(theCopy(t, ts, accB)); len(now) != 1 {
		t.Fatalf("the occurrence is back: %v", now)
	}
}

// Someone who joined one occurrence only follows that one: the series and its other occurrences stay out.
func TestAJoinedOccurrenceBringsNoSeries(t *testing.T) {
	ts, _ := newMailServer(t)
	join(t, ts, "b", accB, toOld(oneInstance("REQUEST", "j3", rid21)), mineOnB)
	before := theCopy(t, ts, accB)
	send(t, ts, accB, toOld(outside("REQUEST", "j3", weekly, "SEQUENCE:1")), imip.TrustPass, Refused)
	send(t, ts, accB, toOld(oneInstance("REQUEST", "j3", "RECURRENCE-ID:20261228T090000Z", "SEQUENCE:1")), imip.TrustPass, Refused)
	if now := theCopy(t, ts, accB); now != before {
		t.Fatalf("changed:\n%s", now)
	}
	// the series and that occurrence in one message: the occurrence only
	both := toOld(outside("REQUEST", "j3", weekly, "SEQUENCE:2"))
	inst := strings.Replace(toOld(oneInstance("REQUEST", "j3", rid21, "SEQUENCE:2")), "SUMMARY:Review", "SUMMARY:Review moved", 1)
	inst = inst[strings.Index(inst, "BEGIN:VEVENT"):strings.Index(inst, "END:VCALENDAR")]
	send(t, ts, accB, strings.Replace(both, "END:VCALENDAR", inst+"END:VCALENDAR", 1), imip.TrustPass, Applied)
	ev := events(theCopy(t, ts, accB))
	if len(ev) != 1 {
		t.Fatalf("%d events: %v", len(ev), ev)
	}
	mustContain(t, ev[0], "SUMMARY:Review moved", rid21, mineOnB)
}

// SIGN-5: what is not proven to come from the copy's organizer changes and cancels nothing, also not in a copy that is
// itself marked unverified.
func TestUnprovenMailLeavesAJoinedMeeting(t *testing.T) {
	ts, _ := newMailServer(t)
	join(t, ts, "b", accB, toOld(outside("REQUEST", "j4")), mineOnB)
	before := theCopy(t, ts, accB)
	change := moved(toOld(outside("REQUEST", "j4", "SEQUENCE:1")))
	cancel := toOld(outside("CANCEL", "j4", "SEQUENCE:1", "STATUS:CANCELLED"))
	const other = "mallory@elsewhere.example"
	for _, obj := range []string{change, cancel} {
		for name, c := range map[string]struct {
			from, obj string
			trust     imip.Trust
		}{
			"DMARC none":        {orgOutside, obj, imip.TrustNone},
			"DMARC failed":      {orgOutside, obj, imip.TrustFail},
			"another sender":    {other, obj, imip.TrustPass},
			"another organizer": {other, strings.ReplaceAll(obj, orgOutside, other), imip.TrustPass},
		} {
			if got := receive(t, ts, accB, c.from, c.obj, c.trust); got != Refused {
				t.Errorf("%s: outcome %s", name, got)
			}
		}
	}
	// a cancellation that only takes someone else off the meeting
	send(t, ts, accB, toOld(outside("CANCEL", "j4", "SEQUENCE:1")), imip.TrustPass, Refused)
	if now := theCopy(t, ts, accB); now != before {
		t.Fatalf("changed:\n%s", now)
	}

	ts, _ = newMailServer(t)
	send(t, ts, accB, outside("REQUEST", "j5"), imip.TrustNone, AppliedUnverified)
	before = theCopy(t, ts, accB)
	send(t, ts, accB, moved(toOld(outside("REQUEST", "j5", "SEQUENCE:1"))), imip.TrustNone, Refused)
	send(t, ts, accB, toOld(outside("CANCEL", "j5", "SEQUENCE:1", "STATUS:CANCELLED")), imip.TrustNone, Refused)
	if now := theCopy(t, ts, accB); now != before {
		t.Fatalf("a marked copy changed:\n%s", now)
	}
}

// A mailbox is known by all its addresses, whichever the mail came to, and an answer given as one of them stays when
// the organizer names another.
func TestChangesReachAMailboxThroughItsAlias(t *testing.T) {
	ts, _ := newMailServer(t)
	mine := "ATTENDEE;PARTSTAT=ACCEPTED:mailto:e@example.com"
	join(t, ts, "e", accE, toOld(outside("REQUEST", "k1")), mine)
	send(t, ts, accE, moved(toOld(outside("REQUEST", "k1", "SEQUENCE:1"))), imip.TrustPass, Applied)
	mustContain(t, theCopy(t, ts, accE), "DTSTART:20261214T150000Z", mine)
	send(t, ts, accE, strings.Replace(toAlias("REQUEST", "k1"), "END:VEVENT", "SEQUENCE:2\r\nEND:VEVENT", 1), imip.TrustPass, Applied)
	mustContain(t, theCopy(t, ts, accE), "DTSTART:20261214T090000Z", "PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:e.alias@example.com")
	send(t, ts, accE, strings.Replace(toAlias("CANCEL", "k1"), "END:VEVENT", "SEQUENCE:3\r\nEND:VEVENT", 1), imip.TrustPass, Applied)
	gone(t, ts, accE)

	// an invitation that names both is accepted for neither
	both := strings.Replace(toAlias("REQUEST", "k2"), "END:VEVENT", mine+"\r\nEND:VEVENT", 1)
	send(t, ts, accE, both, imip.TrustPass, Applied)
	if got := theCopy(t, ts, accE); strings.Count(got, "PARTSTAT=NEEDS-ACTION") != 2 {
		t.Fatalf("answered for the person:\n%s", got)
	}

	// while the mailbox's addresses are not known, only a message that names the one it came to is taken
	in := Incoming{Recipient: Account{Address: "e.alias@example.com", Mailbox: accE.Mailbox}, Partial: true, Trust: imip.TrustPass,
		Message: incoming(t, orgOutside, moved(toOld(outside("REQUEST", "k2", "SEQUENCE:1"))))}
	if got, err := ts.srv.ReceiveMail(in); err != nil || got != Refused {
		t.Fatalf("%s %v", got, err)
	}
	in.Message = incoming(t, orgOutside, moved(strings.Replace(both, "END:VEVENT", "SEQUENCE:1\r\nEND:VEVENT", 1)))
	if got, err := ts.srv.ReceiveMail(in); err != nil || got != Applied {
		t.Fatalf("%s %v", got, err)
	}
}

// A meeting added without an answer has no line of the person's: it follows the organizer and gets none.
func TestACopyWithoutAnOwnLineGetsNone(t *testing.T) {
	ts, _ := newMailServer(t)
	join(t, ts, "b", accB, toOld(outside("REQUEST", "n1")))
	send(t, ts, accB, moved(toOld(outside("REQUEST", "n1", "SEQUENCE:1"))), imip.TrustPass, Applied)
	got := theCopy(t, ts, accB)
	mustContain(t, got, "DTSTART:20261214T150000Z", "TRIGGER:-PT15M")
	mustNotContain(t, got, "b@example.com")
	send(t, ts, accB, toOld(outside("CANCEL", "n1", "SEQUENCE:2", "STATUS:CANCELLED")), imip.TrustPass, Applied)
	gone(t, ts, accB)
}

// An older change or cancellation, late or sent again, changes nothing: by its SEQUENCE, or by its time stamp when that
// is the same; for a joined meeting and for a normal one. It is not in the scheduling inbox either.
func TestAnOlderMessageChangesNothing(t *testing.T) {
	for name, names := range map[string]func(string) string{"joined": toOld, "invited": func(s string) string { return s }} {
		t.Run(name, func(t *testing.T) {
			ts, _ := newMailServer(t)
			now := at(moved(names(outside("REQUEST", "a1", "SEQUENCE:3"))), "20261203T000000Z")
			if name == "joined" {
				join(t, ts, "b", accB, names(outside("REQUEST", "a1")), mineOnB)
			}
			send(t, ts, accB, now, imip.TrustPass, Applied)
			before, items := theCopy(t, ts, accB), len(stored(t, ts, accB, inboxName))
			for _, method := range []string{"REQUEST", "CANCEL"} {
				send(t, ts, accB, at(names(outside(method, "a1", "SEQUENCE:2", "STATUS:CANCELLED")), "20261204T000000Z"), imip.TrustPass, Ignored)
				send(t, ts, accB, at(names(outside(method, "a1", "STATUS:CANCELLED")), "20261204T000000Z"), imip.TrustPass, Ignored)
				send(t, ts, accB, at(names(outside(method, "a1", "SEQUENCE:3", "STATUS:CANCELLED")), "20261202T235959Z"), imip.TrustPass, Ignored)
			}
			if got := theCopy(t, ts, accB); got != before {
				t.Fatalf("changed by an older message:\n%s", got)
			}
			if n := len(stored(t, ts, accB, inboxName)); n != items {
				t.Fatalf("%d messages in the scheduling inbox, want %d", n, items)
			}
			send(t, ts, accB, at(names(outside("CANCEL", "a1", "SEQUENCE:3", "STATUS:CANCELLED")), "20261203T000001Z"), imip.TrustPass, Applied)
			gone(t, ts, accB)
		})
	}
}

// The same for the occurrences of a series, each by its own version.
func TestAnOlderOccurrenceChangesNothing(t *testing.T) {
	ts, _ := acceptedSeries(t, "a2")
	const rid28 = "RECURRENCE-ID:20261228T090000Z"
	send(t, ts, accB, at(oneInstance("REQUEST", "a2", rid21, "SEQUENCE:2"), "20261205T000000Z"), imip.TrustPass, Applied)
	send(t, ts, accB, at(oneInstance("CANCEL", "a2", rid28, "SEQUENCE:2"), "20261205T000000Z"), imip.TrustPass, Applied)
	before := theCopy(t, ts, accB)
	unchanged := func() {
		t.Helper()
		if got := theCopy(t, ts, accB); got != before {
			t.Fatalf("changed by an older message:\n%s", got)
		}
	}
	send(t, ts, accB, at(oneInstance("REQUEST", "a2", rid21, "SEQUENCE:1"), "20261206T000000Z"), imip.TrustPass, Ignored)
	send(t, ts, accB, at(oneInstance("CANCEL", "a2", rid21, "SEQUENCE:2"), "20261204T000000Z"), imip.TrustPass, Ignored)
	// a change from before the cancellation does not bring the occurrence back, though the series' SEQUENCE is lower
	send(t, ts, accB, at(oneInstance("REQUEST", "a2", rid28, "SEQUENCE:1"), "20261204T000000Z"), imip.TrustPass, Ignored)
	unchanged()

	// an update of the series from before the change of the occurrence arrives late: the occurrence stays changed
	late := strings.Replace(at(outside("REQUEST", "a2", weekly, "SEQUENCE:1"), "20261204T000000Z"), "SUMMARY:Review", "SUMMARY:Review of all", 1)
	send(t, ts, accB, late, imip.TrustPass, Applied)
	ev := theSeries(t, ts, 1)
	mustContain(t, ev[0], "SUMMARY:Review of all")
	mustContain(t, ev[1], rid21, "DTSTART:20261221T120000Z", "SEQUENCE:2")

	// in one message, the older part is left out and the newer one applied
	two := at(oneInstance("REQUEST", "a2", "RECURRENCE-ID:20270104T090000Z", "SEQUENCE:3"), "20261207T000000Z")
	inst := at(oneInstance("REQUEST", "a2", rid21, "SEQUENCE:1"), "20261203T000000Z")
	inst = strings.Replace(inst[strings.Index(inst, "BEGIN:VEVENT"):strings.Index(inst, "END:VCALENDAR")], "SUMMARY:Review", "SUMMARY:Stale", 1)
	send(t, ts, accB, strings.Replace(two, "END:VCALENDAR", inst+"END:VCALENDAR", 1), imip.TrustPass, Applied)
	theSeries(t, ts, 2)
	mustNotContain(t, theCopy(t, ts, accB), "Stale")
}

// A made-up SEQUENCE in unproven mail does not keep the organizer's own mail out.
func TestAnUnprovenSequenceHoldsNothingBack(t *testing.T) {
	ts, _ := newMailServer(t)
	send(t, ts, accB, at(outside("REQUEST", "a3", "SEQUENCE:2147483647"), "20301201T000000Z"), imip.TrustNone, AppliedUnverified)
	send(t, ts, accB, outside("REQUEST", "a3"), imip.TrustPass, Applied)
	got := theCopy(t, ts, accB)
	mustNotContain(t, got, unverifiedProp, "SEQUENCE:2147483647")
	// among unproven mail the age counts as elsewhere
	send(t, ts, accB, outside("REQUEST", "a4", "SEQUENCE:2"), imip.TrustNone, AppliedUnverified)
	send(t, ts, accB, outside("REQUEST", "a4", "SEQUENCE:1"), imip.TrustNone, Ignored)
}

// A change of a meeting that is not in the calendar puts nothing there.
func TestAChangeOfAMeetingNotInTheCalendar(t *testing.T) {
	ts, _ := newMailServer(t)
	for _, obj := range []string{
		toOld(outside("REQUEST", "x1", "SEQUENCE:1")), toOld(oneInstance("REQUEST", "x1", rid21, "SEQUENCE:1")),
		toOld(outside("CANCEL", "x1", "SEQUENCE:1", "STATUS:CANCELLED")),
	} {
		send(t, ts, accB, obj, imip.TrustPass, Refused)
	}
	gone(t, ts, accB)
}
