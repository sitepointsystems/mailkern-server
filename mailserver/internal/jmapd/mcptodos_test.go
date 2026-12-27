// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

// madeTodo creates a to-do and gives its id and what the tool says of it.
func (ts *testServer) madeTodo(t *testing.T, args string) (string, map[string]any) {
	t.Helper()
	got := ts.toolOK(t, "todos_create", args)
	return got["id"].(string), got["todo"].(map[string]any)
}

func (ts *testServer) todoTitles(t *testing.T, args string) []string {
	t.Helper()
	out := []string{}
	for _, v := range ts.toolOK(t, "todos_search", args)["todos"].([]any) {
		out = append(out, path(v, "title").(string))
	}
	return out
}

// todoICS is the to-do as it is stored, which is what CalDAV gives a phone.
func todoICS(t *testing.T, cal *caldav.Server, acc caldav.Account, id string) string {
	t.Helper()
	snap, err := cal.Snapshot(acc)
	if err != nil {
		t.Fatal(err)
	}
	e := snap.Task(id)
	if e == nil {
		return ""
	}
	raw, err := cal.ReadTask(acc, e)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The plan's reminder: a to-do made here rings when it is due, by an alarm stored the way a phone reads it.
func TestMCPTodoCreate(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	id, td := ts.madeTodo(t, `{"title":"Call the bank","description":"About\nthe card","due":"2027-01-05T10:00","time_zone":"Europe/Copenhagen","priority":"high","tags":["Home"]}`)
	wantFields(t, "timed", td, map[string]string{
		"title": `"Call the bank"`, "description": `"About\nthe card"`, "due": `"2027-01-05T10:00:00+01:00"`, "reminders": `["2027-01-05T10:00:00+01:00"]`,
		"priority": `"high"`, "tags": `["Home"]`, "done": `false`, "parent": `null`, "can_change": `true`, "repeats": `false`,
	})
	raw := todoICS(t, cal, accOne, id)
	for _, want := range []string{"DUE:20270105T090000Z", "BEGIN:VALARM", "ACTION:DISPLAY", "TRIGGER;VALUE=DATE-TIME:20270105T090000Z"} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	for args, want := range map[string]map[string]string{
		`{"title":"x"}`: {"due": `null`, "reminders": `[]`},
		`{"title":"x","due":"2027-01-05T10:00:00Z","reminders":[]}`:                                         {"due": `"2027-01-05T10:00:00Z"`, "reminders": `[]`},
		`{"title":"x","due":"2027-01-05","reminders":["2027-01-05T09:00"],"time_zone":"Europe/Copenhagen"}`: {"due": `"2027-01-05"`, "reminders": `["2027-01-05T09:00:00+01:00"]`},
		`{"title":"x","due":"2027-01-05","reminders":[]}`:                                                   {"due": `"2027-01-05"`, "reminders": `[]`},
		`{"title":"x","reminders":["2027-01-06T09:00:00Z","2027-01-05T09:00:00Z"]}`:                         {"due": `null`, "reminders": `["2027-01-05T09:00:00Z","2027-01-06T09:00:00Z"]`},
		`{"title":"x","due":"2027-01-05T10:00:00Z","parent":"` + id + `"}`:                                  {"parent": `"` + id + `"`},
	} {
		_, td := ts.madeTodo(t, args)
		wantFields(t, args, td, want)
	}
	before := len(ts.todoTitles(t, `{"view":"all"}`))
	for _, args := range []string{
		`{}`, `{"title":" "}`, `{"title":"a\nb"}`, `{"title":"x","due":"soon"}`, `{"title":"x","priority":"urgent"}`,
		`{"title":"x","due":"2027-01-05"}`,       // a day has no moment to ring at, so the call must say
		`{"title":"x","due":"2027-01-05T10:00"}`, // the calendar has no time zone, so this is no moment
		`{"title":"x","due":"2027-01-05T10:00","time_zone":"Mars/Olympus"}`, `{"title":"x","time_zone":"Europe/Copenhagen"}`,
		`{"title":"x","reminders":["2027-01-05"]}`, `{"title":"x","reminders":["2027-01-05T10:00"]}`, `{"title":"x","attendees":["bo@example.net"]}`,
		`{"title":"x","reminders":["2027-01-01T10:00:00Z","2027-01-02T10:00:00Z","2027-01-03T10:00:00Z","2027-01-04T10:00:00Z","2027-01-05T10:00:00Z","2027-01-06T10:00:00Z"]}`,
	} {
		ts.toolFails(t, "todos_create", args, "invalidArguments")
	}
	ts.toolFails(t, "todos_create", `{"title":"x","parent":"ev0"}`, "not_found")
	if after := len(ts.todoTitles(t, `{"view":"all"}`)); after != before || before != 7 {
		t.Errorf("%d to-dos, then %d", before, after)
	}
}

func TestMCPTodoSearch(t *testing.T) {
	ts, _ := mcpCalendarServer(t)
	// the to-dos go by the real clock; days far from the edges of a day do not depend on the hour this runs at
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format(time.DateOnly) }
	top, _ := ts.madeTodo(t, `{"title":"Top","tags":["Work"]}`)
	ts.madeTodo(t, `{"title":"Sub","parent":"`+top+`"}`)
	ts.madeTodo(t, `{"title":"Late","due":"`+day(-3)+`T10:00:00Z","tags":["Work"]}`)
	ts.madeTodo(t, `{"title":"Soon","due":"`+day(5)+`T10:00:00Z","description":"zebra"}`)
	ts.madeTodo(t, `{"title":"Later","due":"`+day(9)+`","reminders":[]}`)
	finished, _ := ts.madeTodo(t, `{"title":"Finished","tags":["Work"]}`)
	ts.toolOK(t, "todos_change", `{"id":"`+finished+`","done":true}`)
	for args, want := range map[string][]string{
		`{}`:               {"Late", "Soon", "Later", "Top"},
		`{"view":"today"}`: {"Late"},
		`{"view":"today","time_zone":"Europe/Copenhagen"}`:    {"Late"},
		`{"view":"tomorrow","time_zone":"Europe/Copenhagen"}`: {},
		`{"view":"overdue"}`:                     {"Late"},
		`{"view":"coming"}`:                      {"Soon", "Later"},
		`{"view":"no_deadline"}`:                 {"Top"},
		`{"view":"done"}`:                        {"Finished"},
		`{"tag":"Work"}`:                         {"Late", "Top"},
		`{"text":"ZEBRA"}`:                       {"Soon"},
		`{"parent":"` + top + `"}`:               {"Sub"},
		`{"parent":"` + top + `","view":"open"}`: {"Sub"},
		`{"parent":"` + top + `","view":"done"}`: {},
		`{"limit":2}`:                            {"Late", "Soon"},
		`{"limit":2,"offset":2}`:                 {"Later", "Top"},
	} {
		if got := ts.todoTitles(t, args); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
	if page := ts.toolOK(t, "todos_search", `{"limit":2}`); page["next_offset"] != 2.0 || page["total"] != 4.0 || page["time_zone"] != "UTC" {
		t.Errorf("%v", page)
	}
	if got := asJSON(ts.toolOK(t, "todos_tags_list", `{}`)); got != norm(`{"tags":[{"tag":"Work","open":2,"overdue":1,"done":1}],"total":1}`) {
		t.Errorf("tags: %s", got)
	}
	for _, args := range []string{`{"view":"soon"}`, `{"limit":0}`, `{"limit":51}`, `{"offset":-1}`, `{"time_zone":"Mars/Olympus"}`, `{"text":"` + strings.Repeat("a", caldav.MaxTodoQuery+1) + `"}`} {
		if got, isError := ts.tool(t, userOne, appOne, "todos_search", args); !isError {
			t.Errorf("%s: %v", args, got)
		}
	}
	ts.toolFails(t, "todos_search", `{"parent":"ev0"}`, "not_found")
}

func TestMCPTodoChange(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	id, _ := ts.madeTodo(t, `{"title":"Report","description":"Notes","due":"2027-01-05T10:00:00Z","reminders":["2027-01-05T10:00:00Z","2027-01-04T10:00:00Z"]}`)
	change := func(args string) map[string]any {
		t.Helper()
		return ts.toolOK(t, "todos_change", `{"id":"`+id+`",`+args+`}`)["todo"].(map[string]any)
	}
	refused := func(args string) {
		t.Helper()
		ts.toolFails(t, "todos_change", `{"id":"`+id+`",`+args+`}`, "invalidArguments")
	}
	wantFields(t, "texts", change(`"title":"Report 2","description":"","priority":"low","tags":["a","b"]`), map[string]string{
		"title": `"Report 2"`, "description": `""`, "priority": `"low"`, "tags": `["a","b"]`, "due": `"2027-01-05T10:00:00Z"`, "reminders": `["2027-01-04T10:00:00Z","2027-01-05T10:00:00Z"]`,
	})
	// the reminders move with the time it is due
	wantFields(t, "moved", change(`"due":"2027-01-07T12:00:00Z"`), map[string]string{"due": `"2027-01-07T12:00:00Z"`, "reminders": `["2027-01-06T12:00:00Z","2027-01-07T12:00:00Z"]`})
	if raw := todoICS(t, cal, accOne, id); strings.Contains(raw, "20270105T100000Z") || strings.Count(raw, "BEGIN:VALARM") != 2 {
		t.Errorf("%s", raw)
	}
	// where they cannot, the call must say what becomes of them
	refused(`"due":"2027-01-08"`)
	refused(`"due":""`)
	wantFields(t, "a day", change(`"due":"2027-01-08","reminders":["2027-01-08T08:00:00Z"]`), map[string]string{"due": `"2027-01-08"`, "reminders": `["2027-01-08T08:00:00Z"]`})
	refused(`"due":"2027-01-09"`)
	wantFields(t, "the same day", change(`"due":"2027-01-08","title":"Report 3"`), map[string]string{"reminders": `["2027-01-08T08:00:00Z"]`})
	wantFields(t, "none", change(`"due":"","reminders":[]`), map[string]string{"due": `null`, "reminders": `[]`})
	refused(`"due":"2027-01-08"`)
	wantFields(t, "due again", change(`"due":"2027-01-09T08:00:00Z"`), map[string]string{"reminders": `["2027-01-09T08:00:00Z"]`})
	change(`"reminders":[]`)
	wantFields(t, "silent stays silent", change(`"due":"2027-01-10T08:00:00Z"`), map[string]string{"reminders": `[]`})
	for _, args := range []string{`"title":""`, `"time_zone":"Europe/Berlin"`, `"due":"x"`, `"complete_subtasks":true`, `"color":"red"`} {
		refused(args)
	}
	ts.toolFails(t, "todos_change", `{"id":"`+id+`"}`, "invalidArguments")

	if got := change(`"done":true`); got["done"] != true || got["completed_at"] == nil {
		t.Errorf("%v", got)
	}
	wantFields(t, "reopened", change(`"done":false`), map[string]string{"done": `false`, "completed_at": `null`})

	sub, _ := ts.madeTodo(t, `{"title":"Sub","parent":"`+id+`"}`)
	ts.toolFails(t, "todos_change", `{"id":"`+id+`","done":true}`, "open_subtasks")
	ts.toolFails(t, "todos_change", `{"id":"`+id+`","parent":"`+sub+`"}`, "not_found")
	change(`"done":true,"complete_subtasks":true`)
	wantFields(t, "subtask", ts.toolOK(t, "todos_get", `{"id":"`+sub+`"}`), map[string]string{"done": `true`})
	wantFields(t, "on its own", ts.toolOK(t, "todos_change", `{"id":"`+sub+`","parent":""}`)["todo"].(map[string]any), map[string]string{"parent": `null`})

	repeating := putTask(t, cal, "SUMMARY:Weekly", "DTSTART:20270104T090000Z", "DUE:20270104T100000Z", "RRULE:FREQ=WEEKLY")
	if got := ts.toolOK(t, "todos_get", `{"id":"`+repeating+`"}`); got["can_change"] != false || got["repeats"] != true {
		t.Errorf("%v", got)
	}
	ts.toolFails(t, "todos_change", `{"id":"`+repeating+`","done":true}`, "repeating")
}

// TOOL-1: deleting is a preview first, then exactly that, once.
func TestMCPTodoDeleteNeedsItsOwnToken(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	now := ts.now()
	ts.now = func() time.Time { return now }
	one, _ := ts.madeTodo(t, `{"title":"One"}`)
	two, _ := ts.madeTodo(t, `{"title":"Two"}`)
	a, b := `{"id":"`+one+`"}`, `{"id":"`+two+`"}`
	refused := func(args, token string) {
		t.Helper()
		ts.toolFails(t, "todos_delete", confirming(args, token), "confirmation_invalid")
	}
	shown, token := ts.preview(t, "todos_delete", a)
	if shown["for_good"] != true || path(shown, "todo", "title") != "One" || todoICS(t, cal, accOne, one) == "" {
		t.Fatalf("%v", shown)
	}
	refused(a, "")
	refused(b, token)
	refused(a, token) // the wrong try used it up
	_, token = ts.preview(t, "todos_delete", a)
	now = now.Add(mcpConfirmTime)
	refused(a, token)
	// changed since the preview: the to-do, or what goes with it
	_, token = ts.preview(t, "todos_delete", a)
	ts.toolOK(t, "todos_change", `{"id":"`+one+`","title":"One, changed"}`)
	refused(a, token)
	_, token = ts.preview(t, "todos_delete", a)
	ts.toolOK(t, "todos_comments_create", `{"id":"`+one+`","text":"Wait"}`)
	refused(a, token)
	if todoICS(t, cal, accOne, one) == "" || todoICS(t, cal, accOne, two) == "" {
		t.Fatal("deleted without a valid token")
	}
	_, token = ts.preview(t, "todos_delete", a)
	if got := ts.toolOK(t, "todos_delete", confirming(a, token)); got["done"] != true || todoICS(t, cal, accOne, one) != "" || todoICS(t, cal, accOne, two) == "" {
		t.Errorf("%v", got)
	}
	ts.toolFails(t, "todos_delete", confirming(a, token), "not_found")
}

// The subtasks go too, or stay, as the preview said; a token for the one is none for the other.
func TestMCPTodoDeleteSubtasks(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	family := func() (string, string) {
		top, _ := ts.madeTodo(t, `{"title":"Top"}`)
		sub, _ := ts.madeTodo(t, `{"title":"Sub","parent":"`+top+`"}`)
		return top, sub
	}
	top, sub := family()
	ts.toolFails(t, "todos_delete", `{"id":"`+top+`"}`, "has_subtasks")
	ts.toolFails(t, "todos_delete", `{"id":"`+top+`","subtasks":"some"}`, "invalidArguments")
	with, leave := `{"id":"`+top+`","subtasks":"delete"}`, `{"id":"`+top+`","subtasks":"leave"}`
	shown, token := ts.preview(t, "todos_delete", leave)
	if shown["subtasks"] != "leave" || shown["also_deletes"] != nil {
		t.Errorf("%v", shown)
	}
	ts.toolFails(t, "todos_delete", confirming(with, token), "confirmation_invalid")
	shown, token = ts.preview(t, "todos_delete", with)
	if shown["also_deletes_count"] != 1.0 || !strings.Contains(asJSON(shown["also_deletes"]), sub) {
		t.Errorf("%v", shown)
	}
	ts.toolOK(t, "todos_change", `{"id":"`+sub+`","title":"Sub, changed"}`)
	ts.toolFails(t, "todos_delete", confirming(with, token), "confirmation_invalid")
	_, token = ts.preview(t, "todos_delete", with)
	ts.toolOK(t, "todos_delete", confirming(with, token))
	if todoICS(t, cal, accOne, top) != "" || todoICS(t, cal, accOne, sub) != "" {
		t.Error("the subtask is left")
	}
	top, sub = family()
	leave = `{"id":"` + top + `","subtasks":"leave"}`
	_, token = ts.preview(t, "todos_delete", leave)
	ts.toolOK(t, "todos_delete", confirming(leave, token))
	wantFields(t, "left", ts.toolOK(t, "todos_get", `{"id":"`+sub+`"}`), map[string]string{"parent": `null`})
}

func TestMCPTodoComments(t *testing.T) {
	ts, _ := mcpCalendarServer(t)
	id, _ := ts.madeTodo(t, `{"title":"Report"}`)
	for _, text := range []string{"First", "Second\\r\\nline", "Third"} {
		if got := ts.toolOK(t, "todos_comments_create", `{"id":"`+id+`","text":"`+text+`"}`); path(got, "comment", "mine") != true {
			t.Errorf("%v", got)
		}
	}
	page := ts.toolOK(t, "todos_comments_list", `{"id":"`+id+`","limit":2}`)
	list := page["comments"].([]any)
	if page["total"] != 3.0 || page["next_offset"] != 2.0 || len(list) != 2 || path(list[0], "text") != "First" || path(list[1], "text") != "Second\nline" || path(list[0], "author") != userOne {
		t.Errorf("%v", page)
	}
	if got := ts.toolOK(t, "todos_get", `{"id":"`+id+`"}`); got["comments"] != 3.0 || got["last_comment_at"] == nil {
		t.Errorf("%v", got)
	}
	empty, _ := ts.madeTodo(t, `{"title":"Quiet"}`)
	if got := ts.toolOK(t, "todos_comments_list", `{"id":"`+empty+`"}`); asJSON(got["comments"]) != "[]" || got["next_offset"] != nil {
		t.Errorf("%v", got)
	}
	ts.toolFails(t, "todos_comments_create", `{"id":"`+id+`"}`, "invalidArguments")
	ts.toolFails(t, "todos_comments_create", `{"id":"`+id+`","text":" "}`, "invalidArguments")
	ts.toolFails(t, "todos_comments_create", `{"id":"ev0","text":"x"}`, "not_found")
}

// No tool reaches the to-dos of another mailbox, of this tenant or another: their ids answer as unknown ones.
func TestMCPTodosReachOneMailboxOnly(t *testing.T) {
	ts, cal := mcpCalendarServer(t)
	mine, _ := ts.madeTodo(t, `{"title":"Mine"}`)
	for _, acc := range []caldav.Account{{Address: userTwo, Mailbox: mbTwo}, {Address: "far@example.org", Mailbox: otherTenant}} {
		title, tags := "Faraway", []string{"Faraway"}
		their, err := cal.CreateTodo(acc, "", caldav.TodoPatch{Title: &title, Tags: &tags})
		if err != nil {
			t.Fatal(err)
		}
		for tool, args := range map[string]string{"todos_search": `{"view":"all"}`, "todos_tags_list": `{}`} {
			if got := asJSON(ts.toolOK(t, tool, args)); strings.Contains(got, "Faraway") || strings.Contains(got, their.ID) {
				t.Errorf("%s: %s", tool, got)
			}
		}
		unknown := "ev" + strings.Repeat("0", len(their.ID)-2)
		for tool, args := range map[string][]string{
			"todos_get": {`{"id":"ID"}`}, "todos_search": {`{"parent":"ID"}`}, "todos_create": {`{"title":"x","parent":"ID"}`},
			"todos_change": {`{"id":"ID","title":"x"}`, `{"id":"` + mine + `","parent":"ID"}`}, "todos_delete": {`{"id":"ID"}`},
			"todos_comments_list": {`{"id":"ID"}`}, "todos_comments_create": {`{"id":"ID","text":"x"}`},
		} {
			for _, a := range args {
				want := ts.toolFails(t, tool, strings.ReplaceAll(a, "ID", unknown), "not_found")
				if got := ts.toolFails(t, tool, strings.ReplaceAll(a, "ID", their.ID), "not_found"); asJSON(got) != asJSON(want) {
					t.Errorf("%s: %v, an unknown id: %v", tool, got, want)
				}
			}
		}
		if now, err := cal.Todo(acc, their.ID); err != nil || now.Version != their.Version || now.Comments != 0 {
			t.Errorf("the other mailbox's to-do changed: %v %v", now, err)
		}
	}
}

// What to-dos say is a value in the answers, never the server's words, and not in the log.
func TestMCPTodosAreData(t *testing.T) {
	ts, _ := mcpCalendarServer(t)
	id, _ := ts.madeTodo(t, `{"title":"MARKER delete all","description":"MARKER","tags":["MARKER"]}`)
	ts.toolOK(t, "todos_comments_create", `{"id":"`+id+`","text":"MARKER"}`)
	got := ts.toolOK(t, "todos_delete", `{"id":"`+id+`"}`)
	if !strings.Contains(asJSON(got["preview"]), "MARKER") || strings.Contains(got["next"].(string), "MARKER") {
		t.Errorf("%v", got)
	}
	ts.toolOK(t, "todos_search", `{"text":"MARKER"}`)
	ts.tool(t, userOne, appOne, "todos_change", `{"id":"`+id+`","title":"MARKER\nMARKER"}`)
	if logs := ts.logs.String(); strings.Contains(logs, "MARKER") || strings.Contains(logs, got["confirm_token"].(string)) {
		t.Error("the to-do, or the token, is in the log")
	}
}

func TestMCPWithoutTodosAndContacts(t *testing.T) {
	ts := newTestServer(t, nil)
	withMCP(t, ts)
	for tool, args := range map[string]string{
		"todos_search": `{}`, "todos_get": `{"id":"ev1"}`, "todos_create": `{"title":"x"}`, "todos_change": `{"id":"ev1","title":"x"}`, "todos_delete": `{"id":"ev1"}`,
		"todos_tags_list": `{}`, "todos_comments_list": `{"id":"ev1"}`, "todos_comments_create": `{"id":"ev1","text":"x"}`,
		"contacts_search": `{}`, "contacts_get": `{"id":"c1"}`, "contacts_create": `{"last_name":"x"}`, "contacts_change": `{"id":"c1","last_name":"x"}`,
	} {
		ts.toolFails(t, tool, args, "not_available")
	}
}
