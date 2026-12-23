// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"testing"
)

type fakeCopyRules struct {
	acc    Account
	method string
	args   map[string]any
	answer LinkedAnswer
	err    error
}

func (f *fakeCopyRules) Call(_ context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error) {
	f.acc, f.method, f.args = acc, method, nil
	_ = json.Unmarshal(args, &f.args)
	return f.answer, f.err
}

func copyRulesRequest(calls string) string {
	return `{"using":["urn:ietf:params:jmap:core","` + CapCalendarCopyRules + `"],"methodCalls":[` + calls + `]}`
}

// The capability is on the session only with the calendars and the control plane; the methods go on without the
// accountId, and their answer comes back with it (#1144 S2).
func TestCopyRulesCapabilityAndMethods(t *testing.T) {
	plain := newTestServer(t, nil)
	plain.SetCopyRules(&fakeCopyRules{}) // no calendars: no capability
	if s := sessionOf(t, plain, userOne, passOne); s["capabilities"].(map[string]any)[CapCalendarCopyRules] != nil {
		t.Fatalf("offered without calendars: %v", s)
	}
	if status, v := plain.api(t, copyRulesRequest(`["CalendarCopyRule/get",{"accountId":"`+acct(mbOne)+`"},"0"]`)); status != 400 || v["type"] != errUnknownCapability {
		t.Fatalf("%d %v", status, v)
	}

	ts, _ := newCalendarsServer(t)
	fake := &fakeCopyRules{answer: LinkedAnswer{Response: json.RawMessage(`{"list":[],"notFound":[]}`)}}
	ts.SetCopyRules(fake)
	own := acct(mbOne)
	s := sessionOf(t, ts, userOne, passOne)
	if s["primaryAccounts"].(map[string]any)[CapCalendarCopyRules] != own {
		t.Fatalf("%v", s)
	}
	got := s["accounts"].(map[string]any)[own].(map[string]any)["accountCapabilities"].(map[string]any)[CapCalendarCopyRules].(map[string]any)
	if got["maxRules"] != float64(20) || got["runEverySeconds"] != float64(300) {
		t.Fatalf("%v", got)
	}

	status, v := ts.api(t, copyRulesRequest(`["CalendarCopyRule/get",{"accountId":"`+own+`","ids":null},"0"]`))
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	rs := responses(t, v)
	if rs[0][0] != "CalendarCopyRule/get" || rs[0][1].(map[string]any)["accountId"] != own {
		t.Fatalf("%v", rs)
	}
	if fake.method != "CalendarCopyRule/get" || fake.acc.Mailbox != mbOne || len(fake.args) != 1 || fake.args["accountId"] != nil {
		t.Fatalf("handed on %s %v for %v", fake.method, fake.args, fake.acc)
	}

	// another account is not reached, and a refusal of the control plane is its method error
	_, v = ts.api(t, copyRulesRequest(`["CalendarCopyRule/get",{"accountId":"nope"},"0"]`))
	if rs := responses(t, v); rs[0][1].(map[string]any)["type"] != "accountNotFound" {
		t.Fatalf("%v", rs)
	}
	fake.answer = LinkedAnswer{Error: &LinkedError{Type: "invalidArguments", Description: "no"}}
	_, v = ts.api(t, copyRulesRequest(`["CalendarCopyRule/set",{"accountId":"`+own+`","create":{}},"0"]`))
	if rs := responses(t, v); rs[0][0] != "error" || rs[0][1].(map[string]any)["type"] != "invalidArguments" {
		t.Fatalf("%v", rs)
	}
}
