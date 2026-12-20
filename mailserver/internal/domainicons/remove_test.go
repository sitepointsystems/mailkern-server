// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Remove icons (#1495): the tenant's references and its own store go, and of the shared store only what no other
// tenant references; nothing of it is left on disk, and no running job writes its state back over it.

func iconsDir(x *harness, tenant string) string {
	x.t.Helper()
	p, err := store.Path(x.st.Root(), store.Loc{Kind: store.KindIcons, Mailbox: store.Mailbox{Tenant: tenant}})
	if err != nil {
		x.t.Fatal(err)
	}
	return p
}

func TestRemoveEmptiesTheTenantsOwnStore(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.deliver("inbox", "a@news.example.com", time.Hour)
	x.deliver("inbox", "b@shop.example.org", 2*time.Hour)
	x.tick()
	if !x.hasIcon("example.com") || !x.hasIcon("example.org") {
		t.Fatal("no icons to remove")
	}
	got, err := x.r.Remove(context.Background(), tenantSt)
	if err != nil || got.Icons != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := os.Lstat(iconsDir(x, tenantSt)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("something of the tenant's icons is left on disk: %v", err)
	}
	if _, d := x.served(tenantSt); len(d) != 0 {
		t.Fatalf("still served %v", d)
	}
	// the setting on again: every icon is fetched anew
	x.fake.reset()
	x.clock.add(15 * time.Minute)
	x.tick()
	if l := x.fake.lookups(); countOf(l, "example.com") != 1 || countOf(l, "example.org") != 1 {
		t.Fatalf("%q", x.fake.sent())
	}
	// a store id in no form is refused; one with nothing stored removes nothing
	if _, err := x.r.Remove(context.Background(), "../x"); err == nil {
		t.Fatal("a bad store id was taken")
	}
	if got, err := x.r.Remove(context.Background(), tenantSt2); err != nil || got.Icons != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestRemoveOnTheOperatorKeyKeepsWhatAnotherTenantReferences(t *testing.T) {
	x := newHarness(t, SourceAPI)
	b := x.second()
	x.onOperator(nil, 0)
	x.deliver("inbox", "a@example.com", time.Hour)
	x.deliver("inbox", "a@only-a.com", time.Hour)
	x.deliverTo(b, "b@example.com", time.Hour)
	x.deliverTo(b, "b@example.org", time.Hour)
	x.tick()
	shared := x.st.SharedIcons()
	if !has(t, shared, "only-a.com") || !has(t, shared, "example.com") {
		t.Fatal("no shared icons")
	}

	got, err := x.r.Remove(context.Background(), tenantSt)
	if err != nil || got.Icons != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	// only A referenced only-a.com: its icon and what logo.dev answered for it go
	if has(t, shared, "only-a.com") {
		t.Fatal("an icon only the removed tenant referenced is still in the shared store")
	}
	ss, err := loadStateOf(shared)
	if err != nil {
		t.Fatal(err)
	}
	if ss.Domains["only-a.com"] != nil {
		t.Fatal("the shared state still knows the domain")
	}
	// B references example.com: it stays, for B, and B is served as before
	if !has(t, shared, "example.com") || ss.Domains["example.com"] == nil {
		t.Fatal("an icon another tenant references was removed")
	}
	if _, d := x.served(tenantSt2); !same(d, []string{"example.com", "example.org"}) {
		t.Fatalf("B is served %v", d)
	}
	if _, d := x.served(tenantSt); len(d) != 0 {
		t.Fatalf("A is still served %v", d)
	}
	if _, err := os.Lstat(iconsDir(x, tenantSt)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("A's state is left on disk: %v", err)
	}
}

func TestRemoveStopsARunningJobThatThenWritesNothingBack(t *testing.T) {
	x := newHarness(t, SourceAPI)
	started, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	first := true
	x.fake.logo = func(w http.ResponseWriter, d string) {
		if first {
			first = false
			close(started)
		}
		<-release // logo.dev is slow: the run waits here
	}
	x.deliver("inbox", "a@example.com", time.Hour)
	if err := x.st.WriteIcon(tenantSt, "example.net", pngOf(16)); err != nil {
		t.Fatal(err)
	}
	ticked := make(chan struct{})
	go func() { x.tick(); close(ticked) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not start")
	}
	done := make(chan error, 1)
	go func() { _, err := x.r.Remove(context.Background(), tenantSt); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the removal did not stop the running job")
	}
	<-ticked
	if _, err := os.Lstat(iconsDir(x, tenantSt)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stopped run wrote something back: %v", err)
	}
}

// A tick whose list was answered before a removal may still have the tenant's setting on: it does not run it.
func TestATickListedBeforeARemovalDoesNotRunTheTenant(t *testing.T) {
	for _, operator := range []bool{false, true} {
		x := newHarness(t, SourceAPI)
		if operator {
			x.onOperator(nil, 0)
			x.ctl.tenants = x.ctl.tenants[:1]
		}
		x.deliver("inbox", "a@example.com", time.Hour)
		x.ctl.afterList = func() {
			x.ctl.mu.Lock()
			x.ctl.afterList = nil
			x.ctl.mu.Unlock()
			if _, err := x.r.Remove(context.Background(), tenantSt); err != nil {
				t.Error(err)
			}
		}
		x.tick()
		if len(x.fake.sent()) != 0 {
			t.Fatalf("operator %v: the removed tenant was run: %q", operator, x.fake.sent())
		}
		if _, err := os.Lstat(iconsDir(x, tenantSt)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("operator %v: %v", operator, err)
		}
		// the next list is asked for after the removal: it runs again (here the setting is still on in the fake)
		x.clock.add(15 * time.Minute)
		x.tick()
		if !same(x.fake.lookups(), []string{"example.com"}) {
			t.Fatalf("operator %v: %q", operator, x.fake.sent())
		}
	}
}

func TestTheRemoveCall(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	x := newHarness(t, SourceAPI)
	x.deliver("inbox", "a@example.com", time.Hour)
	x.tick()
	call := func(rm Remover, method, auth, body string) (int, string) {
		r := httptest.NewRequest(method, RemovePath, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		Handler(rm, "service-token", quiet).ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	ok := `{"tenant_store_id":"` + tenantSt + `"}`
	if code, _ := call(x.r, http.MethodPost, "", ok); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	if code, _ := call(x.r, http.MethodPost, "Bearer wrong", ok); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	if code, _ := call(x.r, http.MethodGet, "Bearer service-token", ""); code != http.StatusMethodNotAllowed {
		t.Fatal(code)
	}
	for _, bad := range []string{``, `{}`, `{"tenant_store_id":"../x"}`, ok + ok, `{"tenant_store_id":"` + tenantSt + `","domain":"example.com"}`} {
		if code, _ := call(x.r, http.MethodPost, "Bearer service-token", bad); code != http.StatusBadRequest {
			t.Fatalf("%q: %d", bad, code)
		}
	}
	if code, _ := call(nil, http.MethodPost, "Bearer service-token", ok); code != http.StatusServiceUnavailable {
		t.Fatal(code)
	}
	code, body := call(x.r, http.MethodPost, "Bearer service-token", ok)
	if code != http.StatusOK || body != `{"icons_removed":1}` {
		t.Fatalf("%d %s", code, body)
	}
	if x.hasIcon("example.com") {
		t.Fatal("the icon is still there")
	}
}
