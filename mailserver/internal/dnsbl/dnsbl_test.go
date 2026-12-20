// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package dnsbl

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

func TestParse(t *testing.T) {
	lists, err := Parse(" bl.example.org=reject, Score.Example.NET.=score:3.0 ,log.example.com=log,half.example.com=score:0.5,whole.example.com=score:2")
	if err != nil {
		t.Fatal(err)
	}
	want := []List{
		{"bl.example.org", Reject, 0}, {"score.example.net", Scored, 30}, {"log.example.com", Log, 0},
		{"half.example.com", Scored, 5}, {"whole.example.com", Scored, 20},
	}
	if fmt.Sprint(lists) != fmt.Sprint(want) {
		t.Fatalf("%v", lists)
	}
	if lists, err := Parse("  "); err != nil || lists != nil {
		t.Fatalf("empty: %v %v", lists, err)
	}
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = fmt.Sprintf("l%d.example.org=log", i)
	}
	for _, bad := range []string{
		strings.Join(nine, ","),
		"bl.example.org",
		"bl.example.org=block",
		"example=log",
		"bad_zone.example.org=log",
		"-bad.example.org=log",
		"bl.example.org=score:",
		"bl.example.org=score:0",
		"bl.example.org=score:20.1",
		"bl.example.org=score:1.25",
		"bl.example.org=score:-1",
		"bl.example.org=score:1e3",
		"bl.example.org=log,BL.example.org=reject",
		"bl.example.org=log,",
		"=reject",
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func FuzzParseDNSBL(f *testing.F) {
	f.Add("bl.example.org=reject,score.example.net=score:3.0")
	f.Add("a.b=log")
	f.Add("x=score:99.9")
	f.Add(",,,=")
	f.Fuzz(func(t *testing.T, setting string) {
		lists, err := Parse(setting)
		if err != nil {
			return
		}
		if len(lists) > MaxLists {
			t.Fatalf("%d lists", len(lists))
		}
		for _, l := range lists {
			if !domainName(l.Zone) || l.Action != Log && l.Action != Scored && l.Action != Reject ||
				l.Action == Scored && (l.Score < 1 || l.Score > MaxScore) || l.Action != Scored && l.Score != 0 {
				t.Fatalf("%+v", l)
			}
			if n := QueryName(netip.MustParseAddr("2001:db8::1"), l.Zone); len(n) > 253 {
				t.Fatalf("a query name of %d", len(n))
			}
		}
	})
}

func FuzzReadAnswer(f *testing.F) {
	f.Add([]byte{127, 0, 0, 2})
	f.Add([]byte{127, 255, 255, 254, 127, 0, 0, 4})
	f.Add([]byte{10, 0, 0, 1})
	f.Fuzz(func(t *testing.T, raw []byte) {
		var ips []netip.Addr
		for i := 0; i+4 <= len(raw) && len(ips) < 20; i += 4 {
			ips = append(ips, netip.AddrFrom4([4]byte(raw[i:i+4])))
		}
		a := ReadAnswer(ips, nil)
		if a.Listed && a.Error != "" || a.Alarm && a.Error == "" || len(a.Codes) > MaxCodes {
			t.Fatalf("%+v", a)
		}
		for _, ip := range ips {
			if a.Listed && (ip.As4()[0] != 127 || errorCodes[ip] != "") {
				t.Fatalf("listed with %s", ip)
			}
		}
	})
}

func TestQueryName(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.99":                       "99.2.0.192.bl.example.org",
		"::ffff:192.0.2.99":                "99.2.0.192.bl.example.org",
		"2001:db8:1:2::abcd":               "2.0.0.0.1.0.0.0.8.b.d.0.1.0.0.2.bl.example.org",
		"2001:db8:1:2:ffff:ffff:ffff:ffff": "2.0.0.0.1.0.0.0.8.b.d.0.1.0.0.2.bl.example.org",
	} {
		if got := QueryName(netip.MustParseAddr(in), "bl.example.org"); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func ips(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, v := range s {
		out = append(out, netip.MustParseAddr(v))
	}
	return out
}

func TestReadAnswer(t *testing.T) {
	cases := []struct {
		name   string
		ips    []netip.Addr
		err    error
		listed bool
		alarm  bool
		errs   bool
	}{
		{"listed", ips("127.0.0.2"), nil, true, false, false},
		{"listed twice", ips("127.0.0.2", "127.0.0.4"), nil, true, false, false},
		{"not listed", nil, dnsq.ErrNotFound, false, false, false},
		{"public resolver", ips("127.255.255.254"), nil, false, true, true},
		{"too many", ips("127.255.255.255"), nil, false, true, true},
		{"typing error", ips("127.255.255.252"), nil, false, true, true},
		{"outside", ips("10.0.0.1"), nil, false, false, true},
		{"mixed", ips("127.0.0.2", "10.0.0.1"), nil, false, false, true},
		{"timeout", nil, dnsq.ErrTemporary, false, false, true},
	}
	for _, tc := range cases {
		a := ReadAnswer(tc.ips, tc.err)
		if a.Listed != tc.listed || a.Alarm != tc.alarm || (a.Error != "") != tc.errs {
			t.Errorf("%s: %+v", tc.name, a)
		}
	}
	if a := ReadAnswer(ips("127.0.0.2", "127.0.0.4"), nil); strings.Join(a.Codes, " ") != "127.0.0.2 127.0.0.4" {
		t.Fatalf("%v", a.Codes)
	}
}

func testLists() []List {
	return []List{{"rej.example.org", Reject, 0}, {"sc.example.net", Scored, 30}, {"log.example.com", Log, 0}}
}

func TestCheckAndDecide(t *testing.T) {
	z := dnsq.NewZone().
		Set("A", "10.2.0.192.rej.example.org", "127.0.0.2").
		Set("A", "10.2.0.192.sc.example.net", "127.0.0.3").
		Set("A", "11.2.0.192.sc.example.net", "127.0.0.3").
		Set("A", "11.2.0.192.log.example.com", "127.0.0.2").
		Set("A", "12.2.0.192.rej.example.org", "127.255.255.254").
		Fail("A", "12.2.0.192.sc.example.net")
	c := New(testLists(), z)
	ctx := context.Background()

	answers := c.Check(ctx, netip.MustParseAddr("192.0.2.10"))
	v := c.Decide(answers)
	if v.Reject != "rej.example.org" || v.Action != Reject || len(v.Hits) != 1 || v.Hits[0] != (spam.Hit{Rule: "dnsbl_sc_example_net", Score: 30}) {
		t.Fatalf("%+v", v)
	}
	if answers[0].Zone != "rej.example.org" || !answers[0].Listed || answers[2].Listed {
		t.Fatalf("%+v", answers)
	}

	if v := c.Decide(c.Check(ctx, netip.MustParseAddr("192.0.2.11"))); v.Reject != "" || v.Action != Scored || len(v.Hits) != 1 {
		t.Fatalf("%+v", v)
	}

	answers = c.Check(ctx, netip.MustParseAddr("192.0.2.12"))
	if v := c.Decide(answers); v.Reject != "" || v.Action != "none" || len(v.Hits) != 0 {
		t.Fatalf("an error decided: %+v", v)
	}
	if !answers[0].Alarm || answers[1].Error == "" {
		t.Fatalf("%+v", answers)
	}
	st := c.Status()
	if st[0].Alarm == "" || st[0].AlarmAt == nil || st[1].Alarm != "" || st[1].Score != "3.0" {
		t.Fatalf("%+v", st)
	}

	if v := c.Decide(c.Check(ctx, netip.MustParseAddr("192.0.2.13"))); v.Action != "none" {
		t.Fatalf("%+v", v)
	}
}

func TestCacheAndCounts(t *testing.T) {
	z := dnsq.NewZone().Set("A", "10.2.0.192.rej.example.org", "127.0.0.2").Fail("A", "10.2.0.192.log.example.com")
	c := New(testLists(), z)
	now := time.Date(2026, 12, 20, 23, 50, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	ip := netip.MustParseAddr("192.0.2.10")
	c.Check(context.Background(), ip)
	if n := z.Lookups(); n != 3 {
		t.Fatalf("%d lookups", n)
	}
	answers := c.Check(context.Background(), ip)
	if n := z.Lookups(); n != 4 {
		t.Fatalf("%d lookups: only the error is asked again", n)
	}
	if !answers[0].Cached || !answers[1].Cached || answers[2].Cached {
		t.Fatalf("%+v", answers)
	}
	if st := c.Status(); st[0].QueriesToday != 1 || st[2].QueriesToday != 2 {
		t.Fatalf("%+v", st)
	}
	now = now.Add(CacheTTL)
	c.Check(context.Background(), ip)
	if n := z.Lookups(); n != 7 {
		t.Fatalf("%d lookups after 15 minutes", n)
	}
	// a new UTC day starts the counts again
	if st := c.Status(); st[0].QueriesToday != 1 || st[2].QueriesToday != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestCacheDropsTheOldest(t *testing.T) {
	c := New([]List{{"bl.example.org", Log, 0}}, dnsq.NewZone())
	c.max = 2
	for i := range 4 {
		c.Check(context.Background(), netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}))
	}
	if c.Len() != 2 {
		t.Fatalf("%d", c.Len())
	}
}

func TestIPv6IsAskedPerNetwork(t *testing.T) {
	z := dnsq.NewZone().Set("A", "2.0.0.0.1.0.0.0.8.b.d.0.1.0.0.2.bl.example.org", "127.0.0.2")
	c := New([]List{{"bl.example.org", Reject, 0}}, z)
	for _, ip := range []string{"2001:db8:1:2::1", "2001:db8:1:2::2"} {
		if v := c.Decide(c.Check(context.Background(), netip.MustParseAddr(ip))); v.Reject == "" {
			t.Fatalf("%s: %+v", ip, v)
		}
	}
	if z.Lookups() != 1 {
		t.Fatalf("%d lookups for one /64", z.Lookups())
	}
}

// hanging answers when its context ends.
type hanging struct{ dnsq.Zone }

func (*hanging) IP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	<-ctx.Done()
	return nil, fmt.Errorf("%w: %v", dnsq.ErrTemporary, ctx.Err())
}

func TestEachListHasItsBudget(t *testing.T) {
	c := New(testLists(), &hanging{})
	start := time.Now()
	answers := c.Check(context.Background(), netip.MustParseAddr("192.0.2.10"))
	if took := time.Since(start); took > ZoneBudget+500*time.Millisecond {
		t.Fatalf("took %v", took)
	}
	for _, a := range answers {
		if a.Error == "" || a.Listed {
			t.Fatalf("%+v", a)
		}
	}
	var p *Pending
	if p.Wait(context.Background()) != nil {
		t.Fatal("a nil Pending answered")
	}
}

func TestPending(t *testing.T) {
	z := dnsq.NewZone().Set("A", "10.2.0.192.rej.example.org", "127.0.0.2")
	c := New(testLists(), z)
	var got []Answer
	p := c.Start(context.Background(), netip.MustParseAddr("192.0.2.10"), func(a []Answer) { got = a })
	answers := p.Wait(context.Background())
	if len(answers) != 3 || !answers[0].Listed || len(got) != 3 {
		t.Fatalf("%+v %+v", answers, got)
	}
}
