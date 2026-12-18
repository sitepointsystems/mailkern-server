// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
)

// JMAP for calendars (#464) against the daemon: with JMAP and CalDAV on, the session offers the calendars
// capability; an event a CalDAV client puts is a CalendarEvent, one a JMAP client makes with
// sendSchedulingMessages is in the calendar CalDAV serves and its invitation reaches the attendee's calendar, and
// another mailbox cannot read the first one's account. Without CalDAV, JMAP offers no calendars.
func TestJMAPCalendarsEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0", envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail next to the calendars\r\n\r\nHello.\r\n", 1)
	jmap := "http://" + addrs.JMAP
	status, _, session := jmapCall(t, http.MethodGet, jmap+"/jmap/session", "", "one@example.com", "mailkern-test-pw")
	caps, _ := session["capabilities"].(map[string]any)
	if status != 200 || caps[jmapd.CapCalendars] == nil {
		t.Fatalf("session: %d %v", status, session)
	}
	acct := session["primaryAccounts"].(map[string]any)[jmapd.CapCalendars].(string)
	api := func(user, calls string) []any {
		t.Helper()
		status, _, v := jmapCall(t, http.MethodPost, jmap+"/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:calendars"],"methodCalls":`+calls+`}`, user, "mailkern-test-pw")
		if status != 200 {
			t.Fatalf("api: %d %v", status, v)
		}
		return v["methodResponses"].([]any)
	}
	args := func(r []any, i int) map[string]any { return r[i].([]any)[1].(map[string]any) }

	one := davClient{t: t, base: "http://" + addrs.CalDAV, user: "one@example.com", mb: mbOne}
	ev := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Calendar//EN\r\nBEGIN:VEVENT\r\nUID:planning-1@example.com\r\nDTSTAMP:20270101T000000Z\r\nDTSTART;TZID=Europe/Berlin:20270105T090000\r\nDTEND;TZID=Europe/Berlin:20270105T100000\r\nSUMMARY:Planning\r\nRRULE:FREQ=WEEKLY;COUNT=4\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	if status, _, body := one.do(http.MethodPut, one.calendar()+"planning.ics", ev, "Content-Type: text/calendar; charset=utf-8"); status != 201 {
		t.Fatalf("PUT: %d %s", status, body)
	}
	r := api("one@example.com", `[["Calendar/get",{"accountId":"`+acct+`"},"k"],["CalendarEvent/query",{"accountId":"`+acct+`","filter":{"title":"planning"}},"q"],
		["CalendarEvent/get",{"accountId":"`+acct+`","#ids":{"resultOf":"q","name":"CalendarEvent/query","path":"/ids"},"properties":["uid","recurrenceRule","timeZone"]},"g"]]`)
	cal := args(r, 0)["list"].([]any)[0].(map[string]any)["id"].(string)
	list := args(r, 2)["list"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["uid"] != "planning-1@example.com" || list[0].(map[string]any)["timeZone"] != "Europe/Berlin" {
		t.Fatalf("the CalDAV event over JMAP: %v", r)
	}

	// an event made over JMAP, with an invitation to two@ of the same tenant
	r = api("one@example.com", `[["CalendarEvent/set",{"accountId":"`+acct+`","sendSchedulingMessages":true,"create":{"m":{"calendarIds":{"`+cal+`":true},"uid":"review-1@example.com","title":"Review","start":"2027-01-06T14:00:00","timeZone":"Europe/Berlin","duration":"PT1H",
		"participants":{"me":{"calendarAddress":"mailto:one@example.com","isOwner":true,"participationStatus":"accepted"},"two":{"calendarAddress":"mailto:two@example.com","participationStatus":"needs-action","expectReply":true}}}}},"s"]]`)
	if created, _ := args(r, 0)["created"].(map[string]any); created["m"] == nil {
		t.Fatalf("create: %v", r)
	}
	if _, data := one.eventWith("review-1@example.com", "SUMMARY:Review"); !strings.Contains(data, "ORGANIZER") {
		t.Fatalf("the JMAP event over CalDAV: %s", data)
	}
	two := davClient{t: t, base: "http://" + addrs.CalDAV, user: "two@example.com", mb: mbTwo}
	two.eventWith("review-1@example.com", "SUMMARY:Review", "PARTSTAT=NEEDS-ACTION")

	// another mailbox cannot read the first one's account
	r = api("two@example.com", `[["CalendarEvent/get",{"accountId":"`+acct+`"},"g"]]`)
	if args(r, 0)["type"] != "accountNotFound" {
		t.Fatalf("two@: %v", r)
	}

	// without CalDAV the calendars are not opened, and JMAP offers none
	root2 := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs = startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root2,
		envSpoolDir: filepath.Join(root2, "spool", "inbound"), envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail without calendars\r\n\r\nHello.\r\n", 1)
	_, _, session = jmapCall(t, http.MethodGet, "http://"+addrs.JMAP+"/jmap/session", "", "one@example.com", "mailkern-test-pw")
	if caps, _ := session["capabilities"].(map[string]any); caps == nil || caps[jmapd.CapCalendars] != nil {
		t.Fatalf("calendars without CalDAV: %v", session)
	}
}
