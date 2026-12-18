// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

const virusJSON = `"virus":{"result":"infected","names":["Test.Marker"],"engine":"clamav 1.5.5","signatures":"28196","copies":["quarantine","off"]}`

// scanned is the valid envelope (two recipients) in version 2 with a virus block.
func scanned(block string) string {
	v2 := strings.Replace(validEnvelope, `"version":1`, `"version":2`, 1)
	return strings.Replace(v2, `"verdict":"accept"`, `"verdict":"accept",`+block, 1)
}

func TestReadEnvelopeWithAVirusScan(t *testing.T) {
	e, err := ReadEnvelope([]byte(scanned(virusJSON)))
	if err != nil {
		t.Fatal(err)
	}
	// held for the one who scans, as the spam verdict says for the one with scanning off
	if !e.HeldForVirus(0) || e.HeldForVirus(1) || e.HeldForVirus(-1) || e.HeldForVirus(2) ||
		e.VerdictOf(0) != VerdictQuarantine || e.VerdictOf(1) != VerdictAccept || e.SpamVerdictOf(0) != VerdictAccept ||
		e.VerdictFor("known@example.com") != VerdictQuarantine || e.VerdictFor("Postmaster") != VerdictAccept ||
		e.SpamVerdictFor("known@example.com") != VerdictAccept || e.VerdictFor("x@example.com") != VerdictAccept {
		t.Fatalf("%+v", e.Virus)
	}
	if h, ok := e.VirusHeaderFor("known@example.com"); !ok || h != "infected (Test.Marker)" {
		t.Fatalf("%q %v", h, ok)
	}
	for _, rcpt := range []string{"Postmaster", "forwarded@example.com"} {
		if h, ok := e.VirusHeaderFor(rcpt); ok {
			t.Fatalf("%s: %q", rcpt, h)
		}
	}
	for block, want := range map[string]string{
		`"virus":{"result":"clean","engine":"clamav 1.5.5","signatures":"28196","copies":["accept","accept"]}`: "clean (clamav 1.5.5/28196)",
		`"virus":{"result":"clean","copies":["accept","off"]}`:                                                 "clean",
		`"virus":{"result":"unscanned","reason":"unavailable","copies":["accept","accept"]}`:                   "unscanned (scanner unavailable)",
	} {
		e, err := ReadEnvelope([]byte(scanned(block)))
		if err != nil {
			t.Fatalf("%s: %v", block, err)
		}
		// a copy a mail rule forwards was scanned too
		for _, rcpt := range []string{"known@example.com", "forwarded@example.com"} {
			if h, ok := e.VirusHeaderFor(rcpt); !ok || h != want || e.VerdictFor(rcpt) != VerdictAccept {
				t.Fatalf("%s: %q %v", rcpt, h, ok)
			}
		}
	}
	// version 2 without a scan, and version 1: not scanned
	for _, data := range []string{strings.Replace(validEnvelope, `"version":1`, `"version":2`, 1), validEnvelope} {
		e, err := ReadEnvelope([]byte(data))
		if err != nil || e.Virus != nil {
			t.Fatalf("%+v %v", e.Virus, err)
		}
		if _, ok := e.VirusHeaderFor("known@example.com"); ok {
			t.Fatal("a field for a message that was not scanned")
		}
	}
}

func TestReadEnvelopeRefusesABadVirusScan(t *testing.T) {
	swap := func(old, new string) string {
		if !strings.Contains(virusJSON, old) {
			t.Fatalf("the sample lacks %q", old)
		}
		return scanned(strings.Replace(virusJSON, old, new, 1))
	}
	for name, bad := range map[string]string{
		"in version 1":                 strings.Replace(scanned(virusJSON), `"version":2`, `"version":1`, 1),
		"on a submission":              strings.Replace(scanned(virusJSON), `"tls":true,`, `"tls":true,"auth":"known@example.com",`, 1),
		"an unknown result":            swap(`"infected"`, `"dirty"`),
		"no result":                    swap(`"result":"infected",`, ``),
		"a name with CRLF":             swap(`Test.Marker`, `Test\r\nX: y`),
		"an empty name":                swap(`"Test.Marker"`, `""`),
		"a long name":                  swap(`Test.Marker`, strings.Repeat("a", 129)),
		"nine names":                   swap(`"Test.Marker"`, `"a","a","a","a","a","a","a","a","a"`),
		"an engine with CRLF":          swap(`clamav 1.5.5`, `clamav\r\nX: y`),
		"long signatures":              swap(`28196`, strings.Repeat("1", 129)),
		"a reason on an infected one":  swap(`"engine"`, `"reason":"busy","engine"`),
		"an infected copy delivered":   swap(`["quarantine","off"]`, `["accept","off"]`),
		"a copy refused":               swap(`["quarantine","off"]`, `["reject","off"]`),
		"too few copies":               swap(`["quarantine","off"]`, `["quarantine"]`),
		"no copies":                    swap(`,"copies":["quarantine","off"]`, ``),
		"an unknown field":             swap(`"engine"`, `"x":1,"engine"`),
		"a clean copy held":            scanned(`"virus":{"result":"clean","copies":["quarantine","accept"]}`),
		"names on a clean one":         scanned(`"virus":{"result":"clean","names":["a"],"copies":["accept","accept"]}`),
		"an unknown reason":            scanned(`"virus":{"result":"unscanned","reason":"tired","copies":["accept","accept"]}`),
		"unscanned without its reason": scanned(`"virus":{"result":"unscanned","copies":["accept","accept"]}`),
	} {
		if _, err := ReadEnvelope([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// What the server decided is what the entry on disk says, in version 2.
func TestTheVirusScanIsRecorded(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	env := testEnvelope()
	env.Spam = &smtpd.SpamOutcome{Outcome: spam.Accept}
	policies := make([]scan.Policy, len(env.Recipients))
	off := make([]bool, len(env.Recipients))
	for i := range policies {
		policies[i] = scan.Policy{Scan: true, Action: scan.Quarantine, Unscanned: scan.Defer}
	}
	last := len(policies) - 1
	policies[last].Scan, off[last] = false, true
	v := scan.Verdict{Result: scan.Infected, Names: []string{"Test.Marker"}, Engine: "clamav 1.5.5", Signatures: "28196"}
	env.Virus = &smtpd.VirusOutcome{Outcome: scan.Decide(v, policies), Off: off}
	if err := put(s, env, []byte(sample)); err != nil {
		t.Fatal(err)
	}
	e, _ := readEntry(t, s.cfg.Dir, env.TraceID)
	if e.Version != 2 || e.Virus == nil || e.Virus.Result != "infected" || e.Virus.Names[0] != "Test.Marker" || e.Virus.Copies[last] != CopyOff {
		t.Fatalf("%+v", e.Virus)
	}
	for i := range last {
		if !e.HeldForVirus(i) {
			t.Fatalf("copy %d is not held", i)
		}
	}
	if e.VerdictOf(last) != VerdictAccept {
		t.Fatal("the copy of a tenant with scanning off is held")
	}
}
