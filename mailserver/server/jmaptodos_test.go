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

// Todos over JMAP (#1082) against the daemon: a to-do a CalDAV client puts is a Todo, one a JMAP client makes is in
// the calendars CalDAV serves, each side's change is told to the other, and another mailbox reaches none of it.
// Without CalDAV, JMAP offers no todos.
func TestJMAPTodosEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0", envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail next to the todos\r\n\r\nHello.\r\n", 1)
	jmap := "http://" + addrs.JMAP
	_, _, session := jmapCall(t, http.MethodGet, jmap+"/jmap/session", "", "one@example.com", "mailkern-test-pw")
	acct, _ := session["primaryAccounts"].(map[string]any)[jmapd.CapTodos].(string)
	if acct == "" {
		t.Fatalf("no todos in the session: %v", session)
	}
	api := func(user, name, more string) map[string]any {
		t.Helper()
		status, _, v := jmapCall(t, http.MethodPost, jmap+"/jmap/api", `{"using":["urn:ietf:params:jmap:core","`+jmapd.CapTodos+`"],"methodCalls":[["`+name+`",{"accountId":"`+acct+`"`+more+`},"c"]]}`, user, "mailkern-test-pw")
		if status != 200 {
			t.Fatalf("%s: %d %v", name, status, v)
		}
		return v["methodResponses"].([]any)[0].([]any)[1].(map[string]any)
	}
	one := davClient{t: t, base: "http://" + addrs.CalDAV, user: "one@example.com", mb: mbOne}
	put := func(lines string, want int) {
		t.Helper()
		body := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Tasks//EN\r\nBEGIN:VTODO\r\nUID:task-1@example.com\r\nDTSTAMP:20261201T000000Z\r\n" + lines + "END:VTODO\r\nEND:VCALENDAR\r\n"
		if status, _, got := one.do(http.MethodPut, one.calendar()+"task.ics", body, "Content-Type: text/calendar; charset=utf-8"); status != want {
			t.Fatalf("PUT: %d %s", status, got)
		}
	}

	state := api("one@example.com", "Todo/get", "")["state"].(string)
	put("SUMMARY:Call the bank\r\nCATEGORIES:Home\r\n", 201)
	ch := api("one@example.com", "Todo/changes", `,"sinceState":"`+state+`"`)
	created, _ := ch["created"].([]any)
	if len(created) != 1 {
		t.Fatalf("the CalDAV to-do over JMAP: %v", ch)
	}
	id := created[0].(string)
	if todo := api("one@example.com", "Todo/get", `,"ids":["`+id+`"]`)["list"].([]any)[0].(map[string]any); todo["title"] != "Call the bank" || todo["tags"].([]any)[0] != "Home" {
		t.Fatalf("%v", todo)
	}

	// changed over JMAP, read over CalDAV; changed there again, told here
	set := api("one@example.com", "Todo/set", `,"update":{"`+id+`":{"done":true,"priority":"high"}}`)
	if set["notUpdated"] != nil {
		t.Fatalf("%v", set)
	}
	if status, _, data := one.do(http.MethodGet, one.calendar()+"task.ics", ""); status != 200 || !strings.Contains(data, "STATUS:COMPLETED") || !strings.Contains(data, "PRIORITY:1") {
		t.Fatalf("over CalDAV: %d %s", status, data)
	}
	put("SUMMARY:Call the bank again\r\n", 204)
	ch = api("one@example.com", "Todo/changes", `,"sinceState":"`+set["newState"].(string)+`"`)
	if updated, _ := ch["updated"].([]any); len(updated) != 1 || updated[0] != id {
		t.Fatalf("a change over CalDAV: %v", ch)
	}

	if got := api("two@example.com", "Todo/get", ""); got["type"] != "accountNotFound" {
		t.Fatalf("two@: %v", got)
	}

	// without CalDAV there are no calendars, so no todos
	root2 := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs = startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root2,
		envSpoolDir: filepath.Join(root2, "spool", "inbound"), envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail without todos\r\n\r\nHello.\r\n", 1)
	_, _, session = jmapCall(t, http.MethodGet, "http://"+addrs.JMAP+"/jmap/session", "", "one@example.com", "mailkern-test-pw")
	if caps, _ := session["capabilities"].(map[string]any); caps == nil || caps[jmapd.CapTodos] != nil {
		t.Fatalf("todos without CalDAV: %v", session)
	}
}
