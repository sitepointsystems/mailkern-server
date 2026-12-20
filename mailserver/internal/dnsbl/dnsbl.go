// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package dnsbl asks DNS blocklists about a connecting client (#1554, docs/MAILSERVER.md section 4, stage 2).
//
// The lists are the platform's (MK_MAIL_DNSBL, none by default: decision R3), each with its action: log, score
// some points, or reject (at RCPT; the smtpd package decides). A client's IPv4 address is asked as its reversed
// octets under the zone, an IPv6 address as the nibbles of its /64, reversed (one query per network, as the lists
// that list IPv6 expect).
//
// Only an A record in 127.0.0.0/8 counts as listed. The answers 127.255.255.252, .254 and .255 are the lists'
// error codes (a public resolver, too many queries, a typing error): errors, not listings, and an alarm on
// /healthz. Any other answer is an error, so a list that answers everything does not block the world. NXDOMAIN is
// not listed; a lookup that fails or runs out of time is an error. An error never scores and never refuses.
//
// Each list has ZoneBudget; all are asked in parallel. Listed and not listed are cached for CacheTTL per zone and
// query name, errors never; the cache holds at most MaxEntries and drops the oldest first.
package dnsbl

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

const (
	// MaxLists is the most lists the setting may name.
	MaxLists = 8
	// ZoneBudget is the time one list's lookup may take.
	ZoneBudget = 2 * time.Second
	// CacheTTL is how long a list's answer is kept.
	CacheTTL = 15 * time.Minute
	// MaxEntries is the most answers the cache holds.
	MaxEntries = 100_000
	// MaxCodes is the most answer codes kept of one lookup.
	MaxCodes = 8
	// MaxScore is the most points one list may add (20.0).
	MaxScore spam.Score = 200
)

// The actions of a list.
const (
	Log    = "log"
	Scored = "score"
	Reject = "reject"
)

// List is one blocklist and what a listing does.
type List struct {
	Zone   string
	Action string     // Log, Scored or Reject
	Score  spam.Score // the points, for Scored
}

// Parse reads MK_MAIL_DNSBL: "zone=action,...", the action log, score:<points> (one decimal at most, up to 20.0)
// or reject. Empty is no lists. A zone that is not a domain name, a zone named twice, more than MaxLists, or an
// action not known is an error, and the daemon does not start.
func Parse(setting string) ([]List, error) {
	setting = strings.TrimSpace(setting)
	if setting == "" {
		return nil, nil
	}
	var out []List
	for _, entry := range strings.Split(setting, ",") {
		zone, action, ok := strings.Cut(strings.TrimSpace(entry), "=")
		zone = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(zone), "."))
		action = strings.ToLower(strings.TrimSpace(action))
		if !ok || !domainName(zone) {
			return nil, fmt.Errorf("dnsbl: %q is not zone=action with a domain name", truncate(entry))
		}
		if slices.ContainsFunc(out, func(l List) bool { return l.Zone == zone }) {
			return nil, fmt.Errorf("dnsbl: the zone %s is named twice", zone)
		}
		l := List{Zone: zone, Action: action}
		switch {
		case action == Log, action == Reject:
		case strings.HasPrefix(action, Scored+":"):
			points, err := parsePoints(strings.TrimPrefix(action, Scored+":"))
			if err != nil {
				return nil, fmt.Errorf("dnsbl: %s: %w", zone, err)
			}
			l.Action, l.Score = Scored, points
		default:
			return nil, fmt.Errorf("dnsbl: %s: the action %q is not log, score:<points> or reject", zone, truncate(action))
		}
		out = append(out, l)
		if len(out) > MaxLists {
			return nil, fmt.Errorf("dnsbl: more than %d lists", MaxLists)
		}
	}
	return out, nil
}

// parsePoints reads "3", "3.0" or "0.5" as tenths, 0.1 to MaxScore.
func parsePoints(s string) (spam.Score, error) {
	whole, frac, dot := strings.Cut(s, ".")
	if whole == "" || len(whole) > 3 || dot && len(frac) != 1 || strings.Trim(whole+frac, "0123456789") != "" {
		return 0, fmt.Errorf("the points %q are not a number with at most one decimal", truncate(s))
	}
	n, _ := strconv.Atoi(whole)
	t := n * 10
	if dot {
		t += int(frac[0] - '0')
	}
	if t < 1 || spam.Score(t) > MaxScore {
		return 0, fmt.Errorf("the points %q are not between 0.1 and %s", s, MaxScore)
	}
	return spam.Score(t), nil
}

func truncate(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// domainName: two or more labels of letters, digits and hyphens, 1 to 63 long, not starting or ending with a
// hyphen; at most 200 in all, so a query name under it stays within 253.
func domainName(s string) bool {
	if len(s) > 200 || !strings.Contains(s, ".") {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		if strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return true
}

// QueryName is the name asked of zone about addr: the reversed octets of an IPv4 address, the reversed nibbles of
// an IPv6 address's /64.
func QueryName(addr netip.Addr, zone string) string {
	addr = addr.Unmap()
	var b strings.Builder
	if addr.Is4() {
		a := addr.As4()
		for i := 3; i >= 0; i-- {
			b.WriteString(strconv.Itoa(int(a[i])))
			b.WriteByte('.')
		}
	} else {
		a := addr.As16()
		const hex = "0123456789abcdef"
		for i := 7; i >= 0; i-- {
			b.WriteByte(hex[a[i]&0xf])
			b.WriteByte('.')
			b.WriteByte(hex[a[i]>>4])
			b.WriteByte('.')
		}
	}
	return b.String() + zone
}

// Answer is one list's answer about one client.
type Answer struct {
	Zone   string
	Listed bool
	Codes  []string // the A records, when listed or when they were the list's error codes
	Took   time.Duration
	Error  string // empty, or why the answer is not known
	Alarm  bool   // the list answered with one of its error codes
	Cached bool
}

var errorCodes = map[netip.Addr]string{
	netip.AddrFrom4([4]byte{127, 255, 255, 252}): "the list refused the query: a typing error in the zone",
	netip.AddrFrom4([4]byte{127, 255, 255, 254}): "the list refused the query: asked through a public resolver",
	netip.AddrFrom4([4]byte{127, 255, 255, 255}): "the list refused the query: too many queries",
}

// ReadAnswer reads a lookup's result: listed, not listed, or an error (with the alarm for a list's error code).
func ReadAnswer(ips []netip.Addr, err error) Answer {
	switch {
	case errors.Is(err, dnsq.ErrNotFound):
		return Answer{}
	case err != nil:
		return Answer{Error: "the lookup failed or timed out"}
	}
	var a Answer
	loopback := netip.MustParsePrefix("127.0.0.0/8")
	for _, ip := range ips {
		ip = ip.Unmap()
		if len(a.Codes) < MaxCodes {
			a.Codes = append(a.Codes, ip.String())
		}
		if why, ok := errorCodes[ip]; ok {
			a.Error, a.Alarm = why, true
			continue
		}
		if !ip.Is4() || !loopback.Contains(ip) {
			if a.Error == "" {
				a.Error = "an answer outside 127.0.0.0/8"
			}
		}
	}
	if a.Error == "" && len(ips) > 0 {
		a.Listed = true
	}
	return a
}

// Checker asks the lists and caches their answers. It is safe for use from several goroutines.
type Checker struct {
	lists []List
	r     dnsq.Resolver
	now   func() time.Time
	max   int

	mu     sync.Mutex
	m      map[string]*list.Element // zone + " " + query name
	order  *list.List               // of *cached, oldest first
	day    string                   // the UTC day queries counts
	counts map[string]int64         // zone -> lookups made today
	alarms map[string]alarm         // zone -> its last error code
}

type cached struct {
	key   string
	ans   Answer
	until time.Time
}

type alarm struct {
	At     time.Time
	Reason string
}

// New returns a Checker of lists that asks r.
func New(lists []List, r dnsq.Resolver) *Checker {
	return &Checker{lists: lists, r: r, now: time.Now, max: MaxEntries, m: map[string]*list.Element{}, order: list.New(),
		counts: map[string]int64{}, alarms: map[string]alarm{}}
}

// Lists are the lists it asks.
func (c *Checker) Lists() []List { return c.lists }

// Check asks every list about addr, in parallel, each within ZoneBudget; the answers are in the lists' order.
func (c *Checker) Check(ctx context.Context, addr netip.Addr) []Answer {
	out := make([]Answer, len(c.lists))
	var wg sync.WaitGroup
	for i, l := range c.lists {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = c.ask(ctx, l.Zone, QueryName(addr, l.Zone))
		}()
	}
	wg.Wait()
	return out
}

func (c *Checker) ask(ctx context.Context, zone, name string) Answer {
	key := zone + " " + name
	if a, ok := c.cached(key); ok {
		return a
	}
	start := c.now()
	ctx, cancel := context.WithTimeout(ctx, ZoneBudget)
	ips, err := c.r.IP(ctx, "ip4", name)
	cancel()
	a := ReadAnswer(ips, err)
	a.Zone, a.Took = zone, c.now().Sub(start)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !dnsq.IsBusy(err) {
		c.countLocked(zone)
	}
	if a.Alarm {
		c.alarms[zone] = alarm{At: c.now().UTC(), Reason: a.Error}
	}
	if a.Error == "" {
		c.putLocked(key, a)
	}
	return a
}

func (c *Checker) countLocked(zone string) {
	if day := c.now().UTC().Format(time.DateOnly); day != c.day {
		c.day, c.counts = day, map[string]int64{}
	}
	c.counts[zone]++
}

func (c *Checker) cached(key string) (Answer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[key]
	if !ok {
		return Answer{}, false
	}
	e := el.Value.(*cached)
	if !c.now().Before(e.until) {
		c.order.Remove(el)
		delete(c.m, key)
		return Answer{}, false
	}
	a := e.ans
	a.Took, a.Cached = 0, true
	return a, true
}

func (c *Checker) putLocked(key string, a Answer) {
	if el, ok := c.m[key]; ok {
		c.order.Remove(el)
		delete(c.m, key)
	}
	for len(c.m) >= c.max {
		front := c.order.Front()
		c.order.Remove(front)
		delete(c.m, front.Value.(*cached).key)
	}
	c.m[key] = c.order.PushBack(&cached{key: key, ans: a, until: c.now().Add(CacheTTL)})
}

// Len is how many answers the cache holds.
func (c *Checker) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

// ZoneStatus is one list's line on /healthz.
type ZoneStatus struct {
	Zone         string     `json:"zone"`
	Action       string     `json:"action"`
	Score        string     `json:"score,omitempty"`
	QueriesToday int64      `json:"queries_today"`
	Alarm        string     `json:"alarm,omitempty"` // the list's last error code, within the last day
	AlarmAt      *time.Time `json:"alarm_at,omitempty"`
}

// Status is each list's queries today (UTC) and its alarm, for /healthz: the volume a list's terms speak of, and
// whether it is refusing us.
func (c *Checker) Status() []ZoneStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now().UTC()
	today := now.Format(time.DateOnly)
	out := make([]ZoneStatus, 0, len(c.lists))
	for _, l := range c.lists {
		z := ZoneStatus{Zone: l.Zone, Action: l.Action}
		if l.Action == Scored {
			z.Score = l.Score.String()
		}
		if c.day == today {
			z.QueriesToday = c.counts[l.Zone]
		}
		if a, ok := c.alarms[l.Zone]; ok && now.Sub(a.At) < 24*time.Hour {
			at := a.At
			z.Alarm, z.AlarmAt = a.Reason, &at
		}
		out = append(out, z)
	}
	return out
}

// Verdict is what the answers mean together.
type Verdict struct {
	// Reject is the first list set to reject that lists the client; empty when none does.
	Reject string
	// Hits are the scoring lists that list the client, as spam rule hits ("dnsbl_" and the zone).
	Hits []spam.Hit
	// Action is the strongest action taken: "reject", "score", "log", or "none" when no list lists the client.
	Action string
}

// Decide reads answers (in the lists' order) under the lists' actions. An error never counts.
func (c *Checker) Decide(answers []Answer) Verdict {
	v := Verdict{Action: "none"}
	rank := map[string]int{"none": 0, Log: 1, Scored: 2, Reject: 3}
	for i, a := range answers {
		if i >= len(c.lists) || !a.Listed {
			continue
		}
		l := c.lists[i]
		switch l.Action {
		case Reject:
			if v.Reject == "" {
				v.Reject = l.Zone
			}
		case Scored:
			v.Hits = append(v.Hits, spam.Hit{Rule: RuleName(l.Zone), Score: l.Score})
		}
		if rank[l.Action] > rank[v.Action] {
			v.Action = l.Action
		}
	}
	return v
}

// RuleName is a scoring list's rule name: "dnsbl_" and the zone with its dots and hyphens as underscores.
func RuleName(zone string) string {
	return "dnsbl_" + strings.NewReplacer(".", "_", "-", "_").Replace(zone)
}

// Pending is the lists' answers coming, started at accept.
type Pending struct {
	done chan struct{}
	res  []Answer
}

// Start asks the lists about addr in its own goroutine; then, when not nil, gets the answers before Done closes.
func (c *Checker) Start(ctx context.Context, addr netip.Addr, then func([]Answer)) *Pending {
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

// Wait returns the answers, or nil (no answer: nothing listed, nothing refused) when ctx ends first or p is nil.
func (p *Pending) Wait(ctx context.Context) []Answer {
	if p == nil {
		return nil
	}
	select {
	case <-p.done:
		return p.res
	case <-ctx.Done():
		return nil
	}
}
