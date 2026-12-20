// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/domainicons"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// iconOtherTenant is a tenant no test login belongs to.
const iconOtherTenant = "44444444-4444-4444-8444-444444444444"

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// iconRefs writes a tenant's lookup state with the domains as its own references with an icon found (#1498), on its
// own store or, with shared, on the operator key's shared store.
func (ts *testServer) iconRefs(t *testing.T, tenant string, shared bool, domains ...string) {
	t.Helper()
	recs := map[string]any{}
	for _, d := range domains {
		recs[d] = map[string]any{"state": "found", "seen": 1}
	}
	state := map[string]any{"version": 1, "domains": recs, "cursors": map[string]any{}}
	if shared {
		state["account"] = domainicons.AccountOperator
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.store.WriteIconState(tenant, data); err != nil {
		t.Fatal(err)
	}
}

func iconGetBody(account string, domains string) string {
	return `{"using":["urn:ietf:params:jmap:core","` + CapDomainIcons + `"],"methodCalls":[["DomainIcon/get",{"accountId":"` + account + `","domains":` + domains + `},"0"]]}`
}

// iconAnswer posts DomainIcon/get as one@ and returns the response's name and arguments.
func (ts *testServer) iconAnswer(t *testing.T, account, domains string) (string, map[string]any) {
	t.Helper()
	status, v := ts.api(t, iconGetBody(account, domains))
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	r := responses(t, v)
	if len(r) != 1 {
		t.Fatalf("%v", r)
	}
	return r[0][0].(string), r[0][1].(map[string]any)
}

func iconList(t *testing.T, args map[string]any) map[string]any {
	t.Helper()
	out := map[string]any{}
	for _, e := range args["list"].([]any) {
		m := e.(map[string]any)
		d := m["domain"].(string)
		if _, dup := out[d]; dup {
			t.Fatalf("%s twice: %v", d, args)
		}
		out[d] = m["blobId"]
	}
	return out
}

// The capability is on the session only while the tenant holds an icon (question 1821, decision 5), with the own
// account as its primary account, and it comes and goes with the icons.
func TestDomainIconsCapabilityOnlyWithIcons(t *testing.T) {
	ts := newTestServer(t, nil)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	session := func() map[string]any {
		t.Helper()
		r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil)
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		return r.json(t)
	}
	offered := func(v map[string]any) bool {
		t.Helper()
		_, inCaps := v["capabilities"].(map[string]any)[CapDomainIcons]
		primary := v["primaryAccounts"].(map[string]any)[CapDomainIcons]
		_, inAccount := v["accounts"].(map[string]any)[acct(mbOne)].(map[string]any)["accountCapabilities"].(map[string]any)[CapDomainIcons]
		if inCaps != inAccount || inCaps != (primary != nil) {
			t.Fatalf("offered in part: %v", v)
		}
		if inCaps && primary != acct(mbOne) {
			t.Fatalf("primary account %v", primary)
		}
		return inCaps
	}

	before := session()
	if offered(before) {
		t.Fatal("offered without any icon")
	}
	// an icon of another tenant does not turn it on, nor does the lookups' state alone, nor an icon file the
	// tenant's own references do not name (#1498)
	if err := ts.store.WriteIcon(iconOtherTenant, "example.com", testPNG(t)); err != nil {
		t.Fatal(err)
	}
	ts.iconRefs(t, iconOtherTenant, false, "example.com")
	if err := ts.store.WriteIconState(mbOne.Tenant, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.WriteIcon(mbOne.Tenant, "example.com", testPNG(t)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * domainIconsFresh)
	if offered(session()) {
		t.Fatal("offered for another tenant's icon, the state file or an icon not referenced")
	}

	ts.iconRefs(t, mbOne.Tenant, false, "example.com")
	now = now.Add(2 * domainIconsFresh)
	on := session()
	if !offered(on) {
		t.Fatal("not offered with an icon")
	}
	if on["state"] == before["state"] {
		t.Fatal("the session state did not move with the capability")
	}

	ts.iconRefs(t, mbOne.Tenant, false)
	now = now.Add(2 * domainIconsFresh)
	if offered(session()) {
		t.Fatal("still offered after the last icon went")
	}
}

// DomainIcon/get: every domain once as asked, mapped to its registrable domain, null without an icon; the own
// account only.
func TestDomainIconGet(t *testing.T) {
	ts := newTestServer(t, nil)
	icon := testPNG(t)
	for _, d := range []string{"example.com", "example.co.uk"} {
		if err := ts.store.WriteIcon(mbOne.Tenant, d, icon); err != nil {
			t.Fatal(err)
		}
	}
	ts.iconRefs(t, mbOne.Tenant, false, "example.com", "example.co.uk")
	name, args := ts.iconAnswer(t, acct(mbOne), `["mail.example.com","example.com","Example.COM","news.example.co.uk","example.org","mail.example.com","not a domain","10.0.0.1","host.local",""]`)
	if name != "DomainIcon/get" || args["accountId"] != acct(mbOne) {
		t.Fatalf("%s %v", name, args)
	}
	got := iconList(t, args)
	want := "I" + store.IconKey("example.com")
	for _, d := range []string{"mail.example.com", "example.com", "Example.COM"} {
		if got[d] != want {
			t.Errorf("%s: %v, want %s", d, got[d], want)
		}
	}
	if got["news.example.co.uk"] != "I"+store.IconKey("example.co.uk") {
		t.Errorf("co.uk: %v", got["news.example.co.uk"])
	}
	for _, d := range []string{"example.org", "not a domain", "10.0.0.1", "host.local", ""} {
		if v, ok := got[d]; !ok || v != nil {
			t.Errorf("%q: %v %v", d, v, ok)
		}
	}
	if len(got) != 9 {
		t.Fatalf("%d entries: %v", len(got), got)
	}

	// two@ is of the same tenant: the same icons, through its own account
	r := ts.call(t, http.MethodPost, "/jmap/api", iconGetBody(acct(mbTwo), `["example.com"]`), userTwo, passTwo, nil)
	if got := iconList(t, responses(t, r.json(t))[0][1].(map[string]any)); got["example.com"] != want {
		t.Fatalf("two@: %v", got)
	}

	for _, c := range []struct{ account, domains, want string }{
		{acct(mbTwo), `["example.com"]`, "accountNotFound"}, // another mailbox, not shared with one@
		{"mnosuchaccount", `["example.com"]`, "accountNotFound"},
		{acct(mbOne), `"example.com"`, "invalidArguments"},
		{acct(mbOne), `[1]`, "invalidArguments"},
	} {
		name, args := ts.iconAnswer(t, c.account, c.domains)
		if name != "error" || args["type"] != c.want {
			t.Errorf("%s %s: %s %v", c.account, c.domains, name, args)
		}
	}
	status, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core","`+CapDomainIcons+`"],"methodCalls":[["DomainIcon/get",{"accountId":"`+acct(mbOne)+`"},"0"]]}`)
	if r := responses(t, v); status != 200 || r[0][0] != "error" || r[0][1].(map[string]any)["type"] != "invalidArguments" {
		t.Fatalf("no domains: %v", v)
	}
	many := "["
	for i := 0; i <= ts.cfg.MaxObjectsInGet; i++ {
		if i > 0 {
			many += ","
		}
		many += `"example.com"`
	}
	if name, args := ts.iconAnswer(t, acct(mbOne), many+"]"); name != "error" || args["type"] != "requestTooLarge" {
		t.Fatalf("over maxObjectsInGet: %s %v", name, args)
	}
	// without the capability in using, the method is unknown
	status, v = ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["DomainIcon/get",{"accountId":"`+acct(mbOne)+`","domains":["example.com"]},"0"]]}`)
	if r := responses(t, v); status != 200 || r[0][1].(map[string]any)["type"] != "unknownMethod" {
		t.Fatalf("%v", v)
	}
}

// Another tenant's icons are never reachable: not named by DomainIcon/get, not downloaded by their key.
func TestDomainIconsOfAnotherTenant(t *testing.T) {
	ts := newTestServer(t, nil)
	if err := ts.store.WriteIcon(iconOtherTenant, "example.net", testPNG(t)); err != nil {
		t.Fatal(err)
	}
	ts.iconRefs(t, iconOtherTenant, false, "example.net")
	_, args := ts.iconAnswer(t, acct(mbOne), `["example.net"]`)
	if got := iconList(t, args); got["example.net"] != nil {
		t.Fatalf("another tenant's icon is named: %v", got)
	}
	r := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), "I"+store.IconKey("example.net"), "example.net.png", "image/png"), "", userOne, passOne, nil)
	if r.status != 404 || bytes.Contains(r.body, []byte("PNG")) {
		t.Fatalf("another tenant's icon is downloaded: %d", r.status)
	}
}

// The privacy rule of #1498: on the operator key's shared store, a tenant is answered only for its own references.
// A domain only another tenant on the store gets mail from is null, and its blob id 404, though its icon is there.
func TestDomainIconsSharedStoreAnswersOnlyOwnReferences(t *testing.T) {
	ts := newTestServer(t, nil)
	icon := testPNG(t)
	shared := ts.store.SharedIcons()
	for _, d := range []string{"example.com", "example.net"} {
		if err := shared.Write(d, icon); err != nil {
			t.Fatal(err)
		}
	}
	ts.iconRefs(t, mbOne.Tenant, true, "example.com")
	ts.iconRefs(t, iconOtherTenant, true, "example.com", "example.net")

	_, args := ts.iconAnswer(t, acct(mbOne), `["example.com","mail.example.net","example.net"]`)
	got := iconList(t, args)
	if got["example.com"] != "I"+store.IconKey("example.com") {
		t.Fatalf("its own reference is not answered from the shared store: %v", got)
	}
	if got["example.net"] != nil || got["mail.example.net"] != nil {
		t.Fatalf("another tenant's reference is answered: %v", got)
	}
	r := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), "I"+store.IconKey("example.com"), "x.png", "image/png"), "", userOne, passOne, nil)
	if r.status != 200 || !bytes.Equal(r.body, icon) {
		t.Fatalf("its own icon: %d", r.status)
	}
	r = ts.call(t, http.MethodGet, downloadPath(acct(mbOne), "I"+store.IconKey("example.net"), "x.png", "image/png"), "", userOne, passOne, nil)
	if r.status != 404 || bytes.Contains(r.body, []byte("PNG")) {
		t.Fatalf("another tenant's reference is downloaded: %d", r.status)
	}
	// the same 404 as a blob id no store holds
	none := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), "I"+store.IconKey("example.invalid"), "x.png", "image/png"), "", userOne, passOne, nil)
	if none.status != 404 || !bytes.Equal(none.body, r.body) {
		t.Fatalf("a 404 that differs: %q %q", none.body, r.body)
	}
	// a tenant whose own icons are on its own store is never served from the shared one
	ts.iconRefs(t, mbOne.Tenant, false, "example.com")
	ts.iconTenants.mu.Lock()
	ts.iconTenants.m = nil
	ts.iconTenants.mu.Unlock()
	if _, args := ts.iconAnswer(t, acct(mbOne), `["example.com"]`); iconList(t, args)["example.com"] != nil {
		t.Fatalf("served from the shared store on its own key: %v", args)
	}
}

// The download: image/png with nosniff, whatever accept says; the own account only; never a file that is not a PNG.
func TestDomainIconDownload(t *testing.T) {
	ts := newTestServer(t, nil)
	icon := testPNG(t)
	if err := ts.store.WriteIcon(mbOne.Tenant, "example.com", icon); err != nil {
		t.Fatal(err)
	}
	ts.iconRefs(t, mbOne.Tenant, false, "example.com")
	_, args := ts.iconAnswer(t, acct(mbOne), `["mail.example.com"]`)
	blobID, _ := iconList(t, args)["mail.example.com"].(string)
	if blobID == "" {
		t.Fatalf("%v", args)
	}
	r := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), blobID, "mail.example.com.png", "text/html"), "", userOne, passOne, nil)
	if r.status != 200 || !bytes.Equal(r.body, icon) {
		t.Fatalf("%d %q", r.status, r.body)
	}
	for k, want := range map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Cache-Control":           "private, max-age=86400",
		"Content-Disposition":     `attachment; filename=mail.example.com.png`,
	} {
		if got := r.header.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	if r := ts.call(t, http.MethodHead, downloadPath(acct(mbOne), blobID, "x.png", ""), "", userOne, passOne, nil); r.status != 200 || len(r.body) != 0 {
		t.Fatalf("HEAD: %d", r.status)
	}
	// not through another mailbox's account, even of the same tenant, nor without a login
	if r := ts.call(t, http.MethodGet, downloadPath(acct(mbTwo), blobID, "x.png", ""), "", userOne, passOne, nil); r.status != 404 {
		t.Fatalf("through another account: %d", r.status)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), blobID, "x.png", ""), "", "", "", nil); r.status != 401 {
		t.Fatalf("without a login: %d", r.status)
	}
	for _, bad := range []string{"I" + store.IconKey("example.org"), "Inothex", "I" + store.IconKey("example.com")[:31]} {
		if r := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), bad, "x.png", ""), "", userOne, passOne, nil); r.status != 404 {
			t.Errorf("%s: %d", bad, r.status)
		}
	}
	// a file that is not a PNG is never served
	if err := ts.store.WriteIcon(mbOne.Tenant, "example.com", []byte("<svg onload=alert(1)>")); err != nil {
		t.Fatal(err)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(acct(mbOne), blobID, "x.png", ""), "", userOne, passOne, nil); r.status != 404 {
		t.Fatalf("not a PNG: %d %q", r.status, r.body)
	}
}
