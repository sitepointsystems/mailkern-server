// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
)

const waitingB = "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:b@example.com"

// An invitation to an old address that forwards here is placed once, in the default calendar, waiting for an answer,
// and nothing is sent (#2510). Answered, it is one event, and it follows its organizer.
func TestAForwardedInvitationIsPlaced(t *testing.T) {
	ts, mailer := newMailServer(t)
	for range 2 { // offered again after a crash: the same
		send(t, ts, accB, toOld(outside("REQUEST", "p1")), imip.TrustPass, Applied)
		got := theCopy(t, ts, accB)
		mustContain(t, got, waitingB, oldAddress)
		mustNotContain(t, got, "METHOD", unverifiedProp)
		if strings.Count(got, "b@example.com") != 1 {
			t.Fatalf("the own line is doubled:\n%s", got)
		}
	}
	if len(mailer.got) != 0 {
		t.Fatalf("sent: %+v", mailer.got)
	}

	// the person accepts: the organizer gets the answer, and a second event with the same ID is not taken
	name, _ := only(t, stored(t, ts, accB, "calendar"))
	mine := strings.Replace(theCopy(t, ts, accB), "PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:b@", "PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:b@", 1)
	path := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/"
	expect(t, ts.put(path+name, mine, "user: b"), http.StatusNoContent)
	if len(mailer.got) != 1 || mailer.got[0].to != orgOutside || mailer.got[0].sender != accB.Address {
		t.Fatalf("handed: %+v", mailer.got)
	}
	if w := ts.put(path+"second.ics", mine, "user: b"); w.Code < 400 {
		t.Fatalf("a second event was taken: %d", w.Code)
	}

	send(t, ts, accB, moved(toOld(outside("REQUEST", "p1", "SEQUENCE:1"))), imip.TrustPass, Applied)
	mustContain(t, theCopy(t, ts, accB), "DTSTART:20261214T150000Z", "PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:b@example.com")
	send(t, ts, accB, toOld(outside("CANCEL", "p1", "SEQUENCE:2", "STATUS:CANCELLED")), imip.TrustPass, Applied)
	gone(t, ts, accB)
}

// The own line is the mailbox's own address, also when the mail came to an alias, and each occurrence has one.
func TestAPlacedInvitationNamesTheMailbox(t *testing.T) {
	ts, _ := newMailServer(t)
	inst := toOld(oneInstance("REQUEST", "p2", rid21))
	inst = inst[strings.Index(inst, "BEGIN:VEVENT"):strings.Index(inst, "END:VCALENDAR")]
	obj := strings.Replace(toOld(outside("REQUEST", "p2", weekly)), "END:VCALENDAR", inst+"END:VCALENDAR", 1)
	send(t, ts, accE, obj, imip.TrustPass, Applied)
	ev := events(theCopy(t, ts, accE))
	if len(ev) != 2 {
		t.Fatalf("%d events: %v", len(ev), ev)
	}
	for _, e := range ev {
		mustContain(t, e, "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:e@example.com")
		mustNotContain(t, e, "e.alias@example.com")
	}
}

// SIGN-5: one that is not proven, or that says it is list mail, is not placed. Naming the mailbox, it is as before.
func TestWhichForwardedInvitationsAreNotPlaced(t *testing.T) {
	ts, _ := newMailServer(t)
	obj := toOld(outside("REQUEST", "p3"))
	for _, trust := range []imip.Trust{imip.TrustNone, imip.TrustFail} {
		send(t, ts, accB, obj, trust, Refused)
	}
	if got := receive(t, ts, accB, "mallory@elsewhere.example", obj, imip.TrustPass); got != Refused {
		t.Fatalf("another sender: %s", got)
	}
	list := func(obj string, want Outcome) {
		t.Helper()
		m := incoming(t, orgOutside, obj)
		m.List = true
		if got, err := ts.srv.ReceiveMail(Incoming{Recipient: accB, Message: m, Trust: imip.TrustPass}); err != nil || got != want {
			t.Fatalf("list mail: %s %v, want %s", got, err, want)
		}
	}
	list(obj, Refused)
	gone(t, ts, accB)
	if n := len(stored(t, ts, accB, inboxName)); n != 0 {
		t.Fatalf("%d messages in the scheduling inbox", n)
	}

	// a list header does not hold back an invitation that names the mailbox, nor a change of a meeting that is there
	list(outside("REQUEST", "p4"), Applied)
	list(moved(toOld(outside("REQUEST", "p4", "SEQUENCE:1"))), Applied)
	mustContain(t, theCopy(t, ts, accB), "DTSTART:20261214T150000Z", waitingB)
}

// An invitation that was declined by deleting it and is then changed comes back, waiting for an answer.
func TestADeletedInvitationComesBackWhenChanged(t *testing.T) {
	ts, _ := newMailServer(t)
	send(t, ts, accB, toOld(outside("REQUEST", "p5")), imip.TrustPass, Applied)
	name, _ := only(t, stored(t, ts, accB, "calendar"))
	expect(t, ts.do(http.MethodDelete, "/dav/calendars/"+accB.Mailbox.ID+"/calendar/"+name, "", "user: b"), http.StatusNoContent)
	gone(t, ts, accB)
	send(t, ts, accB, moved(toOld(outside("REQUEST", "p5", "SEQUENCE:1"))), imip.TrustPass, Applied)
	mustContain(t, theCopy(t, ts, accB), "DTSTART:20261214T150000Z", waitingB)
}

// With the most attendees an object may have there is no room for the own line: an event that could not be answered
// is not placed.
func TestAPlacedInvitationCanBeAnswered(t *testing.T) {
	ts, _ := newMailServer(t)
	guests := func(n int) []string {
		var out []string
		for i := range n {
			out = append(out, "ATTENDEE:mailto:p"+strconv.Itoa(i)+"@elsewhere.example")
		}
		return out
	}
	room := ts.srv.cfg.MaxAttendees - 2 // the organizer and the old address
	send(t, ts, accB, toOld(outside("REQUEST", "p6", guests(room)...)), imip.TrustPass, Refused)
	send(t, ts, accB, toOld(outside("REQUEST", "p6", guests(room-1)...)), imip.TrustPass, Applied)
	name, _ := only(t, stored(t, ts, accB, "calendar"))
	mine := strings.Replace(theCopy(t, ts, accB), waitingB, strings.Replace(waitingB, "NEEDS-ACTION", "ACCEPTED", 1), 1)
	expect(t, ts.put("/dav/calendars/"+accB.Mailbox.ID+"/calendar/"+name, mine, "user: b"), http.StatusNoContent)
}
