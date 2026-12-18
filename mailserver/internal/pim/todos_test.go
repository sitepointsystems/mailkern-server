// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pim

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

type noLogins struct{}

func (noLogins) Authenticate(w http.ResponseWriter, _ *http.Request) (caldav.Account, bool) {
	http.Error(w, "no", http.StatusUnauthorized)
	return caldav.Account{}, false
}

// todoAPI serves the todo calls of a real calendar store.
func todoAPI(t testing.TB) http.Handler {
	t.Helper()
	st, err := caldav.OpenStorage(t.TempDir(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := caldav.New(caldav.DefaultConfig(), noLogins{}, nil, st, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return Handler(srv, nil, nil, token, quiet)
}

// ask makes a call for the mailbox and reads the answer's object.
func ask(t *testing.T, h http.Handler, path, fields string, status int) map[string]any {
	t.Helper()
	w := call(t, h, "/internal/v1/"+path, body(`,"address":"a@example.com"`+fields))
	if w.Code != status {
		t.Fatalf("%s %s: %d %s", path, fields, w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every todo call, over the store: the fields have the names and forms of the API in docs/TODOS.md.
func TestTodoCalls(t *testing.T) {
	h := todoAPI(t)
	p := ask(t, h, "todos/create", `,"title":"Trip"`, 200)
	parent := p["id"].(string)
	for _, f := range []string{"due", "parent", "completed_at", "last_comment_at"} {
		if v, ok := p[f]; !ok || v != nil {
			t.Fatalf("%s is null: %v", f, p)
		}
	}
	td := ask(t, h, "todos/create", `,"title":"Tickets","description":"Two","priority":"high","due":"2026-12-14T14:00:00Z","tags":["Work"],"parent":"`+parent+`"`, 200)
	id, version := td["id"].(string), td["version"].(string)
	if td["title"] != "Tickets" || td["description"] != "Two" || td["priority"] != "high" || td["due"] != "2026-12-14T14:00:00Z" || td["parent"] != parent || td["done"] != false || td["recurring"] != false {
		t.Fatalf("%v", td)
	}
	if got := ask(t, h, "todos/get", `,"todo":"`+id+`"`, 200); got["version"] != version || got["uid"] != td["uid"] {
		t.Fatalf("%v", got)
	}
	list := ask(t, h, "todos/list", `,"time_zone":"Europe/Copenhagen"`, 200)
	todos := list["todos"].([]any)
	first := todos[0].(map[string]any)
	if list["total"] != 1.0 || list["next"] != -1.0 || first["id"] != parent || first["subtask_count"] != 1.0 || first["has_description"] != false || first["overdue"] != false {
		t.Fatalf("the open todos without subtasks: %v", list)
	}
	if _, ok := first["description"]; ok {
		t.Fatal("a list has no descriptions")
	}
	if l := ask(t, h, "todos/list", `,"time_zone":"UTC","parent":"`+parent+`","tag":"Work","q":"TICK","done":false`, 200); l["total"] != 1.0 {
		t.Fatalf("%v", l)
	}
	if l := ask(t, h, "todos/list", `,"time_zone":"UTC","parent":null`, 200); l["total"] != 1.0 {
		t.Fatalf("%v", l)
	}
	tags := ask(t, h, "todos/tags", `,"time_zone":"UTC"`, 200)
	if tag := tags["tags"].([]any)[0].(map[string]any); tag["tag"] != "Work" || tag["open"] != 0.0 || tags["all"].(map[string]any)["no_deadline"] != 1.0 {
		t.Fatalf("%v", tags)
	}
	up := ask(t, h, "todos/update", `,"todo":"`+id+`","due":null,"version":"`+version+`"`, 200)
	if up["due"] != nil || up["title"] != "Tickets" || up["parent"] != parent {
		t.Fatalf("%v", up)
	}

	key, person := `,"author":{"kind":"key","id":"key_1","name":"Nexus"}`, `,"author":{"kind":"person","id":"u1","name":"one@example.com"}`
	c := ask(t, h, "todo-comments/create", `,"todo":"`+id+`","text":"Shall I?"`+key, 200)
	comment := c["id"].(string)
	if c["todo"] != id || c["mine"] != true || c["edited_at"] != nil || len(c["created_at"].(string)) != len("2026-12-14T10:00:00.000Z") || c["author"].(map[string]any)["name"] != "Nexus" {
		t.Fatalf("%v", c)
	}
	cl := ask(t, h, "todo-comments/list", `,"since":"`+c["created_at"].(string)+`"`+person, 200)
	if cl["total"] != 1.0 || cl["comments"].([]any)[0].(map[string]any)["mine"] != false {
		t.Fatalf("%v", cl)
	}
	if e := ask(t, h, "todo-comments/update", `,"comment":"`+comment+`","text":"x"`+person, 403); e["error"] != "not_the_author" {
		t.Fatalf("%v", e)
	}
	if e := ask(t, h, "todo-comments/update", `,"comment":"`+comment+`","text":"Done."`+key, 200); e["text"] != "Done." || e["edited_at"] == nil {
		t.Fatalf("%v", e)
	}

	for _, x := range []struct {
		path, fields string
		status       int
		code         string
	}{
		{"todos/update", `,"todo":"` + id + `","title":"x","version":"` + version + `"`, 409, "changed"},
		{"todos/complete", `,"todo":"` + parent + `"`, 409, "open_subtasks"},
		{"todos/complete", `,"todo":"` + parent + `","subtasks":"destroy"`, 400, "invalid_request"},
		{"todos/delete", `,"todo":"` + parent + `"`, 409, "has_subtasks"},
		{"todos/get", `,"todo":"nope"`, 404, "not_found"},
		{"todos/get", ``, 400, "invalid_request"},
		{"todos/create", ``, 422, "invalid_field"},
		{"todos/create", `,"title":"x","priority":"urgent"`, 422, "invalid_field"},
		{"todos/create", `,"title":"x","parent":"` + id + `"`, 422, "invalid_field"},
		{"todos/create", `,"title":"x","due":""`, 400, "invalid_request"},
		{"todos/create", `,"title":"x","uid":"chosen"`, 400, "invalid_request"},
		{"todos/list", ``, 422, "invalid_field"},
		{"todos/list", `,"time_zone":"Nowhere"`, 422, "invalid_field"},
		{"todos/list", `,"time_zone":"UTC","view":"later"`, 400, "invalid_request"},
		{"todos/list", `,"time_zone":"UTC","limit":1001`, 400, "invalid_request"},
		{"todo-comments/create", `,"todo":"` + id + `","text":" "` + key, 422, "invalid_field"},
		{"todo-comments/create", `,"todo":"` + id + `","text":"x"`, 400, "invalid_request"},
		{"todo-comments/create", `,"todo":"` + id + `","text":"x","author":{"kind":"robot","id":"1"}`, 400, "invalid_request"},
		{"todo-comments/list", `,"todo":"nope"`, 404, "not_found"},
		{"todo-comments/delete", `,"comment":"nope"` + key, 404, "not_found"},
	} {
		if e := ask(t, h, x.path, x.fields, x.status); e["error"] != x.code {
			t.Errorf("%s %s: %v", x.path, x.fields, e)
		}
	}

	if d := ask(t, h, "todo-comments/delete", `,"comment":"`+comment+`"`+key, 200); d["todo"] != id {
		t.Fatalf("%v", d)
	}
	if d := ask(t, h, "todos/complete", `,"todo":"`+parent+`","subtasks":"complete"`, 200); d["done"] != true || d["open_subtask_count"] != 0.0 || d["completed_at"] == nil {
		t.Fatalf("%v", d)
	}
	if d := ask(t, h, "todos/reopen", `,"todo":"`+id+`"`, 200); d["done"] != false || d["completed_at"] != nil {
		t.Fatalf("%v", d)
	}
	ask(t, h, "todos/delete", `,"todo":"`+parent+`","subtasks":"destroy"`, 200)
	if l := ask(t, h, "todos/list", `,"time_zone":"UTC","done":false`, 200); l["total"] != 0.0 {
		t.Fatalf("%v", l)
	}
}

// The calls need the token and POST, and answer 503 without the calendars.
func TestTodoCallsAreGuarded(t *testing.T) {
	h := todoAPI(t)
	for _, p := range []string{"todos/list", "todos/get", "todos/create", "todos/update", "todos/complete", "todos/reopen", "todos/delete", "todos/tags", "todo-comments/list", "todo-comments/create", "todo-comments/update", "todo-comments/delete"} {
		if w := call(t, h, "/internal/v1/"+p, body(""), "Authorization: Bearer wrong"); w.Code != http.StatusUnauthorized {
			t.Errorf("%s with a wrong token: %d", p, w.Code)
		}
		if w := call(t, Handler(nil, nil, nil, token, quiet), "/internal/v1/"+p, body("")); w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "todos_unavailable" {
			t.Errorf("%s without calendars: %d", p, w.Code)
		}
	}
	// a description at its limit, every byte escaped, fits; a larger body does not
	if w := call(t, h, "/internal/v1/todos/create", body(`,"address":"a@example.com","title":"x","description":"`+strings.Repeat(`a`, caldav.MaxDescriptionBytes)+`"`)); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call(t, h, "/internal/v1/todos/create", body(`,"address":"a@example.com","title":"`+strings.Repeat("x", MaxTodoBody)+`"`)); w.Code != http.StatusBadRequest {
		t.Fatal(w.Code)
	}
}

// FuzzDecodeTodo: any request body is refused or gives valid store ids and values within their limits; and the calls
// answer whatever was read without a 5xx.
func FuzzDecodeTodo(f *testing.F) {
	f.Add("todos/list", []byte(body(`,"time_zone":"UTC","view":"today","tag":"a","parent":null,"done":true,"q":"x","limit":5,"offset":1`)))
	f.Add("todos/create", []byte(body(`,"address":"a@example.com","title":"a","description":"b","priority":"low","due":"2026-12-14","tags":["a",""],"parent":null`)))
	f.Add("todos/update", []byte(body(`,"address":"a@example.com","todo":"x","due":null,"version":"v"`)))
	f.Add("todo-comments/create", []byte(body(`,"todo":"x","text":"t","author":{"kind":"key","id":"k","name":"n"}`)))
	f.Add("todo-comments/list", []byte(body(`,"since":"2026-12-13T10:05:42.118Z"`)))
	f.Add("todos/list", []byte(`{"tenant":"../x","mailbox":"y"}`))
	h := todoAPI(f)
	f.Fuzz(func(t *testing.T, path string, data []byte) {
		req, err := DecodeTodo(bytes.NewReader(data))
		if err != nil {
			return
		}
		if len(data) > MaxTodoBody || !req.account().Mailbox.Valid() || req.Limit < 0 || req.Limit > caldav.MaxTodosPage || req.Offset < 0 ||
			req.Author != nil && !req.Author.Valid() || req.Address != "" && !validAddress(req.Address) {
			t.Fatalf("%+v", req)
		}
		if strings.ContainsAny(path, "?#% ") || !strings.HasPrefix(path, "todo") {
			return
		}
		if req.Tenant != tenant || req.Mailbox != mailbox {
			return // one mailbox, so the store stays small
		}
		for _, p := range []string{"todos/list", "todos/create", "todos/update", "todos/tags", "todo-comments/create", "todo-comments/list", "todos/delete"} {
			if w := call(t, h, "/internal/v1/"+p, string(data)); w.Code >= 500 {
				t.Fatalf("%s: %d %s", p, w.Code, w.Body.String())
			}
		}
	})
}
