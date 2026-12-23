// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsbl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/rdns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// The connect-time checks (#1554, docs/MAILSERVER.md section 4, stages 2 and 3): the client's reverse DNS and its
// HELO name; and the platform's DNS blocklists. They run on port 25 only; a submission client logs in, and many
// good ones have no reverse DNS.
//
// A blocklist set to reject refuses at RCPT, 550 5.7.1 per recipient, never at the greeting; postmaster@ and a
// sender the recipient allows are still taken. One set to score adds its points to the verdict.
//
// The reverse DNS check starts at accept, beside the session, so the greeting never waits for DNS. The session
// waits for it only where its answer is needed (at HELO for the match, at RCPT under reject_none, at the end of
// DATA for the scores), and then at most until rdns.Budget after accept; past that it is temperror. A temperror
// never scores and never refuses.

// RDNSPolicy is what a reverse DNS result does (MK_MAIL_RDNS_POLICY, decision R1).
type RDNSPolicy string

const (
	// RDNSLog writes the result into the trace and the counters, and nothing else.
	RDNSLog RDNSPolicy = "log"
	// RDNSScore also scores it: rdns_none +1.0, rdns_mismatch +0.5. The default.
	RDNSScore RDNSPolicy = "score"
	// RDNSRejectNone also refuses a client with no reverse DNS at RCPT, 550 5.7.25 (RFC 7372); postmaster@ is still
	// taken (RFC 5321 section 4.5.1).
	RDNSRejectNone RDNSPolicy = "reject_none"
)

// ParseRDNSPolicy reads MK_MAIL_RDNS_POLICY; empty is RDNSScore.
func ParseRDNSPolicy(v string) (RDNSPolicy, error) {
	switch p := RDNSPolicy(strings.ToLower(strings.TrimSpace(v))); p {
	case "":
		return RDNSScore, nil
	case RDNSLog, RDNSScore, RDNSRejectNone:
		return p, nil
	}
	return "", fmt.Errorf("smtpd: the reverse DNS policy %q is not log, score or reject_none", v)
}

// The counters of the reverse DNS check: one per result, and the clients refused under reject_none.
const (
	CountRDNSPrefix  = "rdns_"
	CountRDNSRefused = "refused_rdns_none"
)

var replyNoRDNS = Reply{550, "5.7.25", "Reverse DNS required: the client's IP address has no PTR record"}

// SetRDNS makes port 25 check each client's reverse DNS with c, under policy. Call it before the server serves;
// without it, nothing is looked up and the rdns rules never score.
func (s *Server) SetRDNS(c *rdns.Checker, policy RDNSPolicy) {
	s.rdns, s.rdnsPolicy = c, policy
}

// SetDNSBL makes port 25 ask the blocklists of c about each client (MK_MAIL_DNSBL). Call it before the server
// serves; without it, or with no lists, nothing is asked.
func (s *Server) SetDNSBL(c *dnsbl.Checker) {
	if c != nil && len(c.Lists()) == 0 {
		c = nil
	}
	s.dnsbl = c
}

// ChecksBudget is the most the session waits for all the connect-time checks, from accept (decision R7).
const ChecksBudget = 4 * time.Second

// The counters of the blocklists: clients listed by a list set to reject, and the recipients refused for it.
const (
	CountDNSBLListed  = "dnsbl_listed"
	CountDNSBLRefused = "refused_dnsbl"
)

// startChecks starts the checks of the client, on port 25: reverse DNS when the server has a Checker, the
// blocklists when it has lists. Each writes its event when its answers are in.
func (s *session) startChecks() {
	if s.cfg.Submission || !s.remote.Addr().IsValid() || s.srv.rdns == nil && s.srv.dnsbl == nil {
		return
	}
	s.checksAt = time.Now()
	ct, counts := s.ct, &s.srv.counts
	if bl := s.srv.dnsbl; bl != nil {
		s.dnsblCheck = bl.Start(s.ctx, s.remote.Addr(), func(answers []dnsbl.Answer) {
			v := bl.Decide(answers)
			if v.Action != "none" {
				counts.add(CountDNSBLListed)
			}
			ct.Add(trace.DNSBL, "", "", dnsblData(answers, v))
		})
	}
	if s.srv.rdns == nil {
		return
	}
	s.rdnsCheck = s.srv.rdns.Start(s.ctx, s.remote.Addr(), func(c rdns.Check) {
		counts.add(CountRDNSPrefix + string(c.Result))
		ct.Add(trace.RDNS, "", "", map[string]any{
			"result":        string(c.Result),
			"name":          clean(c.Name, rdns.MaxName, false),
			"names_checked": c.NamesChecked,
			"ms":            c.Took.Milliseconds(),
		})
	})
}

// rdnsResult waits for the reverse DNS answer, at most until rdns.Budget after accept. It is the zero Check (an
// empty Result) when no check was started.
func (s *session) rdnsResult() rdns.Check {
	if s.rdnsCheck == nil {
		return rdns.Check{}
	}
	ctx, cancel := context.WithDeadline(s.ctx, s.checksAt.Add(rdns.Budget))
	defer cancel()
	return s.rdnsCheck.Wait(ctx)
}

// dnsblData is the dnsbl event's data: each list's answer, and the action they led to.
func dnsblData(answers []dnsbl.Answer, v dnsbl.Verdict) map[string]any {
	zones := make([]map[string]any, 0, len(answers))
	for _, a := range answers {
		codes := a.Codes
		if codes == nil {
			codes = []string{}
		}
		z := map[string]any{"zone": a.Zone, "listed": a.Listed, "codes": codes, "ms": a.Took.Milliseconds(), "error": nil}
		if a.Error != "" {
			z["error"] = a.Error
		}
		zones = append(zones, z)
	}
	return map[string]any{"zones": zones, "action": v.Action}
}

// dnsblVerdict waits for the blocklists' answers, at most until ChecksBudget after accept. Without answers in time
// it is no listing: an error never refuses.
func (s *session) dnsblVerdict() dnsbl.Verdict {
	if s.dnsblCheck == nil {
		return dnsbl.Verdict{Action: "none"}
	}
	ctx, cancel := context.WithDeadline(s.ctx, s.checksAt.Add(ChecksBudget))
	defer cancel()
	return s.srv.dnsbl.Decide(s.dnsblCheck.Wait(ctx))
}

// refuseListed is the reply refusing RCPT to an accepted recipient p because a list set to reject lists the
// client, or false. postmaster@ is always taken (RFC 5321 section 4.5.1), and so is a sender the recipient's
// tenant or mailbox allows (M1.11 part 3), as an allow already wins over the verdict.
func (s *session) refuseListed(p Path) (Reply, bool) {
	if s.dnsblCheck == nil || strings.EqualFold(p.Local, "postmaster") {
		return Reply{}, false
	}
	v := s.dnsblVerdict()
	if v.Reject == "" {
		return Reply{}, false
	}
	if !s.env.From.Null && s.env.From.Domain != "" && !s.env.From.Literal {
		sender := s.env.From.Local + "@" + s.env.From.Domain
		if s.srv.listsFor(s.ctx, p).Verdict([]string{sender}) == spam.Allowed {
			return Reply{}, false
		}
	}
	return Reply{550, "5.7.1", "Service unavailable; client host listed by " + v.Reject}, true
}

// rdnsScored is the result the rules see: none and mismatch, unless the policy only logs.
func (s *session) rdnsScored() string {
	if s.rdnsCheck == nil || s.srv.rdnsPolicy == RDNSLog {
		return ""
	}
	switch r := s.rdnsResult().Result; r {
	case rdns.None, rdns.Mismatch:
		return string(r)
	}
	return ""
}

// refuseNoRDNS reports whether RCPT to p is refused under reject_none: the client has no reverse DNS, and p is not
// a postmaster.
func (s *session) refuseNoRDNS(p Path) bool {
	if s.rdnsCheck == nil || s.srv.rdnsPolicy != RDNSRejectNone || strings.EqualFold(p.Local, "postmaster") {
		return false
	}
	return s.rdnsResult().Result == rdns.None
}

// heloFacts is what the HELO name says (decision R2).
type heloFacts struct {
	literal bool // an address literal, [192.0.2.1] or [IPv6:2001:db8::1]
	fqdn    bool // a domain name of at least two labels whose last is not all digits
	ourName bool // our host name or our address, from a client that is not on this host
}

// notFQDN: neither a full domain name nor an address literal.
func (h heloFacts) notFQDN() bool { return !h.literal && !h.fqdn }

func (s *session) heloFacts(name string) heloFacts {
	name = strings.TrimSuffix(name, ".")
	h := heloFacts{literal: validAddressLiteral(name), fqdn: fqdn(name)}
	if s.remote.Addr().Unmap().IsLoopback() {
		return h
	}
	local := localAddr(s.raw.LocalAddr())
	if local.IsValid() && local == s.remote.Addr().Unmap() {
		return h
	}
	switch {
	case strings.EqualFold(name, s.cfg.Hostname):
		h.ourName = true
	case local.IsValid():
		inner := strings.TrimSuffix(strings.TrimPrefix(name, "["), "]")
		if len(inner) > 5 && strings.EqualFold(inner[:5], "IPv6:") {
			inner = inner[5:]
		}
		if a, err := netip.ParseAddr(inner); err == nil && a.Unmap() == local {
			h.ourName = true
		}
	}
	return h
}

// fqdn: a valid domain name with a dot, whose last label is not all digits (so not a bare IPv4 address).
func fqdn(name string) bool {
	if !validDomain(name) || !strings.Contains(name, ".") {
		return false
	}
	last := name[strings.LastIndexByte(name, '.')+1:]
	return strings.Trim(last, "0123456789") != ""
}

func localAddr(a net.Addr) netip.Addr {
	if t, ok := a.(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(t.IP); ok {
			return ip.Unmap()
		}
	}
	return netip.Addr{}
}

// heloData is the helo event's data: the name, ESMTP, and what the name says. matches_rdns is true or false when
// reverse DNS gave a name to compare, else nil (unknown).
func (s *session) heloData(name string) map[string]any {
	h := s.heloFacts(name)
	data := map[string]any{
		"name": clean(name, maxDomain, false), "esmtp": s.esmtp,
		"is_ip_literal": h.literal, "fqdn": h.fqdn, "our_name": h.ourName, "matches_rdns": nil,
	}
	if s.rdnsCheck != nil {
		switch c := s.rdnsResult(); c.Result {
		case rdns.Pass:
			data["matches_rdns"] = strings.EqualFold(strings.TrimSuffix(name, "."), c.Name)
		case rdns.Mismatch, rdns.None:
			data["matches_rdns"] = false
		}
	}
	return data
}
