// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	ctx = context.Background()
	mb  = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
)

const origin = "microsoft365:person@source.example"

// secrets are what must never be in an error or a log line.
var secrets = []string{"rt-first", "rt-rotated", "access-token-", "dc-example", "Person@", "person@", "AADSTS", "Bearer"}

func noSecrets(t *testing.T, where, s string) {
	t.Helper()
	for _, x := range secrets {
		if strings.Contains(s, x) {
			t.Errorf("%s holds %q: %s", where, x, s)
		}
	}
}

type reporter struct {
	mu      sync.Mutex
	reports []migrate.Progress
}

func (r *reporter) Report(_ context.Context, _ string, p migrate.Progress) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, p)
	return true, nil
}

func (r *reporter) last() migrate.Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reports[len(r.reports)-1]
}

type env struct {
	g    *fakeGraph
	st   *store.Store
	e    *migrate.Engine
	rep  *reporter
	logs *bytes.Buffer
	src  *Source
}

func newEnv(t *testing.T) *env {
	t.Helper()
	g := newFakeGraph(t)
	g.standard()
	st, err := store.New(filepath.Join(t.TempDir(), "store"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	rep := &reporter{}
	e, err := migrate.New(st, rep, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	v := &env{g: g, st: st, e: e, rep: rep, logs: logs}
	v.src = v.source(t)
	return v
}

func (v *env) source(t *testing.T) *Source {
	t.Helper()
	tokens, err := NewTokens(v.g.config(), testRefresh)
	if err != nil {
		t.Fatal(err)
	}
	src, err := New(v.g.config(), tokens)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func (v *env) run(t *testing.T, catchUp bool) (migrate.Progress, error) {
	t.Helper()
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: v.src, CatchUp: catchUp})
	if err != nil {
		noSecrets(t, "the run's error", err.Error())
	}
	noSecrets(t, "the log", v.logs.String())
	return p, err
}

func (v *env) count(t *testing.T, name string) int {
	t.Helper()
	h, err := v.st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	fi, ok := h.FolderByName(name)
	if !ok {
		t.Fatalf("no folder %q", name)
	}
	msgs, err := h.Messages(fi.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
}

func TestSignIn(t *testing.T) {
	g := newFakeGraph(t)
	cfg := g.config()
	in, err := BeginSignIn(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if in.UserCode != "ABCD-EFGH" || in.VerificationURI != "https://microsoft.com/devicelogin" || in.DeviceCode != "dc-example-device-code" ||
		in.ExpiresIn != 15*time.Minute || in.Interval != 5*time.Second {
		t.Fatalf("%+v", in)
	}
	// #1117: an administrator's consent is needed, said by the error code or by the error itself; another code of
	// invalid_grant is a refusal as before
	for state, want := range map[string]SignInState{"pending": SignInPending, "declined": SignInDeclined, "expired": SignInExpired,
		"admin_consent": SignInConsentRequired, "admin_needed": SignInConsentRequired, "consent_required": SignInConsentRequired, "other_grant": SignInRefused} {
		g.deviceState = state
		got, grant, err := PollSignIn(ctx, cfg, in.DeviceCode)
		if err != nil || got != want || grant != (Grant{}) {
			t.Errorf("%s: %v %+v %v", state, got, grant, err)
		}
	}
	if got, _, err := PollSignIn(ctx, cfg, "another-code"); err != nil || got != SignInExpired {
		t.Errorf("an unknown code: %v %v", got, err)
	}
	g.deviceState = "approved"
	got, grant, err := PollSignIn(ctx, cfg, in.DeviceCode)
	if err != nil || got != SignInApproved || grant.RefreshToken != testRefresh || grant.Account != "person@source.example" {
		t.Fatalf("%v %+v %v", got, grant, err)
	}
	// without a client id nothing starts
	if _, err := BeginSignIn(ctx, Config{}); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
	// Microsoft's address is https; a plain http one only on a loopback address
	for _, bad := range []Config{
		{ClientID: testClient, Authority: "http://login.example.com"},
		{ClientID: "not-a-guid"},
		{ClientID: testClient, Tenant: "a tenant/../x"},
	} {
		if _, err := bad.Check(); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}

func TestSignInHandler(t *testing.T) {
	g := newFakeGraph(t)
	const token = "mailkern-test-service-token-0123456789abcdef"
	h := Handler(g.config(), token, slog.New(slog.NewTextHandler(io.Discard, nil)))
	call := func(path, auth, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call(SignInPath, "wrong", "{}"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := call(SignInPath, token, "{}")
	if w.Code != 201 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Body.String())
	}
	var in map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &in)
	if in["user_code"] != "ABCD-EFGH" || in["handle"] != "dc-example-device-code" || in["expires_in"] != float64(900) || in["interval"] != float64(5) {
		t.Fatal(in)
	}
	w = call(SignInPollPath, token, `{"handle":"dc-example-device-code"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"pending"`) || !strings.Contains(w.Body.String(), `"refresh_token":null`) {
		t.Fatal(w.Code, w.Body.String())
	}
	g.deviceState = "approved"
	w = call(SignInPollPath, token, `{"handle":"dc-example-device-code"}`)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 || out["state"] != "approved" || out["refresh_token"] != testRefresh || out["account"] != "person@source.example" {
		t.Fatal(w.Code, out)
	}
	if w := call(SignInPollPath, token, `{}`); w.Code != 422 {
		t.Fatal(w.Code)
	}
	// Microsoft cannot be reached: 502, tried again by the control plane
	g.srv.Close()
	if w := call(SignInPath, token, "{}"); w.Code != 502 || !strings.Contains(w.Body.String(), "source_unavailable") {
		t.Fatal(w.Code, w.Body.String())
	}
	// no app: 503 not_configured
	off := Handler(Config{}, token, nil)
	w = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, SignInPath, strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+token)
	off.ServeHTTP(w, r)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "not_configured") {
		t.Fatal(w.Code, w.Body.String())
	}
}

// A call's own app (#1094) is used instead of the settings', and a bad one is refused before anything is sent.
func TestSignInHandlerApp(t *testing.T) {
	g := newFakeGraph(t)
	g.deviceState = "approved"
	const token = "mailkern-test-service-token-0123456789abcdef"
	const other = "00000000-0000-4000-8000-000000000009"
	var asked atomic.Int64
	count := g.srv.Config.Handler
	g.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		count.ServeHTTP(w, r)
	})
	none, foreign := g.config(), g.config()
	none.ClientID, none.Tenant = "", ""
	foreign.ClientID, foreign.Tenant = other, "other.example"
	call := func(cfg Config, path, body string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		Handler(cfg, token, nil).ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	const app = `"app":{"client_id":"` + testClient + `","tenant":"` + testTenant + `"}`
	const handle = `"handle":"dc-example-device-code"`
	for name, cfg := range map[string]Config{"no app in the settings": none, "another app in the settings": foreign} {
		if code, body := call(cfg, SignInPath, `{`+app+`}`); code != 201 {
			t.Errorf("%s, sign-in: %d %s", name, code, body)
		}
		if code, body := call(cfg, SignInPollPath, `{`+handle+`,`+app+`}`); code != 200 || !strings.Contains(body, `"state":"approved"`) {
			t.Errorf("%s, poll: %d %s", name, code, body)
		}
	}
	// No app named: the settings' one. [] is what the control plane sends for an empty body.
	for _, body := range []string{"", "[]", "{}", `{"app":null}`} {
		if code, out := call(g.config(), SignInPath, body); code != 201 {
			t.Errorf("%q with an app in the settings: %d %s", body, code, out)
		}
		if code, out := call(none, SignInPath, body); code != 503 || !strings.Contains(out, "not_configured") {
			t.Errorf("%q with no app at all: %d %s", body, code, out)
		}
	}
	// An app without its tenant is not asked for at the settings' tenant (the fake knows only that one).
	if code, out := call(g.config(), SignInPath, `{"app":{"client_id":"`+testClient+`"}}`); code != 502 {
		t.Errorf("an app without a tenant: %d %s", code, out)
	}
	before := asked.Load()
	for body, want := range map[string]string{
		`{` + handle + `,"app":{}}`:                                                          "client_id_invalid",
		`{` + handle + `,"app":{"tenant":"` + testTenant + `"}}`:                             "client_id_invalid",
		`{` + handle + `,"app":{"client_id":"not-a-guid"}}`:                                  "client_id_invalid",
		`{` + handle + `,"app":{"client_id":"` + testClient + `","tenant":"a tenant/../x"}}`: "tenant_invalid",
		`{` + handle + `,"app":"` + testClient + `"}`:                                        "invalid",
		`{` + handle: "invalid",
	} {
		for _, path := range []string{SignInPath, SignInPollPath} {
			if code, out := call(g.config(), path, body); code != 422 || !strings.Contains(out, `"code":"`+want+`"`) {
				t.Errorf("%s %s: %d %s", path, body, code, out)
			}
		}
	}
	if n := asked.Load() - before; n != 0 {
		t.Errorf("a refused app was sent to Microsoft %d times", n)
	}
}

func TestFolders(t *testing.T) {
	v := newEnv(t)
	folders, err := v.src.Folders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]migrate.Folder{}
	for _, f := range folders {
		got[f.ID] = f
	}
	if len(folders) != 8 || got["AAMk-inbox"].Kind != migrate.KindInbox || got["AAMk-sent"].Kind != migrate.KindSent ||
		got["AAMk-deleted"].Kind != migrate.KindTrash || got["AAMk-junk"].Kind != migrate.KindJunk || got["AAMk-drafts"].Kind != migrate.KindDrafts ||
		got["AAMk-projects"].ParentID != "AAMk-inbox" || got["AAMk-2025"].ParentID != "AAMk-projects" || got["AAMk-receipts"].ParentID != "" ||
		got["AAMk-receipts"].Kind != migrate.KindOther || got["AAMk-2025"].Name != "2025" {
		t.Fatalf("%+v", folders)
	}
	if len(v.g.badPrefer) > 0 {
		t.Fatalf("asked without the immutable id: %v", v.g.badPrefer)
	}
}

func TestImportThroughTheEngine(t *testing.T) {
	v := newEnv(t)
	p, err := v.run(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != migrate.StateFinished || p.FoldersTotal != 8 || p.FoldersDone != 8 || p.Messages != 7 || p.Errors != 0 {
		t.Fatalf("%+v", p)
	}
	for name, n := range map[string]int{"INBOX": 3, "Sent": 1, "Drafts": 1, "INBOX/Projects": 1, "INBOX/Projects/2025": 1, "Receipts": 0} {
		if got := v.count(t, name); got != n {
			t.Errorf("%s: %d messages, want %d", name, got, n)
		}
	}
	h, _ := v.st.Open(mb)
	in, _ := h.FolderByName("INBOX")
	msgs, _ := h.Messages(in.ID)
	if msgs[0].Flags != store.FlagSeen || msgs[1].Flags != store.FlagFlagged || !msgs[0].InternalDate.Equal(time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("%+v", msgs)
	}
	r, _ := h.OpenMessage(msgs[0])
	body, _ := io.ReadAll(r)
	r.Close()
	if string(body) != "Message-ID: <AAMk-m1@source.example>\r\nSubject: message AAMk-m1\r\n\r\nThe text of AAMk-m1.\r\n" {
		t.Errorf("%q", body)
	}
	if len(v.g.badPrefer) > 0 {
		t.Fatalf("asked without the immutable id: %v", v.g.badPrefer)
	}
}

// A catch-up reads each folder's delta link: only what came since, nothing twice; a delta link Graph forgot
// starts that folder again, and the ledger keeps it from being stored twice.
func TestCatchUpByDelta(t *testing.T) {
	v := newEnv(t)
	if _, err := v.run(t, false); err != nil {
		t.Fatal(err)
	}
	inbox := v.g.folder("AAMk-inbox")
	inbox.messages = append(inbox.messages, fakeMessage{id: "AAMk-m4", received: "2024-03-01T00:00:00Z"})
	inbox.removed = []string{"AAMk-m1"} // deleted at the source: the import keeps its copy
	v.g.forget = true                   // and Graph forgot one folder's delta link
	before := v.g.requests
	p, err := v.run(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != migrate.StateFinished || p.Messages != 8 || v.count(t, "INBOX") != 4 {
		t.Fatalf("%+v, INBOX %d", p, v.count(t, "INBOX"))
	}
	// the well-known folders, the listings, one delta call a folder (one more for the forgotten one, and its
	// pages), and the new message
	if n := v.g.requests - before; n > 30 {
		t.Errorf("a catch-up made %d requests", n)
	}
}

// 429 with Retry-After: every request of the mailbox waits for it, and the run goes on.
func TestThrottling(t *testing.T) {
	v := newEnv(t)
	var mu sync.Mutex
	var waits []time.Duration
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cfg := v.g.config()
	cfg.Sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		now = now.Add(d)
		return nil
	}
	cfg.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	tokens, _ := NewTokens(cfg, testRefresh)
	v.src, _ = New(cfg, tokens)
	v.g.throttle = 3
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 7 {
		t.Fatalf("%+v %v", p, err)
	}
	if len(waits) != 3 || waits[0] != 3*time.Second || waits[2] != 3*time.Second {
		t.Fatalf("waits %v", waits)
	}
	// throttled past MaxTries: the run stops, the import still running, and is tried again
	v2 := newEnv(t)
	v2.g.throttle = 1000
	p, err = v2.run(t, false)
	if !errors.Is(err, ErrUnavailable) || p.State != migrate.StateRunning {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"3": 3 * time.Second, "0": time.Second, "100000": maxRetryAfter,
		"Sat, 12 Dec 2026 12:00:30 GMT": 30 * time.Second, "Sat, 12 Dec 2026 11:00:00 GMT": time.Second,
	} {
		if got, ok := retryAfter(v, now); !ok || got != want {
			t.Errorf("%q: %v %v", v, got, ok)
		}
	}
	for _, v := range []string{"", "-1", "soon"} {
		if _, ok := retryAfter(v, now); ok {
			t.Errorf("%q was read", v)
		}
	}
}

// An access token Graph refuses (it expired) is refreshed once and the request sent again; the refresh token the
// identity platform rotates is the one used next.
func TestTokenExpiry(t *testing.T) {
	v := newEnv(t)
	v.g.expireAfter = 3
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 7 {
		t.Fatalf("%+v %v", p, err)
	}
	if v.g.issued < 3 {
		t.Fatalf("%d access tokens", v.g.issued)
	}
}

// A refresh token the identity platform no longer takes ends the run at once, as Fatal.
func TestRevokedSignIn(t *testing.T) {
	v := newEnv(t)
	v.g.revoked = true
	_, err := v.run(t, false)
	var f migrate.Fatal
	if !errors.Is(err, ErrSignInRevoked) || !errors.As(err, &f) || f.FatalReason() != "sign_in_revoked" {
		t.Fatalf("%v", err)
	}
	// revoked during the run: the run stops at the next message, not one refresh a message
	v2 := newEnv(t)
	v2.g.expireAfter = 20
	if _, err := v2.src.Folders(ctx); err != nil {
		t.Fatal(err)
	}
	v2.g.mu.Lock()
	v2.g.revoked = true
	v2.g.mu.Unlock()
	_, err = v2.run(t, false)
	if !errors.Is(err, ErrSignInRevoked) {
		t.Fatalf("%v", err)
	}
	if v2.g.issued != 1 {
		t.Fatalf("%d tokens", v2.g.issued)
	}
}

// A message deleted at the source after it was listed is counted once, and not asked for again.
func TestMessageDeletedMidRun(t *testing.T) {
	v := newEnv(t)
	v.g.deleted["AAMk-m2"] = true
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 6 || p.Errors != 1 || p.LastError == "" {
		t.Fatalf("%+v %v", p, err)
	}
	before := v.g.requests
	p, err = v.run(t, true)
	if err != nil || p.Messages != 6 || p.Errors != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	// the catch-up: the well-known folders, the listings and one delta call a folder; no message fetched again
	if n := v.g.requests - before; n > 6+8+8 {
		t.Errorf("%d requests", n)
	}
	// a folder deleted at the source while it is read is done
	page, err := v.src.Messages(ctx, migrate.Folder{ID: "AAMk-gone"}, "")
	if err != nil || !page.Done || len(page.Messages) != 0 {
		t.Fatalf("%+v %v", page, err)
	}
}

// #1133: a message Graph answers with a 5xx every time is left out at the third run and the import finishes; one it
// throttles every time (429) is not, however often the import runs.
func TestAMessageGraphNeverGives(t *testing.T) {
	for _, status := range []int{500, 501, 503} {
		v := newEnv(t)
		v.g.broken = map[string]int{"AAMk-m2": status}
		for n := 1; n <= 2; n++ {
			if p, err := v.run(t, true); !errors.Is(err, migrate.ErrIncomplete) || p.Errors != 1 {
				t.Fatalf("%d, run %d: %+v %v", status, n, p, err)
			}
		}
		p, err := v.run(t, true)
		if err != nil || p.State != migrate.StateFinished || p.Messages != 6 || p.Errors != 1 || p.FoldersDone != 8 || v.count(t, "INBOX") != 2 {
			t.Fatalf("%d: %+v %v", status, p, err)
		}
	}
	v := newEnv(t)
	v.g.broken = map[string]int{"AAMk-m2": 429}
	for n := 1; n <= migrate.MaxRefusals+1; n++ {
		if p, err := v.run(t, true); !errors.Is(err, migrate.ErrIncomplete) || p.State != migrate.StateRunning {
			t.Fatalf("429, run %d: %+v %v", n, p, err)
		}
	}
	// what each error is: the same text and ErrUnavailable as before, and Refused for 5xx only
	for status, refused := range map[int]bool{500: true, 502: true, 503: true, 504: true, 429: false} {
		err := error(&triedError{what: "a message", status: status})
		var r migrate.Refused
		if !errors.Is(err, ErrUnavailable) || !errors.As(err, &r) || r.Refused() != refused || !strings.HasSuffix(err.Error(), fmt.Sprintf(": a message: status %d", status)) {
			t.Errorf("%d: %v", status, err)
		}
	}
	for status, refused := range map[int]bool{501: true, 400: false, 403: false, 404: false} {
		if (&statusError{what: "a message", status: status}).Refused() != refused {
			t.Errorf("%d", status)
		}
	}
}

// A message larger than a mailbox takes is counted and kept out; the rest goes in.
func TestHugeMessage(t *testing.T) {
	if testing.Short() {
		t.Skip("streams 64 MiB")
	}
	v := newEnv(t)
	inbox := v.g.folder("AAMk-inbox")
	inbox.messages = append(inbox.messages, fakeMessage{id: "AAMk-huge", size: store.MaxImportedMessage + 4096})
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 7 || p.Errors != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if v.count(t, "INBOX") != 3 {
		t.Fatal(v.count(t, "INBOX"))
	}
	if p.Bytes > 1<<20 {
		t.Fatalf("%d bytes kept", p.Bytes)
	}
}

// At most MaxConcurrent requests are under way at once for a mailbox, a message's body holding its slot.
func TestConcurrency(t *testing.T) {
	v := newEnv(t)
	v.g.slowBodies = 40 * time.Millisecond
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := v.src.Open(ctx, migrate.Folder{}, migrate.Message{ID: "AAMk-m1"})
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = io.ReadAll(r)
			r.Close()
		}()
	}
	wg.Wait()
	if v.g.maxFlight > MaxConcurrent || v.g.maxFlight < 2 {
		t.Fatalf("%d at once", v.g.maxFlight)
	}
}

// The token goes to Graph only: a cursor elsewhere is refused before anything is sent.
func TestNoTokenOutsideGraph(t *testing.T) {
	v := newEnv(t)
	var asked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked = true }))
	defer other.Close()
	_, err := v.src.Messages(ctx, migrate.Folder{ID: "AAMk-inbox"}, other.URL+"/v1.0/me/mailFolders/x/messages/delta")
	if err == nil || asked {
		t.Fatalf("%v %v", err, asked)
	}
	// and redirects are not followed
	if v.g.config().HTTP != nil {
		t.Fatal("the test config sets no client")
	}
	cfg, _ := v.g.config().Check()
	if cfg.HTTP.CheckRedirect == nil {
		t.Fatal("redirects followed")
	}
}
