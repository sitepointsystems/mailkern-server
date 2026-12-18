// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// FuzzCalendarCalls: any arguments to the Calendar and CalendarEvent methods, over one account's calendars kept
// across inputs, give an answer or a method error that encodes, never serverFail or a panic; every event stored
// stays one the iCalendar parser and its rules accept, and reads back as a CalendarEvent.
func FuzzCalendarCalls(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","create":{"a":{"calendarIds":{"CAL":true},"title":"A","start":"2027-01-04T09:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"frequency":"weekly","byDay":[{"day":"mo"}],"count":5},"recurrenceOverrides":{"2027-01-11T09:00:00":{"title":"B"},"2027-01-18T09:00:00":{"excluded":true}},"participants":{"p":{"calendarAddress":"mailto:p@example.com","participationStatus":"accepted"}},"alerts":{"x":{"trigger":{"offset":"-PT5M"}}},"links":{"l":{"href":"https://example.com"}}}},"update":{"#a":{"title":"C","recurrenceOverrides/2027-01-11T09:00:00/title":"D"}}}`,
		`{"accountId":"ACCT","create":{"b":{"calendarIds":{"CAL":true},"start":"2027-05-01T00:00:00","showWithoutTime":true,"duration":"P1D","utcStart":"2027-05-01T00:00:00Z"}},"destroy":["EVENT"],"sendSchedulingMessages":true}`,
		`{"accountId":"ACCT","update":{"EVENT_20270104T090000":{"title":"one"}},"destroy":["EVENT_20270107T090000"]}`,
		`{"accountId":"ACCT","filter":{"operator":"OR","conditions":[{"text":"a \"b c\""},{"inCalendar":"CAL","after":"2027-01-01T00:00:00","before":"2027-02-01T00:00:00"}]},"sort":[{"property":"start","isAscending":false}],"position":-1,"calculateTotal":true}`,
		`{"accountId":"ACCT","filter":{"after":"2027-01-01T00:00:00","before":"2027-02-01T00:00:00"},"expandRecurrences":true,"timeZone":"America/New_York"}`,
		`{"accountId":"ACCT","ids":null,"properties":["uid","utcStart","utcEnd"],"timeZone":"Asia/Tokyo"}`,
		`{"accountId":"ACCT","ids":["EVENT","EVENT_20270104T090000"],"recurrenceOverridesAfter":"2027-01-05T00:00:00Z","reduceParticipants":true}`,
		`{"accountId":"ACCT","sinceState":"STATE","maxChanges":1}`,
		`{"accountId":"ACCT","create":{"k":{"name":"K","sortOrder":1,"defaultAlertsWithoutTime":{"z":{"trigger":{"offset":"PT9H"}}}}},"update":{"CAL":{"description":null,"color":"#123456"}},"destroy":["#k"],"onDestroyRemoveEvents":true,"onSuccessSetIsDefault":"CAL"}`,
	} {
		for m := range len(calendarMethods) {
			f.Add(uint8(m), []byte(s))
		}
	}
	srv, err := New(DefaultConfig(), &fakeAuth{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := caldav.OpenStorage(f.TempDir(), log)
	if err != nil {
		f.Fatal(err)
	}
	cfg := caldav.DefaultConfig()
	cfg.MaxObjects, cfg.MaxCalendars = 200, 8
	cal, err := caldav.New(cfg, calAuth{}, calDir{}, st, log)
	if err != nil {
		f.Fatal(err)
	}
	srv.SetCalendars(cal)
	snap, err := cal.Snapshot(accOne)
	if err != nil {
		f.Fatal(err)
	}
	e, err := cal.CreateEvent(accOne, snap.Calendars[0].ID, []byte(strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VEVENT\nUID:base\nDTSTAMP:20270101T000000Z\nDTSTART;TZID=Europe/Berlin:20270104T090000\nDURATION:PT1H\nRRULE:FREQ=WEEKLY;BYDAY=MO,TH\nSUMMARY:S\nEND:VEVENT\nEND:VCALENDAR\n", "\n", "\r\n")), caldav.PutOptions{})
	if err != nil {
		f.Fatal(err)
	}
	calID := calendarID(snap.Calendars[0].ID)
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if len(raw) > 64<<10 || !checkDepth(raw, DefaultConfig().MaxDepth) {
			return
		}
		raw = bytes.ReplaceAll(raw, []byte("ACCT"), []byte(accountID(mbOne)))
		raw = bytes.ReplaceAll(raw, []byte("CAL"), []byte(calID))
		raw = bytes.ReplaceAll(raw, []byte("EVENT"), []byte(e.ID))
		_, state := st.States(mbOne)
		raw = bytes.ReplaceAll(raw, []byte("STATE"), []byte(state))
		var args map[string]json.RawMessage
		if json.Unmarshal(raw, &args) != nil || args == nil {
			return
		}
		c := &call{srv: srv, account: Account{Address: userOne, Mailbox: mbOne}, using: map[string]bool{CapCore: true, CapCalendars: true}, created: map[string]string{}}
		res, merr := methods[calendarMethods[int(which)%len(calendarMethods)]].run(c, args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%+v", merr)
			}
			return
		}
		if b, err := json.Marshal(res); err != nil || bytes.Contains(b, []byte(`"serverFail"`)) {
			t.Fatalf("%v %s", err, b)
		}
		snap, err := cal.Snapshot(accOne)
		if err != nil {
			t.Fatal(err)
		}
		for i := range snap.Events {
			data, err := cal.ReadEvent(accOne, &snap.Events[i])
			if err != nil {
				t.Fatal(err)
			}
			obj, err := ical.Parse(data)
			if err == nil {
				err = ical.Validate(obj)
			}
			if err != nil {
				t.Fatalf("a stored event is not valid: %v\n%s", err, data)
			}
			if _, err := c.loadEvent(cal, &snap.Events[i]); err != nil {
				t.Fatal(err)
			}
		}
	})
}

var calendarMethods = []string{"CalendarEvent/set", "CalendarEvent/query", "CalendarEvent/get", "CalendarEvent/changes", "Calendar/set", "Calendar/get", "Calendar/changes"}
