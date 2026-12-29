package caldav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// FuzzDeliver: any scheduling message, as a request, a cancellation or a reply, is delivered or refused without
// a panic, and what it leaves in the recipient's calendar and inbox reads back: every calendar object a valid
// CalDAV resource. iMIP (M7.5b) feeds messages from mail into the same path, also unverified (the fourth case).
func FuzzDeliver(f *testing.F) {
	inv := meeting("m@example.com", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com", "RRULE:FREQ=DAILY;COUNT=3")
	f.Add(uint8(0), strings.Replace(inv, "VERSION:2.0", "VERSION:2.0\r\nMETHOD:REQUEST", 1))
	f.Add(uint8(1), strings.Replace(inv, "VERSION:2.0", "VERSION:2.0\r\nMETHOD:CANCEL", 1))
	f.Add(uint8(1), strings.Replace(strings.Replace(inv, "VERSION:2.0", "VERSION:2.0\r\nMETHOD:CANCEL", 1), "RRULE:FREQ=DAILY;COUNT=3", "RECURRENCE-ID:20261211T100000Z", 1))
	f.Add(uint8(2), strings.Replace(event("m@example.com", "20261210T100000Z", "20261210T110000Z", "ORGANIZER:mailto:b@example.com", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:a@example.com"), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:REPLY", 1))
	f.Add(uint8(4), strings.Replace(strings.Replace(inv, "mailto:b@", "mailto:old@", 1), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:REQUEST", 1))
	ts := newTestServer(f, nil)
	f.Fuzz(func(t *testing.T, method uint8, body string) {
		ts.t = t
		msg, err := ical.Parse([]byte(body))
		if err != nil || ical.Validate(msg) != nil {
			return
		}
		m := &outgoing{method: []string{"REQUEST", "CANCEL", "REPLY", "REQUEST"}[method%4], to: "b@example.com", msg: msg}
		m.byMail = method&4 != 0 || method%4 == 3 // by mail also what does not name b, and only what is not older (#2509)
		_ = ts.srv.deliver(accB, selfAddress(accA), m, method%4 == 3)
		for _, cal := range []string{"calendar", inboxName} {
			for name, data := range stored(t, ts, accB, cal) {
				c, err := ical.Parse([]byte(data))
				if err != nil || ical.Validate(c) != nil {
					t.Fatalf("%s/%s does not read back: %v", cal, name, err)
				}
				if cal == inboxName {
					continue
				}
				if _, _, err := checkResource(c, supportedComps); err != nil {
					t.Fatalf("%s is not a valid resource: %v", name, err)
				}
			}
		}
	})
}

// FuzzFreeBusy: any free-busy request is answered or refused with a 4xx, never a 5xx, and an answer never holds
// more of an event than its time.
func FuzzFreeBusy(f *testing.F) {
	req := crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nMETHOD:REQUEST\nBEGIN:VFREEBUSY\nUID:fb1\nDTSTAMP:20261201T000000Z\nDTSTART:20261210T000000Z\nDTEND:20261211T000000Z\nORGANIZER:mailto:a@example.com\nATTENDEE:mailto:b@example.com\nATTENDEE:mailto:a@example.com\nEND:VFREEBUSY\nEND:VCALENDAR\n")
	f.Add(req)
	f.Add(strings.Replace(req, "DTEND:20261211T000000Z", "DTEND:20271211T000000Z", 1))
	ts := newTestServer(f, nil)
	bCal := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/"
	expect(f, ts.put(bCal+"s.ics", event("s", "20261210T090000Z", "20261210T100000Z", "SUMMARY:Secret", "LOCATION:Hidden", "RRULE:FREQ=HOURLY;INTERVAL=3"), "user: b"), http.StatusCreated)
	f.Fuzz(func(t *testing.T, body string) {
		ts.t = t
		w := ts.do(http.MethodPost, home+"outbox/", body, ctCal)
		if w.Code >= 500 {
			t.Fatalf("POST: %d %s", w.Code, w.Body.String())
		}
		leaked := strings.Contains(w.Body.String(), "Secret") || strings.Contains(w.Body.String(), "Hidden")
		if w.Code == http.StatusOK && leaked && !strings.Contains(body, "Secret") && !strings.Contains(body, "Hidden") {
			t.Fatal("the answer tells more than busy time")
		}
	})
}
