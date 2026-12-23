// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// linkedPassword is the password a test sends for a linked account: it may be in no answer and no log line.
const linkedPassword = "linked-app-password-never-logged-4242"

// fakeLinked is the control plane's linked accounts: it records each call and answers what the test set.
type fakeLinked struct {
	mu      sync.Mutex
	offered error // nil: the capability is offered
	asked   int   // capability asks
	calls   []fakeLinkedCall
	answer  func(method string, args map[string]any) (LinkedAnswer, error)
}

type fakeLinkedCall struct {
	acc    Account
	method string
	args   map[string]any
}

const fakeLinkedCap = `{"maxLinkedAccounts":10,"authMethods":["password"],"presets":[{"id":"gmail","name":"Gmail","password":"An app password.","imap":{"host":"imap.gmail.com","port":993},"smtp":{"host":"smtp.gmail.com","port":465,"security":"tls"}}]}`

func (f *fakeLinked) Capability(context.Context) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.offered != nil {
		return nil, f.offered
	}
	return json.RawMessage(fakeLinkedCap), nil
}

func (f *fakeLinked) Call(_ context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error) {
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil {
		return LinkedAnswer{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, fakeLinkedCall{acc: acc, method: method, args: m})
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		return LinkedAnswer{Response: json.RawMessage(`{"accountId":"` + m["accountId"].(string) + `","state":"s1","list":[],"notFound":[]}`)}, nil
	}
	return answer(method, m)
}

func (f *fakeLinked) last(t *testing.T) fakeLinkedCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no call was handed on")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeLinked) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func linkedRequest(calls string) string {
	return `{"using":["urn:ietf:params:jmap:core","` + CapLinkedAccounts + `"],"methodCalls":[` + calls + `]}`
}

// The capability is on the mailbox's own session, its own account and primaryAccounts, only when the server was
// given the linked accounts and the control plane offers them; a shared account of the session never has it.
func TestLinkedAccountsCapabilityInTheSession(t *testing.T) {
	// without SetLinkedAccounts there is none, and a request naming it is refused
	plain := newTestServer(t, nil)
	s := sessionOf(t, plain, userOne, passOne)
	if s["capabilities"].(map[string]any)[CapLinkedAccounts] != nil || s["primaryAccounts"].(map[string]any)[CapLinkedAccounts] != nil {
		t.Fatalf("%v", s)
	}
	if status, v := plain.api(t, linkedRequest(`["LinkedAccount/get",{"accountId":"`+acct(mbOne)+`","ids":null},"0"]`)); status != 400 || v["type"] != errUnknownCapability {
		t.Fatalf("%d %v", status, v)
	}

	ts, _ := newSharingServer(t)
	fake := &fakeLinked{}
	ts.SetLinkedAccounts(fake)
	s = sessionOf(t, ts, userOne, passOne)
	own := acct(mbOne)
	if s["capabilities"].(map[string]any)[CapLinkedAccounts] == nil || s["primaryAccounts"].(map[string]any)[CapLinkedAccounts] != own {
		t.Fatalf("%v", s)
	}
	accounts := s["accounts"].(map[string]any)
	got := accounts[own].(map[string]any)["accountCapabilities"].(map[string]any)[CapLinkedAccounts].(map[string]any)
	if got["maxLinkedAccounts"] != float64(10) || len(got["presets"].([]any)) != 1 || got["authMethods"].([]any)[0] != "password" {
		t.Fatalf("%v", got)
	}
	shared := 0
	for id, a := range accounts {
		if id == own {
			continue
		}
		shared++
		if a.(map[string]any)["accountCapabilities"].(map[string]any)[CapLinkedAccounts] != nil {
			t.Fatalf("a shared account %s has the linked accounts: %v", id, a)
		}
	}
	if shared == 0 {
		t.Fatal("the fixture has no shared account")
	}
	// asked once, then kept
	sessionOf(t, ts, userOne, passOne)
	if fake.asked != 1 {
		t.Fatalf("asked %d times", fake.asked)
	}

	// an installation that offers none: no capability, and the session state is another
	none := newTestServer(t, nil)
	none.SetLinkedAccounts(&fakeLinked{offered: ErrLinkedNotOffered})
	s = sessionOf(t, none, userOne, passOne)
	if s["capabilities"].(map[string]any)[CapLinkedAccounts] != nil {
		t.Fatalf("%v", s)
	}
	if status, v := none.api(t, linkedRequest(`["LinkedAccount/get",{"accountId":"`+own+`","ids":null},"0"]`)); status != 400 || v["type"] != errUnknownCapability {
		t.Fatalf("%d %v", status, v)
	}
}

// While the control plane cannot be asked, none is offered before one is known; one known is kept, and asked again
// after a while.
func TestLinkedAccountsCapabilityWhenTheControlPlaneIsDown(t *testing.T) {
	ts := newTestServer(t, nil)
	fake := &fakeLinked{offered: errors.New("connection refused")}
	ts.SetLinkedAccounts(fake)
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	if _, ok := ts.linkedCapability(context.Background()); ok {
		t.Fatal("offered before it was known")
	}
	now = now.Add(time.Minute)
	fake.offered = nil
	if _, ok := ts.linkedCapability(context.Background()); !ok {
		t.Fatal("not offered once known")
	}
	fake.offered = errors.New("connection refused")
	now = now.Add(10 * time.Minute)
	if _, ok := ts.linkedCapability(context.Background()); !ok {
		t.Fatal("a known capability was dropped at once")
	}
	now = now.Add(2 * time.Hour)
	if _, ok := ts.linkedCapability(context.Background()); ok {
		t.Fatal("a capability unconfirmed for hours is still offered")
	}
}

// Each method is handed on with the session's mailbox and its arguments, and the answer comes back as it is; only
// the session's own account is taken.
func TestLinkedAccountMethodsAreTheOwnAccountsOnly(t *testing.T) {
	ts, _ := newSharingServer(t)
	fake := &fakeLinked{}
	ts.SetLinkedAccounts(fake)
	own := acct(mbOne)

	_, v := ts.api(t, linkedRequest(`["LinkedAccount/get",{"accountId":"`+own+`","ids":null,"properties":["address"]},"0"]`))
	r := responses(t, v)
	if r[0][0] != "LinkedAccount/get" || r[0][1].(map[string]any)["state"] != "s1" {
		t.Fatalf("%v", r)
	}
	call := fake.last(t)
	if call.acc.Mailbox != mbOne || call.acc.Address != userOne || call.method != "LinkedAccount/get" || call.args["accountId"] != own {
		t.Fatalf("%+v", call)
	}

	// a shared account of the session, an account that is not one, and no accountId: nothing is handed on
	before := fake.count()
	for id, want := range map[string]string{acct(mbTeam): "accountNotSupportedByMethod", "mnotanaccount": "accountNotFound", acct(mbElse): "accountNotFound"} {
		_, v := ts.api(t, linkedRequest(`["LinkedAccount/set",{"accountId":"`+id+`","destroy":["lnk_x"],"onDestroyKeepMail":false},"0"]`))
		if r := responses(t, v); r[0][0] != "error" || r[0][1].(map[string]any)["type"] != want {
			t.Fatalf("%s: %v", id, r)
		}
	}
	_, v = ts.api(t, linkedRequest(`["LinkedAccount/check",{"id":"lnk_x"},"0"]`))
	if r := responses(t, v); r[0][1].(map[string]any)["type"] != "invalidArguments" {
		t.Fatalf("%v", r)
	}
	if fake.count() != before {
		t.Fatal("a call for another account was handed on")
	}
	// without the capability in using, the methods are not there
	_, v = ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["LinkedAccount/get",{"accountId":"`+own+`"},"0"]]}`)
	if r := responses(t, v); r[0][1].(map[string]any)["type"] != "unknownMethod" {
		t.Fatalf("%v", r)
	}
	// #1036: the Google sign-in's methods are handed on the same way
	for _, method := range []string{"LinkedAccount/lookup", "LinkedAccount/signIn", "LinkedAccount/signInStatus"} {
		_, v = ts.api(t, linkedRequest(`["`+method+`",{"accountId":"`+own+`","signInId":"lsi_x"},"0"]`))
		if r := responses(t, v); r[0][0] != method {
			t.Fatalf("%s: %v", method, r)
		}
		if call := fake.last(t); call.method != method || call.acc.Mailbox != mbOne {
			t.Fatalf("%s: %+v", method, call)
		}
	}
}

// A refusal comes back as the method error the control plane gave, with its properties and its retry time; a
// mailbox that may not is forbidden; a control plane that cannot be reached is serverUnavailable. The password
// sent is in no answer and no log line, whatever happens.
func TestLinkedAccountErrorsAndThePassword(t *testing.T) {
	ts := newTestServer(t, nil)
	fake := &fakeLinked{}
	ts.SetLinkedAccounts(fake)
	own := acct(mbOne)
	check := `["LinkedAccount/check",{"accountId":"` + own + `","account":{"address":"person@gmail.example","preset":"gmail","password":"` + linkedPassword + `"}},"0"]`
	cases := []struct {
		answer func(string, map[string]any) (LinkedAnswer, error)
		want   map[string]any
	}{
		{func(string, map[string]any) (LinkedAnswer, error) {
			return LinkedAnswer{Error: &LinkedError{Type: "rateLimit", Description: "This mailbox has checked as many mail servers this hour as it may.", RetryAfter: 1200}}, nil
		}, map[string]any{"type": "rateLimit", "retryAfter": float64(1200)}},
		{func(string, map[string]any) (LinkedAnswer, error) {
			return LinkedAnswer{Error: &LinkedError{Type: "invalidArguments", Description: "The address is not valid.", Properties: []string{"address"}}}, nil
		}, map[string]any{"type": "invalidArguments", "properties": []any{"address"}}},
		{func(string, map[string]any) (LinkedAnswer, error) {
			return LinkedAnswer{}, &Refused{Reason: "may_not_link"}
		},
			map[string]any{"type": "forbidden"}},
		{func(string, map[string]any) (LinkedAnswer, error) {
			return LinkedAnswer{}, errors.New("controlplane: status 500")
		}, map[string]any{"type": "serverUnavailable"}},
	}
	for i, c := range cases {
		fake.answer = c.answer
		r := ts.call(t, http.MethodPost, "/jmap/api", linkedRequest(check), userOne, passOne, nil)
		if strings.Contains(string(r.body), linkedPassword) {
			t.Fatalf("%d: the password is in the answer: %s", i, r.body)
		}
		got := responses(t, r.json(t))[0]
		if got[0] != "error" {
			t.Fatalf("%d: %v", i, got)
		}
		for k, want := range c.want {
			if asJSON(got[1].(map[string]any)[k]) != asJSON(want) {
				t.Fatalf("%d: %s is %v, not %v", i, k, got[1].(map[string]any)[k], want)
			}
		}
		if fake.last(t).args["account"].(map[string]any)["password"] != linkedPassword {
			t.Fatalf("%d: the password was not handed on", i)
		}
	}
	if strings.Contains(ts.logs.String(), linkedPassword) {
		t.Fatalf("the password is in the log: %s", ts.logs.String())
	}
	if !strings.Contains(ts.logs.String(), "jmap linked accounts call failed") {
		t.Fatalf("a failed call is not logged: %s", ts.logs.String())
	}
}

// A creation id made earlier in the request names the account in a later update or destroy (RFC 8620, 5.3).
func TestLinkedAccountCreationIDsInOneRequest(t *testing.T) {
	ts := newTestServer(t, nil)
	fake := &fakeLinked{answer: func(method string, args map[string]any) (LinkedAnswer, error) {
		if _, ok := args["create"]; ok {
			return LinkedAnswer{Response: json.RawMessage(`{"accountId":"x","oldState":"a","newState":"b","created":{"new":{"id":"lnk_01ABCDEFGHJKMNPQRSTVWXYZ23"}}}`)}, nil
		}
		return LinkedAnswer{Response: json.RawMessage(`{"accountId":"x","oldState":"b","newState":"c"}`)}, nil
	}}
	ts.SetLinkedAccounts(fake)
	own := acct(mbOne)
	_, v := ts.api(t, linkedRequest(
		`["LinkedAccount/set",{"accountId":"`+own+`","create":{"new":{"address":"person@gmail.example","preset":"gmail","password":"`+linkedPassword+`"}}},"0"],`+
			`["LinkedAccount/set",{"accountId":"`+own+`","update":{"#new":{"state":"paused"}}},"1"],`+
			`["LinkedAccount/set",{"accountId":"`+own+`","destroy":["#new","#unknown"],"onDestroyKeepMail":true},"2"]`))
	if r := responses(t, v); len(r) != 3 || r[2][0] != "LinkedAccount/set" {
		t.Fatalf("%v", r)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, ok := fake.calls[1].args["update"].(map[string]any)["lnk_01ABCDEFGHJKMNPQRSTVWXYZ23"]; !ok {
		t.Fatalf("%v", fake.calls[1].args)
	}
	if asJSON(fake.calls[2].args["destroy"]) != `["lnk_01ABCDEFGHJKMNPQRSTVWXYZ23","#unknown"]` || fake.calls[2].args["onDestroyKeepMail"] != true {
		t.Fatalf("%v", fake.calls[2].args)
	}
}
