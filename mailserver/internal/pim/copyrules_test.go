// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pim

import (
	"encoding/json"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

// fakeRules is a calendar fake that also runs copy rules.
type fakeRules struct {
	fakeCal
	err  error
	rule caldav.CopyRule
	gone string
}

func (f *fakeRules) SyncCopyRule(acc caldav.Account, r caldav.CopyRule) (caldav.CopyReport, error) {
	f.acc, f.rule = acc, r
	return caldav.CopyReport{Created: 2, Unchanged: 1}, f.err
}

func (f *fakeRules) RemoveCopyRule(acc caldav.Account, id string) (int, error) {
	f.acc, f.gone = acc, id
	return 3, f.err
}

const (
	ruleA  = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	ruleB  = "1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	ruleID = "2a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
)

func ruleBody(rule string) string {
	return `{"tenant":"` + tenant + `","mailbox":"` + mailbox + `","address":"me@example.com","rule":` + rule + `}`
}

func TestCopyRuleCalls(t *testing.T) {
	f := &fakeRules{}
	h := Handler(f, nil, nil, token, quiet)
	w := call(t, h, "/internal/v1/calendars/copy-rules/run", ruleBody(`{"id":"`+ruleID+`","a":"`+ruleA+`","b":"`+ruleB+`","direction":"both","detail":"whole","skip_all_day":true}`))
	if w.Code != 200 {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	var counts map[string]int
	if err := json.Unmarshal(w.Body.Bytes(), &counts); err != nil || counts["created"] != 2 || counts["unchanged"] != 1 || len(counts) != 5 {
		t.Fatalf("counts %v %v", counts, err)
	}
	want := caldav.CopyRule{ID: ruleID, A: ruleA, B: ruleB, Direction: caldav.CopyBoth, Detail: caldav.CopyWhole, SkipAllDay: true}
	if f.rule != want || f.acc.Address != "me@example.com" || f.acc.Mailbox.ID != mailbox {
		t.Fatalf("ran %+v for %+v", f.rule, f.acc)
	}
	w = call(t, h, "/internal/v1/calendars/copy-rules/remove", ruleBody(`{"id":"`+ruleID+`"}`))
	if w.Code != 200 || f.gone != ruleID || w.Body.String() != "{\"removed\":3}\n" {
		t.Fatalf("remove: %d %s %q", w.Code, w.Body, f.gone)
	}
	// a rule without valid ids, and none at all, are refused before the engine
	for _, b := range []string{ruleBody(`{"id":"x","a":"` + ruleA + `","b":"` + ruleB + `"}`), `{"tenant":"` + tenant + `","mailbox":"` + mailbox + `","address":"me@example.com"}`} {
		if w := call(t, h, "/internal/v1/calendars/copy-rules/run", b); w.Code != 400 {
			t.Fatalf("%s: %d", b, w.Code)
		}
	}
	// the engine's refusals as codes
	for err, want := range map[error]struct {
		status int
		code   string
	}{caldav.ErrBadRule: {400, "invalid_rule"}, caldav.ErrNoEvents: {409, "no_events"}, caldav.ErrNotFound: {404, "not_found"}, caldav.ErrBusy: {429, "busy"}} {
		f.err = err
		w := call(t, h, "/internal/v1/calendars/copy-rules/run", ruleBody(`{"id":"`+ruleID+`","a":"`+ruleA+`","b":"`+ruleB+`","direction":"a-to-b"}`))
		if w.Code != want.status || errorOf(t, w) != want.code {
			t.Fatalf("%v: %d %s", err, w.Code, w.Body)
		}
	}
	// a calendar store that runs no rules answers 503
	if w := call(t, Handler(&fakeCal{}, nil, nil, token, quiet), "/internal/v1/calendars/copy-rules/remove", ruleBody(`{"id":"`+ruleID+`"}`)); w.Code != 503 {
		t.Fatalf("no rules: %d", w.Code)
	}
}
