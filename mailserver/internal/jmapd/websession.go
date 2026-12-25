// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Browser sign-in for the web client (work item #687; docs/MAILSERVER.md section 7, "Browser sign-in").
//
// A web page served from the mail host (the same origin as /jmap/) signs the mailbox owner in with the mailbox's
// address and its own password at POST /jmap/auth/login. The control plane checks the password (an app password does
// not count here), makes the session and gives its token; this server puts the token in a cookie and nowhere else:
//
//	__Host-mkjmap=<token>; Path=/; Max-Age=…; Secure; HttpOnly; SameSite=Strict
//
// From then on every JMAP request of that page, the API, upload, download and the event source, is let in by the
// cookie instead of HTTP Basic. HTTP Basic stays as it was for apps and other clients; a request with an
// Authorization header is never read as a cookie request.
//
//   - CSRF. The cookie is SameSite=Strict, so a request another site starts carries no cookie. On top of that, every
//     request that may change something (any method but GET and HEAD) with the cookie needs the header
//     X-Mailkern-CSRF with the session's CSRF token, and an Origin that is the mail host's (or, without Origin,
//     Sec-Fetch-Site: same-origin). The CSRF token is derived from the session token by a one-way function, so the page
//     may read it (from the sign-in's answer or GET /jmap/auth/session) while the session token itself never reaches
//     script. The sign-in itself needs the same Origin check, so another site cannot sign a browser into its mailbox.
//   - Session fixation. The token is made by the control plane at every sign-in, never taken from the client; a
//     cookie sent with a sign-in is replaced.
//   - Brute force. The sign-in counts with the same failure counts as HTTP Basic, per source and per address, waits
//     the same delays and refuses a source over its limit with 429. A wrong current password on the password change
//     or on a new app password (#1778) counts the same.
//   - Logging. Neither a password nor a token is ever logged; a failed sign-in logs only the source address.
//   - A live session is remembered here for at most a minute (under an HMAC of the token), so the control plane is
//     asked about it at most once a minute; a session ended elsewhere (a password changed by an administrator, the
//     mailbox paused) stops working within that minute. Sign-out and a password change through this server act at
//     once on this server.

// The browser-session names and limits.
const (
	SessionCookie  = "__Host-mkjmap"
	CSRFHeader     = "X-Mailkern-CSRF"
	maxWebBody     = 16 << 10
	webCacheTime   = time.Minute
	webCheckTries  = 3
	webCallTimeout = 10 * time.Second
)

// The counts of the browser sign-in (Server.Counters).
const (
	CountWebSignIns       = "web_sign_ins"
	CountWebSignInsFailed = "web_sign_ins_failed"
	CountWebSignOuts      = "web_sign_outs"
	CountWebRequests      = "web_session_requests"
	CountWebNoSession     = "web_session_refused"
	CountWebCSRF          = "web_csrf_refused"
)

// ErrNoSession: the cookie's token names no live session; the page signs in again.
var ErrNoSession = errors.New("jmapd: no live browser session")

// ErrNotFound: what was asked for is not the session mailbox's.
var ErrNotFound = errors.New("jmapd: not found")

// FieldError is a refusal of what the owner filled in: Field ("current_password", "new_password", "name"), Code
// ("wrong", "weak", "limit_reached", …) and a Message for the owner that never quotes what was sent.
type FieldError struct {
	Field   string
	Code    string
	Message string
}

func (e *FieldError) Error() string { return "jmapd: not valid: " + e.Field + " " + e.Code }

// WebSession is a live browser or device session.
type WebSession struct {
	ID string // for logs
	// Device: a Mailkern app's session (#1648), which time never ends. Its cookie is set again for DeviceCookieAge at
	// every use, so the app's side never runs out either.
	Device    bool
	ExpiresAt time.Time
	Idle      time.Duration
	Account   Account
}

// WebClient is the client that signs in (#1648): Platform from a Mailkern app's user agent marker (AppMarker + "/" +
// platform), "" for a browser; DeviceName what the app calls the device.
type WebClient struct {
	Platform   string
	DeviceName string
}

// SessionListed is one of the mailbox's live sessions in its device list (#1648).
type SessionListed struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"` // "device" or "browser"
	Platform   *string   `json:"platform"`
	DeviceName *string   `json:"deviceName"`
	CreatedAt  time.Time `json:"createdAt"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	Current    bool      `json:"current"`
}

// AppMarker is the user agent product a Mailkern app adds to its web view's user agent: MailkernApp/<platform>.
const AppMarker = "MailkernApp"

// DeviceCookieAge is how long a device session's cookie is kept from its last use: the longest a browser keeps one.
const DeviceCookieAge = 400 * 24 * time.Hour

var appMarkerForm = regexp.MustCompile(`(?:^|[\s(;])` + AppMarker + `/([a-z][a-z0-9-]{0,15})(?:$|[\s);])`)

// appPlatform is the platform of the request's MailkernApp/<platform> marker, "" without one. Any client can write the
// marker, so it is read only at the sign-in, where the password proves the person. It is never read together with a
// cookie: a stolen browser session could then be made one that never ends (#1774).
func appPlatform(r *http.Request) string {
	ua := r.Header.Get("User-Agent")
	if len(ua) > 1024 {
		return ""
	}
	if m := appMarkerForm.FindStringSubmatch(ua); m != nil {
		return m[1]
	}
	return ""
}

// AppPassword is one of the session mailbox's app passwords, never the password.
type AppPassword struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// WebSessions is the control plane's side of the browser sign-in, adapted by the daemon. Its errors besides the
// answers are ErrBadLogin, *Refused, ErrNoSession, ErrNotFound, *FieldError; anything else counts as unavailable.
type WebSessions interface {
	SignIn(ctx context.Context, username, password string, remote netip.Addr, client WebClient) (token string, s WebSession, err error)
	// Check is given the token only: a check never changes what kind of session it is (#1774).
	Check(ctx context.Context, token string) (WebSession, error)
	SignOut(ctx context.Context, token string) error
	// Sessions lists the mailbox's live sessions (#1648); EndSession signs one out, ErrNotFound for any other id.
	Sessions(ctx context.Context, token string) ([]SessionListed, error)
	EndSession(ctx context.Context, token, id string) error
	ChangePassword(ctx context.Context, token, current, next string) (ended int, err error)
	AppPasswords(ctx context.Context, token string) ([]AppPassword, error)
	// CreateAppPassword asks the current password again (#1778): a *FieldError on "current_password" has the code
	// "wrong" only when the password really is.
	CreateAppPassword(ctx context.Context, token, current, name string) (AppPassword, string, error)
	RevokeAppPassword(ctx context.Context, token, id string) error
}

// SetWebSessions turns the browser sign-in on. Without it, the /jmap/auth/ and /jmap/account paths answer 404 and a
// cookie is never read.
func (s *Server) SetWebSessions(w WebSessions) {
	s.web = w
	s.webCache = newWebCache(s.cfg.LoginCacheEntries)
}

// csrfToken is the CSRF token of a session token: one way, so knowing it does not give the session.
func csrfToken(token string) string {
	sum := sha256.Sum256([]byte("mailkern jmap csrf v1\x00" + token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// sessionToken is the cookie's token, or "" when there is none in the token's form.
func sessionToken(r *http.Request) string {
	var found string
	for _, c := range r.Cookies() {
		if c.Name != SessionCookie {
			continue
		}
		if found != "" {
			return "" // two of them: neither is trusted
		}
		found = c.Value
	}
	if !validToken(found) {
		return ""
	}
	return found
}

// validToken: "mks_" and 64 lower-case hex digits, as the control plane makes them.
func validToken(t string) bool {
	if len(t) != 68 || !strings.HasPrefix(t, "mks_") {
		return false
	}
	for i := 4; i < len(t); i++ {
		c := t[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// setSessionCookie sets the cookie until the session's end; a device session's runs DeviceCookieAge from now.
func (s *Server) setSessionCookie(w http.ResponseWriter, token string, sess WebSession) {
	expires := sess.ExpiresAt
	if sess.Device {
		expires = s.now().Add(DeviceCookieAge)
	}
	age := int(expires.Sub(s.now()).Seconds())
	if age < 1 {
		age = 1
	}
	w.Header().Add("Set-Cookie", SessionCookie+"="+token+"; Path=/; Max-Age="+strconv.Itoa(age)+"; Secure; HttpOnly; SameSite=Strict")
}

func clearSessionCookie(w http.ResponseWriter) {
	w.Header().Add("Set-Cookie", SessionCookie+"=; Path=/; Max-Age=0; Secure; HttpOnly; SameSite=Strict")
}

// sameOrigin: the request comes from a page of the mail host itself. With an Origin header it must be the host's
// origin; without one, the browser's Sec-Fetch-Site must say same-origin. Neither: not a page of ours.
func (s *Server) sameOrigin(r *http.Request) bool {
	base, ok := s.baseURL(r)
	if !ok {
		return false
	}
	if o := r.Header.Values("Origin"); len(o) > 0 {
		return len(o) == 1 && strings.EqualFold(o[0], base)
	}
	return r.Header.Get("Sec-Fetch-Site") == "same-origin"
}

func safeMethod(m string) bool { return m == http.MethodGet || m == http.MethodHead }

// cookieAuthed lets a request in by its session cookie. A request that may change something needs the CSRF header
// and the same origin as well.
func (s *Server) cookieAuthed(w http.ResponseWriter, r *http.Request, token string, next func(http.ResponseWriter, *http.Request, Account)) {
	sess, ok := s.liveSession(w, r, token, false)
	if !ok {
		return
	}
	if !safeMethod(r.Method) && !s.csrfOK(r, token, r.Header.Get(CSRFHeader)) {
		s.counts.add(CountWebCSRF)
		s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "Send the session's CSRF token in X-Mailkern-CSRF, from a page of this host."})
		return
	}
	s.counts.add(CountWebRequests)
	s.renewDeviceCookie(w, token, sess)
	next(w, r, sess.Account)
}

// renewDeviceCookie sets a device session's cookie again for DeviceCookieAge, so an app in use never loses it. A
// session that is being signed out is not in the cache, and its cookie is left alone.
func (s *Server) renewDeviceCookie(w http.ResponseWriter, token string, sess WebSession) {
	if sess.Device && s.webCache.has(token) {
		s.setSessionCookie(w, token, sess)
	}
}

func (s *Server) csrfOK(r *http.Request, token, given string) bool {
	want := csrfToken(token)
	return s.sameOrigin(r) && len(given) == len(want) && subtle.ConstantTimeCompare([]byte(given), []byte(want)) == 1
}

// liveSession is the cookie's session, from the cache when it was live a moment ago. It answers the request itself
// when there is none; html picks the answer's form (a redirect to the sign-in page, or JSON). A check that a sign-out
// crossed may be out of date, so it is made again, at most webCheckTries times; the last answer is then used for this
// request only.
func (s *Server) liveSession(w http.ResponseWriter, r *http.Request, token string, html bool) (WebSession, bool) {
	now := s.now()
	if sess, ok := s.webCache.get(token, now); ok {
		return sess, true
	}
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	var sess WebSession
	var err error
	for range webCheckTries {
		since := s.webCache.endings()
		if sess, err = s.web.Check(ctx, token); err != nil || s.webCache.put(token, sess, since, s.now()) {
			break
		}
	}
	cancel()
	var refused *Refused
	switch {
	case err == nil:
		return sess, true
	case errors.Is(err, ErrNoSession):
		s.counts.add(CountWebNoSession)
		clearSessionCookie(w)
		if html {
			s.redirect(w, r, "/jmap/account?m=signed-out")
		} else {
			s.writeJSON(w, http.StatusUnauthorized, map[string]any{"type": "about:blank", "status": 401, "detail": "Sign in again."})
		}
	case errors.As(err, &refused):
		s.log.Info("jmap web session refused", "reason", refused.Reason, "remote_ip", addrString(clientAddr(r)))
		if html {
			s.accountPage(w, r, http.StatusForbidden, accountView{Error: "This mailbox may not sign in now.", Unavailable: true})
		} else {
			s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "This mailbox may not log in now."})
		}
	default:
		s.log.Warn("jmap web session could not be checked", "error", err.Error())
		w.Header().Set("Retry-After", "30")
		if html {
			s.accountPage(w, r, http.StatusServiceUnavailable, accountView{Error: "Sign-in cannot be checked now. Try again in a minute.", Unavailable: true})
		} else {
			s.writeJSON(w, http.StatusServiceUnavailable, map[string]any{"type": "about:blank", "status": 503, "detail": "Sessions cannot be checked now; try again later."})
		}
	}
	return WebSession{}, false
}

// webSignIn checks the address and password with the same counts and waits as HTTP Basic, and signs in. It answers
// the request itself when the sign-in fails; the caller answers a success. A Mailkern app's sign-in (its user agent
// marker) makes a device session, named deviceName when the app gave one.
func (s *Server) webSignIn(w http.ResponseWriter, r *http.Request, user, pass, deviceName string, html bool) (string, WebSession, bool) {
	now := s.now()
	remote := clientAddr(r)
	key, hasKey := sourceKey(remote)
	fail := func(status int, detail string) {
		if html {
			s.accountPage(w, r, status, accountView{Error: detail, Address: user})
		} else {
			s.writeJSON(w, status, map[string]any{"type": "about:blank", "status": status, "detail": detail})
		}
	}
	if hasKey && s.sources.over(key, now) {
		s.counts.add(CountLoginsBlocked)
		s.sleep(r.Context(), s.cfg.AuthFailureDelay)
		w.Header().Set("Retry-After", strconv.Itoa(int(s.cfg.AuthFailureWindow.Seconds())))
		fail(http.StatusTooManyRequests, "Too many failed sign-ins from your address. Try again later.")
		return "", WebSession{}, false
	}
	name := s.names.sum(strings.ToLower(user))
	if s.accounts.over(name, now) {
		s.counts.add(CountLoginsSlowed)
		s.sleep(r.Context(), s.cfg.AccountFailureDelay)
	}
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	client := WebClient{Platform: appPlatform(r)}
	if client.Platform != "" {
		client.DeviceName = deviceName
	}
	since := s.webCache.endings()
	token, sess, err := s.web.SignIn(ctx, user, pass, remote, client)
	cancel()
	attrs := []any{"remote_ip", addrString(remote)}
	var refused *Refused
	switch {
	case err == nil && validToken(token):
		s.counts.add(CountWebSignIns)
		s.log.Info("jmap web sign-in", append(attrs, "account", sess.Account.Address, "tenant", sess.Account.Tenant, "session", sess.ID, "device", sess.Device)...)
		s.webCache.put(token, sess, since, s.now())
		return token, sess, true
	case errors.Is(err, ErrBadLogin):
		s.counts.add(CountWebSignInsFailed)
		s.log.Info("jmap web sign-in failed", attrs...)
		s.failed(r, key, hasKey, name)
		fail(http.StatusUnauthorized, "The address or the password is wrong.")
	case errors.As(err, &refused):
		s.counts.add(CountLoginRefused)
		s.log.Info("jmap web sign-in refused", append(attrs, "reason", refused.Reason)...)
		fail(http.StatusForbidden, "This mailbox may not sign in now.")
	default:
		s.counts.add(CountLoginUnavailable)
		if err == nil {
			err = errors.New("the control plane gave no token")
		}
		s.log.Warn("jmap web sign-in could not be checked", append(attrs, "error", err.Error())...)
		w.Header().Set("Retry-After", "30")
		fail(http.StatusServiceUnavailable, "Sign-in cannot be checked now. Try again in a minute.")
	}
	return "", WebSession{}, false
}

// failed counts a failed login for the source and the name and waits the failure delay.
func (s *Server) failed(r *http.Request, key netip.Prefix, hasKey bool, name [sha256.Size]byte) {
	if hasKey {
		s.sources.fail(key, s.now())
	}
	s.accounts.fail(name, s.now())
	s.sleep(r.Context(), s.cfg.AuthFailureDelay)
}

// webJSON reads a JSON body of at most 16 KiB into v, unknown fields refused. It answers the request itself when the
// body is not that.
func (s *Server) webJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		s.writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"type": "about:blank", "status": 415, "detail": "Send the body as application/json."})
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxWebBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"type": "about:blank", "status": 400, "detail": "The body is not the JSON this call takes."})
		return false
	}
	return true
}

type webSessionAnswer struct {
	Username    string    `json:"username"`
	CSRFToken   string    `json:"csrfToken"`
	ExpiresAt   time.Time `json:"expiresAt"`
	IdleSeconds int       `json:"idleSeconds"`
	SessionURL  string    `json:"sessionUrl"`
	// Device: a Mailkern app's session (#1648), which time never ends; a 401 then means the device was signed out.
	Device bool `json:"device"`
}

func (s *Server) sessionAnswer(r *http.Request, token string, sess WebSession) webSessionAnswer {
	base, _ := s.baseURL(r)
	a := webSessionAnswer{Username: sess.Account.Address, CSRFToken: csrfToken(token), ExpiresAt: sess.ExpiresAt.UTC(),
		IdleSeconds: int(sess.Idle.Seconds()), SessionURL: base + "/jmap/session", Device: sess.Device}
	if sess.Device {
		a.ExpiresAt = s.now().Add(DeviceCookieAge).UTC()
	}
	return a
}

// webAuthed is a JSON call of a signed-in page: the cookie's live session, and for anything but GET the CSRF header
// and the same origin.
func (s *Server) webAuthed(next func(http.ResponseWriter, *http.Request, string, WebSession)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.secure(r) {
			s.counts.add(CountInsecure)
			s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "This is served over https only."})
			return
		}
		token := sessionToken(r)
		if token == "" {
			s.counts.add(CountWebNoSession)
			s.writeJSON(w, http.StatusUnauthorized, map[string]any{"type": "about:blank", "status": 401, "detail": "Sign in."})
			return
		}
		if !safeMethod(r.Method) && !s.csrfOK(r, token, r.Header.Get(CSRFHeader)) {
			s.counts.add(CountWebCSRF)
			s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "Send the session's CSRF token in X-Mailkern-CSRF, from a page of this host."})
			return
		}
		sess, ok := s.liveSession(w, r, token, false)
		if ok {
			s.renewDeviceCookie(w, token, sess)
			next(w, r, token, sess)
		}
	})
}

// authSessions: GET /jmap/auth/sessions, the webmail's "Signed-in devices" (#1648): the mailbox's live sessions,
// devices first, each by last use, then browsers; this one is current.
func (s *Server) authSessions(w http.ResponseWriter, r *http.Request, token string, _ WebSession) {
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	defer cancel()
	list, err := s.web.Sessions(ctx, token)
	if err != nil {
		s.webCallError(w, err)
		return
	}
	if list == nil {
		list = []SessionListed{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

// authEndSession: DELETE /jmap/auth/sessions/{id}, "Sign out" next to a session in the list. Its own session signs
// this page out, as POST /jmap/auth/logout does. This server forgets the session at once, also when the answer is an
// error: the control plane may have ended it all the same.
func (s *Server) authEndSession(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	id := r.PathValue("id")
	forget := func() { s.webCache.dropSession(sess.Account.Mailbox, id) }
	if id == sess.ID {
		forget = s.webCache.signingOut(token)
	}
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	err := s.web.EndSession(ctx, token, id)
	cancel()
	forget()
	if err != nil {
		s.webCallError(w, err)
		return
	}
	s.counts.add(CountWebSignOuts)
	if id == sess.ID {
		clearSessionCookie(w)
	}
	s.log.Info("jmap web session signed out from the list", "account", sess.Account.Address, "tenant", sess.Account.Tenant, "session", id, "own", id == sess.ID)
	w.WriteHeader(http.StatusNoContent)
}

// authLogin: POST /jmap/auth/login {"username", "password"}.
func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.secure(r) {
		s.counts.add(CountInsecure)
		s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "This is served over https only."})
		return
	}
	if !s.sameOrigin(r) {
		s.counts.add(CountWebCSRF)
		s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "Sign in from a page of this host."})
		return
	}
	var in struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		DeviceName string `json:"deviceName"` // #1648: what a Mailkern app calls the device; optional
	}
	if !s.webJSON(w, r, &in) {
		return
	}
	if !validLogin(in.Username, in.Password) {
		s.counts.add(CountWebSignInsFailed)
		s.writeJSON(w, http.StatusUnauthorized, map[string]any{"type": "about:blank", "status": 401, "detail": "The address or the password is wrong."})
		return
	}
	token, sess, ok := s.webSignIn(w, r, in.Username, in.Password, in.DeviceName, false)
	if !ok {
		return
	}
	s.setSessionCookie(w, token, sess)
	s.writeJSON(w, http.StatusOK, s.sessionAnswer(r, token, sess))
}

// validLogin: a user name and password within the limits HTTP Basic has.
func validLogin(user, pass string) bool {
	if user == "" || pass == "" || len(user) > maxUsername || len(pass) > maxPassword || !utf8.ValidString(user) || !utf8.ValidString(pass) {
		return false
	}
	for _, c := range user {
		if c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

// authSession: GET /jmap/auth/session, what a page needs after a reload: who is signed in and the CSRF token.
func (s *Server) authSession(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	s.writeJSON(w, http.StatusOK, s.sessionAnswer(r, token, sess))
}

// authLogout: POST /jmap/auth/logout.
func (s *Server) authLogout(w http.ResponseWriter, r *http.Request, token string, _ WebSession) {
	if err := s.signOut(r, token); err != nil {
		w.Header().Set("Retry-After", "30")
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]any{"type": "about:blank", "status": 503, "detail": "Signing out cannot be done now; try again later."})
		return
	}
	clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// signOut ends the session at the control plane and forgets it here, also when the answer is an error: the control plane
// may have ended it all the same.
func (s *Server) signOut(r *http.Request, token string) error {
	forget := s.webCache.signingOut(token)
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	defer cancel()
	err := s.web.SignOut(ctx, token)
	forget()
	if err != nil && !errors.Is(err, ErrNoSession) {
		s.log.Warn("jmap web sign-out could not be done", "error", err.Error())
		return err
	}
	s.counts.add(CountWebSignOuts)
	return nil
}

// authPassword: POST /jmap/auth/password {"currentPassword", "newPassword"}.
func (s *Server) authPassword(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	var in struct {
		Current string `json:"currentPassword"`
		New     string `json:"newPassword"`
	}
	if !s.webJSON(w, r, &in) {
		return
	}
	ended, err := s.changePassword(r, token, sess, in.Current, in.New)
	if err != nil {
		s.webCallError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"otherSessionsEnded": ended})
}

// changePassword asks the control plane, counting a wrong current password as a failed login of the address, and
// forgets this server's cached sessions of the mailbox but this one.
func (s *Server) changePassword(r *http.Request, token string, sess WebSession, current, next string) (int, error) {
	remote := clientAddr(r)
	key, hasKey := sourceKey(remote)
	name := s.names.sum(strings.ToLower(sess.Account.Address))
	if err := s.tooManyWrong(r, key, hasKey, name); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	ended, err := s.web.ChangePassword(ctx, token, current, next)
	cancel()
	var fe *FieldError
	if errors.As(err, &fe) && fe.Field == "current_password" {
		s.counts.add(CountWebSignInsFailed)
		s.log.Info("jmap web password change: wrong current password", "remote_ip", addrString(remote), "account", sess.Account.Address)
		s.failed(r, key, hasKey, name)
	}
	if err == nil {
		s.log.Info("jmap web password changed", "account", sess.Account.Address, "tenant", sess.Account.Tenant, "other_sessions_ended", ended)
		s.webCache.dropMailbox(sess.Account.Mailbox, token)
	}
	return ended, err
}

// tooManyWrong refuses a call that asks for the current password while the source or the address is over its limit of
// failed logins, before the password is looked at.
func (s *Server) tooManyWrong(r *http.Request, key netip.Prefix, hasKey bool, name [sha256.Size]byte) error {
	if (hasKey && s.sources.over(key, s.now())) || s.accounts.over(name, s.now()) {
		s.counts.add(CountLoginsBlocked)
		s.sleep(r.Context(), s.cfg.AuthFailureDelay)
		return &FieldError{Field: "current_password", Code: "too_many", Message: "Too many wrong passwords. Try again later."}
	}
	return nil
}

// createAppPassword asks the control plane, with the current password (#1778). A wrong one counts as a failed login of
// the address, as on a password change. None given, or a control plane of another version that refuses the field, does
// not count: neither is a try at the password.
func (s *Server) createAppPassword(r *http.Request, token string, sess WebSession, current, label string) (AppPassword, string, error) {
	if current == "" {
		return AppPassword{}, "", &FieldError{Field: "current_password", Code: "required", Message: "Give your current password."}
	}
	remote := clientAddr(r)
	key, hasKey := sourceKey(remote)
	name := s.names.sum(strings.ToLower(sess.Account.Address))
	if err := s.tooManyWrong(r, key, hasKey, name); err != nil {
		return AppPassword{}, "", err
	}
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	made, password, err := s.web.CreateAppPassword(ctx, token, current, label)
	cancel()
	var fe *FieldError
	if errors.As(err, &fe) && fe.Field == "current_password" && fe.Code == "wrong" {
		s.counts.add(CountWebSignInsFailed)
		s.log.Info("jmap web app password: wrong current password", "remote_ip", addrString(remote), "account", sess.Account.Address)
		s.failed(r, key, hasKey, name)
	}
	if err == nil {
		s.log.Info("jmap web app password made", "account", sess.Account.Address, "app_password", made.ID)
	}
	return made, password, err
}

// authAppPasswords: GET /jmap/auth/app-passwords.
func (s *Server) authAppPasswords(w http.ResponseWriter, r *http.Request, token string, _ WebSession) {
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	list, err := s.web.AppPasswords(ctx, token)
	cancel()
	if err != nil {
		s.webCallError(w, err)
		return
	}
	if list == nil {
		list = []AppPassword{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"appPasswords": list})
}

// authCreateAppPassword: POST /jmap/auth/app-passwords {"currentPassword", "name"}. The new password is in this
// answer only.
func (s *Server) authCreateAppPassword(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	var in struct {
		Current string `json:"currentPassword"`
		Name    string `json:"name"`
	}
	if !s.webJSON(w, r, &in) {
		return
	}
	made, password, err := s.createAppPassword(r, token, sess, in.Current, in.Name)
	if err != nil {
		s.webCallError(w, err)
		return
	}
	s.writeJSON(w, http.StatusCreated, map[string]any{"appPassword": made, "password": password})
}

// authRevokeAppPassword: DELETE /jmap/auth/app-passwords/{id}.
func (s *Server) authRevokeAppPassword(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	id := r.PathValue("id")
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	err := s.web.RevokeAppPassword(ctx, token, id)
	cancel()
	if err != nil {
		s.webCallError(w, err)
		return
	}
	s.log.Info("jmap web app password revoked", "account", sess.Account.Address, "app_password", id)
	w.WriteHeader(http.StatusNoContent)
}

// webCallError answers a refused or failed session call.
func (s *Server) webCallError(w http.ResponseWriter, err error) {
	var fe *FieldError
	var refused *Refused
	switch {
	case errors.As(err, &fe):
		status := http.StatusUnprocessableEntity
		if fe.Code == "limit_reached" || fe.Code == "changed" {
			status = http.StatusConflict
		} else if fe.Code == "too_many" {
			status = http.StatusTooManyRequests
		}
		s.writeJSON(w, status, map[string]any{"type": "about:blank", "status": status, "detail": fe.Message, "field": fe.Field, "code": fe.Code})
	case errors.Is(err, ErrNoSession):
		clearSessionCookie(w)
		s.writeJSON(w, http.StatusUnauthorized, map[string]any{"type": "about:blank", "status": 401, "detail": "Sign in again."})
	case errors.Is(err, ErrNotFound):
		s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404, "detail": "No such app password or session."})
	case errors.As(err, &refused):
		s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "This mailbox may not log in now."})
	default:
		s.log.Warn("jmap web session call failed", "error", err.Error())
		w.Header().Set("Retry-After", "30")
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]any{"type": "about:blank", "status": 503, "detail": "This cannot be done now; try again later."})
	}
}

// webCache remembers live sessions for webCacheTime, never past their end, under an HMAC of the token.
//
// A check can cross a sign-out: it reads the session as live, the session is ended and forgotten, and only then does the
// check's answer arrive. ended counts the times sessions were forgotten, so put can tell and refuse that answer.
type webCache struct {
	mu    sync.Mutex
	max   int
	m     map[[sha256.Size]byte]cachedSession
	hkey  hmacKey
	ended uint64
	out   map[[sha256.Size]byte]int // sign-outs under way at the control plane, per session
}

type cachedSession struct {
	sess WebSession
	at   time.Time
}

func newWebCache(max int) *webCache {
	if max < 1 {
		max = 1
	}
	return &webCache{max: max, m: map[[sha256.Size]byte]cachedSession{}, hkey: newHMACKey(), out: map[[sha256.Size]byte]int{}}
}

func (c *webCache) get(token string, now time.Time) (WebSession, bool) {
	k := c.hkey.sum(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || now.Sub(e.at) >= webCacheTime || !now.Before(e.sess.ExpiresAt) {
		delete(c.m, k)
		return WebSession{}, false
	}
	return e.sess, true
}

// has: the session is remembered now.
func (c *webCache) has(token string) bool {
	k := c.hkey.sum(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.m[k]
	return ok
}

// endings is read before the control plane is asked about a session, and given to put with the answer.
func (c *webCache) endings() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
}

// put remembers a session the control plane called live. It answers false when a session, this one or another, was ended
// since the control plane was asked: the answer may be out of date and is not kept. A session whose sign-out is under
// way is not kept either.
func (c *webCache) put(token string, sess WebSession, since uint64, now time.Time) bool {
	k := c.hkey.sum(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended != since {
		return false
	}
	if c.out[k] > 0 {
		return true
	}
	if len(c.m) >= c.max {
		for key, e := range c.m {
			if now.Sub(e.at) >= webCacheTime {
				delete(c.m, key)
			}
		}
		for key := range c.m {
			if len(c.m) < c.max {
				break
			}
			delete(c.m, key)
		}
	}
	c.m[k] = cachedSession{sess: sess, at: now}
	return true
}

// signingOut forgets the session and keeps it out of the cache until the returned function is called, once, when the
// control plane has answered the sign-out.
func (c *webCache) signingOut(token string) func() {
	k := c.hkey.sum(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, k)
	c.out[k]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.out[k]--; c.out[k] == 0 {
			delete(c.out, k)
		}
		c.ended++
	}
}

func (c *webCache) drop(token string) {
	k := c.hkey.sum(token)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, k)
	c.ended++
}

// dropSession forgets the mailbox's session with this id, whose token is not known here.
func (c *webCache) dropSession(mb store.Mailbox, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if e.sess.ID == id && e.sess.Account.Mailbox == mb {
			delete(c.m, k)
		}
	}
	c.ended++
}

// dropMailbox forgets every cached session of the mailbox but the one of keep.
func (c *webCache) dropMailbox(mb store.Mailbox, keep string) {
	kk := c.hkey.sum(keep)
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if k != kk && e.sess.Account.Mailbox == mb {
			delete(c.m, k)
		}
	}
	c.ended++
}
