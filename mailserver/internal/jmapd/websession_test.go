// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// fakeWeb is the control plane's side of the browser sign-in: one@ signs in with passOne (never with an app
// password), paused@ is refused, down@ cannot be checked.
type fakeWeb struct {
	mu       sync.Mutex
	n        int
	sessions map[string]WebSession
	checks   int
	apps     []AppPassword
	now      func() time.Time
	// the client of the last sign-in and the last check (#1648)
	signInClient, checkClient WebClient
	// otherVersion: a control plane that does not take the current password for an app password (#1778)
	otherVersion bool
}

const appPasswordOne = "abcd-efgh-ijkm-npqr-stuv"

func newFakeWeb(now func() time.Time) *fakeWeb {
	return &fakeWeb{sessions: map[string]WebSession{}, now: now}
}

// device makes a session as the control plane does for a Mailkern app: no end by time, 400 days for the cookie.
func (f *fakeWeb) device(s WebSession) WebSession {
	s.Device = true
	s.ExpiresAt = f.now().Add(DeviceCookieAge)
	s.Idle = DeviceCookieAge
	return s
}

func (f *fakeWeb) SignIn(_ context.Context, username, password string, _ netip.Addr, client WebClient) (string, WebSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signInClient = client
	switch strings.ToLower(username) {
	case userOne:
		if password != passOne {
			return "", WebSession{}, ErrBadLogin
		}
		f.n++
		token := fmt.Sprintf("mks_%064x", f.n)
		s := WebSession{ID: fmt.Sprintf("wss_%d", f.n), ExpiresAt: f.now().Add(14 * 24 * time.Hour), Idle: 12 * time.Hour,
			Account: Account{Address: userOne, Tenant: "tnt_test", Mailbox: mbOne}}
		if client.Platform != "" {
			s = f.device(s)
		}
		f.sessions[token] = s
		return token, s, nil
	case userPaused:
		if password == passOne {
			return "", WebSession{}, &Refused{Reason: "mailbox_paused"}
		}
	case userDown:
		return "", WebSession{}, ErrUnavailable
	}
	return "", WebSession{}, ErrBadLogin
}

func (f *fakeWeb) Check(_ context.Context, token string, client WebClient) (WebSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	f.checkClient = client
	s, ok := f.sessions[token]
	if !ok {
		return WebSession{}, ErrNoSession
	}
	if !s.Device && client.Platform != "" { // a live browser session checked by an app becomes a device session
		s = f.device(s)
		f.sessions[token] = s
	}
	return s, nil
}

func (f *fakeWeb) Sessions(_ context.Context, token string) ([]SessionListed, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	own, ok := f.sessions[token]
	if !ok {
		return nil, ErrNoSession
	}
	var out []SessionListed
	for t, s := range f.sessions {
		if s.Account.Mailbox != own.Account.Mailbox {
			continue
		}
		kind := "browser"
		if s.Device {
			kind = "device"
		}
		out = append(out, SessionListed{ID: s.ID, Kind: kind, CreatedAt: f.now(), LastUsedAt: f.now(), Current: t == token})
	}
	return out, nil
}

func (f *fakeWeb) EndSession(_ context.Context, token, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	own, ok := f.sessions[token]
	if !ok {
		return ErrNoSession
	}
	for t, s := range f.sessions {
		if s.ID == id && s.Account.Mailbox == own.Account.Mailbox {
			delete(f.sessions, t)
			return nil
		}
	}
	return ErrNotFound
}

func (f *fakeWeb) checkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks
}

func (f *fakeWeb) end(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, token)
}

func (f *fakeWeb) SignOut(_ context.Context, token string) error {
	f.end(token)
	return nil
}

func (f *fakeWeb) ChangePassword(_ context.Context, token, current, next string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[token]
	switch {
	case !ok:
		return 0, ErrNoSession
	case current != passOne:
		return 0, &FieldError{Field: "current_password", Code: "wrong", Message: "The current password is wrong."}
	case len(next) < 12:
		return 0, &FieldError{Field: "new_password", Code: "length", Message: "Password must be 12 to 1024 bytes long."}
	}
	ended := 0
	for t, o := range f.sessions {
		if t != token && o.Account.Mailbox == s.Account.Mailbox {
			delete(f.sessions, t)
			ended++
		}
	}
	return ended, nil
}

func (f *fakeWeb) AppPasswords(_ context.Context, token string) ([]AppPassword, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[token]; !ok {
		return nil, ErrNoSession
	}
	return append([]AppPassword(nil), f.apps...), nil
}

func (f *fakeWeb) CreateAppPassword(_ context.Context, token, current, name string) (AppPassword, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[token]; !ok {
		return AppPassword{}, "", ErrNoSession
	}
	if f.otherVersion {
		return AppPassword{}, "", ErrUnavailable
	}
	if current != passOne {
		return AppPassword{}, "", &FieldError{Field: "current_password", Code: "wrong", Message: "The current password is wrong."}
	}
	if name == "" {
		return AppPassword{}, "", &FieldError{Field: "name", Code: "required", Message: "Name is required."}
	}
	if len(f.apps) >= 2 {
		return AppPassword{}, "", &FieldError{Field: "", Code: "limit_reached", Message: "A mailbox has at most 2 app passwords here."}
	}
	a := AppPassword{ID: fmt.Sprintf("map_%026d", len(f.apps)+1), Name: name, CreatedAt: f.now()}
	f.apps = append([]AppPassword{a}, f.apps...)
	return a, appPasswordOne, nil
}

func (f *fakeWeb) RevokeAppPassword(_ context.Context, token, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[token]; !ok {
		return ErrNoSession
	}
	for i, a := range f.apps {
		if a.ID == id {
			f.apps = append(f.apps[:i], f.apps[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

type webServer struct {
	*Server
	url    string
	origin string
	web    *fakeWeb
	logs   *syncBuffer
	waits  *[]time.Duration
	clock  *time.Time
	mu     *sync.Mutex
}

func newWebServer(t *testing.T, change func(*Config)) *webServer {
	t.Helper()
	cfg := DefaultConfig()
	if change != nil {
		change(&cfg)
	}
	logs := &syncBuffer{}
	st, err := store.New(t.TempDir(), slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, &fakeAuth{}, st, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	clock := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	srv.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	waits := &[]time.Duration{}
	srv.sleep = func(_ context.Context, d time.Duration) {
		mu.Lock()
		*waits = append(*waits, d)
		mu.Unlock()
	}
	web := newFakeWeb(srv.now)
	srv.SetWebSessions(web)
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return &webServer{Server: srv, url: hs.URL, origin: "https://" + strings.TrimPrefix(hs.URL, "http://"), web: web, logs: logs, waits: waits, clock: &clock, mu: &mu}
}

func (ws *webServer) advance(d time.Duration) {
	ws.mu.Lock()
	*ws.clock = ws.clock.Add(d)
	ws.mu.Unlock()
}

func (ws *webServer) waitCount() int {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return len(*ws.waits)
}

var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// do makes a request as the proxy forwards it; headers with an empty value are removed. Redirects are not followed.
func (ws *webServer) do(t *testing.T, method, path, contentType, body string, headers map[string]string) reply {
	t.Helper()
	req, err := http.NewRequest(method, ws.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: b}
}

// signIn signs one@ in through the JSON sign-in and returns the token from the cookie.
func (ws *webServer) signIn(t *testing.T) string {
	t.Helper()
	r := ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", `{"username":"one@example.com","password":"`+passOne+`"}`, map[string]string{"Origin": ws.origin})
	if r.status != http.StatusOK {
		t.Fatalf("sign-in: %d %s", r.status, r.body)
	}
	return cookieToken(t, r)
}

func cookieToken(t *testing.T, r reply) string {
	t.Helper()
	for _, c := range r.header.Values("Set-Cookie") {
		if strings.HasPrefix(c, SessionCookie+"=") {
			return strings.TrimPrefix(strings.SplitN(c, ";", 2)[0], SessionCookie+"=")
		}
	}
	t.Fatalf("no session cookie in %v", r.header.Values("Set-Cookie"))
	return ""
}

func (ws *webServer) withCookie(token string, more map[string]string) map[string]string {
	h := map[string]string{"Cookie": SessionCookie + "=" + token}
	for k, v := range more {
		h[k] = v
	}
	return h
}

func TestWebSignInSetsTheCookie(t *testing.T) {
	ws := newWebServer(t, nil)
	body := `{"username":"one@example.com","password":"` + passOne + `"}`

	// only from a page of this host
	for name, h := range map[string]map[string]string{
		"no origin":        nil,
		"another origin":   {"Origin": "https://evil.example"},
		"cross-site fetch": {"Sec-Fetch-Site": "cross-site"},
		"two origins":      {"Origin": ws.origin + ", https://evil.example"},
		"http, not https":  {"Origin": strings.Replace(ws.origin, "https://", "http://", 1)},
	} {
		if r := ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", body, h); r.status != http.StatusForbidden || len(r.header.Values("Set-Cookie")) != 0 {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	if r := ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", body, map[string]string{"Sec-Fetch-Site": "same-origin"}); r.status != http.StatusOK {
		t.Fatalf("Sec-Fetch-Site same-origin without Origin: %d %s", r.status, r.body)
	}

	r := ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", body, map[string]string{"Origin": ws.origin, "Cookie": SessionCookie + "=mks_" + strings.Repeat("f", 64)})
	if r.status != http.StatusOK {
		t.Fatalf("%d %s", r.status, r.body)
	}
	cookie := r.header.Get("Set-Cookie")
	for _, attr := range []string{SessionCookie + "=mks_", "; Path=/", "; Secure", "; HttpOnly", "; SameSite=Strict", "; Max-Age=1209600"} {
		if !strings.Contains(cookie, attr) {
			t.Fatalf("cookie %q lacks %q", cookie, attr)
		}
	}
	token := cookieToken(t, r)
	if token == "mks_"+strings.Repeat("f", 64) {
		t.Fatal("a cookie sent with the sign-in was kept: session fixation")
	}
	v := r.json(t)
	if v["username"] != userOne || v["csrfToken"] != csrfToken(token) || v["idleSeconds"] != float64(43200) || v["sessionUrl"] != ws.origin+"/jmap/session" {
		t.Fatalf("%v", v)
	}
	if strings.Contains(string(r.body), token) || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("the token is in the body or the answer may be cached: %s", r.body)
	}
	if logs := ws.logs.String(); strings.Contains(logs, passOne) || strings.Contains(logs, token[4:]) || !strings.Contains(logs, `"msg":"jmap web sign-in"`) {
		t.Fatalf("logs: %s", logs)
	}

	// GET /jmap/auth/session after a reload
	s := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", ws.withCookie(token, nil))
	if s.status != http.StatusOK || s.json(t)["csrfToken"] != csrfToken(token) {
		t.Fatalf("%d %s", s.status, s.body)
	}
	if r := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", nil); r.status != http.StatusUnauthorized || r.header.Get("WWW-Authenticate") != "" {
		t.Fatalf("no cookie: %d %v (a Basic challenge would make the browser ask)", r.status, r.header)
	}
}

func TestWebSignInRefusals(t *testing.T) {
	ws := newWebServer(t, func(c *Config) { c.AuthFailuresPerSource = 3 })
	login := func(body string) reply {
		return ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", body, map[string]string{"Origin": ws.origin})
	}
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"paused":        {`{"username":"paused@example.com","password":"` + passOne + `"}`, http.StatusForbidden},
		"unavailable":   {`{"username":"down@example.com","password":"x"}`, http.StatusServiceUnavailable},
		"unknown field": {`{"username":"one@example.com","password":"x","remember":true}`, http.StatusBadRequest},
		"two objects":   {`{"username":"one@example.com","password":"x"}{}`, http.StatusBadRequest},
		"not json":      {`username=one`, http.StatusBadRequest},
		"too large":     {`{"username":"one@example.com","password":"` + strings.Repeat("p", maxWebBody) + `"}`, http.StatusBadRequest},
		"empty":         {`{"username":"","password":""}`, http.StatusUnauthorized},
		"space in name": {`{"username":"one @example.com","password":"x"}`, http.StatusUnauthorized},
	} {
		if r := login(tc.body); r.status != tc.status || len(r.header.Values("Set-Cookie")) != 0 {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	if r := ws.do(t, http.MethodPost, "/jmap/auth/login", "text/plain", `{}`, map[string]string{"Origin": ws.origin}); r.status != http.StatusUnsupportedMediaType {
		t.Fatal(r.status)
	}
	if r := ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", `{}`, map[string]string{"Origin": ws.origin, "X-Forwarded-Proto": "http"}); r.status != http.StatusForbidden {
		t.Fatalf("plain http: %d", r.status)
	}

	// wrong passwords count with HTTP Basic's counts: they wait, and a source over its limit is refused
	before := ws.waitCount()
	for i := 0; i < 3; i++ {
		if r := login(`{"username":"one@example.com","password":"wrong"}`); r.status != http.StatusUnauthorized {
			t.Fatalf("%d %s", r.status, r.body)
		}
	}
	if ws.waitCount()-before != 3 {
		t.Fatalf("each failure waits: %d", ws.waitCount()-before)
	}
	if r := login(`{"username":"one@example.com","password":"` + passOne + `"}`); r.status != http.StatusTooManyRequests || r.header.Get("Retry-After") == "" {
		t.Fatalf("over the limit even with the right password: %d", r.status)
	}
	if strings.Contains(ws.logs.String(), "wrong") {
		t.Fatal("a password is in the log")
	}
}

func TestTheCookieLetsJMAPIn(t *testing.T) {
	ws := newWebServer(t, nil)
	token := ws.signIn(t)
	api := `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Core/echo",{"a":1},"0"]]}`

	// read with the cookie alone
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(token, nil)); r.status != http.StatusOK || r.json(t)["username"] != userOne {
		t.Fatalf("%d %s", r.status, r.body)
	}
	// write: the CSRF header and the same origin as well
	for name, h := range map[string]map[string]string{
		"no csrf":          {"Origin": ws.origin},
		"wrong csrf":       {"Origin": ws.origin, CSRFHeader: csrfToken(token + "x")},
		"another origin":   {"Origin": "https://evil.example", CSRFHeader: csrfToken(token)},
		"no origin at all": {CSRFHeader: csrfToken(token)},
	} {
		if r := ws.do(t, http.MethodPost, "/jmap/api", "application/json", api, ws.withCookie(token, h)); r.status != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	for _, h := range []map[string]string{
		{"Origin": ws.origin, CSRFHeader: csrfToken(token)},
		{"Sec-Fetch-Site": "same-origin", CSRFHeader: csrfToken(token)},
	} {
		if r := ws.do(t, http.MethodPost, "/jmap/api", "application/json", api, ws.withCookie(token, h)); r.status != http.StatusOK {
			t.Fatalf("%v: %d %s", h, r.status, r.body)
		}
	}

	// an Authorization header wins: a wrong Basic login with a live cookie is a wrong login
	req := ws.withCookie(token, map[string]string{"Authorization": "Basic b25lQGV4YW1wbGUuY29tOndyb25n"})
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", req); r.status != http.StatusUnauthorized {
		t.Fatalf("%d", r.status)
	}
	// two session cookies: neither is trusted
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", map[string]string{"Cookie": SessionCookie + "=" + token + "; " + SessionCookie + "=" + token}); r.status != http.StatusUnauthorized {
		t.Fatalf("%d", r.status)
	}

	// a live session is asked about at most once a minute
	checks := ws.web.checkCount()
	for i := 0; i < 3; i++ {
		ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(token, nil))
	}
	if ws.web.checkCount() != checks {
		t.Fatalf("checked %d times", ws.web.checkCount()-checks)
	}
	// ended elsewhere: refused once the minute is over, and the cookie is cleared
	ws.web.end(token)
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(token, nil)); r.status != http.StatusOK {
		t.Fatalf("within the minute: %d", r.status)
	}
	ws.advance(webCacheTime)
	r := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(token, nil))
	if r.status != http.StatusUnauthorized || r.header.Get("WWW-Authenticate") != "" || !strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("%d %v", r.status, r.header)
	}
}

func TestWebSignOutAndPassword(t *testing.T) {
	ws := newWebServer(t, nil)
	mine, other := ws.signIn(t), ws.signIn(t)
	write := func(token string) map[string]string {
		return ws.withCookie(token, map[string]string{"Origin": ws.origin, CSRFHeader: csrfToken(token)})
	}
	password := func(body string) reply {
		return ws.do(t, http.MethodPost, "/jmap/auth/password", "application/json", body, write(mine))
	}
	if r := ws.do(t, http.MethodPost, "/jmap/auth/password", "application/json", `{"currentPassword":"x","newPassword":"y"}`, ws.withCookie(mine, map[string]string{"Origin": ws.origin})); r.status != http.StatusForbidden {
		t.Fatalf("no csrf: %d", r.status)
	}
	before := ws.waitCount()
	r := password(`{"currentPassword":"wrong","newPassword":"mailkern-new-password"}`)
	if r.status != http.StatusUnprocessableEntity || r.json(t)["field"] != "current_password" || ws.waitCount() != before+1 {
		t.Fatalf("%d %s, waits %d", r.status, r.body, ws.waitCount()-before)
	}
	if r := password(`{"currentPassword":"` + passOne + `","newPassword":"short"}`); r.status != http.StatusUnprocessableEntity || r.json(t)["field"] != "new_password" {
		t.Fatalf("%d %s", r.status, r.body)
	}
	// the other session is cached here: a change through this server forgets it at once
	ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(other, nil))
	r = password(`{"currentPassword":"` + passOne + `","newPassword":"mailkern-new-password"}`)
	if r.status != http.StatusOK || r.json(t)["otherSessionsEnded"] != float64(1) {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(other, nil)); r.status != http.StatusUnauthorized {
		t.Fatalf("the other session: %d", r.status)
	}
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(mine, nil)); r.status != http.StatusOK {
		t.Fatalf("this session stays: %d", r.status)
	}
	if strings.Contains(ws.logs.String(), "mailkern-new-password") {
		t.Fatal("a password is in the log")
	}

	// sign-out: CSRF needed; then the session is gone here at once and the cookie cleared
	if r := ws.do(t, http.MethodPost, "/jmap/auth/logout", "", "", ws.withCookie(mine, nil)); r.status != http.StatusForbidden {
		t.Fatalf("%d", r.status)
	}
	r = ws.do(t, http.MethodPost, "/jmap/auth/logout", "", "", write(mine))
	if r.status != http.StatusNoContent || !strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("%d %v", r.status, r.header)
	}
	if r := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(mine, nil)); r.status != http.StatusUnauthorized {
		t.Fatalf("after sign-out: %d", r.status)
	}
}

func TestWebAppPasswords(t *testing.T) {
	ws := newWebServer(t, nil)
	token := ws.signIn(t)
	write := ws.withCookie(token, map[string]string{"Origin": ws.origin, CSRFHeader: csrfToken(token)})
	if r := ws.do(t, http.MethodGet, "/jmap/auth/app-passwords", "", "", ws.withCookie(token, nil)); r.status != http.StatusOK || string(r.body) != `{"appPasswords":[]}` {
		t.Fatalf("%d %s", r.status, r.body)
	}
	r := ws.do(t, http.MethodPost, "/jmap/auth/app-passwords", "application/json", `{"currentPassword":"`+passOne+`","name":"Laptop"}`, write)
	if r.status != http.StatusCreated || r.json(t)["password"] != appPasswordOne {
		t.Fatalf("%d %s", r.status, r.body)
	}
	id := r.json(t)["appPassword"].(map[string]any)["id"].(string)
	if strings.Contains(ws.logs.String(), appPasswordOne) {
		t.Fatal("an app password is in the log")
	}
	if r := ws.do(t, http.MethodPost, "/jmap/auth/app-passwords", "application/json", `{"currentPassword":"`+passOne+`","name":""}`, write); r.status != http.StatusUnprocessableEntity {
		t.Fatalf("%d", r.status)
	}
	ws.do(t, http.MethodPost, "/jmap/auth/app-passwords", "application/json", `{"currentPassword":"`+passOne+`","name":"Phone"}`, write)
	if r := ws.do(t, http.MethodPost, "/jmap/auth/app-passwords", "application/json", `{"currentPassword":"`+passOne+`","name":"Third"}`, write); r.status != http.StatusConflict {
		t.Fatalf("limit: %d %s", r.status, r.body)
	}
	if r := ws.do(t, http.MethodDelete, "/jmap/auth/app-passwords/"+url.PathEscape("map_nope"), "", "", write); r.status != http.StatusNotFound {
		t.Fatalf("%d", r.status)
	}
	if r := ws.do(t, http.MethodDelete, "/jmap/auth/app-passwords/"+id, "", "", ws.withCookie(token, nil)); r.status != http.StatusForbidden {
		t.Fatalf("no csrf: %d", r.status)
	}
	if r := ws.do(t, http.MethodDelete, "/jmap/auth/app-passwords/"+id, "", "", write); r.status != http.StatusNoContent {
		t.Fatalf("%d %s", r.status, r.body)
	}
}

// A new app password needs the current password, in the JSON call and in the account page's form (#1778). Only a really
// wrong one counts as a failed login, together with wrong sign-ins.
func TestAnAppPasswordNeedsTheCurrentPassword(t *testing.T) {
	const wrong = "mailkern-not-the-password"
	for _, way := range []string{"json", "form"} {
		t.Run(way, func(t *testing.T) {
			ws := newWebServer(t, func(c *Config) { c.AuthFailuresPerSource = 3 })
			token := ws.signIn(t)
			create := func(current string) reply {
				if way == "form" {
					return ws.do(t, http.MethodPost, "/jmap/account/app-passwords", formType, form("csrf", csrfToken(token), "name", "Laptop", "current_password", current),
						ws.withCookie(token, map[string]string{"Origin": ws.origin}))
				}
				return ws.do(t, http.MethodPost, "/jmap/auth/app-passwords", "application/json", `{"currentPassword":"`+current+`","name":"Laptop"}`,
					ws.withCookie(token, map[string]string{"Origin": ws.origin, CSRFHeader: csrfToken(token)}))
			}
			none := func(when string) {
				t.Helper()
				if len(ws.web.apps) != 0 {
					t.Fatalf("%s: an app password is made", when)
				}
			}
			before := ws.waitCount()

			// more often than the limit: neither no password nor a control plane of another version counts
			for i := 0; i < 5; i++ {
				if r := create(""); r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "Give your current password.") {
					t.Fatalf("no password: %d %s", r.status, r.body)
				}
			}
			ws.web.otherVersion = true
			for i := 0; i < 5; i++ {
				if r := create(passOne); r.status != http.StatusServiceUnavailable {
					t.Fatalf("another version: %d %s", r.status, r.body)
				}
			}
			ws.web.otherVersion = false
			none("no try at the password")
			if n := ws.waitCount() - before; n != 0 {
				t.Fatalf("%d waits without a wrong password", n)
			}

			// a wrong sign-in and two wrong passwords here make three
			login := func(pass string) reply {
				return ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", `{"username":"`+userOne+`","password":"`+pass+`"}`, map[string]string{"Origin": ws.origin})
			}
			if r := login(wrong); r.status != http.StatusUnauthorized {
				t.Fatalf("%d", r.status)
			}
			for i := 0; i < 2; i++ {
				if r := create(wrong); r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "The current password is wrong.") || strings.Contains(string(r.body), wrong) {
					t.Fatalf("wrong password: %d %s", r.status, r.body)
				}
			}
			if n := ws.waitCount() - before; n != 3 {
				t.Fatalf("each wrong password waits: %d", n)
			}
			if r := create(passOne); r.status != http.StatusTooManyRequests {
				t.Fatalf("over the limit even with the right password: %d %s", r.status, r.body)
			}
			if r := login(passOne); r.status != http.StatusTooManyRequests {
				t.Fatalf("the sign-in has the same count: %d", r.status)
			}
			none("wrong passwords")
			if logs := ws.logs.String(); strings.Contains(logs, wrong) || strings.Contains(logs, passOne) {
				t.Fatal("a password is in the log")
			}
		})
	}
}

func TestWithoutWebSessionsNoCookieIsRead(t *testing.T) {
	ts := newTestServer(t, nil)
	if r := ts.call(t, http.MethodPost, "/jmap/auth/login", `{"username":"one@example.com","password":"x"}`, "", "", nil); r.status != http.StatusNotFound {
		t.Fatalf("%d", r.status)
	}
	if r := ts.call(t, http.MethodGet, "/jmap/account", "", "", "", nil); r.status != http.StatusNotFound {
		t.Fatalf("%d", r.status)
	}
	r := ts.call(t, http.MethodGet, "/jmap/session", "", "", "", map[string]string{"Cookie": SessionCookie + "=mks_" + strings.Repeat("a", 64)})
	if r.status != http.StatusUnauthorized || r.header.Get("WWW-Authenticate") == "" {
		t.Fatalf("%d", r.status)
	}
}

func TestTokenAndCSRFForms(t *testing.T) {
	good := "mks_" + strings.Repeat("0a", 32)
	for tok, want := range map[string]bool{
		good: true, "": false, "mks_" + strings.Repeat("A", 64): false, "mks_" + strings.Repeat("a", 63): false,
		"mkx_" + strings.Repeat("a", 64): false, good + "a": false,
	} {
		if validToken(tok) != want {
			t.Fatalf("%q", tok)
		}
	}
	if csrfToken(good) == csrfToken(good+"x") || strings.Contains(csrfToken(good), good[4:]) || len(csrfToken(good)) != 43 {
		t.Fatal(csrfToken(good))
	}
}

func FuzzSessionCookie(f *testing.F) {
	f.Add(SessionCookie + "=mks_" + strings.Repeat("ab", 32))
	f.Add(SessionCookie + "=x; " + SessionCookie + "=y")
	f.Add("a=b; " + SessionCookie + "=")
	f.Fuzz(func(t *testing.T, cookie string) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Cookie", cookie)
		if tok := sessionToken(r); tok != "" && !validToken(tok) {
			t.Fatalf("%q gave %q", cookie, tok)
		}
	})
}
