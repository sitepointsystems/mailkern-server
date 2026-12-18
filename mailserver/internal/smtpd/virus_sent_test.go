// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Sent mail (docs/VIRUS-SCANNING.md, section 2.2, slice V4): the scan gate around the hand-over.

// virusLogins are fakeLogins whose answers carry a policy for sent mail, as the control plane's auth answer does.
type virusLogins struct {
	fakeLogins
	policy *scan.Sender
}

func (v *virusLogins) Authenticate(ctx context.Context, user, pass string, remote netip.Addr) (Account, error) {
	a, err := v.fakeLogins.Authenticate(ctx, user, pass, remote)
	a.Virus = v.policy
	return a, err
}

// senderRecipients know each sending mailbox's policy by address, as the control plane's cached mailbox answer does.
type senderRecipients struct {
	fakeRecipients
	policies map[string]scan.Sender
	asked    []string
}

func (s *senderRecipients) SenderVirusPolicy(_ context.Context, address string) (scan.Sender, bool) {
	s.asked = append(s.asked, address)
	p, ok := s.policies[address]
	return p, ok
}

var (
	sendsOpen = scan.Sender{Scan: true, Unscanned: scan.Accept}
	sendsOff  = scan.Sender{Scan: false, Unscanned: scan.Defer}
)

// sentServer is a 587 server with an Outbound, a scanner that answers v and a trace; policy is what the login answer
// carries (nil: nothing, so the default). readable: the local deliveries can be read back, as the spool's.
func sentServer(t *testing.T, v scan.Verdict, policy *scan.Sender, readable bool) (*submitServer, *fakeOutbound, *countingScanner, *trace.Memory) {
	t.Helper()
	s := newSubmitServer(t, false, nil)
	s.auth = &virusLogins{policy: policy}
	s.del.readable = readable
	out := &fakeOutbound{}
	s.SetOutbound(out)
	sc := &countingScanner{Scanner: scan.Fixed(v)}
	s.SetScan(sc)
	m := &trace.Memory{}
	s.SetTrace(m)
	return s, out, sc, m
}

// submitOne logs in and sends one message to rcpts, and returns the answer to the final dot.
func submitOne(t *testing.T, s *submitServer, user, pass string, rcpts []string, code int, contains ...string) string {
	t.Helper()
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(user, pass), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	for _, r := range rcpts {
		c.cmd("RCPT TO:<"+r+">", 250)
	}
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	text := c.expect(code, contains...)
	c.cmd("QUIT", 221)
	return text
}

// messageEvents are the events of the trace's one message, found by its submitted event.
func messageEvents(t *testing.T, m *trace.Memory) []trace.Event {
	t.Helper()
	for _, e := range m.Events("") {
		if e.Name == trace.Submitted {
			return m.Events(e.TraceID)
		}
	}
	t.Fatal("no submitted event")
	return nil
}

func eventNamed(events []trace.Event, name string) (trace.Event, bool) {
	for _, e := range events {
		if e.Name == name {
			return e, true
		}
	}
	return trace.Event{}, false
}

// The answer for each verdict and policy, to a recipient elsewhere: the message is scanned from the copy kept for the
// sending path, and nothing is handed over unless it may go.
func TestTheAnswerToASentMessageForEachVerdictAndPolicy(t *testing.T) {
	for name, c := range map[string]struct {
		verdict scan.Verdict
		policy  *scan.Sender
		code    int
		text    []string
		count   string
	}{
		"a virus is refused, with its first name": {foundVirus, nil, 554, []string{"5.7.1", "Message not sent: it contains a virus (Test.Marker)", "(trace tr_"}, CountVirusInfected},
		"a virus without a name":                  {scan.Verdict{Result: scan.Infected}, nil, 554, []string{"5.7.1", "it contains a virus (trace"}, CountVirusInfected},
		"failing open still refuses a virus":      {foundVirus, &sendsOpen, 554, []string{"5.7.1"}, CountVirusInfected},
		"clean":                                   {foundNothing, nil, 250, nil, CountVirusClean},
		"the scanner is away":                     {scan.Unscannable(scan.ReasonUnavailable), nil, 451, []string{"4.3.0", "could not be checked for viruses; try again later", "(trace tr_"}, "virus_unscanned_unavailable"},
		"the scan timed out":                      {scan.Unscannable(scan.ReasonTimeout), &scan.DefaultSender, 451, []string{"4.3.0"}, "virus_unscanned_timeout"},
		"too large is permanent":                  {scan.Unscannable(scan.ReasonTooLarge), nil, 552, []string{"5.3.4", "too large to be checked for viruses"}, "virus_unscanned_too_large"},
		"failing open sends it":                   {scan.Unscannable(scan.ReasonBusy), &sendsOpen, 250, nil, "virus_unscanned_busy"},
	} {
		t.Run(name, func(t *testing.T) {
			s, out, sc, m := sentServer(t, c.verdict, c.policy, true)
			submitOne(t, s, submitUser, submitPass, []string{"friend@example.net"}, c.code, c.text...)
			if sc.calls.Load() != 1 || !strings.HasSuffix(sc.last.Load().(string), outboundBody) || sc.parsed.Load() {
				t.Fatalf("scanned %d times, parsed %v: %q", sc.calls.Load(), sc.parsed.Load(), sc.last.Load())
			}
			sent := c.code == 250
			if (len(out.msgs) == 1) != sent || len(out.msgs) > 1 {
				t.Fatalf("relayed %d", len(out.msgs))
			}
			if sent && out.msgs[0].Message != nil && string(out.msgs[0].Message) != sc.last.Load().(string) {
				t.Fatal("what was scanned is not what was sent")
			}
			counts := s.Counters()
			if counts[c.count] != 1 || counts[CountScanMS] != uint64(c.verdict.Took.Milliseconds()) {
				t.Fatalf("%v", counts)
			}
			if infected := c.verdict.Result == scan.Infected; (counts[CountVirusOutboundInfected] == 1) != infected {
				t.Fatalf("outbound infected %d", counts[CountVirusOutboundInfected])
			}
			if deferred := c.code == 451 || c.code == 552; (counts[CountVirusDeferred] == 1) != deferred {
				t.Fatalf("deferred %d", counts[CountVirusDeferred])
			}
			if refused := !sent; (counts[CountScanRefused] == 1) != refused || counts[CountRelayRefused] != 0 || (counts[CountRelayed] == 1) != sent {
				t.Fatalf("%v", counts)
			}
			if _, ok := eventNamed(messageEvents(t, m), trace.VirusVerdict); !ok {
				t.Fatal("no virus_verdict event")
			}
		})
	}
}

// A message to local recipients only is scanned as well, from the spool's copy, and a refused one is not stored; with
// recipients here and elsewhere neither gets it.
func TestASentMessageToLocalRecipientsIsScanned(t *testing.T) {
	for name, rcpts := range map[string][]string{
		"local only":          {"other@example.com"},
		"local and elsewhere": {"other@example.com", "friend@example.net"},
		"elsewhere, no spool": {"friend@example.net"},
		"mixed, not readable": {"other@example.com", "friend@example.net"},
	} {
		t.Run(name, func(t *testing.T) {
			readable := !strings.Contains(name, "not readable")
			s, out, sc, _ := sentServer(t, foundVirus, nil, readable)
			submitOne(t, s, submitUser, submitPass, rcpts, 554, "5.7.1")
			opened, committed, aborted := s.del.counts()
			local := slices.Contains(rcpts, "other@example.com")
			if committed != 0 || len(out.msgs) != 0 || (opened == 1) != local || (aborted == 1) != local {
				t.Fatalf("opened %d committed %d aborted %d relayed %d", opened, committed, aborted, len(out.msgs))
			}
			if sc.calls.Load() != 1 || !strings.HasSuffix(sc.last.Load().(string), outboundBody) {
				t.Fatalf("scanned %d: %q", sc.calls.Load(), sc.last.Load())
			}
		})
	}
	// a local delivery that cannot be read back with nobody elsewhere is not scanned: the policy decides
	s, _, sc, _ := sentServer(t, foundNothing, nil, false)
	s.SetOutbound(nil)
	submitOne(t, s, submitUser, submitPass, []string{"other@example.com"}, 451, "4.3.0", "could not be checked")
	if sc.calls.Load() != 0 || s.Counters()["virus_unscanned_error"] != 1 {
		t.Fatalf("scanned %d, %v", sc.calls.Load(), s.Counters())
	}
	s, _, _, _ = sentServer(t, foundNothing, &sendsOpen, false)
	s.SetOutbound(nil)
	submitOne(t, s, submitUser, submitPass, []string{"other@example.com"}, 250)
	if _, committed, _ := s.del.counts(); committed != 1 {
		t.Fatal("failing open did not store it")
	}
}

// What is not scanned: a tenant with sent-mail scanning off, a server without a scanner, a message the sender check
// refuses (it is refused first) and one too large for the sending path.
func TestWhatASentMessageIsNotScannedFor(t *testing.T) {
	s, out, sc, m := sentServer(t, foundVirus, &sendsOff, true)
	submitOne(t, s, submitUser, submitPass, []string{"friend@example.net"}, 250)
	if sc.calls.Load() != 0 || len(out.msgs) != 1 {
		t.Fatalf("scanned %d, relayed %d", sc.calls.Load(), len(out.msgs))
	}
	if _, ok := eventNamed(messageEvents(t, m), trace.VirusVerdict); ok {
		t.Fatal("a virus_verdict event for a message nobody wanted scanned")
	}

	s, out, _, _ = sentServer(t, foundVirus, nil, true)
	s.scanner = nil
	submitOne(t, s, submitUser, submitPass, []string{"friend@example.net"}, 250)
	if len(out.msgs) != 1 {
		t.Fatal("not sent without a scanner")
	}

	s, out, sc, _ = sentServer(t, foundVirus, nil, true)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send("From: someone@example.org\r\nSubject: hi\r\n\r\nHello.\r\n.\r\n")
	c.expect(replySenderNotOwned.Code)
	if sc.calls.Load() != 0 || len(out.msgs) != 0 {
		t.Fatalf("scanned %d, relayed %d", sc.calls.Load(), len(out.msgs))
	}

	s, out, sc, _ = sentServer(t, foundNothing, nil, false)
	c = s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	line := strings.Repeat("x", 900) + "\r\n"
	c.send("From: known@example.com\r\n\r\n" + strings.Repeat(line, MaxOutboundBytes/len(line)+2) + ".\r\n")
	c.expect(552, "other domains")
	if sc.calls.Load() != 0 || len(out.msgs) != 0 || s.Counters()[CountOutboundLarge] != 1 {
		t.Fatalf("scanned %d, relayed %d, %v", sc.calls.Load(), len(out.msgs), s.Counters())
	}
}

// The trace: submitted, then virus_verdict in the sender's tenant's name with direction outbound, then rejected with
// the code. The mailbox's count of refused messages is read from the virus_verdict event's address.
func TestASentVirusInTheTrace(t *testing.T) {
	s, _, _, m := sentServer(t, foundVirus, nil, true)
	submitOne(t, s, submitUser, submitPass, []string{"friend@example.net"}, 554)
	events := messageEvents(t, m)
	var names []string
	for _, e := range events {
		names = append(names, e.Name)
	}
	at := slices.Index(names, trace.VirusVerdict)
	if at < 1 || names[at-1] != trace.Submitted || names[len(names)-1] != trace.Rejected || slices.Contains(names, trace.OutboundHanded) {
		t.Fatalf("%v", names)
	}
	v := events[at]
	got := data(t, v)
	for _, want := range []string{`"direction":"outbound"`, `"result":"infected"`, `"names":["Test.Marker","Test.Other"]`, `"outcome":"reject"`, `"engine":"clamav 1.5.5"`, `"signatures":"28196"`, `"scanner":"fixed"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("%s lacks %s", got, want)
		}
	}
	if v.Tenant != "tnt_test" || v.Address != "known@example.com" || strings.Contains(got, "mixed_policies") {
		t.Fatalf("tenant %q address %q: %s", v.Tenant, v.Address, got)
	}
	if r := data(t, events[len(events)-1]); !strings.Contains(r, `"code":554`) {
		t.Fatal(r)
	}
	if strings.Contains(s.logs.String(), "Hello.") {
		t.Fatal("the message reached the log")
	}
}

// An application that logs in with an API key is scanned the same way, under its tenant; the event names no mailbox.
func TestAKeyLoginsMessageIsScanned(t *testing.T) {
	s, out, sc, m := sentServer(t, foundVirus, nil, true)
	submitOne(t, s, "anyone", keyAnyPass, []string{"friend@example.net"}, 554, "5.7.1")
	if sc.calls.Load() != 1 || len(out.msgs) != 0 {
		t.Fatalf("scanned %d, relayed %d", sc.calls.Load(), len(out.msgs))
	}
	v, ok := eventNamed(messageEvents(t, m), trace.VirusVerdict)
	if !ok || v.Tenant != "tnt_test" || v.Address != "" {
		t.Fatalf("%+v", v)
	}
}

// The policy: the login answer's, else the Recipients' for the account's address, else the platform's default.
func TestThePolicyForSentMail(t *testing.T) {
	rec := &senderRecipients{policies: map[string]scan.Sender{"known@example.com": sendsOff}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(DefaultSubmissionConfig(testHost, false), rec, &fakeDeliverer{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if p := srv.senderPolicyFor(ctx, Account{Address: "known@example.com", Virus: &sendsOpen}); p != sendsOpen || len(rec.asked) != 0 {
		t.Fatalf("%+v, asked %v", p, rec.asked)
	}
	if p := srv.senderPolicyFor(ctx, Account{Address: "known@example.com"}); p != sendsOff {
		t.Fatalf("%+v", p)
	}
	if p := srv.senderPolicyFor(ctx, Account{Address: "unknown@example.com"}); p != scan.DefaultSender {
		t.Fatalf("%+v", p)
	}
	if p := srv.senderPolicyFor(ctx, Account{APIKey: testKeyID, Tenant: "tnt_test"}); p != scan.DefaultSender || len(rec.asked) != 2 {
		t.Fatalf("%+v, asked %v", p, rec.asked)
	}
	plainSrv, err := New(DefaultSubmissionConfig(testHost, false), fakeRecipients{}, &fakeDeliverer{}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if p := plainSrv.senderPolicyFor(ctx, Account{Address: "known@example.com"}); p != scan.DefaultSender {
		t.Fatalf("%+v", p)
	}
}

// JMAP's EmailSubmission and the other senders through Submit: the same gate, the same answers with the trace id,
// and nothing sent or stored when refused.
func TestSubmitScansTheMessage(t *testing.T) {
	msg := []byte("From: known@example.com\r\nSubject: hi\r\n\r\nHello.\r\n")
	for name, c := range map[string]struct {
		verdict scan.Verdict
		policy  *scan.Sender
		code    int
		text    string
	}{
		"a virus":      {foundVirus, nil, 554, "5.7.1 Message not sent: it contains a virus (Test.Marker) (trace tr_"},
		"scanner away": {scan.Unscannable(scan.ReasonUnavailable), nil, 451, "4.3.0 The message could not be checked for viruses; try again later (trace tr_"},
		"fail open":    {scan.Unscannable(scan.ReasonUnavailable), &sendsOpen, 0, ""},
		"clean":        {foundNothing, nil, 0, ""},
		"scanning off": {foundVirus, &sendsOff, 0, ""},
		"too large":    {scan.Unscannable(scan.ReasonTooLarge), nil, 552, "5.3.4 Message too large to be checked for viruses"},
	} {
		t.Run(name, func(t *testing.T) {
			s, out, sc, m := sentServer(t, c.verdict, nil, true)
			acc := submitter
			acc.Virus = c.policy
			res, err := s.Submit(context.Background(), Submission{Account: acc, To: []string{"other@example.com", "friend@example.net"}, Message: msg})
			_, committed, _ := s.del.counts()
			if c.code == 0 {
				if err != nil || committed != 1 || len(out.msgs) != 1 {
					t.Fatalf("%v: committed %d relayed %d", err, committed, len(out.msgs))
				}
				return
			}
			var r Reply
			if !errors.As(err, &r) || r.Code != c.code || !strings.Contains(r.String(), c.text) || !strings.Contains(r.String(), res.TraceID) {
				t.Fatalf("%v", err)
			}
			if committed != 0 || len(out.msgs) != 0 || sc.calls.Load() != 1 {
				t.Fatalf("committed %d relayed %d scanned %d", committed, len(out.msgs), sc.calls.Load())
			}
			names := m.Names(res.TraceID)
			if !slices.Contains(names, trace.VirusVerdict) || names[len(names)-1] != trace.Rejected {
				t.Fatalf("%v", names)
			}
			if s.Counters()[CountVirusOutboundInfected] != map[bool]uint64{true: 1}[c.verdict.Result == scan.Infected] {
				t.Fatalf("%v", s.Counters())
			}
		})
	}
}
