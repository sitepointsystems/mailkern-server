// Package dmarc evaluates DMARC for received mail, RFC 9989 (the DMARC revision, which replaces RFC 7489), from
// the standard library and package dnsq.
//
// For each author domain (the domain of an address in the From field) it finds the policy record by the DNS tree
// walk of section 4.10 (no Public Suffix List: decision D5, 2026-12-06), finds the Organizational Domains the
// same way, and checks whether SPF (the MAIL FROM identity only) or a DKIM signature that passed is aligned with
// the author domain, strictly or relaxed as the record says. The outcome says pass, fail, none (no policy),
// temperror (DNS failed) or permerror, and the policy to apply on fail: p, sp or np by where the record was
// found and whether the author domain exists, one step less under t=y.
//
// Limits: a tree walk asks at most 8 names (section 4.10); one message asks at most MaxLookups names in all,
// each lookup cached, and gets CheckTimeout. Running out is a temperror, never a pass.
//
// Not here: the reports themselves (rua: the control plane builds them from the trace since M5.6; ruf is left
// out), and the local policy that may override the domain's (the verdict, M1.11).
package dmarc

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

// Result is a DMARC result as RFC 8601 names it.
type Result string

// The results.
const (
	None      Result = "none"
	Pass      Result = "pass"
	Fail      Result = "fail"
	TempError Result = "temperror"
	PermError Result = "permerror"
)

// Limits.
const (
	MaxWalk      = 8  // names one tree walk asks (RFC 9989 section 4.10)
	MaxLookups   = 40 // names one message asks, across its walks
	MaxAuthors   = 4  // author domains evaluated for one message
	CheckTimeout = 10 * time.Second
	maxDomain    = 253
)

// Identifiers are what SPF and DKIM authenticated for a message.
type Identifiers struct {
	// SPFDomain is the MAIL FROM domain when SPF passed for it; "" otherwise. SPF's HELO identity does not count.
	SPFDomain string
	// DKIMDomains are the d= domains of the signatures that passed.
	DKIMDomains []string
}

// Outcome is the evaluation for one author domain.
type Outcome struct {
	Result       Result
	Author       string // the From domain
	PolicyDomain string // where the policy record was found; "" without one
	OrgDomain    string // the author domain's Organizational Domain
	Policy       Policy // the policy that applies to the author domain (p, sp or np, after t=y)
	Disposition  Policy // what to do: Policy on fail, none otherwise
	SPFAligned   bool
	DKIMAligned  bool
	Reason       string // why it is not pass, in words, without outside data beyond domains
	// Published is the policy record as found at PolicyDomain (its policy tags; the reporting addresses are not
	// kept), for the aggregate reports the control plane sends (M5.6); nil without one.
	Published *Record
}

// Checker evaluates DMARC with DNS.
type Checker struct {
	DNS dnsq.Resolver
}

// Check evaluates each author domain, at most MaxAuthors, with one cache and one lookup budget for the message.
// The caller checks the From field; authors are lower-case domains without a trailing dot.
func (c Checker) Check(ctx context.Context, authors []string, ids Identifiers) ([]Outcome, int) {
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	w := &walker{ctx: ctx, dns: c.DNS, cache: map[string]answer{}}
	var out []Outcome
	for i, a := range authors {
		if i == MaxAuthors {
			break
		}
		out = append(out, w.evaluate(dnsq.Name(a), ids))
	}
	return out, w.lookups
}

// answer is what one _dmarc name gave.
type answer struct {
	rec   Record
	found bool // exactly one valid record
	err   error
}

type walker struct {
	ctx         context.Context
	dns         dnsq.Resolver
	cache       map[string]answer
	existsCache map[string]existence
	lookups     int
}

type existence struct {
	exists bool
	err    error
}

var errBudget = errors.New("dmarc: lookup budget spent")

// at asks _dmarc.<domain>: exactly one valid DMARC record is found; none, several or only invalid ones are not.
func (w *walker) at(domain string) answer {
	if a, ok := w.cache[domain]; ok {
		return a
	}
	if w.lookups >= MaxLookups {
		return answer{err: errBudget}
	}
	w.lookups++
	txts, err := w.dns.TXT(w.ctx, "_dmarc."+domain)
	var a answer
	switch {
	case errors.Is(err, dnsq.ErrNotFound):
	case err != nil:
		a.err = err
	default:
		n := 0
		for _, t := range txts {
			if !IsDMARC(t) {
				continue
			}
			n++
			if rec, err := ParseRecord(t); err == nil {
				a.rec, a.found = rec, true
			} else {
				a.found = false
				n = 2 // an invalid DMARC record: the name has no usable one
			}
		}
		if n != 1 {
			a.found = false
		}
	}
	w.cache[domain] = a
	return a
}

// path is the list of names a tree walk from domain asks, most labels first (RFC 9989 section 4.10): the
// domain, then, with 8 labels or more, its last 7, then one label fewer each time, down to one label.
func path(domain string) []string {
	labels := strings.Split(domain, ".")
	out := []string{domain}
	n := len(labels)
	if n >= MaxWalk {
		n = MaxWalk
	}
	for k := n - 1; k >= 1; k-- {
		out = append(out, strings.Join(labels[len(labels)-k:], "."))
	}
	return out
}

// policyRecord finds the policy record for author: at the author domain, else the first one up the walk.
func (w *walker) policyRecord(author string) (string, Record, error) {
	for _, d := range path(author) {
		a := w.at(d)
		if a.err != nil {
			return "", Record{}, a.err
		}
		if a.found {
			return d, a.rec, nil
		}
	}
	return "", Record{}, nil
}

// orgDomain finds domain's Organizational Domain (RFC 9989 section 4.10.2): walking up, a record with psd=n
// marks it, a record above the start with psd=y marks the name one label below; otherwise the name with the
// fewest labels that has a record, and without any record the domain itself.
func (w *walker) orgDomain(domain string) (string, error) {
	p := path(domain)
	fewest := ""
	for i, d := range p {
		a := w.at(d)
		if a.err != nil {
			return "", a.err
		}
		if !a.found {
			continue
		}
		switch {
		case a.rec.PSD == 'n':
			return d, nil
		case a.rec.PSD == 'y' && i > 0:
			return below(domain, d), nil
		}
		fewest = d
	}
	if fewest == "" {
		return domain, nil
	}
	return fewest, nil
}

// below is the name one label below ancestor on the way to domain.
func below(domain, ancestor string) string {
	rest := strings.TrimSuffix(domain, "."+ancestor)
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		rest = rest[i+1:]
	}
	return rest + "." + ancestor
}

// exists tells whether domain exists for np (RFC 9989 section 4.7): a name without A, AAAA and MX records
// does not.
func (w *walker) exists(domain string) (bool, error) {
	if w.existsCache == nil {
		w.existsCache = map[string]existence{}
	}
	if e, ok := w.existsCache[domain]; ok {
		return e.exists, e.err
	}
	var e existence
	for _, q := range []string{"ip4", "ip6", "mx"} {
		if w.lookups >= MaxLookups {
			e.err = errBudget
			break
		}
		w.lookups++
		var err error
		n := 0
		if q == "mx" {
			var hosts []string
			hosts, err = w.dns.MX(w.ctx, domain)
			n = len(hosts) // a null MX alone, without A or AAAA, counts as no mail domain here
		} else {
			var addrs []netip.Addr
			addrs, err = w.dns.IP(w.ctx, q, domain)
			n = len(addrs)
		}
		if err == nil && n > 0 {
			e.exists = true
			break
		}
		if err != nil && !errors.Is(err, dnsq.ErrNotFound) {
			e.err = err
			break
		}
	}
	w.existsCache[domain] = e
	return e.exists, e.err
}

// aligned tells whether id is aligned with author: the same name (strict), or the same Organizational Domain
// (relaxed). Only a name under the author's Organizational Domain can share it, so others cost no lookup.
func (w *walker) aligned(id, author, authorOrg string, mode byte) (bool, error) {
	id = dnsq.Name(id)
	if id == "" {
		return false, nil
	}
	if id == author {
		return true, nil
	}
	if mode == 's' || !(id == authorOrg || strings.HasSuffix(id, "."+authorOrg)) {
		return false, nil
	}
	org, err := w.orgDomain(id)
	return org == authorOrg, err
}

func (w *walker) evaluate(author string, ids Identifiers) Outcome {
	o := Outcome{Author: author, Policy: PolicyNone, Disposition: PolicyNone}
	if !validDomain(author) {
		o.Result, o.Reason = PermError, "the From domain is not a domain name"
		return o
	}
	where, rec, err := w.policyRecord(author)
	switch {
	case err != nil:
		o.Result, o.Reason = TempError, "the policy record could not be looked up"
		return o
	case where == "":
		o.Result, o.Reason = None, "no DMARC policy"
		// Without a policy there is no verdict, but whether SPF and DKIM are aligned is still a fact the trace
		// shows (work item #709): relaxed, the default of a record without aspf or adkim. A lookup that fails here
		// leaves the identifier not aligned; it changes no result.
		org, err := w.orgDomain(author)
		if err != nil {
			return o
		}
		o.OrgDomain = org
		if ok, _ := w.aligned(ids.SPFDomain, author, org, 'r'); ok {
			o.SPFAligned = true
		}
		for _, d := range ids.DKIMDomains {
			if ok, _ := w.aligned(d, author, org, 'r'); ok {
				o.DKIMAligned = true
				break
			}
		}
		return o
	}
	o.PolicyDomain = where
	published := rec
	o.Published = &published
	org, err := w.orgDomain(author)
	if err != nil {
		o.Result, o.Reason = TempError, "the Organizational Domain could not be found"
		return o
	}
	o.OrgDomain = org

	var temp error
	if ok, err := w.aligned(ids.SPFDomain, author, org, rec.ASPF); ok {
		o.SPFAligned = true
	} else if err != nil {
		temp = err
	}
	for _, d := range ids.DKIMDomains {
		if ok, err := w.aligned(d, author, org, rec.ADKIM); ok {
			o.DKIMAligned = true
			break
		} else if err != nil {
			temp = err
		}
	}

	// the policy for this author domain
	p := rec.P
	if where != author {
		switch {
		case rec.NP != "":
			exists, err := w.exists(author)
			switch {
			case err != nil && !(o.SPFAligned || o.DKIMAligned):
				temp = err
			case !exists:
				p = rec.NP
			case rec.SP != "":
				p = rec.SP
			}
		case rec.SP != "":
			p = rec.SP
		}
	}
	if rec.Testing {
		switch p {
		case PolicyReject:
			p = PolicyQuarantine
		case PolicyQuarantine:
			p = PolicyNone
		}
	}
	o.Policy = p

	switch {
	case o.SPFAligned || o.DKIMAligned:
		o.Result = Pass
	case temp != nil:
		o.Result, o.Reason = TempError, "an alignment could not be checked"
	default:
		o.Result, o.Disposition = Fail, p
		o.Reason = "neither SPF nor DKIM is aligned with the From domain"
	}
	return o
}

// validDomain: 1 to 253 bytes of dot-separated labels of letters, digits, '-' and '_', at least two labels.
func validDomain(d string) bool {
	if d == "" || len(d) > maxDomain || !strings.Contains(d, ".") {
		return false
	}
	for _, label := range strings.Split(d, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
