package smtpd

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/rdns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// The connect-time checks (#1554, docs/MAILSERVER.md section 4, stages 2 and 3): the client's reverse DNS and its
// HELO name. They run on port 25 only; a submission client logs in, and many good ones have no reverse DNS.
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

// startChecks starts the reverse DNS check of the client, on port 25 when the server has a Checker. It writes the
// rdns event when the answer is in.
func (s *session) startChecks() {
	if s.srv.rdns == nil || s.cfg.Submission || !s.remote.Addr().IsValid() {
		return
	}
	s.checksAt = time.Now()
	ct, counts := s.ct, &s.srv.counts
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
