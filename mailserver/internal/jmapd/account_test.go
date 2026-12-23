// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func form(values ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(values); i += 2 {
		v.Set(values[i], values[i+1])
	}
	return v.Encode()
}

const formType = "application/x-www-form-urlencoded"

func TestAccountPageSignIn(t *testing.T) {
	ws := newWebServer(t, nil)
	r := ws.do(t, http.MethodGet, "/jmap/account?m=%3Cscript%3E", "", "", nil)
	if r.status != http.StatusOK || !strings.Contains(string(r.body), `action="/jmap/account/login"`) || strings.Contains(string(r.body), "<script") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	for k, want := range map[string]string{
		"Content-Security-Policy": accountCSP, "Cache-Control": "no-store", "X-Frame-Options": "DENY",
		"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "Content-Type": "text/html; charset=utf-8",
	} {
		if got := r.header.Get(k); got != want {
			t.Fatalf("%s: %q", k, got)
		}
	}
	if strings.Contains(string(r.body), "<script") || strings.Contains(string(r.body), " on") && strings.Contains(string(r.body), "onclick") {
		t.Fatal("the page has script")
	}
	if css := ws.do(t, http.MethodGet, "/jmap/account/style.css", "", "", nil); css.status != http.StatusOK || css.header.Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("%d", css.status)
	}
	// The page links the Mailkern icon tile, served from the page's own path with the tile's exact bytes (#1440).
	if !strings.Contains(string(r.body), `<link rel="icon" type="image/svg+xml" href="/jmap/account/favicon.svg">`) {
		t.Fatal("the page does not link the favicon")
	}
	const tile = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><rect width="128" height="128" rx="28" fill="#0b0c0f"/><g transform="translate(8.3 17.9) scale(0.96)"><polygon points="8,36 22,50 22,80 8,80" fill="#ffffff"/><polygon points="36,44 64,16 64,80 50,80 50,50 36,64" fill="#ffffff"/><polygon points="64,60 74,50 104,80 84,80" fill="#ffffff"/><polygon points="8,16 36,44 36,64 8,36" fill="#8b7bff"/><polygon points="64,40 88,16 108,16 64,60" fill="#8b7bff"/></g></svg>` + "\n"
	if icon := ws.do(t, http.MethodGet, "/jmap/account/favicon.svg", "", "", nil); icon.status != http.StatusOK || icon.header.Get("Content-Type") != "image/svg+xml" || string(icon.body) != tile {
		t.Fatalf("favicon: %d %q", icon.status, icon.header.Get("Content-Type"))
	}
	if r := ws.do(t, http.MethodGet, "/jmap/account", "", "", map[string]string{"X-Forwarded-Proto": "http"}); r.status != http.StatusForbidden {
		t.Fatalf("plain http: %d", r.status)
	}

	good := form("username", userOne, "password", passOne)
	if r := ws.do(t, http.MethodPost, "/jmap/account/login", formType, good, map[string]string{"Origin": "https://evil.example"}); r.status != http.StatusForbidden || len(r.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("another site's form: %d", r.status)
	}
	if r := ws.do(t, http.MethodPost, "/jmap/account/login", "application/json", `{}`, map[string]string{"Origin": ws.origin}); r.status != http.StatusUnsupportedMediaType {
		t.Fatalf("%d", r.status)
	}
	bad := ws.do(t, http.MethodPost, "/jmap/account/login", formType, form("username", userOne, "password", "wrong"), map[string]string{"Origin": ws.origin})
	if bad.status != http.StatusUnauthorized || !strings.Contains(string(bad.body), "The address or the password is wrong.") || strings.Contains(string(bad.body), "wrong\"") {
		t.Fatalf("%d %s", bad.status, bad.body)
	}
	ok := ws.do(t, http.MethodPost, "/jmap/account/login", formType, good, map[string]string{"Origin": ws.origin})
	if ok.status != http.StatusSeeOther || ok.header.Get("Location") != "/jmap/account" {
		t.Fatalf("%d %v", ok.status, ok.header)
	}
	token := cookieToken(t, ok)
	page := ws.do(t, http.MethodGet, "/jmap/account", "", "", ws.withCookie(token, nil))
	body := string(page.body)
	if page.status != http.StatusOK || !strings.Contains(body, "Signed in as <strong>"+userOne) || !strings.Contains(body, `name="csrf" value="`+csrfToken(token)+`"`) || !strings.Contains(body, "No app passwords yet.") {
		t.Fatalf("%d %s", page.status, body)
	}
	if strings.Contains(body, token[4:]) {
		t.Fatal("the session token is on the page")
	}
}

func TestAccountPageForms(t *testing.T) {
	ws := newWebServer(t, nil)
	token := ws.signIn(t)
	post := func(path string, values ...string) reply {
		return ws.do(t, http.MethodPost, path, formType, form(values...), ws.withCookie(token, map[string]string{"Origin": ws.origin}))
	}
	csrf := csrfToken(token)

	if r := post("/jmap/account/app-passwords", "name", "Laptop"); r.status != http.StatusForbidden {
		t.Fatalf("no csrf: %d", r.status)
	}
	if r := post("/jmap/account/app-passwords", "csrf", csrfToken(token+"x"), "name", "Laptop"); r.status != http.StatusForbidden {
		t.Fatalf("another session's csrf: %d", r.status)
	}
	// the current password is asked for, and its error is shown at that form (#1778)
	for given, want := range map[string]string{"": "Give your current password.", "wrong": "The current password is wrong."} {
		r := post("/jmap/account/app-passwords", "csrf", csrf, "name", "Laptop", "current_password", given)
		_, at, found := strings.Cut(string(r.body), `action="/jmap/account/app-passwords">`)
		if r.status != http.StatusUnprocessableEntity || !found || !strings.Contains(at, `name="current_password"`) || !strings.Contains(at, want) || strings.Count(string(r.body), want) != 1 || len(ws.web.apps) != 0 {
			t.Fatalf("current password %q: %d %s", given, r.status, r.body)
		}
	}
	made := post("/jmap/account/app-passwords", "csrf", csrf, "name", "Laptop <b>", "current_password", passOne)
	if made.status != http.StatusOK || !strings.Contains(string(made.body), "<code>"+appPasswordOne+"</code>") || !strings.Contains(string(made.body), "Laptop &lt;b&gt;") {
		t.Fatalf("%d %s", made.status, made.body)
	}
	page := ws.do(t, http.MethodGet, "/jmap/account", "", "", ws.withCookie(token, nil))
	if strings.Contains(string(page.body), appPasswordOne) || !strings.Contains(string(page.body), "Never") {
		t.Fatal("the app password is shown again, or not listed")
	}
	id := ws.web.apps[0].ID
	if r := post("/jmap/account/app-passwords/revoke", "csrf", csrf, "id", "map_other"); r.status != http.StatusNotFound {
		t.Fatalf("%d", r.status)
	}
	if r := post("/jmap/account/app-passwords/revoke", "csrf", csrf, "id", id); r.status != http.StatusSeeOther || r.header.Get("Location") != "/jmap/account?m=revoked" {
		t.Fatalf("%d %v", r.status, r.header)
	}

	if r := post("/jmap/account/password", "csrf", csrf, "current_password", passOne, "new_password", "mailkern-new-password", "new_password_again", "mailkern-other"); r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "not the same") {
		t.Fatalf("%d", r.status)
	}
	if r := post("/jmap/account/password", "csrf", csrf, "current_password", "wrong", "new_password", "mailkern-new-password", "new_password_again", "mailkern-new-password"); r.status != http.StatusUnprocessableEntity || !strings.Contains(string(r.body), "The current password is wrong.") {
		t.Fatalf("%d", r.status)
	}
	if r := post("/jmap/account/password", "csrf", csrf, "current_password", passOne, "new_password", "mailkern-new-password", "new_password_again", "mailkern-new-password"); r.status != http.StatusSeeOther || r.header.Get("Location") != "/jmap/account?m=password" {
		t.Fatalf("%d %v", r.status, r.header)
	}
	if r := ws.do(t, http.MethodGet, "/jmap/account?m=password", "", "", ws.withCookie(token, nil)); !strings.Contains(string(r.body), "The password is changed.") {
		t.Fatal("no notice")
	}

	out := post("/jmap/account/logout", "csrf", csrf)
	if out.status != http.StatusSeeOther || out.header.Get("Location") != "/jmap/account?m=signed-out" || !strings.Contains(out.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("%d %v", out.status, out.header)
	}
	if r := ws.do(t, http.MethodGet, "/jmap/account", "", "", ws.withCookie(token, nil)); r.status != http.StatusSeeOther {
		t.Fatalf("the ended session's cookie: %d", r.status)
	}
	if r := post("/jmap/account/app-passwords", "csrf", csrf, "name", "Late"); r.status != http.StatusSeeOther {
		t.Fatalf("a form after sign-out: %d", r.status)
	}
}
