// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

var (
	marked  = scan.Verdict{Result: scan.Infected, Names: []string{"Test.Marker"}, Engine: "clamav 1.5.5", Signatures: "28196"}
	holding = scan.Policy{Scan: true, Action: scan.Quarantine, Unscanned: scan.Accept}
)

// scannedWith sets what the server's scan stage would have: the verdict, decided for each recipient's policy.
func scannedWith(v scan.Verdict, policies ...scan.Policy) func(*smtpd.Envelope) {
	return func(se *smtpd.Envelope) {
		o := &smtpd.VirusOutcome{Outcome: scan.Decide(v, policies)}
		for _, p := range policies {
			o.Off = append(o.Off, !p.Scan)
		}
		se.Virus = o
		se.Spam = &smtpd.SpamOutcome{Outcome: spam.Accept}
	}
}

// heldCopies are the messages in a mailbox's quarantine, as stored.
func heldCopies(t *testing.T, e *env, mb store.Mailbox) []string {
	t.Helper()
	dir, err := store.Path(e.dir, store.Loc{Kind: store.KindQuarantine, Mailbox: mb})
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

func TestAnInfectedCopyIsHeldAndOneWithScanningOffIsDelivered(t *testing.T) {
	e := setup(t)
	m := &trace.Memory{}
	e.agent.SetTrace(m)
	_, se := e.putWith(t, msg, scannedWith(marked, holding, scan.Policy{}), rcpt("one@example.com"), rcpt("two@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	held := heldCopies(t, e, one)
	if len(held) != 1 || !strings.Contains(held[0], "X-Mailkern-Virus: infected (Test.Marker)\r\n") || !strings.Contains(held[0], "X-Mailkern-Spam: no, score=0.0\r\n") {
		t.Fatalf("%q", held)
	}
	if got := e.mailbox(t, one); len(got) != 0 {
		t.Fatalf("delivered: %q", got)
	}
	// the other tenant chose not to scan: its copy is as if nothing was scanned
	if got := e.mailbox(t, two); len(got) != 1 || strings.Contains(got[0], "X-Mailkern-Virus") {
		t.Fatalf("%q", got)
	}
	ev := m.Events(se.TraceID)
	if len(ev) != 2 || ev[0].Name != trace.Quarantined || ev[1].Name != trace.Stored {
		t.Fatalf("%+v", ev)
	}
	if d := ev[0].Data; d["reason"] != "virus" || fmt.Sprint(d["names"]) != "[Test.Marker]" || d["verdict"] != "quarantine" {
		t.Fatalf("%+v", d)
	}
}

func TestACopyHeldAsSpamSaysSo(t *testing.T) {
	e := setup(t)
	m := &trace.Memory{}
	e.agent.SetTrace(m)
	_, se := e.putWith(t, msg, func(se *smtpd.Envelope) {
		scannedWith(scan.Verdict{Result: scan.Clean, Engine: "clamav 1.5.5"}, holding)(se)
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 120, Hits: []spam.Hit{{Rule: "a", Score: 120}}}, Outcome: spam.Quarantine}
	}, rcpt("one@example.com"))
	e.agent.RunOnce()
	ev := m.Events(se.TraceID)
	if len(ev) != 1 || ev[0].Data["reason"] != "spam" || ev[0].Data["names"] != nil {
		t.Fatalf("%+v", ev)
	}
	if held := heldCopies(t, e, one); len(held) != 1 || !strings.Contains(held[0], "X-Mailkern-Virus: clean (clamav 1.5.5)\r\n") {
		t.Fatalf("%q", held)
	}
}

// A copy a mail rule forwards within the tenant says what the scan said.
func TestAForwardedCopyCarriesTheScan(t *testing.T) {
	e := setup(t)
	e.res.set("three@example.com", three)
	rulesFor(t, e, one, `redirect "three@example.com";`)
	e.putWith(t, msg, scannedWith(scan.Unscannable(scan.ReasonUnavailable), holding), rcpt("one@example.com"))
	e.agent.RunOnce()
	if got := e.mailbox(t, three); len(got) != 1 || strings.Count(got[0], "X-Mailkern-Virus: unscanned (scanner unavailable)\r\n") != 1 {
		t.Fatalf("%q", got)
	}
}

type virusDirectory struct{ directoryStub }

func (virusDirectory) VirusPolicy(_ context.Context, p smtpd.Path) (scan.Policy, bool) {
	return holding, p.Local == "one"
}

func TestRecipientsVirusPolicy(t *testing.T) {
	with, without := &Recipients{dir: virusDirectory{}}, &Recipients{dir: directoryStub{}}
	if p, ok := with.VirusPolicy(context.Background(), rcpt("one@example.com")); !ok || p != holding {
		t.Fatalf("%+v %v", p, ok)
	}
	if _, ok := with.VirusPolicy(context.Background(), rcpt("two@example.com")); ok {
		t.Fatal("a policy nobody has")
	}
	if _, ok := without.VirusPolicy(context.Background(), rcpt("one@example.com")); ok {
		t.Fatal("a policy from a directory without any")
	}
}
