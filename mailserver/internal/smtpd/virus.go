// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Virus scanning on port 25 (docs/VIRUS-SCANNING.md, section 2.1, slice V3): a stage of the verdict gate between the
// strict parse and the rules, so a message beyond our parse limits is refused before it costs a scan, and a virus is
// decided whatever the spam score. An allow-listed sender is scanned like any other.

// VirusOutcome is the virus scan's verdict and what it decided.
type VirusOutcome struct {
	// Outcome's Recipients are in the order of Envelope.Recipients: accept or quarantine, as a message that is
	// refused or deferred is never handed over.
	scan.Outcome
	// Off marks the recipients whose tenant has scanning off: their copy is as if nothing was scanned.
	Off []bool
}

// VirusPolicies gives a recipient's virus policy: its tenant's. The server's Recipients may implement it; false
// (unknown now, or the control plane away) is the platform's default, scan.DefaultPolicy.
type VirusPolicies interface {
	VirusPolicy(ctx context.Context, recipient Path) (scan.Policy, bool)
}

// QuarantineBackstop tells whether a recipient's tenant's quarantine is past its backstop (#1549: 1.5 times its cap,
// counted by the store). The server's Recipients may implement it; without it, or for a recipient it cannot place,
// nothing is full.
type QuarantineBackstop interface {
	QuarantineFull(ctx context.Context, recipient Path) bool
}

// SetScan makes a port 25 server that judges messages (SetSpam) have them scanned for viruses when at least one
// recipient's tenant has scanning on, and a submission server (SMTP and Submit) have each message scanned before it
// is handed over when the sender's tenant scans sent mail (V4). The scanner brings its own limits (scan.Limit).
// Call it before the server serves.
func (s *Server) SetScan(scanner scan.Scanner) { s.scanner = scanner }

// The refusals of a message that could not be scanned. A retry cannot help one larger than the scanner takes, so
// that answer is permanent.
var (
	replyUnscanned       = Reply{451, "4.3.0", "The message could not be checked for viruses; try again later"}
	replyTooLargeForScan = Reply{552, "5.3.4", "Message too large to be checked for viruses"}
)

func replyVirus(names []string) Reply {
	text := "Message refused: it contains a virus"
	if len(names) > 0 {
		text += " (" + names[0] + ")"
	}
	return Reply{550, "5.7.1", text}
}

// The names under which scans are counted; CountVirusUnscanned is followed by the reason. CountScanMS is the time of
// all scans together, for the average.
const (
	CountVirusClean     = "virus_clean"
	CountVirusInfected  = "virus_infected"
	CountVirusUnscanned = "virus_unscanned_"
	CountVirusDeferred  = "virus_deferred"
	CountScanMS         = "scan_ms"
	// CountVirusOutboundInfected counts the sent messages refused for a virus (V4), besides CountVirusInfected.
	CountVirusOutboundInfected = "virus_outbound_infected"
	// CountVirusQuarantineFull counts the messages refused because a copy held for a virus would pass its tenant's
	// quarantine backstop (#1549).
	CountVirusQuarantineFull = "virus_quarantine_full"
)

// virusPolicyFor is a recipient's virus policy when the Recipients know it, else the platform's default.
func (srv *Server) virusPolicyFor(ctx context.Context, r Path) scan.Policy {
	if p, ok := srv.recipients.(VirusPolicies); ok {
		if v, ok := p.VirusPolicy(ctx, r); ok {
			return v
		}
	}
	return scan.DefaultPolicy
}

// scan has the message scanned when a recipient's tenant wants it, records the verdict, and returns the refusal when
// the message is not to be taken. Otherwise the outcome goes with the envelope.
func (g *verdictGate) scan(ctx context.Context, r io.ReaderAt, size int64, m *mimeparse.Message) error {
	s, env := g.s, g.env
	if s.srv.scanner == nil {
		return nil
	}
	policies := make([]scan.Policy, len(env.Recipients))
	off := make([]bool, len(env.Recipients))
	for i, rcpt := range env.Recipients {
		policies[i] = s.srv.virusPolicyFor(ctx, rcpt)
		off[i] = !policies[i].Scan
	}
	if !scan.Wanted(policies) {
		return nil
	}
	v := s.srv.scanner.Scan(ctx, scan.Message{R: r, Size: size, Parsed: m})
	o := &VirusOutcome{Outcome: scan.Decide(v, policies), Off: off}
	s.srv.countScan(o.Outcome)
	traceVirus(env.events, s.srv.scanner.Name(), "inbound", "", "", o.Outcome)
	s.log.Info("smtp virus scan", "message_trace_id", env.TraceID, "result", string(v.Result), "names", strings.Join(v.Names, ","),
		"reason", v.Reason, "outcome", string(o.Decision), "bytes", v.Bytes, "took_ms", v.Took.Milliseconds())
	switch {
	case o.Decision == scan.DecideReject:
		return replyVirus(v.Names)
	case o.Permanent():
		return replyTooLargeForScan
	case o.Decision == scan.DecideDefer:
		return replyUnscanned
	}
	if b, ok := s.srv.recipients.(QuarantineBackstop); ok {
		for i, d := range o.Recipients {
			// #1549 (K4): a copy that would be held for a virus, while its tenant's quarantine is past the backstop,
			// is refused for the whole message, as the reject action answers; never filed into Junk
			if d == scan.DecideQuarantine && i < len(env.Recipients) && b.QuarantineFull(ctx, env.Recipients[i]) {
				s.srv.counts.add(CountVirusQuarantineFull)
				s.log.Info("smtp virus refused: quarantine full", "message_trace_id", env.TraceID)
				env.refusedWhy = "quarantine_full"
				return replyVirus(v.Names)
			}
		}
	}
	env.Virus = o
	return nil
}

func (srv *Server) countScan(o scan.Outcome) {
	switch o.Verdict.Result {
	case scan.Clean:
		srv.counts.add(CountVirusClean)
	case scan.Infected:
		srv.counts.add(CountVirusInfected)
	default:
		srv.counts.add(CountVirusUnscanned + o.Verdict.Reason)
	}
	if o.Decision == scan.DecideDefer {
		srv.counts.add(CountVirusDeferred)
	}
	srv.counts.addN(CountScanMS, uint64(max(0, o.Verdict.Took/time.Millisecond)))
}

// traceVirus records the scan (docs/VIRUS-SCANNING.md, section 8). The event goes to every tenant the message
// reached, so it says only that their policies differ, never what one of them is. A sent message's names its
// sender's tenant and mailbox (empty for an API key), as the submitted event does: the mailbox's count of refused
// messages (virus_outbound) is read from it.
func traceVirus(t *trace.Trace, scanner, direction, tenant, address string, o scan.Outcome) {
	v := o.Verdict
	data := map[string]any{
		"scanner": scanner, "engine": v.Engine, "signatures": v.Signatures, "result": string(v.Result),
		"bytes": v.Bytes, "took_ms": v.Took.Milliseconds(), "outcome": string(o.Decision), "direction": direction,
	}
	switch {
	case len(v.Names) > 0:
		data["names"] = v.Names
	case v.Result == scan.Unscanned:
		data["reason"] = v.Reason
	}
	if o.Mixed {
		data["mixed_policies"] = true
	}
	t.Add(trace.VirusVerdict, tenant, address, data)
}

// Sent mail (docs/VIRUS-SCANNING.md, section 2.2, slice V4): the scan gate sits directly around the hand-over
// (outboundDelivery, or the spool alone when every recipient is local), inside the sender check and the header fixer,
// so it reads the message as it will be sent and stored. It scans in Commit, before anything is handed over or
// committed: an infected message is neither sent nor stored, all or nothing as before. Quarantine and tag have no
// meaning here, so an infected message is refused (554) whatever the policy, and the tenant's virus_unscanned says
// what a message gets that could not be scanned (451, or sent as it is).

// SenderVirusPolicies gives the policy for the mail a mailbox sends: its tenant's virus_outbound and virus_unscanned
// (scan.Sender). The server's Recipients may implement it, for an Account that does not carry one (Submit's callers
// other than the submission login); false (unknown now, or the control plane away) is scan.DefaultSender.
type SenderVirusPolicies interface {
	SenderVirusPolicy(ctx context.Context, address string) (scan.Sender, bool)
}

// senderPolicyFor is the policy for the account's sent mail: the one its login answer carried, else its mailbox's
// as the Recipients know it, else the platform's default.
func (srv *Server) senderPolicyFor(ctx context.Context, acc Account) scan.Sender {
	if acc.Virus != nil {
		return *acc.Virus
	}
	if p, ok := srv.recipients.(SenderVirusPolicies); ok && acc.Address != "" {
		lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		defer cancel()
		if v, ok := p.SenderVirusPolicy(lctx, acc.Address); ok {
			return v
		}
	}
	return scan.DefaultSender
}

// The answers to a sent message that has a virus. Nothing went out, so the mail program shows it to the user.
func replyVirusSent(names []string) Reply {
	text := "Message not sent: it contains a virus"
	if len(names) > 0 {
		text += " (" + names[0] + ")"
	}
	return Reply{554, "5.7.1", text}
}

// CountScanRefused counts the sent messages the scan gate refused (554, 451 or 552), in place of the delivery's or
// the outbound path's refusal count.
const CountScanRefused = "refused_by_virus_scan"

// scanRefusal is the scan gate's refusal: its Reply (errors.As finds it), told apart from the hand-over's for the
// counts.
type scanRefusal struct{ r Reply }

func (e scanRefusal) Error() string { return e.r.Error() }
func (e scanRefusal) Unwrap() error { return e.r }

// errNoContents is a Delivery under the scan gate that cannot give back what was written: not scanned, so the
// policy decides.
var errNoContents = errors.New("smtpd: the message cannot be read back for the scan")

// scanGate scans a sent message at Commit. It is set only when the server has a scanner and the sender's tenant
// scans sent mail.
type scanGate struct {
	d       Delivery
	srv     *Server
	policy  scan.Sender
	acc     Account
	traceID string
	events  *trace.Trace
	log     *slog.Logger
}

// newScanGate puts the gate around d when the message is to be scanned, else returns d.
func (srv *Server) newScanGate(ctx context.Context, d Delivery, acc Account, traceID string, events *trace.Trace, log *slog.Logger) Delivery {
	if srv.scanner == nil || d == nil {
		return d
	}
	policy := srv.senderPolicyFor(ctx, acc)
	if !policy.Scan {
		return d
	}
	return &scanGate{d: d, srv: srv, policy: policy, acc: acc, traceID: traceID, events: events, log: log}
}

func (g *scanGate) Write(p []byte) (int, error) { return g.d.Write(p) }
func (g *scanGate) Abort()                      { g.d.Abort() }

func (g *scanGate) Commit(ctx context.Context) error {
	if refuse := g.judge(ctx); refuse != nil {
		g.d.Abort()
		return refuse
	}
	return g.d.Commit(ctx)
}

// judge scans the message and returns the refusal when it is not to go out.
func (g *scanGate) judge(ctx context.Context) error {
	var v scan.Verdict
	c, ok := g.d.(Contents)
	if !ok {
		v = scan.Unscannable(scan.ReasonError)
		g.log.Error("smtp virus scan: the message cannot be read back", "message_trace_id", g.traceID, "error", errNoContents.Error())
	} else {
		r, size, closer, err := c.Contents()
		if errors.Is(err, outboundTooLarge) {
			return err // refused for its size anyway; a scan would change nothing
		}
		if err != nil {
			v = scan.Unscannable(scan.ReasonError)
			g.log.Error("smtp virus scan: the message cannot be read back", "message_trace_id", g.traceID, "error", err.Error())
		} else {
			v = g.srv.scanner.Scan(ctx, scan.Message{R: r, Size: size})
			_ = closer.Close()
		}
	}
	o := scan.DecideSent(v, g.policy)
	g.srv.countScan(o)
	if v.Result == scan.Infected {
		g.srv.counts.add(CountVirusOutboundInfected)
	}
	traceVirus(g.events, g.srv.scanner.Name(), "outbound", g.acc.Tenant, g.acc.Address, o)
	g.log.Info("smtp virus scan", "message_trace_id", g.traceID, "direction", "outbound", "account", g.acc.Address, "api_key", g.acc.APIKey,
		"result", string(v.Result), "names", strings.Join(v.Names, ","), "reason", v.Reason, "outcome", string(o.Decision), "bytes", v.Bytes, "took_ms", v.Took.Milliseconds())
	switch {
	case o.Decision == scan.DecideReject:
		return scanRefusal{replyVirusSent(v.Names)}
	case o.Permanent():
		return scanRefusal{replyTooLargeForScan}
	case o.Decision == scan.DecideDefer:
		return scanRefusal{replyUnscanned}
	}
	return nil
}
