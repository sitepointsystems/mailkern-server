// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"errors"
	"slices"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// Virus is the virus scan of mail received on 25 (docs/VIRUS-SCANNING.md, section 8, "Headers"): what the scanner said
// (scan.Verdict, checked on reading) and what it means for each copy.
type Virus struct {
	Result     string   `json:"result"`
	Names      []string `json:"names,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Engine     string   `json:"engine,omitempty"`
	Signatures string   `json:"signatures,omitempty"`
	// Copies is each recipient's outcome, in the order of Recipients: CopyAccept, CopyQuarantine or CopyOff.
	Copies []string `json:"copies"`
}

// What a virus scan means for a copy.
const (
	CopyAccept     = string(scan.DecideAccept)
	CopyQuarantine = string(scan.DecideQuarantine)
	CopyOff        = "off" // the recipient's tenant has scanning off: as if nothing was scanned
)

// newVirus is the envelope's form of the server's outcome; nil when nothing was scanned.
func newVirus(o *smtpd.VirusOutcome) *Virus {
	if o == nil {
		return nil
	}
	v := &Virus{Result: string(o.Verdict.Result), Names: slices.Clone(o.Verdict.Names), Reason: o.Verdict.Reason,
		Engine: o.Verdict.Engine, Signatures: o.Verdict.Signatures, Copies: make([]string, len(o.Recipients))}
	for i, c := range o.Recipients {
		v.Copies[i] = string(c) // accept or quarantine: a refused or deferred message is never committed
		if i < len(o.Off) && o.Off[i] {
			v.Copies[i] = CopyOff
		}
	}
	return v
}

func (v *Virus) check(recipients int) error {
	fits := func(s string) bool { return len(s) <= scan.MaxNameBytes && textOnly(s) }
	if !fits(v.Engine) || !fits(v.Signatures) || len(v.Names) > scan.MaxNames ||
		slices.ContainsFunc(v.Names, func(s string) bool { return s == "" || !fits(s) }) {
		return errors.New("envelope: bad virus names")
	}
	taken := CopyAccept
	switch scan.Result(v.Result) {
	case scan.Clean:
	case scan.Infected:
		taken = CopyQuarantine // an infected copy is never delivered to a tenant that has scanning on
	case scan.Unscanned:
		switch v.Reason {
		case scan.ReasonUnavailable, scan.ReasonTimeout, scan.ReasonBusy, scan.ReasonTooLarge, scan.ReasonError:
		default:
			return errors.New("envelope: bad virus reason")
		}
	default:
		return errors.New("envelope: bad virus result")
	}
	if v.Reason != "" && v.Result != string(scan.Unscanned) || len(v.Names) > 0 && v.Result != string(scan.Infected) {
		return errors.New("envelope: a virus reason or name its result does not have")
	}
	if len(v.Copies) != recipients || slices.ContainsFunc(v.Copies, func(c string) bool { return c != taken && c != CopyOff }) {
		return errors.New("envelope: bad virus outcomes")
	}
	return nil
}

// HeldForVirus reports whether the copy of the recipient at index i of Recipients is held for a virus.
func (e Envelope) HeldForVirus(i int) bool {
	return e.Virus != nil && i >= 0 && i < len(e.Virus.Copies) && e.Virus.Copies[i] == CopyQuarantine
}

// VirusHeaderFor is the X-Mailkern-Virus value for a recipient's copy; false when the message was not scanned, or not
// for this recipient. An address that is no recipient is one a recipient's mail rule forwards to: its copy comes from
// one that was delivered, so an infected one is from a tenant with scanning off, and has no field either.
func (e Envelope) VirusHeaderFor(rcpt string) (string, bool) {
	if e.Virus == nil {
		return "", false
	}
	if i := slices.Index(e.Recipients, rcpt); i >= 0 {
		if i >= len(e.Virus.Copies) || e.Virus.Copies[i] == CopyOff {
			return "", false
		}
	} else if e.Virus.Result == string(scan.Infected) {
		return "", false
	}
	return scan.Header(scan.Verdict{Result: scan.Result(e.Virus.Result), Names: e.Virus.Names, Reason: e.Virus.Reason,
		Engine: e.Virus.Engine, Signatures: e.Virus.Signatures}), true
}
