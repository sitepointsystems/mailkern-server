package delivery

import (
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

type invitationOffers struct {
	mu  sync.Mutex
	got []Invitation
}

func (o *invitationOffers) Offer(inv Invitation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, inv)
}

const invitationMail = "From: Sender <Sender@example.org>\r\nTo: one@example.com\r\nSubject: Invitation: Review\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: text/calendar; charset=utf-8; method=REQUEST\r\n\r\n" +
	"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:i1\r\nDTSTAMP:20261201T000000Z\r\n" +
	"DTSTART:20261214T090000Z\r\nSUMMARY:Review\r\nORGANIZER:mailto:sender@example.org\r\nATTENDEE:mailto:one@example.com\r\nATTENDEE:mailto:two@example.com\r\n" +
	"END:VEVENT\r\nEND:VCALENDAR\r\n"

// M7.5b: an invitation stored into two Inboxes is read once and offered for each copy, with the address it came
// to and the trust its From earned; mail put in Junk or held is not offered, nor is mail without one.
func TestTheDeliveryOffersInvitations(t *testing.T) {
	e := setup(t)
	o := &invitationOffers{}
	e.agent.SetInvitations(o)
	// an authenticated submission by the From address: proven
	e.putWith(t, invitationMail, func(se *smtpd.Envelope) { se.Auth = "sender@example.org" }, rcpt("One@example.com"), rcpt("two@example.com"))
	// from outside without a DMARC verdict
	e.put(t, invitationMail, rcpt("one@example.com"))
	e.put(t, msg, rcpt("one@example.com"))
	for _, outcome := range []spam.Outcome{spam.Tag, spam.Quarantine} {
		e.putWith(t, invitationMail, func(se *smtpd.Envelope) {
			se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 100}, Outcome: outcome}
		}, rcpt("one@example.com"))
	}
	if n := e.agent.RunOnce(); n != 5 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if len(o.got) != 3 {
		t.Fatalf("%d offers: %+v", len(o.got), o.got)
	}
	// the spool's order within one instant is not fixed: the offers are compared as a set
	type key struct {
		rcpt  string
		mb    string
		trust imip.Trust
	}
	got := map[key]int{}
	byTrace := map[string][]Invitation{}
	for i, g := range o.got {
		if g.Message == nil || g.Message.Method != imip.MethodRequest || g.Message.From != "sender@example.org" || g.TraceID == "" {
			t.Fatalf("offer %d: %+v", i, g)
		}
		got[key{g.Recipient, g.Mailbox.ID, g.Trust}]++
		byTrace[g.TraceID] = append(byTrace[g.TraceID], g)
	}
	want := map[key]int{{"one@example.com", one.ID, imip.TrustPass}: 1, {"two@example.com", two.ID, imip.TrustPass}: 1, {"one@example.com", one.ID, imip.TrustNone}: 1}
	for k, n := range want {
		if got[k] != n {
			t.Fatalf("offers %+v, want %+v", got, want)
		}
	}
	for _, offers := range byTrace {
		if len(offers) == 2 && offers[0].Message != offers[1].Message {
			t.Fatal("the offers of one message are not of one reading")
		}
	}
	// the mail itself is stored as it came
	stored := e.mailbox(t, one)
	if len(stored) < 3 || !strings.Contains(stored[0]+stored[1]+stored[2], "METHOD:REQUEST") {
		t.Fatal("the invitation mail is not in the mailbox")
	}
}
