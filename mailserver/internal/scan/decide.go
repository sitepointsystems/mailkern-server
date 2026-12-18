// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package scan

import "slices"

// Action is what an infected message gets under a tenant's policy (virus_action).
type Action string

const (
	Reject     Action = "reject"
	Quarantine Action = "quarantine"
)

// OnUnscanned is what a message gets under a tenant's policy when it could not be scanned (virus_unscanned).
type OnUnscanned string

const (
	Defer  OnUnscanned = "defer"  // fail closed: 451, the sender retries
	Accept OnUnscanned = "accept" // fail open: delivered with X-Mailkern-Virus: unscanned (…)
)

// Policy is one recipient tenant's virus policy (docs/VIRUS-SCANNING.md, section 3).
type Policy struct {
	Scan      bool        // virus_scan: on or off
	Action    Action      // virus_action
	Unscanned OnUnscanned // virus_unscanned
}

// DefaultPolicy is the platform's default of D15 to D17 (section 12): scanning on, an infected message refused,
// a message that could not be scanned deferred.
var DefaultPolicy = Policy{Scan: true, Action: Reject, Unscanned: Defer}

// Sender is the sending mailbox's tenant's policy for the mail it sends (section 2.2, slice V4): virus_outbound and
// virus_unscanned. An infected message is always refused: quarantine and tag have no meaning for mail going out.
type Sender struct {
	Scan      bool        // virus_outbound: on or off
	Unscanned OnUnscanned // virus_unscanned, the same setting as for received mail
}

// DefaultSender is the platform's default of D17 and D18: sent mail scanned, a message that could not be scanned
// deferred.
var DefaultSender = Sender{Scan: true, Unscanned: Defer}

// DecideSent is the decision for a message a mailbox sends (section 2.2): refused when infected, deferred when it
// could not be scanned and the policy fails closed (or the deferral is Permanent), otherwise sent. An OnUnscanned
// other than accept counts as defer.
func DecideSent(v Verdict, p Sender) Outcome {
	return Decide(v, []Policy{{Scan: true, Action: Reject, Unscanned: p.Unscanned}})
}

// Decision is what happens to the message, or to one recipient's copy.
type Decision string

const (
	DecideAccept     Decision = "accept"     // taken as today (clean, scanning off, or fail open)
	DecideQuarantine Decision = "quarantine" // taken, the copy held
	DecideReject     Decision = "reject"     // refused: 550 inbound, 554 outbound
	DecideDefer      Decision = "defer"      // refused for now: 451, or 552 when Permanent
)

// Outcome is Decide's answer: the message's decision (the one SMTP answer), each recipient's in the order of the
// policies, and whether the recipients' policies differ (the trace's mixed_policies).
type Outcome struct {
	Verdict    Verdict
	Decision   Decision
	Recipients []Decision
	Mixed      bool
}

// Permanent says a deferral cannot be cured by a retry: the message is larger than the scanner takes, so fail
// closed answers 552 5.3.4 and not 451 (section 5).
func (o Outcome) Permanent() bool {
	return o.Decision == DecideDefer && o.Verdict.Result == Unscanned && o.Verdict.Reason == ReasonTooLarge
}

// Wanted says whether a scan is needed at all: when at least one recipient's tenant has scanning on.
func Wanted(policies []Policy) bool {
	return slices.ContainsFunc(policies, func(p Policy) bool { return p.Scan })
}

// Decide is the decision of section 2.1 for several recipients with their own policies. SMTP has one answer for
// all of them:
//   - a recipient whose tenant has scanning off gets the message as today, even an infected one;
//   - infected: rejected only when every recipient's policy rejects; otherwise taken, and each recipient whose
//     policy rejects or quarantines gets its copy in quarantine;
//   - not scanned: when any scanning recipient's tenant fails closed, the whole message is deferred for all of
//     them; otherwise it is taken;
//   - clean: taken.
//
// A result Decide does not know counts as Unscanned, an Action other than quarantine as reject and an OnUnscanned
// other than accept as defer: an unknown value never makes it less strict. With no policies the message is taken.
func Decide(v Verdict, policies []Policy) Outcome {
	o := Outcome{Verdict: v, Decision: DecideAccept, Recipients: make([]Decision, len(policies))}
	for i := range o.Recipients {
		o.Recipients[i] = DecideAccept
	}
	o.Mixed = slices.ContainsFunc(policies, func(p Policy) bool { return p != policies[0] })
	switch v.Result {
	case Clean:
		return o
	case Infected:
		all := len(policies) > 0
		for i, p := range policies {
			switch {
			case !p.Scan:
				all = false
			case p.Action == Quarantine:
				o.Recipients[i] = DecideQuarantine
				all = false
			default:
				o.Recipients[i] = DecideReject
			}
		}
		if all {
			o.Decision = DecideReject
			return o
		}
		for i, d := range o.Recipients {
			if d == DecideReject {
				o.Recipients[i] = DecideQuarantine
			}
			if o.Recipients[i] == DecideQuarantine {
				o.Decision = DecideQuarantine
			}
		}
		return o
	default:
		if slices.ContainsFunc(policies, func(p Policy) bool { return p.Scan && p.Unscanned != Accept }) {
			o.Decision = DecideDefer
			for i := range o.Recipients {
				o.Recipients[i] = DecideDefer
			}
		}
		return o
	}
}

// MaxHeaderBytes is the longest value Header gives, so the field stays within the 998 bytes a line may have
// (RFC 5322, section 2.1.1). Eight names of the greatest length would not.
const MaxHeaderBytes = 900

// Header is the X-Mailkern-Virus value for a verdict (section 8): "clean (clamav 1.5.5/28196)",
// "unscanned (scanner unavailable)", "infected (Eicar-Test-Signature)". It is one line of printable ASCII
// whatever the verdict holds, at most MaxHeaderBytes long: names that no longer fit are left out.
func Header(v Verdict) string {
	v = v.clean()
	switch v.Result {
	case Clean:
		switch {
		case v.Engine == "":
			return "clean"
		case v.Signatures == "":
			return "clean (" + v.Engine + ")"
		default:
			return "clean (" + v.Engine + "/" + v.Signatures + ")"
		}
	case Infected:
		if len(v.Names) == 0 {
			return "infected"
		}
		list := v.Names[0]
		for _, n := range v.Names[1:] {
			if len("infected ()")+len(list)+len(", ")+len(n) > MaxHeaderBytes {
				break
			}
			list += ", " + n
		}
		return "infected (" + list + ")"
	default:
		return "unscanned (" + reasonText[v.Reason] + ")"
	}
}

var reasonText = map[string]string{
	ReasonUnavailable: "scanner unavailable",
	ReasonTimeout:     "scan timed out",
	ReasonBusy:        "scanner busy",
	ReasonTooLarge:    "message too large to scan",
	ReasonError:       "scanner error",
}
