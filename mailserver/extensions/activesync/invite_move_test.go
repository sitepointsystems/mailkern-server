// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// An accepted meeting is in the calendar the phone has it in, once (#2486). A phone that keeps a meeting in another
// calendar than the default one moves it there after the answer.

// twoCalendars is an invited phone that has a second calendar too.
type twoCalendars struct {
	*invited
	t       *testing.T
	second  string // its ServerId
	key2    string // its sync key
	storeID string // its id in the store
}

func withSecond(t *testing.T, version string, extra ...string) *twoCalendars {
	t.Helper()
	c := &twoCalendars{invited: invite(t, version, testUser, true, extra...), t: t}
	name := "Second"
	k, err := c.cals.CreateCalendar(c.cacc, ext.CalendarProps{DisplayName: &name})
	if err != nil {
		t.Fatal(err)
	}
	c.storeID = k.ID
	for _, e := range adds(folderClient{t, c.h, c.pimClient.mailClient.key}.sync("0"), "Add") {
		c.ids[e.name] = e.id
	}
	c.second = c.ids[name]
	c.key2, _ = c.drain(name, c.prime(name, nil))
	return c
}

// fetch brings the phone's default calendar up to date, as after an answer.
func (c *twoCalendars) fetch() { c.key, _ = c.drain("type:8", c.key) }

func (c *twoCalendars) add(app *Node) string {
	c.t.Helper()
	got := c.syncOne(collection(c.second, c.key2, E("AirSync:Commands", E("AirSync:Add", T("AirSync:ClientId", "moved"), app))))
	c.key2 = got.ChildText("AirSync:SyncKey")
	return got.Child("AirSync:Responses").Child("AirSync:Add").ChildText("AirSync:Status")
}

func (c *twoCalendars) remove() {
	c.syncEvent(E("AirSync:Delete", T("AirSync:ServerId", c.event)))
}

func (c *twoCalendars) move(src, from, to string) *Node {
	c.t.Helper()
	_, out := c.post("MoveItems", E("Move:MoveItems", E("Move:Move", T("Move:SrcMsgId", src), T("Move:SrcFldId", from), T("Move:DstFldId", to))))
	return out.Child("Move:Response")
}

// inSecond checks that the account has one event, in the second calendar, and returns it.
func (c *twoCalendars) inSecond() string {
	c.t.Helper()
	snap, err := c.cals.Snapshot(c.cacc)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(snap.Events) != 1 || snap.Events[0].Calendar != c.storeID {
		c.t.Fatalf("want one event, in the second calendar %s: %+v", c.storeID, snap.Events)
	}
	return strings.ReplaceAll(c.readEvent(snap.Events[0].ID), "\r\n ", "")
}

// quiet checks that neither calendar has anything more for the phone.
func (c *twoCalendars) quiet() {
	c.t.Helper()
	for coll, key := range map[string]string{c.coll: c.key, c.second: c.key2} {
		if got := c.syncOne(collection(coll, key)); got != nil && got.Child("AirSync:Commands") != nil {
			c.t.Errorf("the phone is sent its own move again: %s", nodeString(got))
		}
	}
}

func TestAcceptedMeetingMovedToAnotherCalendarIsThereOnce(t *testing.T) {
	fresh := func() *Node {
		app := onPhone(testUser, "3")
		app.Child("Calendar:UID").Text = "fresh-uid"
		return app
	}
	ways := map[string]func(c *twoCalendars){
		"add, delete": func(c *twoCalendars) {
			if st := c.add(onPhone(testUser, "3")); st != syncOK {
				c.t.Errorf("the add got status %s", st)
			}
			c.inSecond()
			c.remove()
		},
		"delete, add": func(c *twoCalendars) {
			c.remove()
			if st := c.add(onPhone(testUser, "3")); st != syncOK {
				c.t.Errorf("the add got status %s", st)
			}
		},
		"add under a new UID, delete": func(c *twoCalendars) {
			c.add(fresh())
			c.remove()
		},
		"MoveItems": func(c *twoCalendars) {
			r := c.move(c.event, c.coll, c.second)
			_, id, _ := strings.Cut(c.event, ":")
			if r.ChildText("Move:Status") != moveOK || r.ChildText("Move:DstMsgId") != c.second+":"+id {
				c.t.Errorf("moved: %+v", r)
			}
		},
	}
	for name, way := range ways {
		for _, version := range []string{"14.1", "16.1"} {
			for _, answered := range []bool{true, false} {
				if !answered && name == "MoveItems" {
					continue // carries no answer
				}
				t.Run(name+" "+version, func(t *testing.T) {
					c := withSecond(t, version)
					if answered {
						c.respond("1", c.onMail()...)
						c.fetch()
					}
					c.puts.last = ext.PutOptions{}
					log := logOf(c.h)
					way(c)
					cal := parseCal(t, c.inSecond())
					if org, ps := organizerOf(master(cal)), partstatOf(cal, testAccount()); org != "boss@example.org" || ps != "ACCEPTED" {
						t.Errorf("organizer %q, answer %q", org, ps)
					}
					if c.puts.last.Schedule {
						t.Error("the move sent something")
					}
					c.quiet()
					checkMoveLog(t, log.String(), name)
				})
			}
		}
	}
}

// A series moved keeps its recurrence, its own answers to single occurrences, and what a phone cannot say.
func TestMovedSeriesStaysWhole(t *testing.T) {
	c := withSecond(t, "16.1", "RRULE:FREQ=WEEKLY;COUNT=5", "X-MARKER:kept")
	c.respond("1", c.onMail()...)
	c.respond("3", append(c.onMail(), T("MeetingResponse:InstanceId", "2027-01-18T09:00:00.000Z"))...)
	c.fetch()
	if st := c.add(onPhone(testUser, "3")); st != syncOK { // the phone's copy names no recurrence here
		t.Fatalf("status %s", st)
	}
	c.remove()
	got := c.inSecond()
	cal := parseCal(t, got)
	if len(overrides(cal, master(cal))) != 1 || !strings.Contains(got, "PARTSTAT=DECLINED") || partstatOf(cal, testAccount()) != "ACCEPTED" {
		t.Errorf("the answers are not kept:\n%s", got)
	}
	for _, want := range []string{"RRULE:FREQ=WEEKLY;COUNT=5", "X-MARKER:kept"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is lost:\n%s", want, got)
		}
	}
}

// An event of the account's own takes the changes the phone made with the move; its attendees hear of them only when
// there are any, and only at 16.x (a 14.x device writes to them itself).
func TestOwnEventMovedToAnotherCalendar(t *testing.T) {
	for _, tc := range []struct {
		version, subject string
		told             bool
	}{{"16.1", "", false}, {"16.1", "Renamed", true}, {"14.1", "Renamed", false}} {
		c := withSecond(t, tc.version)
		c.respond("3", c.onMail()...) // the invitation is out of the way
		own := strings.NewReplacer("boss@example.org", testUser, testUser, "carol@example.com").Replace(inviteICS("", testUser, "ACCEPTED", "X-MARKER:kept"))
		if _, err := c.cals.CreateEvent(c.cacc, c.defaultCalendar(), []byte(own), ext.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		var items []*Node
		c.key, items = c.drain("type:8", c.prime("type:8", nil))
		if len(items) != 1 {
			t.Fatalf("%d events", len(items))
		}
		c.event = items[0].ChildText("AirSync:ServerId")
		app := items[0].Child("AirSync:ApplicationData")
		if tc.subject != "" {
			app.Child("Calendar:Subject").Text = tc.subject
		}
		c.puts.last = ext.PutOptions{}
		if st := c.add(app); st != syncOK {
			t.Fatalf("status %s", st)
		}
		told := c.puts.last.Schedule
		c.remove()
		got := c.inSecond()
		if told != tc.told || !strings.Contains(got, "X-MARKER:kept") || !strings.Contains(got, "carol@example.com") || !strings.Contains(got, "SUMMARY:"+tc.subject) {
			t.Errorf("%+v: told %v\n%s", tc, told, got)
		}
	}
}

func TestMoveItemsOfCalendarsRefuses(t *testing.T) {
	c := withSecond(t, "16.1")
	for name, tc := range map[string]struct{ src, from, to, want string }{
		"no such event":              {c.coll + ":none", c.coll, c.second, moveBadSource},
		"an id of another folder":    {c.second + ":x", c.coll, c.second, moveBadSource},
		"an event not in the source": {strings.Replace(c.event, c.coll+":", c.second+":", 1), c.second, c.coll, moveBadSource},
		"the same calendar":          {c.event, c.coll, c.coll, moveSame},
		"a mail folder":              {c.event, c.coll, c.ids["INBOX"], moveBadDest},
		"no such folder":             {c.event, c.coll, "nowhere", moveBadDest},
		"a mail":                     {c.mail, c.ids["INBOX"], c.second, moveBadDest},
	} {
		if got := c.move(tc.src, tc.from, tc.to).ChildText("Move:Status"); got != tc.want {
			t.Errorf("%s: status %s, want %s", name, got, tc.want)
		}
	}
	if org, _ := c.answers(); org == "" {
		t.Error("a refused move lost the event")
	}
}

// One answer accepts a whole series, and one occurrence can still be answered on its own (#2490).
func TestOneAnswerAcceptsTheSeries(t *testing.T) {
	for _, version := range []string{"14.1", "16.1"} {
		for _, on := range []string{"mail", "calendar"} {
			c := invite(t, version, testUser, true, "RRULE:FREQ=WEEKLY;COUNT=5")
			target := c.onMail()
			if on == "calendar" {
				target = []*Node{T("MeetingResponse:CollectionId", c.coll), T("MeetingResponse:RequestId", c.event)}
			}
			if st := c.respond("1", target...).ChildText("MeetingResponse:Status"); st != mrOK {
				t.Fatalf("%s %s: status %s", version, on, st)
			}
			read := func() string {
				snap, err := c.cals.Snapshot(c.cacc)
				if err != nil || len(snap.Events) != 1 {
					t.Fatalf("%s %s: %v %+v", version, on, err, snap)
				}
				return c.readEvent(snap.Events[0].ID)
			}
			cal := parseCal(t, read())
			if partstatOf(cal, testAccount()) != "ACCEPTED" || len(overrides(cal, master(cal))) != 0 || master(cal).Prop("RRULE") == nil {
				t.Errorf("%s %s: the series is not accepted whole:\n%s", version, on, read())
			}
			c.respond("3", append(target, T("MeetingResponse:InstanceId", "2027-01-18T09:00:00.000Z"))...)
			cal = parseCal(t, read())
			if partstatOf(cal, testAccount()) != "ACCEPTED" || len(overrides(cal, master(cal))) != 1 || !strings.Contains(read(), "PARTSTAT=DECLINED") {
				t.Errorf("%s %s: one occurrence is not declined on its own:\n%s", version, on, read())
			}
		}
	}
}

// checkMoveLog checks that a move is one line in the log, without an address or anything of the meeting.
func checkMoveLog(t *testing.T, log, way string) {
	t.Helper()
	want := map[string]string{"add, delete": `"via":"add"`, "MoveItems": `"via":"move"`}[way]
	lines := 0
	for _, l := range strings.Split(log, "\n") {
		if !strings.Contains(l, "event moved") {
			continue
		}
		lines++
		if want == "" || !strings.Contains(l, want) {
			t.Errorf("%s: %s", way, l)
		}
		for _, secret := range []string{"@", "marker", "invite-1", "boss", "second", "20270111"} {
			if strings.Contains(strings.ToLower(l), secret) {
				t.Errorf("%q is in the log: %s", secret, l)
			}
		}
	}
	if (want != "") != (lines == 1) {
		t.Errorf("%s: %d lines about a move", way, lines)
	}
}
