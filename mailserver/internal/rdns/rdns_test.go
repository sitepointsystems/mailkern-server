// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package rdns

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

var (
	client4 = netip.MustParseAddr("192.0.2.10")
	client6 = netip.MustParseAddr("2001:db8::10")
)

func TestResults(t *testing.T) {
	z := dnsq.NewZone().
		Set("PTR", "192.0.2.10", "mail.example.com").
		Set("A", "mail.example.com", "192.0.2.10").
		Set("PTR", "192.0.2.11", "other.example.com").
		Set("A", "other.example.com", "198.51.100.7").
		Set("PTR", "192.0.2.13", "slow.example.com").
		Fail("A", "slow.example.com").
		Fail("PTR", "192.0.2.14").
		Set("PTR", "2001:db8::10", "v6.example.com").
		Set("AAAA", "v6.example.com", "2001:db8::10").
		Set("PTR", "192.0.2.15", "gone.example.com")
	c := New(z)
	cases := []struct {
		ip   string
		want Result
		name string
	}{
		{"192.0.2.10", Pass, "mail.example.com"},
		{"::ffff:192.0.2.10", Pass, "mail.example.com"},
		{"192.0.2.11", Mismatch, "other.example.com"},
		{"192.0.2.12", None, ""},
		{"192.0.2.13", TempError, "slow.example.com"},
		{"192.0.2.14", TempError, ""},
		{"2001:db8::10", Pass, "v6.example.com"},
		{"192.0.2.15", Mismatch, "gone.example.com"},
	}
	for _, tc := range cases {
		got := c.Check(context.Background(), netip.MustParseAddr(tc.ip))
		if got.Result != tc.want || got.Name != tc.name {
			t.Errorf("%s: got %s %q, want %s %q", tc.ip, got.Result, got.Name, tc.want, tc.name)
		}
	}
}

func TestPassOnAnyName(t *testing.T) {
	z := dnsq.NewZone().
		Set("PTR", "192.0.2.10", "a.example.com", "b.example.com").
		Set("A", "a.example.com", "198.51.100.1").
		Set("A", "b.example.com", "198.51.100.2", "192.0.2.10")
	got := New(z).Check(context.Background(), client4)
	if got.Result != Pass || got.Name != "b.example.com" || got.NamesChecked != 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestAtMostThreeNames(t *testing.T) {
	z := dnsq.NewZone()
	var names []string
	for i := range 10 {
		n := fmt.Sprintf("n%d.example.com", i)
		names = append(names, n)
		z.Set("A", n, "192.0.2.10") // a pass, but only if a name past the third were looked up
	}
	z.Set("PTR", "192.0.2.10", names...)
	z.Set("A", "n0.example.com", "198.51.100.1").Set("A", "n1.example.com", "198.51.100.1").Set("A", "n2.example.com", "198.51.100.1")
	got := New(z).Check(context.Background(), client4)
	if got.Result != Mismatch || got.NamesChecked != 3 {
		t.Fatalf("got %+v", got)
	}
	if n := z.Lookups(); n != 4 {
		t.Fatalf("%d lookups, want 1 PTR and 3 forward", n)
	}
}

func TestLongNameIsCut(t *testing.T) {
	long := ""
	for len(long) < 300 {
		long += "abcdefghij."
	}
	long += "example.com"
	z := dnsq.NewZone().Set("PTR", "192.0.2.10", long)
	got := New(z).Check(context.Background(), client4)
	if len(got.Name) != MaxName {
		t.Fatalf("name of %d bytes", len(got.Name))
	}
}

func TestCache(t *testing.T) {
	z := dnsq.NewZone().
		Set("PTR", "192.0.2.10", "mail.example.com").
		Set("A", "mail.example.com", "192.0.2.10").
		Fail("PTR", "192.0.2.14")
	c := New(z)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	c.Check(context.Background(), client4)
	n := z.Lookups()
	got := c.Check(context.Background(), client4)
	if z.Lookups() != n || !got.Cached || got.Result != Pass {
		t.Fatalf("second check made %d lookups: %+v", z.Lookups()-n, got)
	}
	now = now.Add(PassTTL)
	if got := c.Check(context.Background(), client4); got.Cached || z.Lookups() == n {
		t.Fatalf("an hour later the cache still answered: %+v", got)
	}

	none := netip.MustParseAddr("192.0.2.12")
	c.Check(context.Background(), none)
	n = z.Lookups()
	now = now.Add(NoneTTL - time.Second)
	if c.Check(context.Background(), none); z.Lookups() != n {
		t.Fatal("none was not cached")
	}
	now = now.Add(time.Second)
	if c.Check(context.Background(), none); z.Lookups() == n {
		t.Fatal("none was cached past 15 minutes")
	}

	temp := netip.MustParseAddr("192.0.2.14")
	c.Check(context.Background(), temp)
	n = z.Lookups()
	if c.Check(context.Background(), temp); z.Lookups() == n {
		t.Fatal("temperror was cached")
	}
}

func TestCacheDropsTheOldest(t *testing.T) {
	c := New(dnsq.NewZone())
	c.max = 3
	for i := range 5 {
		c.Check(context.Background(), netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}))
	}
	if c.Len() != 3 {
		t.Fatalf("%d entries", c.Len())
	}
	if _, ok := c.cached(netip.AddrFrom4([4]byte{192, 0, 2, 1})); ok {
		t.Fatal("an old entry is still there")
	}
	if _, ok := c.cached(netip.AddrFrom4([4]byte{192, 0, 2, 4})); !ok {
		t.Fatal("the newest entry is gone")
	}
}

// hanging is a resolver that answers nothing until its context ends or it is released.
type hanging struct {
	release chan struct{}
	mu      sync.Mutex
	now     int
	peak    int
}

func newHanging() *hanging { return &hanging{release: make(chan struct{})} }

func (h *hanging) wait(ctx context.Context) error {
	h.mu.Lock()
	h.now++
	h.peak = max(h.peak, h.now)
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.now--; h.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: %v", dnsq.ErrTemporary, ctx.Err())
	case <-h.release:
		return fmt.Errorf("%w: released", dnsq.ErrTemporary)
	case <-time.After(10 * time.Second):
		return fmt.Errorf("%w: hung 10 s", dnsq.ErrTemporary)
	}
}

func (h *hanging) TXT(ctx context.Context, _ string) ([]string, error) { return nil, h.wait(ctx) }
func (h *hanging) IP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	return nil, h.wait(ctx)
}
func (h *hanging) MX(ctx context.Context, _ string) ([]string, error) { return nil, h.wait(ctx) }
func (h *hanging) PTR(ctx context.Context, _ netip.Addr) ([]string, error) {
	return nil, h.wait(ctx)
}

func TestHangingDNSIsTempErrorWithinTheBudget(t *testing.T) {
	h := newHanging()
	defer close(h.release)
	start := time.Now()
	got := New(h).Check(context.Background(), client6)
	if took := time.Since(start); got.Result != TempError || took > Budget {
		t.Fatalf("got %s after %v", got.Result, took)
	}
}

// forwardHangs answers the PTR, then hangs on the forward lookups.
type forwardHangs struct{ *hanging }

func (f forwardHangs) PTR(context.Context, netip.Addr) ([]string, error) {
	return []string{"a.example.com", "b.example.com"}, nil
}

func TestHangingForwardLookupIsTempError(t *testing.T) {
	h := newHanging()
	defer close(h.release)
	start := time.Now()
	got := New(forwardHangs{h}).Check(context.Background(), client4)
	took := time.Since(start)
	if got.Result != TempError || got.Name != "a.example.com" || took > Budget || took < ForwardBudget {
		t.Fatalf("got %+v after %v", got, took)
	}
}

func TestInFlightCap(t *testing.T) {
	h := newHanging()
	lim := dnsq.Limit(h, 200)
	c := New(lim)
	var wg sync.WaitGroup
	results := make([]Result, 1000)
	for i := range 1000 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ip := netip.AddrFrom4([4]byte{10, 0, byte(i >> 8), byte(i)})
			results[i] = c.Check(context.Background(), ip).Result
		}()
	}
	// wait until the cap is reached, then let the hung lookups go
	deadline := time.Now().Add(Budget)
	for lim.Skipped() < 800 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	close(h.release)
	wg.Wait()
	if h.peak > 200 || lim.Peak() > 200 {
		t.Fatalf("%d lookups in flight at once", h.peak)
	}
	if lim.Skipped() < 800 {
		t.Fatalf("%d skipped", lim.Skipped())
	}
	for i, r := range results {
		if r != TempError {
			t.Fatalf("check %d: %s", i, r)
		}
	}
}

func TestPending(t *testing.T) {
	z := dnsq.NewZone().Set("PTR", "192.0.2.10", "mail.example.com").Set("A", "mail.example.com", "192.0.2.10")
	p := New(z).Start(context.Background(), client4, nil)
	if got := p.Wait(context.Background()); got.Result != Pass {
		t.Fatalf("got %+v", got)
	}
	if got, ok := p.Ready(); !ok || got.Result != Pass {
		t.Fatalf("ready: %+v %v", got, ok)
	}

	h := newHanging()
	defer close(h.release)
	p = New(h).Start(context.Background(), client4, nil)
	if _, ok := p.Ready(); ok {
		t.Fatal("a hanging check is ready")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got := p.Wait(ctx); got.Result != TempError {
		t.Fatalf("got %+v", got)
	}

	var none *Pending
	if got := none.Wait(context.Background()); got.Result != "" {
		t.Fatalf("nil pending: %+v", got)
	}
}
