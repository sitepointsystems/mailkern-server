// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// The control plane's call before it takes an import over IMAP, on mk-mail's internal port (the service token as the
// bearer):
//
//	POST CheckPath  {"host", "port", "username", "password"}  200 {"state": "ok" | "refused", "reason": ...}
//
// refused has the reason: sign_in_refused (the user name or the password is wrong, or the server lets no password
// login in), certificate_refused, tls_unavailable (nothing speaks TLS on the port), address_refused (the host is not
// on the internet). 502 source_unavailable when the server cannot be reached now; 422 invalid for an account that is
// not one. The password is used for the check and dropped; it is never logged, and the answer does not hold it.
const (
	CheckPath    = "/internal/v1/imports/imap/check"
	maxCheckBody = 4 << 10
	checkTimeout = 25 * time.Second // within the control plane's 30 s for a call
	answerTime   = 5 * time.Second  // on top of it, to write the answer
)

// Handler serves the check call.
func Handler(token string, o Options, log *slog.Logger) http.Handler {
	return handlerWithin(checkTimeout, token, o, log)
}

// handlerWithin is Handler with the time a check may take (tests).
func handlerWithin(timeout time.Duration, token string, o Options, log *slog.Logger) http.Handler {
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
		var a struct {
			Host     string `json:"host"`
			Port     int    `json:"port"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		acct := Account{}
		if json.Unmarshal(body, &a) == nil {
			acct = Account{Host: a.Host, Port: a.Port, Username: a.Username, Password: a.Password}
			if acct.Port == 0 {
				acct.Port = DefaultPort
			}
		}
		if acct.Check() != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		}
		// The internal port allows a call less time than a check takes (#1876): past its write timeout the answer is
		// lost, and past its read timeout the request may be given up. A writer without deadlines (tests) has none to move.
		rc, until := http.NewResponseController(w), time.Now().Add(timeout+answerTime)
		_ = rc.SetReadDeadline(until)
		_ = rc.SetWriteDeadline(until)
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		err = Check(ctx, acct, o)
		if reason := Reason(err); reason != "" {
			answer(w, map[string]any{"state": "refused", "reason": reason})
			return
		}
		if err != nil {
			if log != nil && !errors.Is(err, context.Canceled) {
				log.Warn("an IMAP account to import from could not be checked", "error", err.Error())
			}
			problem(w, http.StatusBadGateway, "source_unavailable")
			return
		}
		answer(w, map[string]any{"state": "ok", "reason": nil})
	})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code})
}
