// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// knownScopes are the scopes the fake identity platform takes: the mail's, with the archive's, the contacts', the
// calendars' and the notes' permissions or without, in that order.
var knownScopes = func() map[string]bool {
	scopes := []string{Scope, ArchiveScope}
	for _, p := range []string{ContactsPermission, CalendarsPermission, NotesPermission} {
		for _, s := range scopes[:len(scopes):len(scopes)] {
			scopes = append(scopes, s+" "+p)
		}
	}
	scopes = append(scopes, Scope+" "+SharedMailPermission) // a shared mailbox: the mail only
	known := map[string]bool{}
	for _, s := range scopes {
		known[s] = true
	}
	return known
}()

const (
	testClient  = "00000000-0000-4000-8000-000000000001"
	testTenant  = "11111111-2222-4333-8444-555555555555"
	testRefresh = "rt-first-example-refresh-token"
)

// fakeMessage is one message in the fake mailbox.
type fakeMessage struct {
	id       string
	received string
	read     bool
	flagged  bool
	draft    bool
	noID     bool // without a Message-ID, in the listing and the message
	size     int  // >0: a body of this many bytes, streamed
}

type fakeFolder struct {
	id, name, parent, wellKnown string
	messages                    []fakeMessage
	removed                     []string // ids the delta reports as removed
}

// fakeGraph is Microsoft's identity platform and Graph for one mailbox, in memory.
type fakeGraph struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	folders  []*fakeFolder
	deleted  map[string]bool // message ids gone at the source
	broken   map[string]int  // message ids answered with this status every time
	pageSize int

	// the identity platform
	deviceState string // pending, approved, declined, expired
	refresh     string // the refresh token it takes
	issued      int    // access tokens issued
	valid       map[string]bool
	expireAfter int // an access token is refused after this many uses (0: never)
	uses        map[string]int
	revoked     bool

	// throttling: the next throttle requests are answered 429 with Retry-After retryAfter
	throttle   int
	retryAfter string
	// a delta link Graph has forgotten answers 410 once
	forget bool

	requests   int
	inFlight   int
	maxFlight  int
	slowBodies time.Duration
	badPrefer  []string

	// the Online Archive (archive_test.go): its folders, the requests at the beta address, the scopes asked, the
	// access tokens issued for User.Read.All
	archive     *fakeArchive
	beta        []string
	scopes      []string
	archiveRead map[string]bool

	// the contacts (contacts_test.go); contactsRead are the access tokens issued for Contacts.Read, which the
	// contacts take as Graph does: any other token is refused 403
	contactsRead map[string]bool
	cfolders     []*fakeContactFolder
	contactSeq   int
	paths        []string // the contact requests' paths

	// the calendars (calendars_test.go), nil answers their requests as unknown; calendarsRead are the access tokens
	// issued for Calendars.Read, any other is refused 403
	cals          *fakeCalendars
	calendarsRead map[string]bool

	// the notes (notes_test.go), taken by a token issued for ShortNotes.Read; any other is refused 403
	notes     []map[string]any
	notesRead map[string]bool
	noteAsks  int

	// a shared mailbox (shared_test.go): with an address the folders are its, reached at /users/{address} by a token
	// issued for Mail.Read.Shared; sharedAnswer, when set, is the status every request for it gets; ownAsks are the
	// requests for any other mailbox
	shared       string
	sharedAlias  string // another address of the same mailbox
	oldListing   bool   // the listings leave the Message-ID out, as a delta link from before #2219 does
	downloads    int    // messages asked for
	sharedAnswer int
	sharedRead   map[string]bool
	ownAsks      []string
}

// root is where the mailbox is in Graph.
func (g *fakeGraph) root() string {
	if g.shared != "" {
		return "/users/" + g.shared
	}
	return "/me"
}

func newFakeGraph(t *testing.T) *fakeGraph {
	g := &fakeGraph{t: t, deleted: map[string]bool{}, pageSize: 2, deviceState: "pending", refresh: testRefresh,
		valid: map[string]bool{}, uses: map[string]int{}, retryAfter: "3", archiveRead: map[string]bool{},
		contactsRead: map[string]bool{}, calendarsRead: map[string]bool{}, notesRead: map[string]bool{}, sharedRead: map[string]bool{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

// standard is a mailbox with the well-known folders, a nested folder, and messages in several states.
func (g *fakeGraph) standard() {
	g.folders = []*fakeFolder{
		{id: "AAMk-inbox", name: "Inbox", wellKnown: "inbox", messages: []fakeMessage{
			{id: "AAMk-m1", received: "2024-01-02T03:04:05Z", read: true},
			{id: "AAMk-m2", received: "2024-01-03T03:04:05Z", flagged: true},
			{id: "AAMk-m3", received: "2024-01-04T03:04:05Z"},
		}},
		{id: "AAMk-sent", name: "Sent Items", wellKnown: "sentitems", messages: []fakeMessage{{id: "AAMk-s1", received: "2024-02-01T00:00:00Z", read: true}}},
		{id: "AAMk-drafts", name: "Drafts", wellKnown: "drafts", messages: []fakeMessage{{id: "AAMk-d1", draft: true}}},
		{id: "AAMk-deleted", name: "Deleted Items", wellKnown: "deleteditems"},
		{id: "AAMk-junk", name: "Junk Email", wellKnown: "junkemail"},
		{id: "AAMk-projects", name: "Projects", parent: "AAMk-inbox", messages: []fakeMessage{{id: "AAMk-p1", read: true}}},
		{id: "AAMk-2025", name: "2025", parent: "AAMk-projects", messages: []fakeMessage{{id: "AAMk-q1"}}},
		{id: "AAMk-receipts", name: "Receipts"},
	}
}

func (g *fakeGraph) config() Config {
	return Config{ClientID: testClient, Tenant: testTenant, Authority: g.srv.URL + "/login", Graph: g.srv.URL + "/v1.0",
		GraphBeta: g.srv.URL + "/beta", Sleep: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
}

func (g *fakeGraph) folder(id string) *fakeFolder {
	for _, f := range g.folders {
		if f.id == id {
			return f
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func idToken(claims map[string]any) string {
	b, _ := json.Marshal(claims)
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(b) + ".c2ln"
}

func (g *fakeGraph) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/login/") {
		g.login(w, r)
		return
	}
	g.mu.Lock()
	g.requests++
	if strings.HasPrefix(r.URL.Path, "/beta/") {
		g.beta = append(g.beta, r.URL.Path)
	}
	g.inFlight++
	g.maxFlight = max(g.maxFlight, g.inFlight)
	slow := g.slowBodies
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.inFlight--
		g.mu.Unlock()
	}()
	if slow > 0 {
		time.Sleep(slow)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
		g.badPrefer = append(g.badPrefer, r.URL.Path)
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !g.valid[token] {
		writeJSON(w, 401, map[string]any{"error": map[string]any{"code": "InvalidAuthenticationToken"}})
		return
	}
	g.uses[token]++
	if g.expireAfter > 0 && g.uses[token] > g.expireAfter {
		delete(g.valid, token)
		writeJSON(w, 401, map[string]any{"error": map[string]any{"code": "InvalidAuthenticationToken", "message": "Lifetime validation failed"}})
		return
	}
	if g.throttle > 0 {
		g.throttle--
		w.Header().Set("Retry-After", g.retryAfter)
		writeJSON(w, 429, map[string]any{"error": map[string]any{"code": "ApplicationThrottled"}})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/beta/") {
		g.serveBeta(w, r, token) // archive_test.go
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/v1.0")
	q := r.URL.Query()
	if g.shared != "" {
		rest, ok := strings.CutPrefix(p, g.root()+"/")
		if !ok && g.sharedAlias != "" {
			rest, ok = strings.CutPrefix(p, "/users/"+g.sharedAlias+"/")
		}
		switch {
		case !ok:
			g.ownAsks = append(g.ownAsks, p)
			writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorInvalidUser"}})
			return
		case g.sharedAnswer != 0:
			writeJSON(w, g.sharedAnswer, map[string]any{"error": map[string]any{"code": "ErrorAccessDenied"}})
			return
		case !g.sharedRead[token]:
			writeJSON(w, 403, map[string]any{"error": map[string]any{"code": "ErrorAccessDenied"}})
			return
		}
		p = "/me/" + rest
	}
	switch {
	case p == "/me/mailFolders":
		g.listFolders(w, "", q)
	case strings.HasPrefix(p, "/me/mailFolders/") && strings.HasSuffix(p, "/childFolders"):
		g.listFolders(w, strings.TrimSuffix(strings.TrimPrefix(p, "/me/mailFolders/"), "/childFolders"), q)
	case strings.HasPrefix(p, "/me/mailFolders/") && strings.HasSuffix(p, "/messages/delta"):
		g.delta(w, strings.TrimSuffix(strings.TrimPrefix(p, "/me/mailFolders/"), "/messages/delta"), q)
	case strings.HasPrefix(p, "/me/mailFolders/"):
		name := strings.TrimPrefix(p, "/me/mailFolders/")
		for _, f := range g.folders {
			if f.wellKnown == name || f.id == name {
				writeJSON(w, 200, map[string]any{"id": f.id})
				return
			}
		}
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorFolderNotFound"}})
	case strings.HasPrefix(p, "/me/messages/") && strings.HasSuffix(p, "/$value"):
		g.value(w, strings.TrimSuffix(strings.TrimPrefix(p, "/me/messages/"), "/$value"))
	case strings.HasPrefix(p, "/me/contact"):
		if !g.contactsRead[token] {
			g.paths = append(g.paths, p)
			writeJSON(w, 403, map[string]any{"error": map[string]any{"code": "ErrorAccessDenied"}})
			return
		}
		g.serveContacts(w, p, q) // contacts_test.go
	case g.cals != nil && (strings.HasPrefix(p, "/me/calendar") || strings.HasPrefix(p, "/me/events/")):
		if !g.calendarsRead[token] {
			writeJSON(w, 403, map[string]any{"error": map[string]any{"code": "ErrorAccessDenied"}})
			return
		}
		g.cals.serve(w, r, p, q) // calendars_test.go
	case p == "/me/notes":
		g.noteAsks++
		if !g.notesRead[token] {
			writeJSON(w, 403, map[string]any{"error": map[string]any{"code": "ErrorAccessDenied"}})
			return
		}
		g.listNotes(w, q) // notes_test.go
	default:
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
	}
}

func (g *fakeGraph) login(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := r.ParseForm(); err != nil || r.Form.Get("client_id") != testClient {
		writeJSON(w, 400, map[string]any{"error": "invalid_client"})
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/login/"+testTenant+"/oauth2/v2.0/") {
		writeJSON(w, 400, map[string]any{"error": "invalid_request"})
		return
	}
	switch strings.TrimPrefix(r.URL.Path, "/login/"+testTenant+"/oauth2/v2.0/") {
	case "devicecode":
		g.scopes = append(g.scopes, r.Form.Get("scope"))
		if s := r.Form.Get("scope"); !knownScopes[s] {
			writeJSON(w, 400, map[string]any{"error": "invalid_scope"})
			return
		}
		writeJSON(w, 200, map[string]any{"device_code": "dc-example-device-code", "user_code": "ABCD-EFGH", "verification_uri": "https://microsoft.com/devicelogin",
			"expires_in": 900, "interval": 5, "message": "To sign in, use a web browser to open the page https://microsoft.com/devicelogin and enter the code ABCD-EFGH."})
	case "token":
		switch r.Form.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			if r.Form.Get("device_code") != "dc-example-device-code" {
				writeJSON(w, 400, map[string]any{"error": "bad_verification_code"})
				return
			}
			switch g.deviceState {
			case "pending":
				writeJSON(w, 400, map[string]any{"error": "authorization_pending", "error_description": "AADSTS70016: pending dc-example-device-code"})
			case "declined":
				writeJSON(w, 400, map[string]any{"error": "authorization_declined"})
			case "expired":
				writeJSON(w, 400, map[string]any{"error": "expired_token"})
			case "admin_consent": // the identity platform's answer when an administrator has to consent first
				writeJSON(w, 400, map[string]any{"error": "invalid_grant", "error_description": "AADSTS65001: The user or administrator has not consented to use the application.", "error_codes": []int{65001}})
			case "admin_needed":
				writeJSON(w, 400, map[string]any{"error": "access_denied", "error_description": "AADSTS90094: The grant requires admin permission.", "error_codes": []int{90094}})
			case "consent_required":
				writeJSON(w, 400, map[string]any{"error": "consent_required"})
			case "other_grant":
				writeJSON(w, 400, map[string]any{"error": "invalid_grant", "error_codes": []int{70000}})
			default:
				writeJSON(w, 200, map[string]any{"access_token": "access-token-device", "refresh_token": testRefresh, "expires_in": 3600, "token_type": "Bearer",
					"id_token": idToken(map[string]any{"preferred_username": "Person@Source.Example", "name": "A person"})})
			}
		case "refresh_token":
			if g.revoked || r.Form.Get("refresh_token") != g.refresh {
				writeJSON(w, 400, map[string]any{"error": "invalid_grant", "error_description": "AADSTS70008: the refresh token has expired " + r.Form.Get("refresh_token")})
				return
			}
			g.issued++
			at := "access-token-" + strconv.Itoa(g.issued)
			g.valid[at] = true
			g.scopes = append(g.scopes, r.Form.Get("scope"))
			if !knownScopes[r.Form.Get("scope")] {
				writeJSON(w, 400, map[string]any{"error": "invalid_scope"})
				return
			}
			g.archiveRead[at] = strings.Contains(r.Form.Get("scope"), "User.Read.All")
			g.contactsRead[at] = strings.Contains(r.Form.Get("scope"), ContactsPermission)
			g.calendarsRead[at] = strings.Contains(r.Form.Get("scope"), CalendarsPermission)
			g.notesRead[at] = strings.Contains(r.Form.Get("scope"), NotesPermission)
			g.sharedRead[at] = strings.Contains(r.Form.Get("scope"), SharedMailPermission)
			g.refresh = "rt-rotated-" + strconv.Itoa(g.issued)
			writeJSON(w, 200, map[string]any{"access_token": at, "refresh_token": g.refresh, "expires_in": 3600, "token_type": "Bearer"})
		default:
			writeJSON(w, 400, map[string]any{"error": "unsupported_grant_type"})
		}
	default:
		writeJSON(w, 404, map[string]any{"error": "invalid_request"})
	}
}

// listFolders answers a folder listing, one folder a page so the paging is used.
func (g *fakeGraph) listFolders(w http.ResponseWriter, parent string, q url.Values) {
	if parent != "" && g.folder(parent) == nil {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
		return
	}
	var kids []*fakeFolder
	for _, f := range g.folders {
		if f.parent == parent {
			kids = append(kids, f)
		}
	}
	at, _ := strconv.Atoi(q.Get("$skip"))
	out := map[string]any{"value": []any{}}
	if at < len(kids) {
		f := kids[at]
		n := 0
		for _, c := range g.folders {
			if c.parent == f.id {
				n++
			}
		}
		out["value"] = []any{map[string]any{"id": f.id, "displayName": f.name, "parentFolderId": "root", "childFolderCount": n}}
	}
	if at+1 < len(kids) {
		base := g.srv.URL + "/v1.0" + g.root() + "/mailFolders"
		if parent != "" {
			base += "/" + parent + "/childFolders"
		}
		out["@odata.nextLink"] = base + "?$select=id,displayName,childFolderCount&$top=100&$skip=" + strconv.Itoa(at+1)
	}
	writeJSON(w, 200, out)
}

// delta answers a folder's delta: pages of pageSize by skip, then a delta link that remembers how many messages
// were listed, so a later call gives only the newer ones.
func (g *fakeGraph) delta(w http.ResponseWriter, id string, q url.Values) {
	g.deltaOf(w, g.folder(id), q, g.srv.URL+"/v1.0"+g.root()+"/mailFolders/"+id+"/messages/delta")
}

// deltaOf is delta for folder f, whose delta query is at base.
func (g *fakeGraph) deltaOf(w http.ResponseWriter, f *fakeFolder, q url.Values, base string) {
	if f == nil {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
		return
	}
	if q.Get("$select") != messageFields && q.Get("$deltatoken") == "" && q.Get("$skiptoken") == "" {
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
		return
	}
	from := 0
	if dt := q.Get("$deltatoken"); dt != "" {
		if g.forget {
			g.forget = false
			writeJSON(w, 410, map[string]any{"error": map[string]any{"code": "SyncStateNotFound"}})
			return
		}
		from, _ = strconv.Atoi(dt)
	}
	if st := q.Get("$skiptoken"); st != "" {
		from, _ = strconv.Atoi(st)
	}
	end := min(from+g.pageSize, len(f.messages))
	var value []any
	for _, m := range f.messages[from:end] {
		v := map[string]any{"id": m.id, "isRead": m.read, "isDraft": m.draft, "flag": map[string]any{"flagStatus": "notFlagged"}}
		if !m.noID && !g.oldListing {
			v["internetMessageId"] = "<" + m.id + "@source.example>"
		}
		if m.received != "" {
			v["receivedDateTime"] = m.received
		}
		if m.flagged {
			v["flag"] = map[string]any{"flagStatus": "flagged"}
		}
		value = append(value, v)
	}
	if end == len(f.messages) {
		for _, id := range f.removed {
			value = append(value, map[string]any{"id": id, "@removed": map[string]any{"reason": "deleted"}})
		}
	}
	out := map[string]any{"value": value}
	if end < len(f.messages) {
		out["@odata.nextLink"] = base + "?$skiptoken=" + strconv.Itoa(end)
	} else {
		out["@odata.deltaLink"] = base + "?$deltatoken=" + strconv.Itoa(end)
	}
	writeJSON(w, 200, out)
}

func (g *fakeGraph) value(w http.ResponseWriter, id string) {
	if status := g.broken[id]; status != 0 {
		writeJSON(w, status, map[string]any{"error": map[string]any{"code": "ErrorInternalServerError"}})
		return
	}
	if g.deleted[id] {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
		return
	}
	for _, f := range g.folders {
		for _, m := range f.messages {
			if m.id != id {
				continue
			}
			g.downloads++
			w.Header().Set("Content-Type", "text/plain")
			if m.noID {
				fmt.Fprintf(w, "Subject: message %s\r\n\r\nThe text of %s.\r\n", id, id)
				return
			}
			if m.size > 0 {
				g.mu.Unlock()
				defer g.mu.Lock()
				head := "Subject: a large message\r\n\r\n"
				_, _ = io.WriteString(w, head)
				line := strings.Repeat("x", 1022) + "\r\n"
				for n := len(head); n < m.size; n += len(line) {
					if _, err := io.WriteString(w, line); err != nil {
						return
					}
				}
				return
			}
			fmt.Fprintf(w, "Message-ID: <%s@source.example>\r\nSubject: message %s\r\n\r\nThe text of %s.\r\n", id, id, id)
			return
		}
	}
	writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
}
