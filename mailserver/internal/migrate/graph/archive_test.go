// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The Online Archive (#1116) against a fake that behaves as Microsoft's page "Use mail APIs with Exchange archive
// mailboxes (preview)" says: the archive's id from settings/exchange (User.Read.All), its folders at
// /users/{id}/mailFolders, well-known names refused in its paths, a delta link per folder, and a 308 Permanent
// Redirect to an auxiliary archive for the content kept there.

const (
	fakeArchiveID = "MBX:f10964a6@a7809c93"
	fakeAuxID     = "MBX:767fh867@a7809c93"
)

// fakeArchive is the archive of the fake's mailbox.
type fakeArchive struct {
	none    bool // the user has no archive
	folders []*fakeFolder
	// wellKnown: the listing gives wellKnownName (the folders that have one); aux: the folders whose content is in
	// the auxiliary archive
	wellKnown bool
	aux       map[string]bool
	// redirectTo, when set, is the Location of every 308 (a foreign address)
	redirectTo string
	// answers: a request whose path holds the key is answered with the status (200: a body that is not JSON); value:
	// an archive message id answered with the status
	answers   map[string]int
	value     map[string]int
	redirects int
}

func (g *fakeGraph) standardArchive() {
	g.archive = &fakeArchive{wellKnown: true, aux: map[string]bool{"AAMk-a-old": true}, answers: map[string]int{}, value: map[string]int{},
		folders: []*fakeFolder{
			{id: "AAMk-a-inbox", name: "Inbox", wellKnown: "inbox", messages: []fakeMessage{
				{id: "AAMk-a1", received: "2019-05-06T07:08:09Z", read: true},
				{id: "AAMk-a2", received: "2020-01-01T00:00:00Z", flagged: true},
				{id: "AAMk-a3", received: "2020-02-01T00:00:00Z"},
			}},
			// no wellKnownName given for it: it is Sent by the mailbox's own folder of that name
			{id: "AAMk-a-sent", name: "Sent Items", messages: []fakeMessage{{id: "AAMk-as1", received: "2019-01-01T00:00:00Z", read: true}}},
			{id: "AAMk-a-projects", name: "Projects", parent: "AAMk-a-inbox", messages: []fakeMessage{{id: "AAMk-ap1", read: true}}},
			{id: "AAMk-a-old", name: "Old customers", messages: []fakeMessage{{id: "AAMk-ao1", received: "2018-01-01T00:00:00Z"}, {id: "AAMk-ao2"}, {id: "AAMk-ao3"}}},
		}}
	g.archive.folders[1].wellKnown = "" // as if the beta gave no wellKnownName for it
}

func (a *fakeArchive) folder(id string) *fakeFolder {
	for _, f := range a.folders {
		if f.id == id {
			return f
		}
	}
	return nil
}

// serveBeta answers the beta address; g.mu is held.
func (g *fakeGraph) serveBeta(w http.ResponseWriter, r *http.Request, token string) {
	a := g.archive
	p := strings.TrimPrefix(r.URL.Path, "/beta")
	if a == nil {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ResourceNotFound"}})
		return
	}
	for k, status := range a.answers {
		if strings.Contains(p, k) {
			if status == 200 { // a success that is not JSON
				w.WriteHeader(200)
				_, _ = io.WriteString(w, "<html>not JSON</html>")
				return
			}
			writeJSON(w, status, map[string]any{"error": map[string]any{"code": "BadRequest"}})
			return
		}
	}
	if p == "/me/settings/exchange" {
		if !g.archiveRead[token] {
			writeJSON(w, 403, map[string]any{"error": map[string]any{"code": "Authorization_RequestDenied"}})
			return
		}
		out := map[string]any{"primaryMailboxId": "MBX:e0643f21@a7809c93"}
		if !a.none {
			out["inPlaceArchiveMailboxId"] = fakeArchiveID
		}
		writeJSON(w, 200, out)
		return
	}
	rest, ok := strings.CutPrefix(p, "/users/")
	mbx, sub, _ := strings.Cut(rest, "/")
	if !ok || a.none || mbx != fakeArchiveID && mbx != fakeAuxID {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorMailboxNotFound"}})
		return
	}
	base := g.srv.URL + "/beta/users/" + mbx
	q := r.URL.Query()
	switch {
	case sub == "mailFolders":
		g.listArchive(w, "", q, base+"/mailFolders")
	case strings.HasPrefix(sub, "mailFolders/") && strings.HasSuffix(sub, "/childFolders"):
		id := strings.TrimSuffix(strings.TrimPrefix(sub, "mailFolders/"), "/childFolders")
		if a.folder(id) == nil {
			unknownFolder(w, id)
			return
		}
		g.listArchive(w, id, q, base+"/mailFolders/"+id+"/childFolders")
	case strings.HasPrefix(sub, "mailFolders/") && strings.HasSuffix(sub, "/messages/delta"):
		id := strings.TrimSuffix(strings.TrimPrefix(sub, "mailFolders/"), "/messages/delta")
		f := a.folder(id)
		if f == nil {
			unknownFolder(w, id)
			return
		}
		if a.aux[id] && mbx == fakeArchiveID {
			g.redirect(w, r)
			return
		}
		g.deltaOf(w, f, q, base+"/mailFolders/"+id+"/messages/delta")
	case strings.HasPrefix(sub, "messages/") && strings.HasSuffix(sub, "/$value"):
		id := strings.TrimSuffix(strings.TrimPrefix(sub, "messages/"), "/$value")
		if status := a.value[id]; status != 0 {
			writeJSON(w, status, map[string]any{"error": map[string]any{"code": "BadRequest"}})
			return
		}
		for _, f := range a.folders {
			for _, m := range f.messages {
				if m.id != id {
					continue
				}
				if a.aux[f.id] && mbx == fakeArchiveID {
					g.redirect(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/plain")
				fmt.Fprintf(w, "Message-ID: <%s@source.example>\r\nSubject: archived %s\r\n\r\nThe text of %s.\r\n", id, id, id)
				return
			}
		}
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
	default:
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
	}
}

// unknownFolder: a well-known name is not taken in an archive's path (400), any other unknown id is not found.
func unknownFolder(w http.ResponseWriter, id string) {
	for _, n := range wellKnown {
		if strings.EqualFold(id, n.name) {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "ErrorInvalidRequest", "message": "Well-known folder names are not supported"}})
			return
		}
	}
	writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
}

// redirect answers 308 to the same request at the auxiliary archive, or at redirectTo.
func (g *fakeGraph) redirect(w http.ResponseWriter, r *http.Request) {
	g.archive.redirects++
	loc := g.srv.URL + strings.Replace(r.URL.RequestURI(), fakeArchiveID, fakeAuxID, 1)
	if g.archive.redirectTo != "" {
		loc = g.archive.redirectTo
	}
	w.Header().Set("Location", loc)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusPermanentRedirect)
}

// listArchive answers an archive folder listing, one folder a page.
func (g *fakeGraph) listArchive(w http.ResponseWriter, parent string, q url.Values, base string) {
	a := g.archive
	var kids []*fakeFolder
	for _, f := range a.folders {
		if f.parent == parent {
			kids = append(kids, f)
		}
	}
	at, _ := strconv.Atoi(q.Get("$skip"))
	out := map[string]any{"value": []any{}}
	if at < len(kids) {
		f := kids[at]
		n := 0
		for _, c := range a.folders {
			if c.parent == f.id {
				n++
			}
		}
		v := map[string]any{"id": f.id, "displayName": f.name, "parentFolderId": "archive-root", "childFolderCount": n, "isHidden": false}
		if a.wellKnown && f.wellKnown != "" {
			v["wellKnownName"] = f.wellKnown
		}
		out["value"] = []any{v}
	}
	if at+1 < len(kids) {
		out["@odata.nextLink"] = base + "?$top=100&$skip=" + strconv.Itoa(at+1)
	}
	writeJSON(w, 200, out)
}

// archiveEnv is an env whose source reads the archive too.
func archiveEnv(t *testing.T) *env {
	t.Helper()
	v := newEnv(t)
	v.g.standardArchive()
	cfg := v.g.config()
	cfg.Archive = true
	tokens, err := NewTokens(cfg, testRefresh)
	if err != nil {
		t.Fatal(err)
	}
	if v.src, err = New(cfg, tokens); err != nil {
		t.Fatal(err)
	}
	return v
}

// The whole archive comes in, merged into the mailbox's folders of the same names, with its flags and dates; the
// auxiliary archive's content through the redirect.
func TestArchiveImport(t *testing.T) {
	v := archiveEnv(t)
	p, err := v.run(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != migrate.StateFinished || p.FoldersTotal != 12 || p.FoldersDone != 12 || p.Messages != 15 || p.Errors != 0 || p.LastError != "" {
		t.Fatalf("%+v", p)
	}
	// #1117: the archive's messages are counted apart, of the 15: the mailbox's 7 and the archive's 8
	if p.PartMessages != 8 {
		t.Errorf("the archive's messages: %d", p.PartMessages)
	}
	for name, n := range map[string]int{"INBOX": 6, "Sent": 2, "Drafts": 1, "INBOX/Projects": 2, "INBOX/Projects/2025": 1, "Receipts": 0, "Old customers": 3} {
		if got := v.count(t, name); got != n {
			t.Errorf("%s: %d messages, want %d", name, got, n)
		}
	}
	h, _ := v.st.Open(mb)
	for _, fi := range h.Folders() {
		if strings.Contains(fi.Name, "(2)") || strings.EqualFold(fi.Name, "Inbox") && fi.Name != "INBOX" || fi.Name == "Sent Items" {
			t.Errorf("an archive folder was not merged: %q", fi.Name)
		}
	}
	in, _ := h.FolderByName("INBOX")
	msgs, _ := h.Messages(in.ID)
	var archived []store.Message
	for _, m := range msgs {
		if m.InternalDate.Year() < 2021 {
			archived = append(archived, m)
		}
	}
	if len(archived) != 3 || archived[0].Flags != store.FlagSeen || !archived[0].InternalDate.Equal(time.Date(2019, 5, 6, 7, 8, 9, 0, time.UTC)) ||
		archived[1].Flags != store.FlagFlagged {
		t.Errorf("the archive's Inbox: %+v", archived)
	}
	old, _ := h.FolderByName("Old customers")
	msgs, _ = h.Messages(old.ID)
	r, _ := h.OpenMessage(msgs[0])
	body, _ := io.ReadAll(r)
	r.Close()
	if string(body) != "Message-ID: <AAMk-ao1@source.example>\r\nSubject: archived AAMk-ao1\r\n\r\nThe text of AAMk-ao1.\r\n" {
		t.Errorf("a message of the auxiliary archive: %q", body)
	}
	if v.g.archive.redirects == 0 {
		t.Error("the fake never redirected")
	}
	for _, path := range v.g.beta {
		for _, n := range wellKnown {
			if strings.Contains(path, "/mailFolders/"+n.name) {
				t.Errorf("a well-known name in an archive's path: %s", path)
			}
		}
	}
	for _, s := range v.g.scopes {
		if s != ArchiveScope {
			t.Errorf("asked %q, want the archive's scope", s)
		}
	}
	if len(v.g.badPrefer) > 0 {
		t.Fatalf("asked without the immutable id: %v", v.g.badPrefer)
	}
}

// Off, the import is the mailbox's alone: nothing at the beta address, the scope as it was.
func TestArchiveOff(t *testing.T) {
	v := newEnv(t)
	v.g.standardArchive()
	p, err := v.run(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != migrate.StateFinished || p.FoldersTotal != 8 || p.Messages != 7 || p.LastError != "" || p.PartMessages != 0 {
		t.Fatalf("%+v", p)
	}
	if len(v.g.beta) != 0 {
		t.Errorf("asked the beta address: %v", v.g.beta)
	}
	for _, s := range v.g.scopes {
		if s != Scope {
			t.Errorf("asked %q, want %q", s, Scope)
		}
	}
}

// A repeat stores nothing twice; a catch-up reads each archive folder's own delta link and stores only what came.
func TestArchiveRepeatAndCatchUp(t *testing.T) {
	v := archiveEnv(t)
	if _, err := v.run(t, false); err != nil {
		t.Fatal(err)
	}
	p, err := v.run(t, true)
	if err != nil || p.Messages != 15 || p.PartMessages != 8 || v.count(t, "INBOX") != 6 || v.count(t, "Old customers") != 3 {
		t.Fatalf("a repeat: %+v %v", p, err)
	}
	a := v.g.archive
	a.folder("AAMk-a-inbox").messages = append(a.folder("AAMk-a-inbox").messages, fakeMessage{id: "AAMk-a4", received: "2020-03-01T00:00:00Z"})
	a.folder("AAMk-a-old").messages = append(a.folder("AAMk-a-old").messages, fakeMessage{id: "AAMk-ao4"})
	v.g.beta = nil
	p, err = v.run(t, true)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 17 || v.count(t, "INBOX") != 7 || v.count(t, "Old customers") != 4 || v.count(t, "Sent") != 2 {
		t.Fatalf("a catch-up: %+v %v", p, err)
	}
	// each archive folder from its own delta link; the auxiliary's straight from the link it gave
	deltas := map[string]bool{}
	for _, path := range v.g.beta {
		if strings.HasSuffix(path, "/messages/delta") {
			deltas[path] = true
		}
	}
	for _, want := range []string{"/beta/users/" + fakeArchiveID + "/mailFolders/AAMk-a-inbox/messages/delta", "/beta/users/" + fakeArchiveID + "/mailFolders/AAMk-a-sent/messages/delta",
		"/beta/users/" + fakeArchiveID + "/mailFolders/AAMk-a-projects/messages/delta", "/beta/users/" + fakeAuxID + "/mailFolders/AAMk-a-old/messages/delta"} {
		if !deltas[want] {
			t.Errorf("no delta call %s in %v", want, v.g.beta)
		}
	}
	if deltas["/beta/users/"+fakeArchiveID+"/mailFolders/AAMk-a-old/messages/delta"] {
		t.Error("the auxiliary archive's folder started again at the main archive")
	}
}

// A redirect anywhere but Graph's beta address is not followed, and the token is never sent there: the archive's
// part ends, the mailbox's import is whole.
func TestArchiveRedirectElsewhere(t *testing.T) {
	var foreign atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreign.Add(1)
		w.WriteHeader(200)
	}))
	t.Cleanup(elsewhere.Close)
	for name, loc := range map[string]string{
		"another host":           elsewhere.URL + "/beta/users/" + fakeAuxID + "/mailFolders/AAMk-a-old/messages/delta",
		"a look-alike host":      "https://graph.microsoft.com.example.com/beta/users/" + fakeAuxID + "/messages",
		"Graph's version 1.0":    "", // set below: the fake's own host, outside /beta
		"a user in the address":  "", // set below
		"an address made up":     "/beta/users/" + fakeAuxID + "/mailFolders/AAMk-a-old/messages/delta",
		"no Location":            " ",
		"another port, the same": "http://127.0.0.1:1/beta/users/" + fakeAuxID + "/mailFolders/AAMk-a-old/messages/delta",
	} {
		t.Run(name, func(t *testing.T) {
			v := archiveEnv(t)
			switch name {
			case "Graph's version 1.0":
				loc = v.g.srv.URL + "/v1.0/me/mailFolders/AAMk-inbox/messages/delta"
			case "a user in the address":
				u, _ := url.Parse(v.g.srv.URL)
				loc = "http://someone@" + u.Host + "/beta/users/" + fakeAuxID + "/mailFolders/AAMk-a-old/messages/delta"
			}
			v.g.archive.redirectTo = loc
			before := len(v.g.beta)
			p, err := v.run(t, false)
			if err != nil {
				t.Fatal(err)
			}
			if p.State != migrate.StateFinished || p.Messages < 7 || v.count(t, "INBOX") < 3 || v.count(t, "Sent") < 1 || !strings.Contains(p.LastError, "Online Archive") {
				t.Fatalf("%+v", p)
			}
			if p.Messages >= 15 {
				t.Errorf("the redirected folder came in: %+v", p)
			}
			if foreign.Load() != 0 {
				t.Errorf("a request went elsewhere")
			}
			for _, path := range v.g.beta[before:] {
				if strings.Contains(path, fakeAuxID) {
					t.Errorf("followed to %s", path)
				}
			}
			if strings.Contains(v.logs.String(), "example.com") {
				t.Errorf("the log names the address: %s", v.logs.String())
			}
		})
	}
}

// An answer that is not as the page says ends only the archive's part: the mailbox's import is whole and finished,
// what came from the archive is kept, the report says it in words; once the archive answers again, a catch-up brings
// the rest, nothing twice.
func TestArchiveUnexpectedAnswer(t *testing.T) {
	for name, set := range map[string]func(a *fakeArchive){
		"the settings refused":         func(a *fakeArchive) { a.answers["/settings/exchange"] = 403 },
		"the settings are not JSON":    func(a *fakeArchive) { a.answers["/settings/exchange"] = 200 },
		"a folder listing refused":     func(a *fakeArchive) { a.answers["/childFolders"] = 400 },
		"the folder listing not JSON":  func(a *fakeArchive) { a.answers["/mailFolders"] = 200 },
		"a delta refused":              func(a *fakeArchive) { a.answers["AAMk-a-sent/messages/delta"] = 400 },
		"a MIME read refused":          func(a *fakeArchive) { a.value["AAMk-a2"] = 400 },
		"a MIME read not allowed":      func(a *fakeArchive) { a.value["AAMk-as1"] = 405 },
		"a delta of the auxiliary 403": func(a *fakeArchive) { a.answers[fakeAuxID+"/mailFolders/AAMk-a-old"] = 403 },
	} {
		t.Run(name, func(t *testing.T) {
			v := archiveEnv(t)
			set(v.g.archive)
			p, err := v.run(t, false)
			if err != nil {
				t.Fatal(err)
			}
			if p.State != migrate.StateFinished || !strings.Contains(p.LastError, "Online Archive") || p.Messages < 7 || p.Messages >= 15 {
				t.Fatalf("%+v", p)
			}
			for name, n := range map[string]int{"Drafts": 1, "INBOX/Projects/2025": 1} {
				if got := v.count(t, name); got != n {
					t.Errorf("%s: %d messages, want %d", name, got, n)
				}
			}
			if v.count(t, "INBOX") < 3 || v.count(t, "Sent") < 1 {
				t.Errorf("the mailbox's own mail is not all in")
			}
			kept := p.Messages
			v.g.archive.answers, v.g.archive.value = map[string]int{}, map[string]int{}
			p, err = v.run(t, true)
			if err != nil || p.State != migrate.StateFinished || p.Messages != 15 || p.LastError != "" || p.Messages < kept {
				t.Fatalf("the catch-up once the archive answers: %+v %v", p, err)
			}
			if v.count(t, "INBOX") != 6 || v.count(t, "Old customers") != 3 || v.count(t, "Sent") != 2 {
				t.Errorf("after the catch-up: INBOX %d, Old customers %d, Sent %d", v.count(t, "INBOX"), v.count(t, "Old customers"), v.count(t, "Sent"))
			}
		})
	}
}

// Throttling at the archive is waited out as for the mailbox, and a message gone from the archive is left out as
// one gone from the mailbox.
func TestArchiveThrottledAndGone(t *testing.T) {
	v := archiveEnv(t)
	v.g.archive.value["AAMk-a3"] = 404
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 14 || p.Errors != 1 || strings.Contains(p.LastError, "Online Archive") {
		t.Fatalf("%+v %v", p, err)
	}
	w := archiveEnv(t)
	w.g.throttle = 3
	p, err = w.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 15 {
		t.Fatalf("throttled: %+v %v", p, err)
	}
}

// A user without an archive: the import is the mailbox's, finished, without a word about it.
func TestArchiveNone(t *testing.T) {
	v := archiveEnv(t)
	v.g.archive.none = true
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.FoldersTotal != 8 || p.Messages != 7 || p.LastError != "" {
		t.Fatalf("%+v %v", p, err)
	}
}

// The sign-in asks User.Read.All only for an import that reads the archive.
func TestArchiveSignInScope(t *testing.T) {
	g := newFakeGraph(t)
	const token = "mailkern-test-service-token-0123456789abcdef"
	h := Handler(g.config(), token, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for body, want := range map[string]string{`{}`: Scope, `{"archive":false}`: Scope, `{"archive":true}`: ArchiveScope} {
		g.scopes = nil
		r := httptest.NewRequest(http.MethodPost, SignInPath, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 201 || len(g.scopes) != 1 || g.scopes[0] != want {
			t.Errorf("%s: %d %v", body, w.Code, g.scopes)
		}
	}
	if !strings.Contains(ArchiveScope, "https://graph.microsoft.com/User.Read.All") || !strings.HasPrefix(ArchiveScope, Scope+" ") {
		t.Errorf("ArchiveScope: %q", ArchiveScope)
	}
}

// The redirect check itself.
func TestUnder(t *testing.T) {
	const base = "https://graph.microsoft.com/beta"
	for _, c := range []struct {
		u    string
		want bool
	}{
		{base + "/users/" + fakeAuxID + "/messages", true},
		{base + "/users/" + fakeAuxID + "/mailFolders/x?$select=id", true},
		{base, false},
		{"https://graph.microsoft.com/betax/users", false},
		{"https://graph.microsoft.com/v1.0/me", false},
		{"http://graph.microsoft.com/beta/users", false},
		{"https://graph.microsoft.com.example.com/beta/users", false},
		{"https://graph.microsoft.com:8443/beta/users", false},
		{"https://user@graph.microsoft.com/beta/users", false},
		{"/beta/users", false},
		{"", false},
		{"https://GRAPH.microsoft.com/beta/users", false}, // not the prefix as given: refused
	} {
		if got := under(c.u, base); got != c.want {
			t.Errorf("under(%q) = %v", c.u, got)
		}
	}
}
