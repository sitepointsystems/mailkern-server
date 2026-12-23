// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
)

// The control plane's calls for the sign-in, on mk-mail's internal port (the service token as the bearer):
//
//	POST SignInPath      {"app": ...}                   201 {user_code, verification_uri, expires_in, interval, handle}
//	POST SignInPollPath  {"handle": "...", "app": ...}  200 {state, refresh_token, account}
//
// app is the app registered in Microsoft Entra to sign in with, {"client_id": "...", "tenant": "..."}; the poll names
// the one its sign-in started with. Without it (or null) it is this mk-mail's own, from its settings. "archive": true
// is a sign-in for an import that reads the Online Archive too (#1116): it asks ArchiveScope, User.Read.All besides.
// "contacts": true is one for an import that brings the contacts too (#1147): it asks Contacts.Read besides.
// "calendar": true is one for an import that brings the calendars too (#1697): it asks Calendars.Read besides.
// "notes": true is one for an import that brings the notes too (#1697): it asks ShortNotes.Read besides.
// "mailbox" is the address of the shared mailbox an import reads instead of the person's own (#1855): it asks
// Mail.Read.Shared besides, and is 422 mailbox_invalid when it is not an address. An app without
// a tenant signs in at DefaultTenant, never at the tenant of the settings. 422 client_id_invalid or tenant_invalid
// when one of them is not one, before anything is sent to Microsoft; 422 invalid when the body does not read.
//
// state is pending, approved, declined, expired, refused or consent_required (an administrator has to consent first); refresh_token and account are set only when approved.
// 503 not_configured when the call names no app and this mk-mail has none; 502 source_unavailable when Microsoft does not
// answer as it should, which the control plane tries again. The handle and the token are answered to the control
// plane, which seals them; they are never logged, and the answers are not to be stored by anything between.
const (
	SignInPath     = "/internal/v1/imports/microsoft365/sign-in"
	SignInPollPath = "/internal/v1/imports/microsoft365/sign-in/poll"
	maxSignInBody  = 16 << 10
)

// signInRequest is the body of both calls.
type signInRequest struct {
	Handle string `json:"handle"`
	// Archive is a sign-in for an import that reads the Online Archive too: it asks ArchiveScope.
	Archive bool `json:"archive"`
	// Contacts is a sign-in for an import that brings the contacts too: it asks ContactsPermission besides.
	Contacts bool `json:"contacts"`
	// Calendar is a sign-in for an import that brings the calendars too: it asks CalendarsPermission besides.
	Calendar bool `json:"calendar"`
	// Notes is a sign-in for an import that brings the notes too: it asks NotesPermission besides.
	Notes bool `json:"notes"`
	// Mailbox is a sign-in for an import of that shared mailbox: it asks SharedMailPermission besides.
	Mailbox string `json:"mailbox"`
	App     *struct {
		ClientID string `json:"client_id"`
		Tenant   string `json:"tenant"`
	} `json:"app"`
}

// readSignIn reads a body. An empty one and [], PHP's empty object, are {}.
func readSignIn(body []byte) (signInRequest, error) {
	var req signInRequest
	if b := bytes.TrimSpace(body); len(b) == 0 || string(b) == "[]" {
		return req, nil
	}
	err := json.Unmarshal(body, &req)
	return req, err
}

// Handler serves the sign-in calls. cfg's app is the default for a call that names none; a cfg without a client id
// answers such a call 503 not_configured.
func Handler(cfg Config, token string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if r.URL.Path != SignInPath && r.URL.Path != SignInPollPath {
			problem(w, http.StatusNotFound, "not_found")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSignInBody))
		if err != nil {
			problem(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		req, err := readSignIn(body)
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		}
		cfg := cfg // this call's own
		if req.App != nil {
			cfg, err = cfg.WithApp(req.App.ClientID, req.App.Tenant)
		} else {
			cfg, err = cfg.Check()
		}
		switch {
		case req.App != nil && errors.Is(err, ErrClientID):
			problem(w, http.StatusUnprocessableEntity, "client_id_invalid")
			return
		case req.App != nil && errors.Is(err, ErrTenant):
			problem(w, http.StatusUnprocessableEntity, "tenant_invalid")
			return
		case err != nil:
			problem(w, http.StatusServiceUnavailable, "not_configured")
			return
		}
		cfg.Archive, cfg.Contacts, cfg.Calendar, cfg.Notes = req.Archive, req.Contacts, req.Calendar, req.Notes
		cfg.Mailbox = req.Mailbox
		if _, err := cfg.Check(); errors.Is(err, ErrMailbox) {
			problem(w, http.StatusUnprocessableEntity, "mailbox_invalid")
			return
		}
		if r.URL.Path == SignInPath {
			in, err := BeginSignIn(r.Context(), cfg)
			if err != nil {
				unavailable(w, log, "a Microsoft 365 sign-in did not start", err)
				return
			}
			answer(w, http.StatusCreated, map[string]any{
				"user_code": in.UserCode, "verification_uri": in.VerificationURI,
				"expires_in": int(in.ExpiresIn.Seconds()), "interval": int(in.Interval.Seconds()), "handle": in.DeviceCode,
			})
			return
		}
		if req.Handle == "" {
			problem(w, http.StatusUnprocessableEntity, "handle_required")
			return
		}
		state, grant, err := PollSignIn(r.Context(), cfg, req.Handle)
		if err != nil {
			unavailable(w, log, "a Microsoft 365 sign-in could not be checked", err)
			return
		}
		out := map[string]any{"state": string(state), "refresh_token": nil, "account": nil}
		if state == SignInApproved {
			out["refresh_token"] = grant.RefreshToken
			if grant.Account != "" {
				out["account"] = grant.Account
			}
		}
		answer(w, http.StatusOK, out)
	})
}

func unavailable(w http.ResponseWriter, log *slog.Logger, what string, err error) {
	if log != nil && !errors.Is(err, ErrNotConfigured) {
		log.Warn(what, "error", err.Error())
	}
	problem(w, http.StatusBadGateway, "source_unavailable")
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code})
}
