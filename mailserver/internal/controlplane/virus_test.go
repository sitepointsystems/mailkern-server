// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"errors"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// The tenant's virus policy in the recipients answer (docs/VIRUS-SCANNING.md, section 3): all three values, each one
// the contract knows. Absent, as from a control plane before it: scanning off, so nothing changes until it knows.
func TestTheVirusPolicyDecodes(t *testing.T) {
	const policy = `{"scan": "on", "action": "quarantine", "unscanned": "accept", "outbound": "off"}`
	base := string(fixture(t, "mailbox.json"))
	if strings.Count(base, `"virus_policy": `+policy+`,`) != 1 {
		t.Fatal("the fixture's virus_policy is not the test's")
	}
	m, err := DecodeMailbox([]byte(base))
	if err != nil || m.Virus != (scan.Policy{Scan: true, Action: scan.Quarantine, Unscanned: scan.Accept}) || m.VirusSent != (scan.Sender{Unscanned: scan.Accept}) {
		t.Fatalf("%+v %+v %v", m.Virus, m.VirusSent, err)
	}
	if m, err := DecodeMailbox(fixture(t, "auth-ok.json")); err != nil || m.Virus != scan.DefaultPolicy || m.VirusSent != scan.DefaultSender {
		t.Fatalf("%+v %+v %v", m.Virus, m.VirusSent, err)
	}
	without := strings.Replace(base, `"virus_policy": `+policy+`,`, ``, 1)
	if m, err := DecodeMailbox([]byte(without)); err != nil || m.Virus.Scan || m.VirusSent.Scan {
		t.Fatalf("%+v %v", m.Virus, err)
	}
	off := strings.Replace(base, policy, `{"scan": "off", "action": "reject", "unscanned": "defer", "outbound": "on"}`, 1)
	if m, err := DecodeMailbox([]byte(off)); err != nil || m.Virus != (scan.Policy{Action: scan.Reject, Unscanned: scan.Defer}) || m.VirusSent != scan.DefaultSender {
		t.Fatalf("%+v %+v %v", m.Virus, m.VirusSent, err)
	}
	// a control plane of V3, before outbound: sent mail is not scanned, received mail is as it says
	v3 := strings.Replace(base, policy, `{"scan": "on", "action": "reject", "unscanned": "defer"}`, 1)
	if m, err := DecodeMailbox([]byte(v3)); err != nil || m.Virus != scan.DefaultPolicy || m.VirusSent.Scan {
		t.Fatalf("%+v %+v %v", m.Virus, m.VirusSent, err)
	}
	for _, bad := range []string{
		`{}`,
		`{"scan": "on", "action": "quarantine"}`,
		`{"scan": true, "action": "quarantine", "unscanned": "accept"}`,
		`{"scan": "yes", "action": "quarantine", "unscanned": "accept"}`,
		`{"scan": "on", "action": "delete", "unscanned": "accept"}`,
		`{"scan": "on", "action": "quarantine", "unscanned": "reject"}`,
		`{"scan": "on", "action": "quarantine", "unscanned": "accept", "outbound": "yes"}`,
		`{"scan": "on", "action": "quarantine", "unscanned": "accept", "outbound": true}`,
		`{"scan": "on", "action": "quarantine", "unscanned": "accept", "outbound": "on", "other": "on"}`,
	} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, policy, bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestTheDirectoryGivesTheVirusPolicy(t *testing.T) {
	_, c := newFake(t)
	d := NewDirectory(c)
	p, ok := d.VirusPolicy(ctx, smtpd.Path{Local: "One", Domain: "mail.example.com"})
	if !ok || p != (scan.Policy{Scan: true, Action: scan.Quarantine, Unscanned: scan.Accept}) {
		t.Fatalf("%+v %v", p, ok)
	}
	for _, p := range []smtpd.Path{{Local: "nobody", Domain: "mail.example.com"}, {Local: "Postmaster", Postmaster: true}, {Local: "one", Domain: "[192.0.2.1]", Literal: true}} {
		if _, ok := d.VirusPolicy(ctx, p); ok {
			t.Fatalf("%v has a policy", p)
		}
	}
}

// validSent is what a decoded policy for sent mail may be (the fuzz targets): off, or on with defer or accept.
func validSent(s scan.Sender) bool {
	return s == (scan.Sender{}) || s.Unscanned == scan.Defer || s.Unscanned == scan.Accept
}

// The policy for sent mail (V4), from the same cached answer: the fixture's mailbox does not scan what it sends.
func TestTheDirectoryGivesTheSendersVirusPolicy(t *testing.T) {
	_, c := newFake(t)
	d := NewDirectory(c)
	if p, ok := d.SenderVirusPolicy(ctx, "One@mail.example.com"); !ok || p != (scan.Sender{Unscanned: scan.Accept}) {
		t.Fatalf("%+v %v", p, ok)
	}
	if _, ok := d.SenderVirusPolicy(ctx, "nobody@mail.example.com"); ok {
		t.Fatal("an unknown mailbox has a policy")
	}
}

// The key's answer carries its tenant's virus_policy (V4): the policy for what the key sends. Absent, as from a
// control plane before it: off. A bad one is the control plane being away.
func TestTheKeyLoginCarriesThePolicyForSentMail(t *testing.T) {
	k, err := DecodeKeyLogin(fixture(t, "auth-key.json"))
	if err != nil || k.VirusSent != (scan.Sender{Scan: true, Unscanned: scan.Accept}) {
		t.Fatalf("%+v %v", k, err)
	}
	const head = `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":null`
	if k, err := DecodeKeyLogin([]byte(head + `}`)); err != nil || k.VirusSent.Scan {
		t.Fatalf("%+v %v", k, err)
	}
	for _, bad := range []string{`{}`, `{"scan": "on", "action": "reject", "unscanned": "defer", "outbound": "maybe"}`, `"on"`} {
		if _, err := DecodeKeyLogin([]byte(head + `,"virus_policy":` + bad + `}`)); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
