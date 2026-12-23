// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The Mailkern apps stay signed in (#1648): the MailkernApp/<platform> marker goes to the sign-in only (#1774), a
// device session's cookie lasts 400 days and is set again at every use, and the webmail lists and signs out sessions.

const iosUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MailkernApp/ios"

const browserUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// deviceMaxAg is a device cookie's Max-Age: 400 days.
const deviceMaxAg = "; Max-Age=34560000"

func (ws *webServer) signInAs(t *testing.T, ua, body string) reply {
	t.Helper()
	r := ws.do(t, http.MethodPost, "/jmap/auth/login", "application/json", body, map[string]string{"Origin": ws.origin, "User-Agent": ua})
	if r.status != http.StatusOK {
		t.Fatalf("sign-in: %d %s", r.status, r.body)
	}
	return r
}

func TestTheAppMarker(t *testing.T) {
	cases := [][2]string{
		{iosUA, "ios"},
		{"MailkernApp/windows", "windows"},
		{"Mozilla/5.0 (MailkernApp/macos) Safe", "macos"},
		{"Mozilla/5.0 MailkernApp/linux-arm64 Electron/33", "linux-arm64"},
		{browserUA, ""},
		{"Mozilla/5.0 NotMailkernApp/ios", ""},
		{"Mozilla/5.0 MailkernApp/iOS", ""},
		{"Mozilla/5.0 MailkernApp/", ""},
		{"Mozilla/5.0 MailkernApp/ios_x", ""},
		{"Mozilla/5.0 MailkernApp/" + strings.Repeat("a", 17), ""},
		{strings.Repeat("x", 1100) + " MailkernApp/ios", ""},
	}
	for _, c := range cases {
		r, _ := http.NewRequest(http.MethodGet, "https://mail.example.com/", nil)
		r.Header.Set("User-Agent", c[0])
		if got := appPlatform(r); got != c[1] {
			t.Fatalf("%q: %q, want %q", c[0], got, c[1])
		}
	}
}

func TestADeviceSessionKeepsItsCookie(t *testing.T) {
	ws := newWebServer(t, nil)
	r := ws.signInAs(t, iosUA, `{"username":"one@example.com","password":"`+passOne+`","deviceName":"Lisa's iPhone"}`)
	if ws.web.signInClient != (WebClient{Platform: "ios", DeviceName: "Lisa's iPhone"}) {
		t.Fatalf("sign-in client %+v", ws.web.signInClient)
	}
	if c := r.header.Get("Set-Cookie"); !strings.Contains(c, deviceMaxAg) {
		t.Fatalf("a device cookie runs 400 days: %q", c)
	}
	if v := r.json(t); v["device"] != true {
		t.Fatalf("the answer says device: %v", v)
	}
	token := cookieToken(t, r)

	// two weeks later, unused: still in, and the cookie is set for 400 days from now again
	ws.advance(15 * 24 * time.Hour)
	s := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", ws.withCookie(token, map[string]string{"User-Agent": iosUA}))
	if s.status != http.StatusOK || !strings.Contains(s.header.Get("Set-Cookie"), deviceMaxAg) {
		t.Fatalf("%d %v %s", s.status, s.header.Values("Set-Cookie"), s.body)
	}
	// the JMAP API with the cookie sets it again too
	if g := ws.do(t, http.MethodGet, "/jmap/session", "", "", ws.withCookie(token, map[string]string{"User-Agent": iosUA})); g.status != http.StatusOK || !strings.Contains(g.header.Get("Set-Cookie"), deviceMaxAg) {
		t.Fatalf("jmap session: %d %v", g.status, g.header.Values("Set-Cookie"))
	}

	// a browser's sign-in is as before: no platform, the 14 days of its session, the cookie not set again on use
	b := ws.signInAs(t, browserUA, `{"username":"one@example.com","password":"`+passOne+`","deviceName":"ignored"}`)
	if ws.web.signInClient != (WebClient{}) || !strings.Contains(b.header.Get("Set-Cookie"), "; Max-Age=1209600") {
		t.Fatalf("browser sign-in: %+v %q", ws.web.signInClient, b.header.Get("Set-Cookie"))
	}
	bt := cookieToken(t, b)
	if g := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", ws.withCookie(bt, map[string]string{"User-Agent": browserUA})); g.status != http.StatusOK || len(g.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("browser use: %d %v", g.status, g.header.Values("Set-Cookie"))
	}
}

// #1774: a browser session's cookie sent with an app's user agent stays a browser session, so a stolen one still ends.
// That the platform is not sent with the check: Check takes the token only, and controlplane's TestWebCheckAndSignOut
// reads what goes over the wire.
func TestABrowserSessionCheckedByAnAppStaysABrowserSession(t *testing.T) {
	ws := newWebServer(t, nil)
	token := ws.signIn(t)
	ws.advance(2 * time.Minute) // past the one-minute cache, so the control plane is asked
	asked := ws.web.checkCount()
	app := ws.withCookie(token, map[string]string{"User-Agent": iosUA})
	s := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", app)
	if s.status != http.StatusOK || s.json(t)["device"] != false || len(s.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("%d %v %s", s.status, s.header.Values("Set-Cookie"), s.body)
	}
	if ws.web.checkCount() != asked+1 {
		t.Fatal("the control plane was not asked")
	}
	if g := ws.do(t, http.MethodGet, "/jmap/session", "", "", app); g.status != http.StatusOK || len(g.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("jmap session: %d %v", g.status, g.header.Values("Set-Cookie"))
	}

	// once it has ended, signing in with the password makes the app a device session
	ws.web.end(token)
	ws.advance(2 * time.Minute)
	if e := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", app); e.status != http.StatusUnauthorized {
		t.Fatalf("an ended session: %d %s", e.status, e.body)
	}
	r := ws.signInAs(t, iosUA, `{"username":"one@example.com","password":"`+passOne+`"}`)
	if r.json(t)["device"] != true || !strings.Contains(r.header.Get("Set-Cookie"), deviceMaxAg) {
		t.Fatalf("the app's sign-in: %v %s", r.header.Values("Set-Cookie"), r.body)
	}
}

func TestTheSignedInDevicesList(t *testing.T) {
	ws := newWebServer(t, nil)
	phone := cookieToken(t, ws.signInAs(t, iosUA, `{"username":"one@example.com","password":"`+passOne+`"}`))
	browser := ws.signIn(t)
	write := func(token string) map[string]string {
		return ws.withCookie(token, map[string]string{"Origin": ws.origin, CSRFHeader: csrfToken(token)})
	}

	l := ws.do(t, http.MethodGet, "/jmap/auth/sessions", "", "", ws.withCookie(browser, nil))
	if l.status != http.StatusOK || l.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", l.status, l.body)
	}
	list, _ := l.json(t)["sessions"].([]any)
	var phoneID string
	current := 0
	for _, e := range list {
		m := e.(map[string]any)
		if m["kind"] == "device" {
			phoneID, _ = m["id"].(string)
		}
		if m["current"] == true {
			current++
		}
	}
	if len(list) != 2 || phoneID == "" || current != 1 || strings.Contains(string(l.body), phone) || strings.Contains(string(l.body), browser) {
		t.Fatalf("list: %s", l.body)
	}

	// signing out needs the CSRF header and the same origin
	if r := ws.do(t, http.MethodDelete, "/jmap/auth/sessions/"+phoneID, "", "", ws.withCookie(browser, nil)); r.status != http.StatusForbidden {
		t.Fatalf("without CSRF: %d", r.status)
	}
	if r := ws.do(t, http.MethodDelete, "/jmap/auth/sessions/"+phoneID, "", "", write(browser)); r.status != http.StatusNoContent || len(r.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("sign the phone out: %d %v %s", r.status, r.header.Values("Set-Cookie"), r.body)
	}
	ws.advance(2 * time.Minute) // the phone's session leaves this server's cache within the minute
	if r := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", ws.withCookie(phone, map[string]string{"User-Agent": iosUA})); r.status != http.StatusUnauthorized {
		t.Fatalf("a signed-out device: %d", r.status)
	}
	if r := ws.do(t, http.MethodDelete, "/jmap/auth/sessions/"+phoneID, "", "", write(browser)); r.status != http.StatusNotFound {
		t.Fatalf("again: %d %s", r.status, r.body)
	}

	// its own session: this page is signed out at once
	var ownID string
	for _, s := range ws.web.sessions {
		if !s.Device {
			ownID = s.ID
		}
	}
	r := ws.do(t, http.MethodDelete, "/jmap/auth/sessions/"+ownID, "", "", write(browser))
	if r.status != http.StatusNoContent || !strings.Contains(r.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("own: %d %v", r.status, r.header.Values("Set-Cookie"))
	}
	if r := ws.do(t, http.MethodGet, "/jmap/auth/session", "", "", ws.withCookie(browser, nil)); r.status != http.StatusUnauthorized {
		t.Fatalf("after its own sign-out: %d", r.status)
	}
}
