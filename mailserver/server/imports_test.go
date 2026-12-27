// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/graph"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// #2240: the linked accounts synced at once are the daemon's setting, 500 unless set; a value that is not one stops it.
func TestTheLinkedAccountsSyncedAtOnceAreASetting(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	client, err := controlplane.New(controlplane.Config{BaseURL: "http://127.0.0.1:9", Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	open := func(value string, st *store.Store) (int, error) {
		p, err := openLinkedPull(func(k string) string { return map[string]string{envLinkedMaxSynced: value}[k] }, client, st, nil, imap.Options{}, log)
		if err != nil || p == nil {
			return 0, err
		}
		return p.Status().MaxSynced, nil
	}
	for value, want := range map[string]int{"": 500, "1": 1, " 750 ": 750, "10000": 10000} {
		if got, err := open(value, st); err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", value, got, err, want)
		}
	}
	for _, bad := range []string{"0", "-1", "10001", "many", "1.5"} {
		if _, err := open(bad, st); err == nil || !strings.Contains(err.Error(), envLinkedMaxSynced) {
			t.Errorf("%q: %v", bad, err)
		}
		if _, err := open(bad, nil); err == nil {
			t.Errorf("%q without a store: taken", bad)
		}
	}
}

// Imports over IMAP (M8.5 slice I5) run without a Microsoft 365 app: the check call is served, the runner is made,
// and a queued Microsoft 365 import on such a mail server ends instead of being tried for ever.
func TestImportsOverIMAPNeedNoMicrosoftApp(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	env := map[string]string{envServiceToken: testServiceToken}
	getenv := func(k string) string { return env[k] }
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	client, err := controlplane.New(controlplane.Config{BaseURL: "http://127.0.0.1:9", Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	h, runner, err := openImports(getenv, client, st, imap.Options{}, log)
	if err != nil || h == nil || runner == nil {
		t.Fatalf("%v %v %v", h, runner, err)
	}
	call := func(path, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testServiceToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := call("/internal/v1/imports/imap/check", `{"host":"10.0.0.1","username":"a","password":"b"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("the IMAP check: %d", code)
	}
	if code := call("/internal/v1/linked-accounts/check", `{"imap":{"host":"10.0.0.1","username":"a","password":"b"},"smtp":{"host":"10.0.0.1","port":465,"security":"tls","username":"a","password":"b"}}`); code != http.StatusUnprocessableEntity {
		t.Errorf("the linked account check (#1031): %d", code)
	}
	if code := call("/internal/v1/imports/microsoft365/sign-in", `{}`); code != http.StatusServiceUnavailable {
		t.Errorf("the Microsoft 365 sign-in without an app: %d", code)
	}
	if _, _, err := openImports(getenv, client, nil, imap.Options{}, log); err != nil {
		t.Errorf("without a store: %v", err)
	}
	var _ migrate.Fatal = errNotConfigured{}
	var _ migrate.Fatal = errBadAccount{}
	var _ migrate.Fatal = errBadApp{}
}

// Two companies sign in and import with their own apps in one running mk-mail, a third with the app of the settings,
// and an import whose app is not one ends alone, without a request to Microsoft (#1094).
func TestImportsWithTheirOwnMicrosoftApps(t *testing.T) {
	const (
		ownA, ownB, settings = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000e"
		idA, idB             = "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTA", "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTB"
		idDefault, idBad     = "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTC", "mim_01KC0Q3W5Z9N7RB4XAV2D6HJTD"
	)
	var mu sync.Mutex
	asked := map[string]bool{}     // what the identity platform was asked: grant, client id, tenant, token or code
	ended := map[string][]string{} // the last state and reason of each import
	microsoft := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rest, login := strings.CutPrefix(r.URL.Path, "/login/")
		if !login {
			if strings.HasSuffix(r.URL.Path, "/mailFolders") {
				io.WriteString(w, `{"value":[]}`)
				return
			}
			w.WriteHeader(http.StatusNotFound) // no well-known folder
			io.WriteString(w, `{}`)
			return
		}
		tenant, call, _ := strings.Cut(rest, "/oauth2/v2.0/")
		_ = r.ParseForm()
		mu.Lock()
		asked[strings.Join([]string{call, r.Form.Get("client_id"), tenant, r.Form.Get("refresh_token") + r.Form.Get("device_code")}, " ")] = true
		mu.Unlock()
		if call == "devicecode" {
			io.WriteString(w, `{"device_code":"dc-`+tenant+`","user_code":"ABCD-EFGH","verification_uri":"https://microsoft.com/devicelogin","expires_in":900,"interval":5}`)
			return
		}
		io.WriteString(w, `{"access_token":"at-example","refresh_token":"rt-`+tenant+`","expires_in":3600}`)
	}))
	t.Cleanup(microsoft.Close)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		id, call, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/internal/v1/mailbox-imports"), "/"), "/")
		switch call {
		case "":
			entry := func(id, mailbox, app string) string {
				return `{"id":"` + id + `","source":"microsoft_365","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"` + mailbox + `","account":null,"app":` + app + `}`
			}
			io.WriteString(w, `{"imports":[`+strings.Join([]string{
				entry(idA, "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", `{"client_id":"`+ownA+`","tenant":"a.example"}`),
				entry(idB, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", `{"client_id":"`+ownB+`","tenant":"b.example"}`),
				entry(idDefault, "cccccccc-cccc-4ccc-8ccc-cccccccccccc", `null`),
				entry(idBad, "dddddddd-dddd-4ddd-8ddd-dddddddddddd", `{"client_id":"not-a-guid","tenant":"bad.example"}`),
			}, ",")+`]}`)
		case "token":
			io.WriteString(w, `{"refresh_token":"rt-of-`+id+`"}`)
		case "progress":
			var p struct{ State, Reason string }
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			ended[id] = []string{p.State, p.Reason}
			mu.Unlock()
			io.WriteString(w, `{"state":"running","state_reason":null,"go_on":true}`)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(control.Close)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	client, err := controlplane.New(controlplane.Config{BaseURL: control.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{envServiceToken: testServiceToken, envM365ClientID: settings, envM365Tenant: "settings.example"}
	m365 := graph.Config{Authority: microsoft.URL + "/login", Graph: microsoft.URL + "/v1.0"}
	h, runner, err := openImportsWith(func(k string) string { return env[k] }, client, st, m365, imap.Options{}, imap.Options{}, log)
	if err != nil {
		t.Fatal(err)
	}
	call := func(path, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testServiceToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	want := map[string]bool{}
	for tenant, id := range map[string]string{"a.example": ownA, "b.example": ownB} {
		app := `"app":{"client_id":"` + id + `","tenant":"` + tenant + `"}`
		if code, out := call(graph.SignInPath, `{`+app+`}`); code != http.StatusCreated {
			t.Errorf("%s, sign-in: %d %s", tenant, code, out)
		}
		if code, out := call(graph.SignInPollPath, `{"handle":"dc-`+tenant+`",`+app+`}`); code != http.StatusOK || !strings.Contains(out, "rt-"+tenant) {
			t.Errorf("%s, poll: %d %s", tenant, code, out)
		}
		want["devicecode "+id+" "+tenant+" "] = true
		want["token "+id+" "+tenant+" dc-"+tenant] = true
	}
	runner.Concurrent = 4
	runner.Tick(t.Context())
	runner.Wait()

	want["token "+ownA+" a.example rt-of-"+idA] = true
	want["token "+ownB+" b.example rt-of-"+idB] = true
	want["token "+settings+" settings.example rt-of-"+idDefault] = true
	if !maps.Equal(asked, want) {
		t.Errorf("Microsoft was asked\n%v\nwant\n%v", asked, want)
	}
	for id, state := range map[string][]string{idA: {"finished", ""}, idB: {"finished", ""}, idDefault: {"finished", ""}, idBad: {"failed", "source_unavailable"}} {
		if !slices.Equal(ended[id], state) {
			t.Errorf("%s ended %v, want %v", id, ended[id], state)
		}
	}
}
