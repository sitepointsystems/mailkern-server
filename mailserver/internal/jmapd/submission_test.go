package jmapd

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSubmitter records what it sends and answers with err.
type fakeSubmitter struct {
	mu    sync.Mutex
	sent  []fakeSent
	err   error
	local bool // put every recipient as local
}

type fakeSent struct {
	acc   Account
	from  string
	rcpts []string
	msg   string
}

func (f *fakeSubmitter) Submit(_ context.Context, acc Account, from string, rcpts []string, msg []byte) (SubmitOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return SubmitOutcome{}, f.err
	}
	f.sent = append(f.sent, fakeSent{acc, from, slices.Clone(rcpts), string(msg)})
	if f.local {
		return SubmitOutcome{TraceID: "trace1", Local: rcpts}, nil
	}
	return SubmitOutcome{TraceID: "trace1", Outbound: rcpts}, nil
}

func submitServer(t *testing.T) (*testServer, *fakeSubmitter) {
	t.Helper()
	ts := newTestServer(t, nil)
	sub := &fakeSubmitter{}
	ts.SetSubmitter(sub)
	return ts, sub
}

const draftFrom = `"from":[{"name":"One","email":"one@example.com"}],"to":[{"email":"bo@example.net"}],"cc":[{"email":"Cy@example.org"}],"bcc":[{"email":"dee@example.com"},{"email":"bo@example.net"}],"subject":"hello","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"Hi."}}`

func mailSubmission(t *testing.T, ts *testServer, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+calls+`]}`, userOne, passOne, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// The session names the submission capability; the one Identity is the account's address and cannot change.
func TestIdentity(t *testing.T) {
	ts, _ := submitServer(t)
	v := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	id := acct(mbOne)
	sc := v["accounts"].(map[string]any)[id].(map[string]any)["accountCapabilities"].(map[string]any)[CapSubmission].(map[string]any)
	if sc["maxDelayedSend"] != 0.0 || v["primaryAccounts"].(map[string]any)[CapSubmission] != id {
		t.Fatalf("%v", v)
	}
	rs := mailSubmission(t, ts, `["Identity/get",{"accountId":"`+id+`"},"g"],["Identity/get",{"accountId":"`+id+`","ids":["i1","nope"],"properties":["email"]},"g2"],`+
		`["Identity/changes",{"accountId":"`+id+`","sinceState":"1"},"c"],["Identity/changes",{"accountId":"`+id+`","sinceState":"0"},"c2"],`+
		`["Identity/set",{"accountId":"`+id+`","create":{"n":{"email":"other@example.com"}},"update":{"i1":{"email":"other@example.com"}},"destroy":["i1","i9"]},"s"]`)
	g := args(t, rs, 0, "Identity/get")
	one := g["list"].([]any)[0].(map[string]any)
	if one["id"] != "i1" || one["email"] != userOne || one["mayDelete"] != false || g["state"] != "1" {
		t.Fatalf("%v", g)
	}
	g2 := args(t, rs, 1, "Identity/get")
	if len(g2["list"].([]any)[0].(map[string]any)) != 2 || !slices.Equal(ids(g2["notFound"]), []string{"nope"}) {
		t.Fatalf("%v", g2)
	}
	if args(t, rs, 2, "Identity/changes")["newState"] != "1" || errType(t, rs, 3) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs)
	}
	s := args(t, rs, 4, "Identity/set")
	if s["notCreated"].(map[string]any)["n"].(map[string]any)["type"] != "forbidden" || s["notUpdated"].(map[string]any)["i1"].(map[string]any)["type"] != "invalidProperties" ||
		s["notDestroyed"].(map[string]any)["i1"].(map[string]any)["type"] != "forbidden" ||
		s["notDestroyed"].(map[string]any)["i9"].(map[string]any)["type"] != "notFound" {
		t.Fatalf("%v", s)
	}
	// Without the submission capability in using, the methods are not there.
	if errType(t, ts.mail(t, `["Identity/get",{"accountId":"`+id+`"},"g"]`), 0) != "unknownMethod" {
		t.Fatal("Identity/get without the capability")
	}
}

// M5.2b: a mailbox with aliases has an Identity for each, with an id that comes from the address, and a state that
// follows the alias list. A message is sent as the identity chosen: its From may be any of the account's addresses,
// MAIL FROM must be the identity's.
func TestIdentityPerAlias(t *testing.T) {
	ts, sub := submitServer(t)
	acc := acct(mbTwo)
	call := func(calls string) [][]any {
		t.Helper()
		r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+calls+`]}`, userTwo, passTwo, nil)
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		return responses(t, r.json(t))
	}
	rs := call(`["Identity/get",{"accountId":"` + acc + `"},"g"]`)
	g := args(t, rs, 0, "Identity/get")
	var emails, idents []string
	for _, x := range g["list"].([]any) {
		m := x.(map[string]any)
		emails, idents = append(emails, m["email"].(string)), append(idents, m["id"].(string))
	}
	if !slices.Equal(emails, []string{userTwo, "hello@example.com", "sales@example.org"}) || idents[0] != "i1" || idents[1] == idents[2] || g["state"] == "1" {
		t.Fatalf("%v", g)
	}
	hello, sales := idents[1], idents[2]
	again := Account{Address: userTwo, Aliases: []string{"hello@example.com", "sales@example.org"}}.identities()
	if again[1].id != hello || again[2].id != sales || identityStateOf(Account{Address: userTwo, Aliases: []string{"hello@example.com", "sales@example.org"}}) != g["state"] {
		t.Fatalf("ids or state depend on the order of the aliases: %v %v", again, g)
	}
	if identityStateOf(Account{Address: userTwo, Aliases: []string{"hello@example.com"}}) == g["state"] {
		t.Fatal("the state does not follow the alias list")
	}
	state := g["state"].(string)
	rs = call(`["Identity/changes",{"accountId":"` + acc + `","sinceState":"` + state + `"},"c"],["Identity/changes",{"accountId":"` + acc + `","sinceState":"1"},"c2"],` +
		`["Identity/set",{"accountId":"` + acc + `","update":{"` + hello + `":{"bcc":[{"email":"x@example.com"}]}},"destroy":["` + sales + `"]},"s"],` +
		`["Identity/get",{"accountId":"` + acc + `","ids":["` + sales + `"],"properties":["email"]},"g"]`)
	if args(t, rs, 0, "Identity/changes")["newState"] != state || errType(t, rs, 1) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs)
	}
	s := args(t, rs, 2, "Identity/set")
	if s["notUpdated"].(map[string]any)[hello].(map[string]any)["type"] != "invalidProperties" || s["notDestroyed"].(map[string]any)[sales].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", s)
	}
	if l := args(t, rs, 3, "Identity/get")["list"].([]any); len(l) != 1 || l[0].(map[string]any)["email"] != "sales@example.org" {
		t.Fatalf("%v", l)
	}

	h := ts.handle(t, mbTwo)
	drafts := folderOf(t, h, "Drafts")
	draft := func(from string) string {
		t.Helper()
		rs := call(`["Email/set",{"accountId":"` + acc + `","create":{"d":{"mailboxIds":{"` + drafts + `":true},"subject":"x","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x"}},"from":[{"email":"` + from + `"}],"to":[{"email":"bo@example.net"}]}}},"e"]`)
		return args(t, rs, 0, "Email/set")["created"].(map[string]any)["d"].(map[string]any)["id"].(string)
	}
	asSales := draft("Sales@example.org")
	for name, c := range map[string]struct{ obj, typ string }{
		"notAnAlias":    {`{"identityId":"` + sales + `","emailId":"` + draft("other@example.org") + `"}`, "forbiddenFrom"},
		"otherMailFrom": {`{"identityId":"` + sales + `","emailId":"` + asSales + `","envelope":{"mailFrom":{"email":"hello@example.com"},"rcptTo":[{"email":"bo@example.net"}]}}`, "forbiddenMailFrom"},
		"unknownId":     {`{"identityId":"a0000000000000000","emailId":"` + asSales + `"}`, "invalidProperties"},
	} {
		rs := call(`["EmailSubmission/set",{"accountId":"` + acc + `","create":{"s":` + c.obj + `}},"s"]`)
		nc, _ := args(t, rs, 0, "EmailSubmission/set")["notCreated"].(map[string]any)
		if nc == nil || nc["s"].(map[string]any)["type"] != c.typ {
			t.Errorf("%s: %v", name, rs)
		}
	}
	if len(sub.sent) != 0 {
		t.Fatalf("%d sent", len(sub.sent))
	}
	rs = call(`["EmailSubmission/set",{"accountId":"` + acc + `","create":{"s":{"identityId":"` + sales + `","emailId":"` + asSales + `"}}},"s"],` +
		`["EmailSubmission/query",{"accountId":"` + acc + `","filter":{"identityIds":["` + sales + `"]}},"q"],` +
		`["EmailSubmission/query",{"accountId":"` + acc + `","filter":{"identityIds":["i1"]}},"q2"]`)
	made := args(t, rs, 0, "EmailSubmission/set")["created"].(map[string]any)["s"].(map[string]any)
	if len(sub.sent) != 1 || sub.sent[0].from != "sales@example.org" || sub.sent[0].acc.Address != userTwo {
		t.Fatalf("%+v", sub.sent)
	}
	if !slices.Equal(ids(args(t, rs, 1, "EmailSubmission/query")["ids"]), []string{made["id"].(string)}) || len(ids(args(t, rs, 2, "EmailSubmission/query")["ids"])) != 0 {
		t.Fatalf("%v", rs)
	}
	got := args(t, call(`["EmailSubmission/get",{"accountId":"`+acc+`","ids":["`+made["id"].(string)+`"]},"g"]`), 0, "EmailSubmission/get")["list"].([]any)[0].(map[string]any)
	if got["identityId"] != sales || got["envelope"].(map[string]any)["mailFrom"].(map[string]any)["email"] != "sales@example.org" {
		t.Fatalf("%v", got)
	}
}

// A draft made and sent in one request: the recipients are To, Cc and Bcc once each, Bcc is not in the message
// sent, and onSuccessUpdateEmail moves it to Sent as an implicit Email/set.
func TestEmailSubmissionSends(t *testing.T) {
	ts, sub := submitServer(t)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	drafts, sent := folderOf(t, h, "Drafts"), folderOf(t, h, "Sent")
	rs := mailSubmission(t, ts, `["Email/set",{"accountId":"`+acc+`","create":{"d":{"mailboxIds":{"`+drafts+`":true},"keywords":{"$draft":true},`+draftFrom+`}}},"e"],`+
		`["EmailSubmission/set",{"accountId":"`+acc+`","create":{"s":{"identityId":"i1","emailId":"#d"}},`+
		`"onSuccessUpdateEmail":{"#s":{"mailboxIds":{"`+sent+`":true},"keywords/$draft":null,"keywords/$seen":true}}},"s"],`+
		`["Email/get",{"accountId":"`+acc+`","ids":["#d"],"properties":["mailboxIds","keywords"]},"g"]`)
	if len(rs) != 4 {
		t.Fatalf("%v", rs)
	}
	set := args(t, rs, 1, "EmailSubmission/set")
	made := set["created"].(map[string]any)["s"].(map[string]any)
	if made["undoStatus"] != "final" || made["id"] == nil || made["sendAt"] == nil {
		t.Fatalf("%v", set)
	}
	implicit := args(t, rs, 2, "Email/set")
	if len(implicit["updated"].(map[string]any)) != 1 || rs[2][2] != "s" {
		t.Fatalf("%v", rs[2])
	}
	e := args(t, rs, 3, "Email/get")["list"].([]any)[0].(map[string]any)
	if asJSON(e["mailboxIds"]) != `{"`+sent+`":true}` || asJSON(e["keywords"]) != `{"$seen":true}` {
		t.Fatalf("%v", e)
	}
	if len(sub.sent) != 1 {
		t.Fatalf("%d sent", len(sub.sent))
	}
	s := sub.sent[0]
	if !slices.Equal(s.rcpts, []string{"bo@example.net", "Cy@example.org", "dee@example.com"}) || s.acc.Address != userOne || s.from != userOne {
		t.Fatalf("%+v", s)
	}
	if strings.Contains(strings.ToLower(s.msg), "bcc:") || strings.Contains(s.msg, "dee@example.com") || !strings.Contains(s.msg, "Subject: hello") {
		t.Fatalf("%q", s.msg)
	}

	// get, query, changes, update and destroy of the submission.
	subID := made["id"].(string)
	rs = mailSubmission(t, ts, `["EmailSubmission/get",{"accountId":"`+acc+`","ids":null},"g"],`+
		`["EmailSubmission/query",{"accountId":"`+acc+`","filter":{"undoStatus":"final","emailIds":["`+e["id"].(string)+`"]},"sort":[{"property":"sentAt","isAscending":false}],"calculateTotal":true},"q"],`+
		`["EmailSubmission/set",{"accountId":"`+acc+`","update":{"`+subID+`":{"undoStatus":"canceled"}}},"u"]`)
	g := args(t, rs, 0, "EmailSubmission/get")
	obj := g["list"].([]any)[0].(map[string]any)
	ds := obj["deliveryStatus"].(map[string]any)
	if obj["emailId"] != e["id"] || obj["identityId"] != "i1" || len(ds) != 3 || ds["bo@example.net"].(map[string]any)["delivered"] != "queued" ||
		obj["envelope"].(map[string]any)["mailFrom"].(map[string]any)["email"] != userOne {
		t.Fatalf("%v", obj)
	}
	state := g["state"].(string)
	if q := args(t, rs, 1, "EmailSubmission/query"); !slices.Equal(ids(q["ids"]), []string{subID}) || q["total"] != 1.0 {
		t.Fatalf("%v", q)
	}
	if u := args(t, rs, 2, "EmailSubmission/set"); u["notUpdated"].(map[string]any)[subID].(map[string]any)["type"] != "cannotUnsend" {
		t.Fatalf("%v", u)
	}
	rs = mailSubmission(t, ts, `["EmailSubmission/set",{"accountId":"`+acc+`","destroy":["`+subID+`"]},"d"],`+
		`["EmailSubmission/changes",{"accountId":"`+acc+`","sinceState":"`+state+`"},"c"],`+
		`["EmailSubmission/changes",{"accountId":"`+acc+`","sinceState":"nope-1"},"c2"],`+
		`["EmailSubmission/queryChanges",{"accountId":"`+acc+`","sinceQueryState":"`+state+`"},"qc"]`)
	if !slices.Equal(ids(args(t, rs, 0, "EmailSubmission/set")["destroyed"]), []string{subID}) {
		t.Fatalf("%v", rs)
	}
	ch := args(t, rs, 1, "EmailSubmission/changes")
	if !slices.Equal(ids(ch["destroyed"]), []string{subID}) || len(ids(ch["created"])) != 0 {
		t.Fatalf("%v", ch)
	}
	if errType(t, rs, 2) != "cannotCalculateChanges" || errType(t, rs, 3) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs)
	}
}

// What may not be sent is refused before anything is sent, and the submission path's refusals come back.
func TestEmailSubmissionRefusals(t *testing.T) {
	ts, sub := submitServer(t)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	drafts := folderOf(t, h, "Drafts")
	draft := func(extra string) string {
		t.Helper()
		rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","create":{"d":{"mailboxIds":{"`+drafts+`":true},"subject":"x","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x"}}`+extra+`}}},"e"]`)
		return args(t, rs, 0, "Email/set")["created"].(map[string]any)["d"].(map[string]any)["id"].(string)
	}
	good := draft(`,"from":[{"email":"ONE@example.com"}],"to":[{"email":"bo@example.net"}]`)
	for name, c := range map[string]struct{ obj, typ string }{
		"otherFrom":     {`{"identityId":"i1","emailId":"` + draft(`,"from":[{"email":"boss@example.com"}],"to":[{"email":"bo@example.net"}]`) + `"}`, "forbiddenFrom"},
		"otherSender":   {`{"identityId":"i1","emailId":"` + draft(`,"from":[{"email":"one@example.com"}],"sender":[{"email":"x@example.com"}],"to":[{"email":"bo@example.net"}]`) + `"}`, "forbiddenFrom"},
		"noFrom":        {`{"identityId":"i1","emailId":"` + draft(`,"to":[{"email":"bo@example.net"}]`) + `"}`, "invalidEmail"},
		"noRecipients":  {`{"identityId":"i1","emailId":"` + draft(`,"from":[{"email":"one@example.com"}]`) + `"}`, "noRecipients"},
		"otherMailFrom": {`{"identityId":"i1","emailId":"` + good + `","envelope":{"mailFrom":{"email":"x@example.com"},"rcptTo":[{"email":"bo@example.net"}]}}`, "forbiddenMailFrom"},
		"parameters":    {`{"identityId":"i1","emailId":"` + good + `","envelope":{"mailFrom":{"email":"one@example.com","parameters":{"SIZE":"1"}},"rcptTo":[{"email":"bo@example.net"}]}}`, "invalidProperties"},
		"noIdentity":    {`{"identityId":"i2","emailId":"` + good + `"}`, "invalidProperties"},
		"noEmail":       {`{"identityId":"i1","emailId":"enope"}`, "invalidProperties"},
		"extra":         {`{"identityId":"i1","emailId":"` + good + `","sendAt":"2026-12-01T00:00:00Z"}`, "invalidProperties"},
	} {
		rs := mailSubmission(t, ts, `["EmailSubmission/set",{"accountId":"`+acc+`","create":{"s":`+c.obj+`},"onSuccessDestroyEmail":["#s"]},"s"]`)
		if len(rs) != 1 {
			t.Errorf("%s: an implicit Email/set after a failure: %v", name, rs)
		}
		nc, _ := args(t, rs, 0, "EmailSubmission/set")["notCreated"].(map[string]any)
		if nc == nil || nc["s"].(map[string]any)["type"] != c.typ {
			t.Errorf("%s: %v", name, rs)
		}
	}
	if len(sub.sent) != 0 {
		t.Fatalf("%d sent", len(sub.sent))
	}

	// An envelope of its own is used as it is.
	rs := mailSubmission(t, ts, `["EmailSubmission/set",{"accountId":"`+acc+`","create":{"s":{"identityId":"i1","emailId":"`+good+`","envelope":{"mailFrom":{"email":"one@example.com"},"rcptTo":[{"email":"other@example.org"}]}}}},"s"]`)
	if args(t, rs, 0, "EmailSubmission/set")["created"] == nil || !slices.Equal(sub.sent[0].rcpts, []string{"other@example.org"}) {
		t.Fatalf("%v %+v", rs, sub.sent)
	}

	for name, c := range map[string]struct {
		err      error
		typ      string
		rcptList bool
	}{
		"recipients": {&SubmitRefusal{Recipients: map[string]string{"bo@example.net": "550 5.1.1 No such recipient here"}}, "invalidRecipients", true},
		"tooLarge":   {&SubmitRefusal{Reply: "552 5.3.4 Message too large", Code: 552}, "tooLarge", false},
		"limit":      {&SubmitRefusal{Reply: "452 4.5.3 This mailbox's send limit is reached", Code: 452, Temporary: true}, "serverUnavailable", false},
		"refused":    {&SubmitRefusal{Reply: "550 5.7.1 Not sent: suppressed", Code: 550}, "forbiddenToSend", false},
		"down":       {errors.New("connection refused"), "serverUnavailable", false},
		// the virus scan of sent mail (docs/VIRUS-SCANNING.md, section 2.2): the SMTP answer's text, the trace id with it
		"virus":         {&SubmitRefusal{Reply: "554 5.7.1 Message not sent: it contains a virus (Test.Marker) (trace tr_X.1)", Code: 554}, "forbiddenToSend", false},
		"not scanned":   {&SubmitRefusal{Reply: "451 4.3.0 The message could not be checked for viruses; try again later (trace tr_X.1)", Code: 451, Temporary: true}, "serverUnavailable", false},
		"too large too": {&SubmitRefusal{Reply: "552 5.3.4 Message too large to be checked for viruses (trace tr_X.1)", Code: 552}, "tooLarge", false},
	} {
		sub.err = c.err
		rs := mailSubmission(t, ts, `["EmailSubmission/set",{"accountId":"`+acc+`","create":{"s":{"identityId":"i1","emailId":"`+good+`"}}},"s"]`)
		se := args(t, rs, 0, "EmailSubmission/set")["notCreated"].(map[string]any)["s"].(map[string]any)
		if se["type"] != c.typ || c.rcptList && !slices.Equal(ids(se["invalidRecipients"]), []string{"bo@example.net"}) {
			t.Errorf("%s: %v", name, se)
		}
		if r, ok := c.err.(*SubmitRefusal); ok && r.Reply != "" && se["description"] != r.Reply {
			t.Errorf("%s: the description %v is not the answer", name, se["description"])
		}
	}

	// Without a submitter nothing can be sent.
	plain := newTestServer(t, nil)
	ph := plain.handle(t, mbOne)
	m, err := ph.Append(ph.Inbox(), strings.NewReader("From: one@example.com\r\nTo: bo@example.net\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	rs = mailSubmission(t, plain, `["EmailSubmission/set",{"accountId":"`+acc+`","create":{"s":{"identityId":"i1","emailId":"`+emailID(m.Blob)+`"}}},"s"]`)
	if args(t, rs, 0, "EmailSubmission/set")["notCreated"].(map[string]any)["s"].(map[string]any)["type"] != "forbiddenToSend" {
		t.Fatalf("%v", rs)
	}
}

// The submissions kept are bounded; a state from before what was forgotten cannot be brought forward.
func TestSubmissionLogBounds(t *testing.T) {
	var s submissions
	first := s.state(mbOne)
	for i := range maxSubmissionsKept + 5 {
		s.add(mbOne, submission{id: "S" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)})
	}
	items, now := s.snapshot(mbOne)
	if len(items) != maxSubmissionsKept {
		t.Fatalf("%d kept", len(items))
	}
	if _, _, _, ok := s.changes(mbOne, first); ok {
		t.Fatal("a forgotten state was brought forward")
	}
	if c, d, _, ok := s.changes(mbOne, now); !ok || len(c)+len(d) != 0 {
		t.Fatal("the current state")
	}
	if _, _, _, ok := s.changes(mbTwo, now); ok {
		t.Fatal("another account's state")
	}
}
