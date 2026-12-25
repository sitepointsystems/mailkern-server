// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// A signed-out session is gone at once, also when a request of the same session is checked while the sign-out runs.

// racingWeb calls a hook at the moments a sign-out and a check can cross. A hook is called once.
type racingWeb struct {
	*fakeWeb
	afterCheck    func() // the control plane has answered the check; mk-mail has not seen the answer
	afterSignIn   func() // the same for a sign-in
	beforeSignOut func() // mk-mail asked for the sign-out; the control plane has not done it
	signOutErr    error  // the answer to a sign-out that was done all the same
}

func once(f *func()) {
	if h := *f; h != nil {
		*f = nil
		h()
	}
}

func (w *racingWeb) Check(ctx context.Context, token string) (WebSession, error) {
	s, err := w.fakeWeb.Check(ctx, token)
	once(&w.afterCheck)
	return s, err
}

func (w *racingWeb) SignIn(ctx context.Context, user, pass string, ip netip.Addr, c WebClient) (string, WebSession, error) {
	token, s, err := w.fakeWeb.SignIn(ctx, user, pass, ip, c)
	once(&w.afterSignIn)
	return token, s, err
}

func (w *racingWeb) SignOut(ctx context.Context, token string) error {
	once(&w.beforeSignOut)
	if err := w.fakeWeb.SignOut(ctx, token); err != nil {
		return err
	}
	return w.signOutErr
}

func newRacingServer(t *testing.T) (*webServer, *racingWeb) {
	t.Helper()
	ws := newWebServer(t, nil)
	web := &racingWeb{fakeWeb: ws.web}
	ws.Server.web = web
	return ws, web
}

func (ws *webServer) device(t *testing.T) string {
	t.Helper()
	return cookieToken(t, ws.signInAs(t, iosUA, `{"username":"one@example.com","password":"`+passOne+`"}`))
}

func (ws *webServer) use(t *testing.T, path, token string) reply {
	t.Helper()
	return ws.do(t, http.MethodGet, path, "", "", ws.withCookie(token, map[string]string{"User-Agent": iosUA}))
}

func (ws *webServer) change(t *testing.T, method, path, token, body string) reply {
	t.Helper()
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return ws.do(t, method, path, contentType, body, ws.withCookie(token, map[string]string{"Origin": ws.origin, CSRFHeader: csrfToken(token)}))
}

func (ws *webServer) sessionID(token string) string {
	ws.web.mu.Lock()
	defer ws.web.mu.Unlock()
	return ws.web.sessions[token].ID
}

// mustBeOut: a request that was under way when its session ended is answered as signed out, and so is the next one.
func (ws *webServer) mustBeOut(t *testing.T, token string, during reply) {
	t.Helper()
	if during.status != http.StatusUnauthorized || strings.Contains(during.header.Get("Set-Cookie"), token) {
		t.Errorf("the request during the sign-out: %d %v", during.status, during.header.Values("Set-Cookie"))
	}
	if r := ws.use(t, "/jmap/session", token); r.status != http.StatusUnauthorized {
		t.Errorf("the request after the sign-out: %d", r.status)
	}
}

func TestACheckThatCrossesASignOutDoesNotBringTheSessionBack(t *testing.T) {
	const newPass = `{"currentPassword":"` + passOne + `","newPassword":"mailkern-new-password"}`
	ways := map[string]func(t *testing.T, ws *webServer, token, other string) reply{
		"logout": func(t *testing.T, ws *webServer, token, _ string) reply {
			return ws.change(t, http.MethodPost, "/jmap/auth/logout", token, "")
		},
		"the list, its own session": func(t *testing.T, ws *webServer, token, _ string) reply {
			return ws.change(t, http.MethodDelete, "/jmap/auth/sessions/"+ws.sessionID(token), token, "")
		},
		"the list, from another device": func(t *testing.T, ws *webServer, token, other string) reply {
			return ws.change(t, http.MethodDelete, "/jmap/auth/sessions/"+ws.sessionID(token), other, "")
		},
		"a password change on another device": func(t *testing.T, ws *webServer, _, other string) reply {
			return ws.change(t, http.MethodPost, "/jmap/auth/password", other, newPass)
		},
	}
	for name, end := range ways {
		for _, path := range []string{"/jmap/session", "/jmap/auth/session"} {
			t.Run(name+" "+path, func(t *testing.T) {
				ws, web := newRacingServer(t)
				token, other := ws.device(t), ws.signIn(t)
				ws.advance(webCacheTime) // so the request asks the control plane
				web.afterCheck = func() {
					if r := end(t, ws, token, other); r.status != http.StatusNoContent && r.status != http.StatusOK {
						t.Errorf("the sign-out: %d %s", r.status, r.body)
					}
				}
				ws.mustBeOut(t, token, ws.use(t, path, token))
			})
		}
	}
}

func TestARequestWhileTheSignOutIsUnderWay(t *testing.T) {
	for _, path := range []string{"/jmap/session", "/jmap/auth/session"} {
		t.Run(path, func(t *testing.T) {
			ws, web := newRacingServer(t)
			token := ws.device(t)
			var during reply
			web.beforeSignOut = func() { during = ws.use(t, path, token) }
			if r := ws.change(t, http.MethodPost, "/jmap/auth/logout", token, ""); r.status != http.StatusNoContent {
				t.Fatalf("logout: %d %s", r.status, r.body)
			}
			// the session is still live at the control plane then, but its cookie is not set again
			if during.status != http.StatusOK || len(during.header.Values("Set-Cookie")) != 0 {
				t.Errorf("during the sign-out: %d %v", during.status, during.header.Values("Set-Cookie"))
			}
			if r := ws.use(t, path, token); r.status != http.StatusUnauthorized {
				t.Errorf("after the sign-out: %d", r.status)
			}
		})
	}
}

// The control plane did the sign-out but its answer was lost: the app is told to try again, and nothing is remembered.
func TestASignOutWhoseAnswerIsLost(t *testing.T) {
	ws, web := newRacingServer(t)
	token := ws.device(t)
	web.signOutErr = ErrUnavailable
	web.beforeSignOut = func() { ws.use(t, "/jmap/session", token) }
	if r := ws.change(t, http.MethodPost, "/jmap/auth/logout", token, ""); r.status != http.StatusServiceUnavailable {
		t.Fatalf("logout: %d %s", r.status, r.body)
	}
	if r := ws.use(t, "/jmap/session", token); r.status != http.StatusUnauthorized {
		t.Fatalf("after it: %d", r.status)
	}
}

// A sign-out that was not done leaves the session as it was: remembered again, and its cookie renewed.
func TestASignOutThatFailsKeepsTheSession(t *testing.T) {
	ws := newWebServer(t, nil)
	token := ws.device(t)
	ws.Server.web = &downSignOut{fakeWeb: ws.web}
	if r := ws.change(t, http.MethodPost, "/jmap/auth/logout", token, ""); r.status != http.StatusServiceUnavailable {
		t.Fatalf("logout: %d %s", r.status, r.body)
	}
	asked := ws.web.checkCount()
	for range 2 {
		if r := ws.use(t, "/jmap/session", token); r.status != http.StatusOK || !strings.Contains(r.header.Get("Set-Cookie"), deviceMaxAg) {
			t.Fatalf("still signed in: %d %v", r.status, r.header.Values("Set-Cookie"))
		}
	}
	if n := ws.web.checkCount() - asked; n != 1 {
		t.Fatalf("%d checks for two requests, want 1", n)
	}
}

type downSignOut struct{ *fakeWeb }

func (*downSignOut) SignOut(context.Context, string) error { return ErrUnavailable }

// A device signed out from the list is out at once here, not after the minute.
func TestADeviceSignedOutFromTheListIsOutAtOnce(t *testing.T) {
	ws := newWebServer(t, nil)
	phone, tablet, browser := ws.device(t), ws.device(t), ws.signIn(t)
	if r := ws.change(t, http.MethodDelete, "/jmap/auth/sessions/"+ws.sessionID(phone), browser, ""); r.status != http.StatusNoContent {
		t.Fatalf("%d %s", r.status, r.body)
	}
	asked := ws.web.checkCount()
	for _, token := range []string{tablet, browser} {
		if r := ws.use(t, "/jmap/session", token); r.status != http.StatusOK {
			t.Fatalf("another session: %d", r.status)
		}
	}
	if ws.web.checkCount() != asked {
		t.Fatal("the other sessions were forgotten too")
	}
	if r := ws.use(t, "/jmap/session", phone); r.status != http.StatusUnauthorized {
		t.Fatalf("the phone: %d", r.status)
	}
}

// A sign-in with the old password that crosses a password change is not remembered past it.
func TestASignInThatCrossesAPasswordChange(t *testing.T) {
	ws, web := newRacingServer(t)
	other := ws.signIn(t)
	web.afterSignIn = func() {
		if r := ws.change(t, http.MethodPost, "/jmap/auth/password", other, `{"currentPassword":"`+passOne+`","newPassword":"mailkern-new-password"}`); r.status != http.StatusOK {
			t.Errorf("password: %d %s", r.status, r.body)
		}
	}
	token := ws.device(t)
	if r := ws.use(t, "/jmap/session", token); r.status != http.StatusUnauthorized {
		t.Fatalf("after the change: %d", r.status)
	}
}

// Someone else's sign-out during a check costs a second check, not the session.
func TestAnotherSessionsSignOutDuringACheck(t *testing.T) {
	ws, web := newRacingServer(t)
	token, other := ws.device(t), ws.signIn(t)
	ws.advance(webCacheTime - time.Second)
	ws.use(t, "/jmap/session", other)
	ws.advance(time.Second)
	web.afterCheck = func() {
		ws.change(t, http.MethodPost, "/jmap/auth/logout", other, "")
	}
	for range 2 {
		if r := ws.use(t, "/jmap/session", token); r.status != http.StatusOK || !strings.Contains(r.header.Get("Set-Cookie"), deviceMaxAg) {
			t.Fatalf("%d %v", r.status, r.header.Values("Set-Cookie"))
		}
	}
}

// With a sign-out during every check the request is answered by the last check, and nothing is remembered from it.
func TestSignOutsDuringEveryCheck(t *testing.T) {
	ws, web := newRacingServer(t)
	token := ws.device(t)
	ws.advance(webCacheTime)
	var cross func()
	cross = func() {
		ws.webCache.drop("another session")
		web.afterCheck = cross
	}
	web.afterCheck = cross
	asked := ws.web.checkCount()
	if r := ws.use(t, "/jmap/session", token); r.status != http.StatusOK || len(r.header.Values("Set-Cookie")) != 0 {
		t.Fatalf("%d %v", r.status, r.header.Values("Set-Cookie"))
	}
	if n := ws.web.checkCount() - asked; n != webCheckTries {
		t.Fatalf("%d checks, want %d", n, webCheckTries)
	}
	web.afterCheck = nil
	ws.web.end(token)
	if r := ws.use(t, "/jmap/session", token); r.status != http.StatusUnauthorized {
		t.Fatalf("it was remembered: %d", r.status)
	}
}
