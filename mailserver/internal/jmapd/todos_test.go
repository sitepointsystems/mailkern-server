// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

const usingTodos = `"using":["urn:ietf:params:jmap:core","https://mailkern.com/jmap/todos"]`

// todos makes method calls with the todos capability as one@; ACCT in calls is its account.
func (ts *testServer) todos(t *testing.T, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{`+usingTodos+`,"methodCalls":[`+strings.ReplaceAll(calls, "ACCT", acct(mbOne))+`]}`, userOne, passOne, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// todo makes one method call and returns its arguments; more is what follows the accountId.
func (ts *testServer) todo(t *testing.T, name, more string) map[string]any {
	t.Helper()
	return args(t, ts.todos(t, `["`+name+`",{"accountId":"ACCT"`+more+`},"c"]`), 0, name)
}

// todoError is the method error of a call.
func (ts *testServer) todoError(t *testing.T, name, more string) string {
	t.Helper()
	return errType(t, ts.todos(t, `["`+name+`",{"accountId":"ACCT"`+more+`},"c"]`), 0)
}

// made are the ids of a /set's created objects by creation id; every one must be made.
func made(t *testing.T, set map[string]any) map[string]string {
	t.Helper()
	if set["notCreated"] != nil {
		t.Fatalf("not created: %s", asJSON(set["notCreated"]))
	}
	out := map[string]string{}
	for k, v := range set["created"].(map[string]any) {
		out[k] = path(v, "id").(string)
	}
	return out
}

// titlesOf are the titles of a query's todos, in order.
func (ts *testServer) titlesOf(t *testing.T, more string) []string {
	t.Helper()
	rs := ts.todos(t, `["Todo/query",{"accountId":"ACCT","timeZone":"UTC"`+more+`},"q"],["Todo/get",{"accountId":"ACCT","properties":["title"],"#ids":{"resultOf":"q","name":"Todo/query","path":"/ids"}},"g"]`)
	if rs[0][0] == "error" {
		t.Fatalf("%s: %v", more, rs[0])
	}
	out := []string{}
	for _, x := range args(t, rs, 1, "Todo/get")["list"].([]any) {
		out = append(out, path(x, "title").(string))
	}
	return out
}

func wantList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// The capability is there with the calendars, for the own account only, and its limits are the contract's.
func TestTodosSession(t *testing.T) {
	plain := newTestServer(t, nil)
	if r := plain.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil); strings.Contains(string(r.body), CapTodos) {
		t.Errorf("todos without a calendar storage: %s", r.body)
	}
	if r := plain.call(t, http.MethodPost, "/jmap/api", `{`+usingTodos+`,"methodCalls":[]}`, userOne, passOne, nil); r.status != 400 || !strings.Contains(string(r.body), "unknownCapability") {
		t.Errorf("todos without a storage: %d %s", r.status, r.body)
	}

	ts, _ := newCalendarsServer(t)
	s := sessionOf(t, ts, userOne, passOne)
	id := acct(mbOne)
	const want = `{"maxCommentBytes":16384,"maxCommentsPerTodo":1000,"maxDescriptionBytes":65536,"maxReminders":20,"maxSubtasks":200,"maxTagBytes":255,"maxTags":50,"maxTitleBytes":1024,` +
		`"todoQuerySortOptions":["due","priority","created","updated","completed","title"],"views":["open","today","overdue","tomorrow","coming","noDeadline","done"]}`
	if got := asJSON(path(s, "accounts", id, "accountCapabilities", CapTodos)); got != want || asJSON(path(s, "capabilities", CapTodos)) != "{}" || path(s, "primaryAccounts", CapTodos) != id {
		t.Errorf("session: %s", got)
	}
	// a request that does not name it has no todo methods
	_, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Todo/get",{"accountId":"`+id+`"},"c"]]}`)
	if errType(t, responses(t, v), 0) != "unknownMethod" {
		t.Errorf("%v", v)
	}
}

// A shared mailbox and a linked account have no todos: no capability, every method refused, nothing pushed.
func TestTodosOfASharedMailboxAndALinkedAccount(t *testing.T) {
	ts, _ := newSharingServer(t)
	ts.SetCalendars(newCalDAV(t))
	ts.handle(t, mbTeam)
	ts.SetLinkedMail(fakeLinkedMail{mbOne: {{ID: linkedLnk, Store: mbLinked, Address: linkedAddr, Name: "A Person", Active: true}}})
	accounts := sessionOf(t, ts, userOne, passOne)["accounts"].(map[string]any)
	for _, id := range []string{acct(mbTeam), acct(mbLinked)} {
		caps, ok := path(accounts, id, "accountCapabilities").(map[string]any)
		if !ok {
			t.Fatalf("%s is not an account of the session: %s", id, asJSON(accounts))
		}
		if caps[CapTodos] != nil {
			t.Errorf("%s has todos: %v", id, caps)
		}
	}
	for name := range methods {
		if !strings.HasPrefix(name, "Todo") {
			continue
		}
		for id, want := range map[string]string{
			acct(mbTeam): "accountNotSupportedByMethod", acct(mbLinked): "accountNotSupportedByMethod", acct(mbTwo): "accountNotFound", "mnone": "accountNotFound",
		} {
			if got := errType(t, ts.todos(t, `["`+name+`",{"accountId":"`+id+`"},"c"]`), 0); got != want {
				t.Errorf("%s on %s: %s, want %s", name, id, got, want)
			}
		}
		if got := errType(t, ts.todos(t, `["`+name+`",{},"c"]`), 0); got != "invalidArguments" {
			t.Errorf("%s without an account: %s", name, got)
		}
	}
	states := ts.pushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"Todo", "TodoComment"})
	if len(states[acct(mbOne)]) != 2 || len(states[acct(mbTeam)]) != 0 || len(states[acct(mbLinked)]) != 0 {
		t.Errorf("pushed: %v", states)
	}
}

// A todo and its subtask are made in one call, read back whole, changed and destroyed, and the CalDAV storage has
// the same to-do.
func TestTodoSetAndGet(t *testing.T) {
	ts, cal := newCalendarsServer(t)
	state := ts.todo(t, "Todo/get", "")["state"]
	// "a" names "z" as its parent, so it must wait for it
	set := ts.todo(t, "Todo/set", `,"ifInState":"`+state.(string)+`","create":{
		"z":{"title":"Report","description":"line one\nline two","priority":"high","due":"2026-12-14T14:00:00Z","tags":[" Work ","Work","Home"],"uid":"report-1"},
		"a":{"title":"Figures","parentId":"#z","due":null}}`)
	ids := made(t, set)
	z, a := path(set, "created", "z").(map[string]any), path(set, "created", "a").(map[string]any)
	// the client is told what it did not give, or what was made of it
	if asJSON(z["tags"]) != `["Work","Home"]` || z["title"] != nil || z["uid"] != nil || z["done"] != false || z["created"] == nil || z["updated"] == nil {
		t.Errorf("created z: %s", asJSON(z))
	}
	if a["parentId"] != ids["z"] || a["uid"] == "" || a["priority"] != "none" || asJSON(a["tags"]) != "[]" {
		t.Errorf("created a: %s", asJSON(a))
	}
	if _, ok := a["due"]; ok {
		t.Errorf("due was given as null: %s", asJSON(a))
	}

	got := ts.todo(t, "Todo/get", `,"ids":["`+ids["z"]+`","nope","`+ids["z"]+`"]`)
	if got["state"] != set["newState"] || set["oldState"] != state || asJSON(got["notFound"]) != `["nope"]` || len(got["list"].([]any)) != 1 {
		t.Fatalf("get: %s", asJSON(got))
	}
	obj := got["list"].([]any)[0].(map[string]any)
	if len(obj) != len(todoProperties) {
		t.Errorf("%d properties: %s", len(obj), asJSON(obj))
	}
	delete(obj, "created")
	delete(obj, "updated")
	if want := `{"commentCount":0,"completed":null,"description":"line one\nline two","done":false,"due":"2026-12-14T14:00:00Z","id":"` + ids["z"] +
		`","isRecurring":false,"lastCommentAt":null,"openSubtaskCount":1,"parentId":null,"priority":"high","reminders":[],"subtaskCount":1,"tags":["Work","Home"],"title":"Report","uid":"report-1"}`; asJSON(obj) != want {
		t.Errorf("got  %s\nwant %s", asJSON(obj), want)
	}
	if snap, err := cal.Snapshot(accOne); err != nil || len(snap.Tasks) != 2 || snap.Task(ids["z"]) == nil {
		t.Errorf("the to-dos of the calendars: %v", err)
	}
	if got := ts.todo(t, "Todo/get", `,"ids":["`+ids["a"]+`"],"properties":["title"]`)["list"]; asJSON(got) != `[{"id":"`+ids["a"]+`","title":"Figures"}]` {
		t.Errorf("properties: %s", asJSON(got))
	}

	// an update is a patch: null is the default, the whole object goes with what the server set as it is
	set = ts.todo(t, "Todo/set", `,"update":{"`+ids["z"]+`":{"description":null,"priority":null,"due":"2026-12-24","tags":["x"],"id":"`+ids["z"]+`","uid":"report-1","subtaskCount":1}}`)
	up := path(set, "updated", ids["z"]).(map[string]any)
	if up["description"] != "" || up["priority"] != "none" || up["due"] != nil || up["tags"] != nil || up["id"] != nil {
		t.Errorf("updated: %s", asJSON(set))
	}
	set = ts.todo(t, "Todo/set", `,"update":{"`+ids["a"]+`":{"done":true}}`)
	if up = path(set, "updated", ids["a"]).(map[string]any); up["completed"] == nil || up["done"] != nil {
		t.Errorf("completed: %s", asJSON(set))
	}
	set = ts.todo(t, "Todo/set", `,"update":{"`+ids["a"]+`":{"done":true}}`)
	if v, ok := set["updated"].(map[string]any)[ids["a"]]; !ok || v != nil || set["newState"] != set["oldState"] {
		t.Errorf("nothing changed: %s", asJSON(set))
	}
	if got := ts.todoError(t, "Todo/set", `,"ifInState":"old","destroy":["`+ids["a"]+`"]`); got != "stateMismatch" {
		t.Errorf("ifInState: %s", got)
	}
	set = ts.todo(t, "Todo/set", `,"update":{"`+ids["a"]+`":{"title":"x"}},"destroy":["`+ids["a"]+`","`+ids["a"]+`","nope"]`)
	if asJSON(set["destroyed"]) != `["`+ids["a"]+`"]` || path(set, "notUpdated", ids["a"], "type") != "willDestroy" || path(set, "notDestroyed", "nope", "type") != "notFound" {
		t.Errorf("destroy: %s", asJSON(set))
	}
}

// What a create or an update may not hold is refused with the property's name, and nothing is written.
func TestTodoSetRefusals(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	ids := made(t, ts.todo(t, "Todo/set", `,"create":{"p":{"title":"P","uid":"p-uid"},"s":{"title":"S","parentId":"#p"}}`))
	state := ts.todo(t, "Todo/get", "")["state"]
	long := func(n int) string { return strings.Repeat("x", n) }
	for body, want := range map[string]string{
		`{}`:                               "title",
		`{"title":" "}`:                    "title",
		`{"title":"` + long(1025) + `"}`:   "title",
		`{"title":5}`:                      "title",
		`{"title":"t","description":null}`: "description",
		`{"title":"t","description":"` + long(65537) + `"}`: "description",
		`{"title":"t","priority":"urgent"}`:                 "priority",
		`{"title":"t","due":""}`:                            "due",
		`{"title":"t","due":"2026-12-14T14:00:00"}`:         "due",
		`{"title":"t","due":"2026-02-30"}`:                  "due",
		`{"title":"t","tags":"x"}`:                          "tags",
		`{"title":"t","tags":["a\u0007"]}`:                  "tags",
		`{"title":"t","parentId":"nope"}`:                   "parentId",
		`{"title":"t","parentId":""}`:                       "parentId",
		`{"title":"t","parentId":"#nope"}`:                  "parentId",
		`{"title":"t","parentId":"` + ids["s"] + `"}`:       "parentId",
		`{"title":"t","done":"yes"}`:                        "done",
		`{"title":"t","uid":""}`:                            "uid",
		`{"title":"t","uid":"` + long(256) + `"}`:           "uid",
		`{"title":"t","id":"x"}`:                            "id",
		`{"title":"t","completed":"2026-12-14T14:00:00Z"}`:  "completed",
		`{"title":"t","sections":1}`:                        "sections",
	} {
		set := ts.todo(t, "Todo/set", `,"create":{"c":`+body+`}`)
		if path(set, "notCreated", "c", "type") != "invalidProperties" || asJSON(path(set, "notCreated", "c", "properties")) != `["`+want+`"]` || set["created"] != nil {
			t.Errorf("%.80s: %.300s", body, asJSON(set))
		}
	}
	set := ts.todo(t, "Todo/set", `,"create":{"c":{"title":"t","uid":"p-uid"},"bad id":{"title":"t"}}`)
	if path(set, "notCreated", "c", "type") != "alreadyExists" || path(set, "notCreated", "c", "existingId") != ids["p"] || path(set, "notCreated", "bad id", "type") != "invalidProperties" {
		t.Errorf("uid taken: %s", asJSON(set))
	}
	for patch, want := range map[string]string{
		`{"title":null}`:                      "invalidProperties",
		`{"uid":"other"}`:                     "invalidProperties",
		`{"subtaskCount":7}`:                  "invalidProperties",
		`{"nope":1}`:                          "invalidProperties",
		`{"tags/0":"x"}`:                      "invalidPatch",
		`{"parentId":"` + ids["s"] + `"}`:     "invalidProperties",
		`{"parentId":"` + ids["p"] + `"}`:     "invalidProperties",
		`{"title":"new","priority":"urgent"}`: "invalidProperties",
	} {
		if set := ts.todo(t, "Todo/set", `,"update":{"`+ids["p"]+`":`+patch+`}`); path(set, "notUpdated", ids["p"], "type") != want {
			t.Errorf("%s: %s", patch, asJSON(set))
		}
	}
	if set := ts.todo(t, "Todo/set", `,"update":{"nope":{"title":"x"}}`); path(set, "notUpdated", "nope", "type") != "notFound" {
		t.Errorf("%s", asJSON(set))
	}
	if now := ts.todo(t, "Todo/get", "")["state"]; now != state {
		t.Errorf("a refused change made a new state")
	}
	for _, more := range []string{`,"onCompleteSubtasks":"destroy"`, `,"onDestroySubtasks":"complete"`, `,"onDestroySubtasks":""`, `,"nope":1`} {
		if got := ts.todoError(t, "Todo/set", more); got != "invalidArguments" {
			t.Errorf("%s: %s", more, got)
		}
	}
}

// What becomes of subtasks is asked, unless the call itself says it of each of them, in whatever order.
func TestTodoSubtasksOverJMAP(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	family := func() (string, string, string) {
		ids := made(t, ts.todo(t, "Todo/set", `,"create":{"p":{"title":"P"},"a":{"title":"A","parentId":"#p"},"b":{"title":"B","parentId":"#p"}}`))
		return ids["p"], ids["a"], ids["b"]
	}
	done := func(ids ...string) string {
		var u []string
		for _, id := range ids {
			u = append(u, `"`+id+`":{"done":true}`)
		}
		return `,"update":{` + strings.Join(u, ",") + `}`
	}
	quoted := func(ids ...string) string { return `,"destroy":["` + strings.Join(ids, `","`) + `"]` }

	p, a, b := family()
	if set := ts.todo(t, "Todo/set", done(p, a)); path(set, "notUpdated", p, "type") != "hasOpenSubtasks" || len(set["updated"].(map[string]any)) != 1 {
		t.Errorf("an open subtask is left: %s", asJSON(set))
	}
	if set := ts.todo(t, "Todo/set", done(p, b)); set["notUpdated"] != nil {
		t.Errorf("with its last open subtask: %s", asJSON(set))
	}
	if set := ts.todo(t, "Todo/set", quoted(p, a)); path(set, "notDestroyed", p, "type") != "hasSubtasks" || asJSON(set["destroyed"]) != `["`+a+`"]` {
		t.Errorf("a subtask is left: %s", asJSON(set))
	}
	if set := ts.todo(t, "Todo/set", quoted(p, b)); set["notDestroyed"] != nil || len(set["destroyed"].([]any)) != 2 {
		t.Errorf("with its last subtask: %s", asJSON(set))
	}

	p, a, b = family()
	state := ts.todo(t, "Todo/get", "")["state"].(string)
	set := ts.todo(t, "Todo/set", `,"onCompleteSubtasks":"complete"`+done(p))
	if set["notUpdated"] != nil || len(set["updated"].(map[string]any)) != 1 {
		t.Errorf("complete: %s", asJSON(set))
	}
	if ch := ts.todo(t, "Todo/changes", `,"sinceState":"`+state+`"`); len(ch["updated"].([]any)) != 3 || ch["newState"] != set["newState"] {
		t.Errorf("the subtasks are in the changes: %s", asJSON(ch))
	}
	if set := ts.todo(t, "Todo/set", `,"onDestroySubtasks":"destroy"`+quoted(p)); asJSON(set["destroyed"]) != `["`+p+`"]` {
		t.Errorf("destroy: %s", asJSON(set))
	}
	if got := ts.todo(t, "Todo/get", `,"ids":["`+a+`","`+b+`"]`); len(got["notFound"].([]any)) != 2 {
		t.Errorf("the subtasks are left: %s", asJSON(got))
	}

	p, a, _ = family()
	if set := ts.todo(t, "Todo/set", `,"onCompleteSubtasks":"leave"`+done(p)); set["notUpdated"] != nil {
		t.Errorf("leave: %s", asJSON(set))
	}
	if set := ts.todo(t, "Todo/set", `,"onDestroySubtasks":"leave"`+quoted(p)); set["notDestroyed"] != nil {
		t.Errorf("leave: %s", asJSON(set))
	}
	if got := ts.todo(t, "Todo/get", `,"ids":["`+a+`"],"properties":["parentId","done"]`)["list"]; asJSON(got) != `[{"done":false,"id":"`+a+`","parentId":null}]` {
		t.Errorf("a subtask left: %s", asJSON(got))
	}
}

// A recurring to-do of another program is shown, commented on and destroyed, and not changed.
func TestTodoRecurringOverJMAP(t *testing.T) {
	ts, cal := newCalendarsServer(t)
	id := putTask(t, cal, "SUMMARY:Water the plants", "DTSTART;VALUE=DATE:20261214", "DUE;VALUE=DATE:20261215", "RRULE:FREQ=WEEKLY")
	set := ts.todo(t, "Todo/set", `,"update":{"`+id+`":{"done":true}}`)
	if path(set, "notUpdated", id, "type") != "forbidden" {
		t.Errorf("%s", asJSON(set))
	}
	if got := ts.todo(t, "Todo/get", `,"ids":["`+id+`"],"properties":["isRecurring","due"]`)["list"]; asJSON(got) != `[{"due":"2026-12-15","id":"`+id+`","isRecurring":true}]` {
		t.Errorf("%s", asJSON(got))
	}
	made(t, ts.todo(t, "TodoComment/set", `,"create":{"c":{"todoId":"`+id+`","text":"hi"}}`))
	if set := ts.todo(t, "Todo/set", `,"destroy":["`+id+`"]`); asJSON(set["destroyed"]) != `["`+id+`"]` {
		t.Errorf("%s", asJSON(set))
	}
}

// putTask stores a to-do as a CalDAV client or a phone does, and returns its id.
func putTask(t testing.TB, cal *caldav.Server, lines ...string) string {
	t.Helper()
	snap, err := cal.Snapshot(accOne)
	if err != nil {
		t.Fatal(err)
	}
	e, err := cal.CreateTask(accOne, snap.Calendars[0].ID, []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VTODO\r\nUID:"+newUUID()+
		"\r\nDTSTAMP:20261201T000000Z\r\n"+strings.Join(lines, "\r\n")+"\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// The views, the filters with their operators, the sorts and the paging; and the counts of Todo/tags are the totals
// of the queries.
func TestTodoQueryAndTags(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	// days far from the edges of a day, so the test does not depend on the hour it runs at
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }
	ids := made(t, ts.todo(t, "Todo/set", `,"create":{
		"late":{"title":"late","due":"`+day(-3)+`","tags":["Work"],"priority":"low"},
		"next":{"title":"Next","due":"`+day(5)+`","tags":["Work","home"],"priority":"high"},
		"far":{"title":"far","due":"`+day(9)+`","tags":["home"]},
		"free":{"title":"free","description":"Nothing DUE"},
		"sub":{"title":"sub","parentId":"#free"},
		"over":{"title":"over","done":true,"tags":["Old"]}}`))
	for filter, want := range map[string][]string{
		`{}`:                                 {"late", "Next", "far", "free", "over", "sub"},
		`{"view":"open"}`:                    {"late", "Next", "far", "free"},
		`{"view":"today"}`:                   {"late"},
		`{"view":"overdue"}`:                 {"late"},
		`{"view":"tomorrow"}`:                {},
		`{"view":"coming"}`:                  {"Next", "far"},
		`{"view":"noDeadline"}`:              {"free"},
		`{"view":"done"}`:                    {"over"},
		`{"tag":"Work"}`:                     {"late", "Next"},
		`{"tag":"work"}`:                     {},
		`{"parentId":"` + ids["free"] + `"}`: {"sub"},
		`{"parentId":null,"done":false,"priority":"none"}`: {"far", "free"},
		`{"parentId":"#none"}`:                             {},
		`{"parentId":""}`:                                  {},
		`{"text":"nothing due"}`:                           {"free"},
		`{"text":"HOME"}`:                                  {"Next", "far"},
		`{"view":"coming","tag":"Work"}`:                   {"Next"},
		`{"operator":"OR","conditions":[{"tag":"Old"},{"priority":"low"}]}`:                                 {"late", "over"},
		`{"operator":"NOT","conditions":[{"tag":"Old"},{"parentId":"` + ids["free"] + `"},{"text":"f"}]}`:   {"late", "Next"},
		`{"operator":"AND","conditions":[{"tag":"home"},{"operator":"NOT","conditions":[{"tag":"Work"}]}]}`: {"far"},
	} {
		got := ts.titlesOf(t, `,"filter":`+filter)
		if strings.Contains(filter, `{}`) || strings.Contains(filter, `"OR"`) || strings.Contains(filter, `"done":false`) {
			// todos without a deadline made in the same second go by their ids
			slices.Sort(got)
			slices.Sort(want)
		}
		wantList(t, filter, got, want...)
	}
	for sort, want := range map[string][]string{
		`{"property":"title"}`:                                                 {"far", "late", "Next"},
		`{"property":"title","isAscending":false}`:                             {"Next", "late", "far"},
		`{"property":"priority"},{"property":"due"}`:                           {"Next", "late", "far"},
		`{"property":"due","isAscending":false}`:                               {"far", "Next", "late"},
		`{"property":"completed"},{"property":"priority","isAscending":false}`: {"far", "late", "Next"},
	} {
		wantList(t, sort, ts.titlesOf(t, `,"filter":{"operator":"OR","conditions":[{"tag":"Work"},{"tag":"home"}]},"sort":[`+sort+`]`), want...)
	}

	q := ts.todo(t, "Todo/query", `,"timeZone":"Europe/Copenhagen","filter":{"view":"open"},"position":1,"limit":2,"calculateTotal":true`)
	if asJSON(q["ids"]) != `["`+ids["next"]+`","`+ids["far"]+`"]` || q["total"] != 4.0 || q["position"] != 1.0 || q["canCalculateChanges"] != false || q["limit"] != nil {
		t.Errorf("page: %s", asJSON(q))
	}
	other := ts.todo(t, "Todo/query", `,"timeZone":"Europe/Copenhagen","filter":{"view":"open"},"anchor":"`+ids["far"]+`","anchorOffset":-1,"limit":1`)
	if asJSON(other["ids"]) != `["`+ids["next"]+`"]` || other["position"] != 1.0 || other["total"] != nil || other["queryState"] != q["queryState"] {
		t.Errorf("anchor: %s", asJSON(other))
	}
	if last := ts.todo(t, "Todo/query", `,"timeZone":"UTC","filter":{"view":"open"},"position":-1,"limit":5000`); asJSON(last["ids"]) != `["`+ids["free"]+`"]` || last["limit"] != 1000.0 {
		t.Errorf("from the end: %s", asJSON(last))
	}
	for more, want := range map[string]string{
		``:                                  "invalidArguments",
		`,"timeZone":"Mars/Olympus"`:        "invalidArguments",
		`,"timeZone":"UTC","limit":-1`:      "invalidArguments",
		`,"timeZone":"UTC","anchor":"nope"`: "anchorNotFound",
		`,"timeZone":"UTC","filter":[]`:     "invalidArguments",
		`,"timeZone":"UTC","filter":{"view":"no_deadline"}`:                      "unsupportedFilter",
		`,"timeZone":"UTC","filter":{"view":null}`:                               "unsupportedFilter",
		`,"timeZone":"UTC","filter":{"priority":""}`:                             "unsupportedFilter",
		`,"timeZone":"UTC","filter":{"done":null}`:                               "unsupportedFilter",
		`,"timeZone":"UTC","filter":{"title":"x"}`:                               "unsupportedFilter",
		`,"timeZone":"UTC","filter":{"text":"` + strings.Repeat("é", 201) + `"}`: "unsupportedFilter",
		`,"timeZone":"UTC","filter":{"operator":"XOR","conditions":[]}`:          "unsupportedFilter",
		`,"timeZone":"UTC","sort":[{"property":"tags"}]`:                         "unsupportedSort",
		`,"timeZone":"UTC","sort":[{"property":"title","collation":"x"}]`:        "unsupportedSort",
	} {
		if got := ts.todoError(t, "Todo/query", more); got != want {
			t.Errorf("%.80s: %s, want %s", more, got, want)
		}
	}
	if got := ts.todoError(t, "Todo/queryChanges", `,"timeZone":"UTC","sinceQueryState":"`+q["queryState"].(string)+`"`); got != "cannotCalculateChanges" {
		t.Errorf("queryChanges: %s", got)
	}

	tags := ts.todo(t, "Todo/tags", `,"timeZone":"UTC"`)
	if tags["state"] != ts.todo(t, "Todo/get", "")["state"] {
		t.Error("the state of Todo/tags is not the Todo state")
	}
	var names []string
	for _, x := range append([]any{tags["all"]}, tags["tags"].([]any)...) {
		filter, name := "", path(x, "tag")
		if name != nil {
			names = append(names, name.(string))
			filter = `,"tag":"` + name.(string) + `"`
		}
		for _, v := range todoViews {
			total := ts.todo(t, "Todo/query", `,"timeZone":"UTC","calculateTotal":true,"filter":{"view":"`+v.name+`"`+filter+`}`)["total"]
			if path(x, v.name) != total || total == nil {
				t.Errorf("tag %v, view %s: %v, the query says %v", name, v.name, path(x, v.name), total)
			}
		}
	}
	wantList(t, "tags", names, "home", "Old", "Work")
	if got := ts.todoError(t, "Todo/tags", ""); got != "invalidArguments" {
		t.Errorf("tags without a zone: %s", got)
	}
}

// Changes of another program are in Todo/changes, in pieces when asked, and an unknown state is told.
func TestTodoChangesOverJMAP(t *testing.T) {
	ts, cal := newCalendarsServer(t)
	state := ts.todo(t, "Todo/get", "")["state"].(string)
	a := putTask(t, cal, "SUMMARY:a")
	b := putTask(t, cal, "SUMMARY:b")
	ch := ts.todo(t, "Todo/changes", `,"sinceState":"`+state+`","maxChanges":1`)
	if ch["hasMoreChanges"] != true || len(ch["created"].([]any)) != 1 || ch["oldState"] != state {
		t.Fatalf("%s", asJSON(ch))
	}
	first := ch["created"].([]any)[0]
	ch = ts.todo(t, "Todo/changes", `,"sinceState":"`+ch["newState"].(string)+`"`)
	if ch["hasMoreChanges"] != false || len(ch["created"].([]any)) != 1 || ch["created"].([]any)[0] == first || ch["newState"] != ts.todo(t, "Todo/get", "")["state"] {
		t.Fatalf("%s", asJSON(ch))
	}
	state = ch["newState"].(string)
	if err := cal.DestroyTask(accOne, a); err != nil {
		t.Fatal(err)
	}
	if ch = ts.todo(t, "Todo/changes", `,"sinceState":"`+state+`"`); asJSON(ch["destroyed"]) != `["`+a+`"]` || asJSON(ch["updated"]) != "[]" {
		t.Fatalf("%s", asJSON(ch))
	}
	if got := ts.todoError(t, "Todo/changes", `,"sinceState":"x"`); got != "cannotCalculateChanges" {
		t.Errorf("%s", got)
	}
	for _, more := range []string{"", `,"sinceState":"` + state + `","maxChanges":0`} {
		if got := ts.todoError(t, "Todo/changes", more); got != "invalidArguments" {
			t.Errorf("%s: %s", more, got)
		}
	}
	// the calendars do not show the to-dos, and their state does not know of them
	_, k := ts.calCall(t, "CalendarEvent/query", `{"accountId":"ACCT"}`)
	if asJSON(k["ids"]) != "[]" {
		t.Errorf("a to-do is an event: %s (%s)", asJSON(k), b)
	}
}

// More todos, or more text, than one answer holds is requestTooLarge.
func TestTodoGetLimits(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxObjectsInGet, c.MaxObjectsInSet = 2, 2 })
	ts.SetCalendars(newCalDAV(t))
	ids := made(t, ts.todo(t, "Todo/set", `,"create":{"a":{"title":"a"},"b":{"title":"b"}}`))
	if got := ts.todo(t, "Todo/get", ""); len(got["list"].([]any)) != 2 {
		t.Errorf("%s", asJSON(got))
	}
	c := made(t, ts.todo(t, "Todo/set", `,"create":{"c":{"title":"c"}}`))["c"]
	for name, more := range map[string]string{
		"Todo/get":        "",
		"TodoComment/get": `,"ids":["1","2","3"]`,
		"Todo/set":        `,"destroy":["1","2","3"]`,
		"TodoComment/set": `,"destroy":["1","2","3"]`,
	} {
		if got := ts.todoError(t, name, more); got != "requestTooLarge" {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := ts.todoError(t, "Todo/get", `,"ids":["`+ids["a"]+`","`+ids["b"]+`","`+c+`"]`); got != "requestTooLarge" {
		t.Errorf("%s", got)
	}
	made(t, ts.todo(t, "TodoComment/set", `,"create":{"a":{"todoId":"`+c+`","text":"1"},"b":{"todoId":"`+c+`","text":"2"}}`))
	made(t, ts.todo(t, "TodoComment/set", `,"create":{"a":{"todoId":"`+c+`","text":"3"}}`))
	if got := ts.todoError(t, "TodoComment/get", ""); got != "requestTooLarge" {
		t.Errorf("every comment: %s", got)
	}
}

// Comments: the author is the mailbox's person, a key's comment is shown and not to be changed, and since follows a
// conversation.
func TestTodoCommentsOverJMAP(t *testing.T) {
	ts, cal := newCalendarsServer(t)
	rs := ts.todos(t, `["Todo/set",{"accountId":"ACCT","create":{"t":{"title":"T"},"u":{"title":"U"}}},"s"],
		["TodoComment/set",{"accountId":"ACCT","create":{"c":{"todoId":"#t","text":"first\nline"}}},"c"],
		["TodoComment/get",{"accountId":"ACCT","ids":["#c","nope"]},"g"]`)
	todo := made(t, args(t, rs, 0, "Todo/set"))["t"]
	set := args(t, rs, 1, "TodoComment/set")
	mine := made(t, set)["c"]
	got := args(t, rs, 2, "TodoComment/get")
	if asJSON(got["notFound"]) != `["nope"]` || len(got["list"].([]any)) != 1 || got["state"] != set["newState"] {
		t.Fatalf("%s", asJSON(got))
	}
	obj := got["list"].([]any)[0].(map[string]any)
	if asJSON(obj["author"]) != `{"id":"`+acct(mbOne)+`","kind":"person","name":"`+userOne+`"}` || obj["isMine"] != true || obj["edited"] != nil || obj["todoId"] != todo || obj["text"] != "first\nline" {
		t.Errorf("%s", asJSON(obj))
	}
	if at, ok := utcDate(obj["created"].(string)); !ok || time.Since(at) > time.Minute {
		t.Errorf("created %v", obj["created"])
	}
	if made := path(set, "created", "c").(map[string]any); made["todoId"] != todo || made["text"] != nil || made["isMine"] != true {
		t.Errorf("created: %s", asJSON(made))
	}

	// the name is the one of the mailbox's own Identity at the time of writing
	if err := ts.saveIdentities(Account{Address: userOne, Mailbox: mbOne}, identitySettings{identityID: {Name: "A Person"}}); err != nil {
		t.Fatal(err)
	}
	second := made(t, ts.todo(t, "TodoComment/set", `,"create":{"c":{"todoId":"`+todo+`","text":"second"}}`))["c"]
	list := ts.todo(t, "TodoComment/get", `,"ids":["`+second+`"],"properties":["author"]`)["list"]
	if asJSON(list) != `[{"author":{"id":"`+acct(mbOne)+`","kind":"person","name":"A Person"},"id":"`+second+`"}]` {
		t.Errorf("%s", asJSON(list))
	}

	// a key's comment, made over the API
	key, err := cal.AddComment(accOne, todo, caldav.CommentAuthor{Kind: caldav.AuthorKey, ID: "key_01EXAMPLE", Name: "Nexus"}, "from a key")
	if err != nil {
		t.Fatal(err)
	}
	set = ts.todo(t, "TodoComment/set", `,"update":{"`+key.ID+`":{"text":"mine now"},"`+mine+`":{"text":"first, edited","isMine":true}},"destroy":["`+key.ID+`"]`)
	if path(set, "notUpdated", key.ID, "type") != "willDestroy" || path(set, "notDestroyed", key.ID, "type") != "forbidden" || path(set, "updated", mine, "edited") == nil || path(set, "updated", mine, "text") != nil {
		t.Errorf("%s", asJSON(set))
	}
	if set = ts.todo(t, "TodoComment/set", `,"update":{"`+key.ID+`":{"text":"mine now"}}`); path(set, "notUpdated", key.ID, "type") != "forbidden" {
		t.Errorf("%s", asJSON(set))
	}

	query := func(filter string) []string {
		t.Helper()
		out := []string{}
		for _, id := range ts.todo(t, "TodoComment/query", `,"filter":`+filter)["ids"].([]any) {
			out = append(out, id.(string))
		}
		return out
	}
	wantList(t, "by creation", query(`{"todoId":"`+todo+`"}`), mine, second, key.ID)
	wantList(t, "by the last change", query(`{"since":"1970-01-01T00:00:00Z"}`), second, key.ID, mine)
	wantList(t, "long ago", query(`{"since":"0001-01-01T00:00:00Z"}`), second, key.ID, mine)
	edited := ts.todo(t, "TodoComment/get", `,"ids":["`+mine+`"]`)["list"].([]any)[0].(map[string]any)["edited"].(string)
	wantList(t, "since the last one seen", query(`{"since":"`+edited+`"}`), mine)
	wantList(t, "no such todo", query(`{"todoId":"nope"}`))
	for more, want := range map[string]string{
		`,"filter":{"text":"x"}`:                                     "unsupportedFilter",
		`,"filter":{"since":"yesterday"}`:                            "unsupportedFilter",
		`,"filter":{"todoId":null}`:                                  "unsupportedFilter",
		`,"filter":{"operator":"AND","conditions":[{"todoId":"x"}]}`: "unsupportedFilter",
		`,"sort":[{"property":"created"}]`:                           "unsupportedSort",
	} {
		if got := ts.todoError(t, "TodoComment/query", more); got != want {
			t.Errorf("%s: %s", more, got)
		}
	}
	if got := ts.todoError(t, "TodoComment/queryChanges", `,"sinceQueryState":"x"`); got != "cannotCalculateChanges" {
		t.Errorf("%s", got)
	}

	for body, want := range map[string]string{
		`{"todoId":"` + todo + `"}`:                                             "invalidProperties",
		`{"todoId":"` + todo + `","text":"  "}`:                                 "invalidProperties",
		`{"todoId":"nope","text":"x"}`:                                          "invalidProperties",
		`{"text":"x"}`:                                                          "invalidProperties",
		`{"todoId":"` + todo + `","text":"x","author":{}}`:                      "invalidProperties",
		`{"todoId":"` + todo + `","text":"` + strings.Repeat("x", 16385) + `"}`: "tooLarge",
	} {
		if set := ts.todo(t, "TodoComment/set", `,"create":{"c":`+body+`}`); path(set, "notCreated", "c", "type") != want {
			t.Errorf("%.80s: %s", body, asJSON(set))
		}
	}

	state := ts.todo(t, "TodoComment/get", "")["state"].(string)
	set = ts.todo(t, "TodoComment/set", `,"ifInState":"`+state+`","destroy":["`+mine+`","nope"]`)
	if asJSON(set["destroyed"]) != `["`+mine+`"]` || path(set, "notDestroyed", "nope", "type") != "notFound" {
		t.Errorf("%s", asJSON(set))
	}
	if ch := ts.todo(t, "TodoComment/changes", `,"sinceState":"`+state+`"`); asJSON(ch["destroyed"]) != `["`+mine+`"]` || ch["newState"] != set["newState"] {
		t.Errorf("%s", asJSON(ch))
	}
	if got := ts.todoError(t, "TodoComment/set", `,"ifInState":"`+state+`"`); got != "stateMismatch" {
		t.Errorf("%s", got)
	}
	ts.todo(t, "Todo/set", `,"destroy":["`+todo+`"]`)
	if got := ts.todo(t, "TodoComment/get", ""); asJSON(got["list"]) != "[]" {
		t.Errorf("the comments are left: %s", asJSON(got))
	}
}

// Another mailbox reaches neither the account nor, by their ids in its own, its todos and comments.
func TestTodosOfAnotherMailboxOverJMAP(t *testing.T) {
	ts, _ := newCalendarsServer(t)
	todo := made(t, ts.todo(t, "Todo/set", `,"create":{"t":{"title":"secret"}}`))["t"]
	comment := made(t, ts.todo(t, "TodoComment/set", `,"create":{"c":{"todoId":"`+todo+`","text":"secret"}}`))["c"]
	two := acct(mbTwo)
	r := ts.call(t, http.MethodPost, "/jmap/api", `{`+usingTodos+`,"methodCalls":[["Todo/get",{"accountId":"`+acct(mbOne)+`"},"a"],
		["Todo/get",{"accountId":"`+two+`","ids":["`+todo+`"]},"b"],["TodoComment/get",{"accountId":"`+two+`","ids":["`+comment+`"]},"c"],
		["Todo/set",{"accountId":"`+two+`","update":{"`+todo+`":{"title":"x"}},"destroy":["`+todo+`"]},"d"],
		["TodoComment/set",{"accountId":"`+two+`","create":{"n":{"todoId":"`+todo+`","text":"x"}},"destroy":["`+comment+`"]},"e"]]}`, userTwo, passTwo, nil)
	if strings.Contains(string(r.body), "secret") {
		t.Fatalf("%s", r.body)
	}
	rs := responses(t, r.json(t))
	if errType(t, rs, 0) != "accountNotFound" || len(args(t, rs, 1, "Todo/get")["notFound"].([]any)) != 1 || len(args(t, rs, 2, "TodoComment/get")["notFound"].([]any)) != 1 ||
		args(t, rs, 3, "Todo/set")["destroyed"].([]any) == nil || len(args(t, rs, 3, "Todo/set")["destroyed"].([]any)) != 0 ||
		path(args(t, rs, 4, "TodoComment/set"), "notCreated", "n", "type") != "invalidProperties" || path(args(t, rs, 4, "TodoComment/set"), "notDestroyed", comment, "type") != "notFound" {
		t.Fatalf("%v", rs)
	}
	if got := ts.todo(t, "Todo/get", ""); len(got["list"].([]any)) != 1 {
		t.Errorf("%s", asJSON(got))
	}
}

// The event source and a push subscription tell of a change of the todos by any protocol, and of nothing else.
func TestTodoPush(t *testing.T) {
	ts, e := pushSetup(t)
	cal := newCalDAV(t)
	ts.SetCalendars(cal)
	a := acct(mbOne)
	id, code := createSub(t, ts, e, `,"types":["Todo","TodoComment"]`)
	if res := pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`); res["notUpdated"] != nil {
		t.Fatalf("%v", res)
	}
	s := openStream(t, ts.url, "types=Todo,TodoComment&closeafter=no&ping=0", userOne, passOne)
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.conns[mbOne]) == 1
	})
	s.quiet(t, 100*time.Millisecond)
	next := func(what string, types ...string) map[string]any {
		t.Helper()
		changed := s.next(t, 5*time.Second).data["changed"].(map[string]any)[a].(map[string]any)
		if got := sortedKeys(changed); !slices.Equal(got, types) {
			t.Fatalf("%s: %v, want %v", what, got, types)
		}
		return changed
	}

	task := putTask(t, cal, "SUMMARY:from a phone")
	if changed := next("a to-do of another program", "Todo"); changed["Todo"] != ts.todo(t, "Todo/get", "")["state"] {
		t.Errorf("%v is not the state", changed)
	}
	pushed := path(e.next(t), "changed", a).(map[string]any)
	if pushed["Todo"] == nil {
		t.Errorf("web push: %v", pushed)
	}
	comment := made(t, ts.todo(t, "TodoComment/set", `,"create":{"c":{"todoId":"`+task+`","text":"hi"}}`))["c"]
	next("a comment", "Todo", "TodoComment")
	ts.todo(t, "TodoComment/set", `,"update":{"`+comment+`":{"text":"hi there"}}`)
	next("an edit", "TodoComment")

	snap, err := cal.Snapshot(accOne)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cal.CreateEvent(accOne, snap.Calendars[0].ID, []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:e\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:20261220T100000Z\r\nSUMMARY:S\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"), caldav.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	h := ts.handle(t, mbOne)
	appendMsg(t, h, h.Inbox(), 0)
	s.quiet(t, 150*time.Millisecond)
}
