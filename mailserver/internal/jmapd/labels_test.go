// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/labels"
)

// labelCall runs JMAP calls with the mail and the labels capabilities.
func labelCall(t *testing.T, ts *testServer, user, pass, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","`+CapLabels+`"],"methodCalls":[`+calls+`]}`, user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// #1197: the list is empty at first; labels are made with a name of any text, a default colour and an id whose
// keyword a message can carry; renamed, recoloured and reordered without touching the keyword; listed by
// sortOrder; kept in the mailbox's setting; logged without names; and every /set moves the state and push once.
func TestLabelLifecycle(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	g := args(t, labelCall(t, ts, userOne, passOne, `["Label/get",{"accountId":"`+a+`"},"g"]`), 0, "Label/get")
	if g["state"] != "0" || jsonOf(t, g["list"]) != `[]` {
		t.Fatalf("%v", g)
	}
	rs := labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","ifInState":"0","create":{`+
		`"c":{"name":"Customers","color":"blue","sortOrder":2},"d":{"name":"Customers/Æble Co"}}},"s"],`+
		`["Label/get",{"accountId":"`+a+`","ids":["#d","nope"],"properties":["name","keyword"]},"g"]`)
	s := args(t, rs, 0, "Label/set")
	if s["oldState"] != "0" || s["newState"] != "1" || s["notCreated"] != nil {
		t.Fatalf("%v", s)
	}
	c, d := path(s, "created", "c").(map[string]any), path(s, "created", "d").(map[string]any)
	cid, did := c["id"].(string), d["id"].(string)
	if d["color"] != labels.DefaultColor || d["sortOrder"] != float64(0) || d["keyword"] != "label/"+did || c["color"] != "blue" || cid == did {
		t.Fatalf("%v %v", c, d)
	}
	g = args(t, rs, 1, "Label/get")
	if jsonOf(t, g["list"]) != `[{"id":"`+did+`","keyword":"label/`+did+`","name":"Customers/Æble Co"}]` || jsonOf(t, g["notFound"]) != `["nope"]` {
		t.Fatalf("%v", g)
	}
	// the keyword is one a message can carry, and a filter finds it
	h := ts.handle(t, mbOne)
	var inbox string
	for _, f := range h.Folders() {
		if f.Name == "INBOX" {
			inbox = f.ID
		}
	}
	msg, err := h.Append(inbox, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	eid := emailID(msg.Blob)
	rs = labelCall(t, ts, userOne, passOne, `["Email/set",{"accountId":"`+a+`","update":{"`+eid+`":{"keywords/label~1`+did+`":true}}},"e"],`+
		`["Email/query",{"accountId":"`+a+`","filter":{"hasKeyword":"label/`+did+`"}},"q"]`)
	if e := args(t, rs, 0, "Email/set"); e["notUpdated"] != nil {
		t.Fatalf("%v", e)
	}
	if q := args(t, rs, 1, "Email/query"); jsonOf(t, q["ids"]) != `["`+eid+`"]` {
		t.Fatalf("%v", q)
	}
	// rename, recolour and reorder: the keyword stays; one state step for the whole /set
	rs = labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","update":{`+
		`"`+did+`":{"name":"Customers/Æble Company","color":"green","sortOrder":1,"id":"`+did+`","keyword":"label/`+did+`"},`+
		`"`+cid+`":{"sortOrder":0}}},"s"],["Label/get",{"accountId":"`+a+`"},"g"]`)
	if s := args(t, rs, 0, "Label/set"); s["newState"] != "2" || s["notUpdated"] != nil || len(s["updated"].(map[string]any)) != 2 {
		t.Fatalf("%v", s)
	}
	g = args(t, rs, 1, "Label/get")
	if jsonOf(t, g["list"]) != `[{"color":"blue","id":"`+cid+`","keyword":"label/`+cid+`","name":"Customers","sortOrder":0},`+
		`{"color":"green","id":"`+did+`","keyword":"label/`+did+`","name":"Customers/Æble Company","sortOrder":1}]` || g["state"] != "2" {
		t.Fatalf("%v", g)
	}
	l, err := labels.Load(ts.store, mbOne)
	if err != nil || l.Seq != 2 || len(l.Labels) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	if got := ts.ownPushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"Label"})["Label"]; got != "2" {
		t.Fatalf("push state %q", got)
	}
	logs := ts.logs.String()
	if !strings.Contains(logs, `"msg":"jmap labels updated"`) || !strings.Contains(logs, `"created":2`) || strings.Contains(logs, "Æble") || strings.Contains(logs, "Customers") {
		t.Fatalf("%s", logs)
	}
	// a label may change the case of its own name; a stale ifInState is refused; a destroy and an unknown id
	rs = labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","update":{"`+cid+`":{"name":"CUSTOMERS"}}},"s"],`+
		`["Label/set",{"accountId":"`+a+`","ifInState":"2","destroy":["`+did+`"]},"s2"],`+
		`["Label/set",{"accountId":"`+a+`","destroy":["`+did+`","nope"]},"s3"],`+
		`["Label/get",{"accountId":"`+a+`"},"g"]`)
	if s := args(t, rs, 0, "Label/set"); s["newState"] != "3" || s["notUpdated"] != nil {
		t.Fatalf("%v", s)
	}
	if errType(t, rs, 1) != "stateMismatch" {
		t.Fatalf("%v", rs[1])
	}
	if s := args(t, rs, 2, "Label/set"); jsonOf(t, s["destroyed"]) != `["`+did+`"]` || path(s, "notDestroyed", "nope", "type") != "notFound" || s["newState"] != "4" {
		t.Fatalf("%v", s)
	}
	if g := args(t, rs, 3, "Label/get"); jsonOf(t, g["list"]) != `[{"color":"blue","id":"`+cid+`","keyword":"label/`+cid+`","name":"CUSTOMERS","sortOrder":0}]` {
		t.Fatalf("%v", g)
	}
	// destroying a label leaves its keyword on the mail
	if q := args(t, labelCall(t, ts, userOne, passOne, `["Email/query",{"accountId":"`+a+`","filter":{"hasKeyword":"label/`+did+`"}},"q"]`), 0, "Email/query"); jsonOf(t, q["ids"]) != `["`+eid+`"]` {
		t.Fatalf("%v", q)
	}
}

// Each wrong value is refused and changes nothing: a bad or taken name, a colour not in the palette, the server's
// properties, null, an unknown property, a create without a name, and the count limit.
func TestLabelRefusals(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	s := args(t, labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","create":{"c":{"name":"Customers"}}},"s"]`), 0, "Label/set")
	cid := path(s, "created", "c", "id").(string)
	rs := labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","create":{`+
		`"empty":{"name":""},"slash":{"name":"a//b"},"space":{"name":"a/ b"},"ctl":{"name":"a\nb"},"long":{"name":"`+strings.Repeat("x", labels.MaxName+1)+`"},`+
		`"taken":{"name":"customers"},"colour":{"name":"X","color":"magenta"},"hex":{"name":"Y","color":"#ff0000"},"id":{"name":"Z","id":"abcdefgh"},`+
		`"kw":{"name":"W","keyword":"label/x"},"null":{"name":"V","color":null},"order":{"name":"U","sortOrder":-1},"other":{"name":"T","parentId":null},"noname":{"color":"red"}},`+
		`"update":{"`+cid+`":{"keyword":"label/other"},"nope":{"name":"x"}}},"s"],["Label/get",{"accountId":"`+a+`"},"g"]`)
	s = args(t, rs, 0, "Label/set")
	if s["created"] != nil || s["updated"] != nil || s["newState"] != "1" {
		t.Fatalf("%v", s)
	}
	nc := s["notCreated"].(map[string]any)
	for _, k := range []string{"empty", "slash", "space", "ctl", "long", "colour", "hex", "id", "kw", "null", "order", "other", "noname"} {
		if path(nc, k, "type") != "invalidProperties" {
			t.Errorf("%s: %v", k, nc[k])
		}
	}
	if path(nc, "taken", "type") != "alreadyExists" || path(nc, "taken", "existingId") != cid {
		t.Errorf("taken: %v", nc["taken"])
	}
	if path(s, "notUpdated", cid, "type") != "invalidProperties" || path(s, "notUpdated", "nope", "type") != "notFound" {
		t.Errorf("%v", s["notUpdated"])
	}
	if g := args(t, rs, 1, "Label/get"); len(g["list"].([]any)) != 1 {
		t.Fatalf("%v", g)
	}
	// two creates with one name in one request: the second is taken
	s = args(t, labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","create":{"a":{"name":"Same"},"b":{"name":"SAME"}}},"s"]`), 0, "Label/set")
	if len(s["created"].(map[string]any)) != 1 || len(s["notCreated"].(map[string]any)) != 1 {
		t.Fatalf("%v", s)
	}
	// the count limit
	l, err := labels.Load(ts.store, mbOne)
	if err != nil {
		t.Fatal(err)
	}
	for len(l.Labels) < labels.MaxLabels {
		id, err := l.NewID()
		if err != nil {
			t.Fatal(err)
		}
		l.Labels = append(l.Labels, labels.Label{ID: id, Name: "L" + id, Color: "red"})
	}
	if err := labels.Save(ts.store, mbOne, l); err != nil {
		t.Fatal(err)
	}
	s = args(t, labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","create":{"x":{"name":"One more"}}},"s"]`), 0, "Label/set")
	if path(s, "notCreated", "x", "type") != "overQuota" {
		t.Fatalf("%v", s)
	}
	// the method needs the capability, and another mailbox's account is not there
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Label/get",{"accountId":"`+a+`"},"g"]]}`, userOne, passOne, nil)
	if !strings.Contains(string(r.body), "unknownMethod") {
		t.Fatalf("%s", r.body)
	}
	if errType(t, labelCall(t, ts, userTwo, passTwo, `["Label/get",{"accountId":"`+a+`"},"g"]`), 0) != "accountNotFound" {
		t.Fatal("another mailbox's labels")
	}
}

// A shared mailbox's list is its own: a session that sees the account reads it; changing it needs "w" on one of
// its folders, and the session resource says so. Push carries the shared account's Label state.
func TestLabelSharedAccount(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts := fx.ts
	s := args(t, labelCall(t, ts, userTwo, passTwo, `["Label/set",{"accountId":"`+fx.acc+`","create":{"c":{"name":"Team"}}},"s"]`), 0, "Label/set")
	cid := path(s, "created", "c", "id").(string)
	sess := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if path(sess, "accounts", fx.acc, "accountCapabilities", CapLabels, "mayChange") != false ||
		path(sess, "accounts", acct(mbOne), "accountCapabilities", CapLabels, "mayChange") != true || path(sess, "primaryAccounts", CapLabels) != acct(mbOne) {
		t.Fatalf("%v", sess)
	}
	rs := labelCall(t, ts, userOne, passOne, `["Label/get",{"accountId":"`+fx.acc+`"},"g"],`+
		`["Label/set",{"accountId":"`+fx.acc+`","create":{"x":{"name":"Mine"}},"update":{"`+cid+`":{"color":"red"}},"destroy":["`+cid+`"]},"s"]`)
	if g := args(t, rs, 0, "Label/get"); jsonOf(t, path(g, "list")) != `[{"color":"gray","id":"`+cid+`","keyword":"label/`+cid+`","name":"Team","sortOrder":0}]` {
		t.Fatalf("%v", g)
	}
	s = args(t, rs, 1, "Label/set")
	if path(s, "notCreated", "x", "type") != "forbidden" || path(s, "notUpdated", cid, "type") != "forbidden" || path(s, "notDestroyed", cid, "type") != "forbidden" || s["newState"] != "1" {
		t.Fatalf("%v", s)
	}
	fx.grant(t, fx.alpha, "lrw")
	s = args(t, labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+fx.acc+`","update":{"`+cid+`":{"color":"red"}}},"s"]`), 0, "Label/set")
	if s["newState"] != "2" || s["notUpdated"] != nil {
		t.Fatalf("%v", s)
	}
	if l, err := labels.Load(ts.store, mbTwo); err != nil || l.Labels[0].Color != "red" {
		t.Fatalf("%+v %v", l, err)
	}
	if mine, _ := labels.Load(ts.store, mbOne); len(mine.Labels) != 0 {
		t.Fatal("the shared change reached the session's own list")
	}
	states := ts.pushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"Label"})
	if states[fx.acc]["Label"] != "2" || states[acct(mbOne)]["Label"] != "0" {
		t.Fatalf("%v", states)
	}
}
