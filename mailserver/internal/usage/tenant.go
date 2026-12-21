// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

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

// What a tenant holds over all its mailboxes (#1550), for the tenant's storage cap in the control plane's usage report,
// its notices and its banners:
//
//	POST TenantPath  {"tenant_store_id": "..."}
//	200 {"bytes": 123456, "messages": 42, "counted": true}
//
// The figures are the store's tenant counter (store.TenantUsage): two atomic loads, no disk read. counted is false
// until the background count after a start has seen every mailbox of the tenant; the figures are then a lower bound
// and the cap is not enforced. A tenant never seen holds 0 and 0. The answer holds counts only.

// TenantPath is the call's path.
const TenantPath = "/internal/v1/tenants/usage"

// tenantMaxBody holds one store id with its key.
const tenantMaxBody = 1 << 10

// TenantStore is what the tenant handler reads: *store.Store.
type TenantStore interface {
	TenantStoredUsage(tenant string) store.TenantUsage
}

// TenantUse is the answer.
type TenantUse struct {
	Bytes    int64 `json:"bytes"`
	Messages int64 `json:"messages"`
	Counted  bool  `json:"counted"`
}

// DecodeTenant reads one tenant request strictly: one object with a valid tenant store id.
func DecodeTenant(r io.Reader) (string, error) {
	body, err := io.ReadAll(io.LimitReader(r, tenantMaxBody+1))
	if err != nil {
		return "", err
	}
	if len(body) > tenantMaxBody {
		return "", errors.New("usage: the request is too large")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	var req struct {
		Tenant string `json:"tenant_store_id"`
	}
	if err := dec.Decode(&req); err != nil {
		return "", err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("usage: more than one value")
	}
	if !store.ValidStoreID(req.Tenant) {
		return "", errors.New("usage: not a valid tenant store id")
	}
	return req.Tenant, nil
}

// TenantHandler serves the call. A nil st (the store cannot be used) answers 503 store_unavailable.
func TenantHandler(st TenantStore, token string, log *slog.Logger) http.Handler {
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
		tenant, err := DecodeTenant(http.MaxBytesReader(w, r.Body, tenantMaxBody))
		if err != nil {
			problem(w, http.StatusBadRequest, "invalid_request")
			return
		}
		if st == nil {
			problem(w, http.StatusServiceUnavailable, "store_unavailable")
			return
		}
		u := st.TenantStoredUsage(tenant)
		data, err := json.Marshal(TenantUse{Bytes: u.Bytes, Messages: u.Messages, Counted: u.Counted})
		if err != nil {
			log.Warn("usage: the tenant's answer cannot be written", "error", err.Error())
			problem(w, http.StatusInternalServerError, "internal")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
}
