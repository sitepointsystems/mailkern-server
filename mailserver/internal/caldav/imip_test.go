package caldav

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
)

// fakeMailer keeps what it is handed; fail makes it refuse.
type fakeMailer struct {
	mu   sync.Mutex
	got  []handed
	fail bool
}

type handed struct {
	from   Account
	sender string
	to     string
	mail   []byte
}

func (f *fakeMailer) HandITIP(from Account, sender, to string, mail []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("the sending path is down")
	}
	f.got = append(f.got, handed{from, sender, to, mail})
	return nil
}

// read is the iTIP object of the i-th mail handed over.
func (f *fakeMailer) read(t *testing.T, i int) *imip.Message {
	t.Helper()
	if i >= len(f.got) {
		t.Fatalf("%d mails, want at least %d", len(f.got), i+1)
	}
	m, err := imip.Read(bytes.NewReader(f.got[i].mail), int64(len(f.got[i].mail)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func newMailServer(t *testing.T) (*testServer, *fakeMailer) {
	ts := newTestServer(t, nil)
	m := &fakeMailer{}
	ts.srv.SetMailer(m)
	return ts, m
}

// incoming is an iTIP object as imip.Read gives it, from the mail's From.
func incoming(t *testing.T, from, obj string) *imip.Message {
	t.Helper()
	c, err := ical.Parse([]byte(obj))
	if err != nil {
		t.Fatal(err)
	}
	if err := ical.Validate(c); err != nil {
		t.Fatal(err)
	}
	return &imip.Message{Method: strings.ToUpper(c.Prop("METHOD").Value), Calendar: c, From: from, Size: len(obj)}
}

// outside is an object organized by org@elsewhere.example inviting b, with the method and extra lines.
func outside(method, uid string, extra ...string) string {
	lines := append([]string{"SUMMARY:Review", "ORGANIZER;CN=Org:mailto:org@elsewhere.example", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:org@elsewhere.example",
		"ATTENDEE;PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:b@example.com"}, extra...)
	return strings.Replace(event(uid, "20261214T090000Z", "20261214T100000Z", lines...), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:"+method, 1)
}

func receive(t *testing.T, ts *testServer, rcpt Account, from, obj string, trust imip.Trust) Outcome {
	t.Helper()
	out, err := ts.srv.ReceiveMail(Incoming{Recipient: rcpt, Message: incoming(t, from, obj), Trust: trust})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The organizer invites someone outside and someone of another tenant: each gets the invitation by mail, from the
// organizer's address, and the organizer's copy says 1.1; the colleague of the same tenant still gets it inside.
func TestInvitationsGoOutByMail(t *testing.T) {
	ts, mailer := newMailServer(t)
	expect(t, ts.put(defCal+"m1.ics", meeting("m1", "20261210T100000Z", "20261210T110000Z",
		"ATTENDEE:mailto:x@elsewhere.example", "ATTENDEE:mailto:c@example.net", "ATTENDEE:mailto:b@example.com", "ATTENDEE:mailto:nobody@example.com")), http.StatusCreated)
	_, org := only(t, stored(t, ts, accA, "calendar"))
	mustContain(t, unfold(org), "ATTENDEE;SCHEDULE-STATUS=1.1:mailto:x@elsewhere.example", "ATTENDEE;SCHEDULE-STATUS=1.1:mailto:c@example.net",
		"ATTENDEE;SCHEDULE-STATUS=1.2:mailto:b@example.com", "ATTENDEE;SCHEDULE-STATUS=3.7:mailto:nobody@example.com")
	if len(mailer.got) != 2 || mailer.got[0].to != "x@elsewhere.example" || mailer.got[1].to != "c@example.net" || mailer.got[0].from.Mailbox != accA.Mailbox || mailer.got[0].sender != accA.Address {
		t.Fatalf("handed: %+v", mailer.got)
	}
	m := mailer.read(t, 0)
	if m.Method != imip.MethodRequest || m.From != "a@example.com" {
		t.Fatalf("%+v", m)
	}
	data, _ := m.Calendar.Encode()
	mustNotContain(t, string(data), "SCHEDULE-STATUS", "SCHEDULE-AGENT")
	mustContain(t, string(mailer.got[0].mail), "Subject: Invitation: Planning")
	only(t, stored(t, ts, accB, "calendar"))

	// Taking the outside attendee off cancels by mail.
	expect(t, ts.put(defCal+"m1.ics", dropLine(unfold(org), "x@elsewhere.example")), http.StatusNoContent)
	if m := mailer.read(t, len(mailer.got)-1); m.Method != imip.MethodCancel || mailer.got[len(mailer.got)-1].to != "x@elsewhere.example" {
		t.Fatalf("%+v", m)
	}

	// The sending path refusing makes it 5.1.
	mailer.fail = true
	expect(t, ts.put(defCal+"m3.ics", meeting("m3", "20261211T100000Z", "20261211T110000Z", "ATTENDEE:mailto:y@elsewhere.example")), http.StatusCreated)
	_, m3 := only(t, filter(stored(t, ts, accA, "calendar"), "UID:m3"))
	mustContain(t, unfold(m3), "ATTENDEE;SCHEDULE-STATUS=5.1:mailto:y@elsewhere.example")
}

// Every message sent by mail names this server as the product that made it, not the program that made the event or
// the organizer's calendar (#2569).
func TestMessagesByMailHaveOurProdID(t *testing.T) {
	ts, mailer := newMailServer(t)
	check := func(n int, method string) {
		t.Helper()
		if len(mailer.got) != n {
			t.Fatalf("%s: %d mails, want %d", method, len(mailer.got), n)
		}
		m := mailer.read(t, n-1)
		p := m.Calendar.PropsNamed("PRODID")
		if m.Method != method || len(p) != 1 || p[0].Value != "-//Mailkern//CalDAV//EN" {
			t.Fatalf("%s: method %s, PRODID %+v", method, m.Method, p)
		}
	}

	expect(t, ts.put(defCal+"p1.ics", meeting("p1", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:x@elsewhere.example", "ATTENDEE:mailto:b@example.com")), http.StatusCreated)
	check(1, imip.MethodRequest)
	_, own := only(t, stored(t, ts, accA, "calendar"))
	mustContain(t, own, "PRODID:-//Example//Test//EN") // the organizer's own event keeps its program's
	expect(t, ts.put(defCal+"p1.ics", dropLine(unfold(own), "x@elsewhere.example")), http.StatusNoContent)
	check(2, imip.MethodCancel)

	if got := receive(t, ts, accB, "org@elsewhere.example", outside("REQUEST", "p2"), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	name, copyB := only(t, filter(stored(t, ts, accB, "calendar"), "UID:p2"))
	expect(t, ts.put("/dav/calendars/"+accB.Mailbox.ID+"/calendar/"+name, strings.Replace(unfold(copyB), "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1), "user: b"), http.StatusNoContent)
	check(3, imip.MethodReply)
}

func filter(m map[string]string, part string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if strings.Contains(v, part) {
			out[k] = v
		}
	}
	return out
}

// The owner's case: an invitation by mail from outside is in the calendar at once, waiting for an answer; the
// answer goes back by mail; an update keeps it; the organizer's cancellation removes it.
func TestInvitationByMailLandsInTheCalendar(t *testing.T) {
	ts, mailer := newMailServer(t)
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("REQUEST", "o1"), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	name, copyB := only(t, stored(t, ts, accB, "calendar"))
	copyB = unfold(copyB)
	mustContain(t, copyB, "UID:o1", "SUMMARY:Review", "ATTENDEE;PARTSTAT=NEEDS-ACTION;RSVP=TRUE:mailto:b@example.com") // never accepted for b
	mustNotContain(t, copyB, "METHOD", unverifiedProp)
	_, inB := only(t, stored(t, ts, accB, inboxName))
	mustContain(t, inB, "METHOD:REQUEST")

	// b accepts in its calendar program: the reply goes to the organizer by mail.
	pathB := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/" + name
	expect(t, ts.put(pathB, strings.Replace(copyB, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1), "user: b"), http.StatusNoContent)
	if len(mailer.got) != 1 || mailer.got[0].to != "org@elsewhere.example" || mailer.got[0].from.Mailbox != accB.Mailbox || mailer.got[0].sender != accB.Address {
		t.Fatalf("handed: %+v", mailer.got)
	}
	reply := mailer.read(t, 0)
	data, _ := reply.Calendar.Encode()
	mustContain(t, unfold(string(data)), "METHOD:REPLY", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:b@example.com")
	mustNotContain(t, unfold(string(data)), "ATTENDEE;PARTSTAT=ACCEPTED:mailto:org@elsewhere.example") // only b answers
	mustContain(t, string(mailer.got[0].mail), "Subject: Accepted: Review")
	_, copyB = only(t, stored(t, ts, accB, "calendar"))
	mustContain(t, unfold(copyB), "SCHEDULE-STATUS=1.1:mailto:org@elsewhere.example")

	// The organizer moves it: b's copy moves and keeps b's answer.
	moved := strings.Replace(outside("REQUEST", "o1", "SEQUENCE:1"), "DTSTART:20261214T090000Z", "DTSTART:20261214T080000Z", 1)
	if got := receive(t, ts, accB, "org@elsewhere.example", moved, imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	_, copyB = only(t, stored(t, ts, accB, "calendar"))
	mustContain(t, unfold(copyB), "DTSTART:20261214T080000Z", "PARTSTAT=ACCEPTED;RSVP=TRUE:mailto:b@example.com")

	// Someone else cannot cancel it, even with a proven address of their own as the organizer.
	other := strings.ReplaceAll(outside("CANCEL", "o1", "SEQUENCE:2"), "org@elsewhere.example", "mallory@elsewhere.example")
	if got := receive(t, ts, accB, "mallory@elsewhere.example", other, imip.TrustPass); got != Refused {
		t.Fatalf("outcome %s", got)
	}
	only(t, stored(t, ts, accB, "calendar"))

	// The organizer cancels: it is gone.
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("CANCEL", "o1", "SEQUENCE:2", "STATUS:CANCELLED"), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	if n := len(stored(t, ts, accB, "calendar")); n != 0 {
		t.Fatalf("%d objects after the cancellation", n)
	}
}

// An organizer the mail does not prove: the invitation is placed, marked, and cannot touch a proven copy.
func TestUnverifiedInvitationIsMarked(t *testing.T) {
	ts, _ := newMailServer(t)
	// From differs from the organizer
	if got := receive(t, ts, accB, "someone@elsewhere.example", outside("REQUEST", "u1", "DESCRIPTION:Agenda"), imip.TrustPass); got != AppliedUnverified {
		t.Fatalf("outcome %s", got)
	}
	_, copyB := only(t, stored(t, ts, accB, "calendar"))
	copyB = unfold(copyB)
	mustContain(t, copyB, unverifiedProp+":TRUE", "DESCRIPTION:Mailkern could not verify", `\n\nAgenda`, "PARTSTAT=NEEDS-ACTION")

	// No DMARC verdict: marked too; a later unverified update of a marked copy is taken, still marked.
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("REQUEST", "u2"), imip.TrustNone); got != AppliedUnverified {
		t.Fatalf("outcome %s", got)
	}
	upd := strings.Replace(outside("REQUEST", "u2", "SEQUENCE:1"), "SUMMARY:Review", "SUMMARY:Review moved", 1)
	if got := receive(t, ts, accB, "org@elsewhere.example", upd, imip.TrustNone); got != AppliedUnverified {
		t.Fatalf("outcome %s", got)
	}
	_, u2 := only(t, filter(stored(t, ts, accB, "calendar"), "UID:u2"))
	mustContain(t, unfold(u2), "SUMMARY:Review moved", unverifiedProp)
	// A proven update removes the mark; after that, unverified mail can neither change nor cancel it.
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("REQUEST", "u2", "SEQUENCE:2"), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	_, u2 = only(t, filter(stored(t, ts, accB, "calendar"), "UID:u2"))
	mustNotContain(t, u2, unverifiedProp, "could not verify")
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("CANCEL", "u2", "SEQUENCE:3"), imip.TrustFail); got != Refused {
		t.Fatalf("outcome %s", got)
	}
	if got := receive(t, ts, accB, "org@elsewhere.example", strings.Replace(outside("REQUEST", "u2", "SEQUENCE:3"), "SUMMARY:Review", "SUMMARY:Forged", 1), imip.TrustNone); got != Refused {
		t.Fatalf("outcome %s", got)
	}
	_, u2 = only(t, filter(stored(t, ts, accB, "calendar"), "UID:u2"))
	mustContain(t, u2, "SUMMARY:Review")
	mustNotContain(t, u2, "Forged")

	// The organizer's own X-MAILKERN- lines are never taken over.
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("REQUEST", "u3", unverifiedProp+":TRUE", "X-MAILKERN-OTHER:1"), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	_, u3 := only(t, filter(stored(t, ts, accB, "calendar"), "UID:u3"))
	mustNotContain(t, u3, "X-MAILKERN-")
}

// A local organizer's event gets answers by mail: from the attendee only, not when DMARC failed.
func TestRepliesByMail(t *testing.T) {
	ts, _ := newMailServer(t)
	expect(t, ts.put(defCal+"r1.ics", meeting("r1", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:x@elsewhere.example", "ATTENDEE:mailto:y@elsewhere.example")), http.StatusCreated)
	reply := func(who, ps string) string {
		return strings.Replace(event("r1", "20261210T100000Z", "20261210T110000Z", "ORGANIZER:mailto:a@example.com", "ATTENDEE;PARTSTAT="+ps+":mailto:"+who), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:REPLY", 1)
	}
	if got := receive(t, ts, accA, "x@elsewhere.example", reply("x@elsewhere.example", "TENTATIVE"), imip.TrustNone); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	_, org := only(t, stored(t, ts, accA, "calendar"))
	mustContain(t, unfold(org), "ATTENDEE;SCHEDULE-STATUS=1.1;PARTSTAT=TENTATIVE:mailto:x@elsewhere.example")

	for name, c := range map[string]struct {
		from, obj string
		trust     imip.Trust
	}{
		"from someone else": {"x@elsewhere.example", reply("y@elsewhere.example", "DECLINED"), imip.TrustPass},
		"DMARC failed":      {"y@elsewhere.example", reply("y@elsewhere.example", "DECLINED"), imip.TrustFail},
		"not an attendee":   {"z@elsewhere.example", reply("z@elsewhere.example", "ACCEPTED"), imip.TrustPass},
		"two attendees":     {"y@elsewhere.example", strings.Replace(reply("y@elsewhere.example", "DECLINED"), "END:VEVENT", "ATTENDEE;PARTSTAT=DECLINED:mailto:x@elsewhere.example\r\nEND:VEVENT", 1), imip.TrustPass},
		"another's event":   {"y@elsewhere.example", strings.Replace(reply("y@elsewhere.example", "DECLINED"), "ORGANIZER:mailto:a@example.com", "ORGANIZER:mailto:d@example.com", 1), imip.TrustPass},
	} {
		if got := receive(t, ts, accA, c.from, c.obj, c.trust); got != Refused {
			t.Errorf("%s: outcome %s", name, got)
		}
	}
	_, org = only(t, stored(t, ts, accA, "calendar"))
	mustNotContain(t, unfold(org), "DECLINED")
}

func TestReceiveMailLimits(t *testing.T) {
	ts, _ := newMailServer(t)
	many := []string{}
	for i := 0; i < ts.srv.cfg.MaxAttendees+1; i++ {
		many = append(many, "ATTENDEE:mailto:p"+strconv.Itoa(i)+"@elsewhere.example")
	}
	if got := receive(t, ts, accB, "org@elsewhere.example", outside("REQUEST", "l1", many...), imip.TrustPass); got != Refused {
		t.Fatalf("too many attendees: %s", got)
	}
	// The recipient's own event coming back, and a request that does not name the recipient and is not proven.
	own := strings.Replace(meeting("l2", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:x@elsewhere.example"), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:REQUEST", 1)
	if got := receive(t, ts, accA, "a@example.com", own, imip.TrustPass); got != Ignored {
		t.Fatalf("own event: %s", got)
	}
	if got := receive(t, ts, accD, "org@elsewhere.example", outside("REQUEST", "l3"), imip.TrustNone); got != Refused {
		t.Fatalf("not invited: %s", got)
	}
	if n := len(stored(t, ts, accB, "calendar")) + len(stored(t, ts, accD, "calendar")); n != 0 {
		t.Fatalf("%d objects placed", n)
	}
	if got, err := ts.srv.ReceiveMail(Incoming{Recipient: accB}); got != Ignored || err != nil {
		t.Fatalf("%s %v", got, err)
	}
}
