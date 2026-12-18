// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	mbTeam  = store.Mailbox{Tenant: mbOne.Tenant, ID: "44444444-4444-4444-8444-444444444444"}
	mbElse  = store.Mailbox{Tenant: "99999999-9999-4999-8999-999999999999", ID: "55555555-5555-4555-8555-555555555555"}
	sharing = []acl.Principal{
		{Address: userOne, Mailbox: mbOne},
		{Address: "team@example.com", Mailbox: mbTeam, Shared: true, Members: []string{userOne}},
		{Address: userTwo, Mailbox: mbTwo},
		{Address: "else@example.org", Mailbox: mbElse},
	}
)

type sharingDir struct{}

func (sharingDir) Principal(a string) (acl.Principal, bool) {
	i := slices.IndexFunc(sharing, func(p acl.Principal) bool { return p.Address == a })
	if i < 0 {
		return acl.Principal{}, false
	}
	return sharing[i], true
}

func (d sharingDir) PrincipalIn(tenant, a string) (acl.Principal, bool) {
	p, ok := d.Principal(a)
	if !ok || p.Mailbox.Tenant != tenant {
		return acl.Principal{}, false
	}
	return p, true
}

func (sharingDir) PrincipalOf(mb store.Mailbox) (acl.Principal, bool) {
	i := slices.IndexFunc(sharing, func(p acl.Principal) bool { return p.Mailbox == mb })
	if i < 0 {
		return acl.Principal{}, false
	}
	return sharing[i], true
}

func (sharingDir) Principals(tenant string) []acl.Principal {
	var out []acl.Principal
	for _, p := range sharing {
		if p.Mailbox.Tenant == tenant {
			out = append(out, p)
		}
	}
	return out
}

func newSharingServer(t *testing.T) (*testServer, *acl.Service) {
	t.Helper()
	ts := newTestServer(t, nil)
	svc, err := acl.New(ts.store, sharingDir{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts.SetSharing(svc)
	return ts, svc
}

func (ts *testServer) principals(t *testing.T, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:principals"],"methodCalls":[`+calls+`]}`, userOne, passOne, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

func TestPrincipalsCapabilityOnlyWithSharing(t *testing.T) {
	ts := newTestServer(t, nil)
	s := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if _, ok := s["capabilities"].(map[string]any)[CapPrincipals]; ok {
		t.Fatal("principals without sharing")
	}
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:principals"],"methodCalls":[]}`, userOne, passOne, nil)
	if r.status != 400 || !strings.Contains(string(r.body), "unknownCapability") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+acct(mbOne)+`","properties":["shareWith","myRights"]},"g"]`)
	m := args(t, rs, 0, "Mailbox/get")["list"].([]any)[0].(map[string]any)
	if m["shareWith"] != nil {
		t.Fatalf("shareWith without sharing: %v", m["shareWith"])
	}
	if _, ok := m["myRights"].(map[string]any)["mayShare"]; ok {
		t.Fatal("mayShare without sharing")
	}
	h := ts.handle(t, mbOne)
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+mailboxID(h.Inbox())+`":{"shareWith":{}}}},"s"]`)
	if nu := args(t, rs, 0, "Mailbox/set")["notUpdated"].(map[string]any); nu[mailboxID(h.Inbox())].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", nu)
	}
}

func TestPrincipals(t *testing.T) {
	ts, _ := newSharingServer(t)
	s := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if _, ok := s["capabilities"].(map[string]any)[CapPrincipals]; !ok {
		t.Fatalf("no principals capability: %v", s["capabilities"])
	}
	ac := s["accounts"].(map[string]any)[acct(mbOne)].(map[string]any)["accountCapabilities"].(map[string]any)
	if ac[CapPrincipals].(map[string]any)["currentUserPrincipalId"] != acct(mbOne) {
		t.Fatalf("%v", ac[CapPrincipals])
	}
	rs := ts.principals(t, `["Principal/query",{"accountId":"`+acct(mbOne)+`","calculateTotal":true},"q"],`+
		`["Principal/get",{"accountId":"`+acct(mbOne)+`","#ids":{"resultOf":"q","name":"Principal/query","path":"/ids"}},"g"],`+
		`["Principal/query",{"accountId":"`+acct(mbOne)+`","filter":{"type":"group"}},"q2"],`+
		`["Principal/get",{"accountId":"`+acct(mbOne)+`","ids":["`+acct(mbElse)+`"]},"g2"],`+
		`["Principal/query",{"accountId":"`+acct(mbOne)+`","filter":{"email":"x","foo":"y"}},"q3"]`)
	q := args(t, rs, 0, "Principal/query")
	if q["total"] != 3.0 || len(q["ids"].([]any)) != 3 {
		t.Fatalf("%v", q)
	}
	list := args(t, rs, 1, "Principal/get")["list"].([]any)
	var emails []string
	for _, p := range list {
		pm := p.(map[string]any)
		emails = append(emails, pm["email"].(string)+":"+pm["type"].(string))
	}
	if strings.Join(emails, ",") != "one@example.com:individual,team@example.com:group,two@example.com:individual" {
		t.Fatalf("%v", emails)
	}
	if ids := args(t, rs, 2, "Principal/query")["ids"].([]any); len(ids) != 1 || ids[0] != acct(mbTeam) {
		t.Fatalf("%v", ids)
	}
	// Another tenant's mailbox is not a principal here.
	if nf := args(t, rs, 3, "Principal/get")["notFound"].([]any); len(nf) != 1 {
		t.Fatalf("%v", nf)
	}
	if errType(t, rs, 4) != "unsupportedFilter" {
		t.Fatalf("%v", rs[4])
	}
}

func TestMailboxShareWith(t *testing.T) {
	ts, svc := newSharingServer(t)
	h := ts.handle(t, mbOne)
	inbox := mailboxID(h.Inbox())
	rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+acct(mbOne)+`","ids":["`+inbox+`"],"properties":["shareWith","myRights"]},"g"]`)
	m := args(t, rs, 0, "Mailbox/get")["list"].([]any)[0].(map[string]any)
	if sw, ok := m["shareWith"].(map[string]any); !ok || len(sw) != 0 {
		t.Fatalf("shareWith %v", m["shareWith"])
	}
	if m["myRights"].(map[string]any)["mayShare"] != true {
		t.Fatalf("myRights %v", m["myRights"])
	}
	state := args(t, rs, 0, "Mailbox/get")["state"].(string)

	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{"shareWith/`+acct(mbTwo)+`":{"mayReadItems":true,"maySetSeen":true}}}},"s"],`+
		`["Mailbox/changes",{"accountId":"`+acct(mbOne)+`","sinceState":"`+state+`"},"c"],`+
		`["Mailbox/get",{"accountId":"`+acct(mbOne)+`","ids":["`+inbox+`"],"properties":["shareWith"]},"g"]`)
	if u := args(t, rs, 0, "Mailbox/set")["updated"]; u == nil {
		t.Fatalf("%v", rs[0])
	}
	if up := args(t, rs, 1, "Mailbox/changes")["updated"].([]any); len(up) != 1 || up[0] != inbox {
		t.Fatalf("changes %v", rs[1])
	}
	sw := args(t, rs, 2, "Mailbox/get")["list"].([]any)[0].(map[string]any)["shareWith"].(map[string]any)
	r := sw[acct(mbTwo)].(map[string]any)
	if r["mayReadItems"] != true || r["maySetSeen"] != true || r["mayAddItems"] != false || r["mayShare"] != false {
		t.Fatalf("%v", r)
	}
	if got := svc.Rights(mbTwo, mbOne, h.Inbox()); got.String() != "lrs" {
		t.Fatalf("IMAP rights %q", got)
	}

	// One right at a time, then the whole map.
	ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{"shareWith/`+acct(mbTwo)+`/mayDelete":true}}},"s"]`)
	if got := svc.Rights(mbTwo, mbOne, h.Inbox()); got.String() != "lrsx" {
		t.Fatalf("after one right %q", got)
	}
	ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{"shareWith":null}}},"s"]`)
	if got := svc.Rights(mbTwo, mbOne, h.Inbox()); got != 0 {
		t.Fatalf("after null %q", got)
	}

	for name, patch := range map[string]string{
		"a shared mailbox":   `"shareWith/` + acct(mbTeam) + `":{"mayReadItems":true}`,
		"the owner":          `"shareWith/` + acct(mbOne) + `":{"mayReadItems":true}`,
		"another tenant":     `"shareWith/` + acct(mbElse) + `":{"mayReadItems":true}`,
		"an unknown right":   `"shareWith/` + acct(mbTwo) + `":{"mayFly":true}`,
		"not booleans":       `"shareWith/` + acct(mbTwo) + `":{"mayReadItems":1}`,
		"not an object":      `"shareWith":[]`,
		"an unknown one":     `"shareWith/` + acct(mbTwo) + `/mayFly":true`,
		"too deep a pointer": `"shareWith/` + acct(mbTwo) + `/mayReadItems/x":true`,
	} {
		rs := ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{`+patch+`}}},"s"]`)
		nu, _ := args(t, rs, 0, "Mailbox/set")["notUpdated"].(map[string]any)
		if nu[inbox] == nil {
			t.Errorf("%s: accepted: %v", name, rs[0])
		}
	}
	if g := svc.Grants(mbOne, h.Inbox()); len(g) != 0 {
		t.Fatalf("a refused change was kept: %v", g)
	}
}

// TestShareWithContraryRights: mayRename and mayDelete are one right (IMAP's "x"), so one true and the other false is
// refused, in a whole object, in the whole map and as two single rights, every time and whatever their order; both the
// same, or one alone, is taken.
func TestShareWithContraryRights(t *testing.T) {
	ts, svc := newSharingServer(t)
	h := ts.handle(t, mbOne)
	inbox, two := mailboxID(h.Inbox()), acct(mbTwo)
	set := func(patch string) (map[string]any, bool) {
		t.Helper()
		rs := ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{`+patch+`}}},"s"]`)
		nu, _ := args(t, rs, 0, "Mailbox/set")["notUpdated"].(map[string]any)
		se, refused := nu[inbox].(map[string]any)
		return se, refused
	}
	if se, refused := set(`"shareWith/` + two + `":{"mayReadItems":true}`); refused {
		t.Fatalf("%v", se)
	}
	for _, patch := range []string{
		`"shareWith/` + two + `":{"mayReadItems":true,"mayRename":true,"mayDelete":false}`,
		`"shareWith/` + two + `":{"mayReadItems":true,"mayDelete":true,"mayRename":false}`,
		`"shareWith":{"` + two + `":{"mayRename":true,"mayDelete":false}}`,
		`"shareWith/` + two + `/mayRename":true,"shareWith/` + two + `/mayDelete":false`,
		`"shareWith/` + two + `/mayRename":false,"shareWith/` + two + `/mayDelete":true`,
	} {
		for range 20 { // a map's order differs from one reading to the next
			se, refused := set(patch)
			if !refused || se["type"] != "invalidProperties" || !slices.Equal(se["properties"].([]any), []any{"shareWith"}) {
				t.Fatalf("%s: %v", patch, se)
			}
		}
		if got := svc.Rights(mbTwo, mbOne, h.Inbox()); got.String() != "lr" {
			t.Fatalf("%s: rights %q", patch, got)
		}
	}
	for _, c := range []struct{ patch, want string }{
		{`"shareWith/` + two + `":{"mayReadItems":true,"mayRename":true,"mayDelete":true}`, "lrx"},
		{`"shareWith/` + two + `/mayRename":false`, "lr"},
		{`"shareWith/` + two + `/mayRename":true,"shareWith/` + two + `/mayDelete":true,"shareWith/` + two + `/maySetSeen":true`, "lrsx"},
		{`"shareWith/` + two + `":{"mayReadItems":true,"mayRename":false,"mayDelete":false}`, "lr"},
	} {
		if se, refused := set(c.patch); refused {
			t.Fatalf("%s: %v", c.patch, se)
		}
		if got := svc.Rights(mbTwo, mbOne, h.Inbox()); got.String() != c.want {
			t.Fatalf("%s: rights %q, want %q", c.patch, got, c.want)
		}
	}
}

// widerDir is sharingDir with a third mailbox that can log in.
type widerDir struct{ sharingDir }

var mbThree = acl.Principal{Address: "three@example.com", Mailbox: store.Mailbox{Tenant: mbOne.Tenant, ID: "77777777-7777-4777-8777-777777777777"}}

func (d widerDir) PrincipalIn(tenant, a string) (acl.Principal, bool) {
	if a == mbThree.Address && tenant == mbThree.Mailbox.Tenant {
		return mbThree, true
	}
	return d.sharingDir.PrincipalIn(tenant, a)
}

func (d widerDir) Principals(tenant string) []acl.Principal {
	out := d.sharingDir.Principals(tenant)
	if tenant == mbThree.Mailbox.Tenant {
		out = append(out, mbThree)
	}
	return out
}

// TestShareWithClearsARightOfADeletedMailbox: a folder that holds a right of a mailbox deleted since (gone@ is in no
// directory, and shareWith does not show it) is cleared by shareWith null, and another folder is set by a whole new
// map. The stored file is without the deleted mailbox afterwards.
func TestShareWithClearsARightOfADeletedMailbox(t *testing.T) {
	ts, svc := newSharingServer(t)
	h := ts.handle(t, mbOne)
	work, err := h.CreateFolder("Work")
	if err != nil {
		t.Fatal(err)
	}
	inbox := mailboxID(h.Inbox())
	doc := `{"version":1,"folders":{"` + h.Inbox() + `":{"gone@example.com":"lr","` + userTwo + `":"lr"},"` + work.ID + `":{"gone@example.com":"lr"}}}`
	if err := ts.store.WriteSetting(mbOne, acl.LegacySettingName, []byte(doc)); err != nil {
		t.Fatal(err)
	}
	rs := ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{"shareWith":null},"`+mailboxID(work.ID)+`":{"shareWith":{"`+acct(mbTwo)+`":{"mayReadItems":true}}}}},"s"]`)
	if up, _ := args(t, rs, 0, "Mailbox/set")["updated"].(map[string]any); len(up) != 2 {
		t.Fatalf("%v", rs[0])
	}
	if g := svc.Grants(mbOne, h.Inbox()); len(g) != 0 {
		t.Fatalf("inbox after null: %v", g)
	}
	if g := svc.Grants(mbOne, work.ID); len(g) != 1 || g[userTwo] == 0 {
		t.Fatalf("work after a whole map: %v", g)
	}
	data, err := ts.store.ReadSetting(mbOne, acl.SettingName)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "@") || !strings.Contains(string(data), mbTwo.ID) {
		t.Fatalf("stored: %s", data)
	}
}

// TestShareWithIsAllOrNothing: a folder one grant short of the most it may have gets two more in one update. The
// second is one too many, so the first is not written either.
func TestShareWithIsAllOrNothing(t *testing.T) {
	ts := newTestServer(t, nil)
	svc, err := acl.New(ts.store, widerDir{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts.SetSharing(svc)
	h := ts.handle(t, mbOne)
	inbox := mailboxID(h.Inbox())
	var held []string
	for i := 1; i < acl.MaxGrantsPerFolder; i++ {
		held = append(held, fmt.Sprintf(`"aaaaaaaa-aaaa-4aaa-8aaa-%012x":"lr"`, i)) // store ids of no mailbox
	}
	before := `{"version":2,"folders":{"` + h.Inbox() + `":{` + strings.Join(held, ",") + `}}}`
	if err := ts.store.WriteSetting(mbOne, acl.SettingName, []byte(before)); err != nil {
		t.Fatal(err)
	}
	one, other := `"shareWith/`+acct(mbTwo)+`":{"mayReadItems":true}`, `"shareWith/`+acct(mbThree.Mailbox)+`":{"mayReadItems":true}`
	rs := ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{`+one+`,`+other+`}}},"s"]`)
	nu, _ := args(t, rs, 0, "Mailbox/set")["notUpdated"].(map[string]any)
	if se, _ := nu[inbox].(map[string]any); se["type"] != "invalidProperties" {
		t.Fatalf("two over the limit: %v", rs[0])
	}
	if g := svc.Grants(mbOne, h.Inbox()); len(g) != 0 || g[userTwo] != 0 || g[mbThree.Address] != 0 {
		t.Fatalf("part of a refused change was kept: %d grants, two %q, three %q", len(g), g[userTwo], g[mbThree.Address])
	}
	if data, err := ts.store.ReadSetting(mbOne, acl.SettingName); err != nil || string(data) != before {
		t.Fatalf("a refused change was written: %s %v", data, err)
	}
	// One of them alone fits.
	rs = ts.mail(t, `["Mailbox/set",{"accountId":"`+acct(mbOne)+`","update":{"`+inbox+`":{`+one+`}}},"s"]`)
	if g := svc.Grants(mbOne, h.Inbox()); g[userTwo] != acl.Lookup|acl.Read {
		t.Fatalf("one more: %v", rs[0])
	}
}
