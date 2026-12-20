// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package usage answers the control plane what its mailboxes hold (#945), on mk-mail's internal port with the service
// token as the bearer, for the quota use in mailboxes.list and .get and on the tenant dashboard:
//
//	POST Path  {"tenant_store_id": "...", "mailbox_store_ids": ["...", "..."]}   at most MaxMailboxes, one tenant's
//	200 {"usage": {"<mailbox store id>": {"bytes": 123456, "messages": 42}}}
//
// Each id asked for is in the answer: a mailbox never made or being removed holds 0 and 0, and asking never makes it.
// A mailbox whose folder index cannot be read is left out, so the control plane shows its use as not known. The
// answer holds counts only: no address, folder name or message.
package usage

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Path is the call's path.
const Path = "/internal/v1/mailboxes/usage"

// MaxMailboxes is the most one call asks for: two pages of the control plane's lists.
const MaxMailboxes = 200

// maxBody holds MaxMailboxes store ids (36 characters) with their quotes and commas, and the tenant.
const maxBody = 16 << 10

// Use is what one mailbox holds.
type Use struct {
	Bytes    int64 `json:"bytes"`
	Messages int   `json:"messages"`
}

// Store is what the handler reads: *store.Store.
type Store interface {
	StoredUsage(mb store.Mailbox) (int64, int, error)
}

// Request is one call.
type Request struct {
	Tenant    string   `json:"tenant_store_id"`
	Mailboxes []string `json:"mailbox_store_ids"`
}

// Decode reads one request strictly: one object of known fields, valid store ids, at most MaxMailboxes of them.
func Decode(r io.Reader) (Request, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err != nil {
		return Request{}, err
	}
	if len(body) > maxBody {
		return Request{}, errors.New("usage: the request is too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	var req Request
	if err := dec.Decode(&req); err != nil {
		return Request{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Request{}, errors.New("usage: more than one value")
	}
	if len(req.Mailboxes) == 0 || len(req.Mailboxes) > MaxMailboxes {
		return Request{}, errors.New("usage: from 1 to MaxMailboxes mailboxes")
	}
	for _, id := range req.Mailboxes {
		if !(store.Mailbox{Tenant: req.Tenant, ID: id}).Valid() {
			return Request{}, errors.New("usage: not valid store ids")
		}
	}
	return req, nil
}

// Handler serves the call. A nil st (the store cannot be used) answers 503 store_unavailable.
func Handler(st Store, token string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		req, err := Decode(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			problem(w, http.StatusBadRequest, "invalid_request")
			return
		}
		if st == nil {
			problem(w, http.StatusServiceUnavailable, "store_unavailable")
			return
		}
		out := make(map[string]Use, len(req.Mailboxes))
		for _, id := range req.Mailboxes {
			bytes, messages, err := st.StoredUsage(store.Mailbox{Tenant: req.Tenant, ID: id})
			if err != nil {
				log.Warn("usage: a mailbox's use cannot be read", "mailbox", id, "error", err.Error())
				continue
			}
			out[id] = Use{Bytes: bytes, Messages: messages}
		}
		data, err := json.Marshal(map[string]any{"usage": out})
		if err != nil {
			problem(w, http.StatusInternalServerError, "internal")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + code + `"}`))
}
