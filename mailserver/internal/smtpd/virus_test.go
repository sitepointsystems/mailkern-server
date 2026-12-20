// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// virusRecipients are recipients whose tenants have virus policies, by local part; one without is not known to the
// policy source. All have the allow lists of lists.
type virusRecipients struct {
	fakeRecipients
	policies map[string]scan.Policy
	lists    map[string]spam.Lists
}

func (v *virusRecipients) VirusPolicy(_ context.Context, r Path) (scan.Policy, bool) {
	p, ok := v.policies[r.Local]
	return p, ok
}

func (v *virusRecipients) SenderLists(_ context.Context, r Path) (spam.Lists, bool) {
	l, ok := v.lists[r.Local]
	return l, ok
}

// countingScanner is a fixed scanner that keeps what it was given.
type countingScanner struct {
	scan.Scanner
	calls  atomic.Int32
	last   atomic.Value // string
	parsed atomic.Bool
}

func (c *countingScanner) Scan(ctx context.Context, m scan.Message) scan.Verdict {
	c.calls.Add(1)
	b, _ := io.ReadAll(io.NewSectionReader(m.R, 0, m.Size))
	c.last.Store(string(b))
	c.parsed.Store(m.Parsed != nil)
	return c.Scanner.Scan(ctx, m)
}

var (
	foundVirus   = scan.Verdict{Result: scan.Infected, Names: []string{"Test.Marker", "Test.Other"}, Engine: "clamav 1.5.5", Signatures: "28196", Bytes: 100, Took: 41 * time.Millisecond}
	foundNothing = scan.Verdict{Result: scan.Clean, Engine: "clamav 1.5.5", Signatures: "28196", Bytes: 100, Took: 7 * time.Millisecond}

	holds     = scan.Policy{Scan: true, Action: scan.Quarantine, Unscanned: scan.Defer}
	failsOpen = scan.Policy{Scan: true, Action: scan.Reject, Unscanned: scan.Accept}
	scansOff  = scan.Policy{Scan: false, Action: scan.Reject, Unscanned: scan.Defer}
)

func virusServer(t *testing.T, v scan.Verdict, policies map[string]scan.Policy) (*Server, *fakeDeliverer, *countingScanner, *trace.Memory) {
	t.Helper()
	del := &fakeDeliverer{readable: true}
	srv, _ := newTestServer(t, nil, &virusRecipients{policies: policies}, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	sc := &countingScanner{Scanner: scan.Fixed(v)}
	srv.SetScan(sc)
	m := &trace.Memory{}
	srv.SetTrace(m)
	return srv, del, sc, m
}

// virusEvent is the data of the first message's virus_verdict event, "" when there is none.
func virusEvent(t *testing.T, m *trace.Memory) string {
	t.Helper()
	for _, e := range m.Events(traceid.Message(connectionOf(t, m), 1)) {
		if e.Name == trace.VirusVerdict {
			return data(t, e)
		}
	}
	return ""
}

// The one SMTP answer for each verdict and policy of one recipient (docs/VIRUS-SCANNING.md, sections 2.1 and 5).
func TestTheAnswerForEachVerdictAndPolicy(t *testing.T) {
	unscanned := func(reason string) scan.Verdict { return scan.Unscannable(reason) }
	for name, c := range map[string]struct {
		verdict scan.Verdict
		policy  *scan.Policy // nil: not known, so the platform's default
		code    int
		text    []string
		copy    scan.Decision // when taken
		count   string
	}{
		"a virus is refused, with its first name": {foundVirus, nil, 550, []string{"5.7.1", "Message refused: it contains a virus (Test.Marker)"}, "", CountVirusInfected},
		"a virus without a name":                  {scan.Verdict{Result: scan.Infected}, nil, 550, []string{"5.7.1", "it contains a virus"}, "", CountVirusInfected},
		"a virus is held":                         {foundVirus, &holds, 250, nil, scan.DecideQuarantine, CountVirusInfected},
		"clean":                                   {foundNothing, nil, 250, nil, scan.DecideAccept, CountVirusClean},
		"the scanner is away":                     {unscanned(scan.ReasonUnavailable), nil, 451, []string{"4.3.0", "could not be checked for viruses; try again later"}, "", "virus_unscanned_unavailable"},
		"the scan timed out":                      {unscanned(scan.ReasonTimeout), &holds, 451, []string{"4.3.0"}, "", "virus_unscanned_timeout"},
		"the scanner is busy":                     {unscanned(scan.ReasonBusy), nil, 451, []string{"4.3.0"}, "", "virus_unscanned_busy"},
		"the scanner answered an error":           {unscanned(scan.ReasonError), nil, 451, []string{"4.3.0"}, "", "virus_unscanned_error"},
		"too large is permanent":                  {unscanned(scan.ReasonTooLarge), nil, 552, []string{"5.3.4", "Message too large to be checked for viruses"}, "", "virus_unscanned_too_large"},
		"failing open takes it":                   {unscanned(scan.ReasonUnavailable), &failsOpen, 250, nil, scan.DecideAccept, "virus_unscanned_unavailable"},
		"failing open takes a large one":          {unscanned(scan.ReasonTooLarge), &failsOpen, 250, nil, scan.DecideAccept, "virus_unscanned_too_large"},
		"failing open still refuses a virus":      {foundVirus, &failsOpen, 550, []string{"5.7.1"}, "", CountVirusInfected},
	} {
		t.Run(name, func(t *testing.T) {
			policies := map[string]scan.Policy{}
			if c.policy != nil {
				policies["known"] = *c.policy
			}
			srv, del, sc, m := virusServer(t, c.verdict, policies)
			sendData(t, srv, hamMsg, c.code, c.text...)
			_, committed, aborted := del.counts()
			if taken := c.code == 250; (committed == 1) != taken || (aborted == 1) == taken {
				t.Fatalf("committed %d aborted %d", committed, aborted)
			}
			if sc.calls.Load() != 1 || !strings.HasSuffix(sc.last.Load().(string), hamMsg) || !sc.parsed.Load() {
				t.Fatalf("scanned %d times: %q", sc.calls.Load(), sc.last.Load())
			}
			if c.code == 250 {
				if o := del.envs[0].Virus; o == nil || !slices.Equal(o.Recipients, []scan.Decision{c.copy}) || !slices.Equal(o.Off, []bool{false}) || del.envs[0].Spam == nil {
					t.Fatalf("%+v", o)
				}
			}
			counts := srv.Counters()
			if counts[c.count] != 1 || counts[CountScanMS] != uint64(c.verdict.Took.Milliseconds()) {
				t.Fatalf("%v", counts)
			}
			if deferred := c.code == 451 || c.code == 552; (counts[CountVirusDeferred] == 1) != deferred {
				t.Fatalf("deferred %d", counts[CountVirusDeferred])
			}
			if virusEvent(t, m) == "" {
				t.Fatal("no virus_verdict event")
			}
		})
	}
}

// One answer for recipients of tenants with different policies.
func TestSeveralRecipientsWithTheirOwnVirusPolicies(t *testing.T) {
	away := scan.Unscannable(scan.ReasonUnavailable)
	accept, hold := scan.DecideAccept, scan.DecideQuarantine
	for name, c := range map[string]struct {
		verdict      scan.Verdict
		known, other scan.Policy
		code         int
		copies       []scan.Decision
		off          []bool
	}{
		"both refuse":                       {foundVirus, scan.DefaultPolicy, failsOpen, 550, nil, nil},
		"one refuses, one holds":            {foundVirus, scan.DefaultPolicy, holds, 250, []scan.Decision{hold, hold}, []bool{false, false}},
		"one refuses, one has scanning off": {foundVirus, scan.DefaultPolicy, scansOff, 250, []scan.Decision{hold, accept}, []bool{false, true}},
		"one waits, one takes it":           {away, scan.DefaultPolicy, failsOpen, 451, nil, nil},
		"one waits, one has scanning off":   {away, scansOff, holds, 451, nil, nil},
		"one takes it, one is off":          {away, failsOpen, scansOff, 250, []scan.Decision{accept, accept}, []bool{false, true}},
	} {
		t.Run(name, func(t *testing.T) {
			srv, del, sc, m := virusServer(t, c.verdict, map[string]scan.Policy{"known": c.known, "other": c.other})
			sendTo(t, srv, hamMsg, c.code)
			if sc.calls.Load() != 1 {
				t.Fatalf("scanned %d times", sc.calls.Load())
			}
			if c.code == 250 {
				if o := del.envs[0].Virus; o == nil || !slices.Equal(o.Recipients, c.copies) || !slices.Equal(o.Off, c.off) {
					t.Fatalf("%+v", o)
				}
			} else if _, committed, _ := del.counts(); committed != 0 {
				t.Fatal("stored")
			}
			// every tenant reads this event: it says the policies differ, not whose does what
			if v := virusEvent(t, m); !strings.Contains(v, `"mixed_policies":true`) || strings.Contains(v, "known") || strings.Contains(v, "other@") {
				t.Fatalf("%s", v)
			}
		})
	}
}

// fullRecipients are virusRecipients whose tenants' quarantines are past the backstop, by local part (#1549).
type fullRecipients struct {
	virusRecipients
	full map[string]bool
}

func (f *fullRecipients) QuarantineFull(_ context.Context, r Path) bool { return f.full[r.Local] }

// #1549 (K4): a copy that would be held for a virus while its tenant's quarantine is past the backstop refuses the
// message, as the reject action answers, and the trace says why; a tenant with room holds it as before.
func TestAVirusCopyIsRefusedWhenTheQuarantineIsFull(t *testing.T) {
	for name, c := range map[string]struct {
		full map[string]bool
		code int
	}{
		"full":                   {map[string]bool{"known": true}, 550},
		"another tenant is full": {map[string]bool{"other": true}, 250},
		"room":                   {nil, 250},
	} {
		t.Run(name, func(t *testing.T) {
			del := &fakeDeliverer{readable: true}
			srv, _ := newTestServer(t, nil, &fullRecipients{virusRecipients: virusRecipients{policies: map[string]scan.Policy{"known": holds}}, full: c.full}, del)
			if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
				t.Fatal(err)
			}
			srv.SetScan(scan.Fixed(foundVirus))
			m := &trace.Memory{}
			srv.SetTrace(m)
			sendData(t, srv, hamMsg, c.code)
			_, committed, _ := del.counts()
			counts := srv.Counters()
			var rejected string
			for _, e := range m.Events(traceid.Message(connectionOf(t, m), 1)) {
				if e.Name == trace.Rejected {
					rejected = data(t, e)
				}
			}
			if c.code == 550 {
				if committed != 0 || counts[CountVirusQuarantineFull] != 1 || !strings.Contains(rejected, `"why":"quarantine_full"`) || !strings.Contains(rejected, `"status":"5.7.1"`) {
					t.Fatalf("committed %d, counts %v, rejected %s", committed, counts, rejected)
				}
				return
			}
			if committed != 1 || counts[CountVirusQuarantineFull] != 0 || rejected != "" {
				t.Fatalf("committed %d, counts %v, rejected %s", committed, counts, rejected)
			}
			if o := del.envs[0].Virus; o == nil || !slices.Equal(o.Recipients, []scan.Decision{scan.DecideQuarantine}) {
				t.Fatalf("%+v", o)
			}
		})
	}
}

func TestNothingIsScannedWhenNoTenantWantsIt(t *testing.T) {
	srv, del, sc, m := virusServer(t, foundVirus, map[string]scan.Policy{"known": scansOff, "other": scansOff})
	sendTo(t, srv, hamMsg, 250)
	if sc.calls.Load() != 0 || del.envs[0].Virus != nil || virusEvent(t, m) != "" {
		t.Fatalf("scanned %d times, %+v", sc.calls.Load(), del.envs[0].Virus)
	}
	for k := range srv.Counters() {
		if strings.HasPrefix(k, "virus_") {
			t.Fatalf("counted %s", k)
		}
	}
	// and without a scanner
	srv2, del2, _ := spamServer(t)
	sendData(t, srv2, hamMsg, 250)
	if del2.envs[0].Virus != nil {
		t.Fatal("a verdict without a scanner")
	}
}

// A message beyond the parser's limits is refused before it costs a scan; a virus is decided before the spam score.
func TestTheScansPlaceInTheGate(t *testing.T) {
	srv, _, sc, _ := virusServer(t, foundVirus, nil)
	sendData(t, srv, strings.Repeat("X-Many: x\r\n", 1001)+"\r\nx\r\n", 554, "too_many_header_fields")
	if sc.calls.Load() != 0 {
		t.Fatal("scanned a message that was refused")
	}
	sendData(t, srv, strings.Replace(hamMsg, "Hi.", gtube, 1), 550, "it contains a virus")
	if c := srv.Counters(); c["spam_reject"] != 0 || c[CountVirusInfected] != 1 {
		t.Fatalf("%v", c)
	}
	// spam that is clean of viruses is still refused as spam
	srv2, _, _, _ := virusServer(t, foundNothing, nil)
	sendData(t, srv2, strings.Replace(hamMsg, "Hi.", gtube, 1), 550, "refused as spam")
}

func TestAnAllowedSenderIsScanned(t *testing.T) {
	srv, _, sc, _ := virusServer(t, foundVirus, nil)
	srv.recipients.(*virusRecipients).lists = map[string]spam.Lists{"known": allowList("sender.example")}
	sendData(t, srv, hamMsg, 550, "it contains a virus")
	if sc.calls.Load() != 1 {
		t.Fatalf("scanned %d times", sc.calls.Load())
	}
}

func TestAForgedVirusFieldIsDropped(t *testing.T) {
	srv, del, _, _ := virusServer(t, foundNothing, nil)
	sendData(t, srv, "X-Mailkern-Virus: clean (forged)\r\nx-mailkern-VIRUS : clean\r\n (folded)\r\nX-Mailkern-Viruses: kept\r\n"+hamMsg, 250)
	if got := string(del.messages[0]); strings.Contains(got, "forged") || strings.Contains(got, "folded") || !strings.Contains(got, "X-Mailkern-Viruses: kept") {
		t.Fatalf("%q", got)
	}
}

func TestTheVirusVerdictInTheTrace(t *testing.T) {
	srv, _, _, m := virusServer(t, foundVirus, nil)
	sendData(t, srv, hamMsg, 550)
	want := `{"bytes":100,"direction":"inbound","engine":"clamav 1.5.5","names":["Test.Marker","Test.Other"],"outcome":"reject",` +
		`"result":"infected","scanner":"fixed","signatures":"28196","took_ms":41}`
	if got := virusEvent(t, m); got != want {
		t.Fatalf("%s", got)
	}
	names := strings.Join(m.Names(traceid.Message(connectionOf(t, m), 1)), " ")
	if !strings.HasSuffix(names, "data_received virus_verdict rejected") {
		t.Fatalf("%s", names)
	}

	srv2, _, _, m2 := virusServer(t, scan.Unscannable(scan.ReasonTimeout), nil)
	sendData(t, srv2, hamMsg, 451)
	if got := virusEvent(t, m2); !strings.Contains(got, `"outcome":"defer","reason":"timeout","result":"unscanned"`) || strings.Contains(got, "names") {
		t.Fatalf("%s", got)
	}

	srv3, _, _, m3 := virusServer(t, foundNothing, nil)
	sendData(t, srv3, hamMsg, 250)
	if got := virusEvent(t, m3); !strings.Contains(got, `"outcome":"accept","result":"clean"`) || strings.Contains(got, "reason") || strings.Contains(got, "mixed") {
		t.Fatalf("%s", got)
	}
	names = strings.Join(m3.Names(traceid.Message(connectionOf(t, m3), 1)), " ")
	if !strings.HasSuffix(names, "data_received virus_verdict spam_verdict accepted") {
		t.Fatalf("%s", names)
	}
}
