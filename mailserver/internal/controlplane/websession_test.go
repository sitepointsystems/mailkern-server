// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const webToken = "mks_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// webFake is the control plane's /internal/v1/web-sessions calls: an answer per path, and the bodies received.
type webFake struct {
	mu      sync.Mutex
	answers map[string]struct {
		status int
		body   string
	}
	bodies map[string]map[string]string
}

func newWebFake(t *testing.T) (*webFake, *Client) {
	t.Helper()
	f := &webFake{answers: map[string]struct {
		status int
		body   string
	}{}, bodies: map[string]map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.bodies[r.URL.Path] = body
		a, ok := f.answers[r.URL.Path]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if a.status == http.StatusNoContent {
			w.WriteHeader(a.status)
			return
		}
		ct := "application/json"
		if a.status >= 400 {
			ct = "application/problem+json"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func (f *webFake) answer(path string, status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[path] = struct {
		status int
		body   string
	}{status, body}
}

func (f *webFake) body(path string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[path]
}

func problem(status int, code, extra string) string {
	return `{"type":"x","title":"x","status":` + itoa(status) + `,"code":"` + code + `"` + extra + `}`
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestWebSignIn(t *testing.T) {
	f, c := newWebFake(t)
	f.answer("/internal/v1/web-sessions", http.StatusCreated, string(fixture(t, "web-signin.json")))
	tok, s, err := c.WebSignIn(ctx, "one@mail.example.com", "mailkern-mailbox-password", "192.0.2.7", WebClient{})
	if err != nil {
		t.Fatal(err)
	}
	if tok != webToken || s.ID != "wss_01KBQ8ZJ4P6X9W2G1ZY7A5Q8TC" || s.Idle != 12*time.Hour || s.Mailbox.Store != storeOne || len(s.Mailbox.Aliases) != 1 {
		t.Fatalf("%q %+v", tok, s)
	}
	if !s.ExpiresAt.Equal(time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)) {
		t.Fatal(s.ExpiresAt)
	}
	if b := f.body("/internal/v1/web-sessions"); b["username"] != "one@mail.example.com" || b["password"] != "mailkern-mailbox-password" || b["remote_ip"] != "192.0.2.7" || len(b) != 3 {
		t.Fatalf("%v", b)
	}

	for _, tc := range []struct {
		status int
		body   string
		want   func(error) bool
	}{
		{401, problem(401, "unauthenticated", ""), func(e error) bool { return errors.Is(e, ErrBadLogin) }},
		{422, problem(422, "validation_failed", ""), func(e error) bool { return errors.Is(e, ErrBadLogin) }},
		{403, problem(403, "mailbox_paused", ""), func(e error) bool {
			var r *Refused
			return errors.As(e, &r) && r.Code == "mailbox_paused"
		}},
		{500, problem(500, "internal", ""), func(e error) bool { return errors.Is(e, ErrUnavailable) }},
		{201, `{"token":"mks_short","session":{},"mailbox":{}}`, func(e error) bool { return errors.Is(e, ErrUnavailable) }},
		{201, strings.Replace(string(fixture(t, "web-signin.json")), `"token": "mks_0123`, `"token": "mks_X123`, 1), func(e error) bool { return errors.Is(e, ErrUnavailable) }},
		{201, strings.Replace(string(fixture(t, "web-signin.json")), `"imap", "smtp", "jmap"`, `"imap", "smtp"`, 1), func(e error) bool { return errors.Is(e, ErrUnavailable) }},
		{201, string(fixture(t, "web-session.json")), func(e error) bool { return errors.Is(e, ErrUnavailable) }}, // no token
	} {
		f.answer("/internal/v1/web-sessions", tc.status, tc.body)
		if _, _, err := c.WebSignIn(ctx, "one@mail.example.com", "mailkern-mailbox-password", "", WebClient{}); !tc.want(err) {
			t.Fatalf("%d %s: %v", tc.status, tc.body, err)
		}
	}
	// out of the limits: no call at all
	f.answer("/internal/v1/web-sessions", http.StatusCreated, string(fixture(t, "web-signin.json")))
	for _, up := range [][2]string{{"", "x"}, {"one@mail.example.com", ""}, {strings.Repeat("a", 255), "x"}, {"one@mail.example.com", strings.Repeat("p", 1025)}} {
		if _, _, err := c.WebSignIn(ctx, up[0], up[1], "", WebClient{}); !errors.Is(err, ErrBadLogin) {
			t.Fatal(err)
		}
	}
}

func TestWebCheckAndSignOut(t *testing.T) {
	f, c := newWebFake(t)
	f.answer("/internal/v1/web-sessions/check", http.StatusOK, string(fixture(t, "web-session.json")))
	s, err := c.WebCheck(ctx, webToken, WebClient{})
	if err != nil || s.Mailbox.Address != "one@mail.example.com" {
		t.Fatalf("%+v %v", s, err)
	}
	if b := f.body("/internal/v1/web-sessions/check"); b["token"] != webToken || len(b) != 1 {
		t.Fatalf("%v", b)
	}
	if _, err := c.WebCheck(ctx, "mks_notatoken", WebClient{}); !errors.Is(err, ErrNoSession) {
		t.Fatal(err)
	}
	f.answer("/internal/v1/web-sessions/check", http.StatusUnauthorized, problem(401, "unauthenticated", ""))
	if _, err := c.WebCheck(ctx, webToken, WebClient{}); !errors.Is(err, ErrNoSession) {
		t.Fatal(err)
	}
	f.answer("/internal/v1/web-sessions/check", http.StatusForbidden, problem(403, "tenant_suspended", ""))
	var r *Refused
	if _, err := c.WebCheck(ctx, webToken, WebClient{}); !errors.As(err, &r) || r.Code != "tenant_suspended" {
		t.Fatal(err)
	}
	f.answer("/internal/v1/web-sessions/check", http.StatusOK, string(fixture(t, "web-signin.json")))
	if _, err := c.WebCheck(ctx, webToken, WebClient{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a check's answer carries no token: %v", err)
	}

	f.answer("/internal/v1/web-sessions/sign-out", http.StatusNoContent, "")
	if err := c.WebSignOut(ctx, webToken); err != nil {
		t.Fatal(err)
	}
	if err := c.WebSignOut(ctx, "not-a-token"); err != nil {
		t.Fatal(err)
	}
}

func TestWebChangePassword(t *testing.T) {
	f, c := newWebFake(t)
	path := "/internal/v1/web-sessions/password"
	f.answer(path, http.StatusOK, `{"web_sessions_ended":2}`)
	n, err := c.WebChangePassword(ctx, webToken, "mailkern-old-password", "mailkern-new-password")
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if b := f.body(path); b["current_password"] != "mailkern-old-password" || b["new_password"] != "mailkern-new-password" || b["token"] != webToken {
		t.Fatalf("%v", b)
	}
	f.answer(path, http.StatusUnprocessableEntity, problem(422, "validation_failed", `,"errors":[{"pointer":"/current_password","code":"wrong","message":"The current password is wrong."}]`))
	var inv *Invalid
	if _, err := c.WebChangePassword(ctx, webToken, "x", "mailkern-new-password"); !errors.As(err, &inv) || inv.Pointer != "/current_password" || inv.Code != "wrong" || inv.Message != "The current password is wrong." {
		t.Fatalf("%v %+v", err, inv)
	}
	f.answer(path, http.StatusUnprocessableEntity, problem(422, "validation_failed", `,"errors":[{"pointer":"/new_password","code":"weak","message":"line one\nline two"}]`))
	if _, err := c.WebChangePassword(ctx, webToken, "x", "y"); !errors.As(err, &inv) || inv.Code != "weak" || inv.Message != "" {
		t.Fatalf("a message with a line break is dropped: %+v", inv)
	}
	for _, bad := range []string{`{"web_sessions_ended":-1}`, `{}`, `{"web_sessions_ended":1,"x":1}`} {
		f.answer(path, http.StatusOK, bad)
		if _, err := c.WebChangePassword(ctx, webToken, "x", "y"); !errors.Is(err, ErrUnavailable) {
			t.Fatal(bad, err)
		}
	}
	if _, err := c.WebChangePassword(ctx, webToken, "", "y"); !errors.As(err, &inv) || inv.Pointer != "/current_password" {
		t.Fatal(err)
	}
}

func TestWebAppPasswords(t *testing.T) {
	f, c := newWebFake(t)
	f.answer("/internal/v1/web-sessions/app-passwords/list", http.StatusOK, string(fixture(t, "web-app-passwords.json")))
	list, err := c.WebAppPasswords(ctx, webToken)
	if err != nil || len(list) != 2 || list[0].Name != "Laptop" || list[0].LastUsedAt != nil || list[1].LastUsedAt == nil {
		t.Fatalf("%+v %v", list, err)
	}
	f.answer("/internal/v1/web-sessions/app-passwords/list", http.StatusOK, `{"app_passwords":[{"id":"map_x","name":"A","last_used_at":null,"created_at":"2026-12-10T06:00:00.000Z"}]}`)
	if _, err := c.WebAppPasswords(ctx, webToken); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}

	made := `{"app_password":{"id":"map_01KBQ8ZJ5Q7Y0X3H2AZ8B6R9VD","name":"Laptop","last_used_at":null,"created_at":"2026-12-10T06:00:00.000Z"},"password":"abcd-efgh-ijkm-npqr-stuv"}`
	f.answer("/internal/v1/web-sessions/app-passwords/create", http.StatusCreated, made)
	a, pw, err := c.WebCreateAppPassword(ctx, webToken, "mailkern-old-password", "Laptop")
	if err != nil || a.Name != "Laptop" || pw != "abcd-efgh-ijkm-npqr-stuv" {
		t.Fatal(a, pw, err)
	}
	if b := f.body("/internal/v1/web-sessions/app-passwords/create"); b["name"] != "Laptop" || b["current_password"] != "mailkern-old-password" || b["token"] != webToken {
		t.Fatalf("%v", b)
	}
	f.answer("/internal/v1/web-sessions/app-passwords/create", http.StatusConflict, problem(409, "limit_reached", `,"detail":"A mailbox has at most 10 app passwords. Revoke one first."`))
	var inv *Invalid
	if _, _, err := c.WebCreateAppPassword(ctx, webToken, "mailkern-old-password", "Eleven"); !errors.As(err, &inv) || inv.Code != "limit_reached" || !strings.Contains(inv.Message, "at most 10") {
		t.Fatal(err)
	}
	if _, _, err := c.WebCreateAppPassword(ctx, webToken, "mailkern-old-password", ""); !errors.As(err, &inv) || inv.Pointer != "/name" {
		t.Fatal(err)
	}
	// the current password (#1778): none given is not a wrong one, and a control plane that refuses the field itself
	// (one of another version) is not a wrong password either
	if _, _, err := c.WebCreateAppPassword(ctx, webToken, "", "Laptop"); !errors.As(err, &inv) || inv.Pointer != "/current_password" || inv.Code != "required" {
		t.Fatal(err)
	}
	f.answer("/internal/v1/web-sessions/app-passwords/create", http.StatusUnprocessableEntity, problem(422, "validation_failed", `,"errors":[{"pointer":"/current_password","code":"wrong","message":"The current password is wrong."}]`))
	if _, _, err := c.WebCreateAppPassword(ctx, webToken, "x", "Laptop"); !errors.As(err, &inv) || inv.Pointer != "/current_password" || inv.Code != "wrong" {
		t.Fatal(err)
	}
	for _, code := range []string{"unknown_field", "required"} {
		f.answer("/internal/v1/web-sessions/app-passwords/create", http.StatusUnprocessableEntity, problem(422, "validation_failed", `,"errors":[{"pointer":"/current_password","code":"`+code+`","message":"Not valid here."}]`))
		if _, _, err := c.WebCreateAppPassword(ctx, webToken, "x", "Laptop"); !errors.Is(err, ErrUnavailable) || errors.As(err, &inv) {
			t.Fatal(code, err)
		}
	}

	f.answer("/internal/v1/web-sessions/app-passwords/revoke", http.StatusNoContent, "")
	if err := c.WebRevokeAppPassword(ctx, webToken, "map_01KBQ8ZJ5Q7Y0X3H2AZ8B6R9VD"); err != nil {
		t.Fatal(err)
	}
	f.answer("/internal/v1/web-sessions/app-passwords/revoke", http.StatusNotFound, problem(404, "not_found", ""))
	if err := c.WebRevokeAppPassword(ctx, webToken, "map_01KBQ8ZJ5Q7Y0X3H2AZ8B6R9VD"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := c.WebRevokeAppPassword(ctx, webToken, "../../etc"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func FuzzDecodeWebSession(f *testing.F) {
	f.Add(fixture(f, "web-signin.json"), true)
	f.Add(fixture(f, "web-session.json"), false)
	f.Add([]byte(`{"session":{"id":"wss_","expires_at":"x","idle_seconds":1},"mailbox":null}`), false)
	f.Fuzz(func(t *testing.T, data []byte, withToken bool) {
		tok, s, err := DecodeWebSession(data, withToken)
		if err != nil {
			return
		}
		if withToken != (tok != "") || (withToken && !ValidWebToken(tok)) || s.Idle < time.Minute || !s.Mailbox.Store.Valid() {
			t.Fatalf("accepted %q", data)
		}
	})
}
