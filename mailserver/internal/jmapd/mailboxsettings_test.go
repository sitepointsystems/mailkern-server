// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type fakeSettings struct {
	calls  int
	acc    Account
	method string
	args   map[string]any
	answer LinkedAnswer
	err    error
}

func (f *fakeSettings) Call(_ context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error) {
	f.calls++
	f.acc, f.method, f.args = acc, method, nil
	_ = json.Unmarshal(args, &f.args)
	return f.answer, f.err
}

func settingsRequest(calls string) string {
	return `{"using":["urn:ietf:params:jmap:core","` + CapMailboxSettings + `"],"methodCalls":[` + calls + `]}`
}

// The capability is on the session, for the mailbox's own account, only with the control plane; without it a request
// that names it is refused, so a client keeps its own settings (#2236).
func TestMailboxSettingsCapability(t *testing.T) {
	plain := newTestServer(t, nil)
	before := sessionOf(t, plain, userOne, passOne)
	if before["capabilities"].(map[string]any)[CapMailboxSettings] != nil || before["primaryAccounts"].(map[string]any)[CapMailboxSettings] != nil {
		t.Fatalf("%v", before)
	}
	if status, v := plain.api(t, settingsRequest(`["MailboxSettings/get",{"accountId":"`+acct(mbOne)+`"},"0"]`)); status != 400 || v["type"] != errUnknownCapability {
		t.Fatalf("%d %v", status, v)
	}

	ts, _ := newSharingServer(t)
	ts.SetMailboxSettings(&fakeSettings{})
	s := sessionOf(t, ts, userOne, passOne)
	own := acct(mbOne)
	if s["capabilities"].(map[string]any)[CapMailboxSettings] == nil || s["primaryAccounts"].(map[string]any)[CapMailboxSettings] != own {
		t.Fatalf("%v", s)
	}
	for id, a := range s["accounts"].(map[string]any) {
		got, has := a.(map[string]any)["accountCapabilities"].(map[string]any)[CapMailboxSettings].(map[string]any)
		if has != (id == own) || has && got["maxBytes"] != float64(65535) {
			t.Fatalf("%s: %v", id, got)
		}
	}
}

// Each method is handed on for the mailbox that signed in, without the accountId, and its answer comes back with it;
// only the session's own account is taken, and the document is in no log line.
func TestMailboxSettingsMethodsAreTheOwnAccountsOnly(t *testing.T) {
	const canary = "canary-7f3a91@example.com"
	ts, _ := newSharingServer(t)
	fake := &fakeSettings{answer: LinkedAnswer{Response: json.RawMessage(`{"version":3,"settings":{"theme":"dark"},"updatedAt":null}`)}}
	ts.SetMailboxSettings(fake)
	own := acct(mbOne)

	r := ts.call(t, http.MethodPost, "/jmap/api", settingsRequest(`["MailboxSettings/get",{"accountId":"`+own+`"},"0"]`), userOne, passOne, nil)
	if r.status != 200 || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", r.status, r.header)
	}
	rs := responses(t, r.json(t))
	got := rs[0][1].(map[string]any)
	if rs[0][0] != "MailboxSettings/get" || got["accountId"] != own || got["version"] != float64(3) || got["settings"].(map[string]any)["theme"] != "dark" {
		t.Fatalf("%v", rs)
	}
	if fake.method != "MailboxSettings/get" || fake.acc.Mailbox != mbOne || fake.acc.Address != userOne || len(fake.args) != 0 {
		t.Fatalf("%+v", fake)
	}

	set := func(id string) string {
		return settingsRequest(`["MailboxSettings/set",{"accountId":"` + id + `","version":3,"settings":{"imageSenders":["` + canary + `"]}},"0"]`)
	}
	fake.answer = LinkedAnswer{Response: json.RawMessage(`{"version":4,"updatedAt":null}`)}
	_, v := ts.api(t, set(own))
	if rs := responses(t, v); rs[0][0] != "MailboxSettings/set" || rs[0][1].(map[string]any)["version"] != float64(4) {
		t.Fatalf("%v", rs)
	}
	if fake.method != "MailboxSettings/set" || len(fake.args) != 2 || fake.args["version"] != float64(3) || fake.args["settings"] == nil {
		t.Fatalf("%+v", fake)
	}

	// a shared account of the session, another person's account and no account: nothing is handed on
	calls := fake.calls
	for id, want := range map[string]string{acct(mbTeam): "accountNotSupportedByMethod", acct(mbElse): "accountNotFound", "mnotanaccount": "accountNotFound"} {
		_, v := ts.api(t, set(id))
		if got := errType(t, responses(t, v), 0); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	_, v = ts.api(t, settingsRequest(`["MailboxSettings/get",{},"0"]`))
	if got := errType(t, responses(t, v), 0); got != "invalidArguments" {
		t.Errorf("no accountId: %s", got)
	}
	if fake.calls != calls {
		t.Fatalf("%d calls handed on", fake.calls-calls)
	}

	// the refusals: the control plane's own, a mailbox that may not, and no answer
	for want, a := range map[string]struct {
		answer LinkedAnswer
		err    error
	}{
		"stateMismatch":     {answer: LinkedAnswer{Error: &LinkedError{Type: "stateMismatch", Description: "Read them again first."}}},
		"forbidden":         {err: &Refused{Reason: "may_not_keep_settings"}},
		"serverUnavailable": {err: errors.New("down")},
	} {
		fake.answer, fake.err = a.answer, a.err
		_, v := ts.api(t, set(own))
		if got := errType(t, responses(t, v), 0); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
	if logs := ts.logs.String(); !strings.Contains(logs, "jmap settings call failed") || strings.Contains(logs, canary) {
		t.Fatalf("%s", logs)
	}
}
