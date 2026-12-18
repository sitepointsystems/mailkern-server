// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// sharedFixture: two@ has INBOX, Private with a reply that only two@ may read, and Projects/Alpha with the message
// it replies to; one@ is given rights on Projects/Alpha only, and is a member of team@.
type sharedFixture struct {
	ts                       *testServer
	svc                      *acl.Service
	h                        *store.Handle
	alpha, private, projects string
	alphaMsg, privateMsg     store.Message
	acc                      string // two@'s accountId
	alphaBox, privateBox     string // their Mailbox ids
	alphaEmail, privateEmail string // their Email ids
	alphaThread              string
}

const (
	alphaMessage   = "Message-ID: <alpha@example.com>\r\nSubject: Plan\r\nFrom: two@example.com\r\nTo: one@example.com\r\n\r\nalpha body\r\n"
	privateMessage = "Message-ID: <hidden@example.com>\r\nIn-Reply-To: <alpha@example.com>\r\nReferences: <alpha@example.com>\r\nSubject: Re: Plan\r\nFrom: two@example.com\r\n\r\nhidden words\r\n"
)

func newSharedFixture(t *testing.T, rights string) *sharedFixture {
	t.Helper()
	ts, svc := newSharingServer(t)
	h := ts.handle(t, mbTwo)
	fx := &sharedFixture{ts: ts, svc: svc, h: h, acc: acct(mbTwo)}
	for _, name := range []string{"Private", "Projects", "Projects/Alpha"} {
		fi, err := h.CreateFolder(name)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "Private":
			fx.private = fi.ID
		case "Projects":
			fx.projects = fi.ID
		default:
			fx.alpha = fi.ID
		}
	}
	var err error
	if fx.alphaMsg, err = h.Append(fx.alpha, strings.NewReader(alphaMessage), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if fx.privateMsg, err = h.Append(fx.private, strings.NewReader(privateMessage), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if fx.alphaMsg.Thread != fx.privateMsg.Thread {
		t.Fatal("the reply is not in the thread")
	}
	fx.alphaBox, fx.privateBox = mailboxID(fx.alpha), mailboxID(fx.private)
	fx.alphaEmail, fx.privateEmail = emailID(fx.alphaMsg.Blob), emailID(fx.privateMsg.Blob)
	fx.alphaThread = threadID(fx.alphaMsg)
	fx.grant(t, fx.alpha, rights)
	return fx
}

func (fx *sharedFixture) grant(t *testing.T, folder, rights string) {
	t.Helper()
	r, err := acl.Parse(rights)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.svc.Grant(mbTwo, folder, userOne, r); err != nil {
		t.Fatal(err)
	}
}

// hidden fails when a response names what one@ may not know of: the Private folder, its message, or its words.
func (fx *sharedFixture) hidden(t *testing.T, what any) {
	t.Helper()
	s := asJSON(what)
	for _, w := range []string{fx.privateBox, fx.privateEmail, fx.privateMsg.Blob, "Private", "hidden words", "hidden@example.com"} {
		if strings.Contains(s, w) {
			t.Fatalf("%q shown: %s", w, s)
		}
	}
}

func sessionOf(t *testing.T, ts *testServer, user, pass string) map[string]any {
	t.Helper()
	r := ts.call(t, http.MethodGet, "/jmap/session", "", user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return r.json(t)
}

// The session lists each mailbox that shares a folder with the account: a shared mailbox it is a member of, with
// the submission capability, and a mailbox that granted a folder to read, read-only. Before the grant, and for
// the other tenant's mailbox, there is no such account.
func TestSharedAccountsInSession(t *testing.T) {
	ts, svc := newSharingServer(t)
	accounts := func() map[string]any {
		return sessionOf(t, ts, userOne, passOne)["accounts"].(map[string]any)
	}
	got := accounts()
	if len(got) != 2 || got[acct(mbTeam)] == nil || got[acct(mbTwo)] != nil || got[acct(mbElse)] != nil {
		t.Fatalf("%v", got)
	}
	team := got[acct(mbTeam)].(map[string]any)
	caps := team["accountCapabilities"].(map[string]any)
	if team["name"] != "team@example.com" || team["isPersonal"] != false || team["isReadOnly"] != false || caps[CapSubmission] == nil {
		t.Fatalf("%v", team)
	}
	if caps[CapMail].(map[string]any)["mayCreateTopLevelMailbox"] != false {
		t.Fatalf("%v", caps[CapMail])
	}
	if o := caps[CapPrincipalsOwner].(map[string]any); o["accountIdForPrincipal"] != acct(mbOne) || o["principalId"] != acct(mbTeam) {
		t.Fatalf("%v", o)
	}
	before := sessionOf(t, ts, userOne, passOne)["state"]

	h := ts.handle(t, mbTwo)
	if err := svc.Grant(mbTwo, h.Inbox(), userOne, acl.Lookup|acl.Read); err != nil {
		t.Fatal(err)
	}
	s := sessionOf(t, ts, userOne, passOne)
	two := s["accounts"].(map[string]any)[acct(mbTwo)].(map[string]any)
	if two["name"] != userTwo || two["isReadOnly"] != true || two["accountCapabilities"].(map[string]any)[CapSubmission] != nil {
		t.Fatalf("%v", two)
	}
	if s["state"] == before {
		t.Fatal("the session state stayed with a new account")
	}
	// The other side sees nothing of one@'s mailbox: rights go one way.
	if got := sessionOf(t, ts, userTwo, passTwo)["accounts"].(map[string]any); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	// "l" without "r" still shows the folder, so the account is there; nothing at all and it is gone.
	if err := svc.Grant(mbTwo, h.Inbox(), userOne, acl.Lookup); err != nil {
		t.Fatal(err)
	}
	if accounts()[acct(mbTwo)] == nil {
		t.Fatal("no account with a folder to see")
	}
	if err := svc.Grant(mbTwo, h.Inbox(), userOne, acl.Read); err != nil {
		t.Fatal(err)
	}
	if accounts()[acct(mbTwo)] != nil {
		t.Fatal("an account without a folder to see")
	}
}

// A grantee reads the folders it was given and nothing else: Mailbox, Email, Thread, query, download.
func TestSharedAccountLimitedToItsFolders(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts, a := fx.ts, fx.acc
	rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+a+`"},"g"],`+
		`["Mailbox/get",{"accountId":"`+a+`","ids":["`+fx.privateBox+`","`+mailboxID(fx.projects)+`","`+mailboxID(fx.h.Inbox())+`"]},"g2"],`+
		`["Email/query",{"accountId":"`+a+`","calculateTotal":true},"q"],`+
		`["Email/get",{"accountId":"`+a+`","ids":["`+fx.alphaEmail+`","`+fx.privateEmail+`"],"properties":["subject","mailboxIds","threadId"]},"e"],`+
		`["Thread/get",{"accountId":"`+a+`","ids":["`+fx.alphaThread+`"]},"t"],`+
		`["Email/query",{"accountId":"`+a+`","filter":{"inMailbox":"`+fx.privateBox+`"}},"q2"],`+
		`["Email/query",{"accountId":"`+a+`","filter":{"text":"hidden"}},"q3"],`+
		`["Mailbox/query",{"accountId":"`+a+`"},"mq"]`)
	list := args(t, rs, 0, "Mailbox/get")["list"].([]any)
	if len(list) != 1 {
		t.Fatalf("%v", list)
	}
	box := list[0].(map[string]any)
	// The parent Projects is not shared: Alpha comes at the top, with the path as its name.
	if box["id"] != fx.alphaBox || box["name"] != "Projects/Alpha" || box["parentId"] != nil || box["totalEmails"] != 1.0 || box["isSubscribed"] != true || box["shareWith"] != nil {
		t.Fatalf("%v", box)
	}
	my := box["myRights"].(map[string]any)
	if my["mayReadItems"] != true || my["mayAddItems"] != false || my["maySetSeen"] != false || my["mayShare"] != false || my["mayDelete"] != false {
		t.Fatalf("%v", my)
	}
	if nf := args(t, rs, 1, "Mailbox/get")["notFound"].([]any); len(nf) != 3 {
		t.Fatalf("%v", nf)
	}
	if q := args(t, rs, 2, "Email/query"); q["total"] != 1.0 || q["ids"].([]any)[0] != fx.alphaEmail {
		t.Fatalf("%v", q)
	}
	g := args(t, rs, 3, "Email/get")
	if nf := g["notFound"].([]any); len(nf) != 1 || nf[0] != fx.privateEmail || len(g["list"].([]any)) != 1 {
		t.Fatalf("%v", g)
	}
	if ids := args(t, rs, 4, "Thread/get")["list"].([]any)[0].(map[string]any)["emailIds"].([]any); len(ids) != 1 || ids[0] != fx.alphaEmail {
		t.Fatalf("the thread shows %v", ids)
	}
	if ids := args(t, rs, 5, "Email/query")["ids"].([]any); len(ids) != 0 {
		t.Fatalf("%v", ids)
	}
	if ids := args(t, rs, 6, "Email/query")["ids"].([]any); len(ids) != 0 {
		t.Fatalf("%v", ids)
	}
	if ids := args(t, rs, 7, "Mailbox/query")["ids"].([]any); len(ids) != 1 {
		t.Fatalf("%v", ids)
	}
	fx.hidden(t, []any{rs[0], rs[2], rs[4], rs[5], rs[6], rs[7]})

	// Downloads: the Email it may read, not the other.
	if r := ts.call(t, http.MethodGet, downloadPath(a, "B"+fx.alphaMsg.Blob, "m.eml", "message/rfc822"), "", userOne, passOne, nil); r.status != 200 || !strings.Contains(string(r.body), "alpha body") {
		t.Fatalf("%d %s", r.status, r.body)
	}
	for _, blob := range []string{"B" + fx.privateMsg.Blob, "B" + fx.privateMsg.Blob + "p0"} {
		if r := ts.call(t, http.MethodGet, downloadPath(a, blob, "m.eml", "message/rfc822"), "", userOne, passOne, nil); r.status != 404 {
			t.Fatalf("%s: %d", blob, r.status)
		}
	}
	// Read only: no upload, no change of the Email, no new Mailbox.
	if r := ts.uploadAs(t, userOne, passOne, a, "x", "text/plain"); r.status != 404 {
		t.Fatalf("upload %d", r.status)
	}
	rs = ts.mail(t, `["Email/set",{"accountId":"`+a+`","update":{"`+fx.alphaEmail+`":{"keywords/$seen":true},"`+fx.privateEmail+`":{"keywords/$seen":true}},"destroy":["`+fx.alphaEmail+`"]},"s"],`+
		`["Mailbox/set",{"accountId":"`+a+`","create":{"n":{"name":"Sub","parentId":"`+fx.alphaBox+`"}},"update":{"`+fx.alphaBox+`":{"name":"Beta"},"`+fx.privateBox+`":{"name":"Seen"}},"destroy":["`+fx.alphaBox+`"]},"m"]`)
	s := args(t, rs, 0, "Email/set")
	nu, nd := s["notUpdated"].(map[string]any), s["notDestroyed"].(map[string]any)
	if nu[fx.alphaEmail].(map[string]any)["type"] != "forbidden" || nu[fx.privateEmail].(map[string]any)["type"] != "notFound" || nd[fx.alphaEmail].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", s)
	}
	m := args(t, rs, 1, "Mailbox/set")
	if m["notCreated"].(map[string]any)["n"].(map[string]any)["type"] != "forbidden" ||
		m["notUpdated"].(map[string]any)[fx.alphaBox].(map[string]any)["type"] != "forbidden" ||
		m["notUpdated"].(map[string]any)[fx.privateBox].(map[string]any)["type"] != "notFound" ||
		m["notDestroyed"].(map[string]any)[fx.alphaBox].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", m)
	}
	if _, made := fx.h.FolderByName("Projects/Alpha/Sub"); made {
		t.Fatal("a Mailbox was made")
	}
	if _, kept := fx.h.FolderByName("Projects/Alpha"); !kept {
		t.Fatal("Alpha was renamed or destroyed")
	}
	// Nothing changed in two@'s mailbox.
	msgs, _ := fx.h.Messages(fx.alpha)
	if len(msgs) != 1 || msgs[0].Flags != 0 {
		t.Fatalf("%+v", msgs)
	}
}

// The writes a grant allows, each with its own right; keywords a create gives beyond them are dropped.
func TestSharedAccountWrites(t *testing.T) {
	fx := newSharedFixture(t, "lrsik")
	ts, a := fx.ts, fx.acc
	rs := ts.mail(t, `["Email/set",{"accountId":"`+a+`","update":{"`+fx.alphaEmail+`":{"keywords/$seen":true}}},"s"],`+
		`["Email/set",{"accountId":"`+a+`","update":{"`+fx.alphaEmail+`":{"keywords/$flagged":true}}},"s2"],`+
		`["Email/set",{"accountId":"`+a+`","create":{"d":{"mailboxIds":{"`+fx.alphaBox+`":true},"keywords":{"$draft":true,"$seen":true},"subject":"note","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"Hi."}}}}},"c"],`+
		`["Mailbox/set",{"accountId":"`+a+`","create":{"n":{"name":"Sub","parentId":"`+fx.alphaBox+`"},"top":{"name":"Top"}}},"m"],`+
		`["Email/get",{"accountId":"`+a+`","ids":["#d"],"properties":["keywords","mailboxIds"]},"g"],`+
		`["Mailbox/get",{"accountId":"`+a+`","ids":["#n"],"properties":["name","parentId","myRights"]},"mg"]`)
	if args(t, rs, 0, "Email/set")["updated"] == nil {
		t.Fatalf("$seen with s: %v", rs[0])
	}
	if nu := args(t, rs, 1, "Email/set")["notUpdated"].(map[string]any); nu[fx.alphaEmail].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("$flagged without w: %v", rs[1])
	}
	if c := args(t, rs, 2, "Email/set")["created"].(map[string]any); c["d"] == nil {
		t.Fatalf("%v", rs[2])
	}
	m := args(t, rs, 3, "Mailbox/set")
	if m["created"].(map[string]any)["n"] == nil || m["notCreated"].(map[string]any)["top"].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", m)
	}
	if kw := asJSON(args(t, rs, 4, "Email/get")["list"].([]any)[0].(map[string]any)["keywords"]); kw != `{"$seen":true}` {
		t.Fatalf("$draft needs w: %s", kw)
	}
	// The new Mailbox has its parent's grant, so its maker sees it (RFC 4314, 5.1.1).
	sub := args(t, rs, 5, "Mailbox/get")["list"].([]any)[0].(map[string]any)
	if sub["name"] != "Sub" || sub["parentId"] != fx.alphaBox || sub["myRights"].(map[string]any)["mayAddItems"] != true {
		t.Fatalf("%v", sub)
	}
	// A move out needs "t" and "e" on the folder it leaves.
	rs = ts.mail(t, `["Email/set",{"accountId":"`+a+`","update":{"`+fx.alphaEmail+`":{"mailboxIds":{"`+sub["id"].(string)+`":true}}}},"s"]`)
	if nu := args(t, rs, 0, "Email/set")["notUpdated"].(map[string]any); nu[fx.alphaEmail].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", rs[0])
	}
	fx.grant(t, fx.alpha, "lrsikte")
	rs = ts.mail(t, `["Email/set",{"accountId":"`+a+`","update":{"`+fx.alphaEmail+`":{"mailboxIds":{"`+sub["id"].(string)+`":true}}}},"s"],`+
		`["Email/set",{"accountId":"`+a+`","update":{"`+fx.alphaEmail+`":{"mailboxIds":{"`+fx.privateBox+`":true}}}},"s2"]`)
	if args(t, rs, 0, "Email/set")["updated"] == nil {
		t.Fatalf("%v", rs[0])
	}
	// A Mailbox it may not see is not there to move to.
	if nu := args(t, rs, 1, "Email/set")["notUpdated"].(map[string]any); nu[fx.alphaEmail].(map[string]any)["type"] != "invalidProperties" {
		t.Fatalf("%v", rs[1])
	}
}

// States are the account's own: a change in a folder the grantee may not see changes neither a state nor
// /changes; one in its folder does, and an Email moved out of it is destroyed for it.
func TestSharedAccountStatesAndChanges(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts, a := fx.ts, fx.acc
	state := func() string {
		rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+a+`","ids":[]},"g"],["Email/get",{"accountId":"`+a+`","ids":[]},"e"]`)
		m, e := args(t, rs, 0, "Mailbox/get")["state"].(string), args(t, rs, 1, "Email/get")["state"].(string)
		if m != e {
			t.Fatalf("%s %s", m, e)
		}
		return m
	}
	s0 := state()
	if s0 == fx.h.State() {
		t.Fatal("the shared account has the owner's state")
	}
	appendMsg(t, fx.h, fx.private, 0)
	if _, err := fx.h.CreateFolder("Private/More"); err != nil {
		t.Fatal(err)
	}
	if s := state(); s != s0 {
		t.Fatalf("a hidden change changed the state: %s %s", s0, s)
	}
	changes := func(since string) [][]any {
		return ts.mail(t, `["Email/changes",{"accountId":"`+a+`","sinceState":"`+since+`"},"c"],`+
			`["Mailbox/changes",{"accountId":"`+a+`","sinceState":"`+since+`"},"m"],`+
			`["Thread/changes",{"accountId":"`+a+`","sinceState":"`+since+`"},"t"]`)
	}
	rs := changes(s0)
	for i, name := range []string{"Email/changes", "Mailbox/changes", "Thread/changes"} {
		c := args(t, rs, i, name)
		if c["newState"] != s0 || len(c["created"].([]any))+len(c["updated"].([]any))+len(c["destroyed"].([]any)) != 0 {
			t.Fatalf("%s: %v", name, c)
		}
	}

	m, err := fx.h.Append(fx.alpha, strings.NewReader("Subject: new\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	s1 := state()
	rs = changes(s0)
	if c := args(t, rs, 0, "Email/changes"); c["newState"] != s1 || asJSON(c["created"]) != `["`+emailID(m.Blob)+`"]` {
		t.Fatalf("%v", c)
	}
	if c := args(t, rs, 1, "Mailbox/changes"); asJSON(c["updated"]) != `["`+fx.alphaBox+`"]` {
		t.Fatalf("%v", c)
	}
	fx.hidden(t, rs)

	if _, err := fx.h.Move(fx.alpha, m.UID, fx.private); err != nil {
		t.Fatal(err)
	}
	rs = changes(s1)
	if c := args(t, rs, 0, "Email/changes"); asJSON(c["destroyed"]) != `["`+emailID(m.Blob)+`"]` || len(c["updated"].([]any)) != 0 {
		t.Fatalf("moved out: %v", c)
	}
	if c := args(t, rs, 2, "Thread/changes"); asJSON(c["destroyed"]) != `["`+threadID(m)+`"]` {
		t.Fatalf("its thread: %v", c)
	}
	fx.hidden(t, rs)
	// A state of the owner's own account, or one of another account, is not one of this account.
	rs = ts.mail(t, `["Email/changes",{"accountId":"`+a+`","sinceState":"`+fx.h.State()+`"},"c"],`+
		`["Email/changes",{"accountId":"`+a+`","sinceState":"`+strings.Replace(s1, "~", "~0", 1)+`"},"c"]`)
	if errType(t, rs, 0) != "cannotCalculateChanges" || errType(t, rs, 1) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs)
	}
}

// A right taken away in the middle of a session counts at the next call: the folder and its Emails are gone,
// the states of before are not brought forward, and with nothing left to see the account is gone too.
func TestSharedAccountRightRevoked(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts, a := fx.ts, fx.acc
	fx.grant(t, fx.private, "lr")
	rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+a+`","ids":[]},"g"],["Email/get",{"accountId":"`+a+`","ids":["`+fx.privateEmail+`"],"properties":["id"]},"e"]`)
	s0 := args(t, rs, 0, "Mailbox/get")["state"].(string)
	if len(args(t, rs, 1, "Email/get")["list"].([]any)) != 1 {
		t.Fatal("the granted folder's Email is not there")
	}
	fx.grant(t, fx.private, "")
	rs = ts.mail(t, `["Email/get",{"accountId":"`+a+`","ids":["`+fx.privateEmail+`"],"properties":["id"]},"e"],`+
		`["Email/changes",{"accountId":"`+a+`","sinceState":"`+s0+`"},"c"],`+
		`["Mailbox/get",{"accountId":"`+a+`","ids":["`+fx.privateBox+`"]},"g"]`)
	if nf := args(t, rs, 0, "Email/get")["notFound"].([]any); len(nf) != 1 {
		t.Fatalf("%v", rs[0])
	}
	if errType(t, rs, 1) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs[1])
	}
	if nf := args(t, rs, 2, "Mailbox/get")["notFound"].([]any); len(nf) != 1 {
		t.Fatalf("%v", rs[2])
	}
	// Nothing left to see: the account is gone.
	fx.grant(t, fx.alpha, "")
	fx.grant(t, fx.private, "")
	rs = ts.mail(t, `["Mailbox/get",{"accountId":"`+a+`"},"g"],["Email/get",{"accountId":"`+a+`","ids":["`+fx.alphaEmail+`"]},"e"]`)
	if errType(t, rs, 0) != "accountNotFound" || errType(t, rs, 1) != "accountNotFound" {
		t.Fatalf("%v", rs)
	}
	if r := ts.call(t, http.MethodGet, downloadPath(a, "B"+fx.alphaMsg.Blob, "m.eml", "message/rfc822"), "", userOne, passOne, nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
}

// A right taken away between two method calls of one request counts at the second.
func TestSharedAccountRevokedWithinARequest(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	c := &call{srv: fx.ts.Server, account: Account{Address: userOne, Mailbox: mbOne}, using: map[string]bool{CapCore: true, CapMail: true}, created: map[string]string{}}
	get := func() (any, *methodError) {
		return emailGet(c, map[string]json.RawMessage{"accountId": json.RawMessage(`"` + fx.acc + `"`), "ids": json.RawMessage(`["` + fx.alphaEmail + `"]`)})
	}
	if res, merr := get(); merr != nil || len(res.(map[string]any)["list"].([]map[string]any)) != 1 {
		t.Fatalf("%v %v", res, merr)
	}
	fx.grant(t, fx.alpha, "")
	if _, merr := get(); merr == nil || merr.Type != "accountNotFound" {
		t.Fatalf("%v", merr)
	}
}

// An account the session may not know of answers exactly as one that does not exist: another tenant's mailbox,
// even with a grant to the session written into its rights, a mailbox of the tenant that shares nothing, and an
// id of no mailbox.
func TestSharedAccountUnknownIsNotFound(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts := fx.ts
	other := ts.handle(t, mbElse)
	appendMsg(t, other, other.Inbox(), 0)
	// Written past acl.Grant, which refuses another tenant's grantee.
	doc := `{"version":2,"folders":{"` + other.Inbox() + `":{"` + mbOne.ID + `":"lrswipkxtea"}}}`
	if err := ts.store.WriteSetting(mbElse, acl.SettingName, []byte(doc)); err != nil {
		t.Fatal(err)
	}
	if fx.svc.Rights(mbOne, mbElse, other.Inbox()) != 0 {
		t.Fatal("rights across tenants")
	}
	answer := func(account string) string {
		rs := ts.mail(t, `["Mailbox/get",{"accountId":"`+account+`"},"g"],["Email/query",{"accountId":"`+account+`"},"q"],`+
			`["Thread/get",{"accountId":"`+account+`","ids":["x"]},"t"],["Email/changes",{"accountId":"`+account+`","sinceState":"x"},"c"],`+
			`["Email/set",{"accountId":"`+account+`","destroy":["x"]},"s"],["Email/copy",{"fromAccountId":"`+account+`","accountId":"`+acct(mbOne)+`","create":{}},"cp"],`+
			`["Blob/copy",{"fromAccountId":"`+account+`","accountId":"`+acct(mbOne)+`","blobIds":[]},"b"]`)
		up := ts.uploadAs(t, userOne, passOne, account, "x", "text/plain")
		down := ts.call(t, http.MethodGet, downloadPath(account, "B"+fx.alphaMsg.Blob, "m", "text/plain"), "", userOne, passOne, nil)
		ev := sessionOf(t, ts, userOne, passOne)["accounts"].(map[string]any)[account]
		return asJSON(rs) + string(up.body) + string(down.body) + asJSON(ev) + http.StatusText(up.status) + http.StatusText(down.status)
	}
	none := answer("m00000000000000000000000000000000")
	if !strings.Contains(none, "accountNotFound") || !strings.Contains(none, "fromAccountNotFound") {
		t.Fatalf("%s", none)
	}
	if got := answer(acct(mbElse)); got != none {
		t.Fatalf("another tenant's mailbox:\n%s\nnone:\n%s", got, none)
	}
	fx.grant(t, fx.alpha, "")
	if got := answer(acct(mbTwo)); got != none {
		t.Fatalf("a mailbox that shares nothing:\n%s\nnone:\n%s", got, none)
	}
}

// A member of a shared mailbox has every right but sharing on each of its folders: it reads, writes, sends a draft
// as its own address, and copies an Email to its own account.
func TestSharedMailboxMember(t *testing.T) {
	ts, _ := newSharingServer(t)
	sub := &fakeSubmitter{}
	ts.SetSubmitter(sub)
	team := ts.handle(t, mbTeam)
	m, err := team.Append(team.Inbox(), strings.NewReader("From: customer@example.net\r\nTo: team@example.com\r\nSubject: help\r\n\r\nplease\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, mine := acct(mbTeam), acct(mbOne)
	inbox := mailboxID(team.Inbox())
	call := func(calls string) [][]any {
		t.Helper()
		r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+calls+`]}`, userOne, passOne, nil)
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		return responses(t, r.json(t))
	}
	rs := call(`["Mailbox/set",{"accountId":"` + a + `","create":{"d":{"name":"Done","parentId":"` + inbox + `"}}},"m"],` +
		`["Email/set",{"accountId":"` + a + `","update":{"` + emailID(m.Blob) + `":{"keywords/$seen":true,"keywords/$flagged":true}},` +
		`"create":{"r":{"mailboxIds":{"` + inbox + `":true},"from":[{"email":"one@example.com"}],"to":[{"email":"customer@example.net"}],"subject":"Re: help","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"Done."}}},` +
		`"bad":{"mailboxIds":{"` + inbox + `":true},"from":[{"email":"team@example.com"}],"to":[{"email":"customer@example.net"}],"subject":"as the team","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x"}}}}},"s"],` +
		`["Identity/get",{"accountId":"` + a + `"},"i"],` +
		`["EmailSubmission/set",{"accountId":"` + a + `","create":{"s1":{"identityId":"i1","emailId":"#r"},"s2":{"identityId":"i1","emailId":"#bad"}},"onSuccessUpdateEmail":{"#s1":{"keywords/$answered":true}}},"es"],` +
		`["Identity/set",{"accountId":"` + a + `","update":{"i1":{"name":"x"}}},"is"]`)
	if args(t, rs, 0, "Mailbox/set")["created"].(map[string]any)["d"] == nil {
		t.Fatalf("%v", rs[0])
	}
	s := args(t, rs, 1, "Email/set")
	if s["updated"] == nil || s["created"].(map[string]any)["r"] == nil {
		t.Fatalf("%v", s)
	}
	// its own identity, and since M8.2d the shared mailbox it may send as
	if ids := args(t, rs, 2, "Identity/get")["list"].([]any); len(ids) != 2 || ids[0].(map[string]any)["email"] != userOne || ids[1].(map[string]any)["email"] != "team@example.com" {
		t.Fatalf("the member's identities: %v", ids)
	}
	es := args(t, rs, 3, "EmailSubmission/set")
	if es["created"].(map[string]any)["s1"] == nil || es["notCreated"].(map[string]any)["s2"].(map[string]any)["type"] != "forbiddenFrom" {
		t.Fatalf("%v", es)
	}
	if rs[4][0] != "Email/set" || args(t, rs, 4, "Email/set")["accountId"] != a {
		t.Fatalf("the implicit Email/set: %v", rs[4])
	}
	if errType(t, rs, 5) != "forbidden" {
		t.Fatalf("%v", rs[5])
	}
	if len(sub.sent) != 1 || sub.sent[0].acc.Mailbox != mbOne || sub.sent[0].from != userOne {
		t.Fatalf("%+v", sub.sent)
	}

	// Copy to the own account, the original destroyed; a copy back into the team's INBOX.
	own := ts.handle(t, mbOne)
	rs = call(`["Email/copy",{"fromAccountId":"` + a + `","accountId":"` + mine + `","create":{"c":{"id":"` + emailID(m.Blob) + `","mailboxIds":{"` + mailboxID(own.Inbox()) + `":true}}},"onSuccessDestroyOriginal":true},"c"],` +
		`["Email/get",{"accountId":"` + mine + `","ids":["#c"],"properties":["keywords","subject"]},"g"],` +
		`["Email/copy",{"fromAccountId":"` + mine + `","accountId":"` + a + `","create":{"b":{"id":"#c","mailboxIds":{"` + inbox + `":true},"keywords":{}}}},"c2"]`)
	if args(t, rs, 0, "Email/copy")["created"].(map[string]any)["c"] == nil {
		t.Fatalf("%v", rs[0])
	}
	if d := args(t, rs, 1, "Email/set")["destroyed"].([]any); len(d) != 1 || d[0] != emailID(m.Blob) {
		t.Fatalf("%v", rs[1])
	}
	g := args(t, rs, 2, "Email/get")["list"].([]any)[0].(map[string]any)
	if g["subject"] != "help" || asJSON(g["keywords"]) != `{"$flagged":true,"$seen":true}` {
		t.Fatalf("%v", g)
	}
	if args(t, rs, 3, "Email/copy")["created"].(map[string]any)["b"] == nil {
		t.Fatalf("%v", rs[3])
	}
}

// A grantee without "p" has no EmailSubmission in the shared account: the method is not the account's.
func TestSharedAccountWithoutSubmission(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	r := fx.ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+
		`["EmailSubmission/get",{"accountId":"`+fx.acc+`"},"g"],["Identity/get",{"accountId":"`+fx.acc+`"},"i"]]}`, userOne, passOne, nil)
	rs := responses(t, r.json(t))
	if errType(t, rs, 0) != "accountNotSupportedByMethod" || errType(t, rs, 1) != "accountNotSupportedByMethod" {
		t.Fatalf("%v", rs)
	}
}

// Push: the event source sends the shared account's states when its folders change, and nothing when a folder
// the session may not see does; the push states carry the account.
func TestSharedAccountPush(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts, a := fx.ts, fx.acc
	s := openStream(t, ts.url, "types=Email,Mailbox&closeafter=no&ping=0", userOne, passOne)
	if s.resp.StatusCode != 200 {
		t.Fatalf("%d", s.resp.StatusCode)
	}
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.watching[mbTwo]) == 1
	})
	appendMsg(t, fx.h, fx.private, 0)
	s.quiet(t, 150*time.Millisecond)

	appendMsg(t, fx.h, fx.alpha, 0)
	e := s.next(t, 5*time.Second)
	changed := e.data["changed"].(map[string]any)
	if len(changed) != 1 || changed[a] == nil {
		t.Fatalf("%+v", e)
	}
	st := ts.pushStates(Account{Address: userOne, Mailbox: mbOne}, []string{"Email", "EmailSubmission"})
	if st[a]["Email"] != changed[a].(map[string]any)["Email"] || st[a]["EmailSubmission"] != "" {
		t.Fatalf("%v", st)
	}
	if !slices.Contains(ts.sharing.Viewers(mbTwo), mbOne) || len(ts.sharing.Viewers(mbOne)) != 0 {
		t.Fatalf("viewers %v", ts.sharing.Viewers(mbTwo))
	}
}
