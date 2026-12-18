// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// mapResolver is the directory of the redirect checks.
type mapResolver map[string]store.Mailbox

func (m mapResolver) Resolve(a string) (store.Mailbox, bool) {
	mb, ok := m[strings.ToLower(a)]
	return mb, ok
}

var otherTenant = store.Mailbox{Tenant: "99999999-9999-4999-8999-999999999999", ID: "88888888-8888-4888-8888-888888888888"}

func sieveServer(t *testing.T) *testServer {
	t.Helper()
	ts := newTestServer(t, nil)
	ts.SetRecipients(mapResolver{userOne: mbOne, userTwo: mbTwo, "outside@example.net": otherTenant})
	return ts
}

// sieveCall runs JMAP calls with the sieve capability as a test user.
func sieveCall(t *testing.T, ts *testServer, user, pass, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:sieve"],"methodCalls":[`+calls+`]}`, user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// upload uploads a script as one@ and answers its blob id.
func (ts *testServer) uploadScript(t *testing.T, script string) string {
	t.Helper()
	r := ts.uploadAs(t, userOne, passOne, acct(mbOne), script, "application/sieve")
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return r.json(t)["blobId"].(string)
}

const rulesScript = `require ["fileinto","imap4flags"];
# rule 1: invoices
if address :domain :is "from" "example.net" { fileinto :flags "\\Seen" "Bills"; stop; }
`

// #835: a script is uploaded, validated, created and activated in one call, read back with its blob, changed,
// queried, and destroyed once deactivated; each change is logged without the script's text, kept in the mailbox,
// and the state and push follow.
func TestSieveScriptLifecycle(t *testing.T) {
	ts := sieveServer(t)
	a := acct(mbOne)
	blob := ts.uploadScript(t, rulesScript)
	rs := sieveCall(t, ts, userOne, passOne, `["SieveScript/validate",{"accountId":"`+a+`","blobId":"`+blob+`"},"v"],`+
		`["SieveScript/set",{"accountId":"`+a+`","ifInState":"0","create":{"r":{"name":"Rules","blobId":"`+blob+`"}},"onSuccessActivateScript":"#r"},"s"],`+
		`["SieveScript/get",{"accountId":"`+a+`"},"g"],`+
		`["SieveScript/changes",{"accountId":"`+a+`","sinceState":"0"},"c"]`)
	if v := args(t, rs, 0, "SieveScript/validate"); v["error"] != nil {
		t.Fatalf("%v", v)
	}
	s := args(t, rs, 1, "SieveScript/set")
	made, _ := s["created"].(map[string]any)["r"].(map[string]any)
	id, _ := made["id"].(string)
	if id == "" || made["isActive"] != true || made["blobId"] != sieve.BlobID(rulesScript) || s["oldState"] != "0" || s["newState"] != "1" {
		t.Fatalf("%v", s)
	}
	g := args(t, rs, 2, "SieveScript/get")
	list := g["list"].([]any)
	if len(list) != 1 || g["state"] != "1" {
		t.Fatalf("%v", g)
	}
	got := list[0].(map[string]any)
	if got["id"] != id || got["name"] != "Rules" || got["isActive"] != true || got["blobId"] != made["blobId"] {
		t.Fatalf("%v", got)
	}
	if c := args(t, rs, 3, "SieveScript/changes"); jsonOf(t, c["created"]) != `["`+id+`"]` || c["newState"] != "1" {
		t.Fatalf("%v", c)
	}
	// the script's blob downloads, to one@ only
	if r := ts.call(t, http.MethodGet, downloadPath(a, made["blobId"].(string), "rules.sieve", "application/sieve"), "", userOne, passOne, nil); r.status != 200 || string(r.body) != rulesScript {
		t.Fatalf("%d %q", r.status, r.body)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(acct(mbTwo), made["blobId"].(string), "rules.sieve", ""), "", userTwo, passTwo, nil); r.status != 404 {
		t.Fatalf("two@ downloaded one@'s script: %d", r.status)
	}
	// kept in the mailbox, active, for the delivery
	sc, err := sieve.Load(ts.store, mbOne)
	if active, ok := sc.ActiveScript(); err != nil || !ok || active.Content != rulesScript {
		t.Fatalf("%+v %v", sc, err)
	}
	if got := ts.ownPushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"SieveScript"})["SieveScript"]; got != "1" {
		t.Fatalf("push state %q", got)
	}

	// a second script, a rename and new content, a query, and the active script refusing to be destroyed
	blob2 := ts.uploadScript(t, "keep;")
	newer := "require \"fileinto\";\r\nfileinto \"Archive\";\r\n"
	blob3 := ts.uploadScript(t, newer)
	rs = sieveCall(t, ts, userOne, passOne, `["SieveScript/set",{"accountId":"`+a+`","create":{"k":{"blobId":"`+blob2+`"}},"update":{"`+id+`":{"name":"Mail rules","blobId":"`+blob3+`"}},"destroy":["`+id+`"]},"s"],`+
		`["SieveScript/query",{"accountId":"`+a+`","filter":{"isActive":true},"calculateTotal":true},"q"],`+
		`["SieveScript/query",{"accountId":"`+a+`","sort":[{"property":"name","isAscending":false}]},"q2"],`+
		`["SieveScript/changes",{"accountId":"`+a+`","sinceState":"1"},"c"]`)
	s = args(t, rs, 0, "SieveScript/set")
	k, _ := s["created"].(map[string]any)["k"].(map[string]any)
	if nd, _ := s["notDestroyed"].(map[string]any)[id].(map[string]any); k["name"] != "Script 2" || k["isActive"] != false || nd["type"] != "sieveIsActive" {
		t.Fatalf("%v", s)
	}
	if up := s["updated"].(map[string]any)[id].(map[string]any); up["blobId"] != sieve.BlobID(newer) {
		t.Fatalf("%v", s)
	}
	if q := args(t, rs, 1, "SieveScript/query"); jsonOf(t, q["ids"]) != `["`+id+`"]` || q["total"] != float64(1) {
		t.Fatalf("%v", q)
	}
	if q := args(t, rs, 2, "SieveScript/query"); jsonOf(t, q["ids"]) != `["`+k["id"].(string)+`","`+id+`"]` {
		t.Fatalf("%v", q)
	}
	if c := args(t, rs, 3, "SieveScript/changes"); jsonOf(t, c["created"]) != `["`+k["id"].(string)+`"]` || jsonOf(t, c["updated"]) != `["`+id+`"]` {
		t.Fatalf("%v", c)
	}

	// deactivated, it can be destroyed; activating the other reports both
	rs = sieveCall(t, ts, userOne, passOne, `["SieveScript/set",{"accountId":"`+a+`","onSuccessActivateScript":"`+k["id"].(string)+`"},"s"],`+
		`["SieveScript/set",{"accountId":"`+a+`","destroy":["`+id+`"],"onSuccessDeactivateScript":true},"s2"],`+
		`["SieveScript/set",{"accountId":"`+a+`","destroy":["`+id+`"]},"s3"],`+
		`["SieveScript/changes",{"accountId":"`+a+`","sinceState":"2"},"c"]`)
	if s := args(t, rs, 0, "SieveScript/set"); jsonOf(t, path(s, "updated", id)) != `{"isActive":false}` || jsonOf(t, path(s, "updated", k["id"].(string))) != `{"isActive":true}` {
		t.Fatalf("%v", s)
	}
	if s := args(t, rs, 1, "SieveScript/set"); s["notDestroyed"] != nil {
		t.Fatalf("the active script could still not be destroyed: %v", s)
	}
	if s := args(t, rs, 2, "SieveScript/set"); s["destroyed"] != nil || s["notDestroyed"] == nil {
		t.Fatalf("%v", s)
	}
	// k was active when s2 destroyed id, and s2 deactivated k
	if c := args(t, rs, 3, "SieveScript/changes"); jsonOf(t, c["destroyed"]) != `["`+id+`"]` {
		t.Fatalf("%v", c)
	}
	if sc, _ := sieve.Load(ts.store, mbOne); sc.Active != "" || len(sc.List) != 1 {
		t.Fatalf("%+v", sc)
	}
	logs := ts.logs.String()
	for _, want := range []string{"jmap sieve script created", "jmap sieve script updated", "jmap sieve script destroyed", "jmap sieve script activated", "jmap sieve script deactivated"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("no %q in %s", want, logs)
		}
	}
	if strings.Contains(logs, "fileinto") || strings.Contains(logs, "example.net") {
		t.Fatalf("the log holds the script: %s", logs)
	}
	// a state the setting no longer knows, or not one at all
	rs = sieveCall(t, ts, userOne, passOne, `["SieveScript/changes",{"accountId":"`+a+`","sinceState":"99"},"c"],["SieveScript/changes",{"accountId":"`+a+`","sinceState":"x"},"c2"],`+
		`["SieveScript/queryChanges",{"accountId":"`+a+`","sinceQueryState":"1"},"qc"],["SieveScript/set",{"accountId":"`+a+`","ifInState":"1","destroy":[]},"s"]`)
	if errType(t, rs, 0) != "cannotCalculateChanges" || errType(t, rs, 1) != "cannotCalculateChanges" || errType(t, rs, 2) != "cannotCalculateChanges" || errType(t, rs, 3) != "stateMismatch" {
		t.Fatalf("%v", rs)
	}
}

// A script that cannot be used is refused with invalidSieve, the line and the reason; so is a redirect outside the
// tenant. Nothing is stored.
func TestSieveScriptValidation(t *testing.T) {
	ts := sieveServer(t)
	a := acct(mbOne)
	for _, c := range []struct{ script, want string }{
		{"keep;\nfileinto \"x\";", `line 2: fileinto needs require \"fileinto\"`},
		{`redirect "outside@example.net";`, `redirect to outside@example.net: a rule forwards only to an address of the same organisation.`},
		{`redirect "unknown@example.com";`, `redirect to unknown@example.com`},
		{`vacation "Away";`, `vacation is not supported here`},
	} {
		blob := ts.uploadScript(t, c.script)
		rs := sieveCall(t, ts, userOne, passOne, `["SieveScript/validate",{"accountId":"`+a+`","blobId":"`+blob+`"},"v"],`+
			`["SieveScript/set",{"accountId":"`+a+`","create":{"r":{"name":"x","blobId":"`+blob+`"}},"onSuccessActivateScript":"#r"},"s"]`)
		v := args(t, rs, 0, "SieveScript/validate")
		if e, _ := v["error"].(map[string]any); e["type"] != "invalidSieve" || !strings.Contains(jsonOf(t, e["description"]), c.want) {
			t.Errorf("%q: %v", c.script, v)
		}
		s := args(t, rs, 1, "SieveScript/set")
		if e := s["notCreated"].(map[string]any)["r"].(map[string]any); e["type"] != "invalidSieve" || s["newState"] != "0" {
			t.Errorf("%q: %v", c.script, s)
		}
	}
	// a redirect to a mailbox of the same tenant is fine
	blob := ts.uploadScript(t, `redirect "Two@Example.com";`)
	if v := args(t, sieveCall(t, ts, userOne, passOne, `["SieveScript/validate",{"accountId":"`+a+`","blobId":"`+blob+`"},"v"]`), 0, "SieveScript/validate"); v["error"] != nil {
		t.Fatalf("%v", v)
	}
	// without a directory no redirect is accepted
	bare := newTestServer(t, nil)
	r := bare.uploadAs(t, userOne, passOne, a, `redirect "two@example.com";`, "application/sieve")
	b := r.json(t)["blobId"].(string)
	if v := args(t, sieveCall(t, bare, userOne, passOne, `["SieveScript/validate",{"accountId":"`+a+`","blobId":"`+b+`"},"v"]`), 0, "SieveScript/validate"); !strings.Contains(jsonOf(t, v["error"]), "redirect is not available") {
		t.Fatalf("%v", v)
	}
	// a blob that is not there
	if v := args(t, sieveCall(t, ts, userOne, passOne, `["SieveScript/validate",{"accountId":"`+a+`","blobId":"U00000000000000000000000000000000"},"v"]`), 0, "SieveScript/validate"); !strings.Contains(jsonOf(t, v["error"]), "blobNotFound") {
		t.Fatalf("%v", v)
	}
}

// The limits and the properties: names unique and checked, isActive the server's, at most sieve.MaxScripts scripts,
// a script at most sieve.MaxScriptSize bytes.
func TestSieveScriptLimits(t *testing.T) {
	ts := sieveServer(t)
	a := acct(mbOne)
	blob := ts.uploadScript(t, "keep;")
	big := ts.uploadScript(t, "keep;"+strings.Repeat(" ", sieve.MaxScriptSize))
	rs := sieveCall(t, ts, userOne, passOne, `["SieveScript/set",{"accountId":"`+a+`","create":{`+
		`"a":{"name":"Same","blobId":"`+blob+`"},`+
		`"b":{"name":"Same","blobId":"`+blob+`"},`+
		`"c":{"name":"Active","blobId":"`+blob+`","isActive":true},`+
		`"d":{"name":"Other","blobId":"`+blob+`","content":"keep;"},`+
		`"e":{"name":"`+strings.Repeat("n", sieve.MaxScriptName+1)+`","blobId":"`+blob+`"},`+
		`"f":{"name":"\u0007bell","blobId":"`+blob+`"},`+
		`"g":{"name":"Big","blobId":"`+big+`"},`+
		`"h":{"name":"No blob"}}},"s"]`)
	s := args(t, rs, 0, "SieveScript/set")
	nc := s["notCreated"].(map[string]any)
	want := map[string]string{"b": "alreadyExists", "c": "invalidProperties", "d": "invalidProperties", "e": "tooLarge", "f": "invalidProperties", "g": "tooLarge", "h": "invalidProperties"}
	for cid, typ := range want {
		if e, _ := nc[cid].(map[string]any); e["type"] != typ {
			t.Errorf("%s: %v, want %s", cid, nc[cid], typ)
		}
	}
	if _, ok := s["created"].(map[string]any)["a"]; !ok || len(nc) != len(want) {
		t.Fatalf("%v", s)
	}
	var creates []string
	for i := 1; i < sieve.MaxScripts; i++ {
		creates = append(creates, `"n`+strconv.Itoa(i)+`":{"blobId":"`+blob+`"}`)
	}
	creates = append(creates, `"over":{"blobId":"`+blob+`"}`)
	rs = sieveCall(t, ts, userOne, passOne, `["SieveScript/set",{"accountId":"`+a+`","create":{`+strings.Join(creates, ",")+`}},"s"]`)
	s = args(t, rs, 0, "SieveScript/set")
	if e := s["notCreated"].(map[string]any); len(e) != 1 || e["over"].(map[string]any)["type"] != "overQuota" {
		t.Fatalf("%v", s["notCreated"])
	}
	if errType(t, sieveCall(t, ts, userOne, passOne, `["SieveScript/set",{"accountId":"`+a+`","onSuccessActivateScript":"Snope"},"s"]`), 0) != "invalidArguments" {
		t.Fatal("activating a script that is not there")
	}
}

// One account never sees another's scripts, and the session offers the capability with its limits.
func TestSieveScriptIsolationAndSession(t *testing.T) {
	ts := sieveServer(t)
	a := acct(mbOne)
	blob := ts.uploadScript(t, "keep;")
	id := args(t, sieveCall(t, ts, userOne, passOne, `["SieveScript/set",{"accountId":"`+a+`","create":{"r":{"blobId":"`+blob+`"}}},"s"]`), 0, "SieveScript/set")["created"].(map[string]any)["r"].(map[string]any)["id"].(string)
	rs := sieveCall(t, ts, userTwo, passTwo, `["SieveScript/get",{"accountId":"`+a+`"},"g"],["SieveScript/get",{"accountId":"`+acct(mbTwo)+`","ids":["`+id+`"]},"g2"],`+
		`["SieveScript/set",{"accountId":"`+acct(mbTwo)+`","destroy":["`+id+`"],"update":{"`+id+`":{"name":"x"}}},"s"],`+
		`["SieveScript/validate",{"accountId":"`+acct(mbTwo)+`","blobId":"`+blob+`"},"v"]`)
	if errType(t, rs, 0) != "accountNotFound" {
		t.Fatalf("%v", rs[0])
	}
	if g := args(t, rs, 1, "SieveScript/get"); jsonOf(t, g["notFound"]) != `["`+id+`"]` {
		t.Fatalf("%v", g)
	}
	if s := args(t, rs, 2, "SieveScript/set"); jsonOf(t, s["notDestroyed"]) != `{"`+id+`":{"type":"notFound"}}` || jsonOf(t, s["notUpdated"]) != `{"`+id+`":{"type":"notFound"}}` {
		t.Fatalf("%v", s)
	}
	if v := args(t, rs, 3, "SieveScript/validate"); !strings.Contains(jsonOf(t, v["error"]), "blobNotFound") {
		t.Fatalf("two@ read one@'s upload: %v", v)
	}
	r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil)
	sess := r.json(t)
	if _, ok := sess["capabilities"].(map[string]any)[CapSieve]; !ok {
		t.Fatalf("%s", r.body)
	}
	c := sess["accounts"].(map[string]any)[a].(map[string]any)["accountCapabilities"].(map[string]any)[CapSieve].(map[string]any)
	if c["maxSizeScript"] != float64(sieve.MaxScriptSize) || c["maxNumberScripts"] != float64(sieve.MaxScripts) || c["maxNumberRedirects"] != float64(sieve.MaxRedirects) ||
		c["implementation"] != sieveImplementation || !strings.Contains(jsonOf(t, c["sieveExtensions"]), `"fileinto"`) || sess["primaryAccounts"].(map[string]any)[CapSieve] != a {
		t.Fatalf("%v", c)
	}
	// without the capability in using, the methods are unknown
	r = ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["SieveScript/get",{"accountId":"`+a+`"},"g"]]}`, userOne, passOne, nil)
	if errType(t, responses(t, r.json(t)), 0) != "unknownMethod" {
		t.Fatalf("%s", r.body)
	}
}
