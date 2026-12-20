// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// One icon store per logo.dev account (#1498): the tenants on the platform operator's key share one store, one cap
// and one cost; a tenant with its own key keeps its own store.

const (
	tenantID2  = "tnt_01HZY3T5N6K8M9P0Q1R2S3T4V6"
	tenantSt2  = "33333333-3333-4333-8333-333333333333"
	mailboxID2 = "44444444-4444-4444-8444-444444444444"
	opKey      = "sk_operator_canary_0123456789"
)

// second is the harness with a second tenant and its mailbox.
func (x *harness) second() *store.Handle {
	x.t.Helper()
	h, err := x.st.Open(store.Mailbox{Tenant: tenantSt2, ID: mailboxID2})
	if err != nil {
		x.t.Fatal(err)
	}
	return h
}

// deliverTo puts a message from addr into the inbox of h, received age ago.
func (x *harness) deliverTo(h *store.Handle, from string, age time.Duration) {
	x.t.Helper()
	folder := ""
	for _, f := range h.Folders() {
		if f.Role == "inbox" {
			folder = f.ID
		}
	}
	x.n++
	msg := fmt.Sprintf("From: Someone <%s>\r\nTo: user@tenant-example.net\r\nSubject: m%d\r\nMessage-ID: <m%d@example.com>\r\n\r\nHello.\r\n", from, x.n, x.n)
	if _, err := h.Append(folder, strings.NewReader(msg), x.clock.Now().Add(-age), 0, nil); err != nil {
		x.t.Fatal(err)
	}
}

// onOperator puts both tenants on the operator key.
func (x *harness) onOperator(cap *int, spent int) {
	x.ctl.mu.Lock()
	defer x.ctl.mu.Unlock()
	x.ctl.opKey = opKey
	x.ctl.tenants = []Tenant{
		{ID: tenantID, Store: tenantSt, Account: AccountOperator, Source: SourceAPI, Cap: cap, Spent: spent, Own: []string{"tenant-example.net"}},
		{ID: tenantID2, Store: tenantSt2, Account: AccountOperator, Source: SourceAPI, Cap: cap, Spent: spent},
	}
}

func (x *harness) served(tenant string) (store.IconStore, []string) {
	x.t.Helper()
	icons, found, err := Served(x.st, tenant)
	if err != nil {
		x.t.Fatal(err)
	}
	var out []string
	for d := range found {
		out = append(out, d)
	}
	slices.Sort(out)
	return icons, out
}

func has(t *testing.T, icons store.IconStore, domain string) bool {
	t.Helper()
	ok, err := icons.Has(domain)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

func TestTwoTenantsOnTheOperatorKeyShareOneLookup(t *testing.T) {
	x := newHarness(t, SourceAPI)
	b := x.second()
	x.onOperator(nil, 0)
	x.deliver("inbox", "a@news.example.com", time.Hour)
	x.deliverTo(b, "b@shop.example.com", 2*time.Hour)
	x.deliverTo(b, "c@example.org", 3*time.Hour)
	x.tick()

	if l := x.fake.lookups(); countOf(l, "example.com") != 1 || countOf(l, "example.org") != 1 || len(l) != 2 {
		t.Fatalf("one lookup a domain for both tenants: %q", x.fake.sent())
	}
	for _, a := range x.fake.auth {
		if a != "" && a != "Bearer "+opKey {
			t.Fatalf("not the operator key: %q", a)
		}
	}
	if x.ctl.keyAsks != 0 || x.ctl.opAsks != 1 {
		t.Fatalf("tenant key asked %d times, operator key %d", x.ctl.keyAsks, x.ctl.opAsks)
	}
	shared := x.st.SharedIcons()
	if !has(t, shared, "example.com") || !has(t, shared, "example.org") {
		t.Fatal("the icons are not in the shared store")
	}
	if has(t, x.st.TenantIcons(tenantSt), "example.com") || has(t, x.st.TenantIcons(tenantSt2), "example.com") {
		t.Fatal("an icon of the operator key is in a tenant's own store")
	}
	// each tenant is served its own references only
	if icons, d := x.served(tenantSt); !icons.Shared() || !same(d, []string{"example.com"}) {
		t.Fatalf("tenant A is served %v from shared=%v", d, icons.Shared())
	}
	if _, d := x.served(tenantSt2); !same(d, []string{"example.com", "example.org"}) {
		t.Fatalf("tenant B is served %v", d)
	}
	// the cost is the account's, once; each tenant's own status has its counts and nothing spent
	if len(x.ctl.opReports) != 1 || x.ctl.opReports[0].Spent != 4 || x.ctl.opReports[0].Account == nil {
		t.Fatalf("operator reports %+v", x.ctl.opReports)
	}
	ra, rb := x.ctl.byTenant[tenantID], x.ctl.byTenant[tenantID2]
	if len(ra) != 1 || len(rb) != 1 || ra[0].IconsFound != 1 || rb[0].IconsFound != 2 || ra[0].Spent != 0 || rb[0].Spent != 0 || ra[0].Account != nil {
		t.Fatalf("tenant reports %+v %+v", ra, rb)
	}

	// new mail from a domain the shared store has: nothing is asked
	x.fake.reset()
	x.deliver("inbox", "d@example.org", 0)
	x.clock.add(15 * time.Minute)
	x.tick()
	if len(x.fake.sent()) != 0 {
		t.Fatalf("asked again: %q", x.fake.sent())
	}
	if _, d := x.served(tenantSt); !same(d, []string{"example.com", "example.org"}) {
		t.Fatalf("tenant A is served %v after its own mail from example.org", d)
	}
}

func TestATenantWithItsOwnKeyKeepsItsOwnStore(t *testing.T) {
	x := newHarness(t, SourceAPI)
	b := x.second()
	x.ctl.opKey = opKey
	x.ctl.tenants = []Tenant{
		{ID: tenantID, Store: tenantSt, Account: AccountTenant, Source: SourceAPI, Own: []string{"tenant-example.net"}},
		{ID: tenantID2, Store: tenantSt2, Account: AccountOperator, Source: SourceAPI},
	}
	x.deliver("inbox", "a@example.com", time.Hour)
	x.deliver("inbox", "a@own-only.com", time.Hour)
	x.deliverTo(b, "b@example.com", time.Hour)
	x.tick()

	// each account pays for its own: example.com twice, own-only.com once with the tenant's key
	if l := x.fake.lookups(); countOf(l, "example.com") != 2 || countOf(l, "own-only.com") != 1 {
		t.Fatalf("%q", x.fake.sent())
	}
	for i, r := range x.fake.sent() {
		if strings.Contains(r, "own-only.com") && strings.HasPrefix(r, "GET /v2/brands") && x.fake.auth[i] != "Bearer "+secretKey {
			t.Fatalf("own-only.com was asked with %q", x.fake.auth[i])
		}
	}
	shared, own := x.st.SharedIcons(), x.st.TenantIcons(tenantSt)
	if !has(t, own, "example.com") || !has(t, own, "own-only.com") || has(t, shared, "own-only.com") {
		t.Fatal("the own key's icons are not in the tenant's own store only")
	}
	ss, err := loadStateOf(shared)
	if err != nil {
		t.Fatal(err)
	}
	if ss.Domains["own-only.com"] != nil {
		t.Fatal("the shared state knows a domain only the own-key tenant gets mail from")
	}
	if icons, d := x.served(tenantSt); icons.Shared() || !same(d, []string{"example.com", "own-only.com"}) {
		t.Fatalf("the own-key tenant is served %v from shared=%v", d, icons.Shared())
	}
}

func TestTheSharedCapStopsEveryTenantOnTheKey(t *testing.T) {
	x := newHarness(t, SourceAPI)
	b := x.second()
	two := 2
	x.onOperator(&two, 0)
	x.deliver("inbox", "a@example.com", time.Hour)
	x.deliverTo(b, "b@example.org", 2*time.Hour)
	x.tick()
	// a cap of 2 credits is one logo for both tenants together
	if l := x.fake.lookups(); len(l) != 1 {
		t.Fatalf("%q", x.fake.sent())
	}
	op := x.ctl.opReports[len(x.ctl.opReports)-1]
	if op.PausedReason != PauseCap || op.Spent != 2 {
		t.Fatalf("operator %+v", op)
	}
	for _, id := range []string{tenantID, tenantID2} {
		r := x.ctl.byTenant[id]
		if len(r) != 1 || r[0].PausedReason != PauseCap || r[0].Spent != 0 {
			t.Fatalf("%s %+v", id, r)
		}
	}

	// spent up: nothing at all is sent for either tenant, not even the account
	x.fake.reset()
	x.onOperator(&two, 2)
	x.clock.add(15 * time.Minute)
	x.tick()
	if len(x.fake.sent()) != 0 {
		t.Fatalf("%q", x.fake.sent())
	}
	// a pause of the account holds both, and is not written back over
	x.ctl.mu.Lock()
	for i := range x.ctl.tenants {
		x.ctl.tenants[i].Spent, x.ctl.tenants[i].Cap = 0, nil
		x.ctl.tenants[i].PausedUntil, x.ctl.tenants[i].PausedReason = start.Add(48*time.Hour), PauseCredits
	}
	reports := len(x.ctl.opReports)
	x.ctl.mu.Unlock()
	x.clock.add(15 * time.Minute)
	x.tick()
	if len(x.fake.sent()) != 0 || len(x.ctl.opReports) != reports {
		t.Fatalf("%q %d", x.fake.sent(), len(x.ctl.opReports))
	}
	if r := x.ctl.byTenant[tenantID2]; r[len(r)-1].PausedReason != PauseCredits {
		t.Fatalf("%+v", r)
	}
}

func TestOwnIconsMoveToTheSharedStoreWithoutALookup(t *testing.T) {
	x := newHarness(t, SourceAPI)
	b := x.second()
	x.ctl.tenants = []Tenant{
		{ID: tenantID, Store: tenantSt, Account: AccountTenant, Source: SourceAPI},
		{ID: tenantID2, Store: tenantSt2, Account: AccountTenant, Source: SourceAPI},
	}
	x.deliver("inbox", "a@example.com", time.Hour)
	x.deliver("inbox", "a@example.org", time.Hour)
	x.deliverTo(b, "b@example.com", time.Hour)
	x.tick()
	if l := x.fake.lookups(); len(l) != 3 {
		t.Fatalf("%q", x.fake.sent())
	}

	// both now run on the operator key: their icons move, nothing is asked again
	x.fake.reset()
	x.onOperator(nil, 0)
	x.clock.add(15 * time.Minute)
	x.tick()
	if len(x.fake.sent()) != 0 || x.ctl.opAsks != 0 {
		t.Fatalf("refetched: %q (operator key asked %d times)", x.fake.sent(), x.ctl.opAsks)
	}
	shared := x.st.SharedIcons()
	if !has(t, shared, "example.com") || !has(t, shared, "example.org") {
		t.Fatal("the icons did not move")
	}
	if has(t, x.st.TenantIcons(tenantSt), "example.com") || has(t, x.st.TenantIcons(tenantSt), "example.org") || has(t, x.st.TenantIcons(tenantSt2), "example.com") {
		t.Fatal("a tenant's own copy is still there: one file is kept")
	}
	if _, d := x.served(tenantSt); !same(d, []string{"example.com", "example.org"}) {
		t.Fatalf("tenant A is served %v", d)
	}
	if _, d := x.served(tenantSt2); !same(d, []string{"example.com"}) {
		t.Fatalf("tenant B is served %v", d)
	}
	// it can run again
	x.clock.add(15 * time.Minute)
	x.tick()
	if len(x.fake.sent()) != 0 || !has(t, shared, "example.org") {
		t.Fatalf("%q", x.fake.sent())
	}

	// A takes a key of its own again: the key owner is the store owner, so it asks again into its own store
	x.fake.reset()
	x.ctl.mu.Lock()
	x.ctl.tenants[0].Account = AccountTenant
	x.ctl.mu.Unlock()
	x.clock.add(15 * time.Minute)
	x.tick()
	if l := x.fake.lookups(); countOf(l, "example.com") != 1 || countOf(l, "example.org") != 1 || len(l) != 2 {
		t.Fatalf("%q", x.fake.sent())
	}
	if icons, d := x.served(tenantSt); icons.Shared() || !same(d, []string{"example.com", "example.org"}) || !has(t, x.st.TenantIcons(tenantSt), "example.org") {
		t.Fatalf("tenant A is served %v from shared=%v", d, icons.Shared())
	}
}

func TestOnTheOperatorKeyEachTenantKeepsItsOwnLimits(t *testing.T) {
	x := newHarness(t, SourceAPI)
	b := x.second()
	x.onOperator(nil, 0)
	x.ctl.tenants[0].Never = []string{"private-partner.com"}
	x.deliver("inbox", "a@private-partner.com", time.Hour)
	x.deliverTo(b, "b@tenant-example.net", time.Hour) // tenant A's own domain, mail to B: B's reference, not A's own
	x.deliverTo(b, "c@other-tenant-only.com", time.Hour)
	x.tick()
	if l := x.fake.lookups(); countOf(l, "private-partner.com") != 0 || countOf(l, "other-tenant-only.com") != 1 || countOf(l, "tenant-example.net") != 1 {
		t.Fatalf("%q", x.fake.sent())
	}

	// a tenant no longer listed (its setting turned off) has nothing asked for it, though its references stay
	x.fake.reset()
	x.ctl.mu.Lock()
	x.ctl.tenants = x.ctl.tenants[:1]
	x.ctl.mu.Unlock()
	x.deliverTo(b, "d@not-asked.com", 0)
	x.deliver("inbox", "e@asked.com", 0)
	x.clock.add(15 * time.Minute)
	x.tick()
	if l := x.fake.lookups(); !same(l, []string{"asked.com"}) {
		t.Fatalf("%q", x.fake.sent())
	}
	if _, err := x.st.SharedIcons().Read("not-asked.com"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}
