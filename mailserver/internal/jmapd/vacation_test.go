// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/vacation"
)

// vacationCall runs JMAP calls with the vacation response capability as a test user.
func vacationCall(t *testing.T, ts *testServer, user, pass, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:vacationresponse"],"methodCalls":[`+calls+`]}`, user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// #836: the singleton is off and empty at first; an update switches it on with dates and texts, is read back,
// kept in the mailbox for the delivery, logged without its text, and moves the state and push; null clears a
// property, and an update that changes nothing keeps the state.
func TestVacationResponseLifecycle(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	rs := vacationCall(t, ts, userOne, passOne, `["VacationResponse/get",{"accountId":"`+a+`"},"g"]`)
	g := args(t, rs, 0, "VacationResponse/get")
	if g["state"] != "0" || jsonOf(t, g["list"]) != `[{"fromDate":null,"htmlBody":null,"id":"singleton","isEnabled":false,"subject":null,"textBody":null,"toDate":null}]` {
		t.Fatalf("%v", g)
	}
	rs = vacationCall(t, ts, userOne, passOne, `["VacationResponse/set",{"accountId":"`+a+`","ifInState":"0","update":{"singleton":{`+
		`"isEnabled":true,"fromDate":"2026-12-20T00:00:00Z","toDate":"2027-01-04T08:00:00Z","subject":"Away until 4 January",`+
		`"textBody":"I am away.","htmlBody":"<p>I am <b>away</b>.</p>"}}},"s"],`+
		`["VacationResponse/get",{"accountId":"`+a+`","ids":["singleton","other"],"properties":["isEnabled","toDate"]},"g"]`)
	s := args(t, rs, 0, "VacationResponse/set")
	if s["oldState"] != "0" || s["newState"] != "1" || jsonOf(t, s["updated"]) != `{"singleton":null}` || s["notUpdated"] != nil {
		t.Fatalf("%v", s)
	}
	g = args(t, rs, 1, "VacationResponse/get")
	if jsonOf(t, g["list"]) != `[{"id":"singleton","isEnabled":true,"toDate":"2027-01-04T08:00:00Z"}]` || jsonOf(t, g["notFound"]) != `["other"]` || g["state"] != "1" {
		t.Fatalf("%v", g)
	}
	r, err := vacation.Load(ts.store, mbOne)
	if err != nil || !r.IsEnabled || r.Seq != 1 || *r.Subject != "Away until 4 January" || !r.Active(time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)) || r.Active(time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", r, err)
	}
	logs := ts.logs.String()
	if !strings.Contains(logs, `"msg":"jmap vacation response updated"`) || !strings.Contains(logs, `"enabled":true`) ||
		!strings.Contains(logs, `"properties":"fromDate,htmlBody,isEnabled,subject,textBody,toDate"`) || strings.Contains(logs, "I am away") {
		t.Fatalf("%s", logs)
	}
	if got := ts.ownPushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"VacationResponse"})["VacationResponse"]; got != "1" {
		t.Fatalf("push state %q", got)
	}
	// nothing changed: the same state; null clears; a stale ifInState is refused
	rs = vacationCall(t, ts, userOne, passOne, `["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{"isEnabled":true,"id":"singleton"}}},"s"],`+
		`["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{"isEnabled":false,"htmlBody":null,"toDate":null}}},"s2"],`+
		`["VacationResponse/set",{"accountId":"`+a+`","ifInState":"1","update":{"singleton":{"isEnabled":true}}},"s3"],`+
		`["VacationResponse/get",{"accountId":"`+a+`"},"g"]`)
	if s := args(t, rs, 0, "VacationResponse/set"); s["newState"] != "1" {
		t.Fatalf("%v", s)
	}
	if s := args(t, rs, 1, "VacationResponse/set"); s["newState"] != "2" {
		t.Fatalf("%v", s)
	}
	if errType(t, rs, 2) != "stateMismatch" {
		t.Fatalf("%v", rs[2])
	}
	if l := args(t, rs, 3, "VacationResponse/get")["list"].([]any)[0].(map[string]any); l["isEnabled"] != false || l["htmlBody"] != nil || l["toDate"] != nil || l["textBody"] != "I am away." {
		t.Fatalf("%v", l)
	}
}

// Create and destroy are the singleton error; each limit and wrong value is refused and changes nothing.
func TestVacationResponseRefusals(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	rs := vacationCall(t, ts, userOne, passOne, `["VacationResponse/set",{"accountId":"`+a+`","create":{"n":{"isEnabled":true}},"destroy":["singleton","x"],"update":{"x":{"isEnabled":true}}},"s"]`)
	s := args(t, rs, 0, "VacationResponse/set")
	if !strings.Contains(jsonOf(t, s["notCreated"]), `"type":"singleton"`) || !strings.Contains(jsonOf(t, s["notDestroyed"]), `"singleton":{"description"`) ||
		!strings.Contains(jsonOf(t, s["notDestroyed"]), `"x":{"type":"notFound"}`) || jsonOf(t, s["notUpdated"]) != `{"x":{"type":"notFound"}}` || s["newState"] != "0" {
		t.Fatalf("%v", s)
	}
	for _, c := range []struct{ patch, typ, prop string }{
		{`"isEnabled":null`, "invalidProperties", "isEnabled"},
		{`"isEnabled":"yes"`, "invalidProperties", "isEnabled"},
		{`"fromDate":"2026-12-20"`, "invalidProperties", "fromDate"},
		{`"toDate":"2026-12-20T00:00:00+01:00"`, "invalidProperties", "toDate"},
		{`"fromDate":"2026-12-20T00:00:00Z","toDate":"2026-12-19T00:00:00Z"`, "invalidProperties", "toDate"},
		{`"subject":"two\r\nlines"`, "invalidProperties", "subject"},
		{`"subject":"` + strings.Repeat("x", vacation.MaxSubject+1) + `"`, "tooLarge", "subject"},
		{`"textBody":"` + strings.Repeat("x", vacation.MaxTextBody+1) + `"`, "tooLarge", "textBody"},
		{`"textBody":7`, "invalidProperties", "textBody"},
		{`"htmlBody":"<p onclick=\"x()\">hi</p>"`, "invalidProperties", "htmlBody"},
		{`"htmlBody":"<a href=\"java&#x09;script:alert(1)\">x</a>"`, "invalidProperties", "htmlBody"},
		{`"htmlBody":"<script>x</script>"`, "invalidProperties", "htmlBody"},
		{`"id":"other"`, "invalidProperties", "id"},
		{`"replyTo":"x"`, "invalidProperties", "replyTo"},
	} {
		rs := vacationCall(t, ts, userOne, passOne, `["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{`+c.patch+`}}},"s"]`)
		s := args(t, rs, 0, "VacationResponse/set")
		e, _ := path(s, "notUpdated", "singleton").(map[string]any)
		if e == nil || e["type"] != c.typ || !strings.Contains(jsonOf(t, e["properties"]), `"`+c.prop+`"`) || s["newState"] != "0" {
			t.Fatalf("%s: %v", c.patch, s)
		}
	}
	// formatted text, links and images pass
	rs = vacationCall(t, ts, userOne, passOne, `["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{"htmlBody":"<p style=\"color:red\">Away, see <a href=\"https://example.com\">this</a> <img src=\"https://example.com/a.png\"></p>"}}},"s"]`)
	if s := args(t, rs, 0, "VacationResponse/set"); s["newState"] != "1" {
		t.Fatalf("%v", s)
	}
}

// Another account's response is not reachable; the session names the capability; without it in using the methods
// are unknown; a damaged setting is a serverFail, not a reset.
func TestVacationResponseIsolationAndSession(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	vacationCall(t, ts, userOne, passOne, `["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{"isEnabled":true}}},"s"]`)
	rs := vacationCall(t, ts, userTwo, passTwo, `["VacationResponse/get",{"accountId":"`+a+`"},"g"],["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{"isEnabled":false}}},"s"],`+
		`["VacationResponse/get",{"accountId":"`+acct(mbTwo)+`"},"g2"]`)
	if errType(t, rs, 0) != "accountNotFound" || errType(t, rs, 1) != "accountNotFound" {
		t.Fatalf("%v", rs)
	}
	if l := args(t, rs, 2, "VacationResponse/get")["list"].([]any)[0].(map[string]any); l["isEnabled"] != false {
		t.Fatalf("two@ sees one@'s response: %v", l)
	}
	if r, _ := vacation.Load(ts.store, mbOne); !r.IsEnabled {
		t.Fatal("two@ switched one@'s response off")
	}
	r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil)
	sess := r.json(t)
	if _, ok := sess["capabilities"].(map[string]any)[CapVacationResponse]; !ok || sess["primaryAccounts"].(map[string]any)[CapVacationResponse] != a {
		t.Fatalf("%s", r.body)
	}
	if c, ok := sess["accounts"].(map[string]any)[a].(map[string]any)["accountCapabilities"].(map[string]any)[CapVacationResponse].(map[string]any); !ok || len(c) != 0 {
		t.Fatalf("%s", r.body)
	}
	r = ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["VacationResponse/get",{"accountId":"`+a+`"},"g"]]}`, userOne, passOne, nil)
	if errType(t, responses(t, r.json(t)), 0) != "unknownMethod" {
		t.Fatalf("%s", r.body)
	}
	if err := ts.store.WriteSetting(mbOne, vacation.SettingName, []byte("{")); err != nil {
		t.Fatal(err)
	}
	rs = vacationCall(t, ts, userOne, passOne, `["VacationResponse/get",{"accountId":"`+a+`"},"g"],["VacationResponse/set",{"accountId":"`+a+`","update":{"singleton":{"isEnabled":false}}},"s"]`)
	if errType(t, rs, 0) != "serverFail" || errType(t, rs, 1) != "serverFail" {
		t.Fatalf("%v", rs)
	}
}
