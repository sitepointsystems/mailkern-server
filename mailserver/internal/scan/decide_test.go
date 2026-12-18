// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package scan

import (
	"slices"
	"testing"
)

var (
	rejectDefer      = Policy{Scan: true, Action: Reject, Unscanned: Defer}
	rejectAccept     = Policy{Scan: true, Action: Reject, Unscanned: Accept}
	quarantineDefer  = Policy{Scan: true, Action: Quarantine, Unscanned: Defer}
	quarantineAccept = Policy{Scan: true, Action: Quarantine, Unscanned: Accept}
	off              = Policy{Scan: false, Action: Reject, Unscanned: Defer}
	unknown          = Policy{Scan: true, Action: "delete", Unscanned: "maybe"}
)

const (
	A = DecideAccept
	Q = DecideQuarantine
	R = DecideReject
	D = DecideDefer
)

func TestDecide(t *testing.T) {
	infected := Verdict{Result: Infected, Names: []string{"Test.Virus"}}
	clean := Verdict{Result: Clean}
	cases := []struct {
		name       string
		v          Verdict
		policies   []Policy
		decision   Decision
		recipients []Decision
		mixed      bool
	}{
		{"clean, one", clean, []Policy{rejectDefer}, A, []Decision{A}, false},
		{"clean, several", clean, []Policy{rejectDefer, quarantineAccept, off}, A, []Decision{A, A, A}, true},
		{"no recipients", infected, nil, A, []Decision{}, false},

		{"infected, reject", infected, []Policy{rejectDefer}, R, []Decision{R}, false},
		{"infected, all reject", infected, []Policy{rejectDefer, rejectAccept}, R, []Decision{R, R}, true},
		{"infected, the same policy twice", infected, []Policy{rejectDefer, rejectDefer}, R, []Decision{R, R}, false},
		{"infected, quarantine", infected, []Policy{quarantineDefer}, Q, []Decision{Q}, false},
		{"infected, reject and quarantine", infected, []Policy{rejectDefer, quarantineDefer}, Q, []Decision{Q, Q}, true},
		{"infected, scanning off", infected, []Policy{off}, A, []Decision{A}, false},
		{"infected, reject and off", infected, []Policy{rejectDefer, off}, Q, []Decision{Q, A}, true},
		{"infected, quarantine and off", infected, []Policy{off, quarantineAccept}, Q, []Decision{A, Q}, true},
		{"infected, unknown action rejects", infected, []Policy{unknown}, R, []Decision{R}, false},

		{"unscanned, defer", Unscannable(ReasonUnavailable), []Policy{rejectDefer}, D, []Decision{D}, false},
		{"unscanned, accept", Unscannable(ReasonTimeout), []Policy{rejectAccept}, A, []Decision{A}, false},
		{"unscanned, one defers", Unscannable(ReasonBusy), []Policy{quarantineAccept, quarantineDefer}, D, []Decision{D, D}, true},
		{"unscanned, defer but off", Unscannable(ReasonError), []Policy{off, rejectAccept}, A, []Decision{A, A}, true},
		{"unscanned, all off", Unscannable(ReasonError), []Policy{off}, A, []Decision{A}, false},
		{"unscanned, unknown defers", Unscannable(ReasonError), []Policy{unknown}, D, []Decision{D}, false},
		{"unknown result counts as unscanned", Verdict{Result: "odd"}, []Policy{rejectDefer}, D, []Decision{D}, false},
		{"empty result counts as unscanned", Verdict{}, []Policy{rejectAccept}, A, []Decision{A}, false},
	}
	for _, c := range cases {
		o := Decide(c.v, c.policies)
		if o.Decision != c.decision || !slices.Equal(o.Recipients, c.recipients) || o.Mixed != c.mixed {
			t.Errorf("%s: %s %v mixed=%v; want %s %v mixed=%v", c.name, o.Decision, o.Recipients, o.Mixed, c.decision, c.recipients, c.mixed)
		}
		if o.Verdict.Result != c.v.Result {
			t.Errorf("%s: the outcome lost its verdict", c.name)
		}
	}
}

// Every mix of up to three recipients from the policy set, against each result: the rules of section 2.1 hold.
func TestDecideEveryMix(t *testing.T) {
	all := []Policy{rejectDefer, rejectAccept, quarantineDefer, quarantineAccept, off}
	results := []Verdict{{Result: Clean}, {Result: Infected, Names: []string{"x"}}, Unscannable(ReasonUnavailable)}
	var mixes [][]Policy
	for _, a := range all {
		mixes = append(mixes, []Policy{a})
		for _, b := range all {
			mixes = append(mixes, []Policy{a, b})
			for _, c := range all {
				mixes = append(mixes, []Policy{a, b, c})
			}
		}
	}
	for _, v := range results {
		for _, ps := range mixes {
			o := Decide(v, ps)
			if len(o.Recipients) != len(ps) {
				t.Fatalf("%v: %d recipients", ps, len(o.Recipients))
			}
			for i, p := range ps {
				d := o.Recipients[i]
				if !p.Scan && d != A && !(v.Result == Unscanned && d == D) {
					t.Errorf("%s %v: recipient %d with scanning off got %s", v.Result, ps, i, d)
				}
				if v.Result == Clean && d != A {
					t.Errorf("clean %v: recipient %d got %s", ps, i, d)
				}
				if d == R && o.Decision != R {
					t.Errorf("%s %v: a copy is rejected but the message is %s", v.Result, ps, o.Decision)
				}
			}
			everyReject := !slices.ContainsFunc(ps, func(p Policy) bool { return !p.Scan || p.Action == Quarantine })
			if v.Result == Infected && (o.Decision == R) != everyReject {
				t.Errorf("infected %v: %s, every recipient rejects: %v", ps, o.Decision, everyReject)
			}
			anyDefer := slices.ContainsFunc(ps, func(p Policy) bool { return p.Scan && p.Unscanned == Defer })
			if v.Result == Unscanned && (o.Decision == D) != anyDefer {
				t.Errorf("unscanned %v: %s, a recipient defers: %v", ps, o.Decision, anyDefer)
			}
			if v.Result == Infected && o.Decision == A && Wanted(ps) {
				t.Errorf("infected %v: accepted although a recipient scans", ps)
			}
		}
	}
}

func TestPermanent(t *testing.T) {
	if !Decide(Unscannable(ReasonTooLarge), []Policy{rejectDefer}).Permanent() {
		t.Fatal("too large under defer is permanent (552)")
	}
	if Decide(Unscannable(ReasonTimeout), []Policy{rejectDefer}).Permanent() {
		t.Fatal("a timeout is not permanent")
	}
	if Decide(Unscannable(ReasonTooLarge), []Policy{rejectAccept}).Permanent() {
		t.Fatal("too large under accept is not a deferral")
	}
}

// Sent mail (section 2.2): an infected message is refused whatever the policy says, never held; a message that could
// not be scanned is deferred unless the tenant accepts it unscanned.
func TestDecideSent(t *testing.T) {
	cases := []struct {
		name      string
		v         Verdict
		p         Sender
		decision  Decision
		permanent bool
	}{
		{"clean", Verdict{Result: Clean}, DefaultSender, A, false},
		{"infected", Verdict{Result: Infected, Names: []string{"x"}}, DefaultSender, R, false},
		{"infected, fail open", Verdict{Result: Infected, Names: []string{"x"}}, Sender{Scan: true, Unscanned: Accept}, R, false},
		{"unavailable, defer", Unscannable(ReasonUnavailable), DefaultSender, D, false},
		{"unavailable, accept", Unscannable(ReasonUnavailable), Sender{Scan: true, Unscanned: Accept}, A, false},
		{"too large, defer", Unscannable(ReasonTooLarge), DefaultSender, D, true},
		{"unknown unscanned defers", Unscannable(ReasonBusy), Sender{Scan: true, Unscanned: "maybe"}, D, false},
		{"unknown result defers", Verdict{Result: "odd"}, DefaultSender, D, false},
	}
	for _, c := range cases {
		o := DecideSent(c.v, c.p)
		if o.Decision != c.decision || o.Permanent() != c.permanent || o.Mixed || len(o.Recipients) != 1 {
			t.Errorf("%s: %s permanent=%v mixed=%v; want %s permanent=%v", c.name, o.Decision, o.Permanent(), o.Mixed, c.decision, c.permanent)
		}
	}
	if !DefaultSender.Scan || DefaultSender.Unscanned != Defer {
		t.Fatal("the platform scans sent mail by default and defers what it cannot scan (D17, D18)")
	}
}

func TestWanted(t *testing.T) {
	if Wanted(nil) || Wanted([]Policy{off, off}) {
		t.Fatal("nobody scans")
	}
	if !Wanted([]Policy{off, quarantineAccept}) || !Wanted([]Policy{DefaultPolicy}) {
		t.Fatal("someone scans")
	}
}
