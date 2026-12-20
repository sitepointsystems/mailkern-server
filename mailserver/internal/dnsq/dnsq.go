// Package dnsq asks DNS the questions the authentication checks need (docs/MAILSERVER.md section 4): TXT for SPF
// (M1.8) and, next, DKIM keys and DMARC policies; A and AAAA; MX; PTR.
//
// System uses the standard library's resolver (net.Resolver, its own Go implementation, the container's
// resolv.conf) with a time limit per lookup. Zone answers from a fixed set of records, for the tests and for a
// stack that must not touch real DNS.
//
// Every answer is normalised the same way: host names in lower case without the trailing dot, TXT records with
// their strings joined (RFC 7208 3.3), at most MaxAnswers of each. An answer with no records and a name that does
// not exist (NXDOMAIN) are both ErrNotFound: SPF calls them void lookups (RFC 7208 4.6.4). Anything else that
// went wrong, a timeout or a server failure, is ErrTemporary.
package dnsq

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

// LookupTimeout is the time one lookup may take (docs/MAILSERVER.md section 4, "Limits": 5 s per lookup).
const LookupTimeout = 5 * time.Second

// MaxAnswers is the most records of one lookup that are used; the rest are ignored.
const MaxAnswers = 100

// MaxTXT is the most bytes of TXT records one lookup returns, all records together; beyond it the lookup fails as
// temporary rather than hand over a partial set.
const MaxTXT = 64 << 10

var (
	// ErrNotFound: the name does not exist, or has no record of the type asked.
	ErrNotFound = errors.New("dnsq: no such record")
	// ErrTemporary: the lookup failed for another reason, which may pass.
	ErrTemporary = errors.New("dnsq: lookup failed")
)

// Resolver answers the lookups. Names are host names; a trailing dot is allowed.
type Resolver interface {
	// TXT returns the TXT records at name, each with its strings joined.
	TXT(ctx context.Context, name string) ([]string, error)
	// IP returns the addresses at name: network "ip4" asks for A records, "ip6" for AAAA.
	IP(ctx context.Context, network, name string) ([]netip.Addr, error)
	// MX returns the exchange host names at name, in preference order. A null MX (RFC 7505) gives no names.
	MX(ctx context.Context, name string) ([]string, error)
	// PTR returns the names an address points to.
	PTR(ctx context.Context, addr netip.Addr) ([]string, error)
}

// System is the standard library's resolver with a time limit per lookup.
type System struct {
	r       *net.Resolver
	timeout time.Duration
}

// NewSystem returns a System; a timeout of zero is LookupTimeout.
func NewSystem(timeout time.Duration) *System {
	if timeout <= 0 {
		timeout = LookupTimeout
	}
	return &System{r: &net.Resolver{PreferGo: true}, timeout: timeout}
}

// NewSystemAt is NewSystem asking only the DNS server at server ("ip:port"), over UDP and TCP as the lookup needs
// (#1554, MK_MAIL_DNSBL_RESOLVER: the blocklists' own resolver). It is the standard library's resolver with its own
// Dial, so it needs no other module.
func NewSystemAt(server string, timeout time.Duration) (*System, error) {
	ap, err := netip.ParseAddrPort(server)
	if err != nil {
		return nil, fmt.Errorf("dnsq: the DNS server %q is not an ip:port", server)
	}
	s := NewSystem(timeout)
	addr := ap.String()
	s.r.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	return s, nil
}

func (s *System) TXT(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	txt, err := s.r.LookupTXT(ctx, Name(name))
	if err != nil {
		return nil, classify(err)
	}
	return txtAnswer(txt)
}

func (s *System) IP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	if network != "ip4" && network != "ip6" {
		return nil, fmt.Errorf("dnsq: network %q", network)
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	addrs, err := s.r.LookupNetIP(ctx, network, Name(name))
	if err != nil {
		return nil, classify(err)
	}
	out := make([]netip.Addr, 0, min(len(addrs), MaxAnswers))
	for _, a := range addrs {
		if len(out) < MaxAnswers {
			out = append(out, a.Unmap())
		}
	}
	return nonEmpty(out)
}

func (s *System) MX(ctx context.Context, name string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	mx, err := s.r.LookupMX(ctx, Name(name))
	if err != nil {
		// a null MX (RFC 7505) is an answer with one record whose host is "."; the standard library may give it
		// as a record or as an error with the records it found
		if len(mx) == 0 {
			return nil, classify(err)
		}
	}
	sort.SliceStable(mx, func(i, j int) bool { return mx[i].Pref < mx[j].Pref })
	if len(mx) == 0 {
		return nil, ErrNotFound
	}
	out := []string{}
	for _, m := range mx {
		if host := Name(m.Host); host != "" && len(out) < MaxAnswers {
			out = append(out, host)
		}
	}
	return out, nil
}

func (s *System) PTR(ctx context.Context, addr netip.Addr) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	names, err := s.r.LookupAddr(ctx, addr.Unmap().String())
	if err != nil && len(names) == 0 {
		return nil, classify(err)
	}
	out := []string{}
	for _, n := range names {
		if n := Name(n); n != "" && len(out) < MaxAnswers {
			out = append(out, n)
		}
	}
	return nonEmpty(out)
}

// Name is a host name as dnsq gives and takes it: lower case, without the trailing dot.
func Name(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

func classify(err error) error {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return ErrNotFound
	}
	return fmt.Errorf("%w: %v", ErrTemporary, err)
}

func txtAnswer(txt []string) ([]string, error) {
	total := 0
	for _, t := range txt {
		total += len(t)
	}
	if total > MaxTXT {
		return nil, fmt.Errorf("%w: TXT records of %d bytes", ErrTemporary, total)
	}
	if len(txt) > MaxAnswers {
		txt = txt[:MaxAnswers]
	}
	return nonEmpty(txt)
}

func nonEmpty[T any](v []T) ([]T, error) {
	if len(v) == 0 {
		return nil, ErrNotFound
	}
	return v, nil
}

// Zone answers from records set in it, and counts the lookups. It is safe for use from several goroutines. A
// name that has nothing set answers ErrNotFound; Fail makes a name's lookups of one type fail as temporary.
type Zone struct {
	mu      sync.Mutex
	records map[string][]string // "TXT name", "A name", "AAAA name", "MX name", "PTR address"
	failing map[string]bool
	lookups int
}

// NewZone returns an empty Zone.
func NewZone() *Zone {
	return &Zone{records: map[string][]string{}, failing: map[string]bool{}}
}

// Set gives name its records of type rtype ("TXT", "A", "AAAA", "MX" with the host names in preference order,
// or "PTR" where name is the address). It returns the zone, so calls can be chained.
func (z *Zone) Set(rtype, name string, values ...string) *Zone {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.records[rtype+" "+Name(name)] = values
	return z
}

// Fail makes the lookups of rtype at name fail as temporary.
func (z *Zone) Fail(rtype, name string) *Zone {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.failing[rtype+" "+Name(name)] = true
	return z
}

// Lookups is how many lookups the zone answered.
func (z *Zone) Lookups() int {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.lookups
}

func (z *Zone) get(ctx context.Context, rtype, name string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrTemporary, err)
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	z.lookups++
	key := rtype + " " + Name(name)
	if z.failing[key] {
		return nil, fmt.Errorf("%w: %s set to fail", ErrTemporary, key)
	}
	return nonEmpty(append([]string(nil), z.records[key]...))
}

func (z *Zone) TXT(ctx context.Context, name string) ([]string, error) {
	txt, err := z.get(ctx, "TXT", name)
	if err != nil {
		return nil, err
	}
	return txtAnswer(txt)
}

func (z *Zone) IP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	rtype := map[string]string{"ip4": "A", "ip6": "AAAA"}[network]
	if rtype == "" {
		return nil, fmt.Errorf("dnsq: network %q", network)
	}
	values, err := z.get(ctx, rtype, name)
	if err != nil {
		return nil, err
	}
	out := []netip.Addr{}
	for _, v := range values {
		if a, err := netip.ParseAddr(v); err == nil && len(out) < MaxAnswers {
			out = append(out, a.Unmap())
		}
	}
	return nonEmpty(out)
}

func (z *Zone) MX(ctx context.Context, name string) ([]string, error) {
	values, err := z.get(ctx, "MX", name)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, v := range values {
		if h := Name(v); h != "" && len(out) < MaxAnswers {
			out = append(out, h)
		}
	}
	return out, nil
}

func (z *Zone) PTR(ctx context.Context, addr netip.Addr) ([]string, error) {
	values, err := z.get(ctx, "PTR", addr.Unmap().String())
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, v := range values {
		if n := Name(v); n != "" && len(out) < MaxAnswers {
			out = append(out, n)
		}
	}
	return nonEmpty(out)
}
