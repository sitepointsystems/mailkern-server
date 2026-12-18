// Package spf checks whether a client may send mail for a domain: RFC 7208, the Sender Policy Framework, at
// stage 4 of the receiving pipeline (docs/MAILSERVER.md section 4; work item #410, M1.8).
//
// It evaluates check_host() in full: the record selection of section 4.5, the mechanisms all, include, a, mx, ptr,
// ip4, ip6 and exists with their qualifiers and dual CIDR lengths, the redirect modifier, and the macros of
// section 7 in domain specifications. The limits of section 4.6.4 hold: at most 10 terms that cause DNS lookups
// (include, a, mx, ptr, exists, redirect), at most 2 of them void (no records or no such name), at most 10 names
// of one mx or ptr; past them the result is permerror. Every lookup has 5 s and a whole check 15 s
// (docs/MAILSERVER.md section 4, "Limits"); past them it is temperror.
//
// Left out on purpose: the exp= explanation (docs/MAILSERVER.md section 0: we do not put a sender's text in our
// replies; exp= is parsed and ignored), and the p macro, which would need PTR lookups the RFC itself advises
// against: it expands to "unknown", as section 7.3 allows when no name is validated.
package spf

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

// Result is an SPF result (RFC 7208, section 2.6).
type Result string

const (
	None      Result = "none"
	Neutral   Result = "neutral"
	Pass      Result = "pass"
	Fail      Result = "fail"
	SoftFail  Result = "softfail"
	TempError Result = "temperror"
	PermError Result = "permerror"
)

// Results are all the results, for checking a value read back.
var Results = []Result{None, Neutral, Pass, Fail, SoftFail, TempError, PermError}

const (
	// MaxLookups is the most terms that cause DNS lookups in one check (RFC 7208 4.6.4).
	MaxLookups = 10
	// MaxVoidLookups is the most of those lookups that may find nothing (RFC 7208 4.6.4).
	MaxVoidLookups = 2
	// MaxNames is the most names one mx or ptr term looks at (RFC 7208 4.6.4).
	MaxNames = 10
	// CheckTimeout is the time a whole check may take.
	CheckTimeout = 15 * time.Second
	// MaxMechanism is the most bytes of the matched term an Outcome keeps; it is text from DNS.
	MaxMechanism = 100
)

// Outcome is a check's answer, for the Received-SPF and Authentication-Results fields and the trace.
type Outcome struct {
	Result Result
	// Identity is "mailfrom", or "helo" for the null sender, whose check uses the HELO name (RFC 7208 2.4).
	Identity string
	// Domain is the domain whose record was checked; Sender the address it was checked for.
	Domain, Sender string
	// Mechanism is the term that decided it ("ip4:192.0.2.0/24", "-all", "default" when none matched), or why
	// it is an error. It is printable ASCII, at most MaxMechanism bytes.
	Mechanism string
	// Lookups and VoidLookups are the DNS-querying terms evaluated and how many of them found nothing.
	Lookups, VoidLookups int
}

// Checker checks with a resolver.
type Checker struct {
	DNS dnsq.Resolver
}

// Check checks client ip for the envelope sender mailFrom, or for the HELO name when mailFrom is "" (the null
// sender). A domain that is not a host name, such as an address literal in HELO, gives none.
func (c Checker) Check(ctx context.Context, ip netip.Addr, helo, mailFrom string) Outcome {
	o := Outcome{Identity: "mailfrom", Sender: mailFrom}
	helo = dnsq.Name(helo)
	if mailFrom == "" {
		o.Identity, o.Sender = "helo", "postmaster@"+helo
	}
	at := strings.LastIndexByte(o.Sender, '@')
	local, domain := o.Sender[:max(at, 0)], dnsq.Name(o.Sender[at+1:])
	if local == "" {
		local = "postmaster"
	}
	o.Domain = domain
	if !ip.IsValid() || !hostName(domain) {
		o.Result, o.Mechanism = None, "not a domain name"
		return o
	}
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	e := &eval{dns: c.DNS, ip: ip.Unmap(), sender: o.Sender, local: local, senderDomain: domain, helo: helo}
	o.Result, o.Mechanism = e.checkHost(ctx, domain)
	o.Lookups, o.VoidLookups = e.lookups, e.voids
	o.Mechanism = printable(o.Mechanism, MaxMechanism)
	return o
}

type eval struct {
	dns                               dnsq.Resolver
	ip                                netip.Addr
	sender, local, senderDomain, helo string
	lookups, voids                    int
}

// stop ends the evaluation with permerror or temperror; its text is the Outcome's Mechanism.
type stop struct {
	result Result
	why    string
}

// reason is an error's text for the Outcome: a stop's own words, without its result.
func reason(err error) string {
	var s *stop
	if errors.As(err, &s) {
		return s.why
	}
	return err.Error()
}

func (s *stop) Error() string { return string(s.result) + ": " + s.why }

func perm(why string) error { return &stop{PermError, why} }
func temp(why string) error { return &stop{TempError, why} }

// checkHost is check_host() of RFC 7208, section 4: the result for domain, and the term that decided it.
func (e *eval) checkHost(ctx context.Context, domain string) (Result, string) {
	if !validDomain(domain) {
		return None, "not a domain name: " + domain
	}
	record, err := e.record(ctx, domain)
	var s *stop
	switch {
	case errors.As(err, &s):
		return s.result, s.why
	case record == "":
		return None, "no SPF record"
	}
	terms, err := parse(record)
	if err != nil {
		return PermError, err.Error()
	}
	var redirect *term
	for i := range terms {
		t := &terms[i]
		if t.modifier {
			if t.name == "redirect" {
				redirect = t
			}
			continue
		}
		matched, err := e.match(ctx, t, domain)
		if errors.As(err, &s) {
			return s.result, s.why
		}
		if err != nil {
			return PermError, reason(err)
		}
		if matched {
			return t.qualifier, t.text
		}
	}
	if redirect != nil {
		if err := e.count(); err != nil {
			return PermError, reason(err)
		}
		target, err := e.target(redirect.spec, domain)
		if err != nil {
			return PermError, reason(err)
		}
		r, why := e.checkHost(ctx, target)
		if r == None {
			// a redirect to a domain without a record is an error (RFC 7208 6.1)
			return PermError, "redirect=" + target + ": no SPF record"
		}
		return r, why
	}
	return Neutral, "default"
}

// record is the one SPF record at domain (RFC 7208 4.5): "" when there is none; permerror when there are two.
func (e *eval) record(ctx context.Context, domain string) (string, error) {
	txt, err := e.dns.TXT(ctx, domain)
	switch {
	case errors.Is(err, dnsq.ErrNotFound):
		return "", nil
	case err != nil:
		return "", temp("the TXT lookup of " + domain + " failed")
	}
	found := ""
	for _, t := range txt {
		if isSPF(t) {
			if found != "" {
				return "", perm("more than one SPF record at " + domain)
			}
			found = t
		}
	}
	return found, nil
}

// isSPF: the record begins with "v=spf1" followed by a space or its end (RFC 7208 4.5).
func isSPF(t string) bool {
	return len(t) >= 6 && strings.EqualFold(t[:6], "v=spf1") && (len(t) == 6 || t[6] == ' ')
}

// count takes one of the ten DNS-querying terms.
func (e *eval) count() error {
	e.lookups++
	if e.lookups > MaxLookups {
		return perm("more than 10 DNS lookups")
	}
	return nil
}

// void notes a lookup that found nothing.
func (e *eval) void() error {
	e.voids++
	if e.voids > MaxVoidLookups {
		return perm("more than 2 void DNS lookups")
	}
	return nil
}

// target expands a domain specification, or is the current domain when there is none.
func (e *eval) target(spec, domain string) (string, error) {
	if spec == "" {
		return domain, nil
	}
	name, err := e.expand(spec, domain)
	if err != nil {
		return "", perm(err.Error())
	}
	return truncate(name), nil
}

func (e *eval) network() string {
	if e.ip.Is4() {
		return "ip4"
	}
	return "ip6"
}

func (e *eval) match(ctx context.Context, t *term, domain string) (bool, error) {
	switch t.name {
	case "all":
		return true, nil
	case "ip4", "ip6":
		return t.prefix.Contains(e.ip), nil
	}
	if err := e.count(); err != nil {
		return false, err
	}
	target, err := e.target(t.spec, domain)
	if err != nil {
		return false, err
	}
	if t.name != "include" && !validDomain(target) {
		// a name no lookup can find (a macro gave an empty or overlong label): nothing there
		return false, e.void()
	}
	switch t.name {
	case "include":
		r, why := e.checkHost(ctx, target)
		switch r {
		case Pass:
			return true, nil
		case Fail, SoftFail, Neutral:
			return false, nil
		case TempError:
			return false, temp(why)
		case None:
			return false, perm("include:" + target + ": no SPF record")
		default:
			return false, perm(why)
		}
	case "a":
		addrs, err := e.addresses(ctx, target, true)
		return e.within(addrs, t), err
	case "mx":
		hosts, err := e.dns.MX(ctx, target)
		if done, err := e.answer(err, "MX", target); done {
			return false, err
		}
		if len(hosts) > MaxNames {
			return false, perm("more than 10 MX names at " + target)
		}
		for _, h := range hosts {
			addrs, err := e.addresses(ctx, h, false)
			if err != nil {
				return false, err
			}
			if e.within(addrs, t) {
				return true, nil
			}
		}
		return false, nil
	case "ptr":
		return e.ptr(ctx, target)
	case "exists":
		// always an A lookup, whatever the client's address (RFC 7208 5.7)
		addrs, err := e.dns.IP(ctx, "ip4", target)
		if done, err := e.answer(err, "A", target); done {
			return false, err
		}
		return len(addrs) > 0, nil
	}
	return false, perm("unknown mechanism " + t.name)
}

// answer handles a lookup's error: done is true when there is nothing to look at, with err set when the check
// must stop. A void answer counts towards the void limit.
func (e *eval) answer(err error, rtype, name string) (done bool, stopErr error) {
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, dnsq.ErrNotFound):
		return true, e.void()
	default:
		return true, temp("the " + rtype + " lookup of " + name + " failed")
	}
}

// addresses are the client family's addresses of name. void says whether finding none counts as a void lookup:
// it does for the a term's own name, not for each host of an mx term.
func (e *eval) addresses(ctx context.Context, name string, void bool) ([]netip.Addr, error) {
	addrs, err := e.dns.IP(ctx, e.network(), name)
	if errors.Is(err, dnsq.ErrNotFound) && !void {
		return nil, nil
	}
	if done, err := e.answer(err, "address", name); done {
		return nil, err
	}
	return addrs, nil
}

// within: one of addrs, cut to the term's CIDR length, contains the client.
func (e *eval) within(addrs []netip.Addr, t *term) bool {
	bits := t.cidr4
	if e.ip.Is6() {
		bits = t.cidr6
	}
	for _, a := range addrs {
		if a.Is4() != e.ip.Is4() {
			continue
		}
		if p, err := a.Prefix(bits); err == nil && p.Contains(e.ip) {
			return true
		}
	}
	return false
}

// ptr is RFC 7208 5.5: the client's PTR names, at most 10, each confirmed by a forward lookup that has the
// client's address; it matches when a confirmed name is target or ends in "."+target. A failed PTR lookup only
// fails to match.
func (e *eval) ptr(ctx context.Context, target string) (bool, error) {
	names, err := e.dns.PTR(ctx, e.ip)
	if errors.Is(err, dnsq.ErrNotFound) {
		return false, e.void()
	}
	if err != nil {
		return false, nil
	}
	if len(names) > MaxNames {
		names = names[:MaxNames]
	}
	for _, n := range names {
		if n != target && !strings.HasSuffix(n, "."+target) {
			continue
		}
		addrs, err := e.dns.IP(ctx, e.network(), n)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if a == e.ip {
				return true, nil
			}
		}
	}
	return false, nil
}

// validDomain: a host name SPF can be checked for: 1 to 253 bytes, at least two labels of 1 to 63 bytes, of
// printable ASCII without spaces, a last label that is not all digits.
func validDomain(d string) bool {
	if len(d) == 0 || len(d) > 253 {
		return false
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 {
			return false
		}
		for i := 0; i < len(l); i++ {
			if l[i] <= ' ' || l[i] > '~' {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}

// hostName: the identity checked is a host name of letters, digits, hyphens and underscores, so an address
// literal in HELO ("[192.0.2.1]") or a bare address is none (RFC 7208 4.3).
func hostName(d string) bool {
	if !validDomain(d) {
		return false
	}
	for i := 0; i < len(d); i++ {
		c := d[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// truncate drops labels from the left until the name is at most 253 bytes (RFC 7208 7.3).
func truncate(name string) string {
	name = strings.TrimSuffix(name, ".")
	for len(name) > 253 {
		i := strings.IndexByte(name, '.')
		if i < 0 {
			return name[len(name)-253:]
		}
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

// printable keeps the printable ASCII of s, at most n bytes.
func printable(s string, n int) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < n; i++ {
		if s[i] >= ' ' && s[i] <= '~' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
