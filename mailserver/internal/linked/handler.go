// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
)

// The control plane's connection test of a linked account, on mk-mail's internal port (the service token as the
// bearer):
//
//	POST CheckPath  {"imap": {"host", "port", "username", "password"},
//	                 "smtp": {"host", "port", "security", "username", "password"}}
//	200 {"imap": {"state", "reason"}, "smtp": {"state", "reason"}}
//
// Both logins are tried at once. Each state is ok, refused (with the reason: sign_in_refused, certificate_refused,
// tls_unavailable, address_refused) or unreachable (the server could not be reached now, reason null). 422 invalid
// for an account that is not one. The passwords are used for the logins and dropped: never logged, and the answer
// does not hold them.
//
// An account that signs in with Google (#1036) sends "access_token" in place of "password", and both logins are SASL
// XOAUTH2 (IMAP AUTHENTICATE, SMTP AUTH); a server that does not offer XOAUTH2 is sign_in_refused. Giving both is
// invalid. The token is handled as the password is.
const (
	CheckPath    = "/internal/v1/linked-accounts/check"
	maxCheckBody = 8 << 10
	checkTimeout = 25 * time.Second // within the control plane's 30 s for a call
	answerTime   = 5 * time.Second  // on top of it, to write the answer
)

// The states of one half of a check.
const (
	StateOK          = "ok"
	StateRefused     = "refused"
	StateUnreachable = "unreachable"
)

// Result is one half of a check.
type Result struct {
	State  string  `json:"state"`
	Reason *string `json:"reason"`
}

func result(err error, log *slog.Logger, what string) Result {
	if err == nil {
		return Result{State: StateOK}
	}
	if reason := Reason(err); reason != "" {
		return Result{State: StateRefused, Reason: &reason}
	}
	if log != nil && !errors.Is(err, context.Canceled) {
		log.Warn("a linked account could not be checked", "server", what, "error", err.Error())
	}
	return Result{State: StateUnreachable}
}

// Handler serves the check call.
func Handler(token string, o imap.Options, log *slog.Logger) http.Handler {
	return handlerWithin(checkTimeout, token, o, log)
}

// handlerWithin is Handler with the time a check may take (tests).
func handlerWithin(timeout time.Duration, token string, o imap.Options, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if r.URL.Path != CheckPath {
			problem(w, http.StatusNotFound, "not_found")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCheckBody))
		if err != nil {
			problem(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		type server struct {
			Host        string `json:"host"`
			Port        int    `json:"port"`
			Security    string `json:"security"`
			Username    string `json:"username"`
			Password    string `json:"password"`
			AccessToken string `json:"access_token"`
		}
		var a struct {
			IMAP *server `json:"imap"`
			SMTP *server `json:"smtp"`
		}
		if json.Unmarshal(body, &a) != nil || a.IMAP == nil || a.SMTP == nil {
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		}
		in := imap.Account{Host: a.IMAP.Host, Port: a.IMAP.Port, Username: a.IMAP.Username, Password: a.IMAP.Password, AccessToken: a.IMAP.AccessToken}
		out := SMTPAccount{Host: a.SMTP.Host, Port: a.SMTP.Port, Security: a.SMTP.Security, Username: a.SMTP.Username, Password: a.SMTP.Password, AccessToken: a.SMTP.AccessToken}
		if in.Port == 0 {
			in.Port = imap.DefaultPort
		}
		if in.Check() != nil || out.Check() != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		}
		// The internal port allows a call less time than a check takes (#1875): past its write timeout the answer is
		// lost, and past its read timeout the request may be given up. A writer without deadlines (tests) has none to move.
		rc, until := http.NewResponseController(w), time.Now().Add(timeout+answerTime)
		_ = rc.SetReadDeadline(until)
		_ = rc.SetWriteDeadline(until)
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		var answer struct {
			IMAP Result `json:"imap"`
			SMTP Result `json:"smtp"`
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); answer.IMAP = result(imap.Check(ctx, in, o), log, "imap") }()
		go func() { defer wg.Done(); answer.SMTP = result(CheckSMTP(ctx, out, o), log, "smtp") }()
		wg.Wait()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(answer)
	})
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code})
}
