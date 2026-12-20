// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package rdns checks a connecting client's reverse DNS (#1554, docs/MAILSERVER.md section 4, stage 2): the PTR
// names of its IP, and whether one of them resolves back to that IP (forward-confirmed reverse DNS, FCrDNS).
//
// The results:
//
//   - Pass: a PTR name (of at most MaxNames) has an A or AAAA record that is the IP;
//   - Mismatch: there are PTR names, and none of them resolves back to the IP;
//   - None: the IP has no PTR record (NXDOMAIN or an empty answer);
//   - TempError: a lookup failed or ran out of time, so nothing is known. It never scores and never refuses.
//
// The budgets (decision R7) are PTRBudget for the PTR lookup, then ForwardBudget for the forward lookups of all
// names in parallel. Pass and Mismatch are cached for PassTTL, None for NoneTTL; TempError is never cached. The
// cache holds at most MaxEntries IPs and drops the oldest first. The cap on lookups in flight is the resolver's
// (dnsq.Limit), shared with the blocklist lookups.
package rdns

import (
	"container/list"
	"context"
	"errors"
	"net/netip"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

// Result is a check's outcome.
type Result string

const (
	Pass      Result = "pass"
	Mismatch  Result = "mismatch"
	None      Result = "none"
	TempError Result = "temperror"
)

const (
	// PTRBudget is the time the PTR lookup may take.
	PTRBudget = 2 * time.Second
	// ForwardBudget is the time the forward lookups of the PTR names may take, all together.
	ForwardBudget = time.Second
	// Budget is the most a check takes.
	Budget = PTRBudget + ForwardBudget
	// MaxNames is the most PTR names that are looked up forward; the rest are ignored.
	MaxNames = 3
	// PassTTL is how long Pass and Mismatch are cached.
	PassTTL = time.Hour
	// NoneTTL is how long None is cached.
	NoneTTL = 15 * time.Minute
	// MaxEntries is the most IPs the cache holds.
	MaxEntries = 100_000
	// MaxName is the longest name a Check gives; a longer one is cut.
	MaxName = 253
)

// Check is one IP's answer.
type Check struct {
	Result Result
	// Name is the PTR name that passed, or else the first one; empty for None and for a PTR that failed.
	Name string
	// NamesChecked is how many PTR names were looked up forward.
	NamesChecked int
	// Took is how long the check took; zero when it came from the cache.
	Took time.Duration
	// Cached is true when the answer came from the cache.
	Cached bool
}

// Checker makes the checks and caches their answers. It is safe for use from several goroutines.
type Checker struct {
	r   dnsq.Resolver
	now func() time.Time
	max int

	mu    sync.Mutex
	m     map[netip.Addr]*list.Element
	order *list.List // of *cached, oldest first
}

type cached struct {
	addr  netip.Addr
	check Check
	until time.Time
}

// New returns a Checker that asks r.
func New(r dnsq.Resolver) *Checker {
	return &Checker{r: r, now: time.Now, max: MaxEntries, m: map[netip.Addr]*list.Element{}, order: list.New()}
}

// Check returns addr's answer, from the cache when it has one. ctx can end it early, as TempError.
func (c *Checker) Check(ctx context.Context, addr netip.Addr) Check {
	addr = addr.Unmap()
	if ch, ok := c.cached(addr); ok {
		return ch
	}
	start := c.now()
	ch := c.lookup(ctx, addr)
	ch.Took = c.now().Sub(start)
	switch ch.Result {
	case Pass, Mismatch:
		c.put(addr, ch, PassTTL)
	case None:
		c.put(addr, ch, NoneTTL)
	}
	return ch
}

// Len is how many IPs the cache holds.
func (c *Checker) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

func (c *Checker) lookup(ctx context.Context, addr netip.Addr) Check {
	pctx, cancel := context.WithTimeout(ctx, PTRBudget)
	names, err := c.r.PTR(pctx, addr)
	cancel()
	switch {
	case errors.Is(err, dnsq.ErrNotFound):
		return Check{Result: None}
	case err != nil:
		return Check{Result: TempError}
	}
	if len(names) > MaxNames {
		names = names[:MaxNames]
	}
	network := "ip4"
	if addr.Is6() {
		network = "ip6"
	}
	fctx, cancel := context.WithTimeout(ctx, ForwardBudget)
	defer cancel()
	type answer struct {
		match bool
		err   error
	}
	answers := make([]answer, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ips, err := c.r.IP(fctx, network, n)
			if err != nil && !errors.Is(err, dnsq.ErrNotFound) {
				answers[i].err = err
				return
			}
			for _, ip := range ips {
				if ip.Unmap() == addr {
					answers[i].match = true
				}
			}
		}()
	}
	wg.Wait()
	ch := Check{Result: Mismatch, Name: cut(names[0]), NamesChecked: len(names)}
	for i, a := range answers {
		if a.match {
			ch.Result, ch.Name = Pass, cut(names[i])
			return ch
		}
	}
	for _, a := range answers {
		if a.err != nil {
			ch.Result = TempError
		}
	}
	return ch
}

func cut(name string) string {
	if len(name) > MaxName {
		return name[:MaxName]
	}
	return name
}

func (c *Checker) cached(addr netip.Addr) (Check, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[addr]
	if !ok {
		return Check{}, false
	}
	e := el.Value.(*cached)
	if !c.now().Before(e.until) {
		c.order.Remove(el)
		delete(c.m, addr)
		return Check{}, false
	}
	ch := e.check
	ch.Took, ch.Cached = 0, true
	return ch, true
}

func (c *Checker) put(addr netip.Addr, ch Check, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[addr]; ok {
		c.order.Remove(el)
		delete(c.m, addr)
	}
	for len(c.m) >= c.max {
		front := c.order.Front()
		c.order.Remove(front)
		delete(c.m, front.Value.(*cached).addr)
	}
	c.m[addr] = c.order.PushBack(&cached{addr: addr, check: ch, until: c.now().Add(ttl)})
}

// Pending is a check running in the background, started at accept so the greeting never waits for DNS.
type Pending struct {
	done chan struct{}
	res  Check
}

// Start runs the check of addr in its own goroutine; ctx (the server's) can end it early. then, when not nil, gets
// the answer in that goroutine before Done is closed (the session writes its trace event there).
func (c *Checker) Start(ctx context.Context, addr netip.Addr, then func(Check)) *Pending {
	p := &Pending{done: make(chan struct{})}
	go func() {
		defer close(p.done)
		p.res = c.Check(ctx, addr)
		if then != nil {
			then(p.res)
		}
	}()
	return p
}

// Done is closed when the check has its answer.
func (p *Pending) Done() <-chan struct{} { return p.done }

// Wait returns the answer, or TempError when ctx ends first. A nil Pending (no check was started) gives the zero
// Check, whose Result is empty.
func (p *Pending) Wait(ctx context.Context) Check {
	if p == nil {
		return Check{}
	}
	select {
	case <-p.done:
		return p.res
	case <-ctx.Done():
		return Check{Result: TempError}
	}
}

// Ready returns the answer and true when the check is done, without waiting.
func (p *Pending) Ready() (Check, bool) {
	if p == nil {
		return Check{}, false
	}
	select {
	case <-p.done:
		return p.res, true
	default:
		return Check{}, false
	}
}
