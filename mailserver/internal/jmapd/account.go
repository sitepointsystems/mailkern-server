// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"html/template"
	"mime"
	"net/http"
	"strconv"
	"time"
)

// The account page for mailbox owners (work item #687): /jmap/account on the mail host, so it shares the session
// cookie with the web client. Plain HTML forms, no script: sign in, sign out, change the password, and list, make and
// revoke app passwords. Every form post needs the same origin, and every form of a signed-in page carries the
// session's CSRF token. The page is never cached and may not be framed; its content security policy allows only its
// own stylesheet and forms that post to itself.

// accountFavicon is favicon.svg, the owner's final icon tile as it is (a copy of src/Ui/favicon.svg).
//
//go:embed favicon.svg
var accountFavicon []byte

const accountCSP ="default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

type accountView struct {
	SignedIn     bool
	Address      string
	CSRF         string
	AppPasswords []AppPassword
	NewName      string
	NewPassword  string
	Notice       string
	Error        string
	FieldError   string // at the password form
	CreateError  string // at the form that makes an app password
	Unavailable  bool
}

// The notices a redirect names by code, so nothing from the address bar is ever shown.
var accountNotices = map[string]string{
	"signed-out": "You are signed out.",
	"password":   "The password is changed. Every other browser session of this mailbox is signed out; app passwords keep working.",
	"revoked":    "The app password is revoked. A program that uses it is signed out within five minutes.",
}

var accountTemplate = template.Must(template.New("account").Funcs(template.FuncMap{
	"when": func(t time.Time) string { return t.UTC().Format("2 Jan 2006 15:04 UTC") },
}).Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>Mailbox account</title>
<link rel="icon" type="image/svg+xml" href="/jmap/account/favicon.svg">
<link rel="stylesheet" href="/jmap/account/style.css">
</head>
<body>
<main>
<h1>Mailbox account</h1>
{{if .Notice}}<p class="notice" role="status">{{.Notice}}</p>{{end}}
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
{{if .SignedIn}}
<section>
<p>Signed in as <strong>{{.Address}}</strong>.</p>
<form method="post" action="/jmap/account/logout">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<button type="submit">Sign out</button>
</form>
</section>
{{if .NewPassword}}
<section class="secret" aria-labelledby="new-h">
<h2 id="new-h">App password for {{.NewName}}</h2>
<p>Copy it into the program now. It is shown this once; Mailkern keeps only a hash.</p>
<p><code>{{.NewPassword}}</code></p>
</section>
{{end}}
<section aria-labelledby="pw-h">
<h2 id="pw-h">Change the password</h2>
<form method="post" action="/jmap/account/password">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<label>Current password <input type="password" name="current_password" autocomplete="current-password" required maxlength="1024"></label>
<label>New password <input type="password" name="new_password" autocomplete="new-password" required minlength="12" maxlength="1024"></label>
<label>New password again <input type="password" name="new_password_again" autocomplete="new-password" required minlength="12" maxlength="1024"></label>
{{if .FieldError}}<p class="error">{{.FieldError}}</p>{{end}}
<button type="submit">Change the password</button>
</form>
<p class="muted">Every other browser session of this mailbox is signed out. App passwords keep working.</p>
</section>
<section aria-labelledby="app-h">
<h2 id="app-h">App passwords</h2>
<p class="muted">An app password lets one program or device read and send mail (IMAP, SMTP, JMAP, CalDAV) without your own password. It cannot sign in here.</p>
{{if .AppPasswords}}
<table>
<thead><tr><th scope="col">Name</th><th scope="col">Made</th><th scope="col">Last used</th><th scope="col"><span class="sr">Action</span></th></tr></thead>
<tbody>
{{range .AppPasswords}}
<tr>
<td>{{.Name}}</td>
<td>{{when .CreatedAt}}</td>
<td>{{if .LastUsedAt}}{{when .LastUsedAt}}{{else}}Never{{end}}</td>
<td><form method="post" action="/jmap/account/app-passwords/revoke">
<input type="hidden" name="csrf" value="{{$.CSRF}}">
<input type="hidden" name="id" value="{{.ID}}">
<button type="submit">Revoke</button>
</form></td>
</tr>
{{end}}
</tbody>
</table>
{{else}}
<p>No app passwords yet.</p>
{{end}}
<form method="post" action="/jmap/account/app-passwords">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<label>Name of the program or device <input type="text" name="name" required maxlength="100"></label>
<label>Current password <input type="password" name="current_password" autocomplete="current-password" required maxlength="1024"></label>
{{if .CreateError}}<p class="error" role="alert">{{.CreateError}}</p>{{end}}
<button type="submit">Make an app password</button>
</form>
</section>
{{else if not .Unavailable}}
<section aria-labelledby="in-h">
<h2 id="in-h">Sign in</h2>
<form method="post" action="/jmap/account/login">
<label>Mailbox address <input type="email" name="username" autocomplete="username" required maxlength="254" value="{{.Address}}"></label>
<label>Password <input type="password" name="password" autocomplete="current-password" required maxlength="1024"></label>
<button type="submit">Sign in</button>
</form>
<p class="muted">Use the mailbox's own password. An app password does not sign in here.</p>
</section>
{{end}}
</main>
</body>
</html>
`))

const accountCSS = `*{box-sizing:border-box}
body{margin:0;font:16px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif;color:#111827;background:#f9fafb}
main{max-width:44rem;margin:0 auto;padding:2rem 1rem}
h1{font-size:1.5rem;margin:0 0 1.5rem}
h2{font-size:1.125rem;margin:0 0 .75rem}
section{background:#fff;border:1px solid #e5e7eb;border-radius:.5rem;padding:1.25rem;margin:0 0 1rem}
label{display:block;margin:0 0 .75rem;font-weight:500}
input[type=text],input[type=email],input[type=password]{display:block;width:100%;margin-top:.25rem;padding:.5rem .625rem;border:1px solid #d1d5db;border-radius:.375rem;font:inherit}
button{padding:.5rem .875rem;border:1px solid #1d4ed8;border-radius:.375rem;background:#1d4ed8;color:#fff;font:inherit;cursor:pointer}
td button{background:#fff;color:#b91c1c;border-color:#fca5a5;padding:.25rem .625rem}
table{width:100%;border-collapse:collapse;margin:0 0 1rem}
th,td{text-align:left;padding:.5rem;border-bottom:1px solid #e5e7eb;vertical-align:middle}
code{font-size:1.125rem;background:#f3f4f6;padding:.25rem .5rem;border-radius:.25rem;user-select:all}
.notice{background:#ecfdf5;border:1px solid #a7f3d0;padding:.75rem;border-radius:.375rem}
.error{color:#991b1b;background:#fef2f2;border:1px solid #fecaca;padding:.75rem;border-radius:.375rem}
.secret{border-color:#f59e0b}
.muted{color:#6b7280;font-size:.875rem}
.sr{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)}
@media (prefers-color-scheme:dark){body{background:#111827;color:#f9fafb}section{background:#1f2937;border-color:#374151}input[type=text],input[type=email],input[type=password]{background:#111827;color:#f9fafb;border-color:#4b5563}code{background:#374151}.muted{color:#9ca3af}th,td{border-color:#374151}}
`

func (s *Server) accountRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /jmap/account", s.accountGet)
	mux.HandleFunc("GET /jmap/account/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write([]byte(accountCSS))
	})
	// The Mailkern icon tile (#1440), the same bytes as the app's /favicon.svg, on the mail host for this page.
	mux.HandleFunc("GET /jmap/account/favicon.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=31536000")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		_, _ = w.Write(accountFavicon)
	})
	mux.HandleFunc("POST /jmap/account/login", s.accountLogin)
	mux.HandleFunc("POST /jmap/account/logout", s.accountForm(s.accountLogout))
	mux.HandleFunc("POST /jmap/account/password", s.accountForm(s.accountPassword))
	mux.HandleFunc("POST /jmap/account/app-passwords", s.accountForm(s.accountCreate))
	mux.HandleFunc("POST /jmap/account/app-passwords/revoke", s.accountForm(s.accountRevoke))
}

// accountPage writes the page with its headers.
func (s *Server) accountPage(w http.ResponseWriter, _ *http.Request, status int, v accountView) {
	var buf bytes.Buffer
	if err := accountTemplate.Execute(&buf, v); err != nil {
		s.log.Warn("jmap account page could not be made", "error", err.Error())
		status = http.StatusInternalServerError
		buf.Reset()
		buf.WriteString("The page could not be made.\n")
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", accountCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) redirect(w http.ResponseWriter, _ *http.Request, to string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// accountGet shows the signed-in page, or the sign-in form.
func (s *Server) accountGet(w http.ResponseWriter, r *http.Request) {
	if !s.secure(r) {
		s.counts.add(CountInsecure)
		s.accountPage(w, r, http.StatusForbidden, accountView{Error: "This page is served over https only.", Unavailable: true})
		return
	}
	notice := accountNotices[r.URL.Query().Get("m")]
	token := sessionToken(r)
	if token == "" {
		s.accountPage(w, r, http.StatusOK, accountView{Notice: notice})
		return
	}
	sess, ok := s.liveSession(w, r, token, true)
	if !ok {
		return
	}
	s.signedInPage(w, r, http.StatusOK, token, sess, accountView{Notice: notice})
}

// signedInPage fills in the session's part of the page: the address, the CSRF token and the app passwords.
func (s *Server) signedInPage(w http.ResponseWriter, r *http.Request, status int, token string, sess WebSession, v accountView) {
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	list, err := s.web.AppPasswords(ctx, token)
	cancel()
	if err != nil {
		if errors.Is(err, ErrNoSession) {
			s.webCache.drop(token)
			clearSessionCookie(w)
			s.redirect(w, r, "/jmap/account?m=signed-out")
			return
		}
		s.log.Warn("jmap account page: app passwords could not be read", "error", err.Error())
		v.Error = "The app passwords cannot be read now. Try again in a minute."
	}
	v.SignedIn, v.Address, v.CSRF, v.AppPasswords = true, sess.Account.Address, csrfToken(token), list
	s.accountPage(w, r, status, v)
}

// readForm reads a form post of at most 16 KiB. It answers the request itself when the post is not one.
func (s *Server) readForm(w http.ResponseWriter, r *http.Request) bool {
	if !s.secure(r) {
		s.counts.add(CountInsecure)
		s.accountPage(w, r, http.StatusForbidden, accountView{Error: "This page is served over https only.", Unavailable: true})
		return false
	}
	if !s.sameOrigin(r) {
		s.counts.add(CountWebCSRF)
		s.accountPage(w, r, http.StatusForbidden, accountView{Error: "Send the form from this page.", Unavailable: true})
		return false
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/x-www-form-urlencoded" {
		s.accountPage(w, r, http.StatusUnsupportedMediaType, accountView{Error: "Send the form from this page.", Unavailable: true})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWebBody)
	if err := r.ParseForm(); err != nil {
		s.accountPage(w, r, http.StatusBadRequest, accountView{Error: "The form could not be read.", Unavailable: true})
		return false
	}
	return true
}

// accountLogin: the sign-in form.
func (s *Server) accountLogin(w http.ResponseWriter, r *http.Request) {
	if !s.readForm(w, r) {
		return
	}
	user, pass := r.PostForm.Get("username"), r.PostForm.Get("password")
	if !validLogin(user, pass) {
		s.counts.add(CountWebSignInsFailed)
		s.accountPage(w, r, http.StatusUnauthorized, accountView{Error: "The address or the password is wrong."})
		return
	}
	token, sess, ok := s.webSignIn(w, r, user, pass, "", true)
	if !ok {
		return
	}
	s.setSessionCookie(w, token, sess)
	s.redirect(w, r, "/jmap/account")
}

// accountForm is a form of the signed-in page: a form post with the session's CSRF token in the field "csrf".
func (s *Server) accountForm(next func(http.ResponseWriter, *http.Request, string, WebSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.readForm(w, r) {
			return
		}
		token := sessionToken(r)
		if token == "" {
			s.redirect(w, r, "/jmap/account?m=signed-out")
			return
		}
		if !s.csrfOK(r, token, r.PostForm.Get("csrf")) {
			s.counts.add(CountWebCSRF)
			s.accountPage(w, r, http.StatusForbidden, accountView{Error: "The form has expired. Open the page again.", Unavailable: true})
			return
		}
		sess, ok := s.liveSession(w, r, token, true)
		if ok {
			next(w, r, token, sess)
		}
	}
}

func (s *Server) accountLogout(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	if err := s.signOut(r, token); err != nil {
		s.signedInPage(w, r, http.StatusServiceUnavailable, token, sess, accountView{Error: "Signing out cannot be done now. Try again in a minute."})
		return
	}
	clearSessionCookie(w)
	s.redirect(w, r, "/jmap/account?m=signed-out")
}

func (s *Server) accountPassword(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	current, next := r.PostForm.Get("current_password"), r.PostForm.Get("new_password")
	if next != r.PostForm.Get("new_password_again") {
		s.signedInPage(w, r, http.StatusUnprocessableEntity, token, sess, accountView{FieldError: "The two new passwords are not the same."})
		return
	}
	if _, err := s.changePassword(r, token, sess, current, next); err != nil {
		s.accountCallError(w, r, token, sess, err, func(msg string) accountView { return accountView{FieldError: msg} })
		return
	}
	s.redirect(w, r, "/jmap/account?m=password")
}

func (s *Server) accountCreate(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	made, password, err := s.createAppPassword(r, token, sess, r.PostForm.Get("current_password"), r.PostForm.Get("name"))
	if err != nil {
		s.accountCallError(w, r, token, sess, err, func(msg string) accountView { return accountView{CreateError: msg} })
		return
	}
	// shown once, on this answer, never through a redirect
	s.signedInPage(w, r, http.StatusOK, token, sess, accountView{NewName: made.Name, NewPassword: password})
}

func (s *Server) accountRevoke(w http.ResponseWriter, r *http.Request, token string, sess WebSession) {
	id := r.PostForm.Get("id")
	ctx, cancel := context.WithTimeout(r.Context(), webCallTimeout)
	err := s.web.RevokeAppPassword(ctx, token, id)
	cancel()
	if err != nil {
		s.accountCallError(w, r, token, sess, err, func(msg string) accountView { return accountView{Error: msg} })
		return
	}
	s.log.Info("jmap web app password revoked", "account", sess.Account.Address, "app_password", id)
	s.redirect(w, r, "/jmap/account?m=revoked")
}

// accountCallError shows a refused or failed call on the page; at places the message of a field error: at the form
// it is about, or at the top.
func (s *Server) accountCallError(w http.ResponseWriter, r *http.Request, token string, sess WebSession, err error, at func(msg string) accountView) {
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
		msg := fe.Message
		if msg == "" {
			msg = "That is not valid here."
		}
		s.signedInPage(w, r, status, token, sess, at(msg))
	case errors.Is(err, ErrNoSession):
		s.webCache.drop(token)
		clearSessionCookie(w)
		s.redirect(w, r, "/jmap/account?m=signed-out")
	case errors.Is(err, ErrNotFound):
		s.signedInPage(w, r, http.StatusNotFound, token, sess, accountView{Error: "That app password is not one of this mailbox's."})
	case errors.As(err, &refused):
		s.accountPage(w, r, http.StatusForbidden, accountView{Error: "This mailbox may not sign in now.", Unavailable: true})
	default:
		s.log.Warn("jmap account page call failed", "error", err.Error())
		w.Header().Set("Retry-After", "30")
		s.signedInPage(w, r, http.StatusServiceUnavailable, token, sess, accountView{Error: "This cannot be done now. Try again in a minute."})
	}
}
