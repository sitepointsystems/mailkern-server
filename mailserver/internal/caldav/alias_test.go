// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
)

// toAlias is an invitation from outside sent to e's alias, with the method and uid.
func toAlias(method, uid string) string {
	return strings.ReplaceAll(outside(method, uid), "b@example.com", "e.alias@example.com")
}

var aliasNow = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix()

// An invitation by mail to an alias waits for the account's answer; the answer from a calendar program goes to the
// organizer from the alias the invitation named, with that alias as the attendee; the account's views read the
// answer on the alias.
func TestAnInvitationToAnAliasIsAnsweredFromTheAlias(t *testing.T) {
	ts, mailer := newMailServer(t)
	// delivery names the account by the address the mail came to
	if got := receive(t, ts, Account{Address: "e.alias@example.com", Mailbox: accE.Mailbox}, "org@elsewhere.example", toAlias("REQUEST", "al1"), imip.TrustPass); got != Applied {
		t.Fatalf("outcome %s", got)
	}
	inv, err := ts.srv.Invitations(accE, aliasNow)
	if err != nil || len(inv.Invitations) != 1 || inv.Invitations[0].Partstat != "NEEDS-ACTION" || inv.Invitations[0].Role != "attendee" {
		t.Fatalf("invitations %+v %v", inv, err)
	}

	name, copyE := only(t, stored(t, ts, accE, "calendar"))
	copyE = unfold(copyE)
	path := "/dav/calendars/" + accE.Mailbox.ID + "/calendar/" + name
	expect(t, ts.put(path, strings.Replace(copyE, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1), "user: e"), http.StatusNoContent)
	if len(mailer.got) != 1 || mailer.got[0].to != "org@elsewhere.example" || mailer.got[0].sender != "e.alias@example.com" {
		t.Fatalf("handed: %+v", mailer.got)
	}
	reply := mailer.read(t, 0)
	data, _ := reply.Calendar.Encode()
	if reply.From != "e.alias@example.com" {
		t.Fatalf("the reply's From %q", reply.From)
	}
	mustContain(t, unfold(string(data)), "METHOD:REPLY", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:e.alias@example.com")
	mustNotContain(t, unfold(string(data)), "mailto:e@example.com")

	ev, err := ts.srv.Event(accE, inv.Invitations[0].Calendar, inv.Invitations[0].Event.Event)
	if err != nil || ev.Partstat != "ACCEPTED" {
		t.Fatalf("event %+v %v", ev, err)
	}
	if inv, err := ts.srv.Invitations(accE, aliasNow); err != nil || len(inv.Invitations) != 0 {
		t.Fatalf("still waiting: %+v %v", inv, err)
	}
}

// Answer, as JMAP and the phone's answer use it, sets the answer on the alias and replies from it.
func TestAnswerOnAnAlias(t *testing.T) {
	ts, mailer := newMailServer(t)
	receive(t, ts, Account{Address: "e.alias@example.com", Mailbox: accE.Mailbox}, "org@elsewhere.example", toAlias("REQUEST", "al2"), imip.TrustPass)
	inv, err := ts.srv.Invitations(accE, aliasNow)
	if err != nil || len(inv.Invitations) != 1 {
		t.Fatalf("invitations %+v %v", inv, err)
	}
	got, err := ts.srv.Answer(accE, inv.Invitations[0].Calendar, inv.Invitations[0].Event.Event, "DECLINED", "")
	if err != nil || got.RepliedTo != "org@elsewhere.example" || got.Event.Partstat != "DECLINED" {
		t.Fatalf("answer %+v %v", got, err)
	}
	if len(mailer.got) != 1 || mailer.got[0].sender != "e.alias@example.com" {
		t.Fatalf("handed: %+v", mailer.got)
	}
	_, copyE := only(t, stored(t, ts, accE, "calendar"))
	mustContain(t, unfold(copyE), "PARTSTAT=DECLINED;RSVP=TRUE:mailto:e.alias@example.com")
}

// Inside the server: a colleague invites e by its alias; e's answer reaches the organizer's copy, on the alias,
// though the reply comes from the same mailbox as e's own address.
func TestAnAliasAnswersAColleagueInsideTheServer(t *testing.T) {
	ts, mailer := newMailServer(t)
	expect(t, ts.put(defCal+"in1.ics", meeting("in1", "20261214T090000Z", "20261214T100000Z", "ATTENDEE;RSVP=TRUE:mailto:e.alias@example.com")), http.StatusCreated)
	_, org := only(t, stored(t, ts, accA, "calendar"))
	mustContain(t, unfold(org), "SCHEDULE-STATUS=1.2:mailto:e.alias@example.com")
	inv, err := ts.srv.Invitations(accE, aliasNow)
	if err != nil || len(inv.Invitations) != 1 {
		t.Fatalf("invitations %+v %v", inv, err)
	}
	got, err := ts.srv.Answer(accE, inv.Invitations[0].Calendar, inv.Invitations[0].Event.Event, "ACCEPTED", "")
	if err != nil || got.RepliedTo != "a@example.com" {
		t.Fatalf("answer %+v %v", got, err)
	}
	_, org = only(t, stored(t, ts, accA, "calendar"))
	mustContain(t, unfold(org), "PARTSTAT=ACCEPTED:mailto:e.alias@example.com")
	_, copyE := only(t, stored(t, ts, accE, "calendar"))
	mustContain(t, unfold(copyE), "SCHEDULE-STATUS=1.2:mailto:a@example.com")
	if len(mailer.got) != 0 {
		t.Fatalf("mail left the server: %+v", mailer.got)
	}
}
