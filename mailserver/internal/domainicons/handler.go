// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Remove icons on mk-mail's internal port (#1495), for the control plane, with the service token as the bearer:
//
//	POST RemovePath  {"tenant_store_id": "..."}
//	200 {"icons_removed": 12}
//
// The answer is a count only, never a domain. A store id no tenant has in the store removes nothing and answers 0.

// RemovePath is the call's path.
const RemovePath = "/internal/v1/domain-icons/remove"

const maxRemoveBody = 1 << 10

// Remover is what the handler calls: *Runner.
type Remover interface {
	Remove(ctx context.Context, tenant string) (Removed, error)
}

// Handler serves the call. A nil rm (no lookups here: no control plane or no store) answers 503.
func Handler(rm Remover, token string, log *slog.Logger) http.Handler {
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
		tenant, err := decodeRemove(http.MaxBytesReader(w, r.Body, maxRemoveBody))
		if err != nil {
			problem(w, http.StatusBadRequest, "invalid_request")
			return
		}
		if rm == nil {
			problem(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		done, err := rm.Remove(r.Context(), tenant)
		if err != nil {
			log.Warn("domain icons: a removal failed", "tenant", tenant, "error", err.Error())
			problem(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		data, _ := json.Marshal(map[string]int{"icons_removed": done.Icons})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
}

func decodeRemove(r io.Reader) (string, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	var req struct {
		Tenant *string `json:"tenant_store_id"`
	}
	if err := dec.Decode(&req); err != nil {
		return "", err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("domainicons: more than one value")
	}
	if req.Tenant == nil || !store.ValidStoreID(*req.Tenant) {
		return "", errors.New("domainicons: not a store id")
	}
	return *req.Tenant, nil
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + code + `"}`))
}
