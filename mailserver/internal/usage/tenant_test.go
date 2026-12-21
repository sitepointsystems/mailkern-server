// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package usage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

type fakeTenants struct{ asked []string }

func (f *fakeTenants) TenantStoredUsage(tenant string) store.TenantUsage {
	f.asked = append(f.asked, tenant)
	if tenant == tenantID {
		return store.TenantUsage{Bytes: 5 << 30, Messages: 1234, Counted: true}
	}
	return store.TenantUsage{}
}

const tenantID = tenant

func callTenant(h http.Handler, method, auth, body string) (int, string) {
	r := httptest.NewRequest(method, TenantPath, strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestTheTenantsCounterIsAnswered(t *testing.T) {
	st := &fakeTenants{}
	h := TenantHandler(st, token, quiet())
	code, body := callTenant(h, http.MethodPost, "Bearer "+token, `{"tenant_store_id":"`+tenantID+`"}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var got TenantUse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got != (TenantUse{Bytes: 5 << 30, Messages: 1234, Counted: true}) {
		t.Fatalf("got %+v", got)
	}
	// a tenant never seen holds nothing and is not counted
	other := "22222222-2222-4222-8222-222222222222"
	_, body = callTenant(h, http.MethodPost, "Bearer "+token, `{"tenant_store_id":"`+other+`"}`)
	if body != `{"bytes":0,"messages":0,"counted":false}` {
		t.Fatalf("an unseen tenant: %s", body)
	}
}

func TestTheTenantCallIsTheControlPlanesOnly(t *testing.T) {
	st := &fakeTenants{}
	h := TenantHandler(st, token, quiet())
	ok := `{"tenant_store_id":"` + tenantID + `"}`
	for _, c := range []struct {
		name, method, auth, body string
		want                     int
	}{
		{"no token", http.MethodPost, "", ok, http.StatusUnauthorized},
		{"a wrong token", http.MethodPost, "Bearer not-the-token", ok, http.StatusUnauthorized},
		{"a GET", http.MethodGet, "Bearer " + token, "", http.StatusMethodNotAllowed},
		{"not a store id", http.MethodPost, "Bearer " + token, `{"tenant_store_id":"../etc"}`, http.StatusBadRequest},
		{"an unknown field", http.MethodPost, "Bearer " + token, `{"tenant_store_id":"` + tenantID + `","x":1}`, http.StatusBadRequest},
		{"two values", http.MethodPost, "Bearer " + token, ok + ok, http.StatusBadRequest},
		{"too large", http.MethodPost, "Bearer " + token, `{"tenant_store_id":"` + strings.Repeat("a", 2000) + `"}`, http.StatusBadRequest},
	} {
		if code, body := callTenant(h, c.method, c.auth, c.body); code != c.want {
			t.Errorf("%s: %d %s", c.name, code, body)
		}
	}
	if len(st.asked) != 0 {
		t.Fatalf("the store was asked: %v", st.asked)
	}
	if code, _ := callTenant(TenantHandler(nil, token, quiet()), http.MethodPost, "Bearer "+token, ok); code != http.StatusServiceUnavailable {
		t.Fatalf("no store: %d", code)
	}
	if code, _ := callTenant(TenantHandler(st, "", quiet()), http.MethodPost, "Bearer ", ok); code != http.StatusUnauthorized {
		t.Fatalf("no token configured: %d", code)
	}
}
