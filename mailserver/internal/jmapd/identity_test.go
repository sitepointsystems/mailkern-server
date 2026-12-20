// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
)

// identityCall runs JMAP calls with the submission capability as one of the two test users.
func identityCall(t *testing.T, ts *testServer, user, pass, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+calls+`]}`, user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// #794: Identity/set changes an identity's display name and signatures. They are kept in the mailbox, the state
// follows them, a stale ifInState is refused, null puts the empty string back, and the update is logged without
// its text.
func TestIdentitySignatures(t *testing.T) {
	ts, _ := submitServer(t)
	id := acct(mbOne)
	html := `<p style="font-family:Arial">Best regards,<br><b>One</b></p><a href="https://example.com">example.com</a><img src="data:image/png;base64,iVBORw0KGgo=" alt="logo">`
	rs := identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+id+`","ifInState":"1","update":{"i1":{"name":"One Person","textSignature":"Best regards,\nOne","htmlSignature":`+jsonString(html)+`,"email":"`+userOne+`","replyTo":null,"mayDelete":false}}},"s"],`+
		`["Identity/get",{"accountId":"`+id+`"},"g"],["Identity/changes",{"accountId":"`+id+`","sinceState":"1"},"c"]`)
	s := args(t, rs, 0, "Identity/set")
	if _, ok := s["updated"].(map[string]any)["i1"]; !ok || s["oldState"] != "1" || s["newState"] == "1" || s["notUpdated"] != nil {
		t.Fatalf("%v", s)
	}
	g := args(t, rs, 1, "Identity/get")
	one := g["list"].([]any)[0].(map[string]any)
	if one["name"] != "One Person" || one["textSignature"] != "Best regards,\nOne" || one["htmlSignature"] != html || one["email"] != userOne || g["state"] != s["newState"] {
		t.Fatalf("%v", g)
	}
	if errType(t, rs, 2) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs[2])
	}
	state := s["newState"].(string)
	if got := ts.ownPushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"Identity"})["Identity"]; got != state {
		t.Fatalf("push state %q, Identity/get %q", got, state)
	}
	logs := ts.logs.String()
	if !strings.Contains(logs, "jmap identity updated") || !strings.Contains(logs, "htmlSignature,name,textSignature") || strings.Contains(logs, "Best regards") {
		t.Fatalf("the log: %s", logs)
	}

	// Kept in the mailbox: a server on the same store reads them.
	again, err := New(ts.cfg, ts.auth, ts.store, ts.log)
	if err != nil {
		t.Fatal(err)
	}
	set, _ := again.loadIdentities(mbOne)
	if set["i1"].HTMLSignature != html {
		t.Fatalf("%+v", set)
	}

	// A stale state is refused; an update to the same values changes nothing; null empties a property.
	rs = identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+id+`","ifInState":"1","update":{"i1":{"name":"x"}}},"s"],`+
		`["Identity/set",{"accountId":"`+id+`","update":{"i1":{"name":"One Person"}}},"s2"],`+
		`["Identity/set",{"accountId":"`+id+`","ifInState":"`+state+`","update":{"i1":{"htmlSignature":null,"textSignature":null}}},"s3"],`+
		`["Identity/get",{"accountId":"`+id+`","properties":["name","htmlSignature","textSignature"]},"g"]`)
	if errType(t, rs, 0) != "stateMismatch" {
		t.Fatalf("%v", rs[0])
	}
	if s2 := args(t, rs, 1, "Identity/set"); s2["newState"] != state {
		t.Fatalf("an update to the same values moved the state: %v", s2)
	}
	s3 := args(t, rs, 2, "Identity/set")
	one = args(t, rs, 3, "Identity/get")["list"].([]any)[0].(map[string]any)
	if s3["newState"] == state || one["name"] != "One Person" || one["htmlSignature"] != "" || one["textSignature"] != "" {
		t.Fatalf("%v %v", s3, one)
	}
	// Every property back to empty: the setting is gone from the file and the state is the alias list's again.
	rs = identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+id+`","update":{"i1":{"name":""}}},"s"]`)
	if s := args(t, rs, 0, "Identity/set"); s["newState"] != "1" {
		t.Fatalf("%v", s)
	}
}

// The limits and the refusals: wrong types, sizes, control characters, active HTML, and every property but the
// three an owner sets.
func TestIdentitySetRefusals(t *testing.T) {
	ts, _ := submitServer(t)
	id := acct(mbOne)
	cases := map[string]struct{ patch, typ string }{
		"number":       {`{"name":5}`, "invalidProperties"},
		"control":      {`{"name":"a\u0007b"}`, "invalidProperties"},
		"newline name": {`{"name":"a\nb"}`, "invalidProperties"},
		"long name":    {`{"name":"` + strings.Repeat("n", maxIdentityName+1) + `"}`, "tooLarge"},
		"long text":    {`{"textSignature":"` + strings.Repeat("t", maxTextSignature+1) + `"}`, "tooLarge"},
		"long html":    {`{"htmlSignature":"` + strings.Repeat("h", maxHTMLSignature+1) + `"}`, "tooLarge"},
		"nul":          {`{"textSignature":"a\u0000b"}`, "invalidProperties"},
		"script":       {`{"htmlSignature":"<p>x</p><SCRIPT>alert(1)</script>"}`, "invalidProperties"},
		"iframe":       {`{"htmlSignature":"< iframe src=x>"}`, "invalidProperties"},
		"form":         {`{"htmlSignature":"<form action=x><input></form>"}`, "invalidProperties"},
		"meta":         {`{"htmlSignature":"<meta http-equiv=refresh content=0>"}`, "invalidProperties"},
		"handler":      {`{"htmlSignature":"<img src=x onerror=alert(1)>"}`, "invalidProperties"},
		"handler2":     {`{"htmlSignature":"<svg/onload=alert(1)>"}`, "invalidProperties"},
		"js url":       {`{"htmlSignature":"<a href=\"JaVaScRiPt:alert(1)\">x</a>"}`, "invalidProperties"},
		"tab in js":    {`{"htmlSignature":"<a href=\"java&#x09;script:alert(1)\">x</a>"}`, "invalidProperties"},
		"entity js":    {`{"htmlSignature":"<a href=\"&#106;avascript&#58;alert(1)\">x</a>"}`, "invalidProperties"},
		"vbscript":     {`{"htmlSignature":"<a href=\"vbscript:x\">x</a>"}`, "invalidProperties"},
		"data html":    {`{"htmlSignature":"<a href=\"data:text/html;base64,PHNjcmlwdD4=\">x</a>"}`, "invalidProperties"},
		"encoded tag":  {`{"htmlSignature":"&lt;script&gt;alert(1)&lt;/script&gt;"}`, "invalidProperties"},
		"email":        {`{"email":"other@example.com"}`, "invalidProperties"},
		"bcc":          {`{"bcc":[{"email":"x@example.com"}]}`, "invalidProperties"},
		"replyTo":      {`{"replyTo":[{"email":"x@example.com"}]}`, "invalidProperties"},
		"mayDelete":    {`{"mayDelete":true}`, "invalidProperties"},
		"id":           {`{"id":"i2"}`, "invalidProperties"},
		"unknown":      {`{"colour":"red"}`, "invalidProperties"},
	}
	for name, c := range cases {
		rs := identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+id+`","update":{"i1":`+c.patch+`}},"s"]`)
		s := args(t, rs, 0, "Identity/set")
		nu, _ := s["notUpdated"].(map[string]any)
		e, _ := nu["i1"].(map[string]any)
		if e == nil || e["type"] != c.typ || s["newState"] != "1" {
			t.Errorf("%s: %v", name, s)
		}
	}
	// A refused property refuses the whole update of that identity: the name given beside it is not kept.
	rs := identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+id+`","update":{"i1":{"name":"kept?","email":"other@example.com"}}},"s"],["Identity/get",{"accountId":"`+id+`"},"g"]`)
	if one := args(t, rs, 1, "Identity/get")["list"].([]any)[0].(map[string]any); one["name"] != "" {
		t.Fatalf("%v", one)
	}
	// Plain formatting passes, and "on" in text or in a word is not an event handler.
	for _, ok := range []string{`<div>Call me on Monday = soon</div>`, `<p class="contact">Phone</p>`, `<table><tr><td style="color:#333">x</td></tr></table>`, `<a href="mailto:one@example.com">mail</a>`} {
		if why := activeHTML(ok); why != "" {
			t.Errorf("%s refused: %s", ok, why)
		}
	}
}

// The identities are the account's own: one account's signatures are not another's, an alias's identity takes a
// signature of its own, another account's id is notFound and another accountId is accountNotFound. A setting for an
// alias that is gone is dropped on the next write.
func TestIdentitySignaturesStayInTheirAccount(t *testing.T) {
	ts, _ := submitServer(t)
	one, two := acct(mbOne), acct(mbTwo)
	g := args(t, identityCall(t, ts, userTwo, passTwo, `["Identity/get",{"accountId":"`+two+`"},"g"]`), 0, "Identity/get")
	alias := g["list"].([]any)[1].(map[string]any)["id"].(string)
	rs := identityCall(t, ts, userTwo, passTwo, `["Identity/set",{"accountId":"`+two+`","update":{"i1":{"textSignature":"two"},"`+alias+`":{"textSignature":"hello desk"}}},"s"],`+
		`["Identity/get",{"accountId":"`+two+`"},"g"],["Identity/set",{"accountId":"`+one+`","update":{"i1":{"name":"x"}}},"x"]`)
	if s := args(t, rs, 0, "Identity/set"); len(s["updated"].(map[string]any)) != 2 {
		t.Fatalf("%v", s)
	}
	list := args(t, rs, 1, "Identity/get")["list"].([]any)
	if list[0].(map[string]any)["textSignature"] != "two" || list[1].(map[string]any)["textSignature"] != "hello desk" || list[2].(map[string]any)["textSignature"] != "" {
		t.Fatalf("%v", list)
	}
	if errType(t, rs, 2) != "accountNotFound" {
		t.Fatalf("%v", rs[2])
	}
	rs = identityCall(t, ts, userOne, passOne, `["Identity/get",{"accountId":"`+one+`"},"g"],["Identity/set",{"accountId":"`+one+`","update":{"`+alias+`":{"name":"x"}}},"s"]`)
	if g := args(t, rs, 0, "Identity/get"); g["list"].([]any)[0].(map[string]any)["textSignature"] != "" || g["state"] != "1" {
		t.Fatalf("one account sees another's signature: %v", g)
	}
	if s := args(t, rs, 1, "Identity/set"); s["notUpdated"].(map[string]any)[alias].(map[string]any)["type"] != "notFound" {
		t.Fatalf("%v", s)
	}
	// The alias is removed: its setting is not shown, and the next write drops it.
	fewer := Account{Address: userTwo, Mailbox: mbTwo}
	if err := ts.saveIdentities(fewer, map[string]identitySetting{"i1": {TextSignature: "two"}, alias: {TextSignature: "hello desk"}}); err != nil {
		t.Fatal(err)
	}
	if set, _ := ts.loadIdentities(mbTwo); len(set) != 1 || set["i1"].TextSignature != "two" {
		t.Fatalf("%+v", set)
	}
}

// Any update object: patchIdentity never panics, and what it keeps is within the limits and free of active HTML.
func FuzzIdentityPatch(f *testing.F) {
	f.Add(`{"name":"One","htmlSignature":"<p>x</p>"}`)
	f.Add(`{"htmlSignature":"<a href=\"java&#x09;script:x\">"}`)
	f.Add(`{"email":"one@example.com","replyTo":null,"mayDelete":false,"textSignature":null}`)
	ident := accountIdentity{id: identityID, email: userOne}
	f.Fuzz(func(t *testing.T, patch string) {
		var p map[string]json.RawMessage
		if json.Unmarshal([]byte(patch), &p) != nil {
			return
		}
		next, _, se := patchIdentity(ident, identitySetting{}, p, func() map[string]string { return nil })
		if se != nil {
			return
		}
		if len(next.Name) > maxIdentityName || len(next.TextSignature) > maxTextSignature || len(next.HTMLSignature) > maxHTMLSignature || activeHTML(next.HTMLSignature) != "" {
			t.Fatalf("kept %+v", next)
		}
	})
}

// #968: mailkern:sendsFor names the mailbox a delegated Identity sends for (null for the account's own), and
// mailkern:accountId its accountId while it is an account of the session; the same in a shared account's list; both
// come with properties filtering; Identity/set accepts them only with the value they have.
func TestIdentitySendsFor(t *testing.T) {
	ts, svc := newSharingServer(t)
	mine, team := acct(mbOne), acct(mbTeam)
	teamID, twoID := delegatedIdentityID("team@example.com"), delegatedIdentityID(userTwo)
	byID := func(g map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, i := range g["list"].([]any) {
			out[i.(map[string]any)["id"].(string)] = i.(map[string]any)
		}
		return out
	}
	get := func(account, props string) map[string]map[string]any {
		t.Helper()
		return byID(args(t, identityCall(t, ts, userOne, passOne, `["Identity/get",{"accountId":"`+account+`"`+props+`},"g"]`), 0, "Identity/get"))
	}

	// all properties: the own identity has both null, the shared mailbox both set
	ids := get(mine, "")
	own, d := ids["i1"], ids[teamID]
	if v, ok := own[propSendsFor]; !ok || v != nil {
		t.Fatalf("own sendsFor: %v", own)
	}
	if v, ok := own[propSendsForAccount]; !ok || v != nil {
		t.Fatalf("own accountId: %v", own)
	}
	if d[propSendsFor] != "team@example.com" || d[propSendsForAccount] != team {
		t.Fatalf("delegated: %v", d)
	}
	// the shared account's list is the session's own, with the same marks
	if s := get(team, ""); asJSON(s[teamID]) != asJSON(d) || s["i1"][propSendsFor] != nil {
		t.Fatalf("in the shared account: %v", s)
	}

	// properties filtering: only those asked for, and id
	ids = get(mine, `,"properties":["mailkern:sendsFor"]`)
	if len(ids[teamID]) != 2 || ids[teamID][propSendsFor] != "team@example.com" || len(ids["i1"]) != 2 {
		t.Fatalf("filtered: %v", ids)
	}
	if _, ok := ids[teamID][propSendsForAccount]; ok {
		t.Fatalf("accountId not asked for: %v", ids[teamID])
	}
	ids = get(mine, `,"properties":["email","mailkern:accountId"]`)
	if len(ids[teamID]) != 3 || ids[teamID][propSendsForAccount] != team || ids[teamID]["email"] != "team@example.com" {
		t.Fatalf("filtered: %v", ids)
	}

	// "p" on two@'s Inbox alone: an Identity that sends for two@, but no account of the session, so no accountId;
	// with "l" as well it is one
	two := ts.handle(t, mbTwo)
	if err := svc.Grant(mbTwo, two.Inbox(), userOne, acl.Post); err != nil {
		t.Fatal(err)
	}
	if d := get(mine, "")[twoID]; d[propSendsFor] != userTwo || d[propSendsForAccount] != nil {
		t.Fatalf("p alone: %v", d)
	}
	if err := svc.Grant(mbTwo, two.Inbox(), userOne, acl.Post|acl.Lookup); err != nil {
		t.Fatal(err)
	}
	if d := get(mine, "")[twoID]; d[propSendsFor] != userTwo || d[propSendsForAccount] != acct(mbTwo) {
		t.Fatalf("p and l: %v", d)
	}

	// Identity/set: the values they have pass, any other is invalidProperties
	rs := identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+mine+`","update":{`+
		`"`+teamID+`":{"name":"Team desk","mailkern:sendsFor":"team@example.com","mailkern:accountId":"`+team+`"},`+
		`"i1":{"mailkern:sendsFor":null,"mailkern:accountId":null}}},"s"],`+
		`["Identity/set",{"accountId":"`+mine+`","update":{`+
		`"`+teamID+`":{"mailkern:sendsFor":"other@example.com"},"`+twoID+`":{"mailkern:accountId":"`+team+`"},"i1":{"mailkern:sendsFor":"team@example.com"}}},"s2"]`)
	if s := args(t, rs, 0, "Identity/set"); s["notUpdated"] != nil || len(s["updated"].(map[string]any)) != 2 {
		t.Fatalf("the same values: %v", s)
	}
	nu := args(t, rs, 1, "Identity/set")["notUpdated"].(map[string]any)
	for _, id := range []string{teamID, twoID, "i1"} {
		if e, _ := nu[id].(map[string]any); e == nil || e["type"] != "invalidProperties" {
			t.Errorf("%s: %v", id, nu[id])
		}
	}
	if d := get(mine, "")[teamID]; d["name"] != "Team desk" {
		t.Fatalf("%v", d)
	}
}

// A setting that cannot be read is taken as none: the account still reads its identities and sends.
func TestIdentitySettingDamaged(t *testing.T) {
	ts, _ := submitServer(t)
	ts.handle(t, mbOne)
	if err := ts.store.WriteSetting(mbOne, identitiesSetting, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	g := args(t, identityCall(t, ts, userOne, passOne, `["Identity/get",{"accountId":"`+acct(mbOne)+`"},"g"]`), 0, "Identity/get")
	if g["state"] != "1" || len(g["list"].([]any)) != 1 || !strings.Contains(ts.logs.String(), "jmap identity settings unreadable") {
		t.Fatalf("%v", g)
	}
	s := args(t, identityCall(t, ts, userOne, passOne, `["Identity/set",{"accountId":"`+acct(mbOne)+`","update":{"i1":{"name":"One"}}},"s"]`), 0, "Identity/set")
	if s["newState"] == "1" {
		t.Fatalf("%v", s)
	}
}
