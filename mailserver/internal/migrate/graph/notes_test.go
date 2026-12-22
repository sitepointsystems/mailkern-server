// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// The fake Graph's notes, as Microsoft's page of GET /me/notes and the plan's probe have them: pages by a next link,
// deleted notes among them with isDeleted.

// listNotes answers a page of pageSize notes.
func (g *fakeGraph) listNotes(w http.ResponseWriter, q url.Values) {
	if q.Get("$select") != noteFields {
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
		return
	}
	at, _ := strconv.Atoi(q.Get("$skiptoken"))
	end := min(at+g.pageSize, len(g.notes))
	out := map[string]any{"value": append([]map[string]any{}, g.notes[at:end]...)}
	if end < len(g.notes) {
		q.Set("$skiptoken", strconv.Itoa(end))
		out["@odata.nextLink"] = g.srv.URL + "/v1.0/me/notes?" + q.Encode()
	}
	writeJSON(w, 200, out)
}

// note makes or changes a note; change is applied to its JSON.
func (g *fakeGraph) note(id string, change map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := slices.IndexFunc(g.notes, func(n map[string]any) bool { return n["id"] == id })
	if i < 0 {
		g.notes = append(g.notes, map[string]any{"id": id, "changeKey": "ck-1", "subject": "", "categories": []string{}, "isDeleted": false,
			"hasAttachments": false, "createdDateTime": "2025-02-03T04:05:06Z", "lastModifiedDateTime": "2025-03-04T05:06:07Z",
			"body": map[string]any{"contentType": "html", "content": ""}})
		i = len(g.notes) - 1
	}
	maps.Copy(g.notes[i], change)
}

func outlookBody(inner string) map[string]any {
	return map[string]any{"contentType": "html", "content": "<html><head>\r\n<meta http-equiv=\"Content-Type\" content=\"text/html; charset=utf-8\"><style>p{margin:0}</style></head><body>" + inner + "</body></html>"}
}

type notesEnv struct {
	*env
	url string // the JMAP server's
}

// only is the one login of the JMAP server.
type only struct{}

func (only) Authenticate(context.Context, string, string, netip.Addr) (jmapd.Account, error) {
	return jmapd.Account{Address: "person@example.com", Tenant: "tnt_test", Mailbox: mb}, nil
}

func newNotesEnv(t *testing.T) *notesEnv {
	t.Helper()
	v := &notesEnv{env: newEnv(t)}
	srv, err := jmapd.New(jmapd.DefaultConfig(), only{}, v.st, slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	v.url = hs.URL
	return v
}

func (v *notesEnv) jmap(t *testing.T, method, path, body string) map[string]any {
	t.Helper()
	req, err := http.NewRequest(method, v.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("person@example.com", "mailkern test password")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if resp.StatusCode != 200 || json.Unmarshal(data, &out) != nil {
		t.Fatalf("%s: %d %s", path, resp.StatusCode, data)
	}
	return out
}

// view are the notes as the notes views get them (Note/get), by their title.
func (v *notesEnv) view(t *testing.T) map[string]map[string]any {
	t.Helper()
	session := v.jmap(t, http.MethodGet, "/jmap/session", "")
	account := ""
	for id := range session["accounts"].(map[string]any) {
		account = id
	}
	answer := v.jmap(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","`+jmapd.CapNotes+`"],"methodCalls":[["Note/get",{"accountId":"`+account+`"},"g"]]}`)
	call := answer["methodResponses"].([]any)[0].([]any)
	if call[0] != "Note/get" {
		t.Fatalf("%v", call)
	}
	out := map[string]map[string]any{}
	for _, n := range call[1].(map[string]any)["list"].([]any) {
		note := n.(map[string]any)
		out[note["title"].(string)] = note
	}
	return out
}

// run is one run of an import with the notes or without, with a source of its own as every run has.
func (v *notesEnv) run(t *testing.T, notes bool) migrate.Progress {
	t.Helper()
	cfg := v.g.config()
	cfg.Notes = notes
	tokens, err := NewTokens(cfg, v.g.refresh)
	if err != nil {
		t.Fatal(err)
	}
	src, err := New(cfg, tokens)
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: src, CatchUp: true, Notes: notes, Account: "person@source.example"})
	if err != nil || p.State != migrate.StateFinished {
		t.Fatalf("%+v %v", p, err)
	}
	noSecrets(t, "the log", v.logs.String())
	return p
}

// The slice's acceptance: a note arrives in the notes views with its text, categories and dates, a second run
// replaces nothing and adds nothing, and an edited note replaces its message.
func TestNotesIntoTheNotesViews(t *testing.T) {
	v := newNotesEnv(t)
	v.g.note("AAMk-n1", map[string]any{"subject": "Shopping", "categories": []string{"Blue category", "Hjem, æøå"}, "body": outlookBody("<div>Shopping</div>\r\n<div>Milk &amp; <b>bread</b></div>")})
	v.g.note("AAMk-n2", map[string]any{"subject": "Gone", "isDeleted": true, "body": outlookBody("Gone")})
	v.g.note("AAMk-n3", map[string]any{"body": map[string]any{"contentType": "text", "content": "First line\nx < y"}})
	v.g.note("AAMk-n4", map[string]any{"subject": "With pictures", "hasAttachments": true, "body": outlookBody(`<div>Look<img src="cid:a@b"><IMG width=3 src='cid:c'></div>`)})
	v.g.note("AAMk-n5", map[string]any{"subject": 7})

	p := v.run(t, true)
	if p.Notes == nil || p.Notes.Imported != 3 || p.Notes.LeftOut != 1 || !maps.Equal(p.Notes.Reasons, map[string]int64{"malformed": 1}) ||
		!maps.Equal(p.Notes.Lost, map[string]int64{"attachments": 2}) || len(p.Notes.Skipped) != 0 {
		t.Fatalf("%+v", p.Notes)
	}
	got := v.view(t)
	if len(got) != 3 {
		t.Fatalf("%v", got)
	}
	n := got["Shopping"]
	if n["text"] != "Shopping\nMilk & bread" || n["created"] != "2025-02-03T04:05:06Z" || n["updated"] != "2025-03-04T05:06:07Z" {
		t.Errorf("%v", n)
	}
	if c, _ := json.Marshal(n["categories"]); string(c) != `["Blue category","Hjem, æøå"]` {
		t.Errorf("categories %s", c)
	}
	if h := n["html"].(string); strings.Contains(h, "style") || !strings.Contains(h, "<b>bread</b>") || strings.Count(h, "<html") != 1 {
		t.Errorf("html %s", h)
	}
	if got["First line"]["text"] != "First line\nx < y" || got["With pictures"]["text"] != "Look" {
		t.Errorf("%v", got)
	}

	if v.run(t, true); v.count(t, "Notes") != 3 {
		t.Fatalf("a second run: %d messages", v.count(t, "Notes"))
	}
	if again := v.view(t)["Shopping"]; again["emailId"] != n["emailId"] {
		t.Error("a second run wrote the note again")
	}

	v.g.note("AAMk-n1", map[string]any{"changeKey": "ck-2", "lastModifiedDateTime": "2025-04-05T06:07:08Z", "body": outlookBody("<div>Shopping</div><div>Eggs</div>")})
	v.g.note("AAMk-n3", map[string]any{"changeKey": "ck-2", "isDeleted": true})
	p = v.run(t, true)
	edited := v.view(t)["Shopping"]
	if v.count(t, "Notes") != 3 || p.Notes.Imported != 3 || edited["id"] != n["id"] || edited["text"] != "Shopping\nEggs" ||
		edited["created"] != n["created"] || edited["updated"] != "2025-04-05T06:07:08Z" {
		t.Fatalf("%d messages, %+v, %v", v.count(t, "Notes"), p.Notes, edited)
	}
}

// Decision 5: while the notes are brought, the mail leaves the source's top folder Notes out, so no hidden copy of a
// note arrives; the report counts the folder. Without the notes the mail is as it was, and nothing is asked of them.
func TestNotesFolderIsNotMail(t *testing.T) {
	folder := &fakeFolder{id: "AAMk-notes", name: "Notes", messages: []fakeMessage{{id: "AAMk-hidden", received: "2024-01-02T03:04:05Z"}}}
	v := newNotesEnv(t)
	v.g.folders = append(v.g.folders, folder)
	v.g.note("AAMk-n1", map[string]any{"subject": "Shopping", "body": outlookBody("Shopping")})
	p := v.run(t, true)
	if v.count(t, "Notes") != 1 || len(v.view(t)) != 1 || !maps.Equal(p.Notes.Skipped, map[string]int64{"notes": 1}) || p.FoldersTotal != p.FoldersDone {
		t.Fatalf("%d messages in Notes, %+v %+v", v.count(t, "Notes"), p, p.Notes)
	}

	v = newNotesEnv(t)
	v.g.folders = append(v.g.folders, folder)
	if p = v.run(t, false); v.count(t, "Notes") != 1 || p.Notes != nil || v.g.noteAsks != 0 || len(v.view(t)) != 0 {
		t.Fatalf("without the notes: %+v", p)
	}
}

// The sign-in and every refresh ask ShortNotes.Read only for an import that brings the notes, with the other
// permissions or without, and Graph refuses the notes without it.
func TestNotesScope(t *testing.T) {
	g := newFakeGraph(t)
	const token = "mailkern-test-service-token-0123456789abcdef"
	h := Handler(g.config(), token, slogDiscard())
	for _, c := range [][2]string{
		{`{"notes":false}`, Scope},
		{`{"notes":true}`, Scope + " " + NotesPermission},
		{`{"contacts":true,"calendar":true}`, Scope + " " + ContactsPermission + " " + CalendarsPermission},
		{`{"archive":true,"contacts":true,"calendar":true,"notes":true}`, ArchiveScope + " " + ContactsPermission + " " + CalendarsPermission + " " + NotesPermission},
	} {
		g.scopes = nil
		r := httptest.NewRequest(http.MethodPost, SignInPath, strings.NewReader(c[0]))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 201 || len(g.scopes) != 1 || g.scopes[0] != c[1] {
			t.Errorf("%s: %d %v", c[0], w.Code, g.scopes)
		}
	}
	if NotesPermission != "https://graph.microsoft.com/ShortNotes.Read" {
		t.Errorf("NotesPermission: %q", NotesPermission)
	}

	v := newNotesEnv(t)
	if v.run(t, true); len(v.g.scopes) == 0 || slices.ContainsFunc(v.g.scopes, func(s string) bool { return s != Scope+" "+NotesPermission }) {
		t.Errorf("refreshed with %v", v.g.scopes)
	}
	v = newNotesEnv(t)
	v.g.note("AAMk-n1", map[string]any{"subject": "Shopping"})
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: v.src, CatchUp: true, Notes: true})
	if err == nil || p.Notes.Imported != 0 {
		t.Fatalf("notes without ShortNotes.Read: %+v %v", p.Notes, err)
	}
}

func TestNoteHTML(t *testing.T) {
	for _, c := range []struct {
		in, out  string
		pictures int
	}{
		{"<html><head><title>t</title></head><body lang=\"da\"><div>a</div></body></html>", "<div>a</div>", 0},
		{"<!DOCTYPE html><!-- a --><p title=\"x > y\">b</p><script>if (a<b) {}</SCRIPT >c", "<p title=\"x > y\">b</p>c", 0},
		{"a < b <3 <", "a &lt; b &lt;3 &lt;", 0},
		{"cut <div", "cut &lt;div", 0},
		{"<style>never ends<div>kept</div>", "never ends<div>kept</div>", 0},
		{"<header>h</header><a title='un>closed>x</a>", "<header>h</header><a title='un>closed>x</a>", 0},
		{`<img src="cid:1"><img alt="x" src=cid:2><img src="https://example.com/a.png">`, `<img src="https://example.com/a.png">`, 2},
		{"nul\x00 \u212a<HEAD>x</HEAD><b>\u212a</b>", "nul \u212a<b>\u212a</b>", 0},
		{"\r\n<div>one\r\n  two</div>\r\n<div>\r\n<b>three</b>\r\n<i>four</i>\r\n</div>\n", "<div>one two</div><div><b>three</b> <i>four</i></div>", 0},
		{"<pre>a\n  b\n</pre>\n<p>c<br>\nd</p>", "<pre>a\n  b\n</pre><p>c<br>d</p>", 0},
		{"", "", 0},
	} {
		if out, n := noteHTML(c.in); out != c.out || n != c.pictures {
			t.Errorf("noteHTML(%q) = %q, %d; want %q, %d", c.in, out, n, c.out, c.pictures)
		}
	}
}

func TestConvertNote(t *testing.T) {
	big, _ := json.Marshal(strings.Repeat("x", applenote.MaxHTML+1))
	many, _ := json.Marshal(append(slices.Repeat([]string{"same"}, 60), "two", "tab\there", " ", strings.Repeat("c", 300)))
	for name, c := range map[string]struct {
		in   string
		want func(n migrate.SourceNote) bool
	}{
		"too large": {`{"id":"a","body":{"contentType":"html","content":` + string(big) + `}}`, func(n migrate.SourceNote) bool { return n.Reason == migrate.NoteTooLarge && n.HTML == "" }},
		"categories": {`{"id":"a","categories":` + string(many) + `}`, func(n migrate.SourceNote) bool {
			return slices.Equal(n.Categories, []string{"same", "two"}) && n.Lost["categories"] == 2
		}},
		"a long subject": {`{"id":"a","subject":"` + strings.Repeat("\u00e6", 1000) + `"}`, func(n migrate.SourceNote) bool {
			return len(n.Title) == applenote.MaxTitle && utf8.ValidString(n.Title)
		}},
		"a subject on two lines": {`{"id":"a","subject":" one\r\n two "}`, func(n migrate.SourceNote) bool { return n.Title == "one two" }},
		"no dates":               {`{"id":"a","createdDateTime":"0001-01-01T00:00:00Z","lastModifiedDateTime":"soon"}`, func(n migrate.SourceNote) bool { return n.Created.IsZero() && n.Updated.IsZero() }},
		"a file, not shown":      {`{"id":"a","hasAttachments":true}`, func(n migrate.SourceNote) bool { return n.Lost["attachments"] == 1 }},
		"malformed":              {`{"id":"a","body":"text"}`, func(n migrate.SourceNote) bool { return n.ID == "a" && n.Reason == noteMalformed }},
	} {
		if n, ok := convertNote([]byte(c.in)); !ok || !c.want(n) {
			t.Errorf("%s: %v %+v", name, ok, n)
		}
	}
	if _, ok := convertNote([]byte(`{"id":"a","isDeleted":true,"body":7}`)); ok {
		t.Error("a deleted note was taken")
	}
}

// Whatever Graph answers, a note that converts is one applenote builds.
func FuzzConvertNote(f *testing.F) {
	for _, s := range []string{"<html><head><title>x</title></head><body><div>a</div><img src=\"cid:1\"></body></html>", "a < b", "<!--", "<style>x", "<p title='>", "\u212a<b>\u212a</b>"} {
		f.Add(s, "Shopping", "Blue", "2025-02-03T04:05:06Z", false)
	}
	f.Fuzz(func(t *testing.T, content, subject, category, date string, text bool) {
		kind := "html"
		if text {
			kind = "text"
		}
		raw, err := json.Marshal(map[string]any{"id": "a", "subject": subject, "categories": []string{category}, "createdDateTime": date,
			"lastModifiedDateTime": date, "body": map[string]any{"contentType": kind, "content": content}})
		if err != nil {
			t.Skip()
		}
		n, ok := convertNote(raw)
		if !ok {
			t.Fatal("not taken")
		}
		if n.Reason != "" {
			return
		}
		when := n.Updated
		if when.IsZero() {
			when = time.Unix(0, 0).UTC()
		}
		if _, err := applenote.Build(applenote.Note{UID: "U", Title: n.Title, HTML: n.HTML, Categories: n.Categories, Created: when, Updated: when}); err != nil {
			t.Fatalf("%v: %+v", err, n)
		}
	})
}
