// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

// calAuth and calDir stand in for mk-mail's: the JMAP tests write only through the direct API.
type calAuth struct{}

func (calAuth) Authenticate(http.ResponseWriter, *http.Request) (caldav.Account, bool) {
	return caldav.Account{}, false
}

type calDir struct{}

func (calDir) Lookup(string) (caldav.Account, caldav.Locality, error) {
	return caldav.Account{}, caldav.Elsewhere, nil
}

func newCalDAV(t testing.TB) *caldav.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := caldav.OpenStorage(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	cfg := caldav.DefaultConfig()
	cfg.InsecureHTTP = true
	srv, err := caldav.New(cfg, calAuth{}, calDir{}, st, log)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// newCalendarsServer is a test server with the calendars capability on its own calendar storage.
func newCalendarsServer(t *testing.T) (*testServer, *caldav.Server) {
	t.Helper()
	ts := newTestServer(t, nil)
	cal := newCalDAV(t)
	ts.SetCalendars(cal)
	return ts, cal
}

const usingCalendars = `"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:calendars"]`

var accOne = caldav.Account{Address: userOne, Mailbox: mbOne}

// calCall makes one calendars method call as one@ and returns its response's name and arguments. CAL in args is
// the default calendar's id.
func (ts *testServer) calCall(t *testing.T, name, args string) (string, map[string]any) {
	t.Helper()
	args = strings.ReplaceAll(args, "ACCT", accountID(mbOne))
	if strings.Contains(args, "CAL") {
		snap, err := ts.calendars.Snapshot(accOne)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range snap.Calendars {
			if k.Default {
				args = strings.ReplaceAll(args, "CAL", calendarID(k.ID))
			}
		}
	}
	r := ts.call(t, http.MethodPost, "/jmap/api", `{`+usingCalendars+`,"methodCalls":[["`+name+`",`+args+`,"c"]]}`, userOne, passOne, nil)
	if r.status != 200 {
		t.Fatalf("%s: %d %s", name, r.status, r.body)
	}
	resp := responses(t, r.json(t))
	if len(resp) != 1 {
		t.Fatalf("%s: %v", name, resp)
	}
	return resp[0][0].(string), resp[0][1].(map[string]any)
}

func TestCalendarsSession(t *testing.T) {
	plain := newTestServer(t, nil)
	r := plain.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil)
	if strings.Contains(string(r.body), CapCalendars) {
		t.Errorf("the session names calendars without a calendar storage: %s", r.body)
	}
	r = plain.call(t, http.MethodPost, "/jmap/api", `{`+usingCalendars+`,"methodCalls":[]}`, userOne, passOne, nil)
	if r.status != 400 || !strings.Contains(string(r.body), "unknownCapability") {
		t.Errorf("calendars without a storage: %d %s", r.status, r.body)
	}

	ts, _ := newCalendarsServer(t)
	s := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	id := accountID(mbOne)
	caps := jsonOf(t, path(s, "accounts", id, "accountCapabilities", CapCalendars))
	if path(s, "capabilities", CapCalendars) == nil || path(s, "primaryAccounts", CapCalendars) != id ||
		caps != `{"maxCalendarsPerEvent":1,"maxDateTime":"9999-12-31T23:59:59Z","maxExpandedQueryDuration":"P400D","maxParticipantsPerEvent":100,"mayCreateCalendar":true,"minDateTime":"0001-01-01T00:00:00Z"}` {
		t.Errorf("session: %s", caps)
	}
	if st := ts.ownPushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"Calendar", "CalendarEvent", "ParticipantIdentity"}); len(st) != 3 || st["CalendarEvent"] == "" {
		t.Errorf("push states %v", st)
	}
}

func TestCalendarSet(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	_, got := ts.calCall(t, "Calendar/get", `{"accountId":"ACCT","ids":null}`)
	list := got["list"].([]any)
	if len(list) != 1 || path(list[0], "isDefault") != true || path(list[0], "myRights", "mayShare") != false || path(list[0], "includeInAvailability") != "all" {
		t.Fatalf("first calendar: %s", jsonOf(t, got))
	}
	state := got["state"].(string)
	_, set := ts.calCall(t, "Calendar/set", `{"accountId":"ACCT","create":{"w":{"name":"Work","color":"#336699","timeZone":"Europe/Berlin","isVisible":false,"defaultAlertsWithTime":{"x1":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT10M"}}}}},"onSuccessSetIsDefault":"#w"}`)
	work, _ := path(set, "created", "w", "id").(string)
	if work == "" || path(set, "created", "w", "isDefault") != true || path(set, "created", "w", "isSubscribed") != true {
		t.Fatalf("create: %s", jsonOf(t, set))
	}
	if path(set, "updated", list[0].(map[string]any)["id"].(string), "isDefault") != false {
		t.Errorf("the old default not told: %s", jsonOf(t, set))
	}
	_, ch := ts.calCall(t, "Calendar/changes", `{"accountId":"ACCT","sinceState":"`+state+`"}`)
	if !slices.Contains(toStrings(ch["created"]), work) {
		t.Errorf("changes %s", jsonOf(t, ch))
	}
	_, got = ts.calCall(t, "Calendar/get", `{"accountId":"ACCT","ids":["`+work+`"],"properties":["timeZone","isVisible","defaultAlertsWithTime","color"]}`)
	if jsonOf(t, path(got, "list")) != `[{"color":"#336699","defaultAlertsWithTime":{"x1":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT10M"}}},"id":"`+work+`","isVisible":false,"timeZone":"Europe/Berlin"}]` {
		t.Errorf("get: %s", jsonOf(t, got))
	}
	// refusals: a bad time zone, an absolute default alert, sharing, a server-set property
	_, set = ts.calCall(t, "Calendar/set", `{"accountId":"ACCT","update":{"`+work+`":{"timeZone":"Mars/Olympus"}},"create":{"a":{"name":"A","defaultAlertsWithoutTime":{"x":{"trigger":{"@type":"AbsoluteTrigger","when":"2027-01-01T00:00:00Z"}}}},"b":{"name":"B","shareWith":{"p":{"mayReadItems":true}}},"c":{"name":"C","isDefault":true}}}`)
	if path(set, "notUpdated", work, "type") != "invalidProperties" || path(set, "notCreated", "a", "type") != "invalidProperties" ||
		path(set, "notCreated", "b", "type") != "forbidden" || path(set, "notCreated", "c", "type") != "invalidProperties" {
		t.Errorf("refusals: %s", jsonOf(t, set))
	}
	// a calendar with an event is destroyed only with onDestroyRemoveEvents
	ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","create":{"e":{"calendarIds":{"`+work+`":true},"title":"In work","start":"2027-01-05T10:00:00"}}}`)
	_, set = ts.calCall(t, "Calendar/set", `{"accountId":"ACCT","destroy":["`+work+`"]}`)
	if path(set, "notDestroyed", work, "type") != "calendarHasEvent" {
		t.Errorf("destroy with an event: %s", jsonOf(t, set))
	}
	_, set = ts.calCall(t, "Calendar/set", `{"accountId":"ACCT","destroy":["`+work+`"],"onDestroyRemoveEvents":true}`)
	if !slices.Contains(toStrings(set["destroyed"]), work) {
		t.Errorf("destroy: %s", jsonOf(t, set))
	}
}

func toStrings(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, e := range list {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

func TestCalendarEventLifecycle(t *testing.T) {
	ts, cal := newCalendarsServer(t)
	_, before := cal.Storage().States(mbOne)
	_, set := ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","create":{"e":{"@type":"Event","calendarIds":{"CAL":true},"title":"Review","start":"2027-02-01T14:00:00","timeZone":"Europe/Paris","duration":"PT45M",
		"participants":{"bob":{"@type":"Participant","calendarAddress":"mailto:bob@example.net","name":"Bob","participationStatus":"needs-action","expectReply":true}},
		"alerts":{"a1":{"@type":"Alert","trigger":{"@type":"OffsetTrigger","offset":"-PT10M"}}},
		"virtualLocations":{"v":{"@type":"VirtualLocation","uri":"https://example.com/room"}}}}}`)
	id, _ := path(set, "created", "e", "id").(string)
	if id == "" || path(set, "created", "e", "uid") == nil || path(set, "created", "e", "organizerCalendarAddress") != "mailto:"+userOne || path(set, "created", "e", "isOrigin") != true {
		t.Fatalf("create: %s", jsonOf(t, set))
	}
	_, got := ts.calCall(t, "CalendarEvent/get", `{"accountId":"ACCT","ids":["`+id+`"],"properties":["title","start","timeZone","duration","participants","alerts","virtualLocations","calendarIds","utcStart","utcEnd","sequence"]}`)
	ev := path(got, "list").([]any)[0]
	if path(ev, "title") != "Review" || path(ev, "utcStart") != "2027-02-01T13:00:00Z" || path(ev, "utcEnd") != "2027-02-01T13:45:00Z" ||
		path(ev, "participants", "bob", "expectReply") != true || path(ev, "alerts", "a1", "trigger", "offset") != "-PT10M" ||
		path(ev, "virtualLocations", "v", "uri") != "https://example.com/room" {
		t.Fatalf("get: %s", jsonOf(t, ev))
	}
	// the event is in the calendar CalDAV serves, as iCalendar
	snap, _ := cal.Snapshot(accOne)
	raw, err := cal.ReadEvent(accOne, snap.Event(id))
	if err != nil || !strings.Contains(string(raw), "SUMMARY:Review") || !strings.Contains(string(raw), "DTSTART;TZID=Europe/Paris:20270201T140000") || !strings.Contains(string(raw), "ATTENDEE;CN=Bob") {
		t.Fatalf("stored: %s %v", raw, err)
	}
	_, ch := ts.calCall(t, "CalendarEvent/changes", `{"accountId":"ACCT","sinceState":"`+before+`"}`)
	if !slices.Equal(toStrings(ch["created"]), []string{id}) {
		t.Errorf("changes: %s", jsonOf(t, ch))
	}

	// an update: the sequence goes up for a change everyone sees, not for one only the user sees
	_, set = ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","update":{"`+id+`":{"title":"Review, moved","start":"2027-02-01T15:00:00"}}}`)
	if path(set, "updated", id, "sequence") != float64(1) {
		t.Fatalf("update: %s", jsonOf(t, set))
	}
	_, set = ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","update":{"`+id+`":{"keywords/x":true}}}`)
	if path(set, "updated", id, "sequence") != nil {
		t.Fatalf("a per-user change: %s", jsonOf(t, set))
	}
	// refusals
	_, set = ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","update":{"`+id+`":{"uid":"other"}},"create":{"m":{"calendarIds":{"CAL":true},"start":"2027-01-01T00:00:00","method":"request"},"s":{"calendarIds":{"CAL":true},"start":"soon"},"t":{"calendarIds":{"nope":true},"start":"2027-01-01T00:00:00"}}}`)
	if path(set, "notUpdated", id, "type") != "invalidProperties" || path(set, "notCreated", "m", "type") != "invalidProperties" ||
		path(set, "notCreated", "s", "type") != "invalidProperties" || path(set, "notCreated", "t", "type") != "invalidProperties" {
		t.Errorf("refusals: %s", jsonOf(t, set))
	}
	// one uid is one event
	_, got = ts.calCall(t, "CalendarEvent/get", `{"accountId":"ACCT","ids":["`+id+`"],"properties":["uid"]}`)
	uid := path(got, "list").([]any)[0].(map[string]any)["uid"].(string)
	_, set = ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","create":{"d":{"calendarIds":{"CAL":true},"uid":"`+uid+`","start":"2027-03-01T10:00:00"}}}`)
	if path(set, "notCreated", "d", "type") != "alreadyExists" || path(set, "notCreated", "d", "existingId") != id {
		t.Errorf("a second event of a uid: %s", jsonOf(t, set))
	}
	_, set = ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","destroy":["`+id+`"]}`)
	if !slices.Equal(toStrings(set["destroyed"]), []string{id}) {
		t.Fatalf("destroy: %s", jsonOf(t, set))
	}
}

// An event a calendar program wrote over CalDAV is one JMAP reads; a recurring one expands into instances that
// /get, /set and destroy reach by their synthetic ids.
func TestCalendarEventRecurring(t *testing.T) {
	ts, cal := newCalendarsServer(t)
	snap, err := cal.Snapshot(accOne)
	if err != nil {
		t.Fatal(err)
	}
	e, err := cal.CreateEvent(accOne, snap.Calendars[0].ID, []byte(strings.ReplaceAll(`BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Calendar//EN
BEGIN:VEVENT
UID:standup@example.com
DTSTAMP:20270101T000000Z
DTSTART;TZID=Europe/Berlin:20270104T090000
DTEND;TZID=Europe/Berlin:20270104T091500
SUMMARY:Standup
LOCATION:Kitchen
RRULE:FREQ=WEEKLY;BYDAY=MO,TH;COUNT=10
X-VENDOR:kept
END:VEVENT
END:VCALENDAR
`, "\n", "\r\n")), caldav.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := e.ID
	ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","create":{"o":{"calendarIds":{"CAL":true},"title":"Dentist","start":"2027-01-07T15:00:00","timeZone":"Europe/Berlin","duration":"PT1H"}}}`)

	_, q := ts.calCall(t, "CalendarEvent/query", `{"accountId":"ACCT","filter":{"after":"2027-01-04T00:00:00","before":"2027-01-12T00:00:00"},"expandRecurrences":true,"timeZone":"Europe/Berlin","sort":[{"property":"start"}],"calculateTotal":true}`)
	ids := toStrings(q["ids"])
	if len(ids) != 4 || ids[0] != id+"_20270104T090000" || ids[1] != id+"_20270107T090000" || ids[3] != id+"_20270111T090000" || strings.Contains(ids[2], "_") || q["total"] != float64(4) {
		t.Fatalf("expanded: %s", jsonOf(t, q))
	}
	inst := ids[1]
	_, got := ts.calCall(t, "CalendarEvent/get", `{"accountId":"ACCT","ids":["`+inst+`","`+id+`_20270105T090000"]}`)
	obj := path(got, "list").([]any)[0]
	if path(obj, "baseEventId") != id || path(obj, "recurrenceId") != "2027-01-07T09:00:00" || path(obj, "start") != "2027-01-07T09:00:00" ||
		path(obj, "recurrenceRule") != nil || path(obj, "title") != "Standup" || !slices.Equal(toStrings(got["notFound"]), []string{id + "_20270105T090000"}) {
		t.Fatalf("instance: %s", jsonOf(t, got))
	}
	// moving one instance makes an override; destroying another excludes it
	_, set := ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","update":{"`+inst+`":{"start":"2027-01-07T10:00:00","title":"Standup (later)"}},"destroy":["`+id+`_20270111T090000"]}`)
	if _, ok := path(set, "updated").(map[string]any)[inst]; !ok || !slices.Equal(toStrings(set["destroyed"]), []string{id + "_20270111T090000"}) {
		t.Fatalf("instance set: %s", jsonOf(t, set))
	}
	_, got = ts.calCall(t, "CalendarEvent/get", `{"accountId":"ACCT","ids":["`+id+`"],"properties":["recurrenceOverrides","sequence"]}`)
	if jsonOf(t, path(got, "list").([]any)[0].(map[string]any)["recurrenceOverrides"]) != `{"2027-01-07T09:00:00":{"start":"2027-01-07T10:00:00","title":"Standup (later)"},"2027-01-11T09:00:00":{"excluded":true}}` {
		t.Fatalf("overrides: %s", jsonOf(t, got))
	}
	snap, _ = cal.Snapshot(accOne)
	raw, _ := cal.ReadEvent(accOne, snap.Event(id))
	if !strings.Contains(string(raw), "X-VENDOR:kept") || !strings.Contains(string(raw), "EXDATE;TZID=Europe/Berlin:20270111T090000") || !strings.Contains(string(raw), "RECURRENCE-ID;TZID=Europe/Berlin:20270107T090000") {
		t.Fatalf("stored: %s", raw)
	}
	// the query sees the change
	_, q = ts.calCall(t, "CalendarEvent/query", `{"accountId":"ACCT","filter":{"after":"2027-01-04T00:00:00","before":"2027-01-12T00:00:00","title":"later"},"expandRecurrences":true,"timeZone":"Europe/Berlin"}`)
	if !slices.Equal(toStrings(q["ids"]), []string{inst}) {
		t.Fatalf("query by title: %s", jsonOf(t, q))
	}
}

func TestCalendarEventQuery(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	_, set := ts.calCall(t, "Calendar/set", `{"accountId":"ACCT","create":{"w":{"name":"Work"}}}`)
	work := path(set, "created", "w", "id").(string)
	_, set = ts.calCall(t, "CalendarEvent/set", `{"accountId":"ACCT","create":{
		"a":{"calendarIds":{"CAL":true},"title":"Lunch with Ann","start":"2027-03-01T12:00:00","timeZone":"Europe/London","duration":"PT1H","locations":{"1":{"name":"The Corner Cafe"}}},
		"b":{"calendarIds":{"`+work+`":true},"title":"Budget review","description":"Bring the \"Q1 numbers\"","start":"2027-03-02T09:00:00","timeZone":"Europe/London","duration":"PT1H",
		     "participants":{"o":{"calendarAddress":"mailto:`+userOne+`","isOwner":true,"name":"One","participationStatus":"accepted"},"c":{"calendarAddress":"mailto:carol@example.net","name":"Carol","participationStatus":"needs-action"}}},
		"c":{"calendarIds":{"CAL":true},"title":"Holiday","start":"2027-04-01T00:00:00","showWithoutTime":true,"duration":"P3D"}}}`)
	a, b, c := path(set, "created", "a", "id"), path(set, "created", "b", "id"), path(set, "created", "c", "id")
	if a == nil || b == nil || c == nil {
		t.Fatalf("create: %s", jsonOf(t, set))
	}
	for _, x := range []struct {
		filter, sort string
		want         []any
	}{
		{`{"text":"corner"}`, ``, []any{a}},
		{`{"description":"\"q1 numbers\""}`, ``, []any{b}},
		{`{"participant":"carol"}`, ``, []any{b}},
		{`{"owner":"carol"}`, ``, []any{}},
		{`{"inCalendar":"` + work + `"}`, ``, []any{b}},
		{`{"after":"2027-03-02T00:00:00","before":"2027-03-31T00:00:00"}`, ``, []any{b}},
		{`{"after":"2027-04-03T12:00:00"}`, ``, []any{c}},
		{`{"operator":"NOT","conditions":[{"title":"lunch"},{"title":"holiday"}]}`, ``, []any{b}},
		{`null`, `[{"property":"start","isAscending":false}]`, []any{c, b, a}},
		{`null`, `[{"property":"uid"},{"property":"id"}]`, nil},
	} {
		args := `{"accountId":"ACCT","filter":` + x.filter
		if x.sort != "" {
			args += `,"sort":` + x.sort
		}
		_, q := ts.calCall(t, "CalendarEvent/query", args+`}`)
		if q["ids"] == nil || x.want != nil && jsonOf(t, q["ids"]) != jsonOf(t, x.want) {
			t.Errorf("%s %s: %s", x.filter, x.sort, jsonOf(t, q))
		}
	}
	name, q := ts.calCall(t, "CalendarEvent/query", `{"accountId":"ACCT","filter":{"after":"2027-01-01T00:00:00","before":"2029-01-01T00:00:00"},"expandRecurrences":true}`)
	if name != "error" || q["type"] != "expandDurationTooLarge" {
		t.Errorf("a long expansion: %s %s", name, jsonOf(t, q))
	}
	name, q = ts.calCall(t, "CalendarEvent/query", `{"accountId":"ACCT","filter":{"title":"x"},"expandRecurrences":true}`)
	if name != "error" || q["type"] != "invalidArguments" {
		t.Errorf("an expansion without a span: %s %s", name, jsonOf(t, q))
	}
	name, q = ts.calCall(t, "CalendarEvent/queryChanges", `{"accountId":"ACCT","sinceQueryState":"x"}`)
	if name != "error" || q["type"] != "cannotCalculateChanges" {
		t.Errorf("queryChanges: %s %s", name, jsonOf(t, q))
	}
}

func TestParticipantIdentities(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	_, got := ts.calCall(t, "ParticipantIdentity/get", `{"accountId":"ACCT","ids":null}`)
	list := got["list"].([]any)
	if len(list) != 1 || path(list[0], "calendarAddress") != "mailto:"+userOne || path(list[0], "isDefault") != true {
		t.Fatalf("get: %s", jsonOf(t, got))
	}
	_, set := ts.calCall(t, "ParticipantIdentity/set", `{"accountId":"ACCT","create":{"x":{"calendarAddress":"mailto:someone@example.net"}}}`)
	if path(set, "notCreated", "x", "type") != "forbidden" {
		t.Errorf("set: %s", jsonOf(t, set))
	}
	_, n := ts.calCall(t, "CalendarEventNotification/get", `{"accountId":"ACCT","ids":null}`)
	if jsonOf(t, n["list"]) != `[]` {
		t.Errorf("notifications: %s", jsonOf(t, n))
	}
}
