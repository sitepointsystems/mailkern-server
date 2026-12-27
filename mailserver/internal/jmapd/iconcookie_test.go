// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// An answer that the browser may store holds no session cookie (#2106): an app's cache would keep a copy of its
// sign-in. Only the domain icons are such an answer to a signed-in request.

// iconPath stores an icon for one@'s tenant and returns its download path.
func (ws *webServer) iconPath(t *testing.T, icon []byte) string {
	t.Helper()
	if err := ws.store.WriteIcon(mbOne.Tenant, "example.com", icon); err != nil {
		t.Fatal(err)
	}
	(&testServer{Server: ws.Server}).iconRefs(t, mbOne.Tenant, false, "example.com")
	return downloadPath(acct(mbOne), "I"+store.IconKey("example.com"), "example.com.png", "image/png")
}

func TestADomainIconHoldsNoSessionCookie(t *testing.T) {
	ws := newWebServer(t, nil)
	icon := testPNG(t)
	path := ws.iconPath(t, icon)
	token := ws.device(t)

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		r := ws.do(t, method, path, "", "", ws.withCookie(token, map[string]string{"User-Agent": iosUA}))
		if r.status != http.StatusOK || method == http.MethodGet && !bytes.Equal(r.body, icon) {
			t.Fatalf("%s: %d %q", method, r.status, r.body)
		}
		if got := r.header.Get("Cache-Control"); got != "private, max-age=86400" {
			t.Errorf("%s: Cache-Control %q", method, got)
		}
		if n := len(r.header.Values("Set-Cookie")); n != 0 {
			t.Errorf("%s: an icon that may be stored came with %d cookies", method, n)
		}
	}

	// the next ordinary request renews the cookie, and so does an icon that is not there: that answer is not stored
	for _, p := range []string{"/jmap/session", downloadPath(acct(mbOne), "I"+store.IconKey("example.org"), "x.png", "image/png")} {
		r := ws.use(t, p, token)
		if r.header.Get("Cache-Control") != "no-store" || !strings.Contains(r.header.Get("Set-Cookie"), token+"; Path=/"+deviceMaxAg) {
			t.Errorf("%s: %d, Cache-Control %q, %d cookies", p, r.status, r.header.Get("Cache-Control"), len(r.header.Values("Set-Cookie")))
		}
	}
}

// Every signed-in route, asked by a device session: an answer without no-store has no Set-Cookie. A new signed-in
// route belongs in this list.
func TestNoStorableAnswerHoldsASessionCookie(t *testing.T) {
	ws := newWebServer(t, nil)
	icon := ws.iconPath(t, testPNG(t))
	const jsonType, formType = "application/json", "application/x-www-form-urlencoded"
	up := ws.change(t, http.MethodPost, "/jmap/upload/"+acct(mbOne)+"/", ws.device(t), "hello")
	if up.status != http.StatusCreated {
		t.Fatalf("upload: %d %s", up.status, up.body)
	}
	blobID, _ := up.json(t)["blobId"].(string)

	for _, c := range []struct {
		method, path, contentType, body string
		renews                          bool // the answer sets the device cookie again
	}{
		{"GET", "/.well-known/jmap", "", "", true},
		{"GET", "/jmap/session", "", "", true},
		{"POST", "/jmap/api", jsonType, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Core/echo",{},"0"]]}`, true},
		{"POST", "/jmap/upload/" + acct(mbOne) + "/", "text/plain", "hello", true},
		{"GET", downloadPath(acct(mbOne), blobID, "x.txt", "text/plain"), "", "", true},
		{"GET", downloadPath(acct(mbOne), "Unone", "x.txt", "text/plain"), "", "", true},
		{"GET", icon, "", "", false},
		{"HEAD", icon, "", "", false},
		{"GET", "/jmap/download/none", "", "", true},
		{"GET", "/jmap/upload/none", "", "", true},
		{"GET", "/jmap/eventsource?types=*&closeafter=no&ping=0", "", "", true},
		{"POST", "/jmap/eventsource", "", "", true},
		{"GET", "/jmap/auth/session", "", "", true},
		{"GET", "/jmap/auth/sessions", "", "", true},
		{"DELETE", "/jmap/auth/sessions/none", "", "", true},
		{"GET", "/jmap/auth/app-passwords", "", "", true},
		{"POST", "/jmap/auth/app-passwords", jsonType, `{}`, true},
		{"DELETE", "/jmap/auth/app-passwords/none", "", "", true},
		{"POST", "/jmap/auth/password", jsonType, `{}`, true},
		{"POST", "/jmap/auth/logout", "", "", false},
		{"POST", "/push/apns/devices", jsonType, `{}`, false}, // off here: 404
		{"POST", "/push/fcm/devices", jsonType, `{}`, false},
		{"GET", "/jmap/account", "", "", false},
		{"GET", "/jmap/account/style.css", "", "", false},
		{"GET", "/jmap/account/favicon.svg", "", "", false},
		{"POST", "/jmap/account/login", formType, url.Values{"username": {userOne}, "password": {passOne}}.Encode(), false},
		{"POST", "/jmap/account/password", formType, "", false},
		{"POST", "/jmap/account/app-passwords", formType, "", false},
		{"POST", "/jmap/account/app-passwords/revoke", formType, "", false},
		{"POST", "/jmap/account/logout", formType, "", false},
	} {
		name := c.method + " " + strings.SplitN(c.path, "?", 2)[0]
		token := ws.device(t)
		// the headers only: the event source's body does not end
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		req, err := http.NewRequestWithContext(ctx, c.method, ws.url+c.path, strings.NewReader(c.body))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		for k, v := range map[string]string{"X-Forwarded-Proto": "https", "User-Agent": iosUA, "Origin": ws.origin,
			"Cookie": SessionCookie + "=" + token, CSRFHeader: csrfToken(token), "Content-Type": c.contentType} {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err := noRedirects.Do(req)
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		cookies, cache := resp.Header.Values("Set-Cookie"), resp.Header.Get("Cache-Control")
		if len(cookies) != 0 && !strings.Contains(cache, "no-store") {
			t.Errorf("%s: %d may be stored (Cache-Control %q) and holds %d cookies", name, resp.StatusCode, cache, len(cookies))
		}
		if c.renews && !strings.Contains(strings.Join(cookies, "\n"), token+"; Path=/"+deviceMaxAg) {
			t.Errorf("%s: %d does not renew the device cookie", name, resp.StatusCode)
		}
	}
}
