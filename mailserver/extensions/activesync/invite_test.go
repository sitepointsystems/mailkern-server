// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// An invitation accepted on a phone is in the calendar here too, whichever way the phone answers (#2486).

const (
	inviteUID = "invite-1@example.org"
	aliasAddr = "alias@mail.example.com"
	otherAddr = "marker-me@elsewhere.example.net" // forwards to the mailbox, which does not know it
)

// inviteICS is an invitation by boss@example.org to attendee, or the reply of attendee; extra are more lines of the event.
func inviteICS(method, attendee, partstat string, extra ...string) string {
	lines := []string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Example//Test//EN"}
	if method != "" {
		lines = append(lines, "METHOD:"+method)
	}
	lines = append(lines, "BEGIN:VEVENT", "UID:"+inviteUID, "DTSTAMP:20261201T090000Z", "DTSTART:20270111T090000Z", "DTEND:20270111T100000Z",
		"SUMMARY:Marker-meeting", "ORGANIZER;CN=Boss:mailto:boss@example.org")
	if method != "REPLY" {
		lines = append(lines, "ATTENDEE;CN=Boss;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:boss@example.org")
	}
	lines = append(lines, "ATTENDEE;CN=Me;PARTSTAT="+partstat+";ROLE=REQ-PARTICIPANT:mailto:"+attendee, "SEQUENCE:0")
	lines = append(append(lines, extra...), "END:VEVENT", "END:VCALENDAR", "")
	return strings.Join(lines, "\r\n")
}

// calendarMail is a mail that carries ics, from and to these addresses.
func calendarMail(from, to, method, ics string) string {
	return strings.NewReplacer("From: news@example.com", "From: "+from, "To: phone@mail.example.com", "To: "+to).Replace(
		structured("Marker-meeting", `multipart/alternative; boundary="m"`, parts("m", textPart+"Marker-text",
			"Content-Type: text/calendar; charset=utf-8; method="+method+"\r\n\r\n"+ics)))
}

// putOptions remembers the options of the last write of an event.
type putOptions struct {
	ext.Calendars
	last ext.PutOptions
}

func (p *putOptions) CreateEvent(acc ext.Account, calID string, data []byte, opt ext.PutOptions) (ext.EventEntry, error) {
	p.last = opt
	return p.Calendars.CreateEvent(acc, calID, data, opt)
}

func (p *putOptions) UpdateEvent(acc ext.Account, id string, data []byte, toCal string, opt ext.PutOptions) (ext.EventEntry, error) {
	p.last = opt
	return p.Calendars.UpdateEvent(acc, id, data, toCal, opt)
}

// invited is a phone with an invitation in its Inbox.
type invited struct {
	*pimClient
	puts  *putOptions
	sub   *fakeSubmitter
	mail  string // the mail's id
	coll  string // the calendar's id
	key   string // its sync key
	event string // the event's id on the phone, "" when it is not in the calendar
}

// invite puts an invitation for who into the Inbox, and into the calendar when placed (as the delivery does for an
// address of the mailbox), and lets the phone fetch both.
func invite(t *testing.T, version, who string, placed bool, extra ...string) *invited {
	t.Helper()
	c := &invited{pimClient: newPIMClient(t), sub: &fakeSubmitter{}}
	c.version = version
	c.h.SetSubmitter(c.sub)
	c.puts = &putOptions{Calendars: c.cals}
	c.h.SetCalendars(c.puts)
	if placed {
		if _, err := c.cals.CreateEvent(c.cacc, c.defaultCalendar(), []byte(inviteICS("", who, "NEEDS-ACTION", extra...)), ext.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	m := c.add("INBOX", calendarMail("boss@example.org", who, "REQUEST", inviteICS("REQUEST", who, "NEEDS-ACTION", extra...)), time.Now(), 0)
	c.mail, c.coll = itemID(c.ids["INBOX"], m.UID), c.ids["type:8"]
	_, mails := c.drain("INBOX", c.prime("INBOX", nil))
	if len(mails) != 1 || mails[0].Child("AirSync:ApplicationData").ChildText("Email:MessageClass") != "IPM.Schedule.Meeting.Request" {
		t.Fatalf("the invitation is not shown as one: %+v", mails)
	}
	var events []*Node
	c.key, events = c.drain("type:8", c.prime("type:8", nil))
	if len(events) == 1 {
		c.event = events[0].ChildText("AirSync:ServerId")
	}
	return c
}

// respond sends a MeetingResponse and returns its Result.
func (c *invited) respond(answer string, n ...*Node) *Node {
	c.t.Helper()
	_, out := c.post("MeetingResponse", E("MeetingResponse:MeetingResponse", E("MeetingResponse:Request", append([]*Node{T("MeetingResponse:UserResponse", answer)}, n...)...)))
	return out.Child("MeetingResponse:Result")
}

func (c *invited) onMail() []*Node {
	return []*Node{T("MeetingResponse:CollectionId", c.ids["INBOX"]), T("MeetingResponse:RequestId", c.mail)}
}

// onPhone is the invitation as an event a phone sends, with the account's answer.
func onPhone(who, response string) *Node {
	attendee := func(addr, status string) *Node {
		return E("Calendar:Attendee", T("Calendar:Email", addr), T("Calendar:Name", addr), T("Calendar:AttendeeStatus", status), T("Calendar:AttendeeType", "1"))
	}
	return E("AirSync:ApplicationData", T("Calendar:StartTime", "20270111T090000Z"), T("Calendar:EndTime", "20270111T100000Z"),
		T("Calendar:Subject", "Marker-meeting"), T("Calendar:UID", inviteUID), T("Calendar:OrganizerEmail", "boss@example.org"), T("Calendar:OrganizerName", "Boss"),
		T("Calendar:BusyStatus", "2"), T("Calendar:MeetingStatus", "3"), T("Calendar:ResponseType", response),
		E("Calendar:Attendees", attendee("boss@example.org", "3"), attendee(who, response)))
}

func (c *invited) syncEvent(cmd *Node) *Node {
	c.t.Helper()
	got := c.syncOne(collection(c.coll, c.key, E("AirSync:Commands", cmd)))
	c.key = got.ChildText("AirSync:SyncKey")
	return got
}

// answerByMail sends a reply to the organizer, as a phone writes one.
func (c *invited) answerByMail(ics string) {
	c.t.Helper()
	n := E("ComposeMail:SendMail", T("ComposeMail:ClientId", "reply"+time.Now().String()[20:29]),
		&Node{Name: "ComposeMail:Mime", Opaque: []byte(calendarMail(testUser, "boss@example.org", "REPLY", ics))})
	if _, out := c.post("SendMail", n); out != nil {
		c.t.Fatalf("not sent: %+v", out)
	}
}

// answers is the one event of the calendar: its organizer and the account's answer; "", "" when there is no event.
func (c *invited) answers() (organizer, partstat string) {
	c.t.Helper()
	snap, err := c.cals.Snapshot(c.cacc)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(snap.Events) > 1 {
		c.t.Fatalf("%d events", len(snap.Events))
	}
	if len(snap.Events) == 0 {
		return "", ""
	}
	cal := parseCal(c.t, c.readEvent(snap.Events[0].ID))
	return organizerOf(master(cal)), partstatOf(cal, testAccount())
}

// Each way a phone can accept, for each address an invitation can come to, in the calendar already or not: one event,
// the organizer's, accepted by the account.
func TestAcceptedInvitationIsInTheCalendar(t *testing.T) {
	ways := map[string]func(c *invited, who string) *Node{
		"the mail": func(c *invited, _ string) *Node { return c.respond("1", c.onMail()...) },
		"a search result": func(c *invited, _ string) *Node {
			return c.respond("1", T("Search:LongId", c.mail))
		},
		"the mail, naming the instance": func(c *invited, _ string) *Node {
			return c.respond("1", append(c.onMail(), T("MeetingResponse:InstanceId", "2027-01-11T09:00:00.000Z"))...)
		},
		"an event added": func(c *invited, who string) *Node {
			got := c.syncEvent(E("AirSync:Add", T("AirSync:ClientId", "a1"), onPhone(who, "3")))
			return got.Child("AirSync:Responses").Child("AirSync:Add")
		},
		"a reply by mail only": func(c *invited, who string) *Node {
			c.answerByMail(inviteICS("REPLY", who, "ACCEPTED"))
			return nil
		},
		"the event": func(c *invited, _ string) *Node {
			return c.respond("1", T("MeetingResponse:CollectionId", c.coll), T("MeetingResponse:RequestId", c.event))
		},
		"the event changed": func(c *invited, who string) *Node {
			if got := c.syncEvent(E("AirSync:Change", T("AirSync:ServerId", c.event), onPhone(who, "3"))); got.Child("AirSync:Responses") != nil {
				t.Fatalf("refused: %+v", got)
			}
			return nil
		},
	}
	for _, tc := range []struct {
		version, who string
		placed       bool
	}{
		{"14.1", testUser, true}, {"16.1", testUser, true}, {"16.1", testUser, false}, {"16.1", aliasAddr, true}, {"14.1", otherAddr, false}, {"16.1", otherAddr, false},
	} {
		for name, accept := range ways {
			if !tc.placed && strings.HasPrefix(name, "the event") {
				continue
			}
			where := map[bool]string{true: "in the calendar", false: "in the mail only"}[tc.placed]
			t.Run(tc.version+"/"+tc.who+"/"+where+"/"+name, func(t *testing.T) {
				c := invite(t, tc.version, tc.who, tc.placed)
				if (c.event != "") != tc.placed {
					t.Fatalf("on the phone before the answer: %q", c.event)
				}
				if res := accept(c, tc.who); res != nil {
					for _, n := range res.Children {
						if strings.HasSuffix(n.Name, ":Status") && n.Text != "1" {
							t.Errorf("status %s", n.Text)
						}
					}
				}
				if org, ps := c.answers(); org != "boss@example.org" || ps != "ACCEPTED" {
					t.Fatalf("organizer %q, own answer %q", org, ps)
				}
				if c.puts.last.Schedule {
					t.Error("the server sends mail, though the phone did not ask for it")
				}
			})
		}
	}
}

// The organizer is told by the server only when a 16.x device asks, also for an account that joined.
func TestAcceptedInvitationTellsTheOrganizerWhenAsked(t *testing.T) {
	for version, want := range map[string]bool{"14.1": false, "16.1": true} {
		c := invite(t, version, otherAddr, false)
		res := c.respond("1", append(c.onMail(), E("MeetingResponse:SendResponse"))...)
		if _, ps := c.answers(); res.ChildText("MeetingResponse:Status") != mrOK || ps != "ACCEPTED" || c.puts.last.Schedule != want {
			t.Errorf("%s: %+v, own answer %q, sent by the server %v", version, res, ps, c.puts.last.Schedule)
		}
		// the phone gets the event under the id it was told
		if _, events := c.drain("type:8", c.key); len(events) != 1 || events[0].ChildText("AirSync:ServerId") != res.ChildText("MeetingResponse:CalendarId") {
			t.Errorf("%s: on the phone: %+v", version, events)
		}
	}
}

// Declining, in each way, leaves no event and makes none.
func TestDeclinedInvitationIsNotInTheCalendar(t *testing.T) {
	for _, placed := range []bool{true, false} {
		c := invite(t, "16.1", testUser, placed)
		if res := c.respond("3", c.onMail()...); res.ChildText("MeetingResponse:Status") != mrOK {
			t.Errorf("placed %v: %+v", placed, res)
		}
		if org, _ := c.answers(); org != "" {
			t.Errorf("placed %v: the event is there", placed)
		}
		c = invite(t, "16.1", testUser, placed)
		c.answerByMail(inviteICS("REPLY", testUser, "DECLINED"))
		if org, _ := c.answers(); org != "" {
			t.Errorf("placed %v: the event is there after a reply by mail", placed)
		}
	}
}

// An invitation to one instance of a series, declined, leaves the series.
func TestDeclinedInstanceLeavesTheSeries(t *testing.T) {
	c := invite(t, "16.1", testUser, true, "RRULE:FREQ=WEEKLY;COUNT=5")
	one := c.add("INBOX", calendarMail("boss@example.org", testUser, "REQUEST", strings.NewReplacer("DTSTART:20270111T09", "DTSTART:20270118T12", "DTEND:20270111T10", "DTEND:20270118T13").Replace(
		inviteICS("REQUEST", testUser, "NEEDS-ACTION", "RECURRENCE-ID:20270118T090000Z"))), time.Now(), 0)
	res := c.respond("3", T("MeetingResponse:CollectionId", c.ids["INBOX"]), T("MeetingResponse:RequestId", itemID(c.ids["INBOX"], one.UID)))
	org, ps := c.answers()
	if res.ChildText("MeetingResponse:Status") != mrOK || org != "boss@example.org" || ps != "NEEDS-ACTION" {
		t.Fatalf("%+v; organizer %q, answer for the series %q", res, org, ps)
	}
	snap, _ := c.cals.Snapshot(c.cacc)
	cal := parseCal(t, c.readEvent(snap.Events[0].ID))
	if o := overrides(cal, master(cal)); len(o) != 1 || !strings.Contains(c.readEvent(snap.Events[0].ID), "PARTSTAT=DECLINED") {
		t.Fatalf("the instance is not declined:\n%s", c.readEvent(snap.Events[0].ID))
	}
}

// What must not change an answer or an event: a phone's older copy, a reply about another organizer's event, a reply
// from an address that is not the account's, and an own meeting.
func TestAnswersThatChangeNothing(t *testing.T) {
	c := invite(t, "16.1", testUser, true)
	c.respond("2", c.onMail()...)
	c.syncEvent(E("AirSync:Change", T("AirSync:ServerId", c.event), onPhone(testUser, "3")))
	if _, ps := c.answers(); ps != "TENTATIVE" {
		t.Errorf("an older copy of the phone made the answer %q", ps)
	}
	c.answerByMail(strings.ReplaceAll(inviteICS("REPLY", testUser, "ACCEPTED"), "boss@example.org", "mallory@example.net"))
	if org, ps := c.answers(); org != "boss@example.org" || ps != "TENTATIVE" {
		t.Errorf("a reply to another organizer: %q %q", org, ps)
	}

	c = invite(t, "16.1", testUser, false)
	c.h.answeredByMail(testAccount(), []byte(calendarMail("carol@example.com", "boss@example.org", "REPLY", inviteICS("REPLY", "carol@example.com", "ACCEPTED"))))
	if org, _ := c.answers(); org != "" {
		t.Error("another person's reply made an event")
	}
	own := c.add("INBOX", calendarMail(testUser, "carol@example.com", "REQUEST",
		strings.NewReplacer("ATTENDEE;CN=Boss;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:boss@example.org\r\n", "", "boss@example.org", aliasAddr).Replace(
			inviteICS("REQUEST", "carol@example.com", "NEEDS-ACTION"))), time.Now(), 0)
	c.respond("1", T("MeetingResponse:CollectionId", c.ids["INBOX"]), T("MeetingResponse:RequestId", itemID(c.ids["INBOX"], own.UID)))
	if org, ps := c.answers(); org != "" {
		t.Errorf("the account joined its own meeting: %q %q", org, ps)
	}
}

// A meeting the phone adds as its own stays the account's, with the invitations sent by the server at 16.x.
func TestOwnMeetingFromThePhoneStaysOwn(t *testing.T) {
	c := invite(t, "16.1", testUser, false)
	app := onPhone("carol@example.com", "0")
	app.Child("Calendar:OrganizerEmail").Text, app.Child("Calendar:MeetingStatus").Text = testUser, "1"
	c.syncEvent(E("AirSync:Add", T("AirSync:ClientId", "a1"), app))
	if org, _ := c.answers(); org != testUser || !c.puts.last.Schedule {
		t.Fatalf("organizer %q, invitations sent %v", org, c.puts.last.Schedule)
	}
}

// DATA-4: each answer and each refused item is a line that says what became of it, without anything of the meeting.
func TestMeetingAnswersAreLogged(t *testing.T) {
	c := invite(t, "16.1", otherAddr, false)
	b := logOf(c.h)
	line := func(want ...string) {
		t.Helper()
		log := b.String()
		b.Reset()
		for _, w := range want {
			if !strings.Contains(log, w) {
				t.Errorf("%s is not in the log:\n%s", w, log)
			}
		}
		for _, l := range strings.Split(strings.ToLower(log), "\n") {
			for _, secret := range []string{"marker", "boss", "invite-1", "elsewhere", testPW, "20270111"} {
				if strings.Contains(l, secret) {
					t.Errorf("%q is in the log: %s", secret, l)
				}
			}
			if strings.Contains(l, "meeting answer") || strings.Contains(l, "item ") {
				if strings.Contains(l, "@") {
					t.Errorf("an address is in the log: %s", l)
				}
			}
		}
	}
	c.respond("1", T("MeetingResponse:CollectionId", c.ids["INBOX"]), T("MeetingResponse:RequestId", itemID(c.ids["INBOX"], 999)))
	line(`"activesync meeting answer"`, `"via":"mail"`, `"status":"2"`, `"result":"mail not found"`, `"statuses":"Result:2"`)
	c.respond("1", c.onMail()...)
	line(`"answer":"ACCEPTED"`, `"status":"1"`, `"result":"created"`)
	c.respond("2", c.onMail()...)
	line(`"answer":"TENTATIVE"`, `"result":"updated"`)
	c.answerByMail(inviteICS("REPLY", testUser, "ACCEPTED"))
	line(`"via":"sent reply"`, `"result":"updated"`)
	c.respond("3", c.onMail()...)
	line(`"answer":"DECLINED"`, `"result":"removed"`)
	c.syncEvent(E("AirSync:Change", T("AirSync:ServerId", c.coll+":marker-gone"), onPhone(testUser, "3")))
	line(`"activesync item refused"`, `"kind":"calendar"`, `"command":"Change"`, `"status":"8"`)
}
