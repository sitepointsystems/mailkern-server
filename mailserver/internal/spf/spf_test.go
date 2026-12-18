package spf

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

var ctx = context.Background()

func check(t *testing.T, z *dnsq.Zone, ip, from string) Outcome {
	t.Helper()
	return Checker{DNS: z}.Check(ctx, netip.MustParseAddr(ip), "mail.sender.example", from)
}

func want(t *testing.T, o Outcome, r Result, mech string) {
	t.Helper()
	if o.Result != r || mech != "" && !strings.Contains(o.Mechanism, mech) {
		t.Fatalf("got %s (%q), want %s (%q); %+v", o.Result, o.Mechanism, r, mech, o)
	}
}

func TestMechanismsAndQualifiers(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "sender.example", "v=spf1 ip4:192.0.2.0/24 ip6:2001:db8::/32 a:web.sender.example mx/28 ~all", "other text").
		Set("A", "web.sender.example", "198.51.100.7").
		Set("MX", "sender.example", "mx1.sender.example", "mx2.sender.example").
		Set("A", "mx1.sender.example", "203.0.113.1").
		Set("A", "mx2.sender.example", "203.0.113.33")
	cases := []struct {
		ip   string
		r    Result
		mech string
	}{
		{"192.0.2.200", Pass, "ip4:192.0.2.0/24"},
		{"::ffff:192.0.2.9", Pass, "ip4:"}, // an IPv4-mapped client is an IPv4 client
		{"2001:db8:1::5", Pass, "ip6:2001:db8::/32"},
		{"198.51.100.7", Pass, "a:web.sender.example"},
		{"203.0.113.40", Pass, "mx/28"}, // mx2's /28
		{"203.0.113.100", SoftFail, "~all"},
		{"2001:db9::1", SoftFail, "~all"},
	}
	for _, c := range cases {
		o := check(t, z, c.ip, "someone@sender.example")
		want(t, o, c.r, c.mech)
		if o.Identity != "mailfrom" || o.Domain != "sender.example" || o.Sender != "someone@sender.example" {
			t.Fatalf("%+v", o)
		}
	}
	for q, r := range map[string]Result{"-": Fail, "?": Neutral, "+": Pass, "": Pass} {
		z := dnsq.NewZone().Set("TXT", "q.example", "v=spf1 "+q+"all")
		want(t, check(t, z, "192.0.2.1", "a@q.example"), r, "all")
	}
}

func TestRecordSelection(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "none.example", "not spf", "v=spf10 -all").
		Set("TXT", "two.example", "v=spf1 -all", "V=SPF1 +all").
		Set("TXT", "empty.example", "v=spf1").
		Set("TXT", "spaces.example", "v=spf1   ip4:192.0.2.1    -all").
		Fail("TXT", "broken.example")
	want(t, check(t, z, "192.0.2.1", "a@none.example"), None, "no SPF record")
	want(t, check(t, z, "192.0.2.1", "a@nowhere.example"), None, "")
	want(t, check(t, z, "192.0.2.1", "a@two.example"), PermError, "more than one")
	want(t, check(t, z, "192.0.2.1", "a@empty.example"), Neutral, "default")
	want(t, check(t, z, "192.0.2.1", "a@spaces.example"), Pass, "ip4:192.0.2.1")
	want(t, check(t, z, "192.0.2.1", "a@broken.example"), TempError, "TXT lookup")
}

func TestTheNullSenderUsesHelo(t *testing.T) {
	z := dnsq.NewZone().Set("TXT", "mail.sender.example", "v=spf1 ip4:192.0.2.1 -all")
	o := check(t, z, "192.0.2.1", "")
	want(t, o, Pass, "")
	if o.Identity != "helo" || o.Sender != "postmaster@mail.sender.example" || o.Domain != "mail.sender.example" {
		t.Fatalf("%+v", o)
	}
	// an address literal or an empty HELO is no domain
	for _, helo := range []string{"[192.0.2.1]", "", "localhost", "192.0.2.1"} {
		o := Checker{DNS: z}.Check(ctx, netip.MustParseAddr("192.0.2.1"), helo, "")
		want(t, o, None, "not a domain")
	}
}

func TestIncludeAndRedirect(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "sender.example", "v=spf1 include:_spf.provider.example -all").
		Set("TXT", "_spf.provider.example", "v=spf1 ip4:192.0.2.0/24 ?all").
		Set("TXT", "redir.example", "v=spf1 redirect=sender.example").
		Set("TXT", "redir-nothing.example", "v=spf1 redirect=nothing.example").
		Set("TXT", "inc-nothing.example", "v=spf1 include:nothing.example -all").
		Set("TXT", "inc-broken.example", "v=spf1 include:broken.example -all").
		Set("TXT", "broken.example", "v=spf1 bogus -all").
		Set("TXT", "redir-after-all.example", "v=spf1 -all redirect=sender.example")
	want(t, check(t, z, "192.0.2.5", "a@sender.example"), Pass, "include:_spf.provider.example")
	want(t, check(t, z, "198.51.100.5", "a@sender.example"), Fail, "-all") // the include's ?all is no match
	want(t, check(t, z, "192.0.2.5", "a@redir.example"), Pass, "include:")
	want(t, check(t, z, "198.51.100.5", "a@redir.example"), Fail, "-all")
	want(t, check(t, z, "192.0.2.5", "a@redir-nothing.example"), PermError, "no SPF record")
	want(t, check(t, z, "192.0.2.5", "a@inc-nothing.example"), PermError, "no SPF record")
	want(t, check(t, z, "192.0.2.5", "a@inc-broken.example"), PermError, "unknown mechanism")
	want(t, check(t, z, "192.0.2.5", "a@redir-after-all.example"), Fail, "-all") // redirect only when nothing matched
}

func TestTheLookupLimits(t *testing.T) {
	z := dnsq.NewZone()
	// eleven includes in a chain: the eleventh lookup is one too many
	for i := 0; i < 12; i++ {
		z.Set("TXT", "l"+string(rune('a'+i))+".example", "v=spf1 include:l"+string(rune('a'+i+1))+".example -all")
	}
	o := check(t, z, "192.0.2.1", "a@la.example")
	want(t, o, PermError, "more than 10 DNS lookups")
	if o.Lookups != MaxLookups+1 {
		t.Fatalf("lookups %d", o.Lookups)
	}
	// ten is fine
	z2 := dnsq.NewZone().Set("TXT", "ten.example", "v=spf1 "+strings.Repeat("a:nothing.example ", 0)+strings.Repeat("ip4:192.0.2.9 ", 1)+
		"a:h1.example a:h2.example a:h3.example a:h4.example a:h5.example a:h6.example a:h7.example a:h8.example a:h9.example a:h10.example -all")
	for i := 1; i <= 10; i++ {
		z2.Set("A", "h"+itoa(i)+".example", "203.0.113.1")
	}
	want(t, check(t, z2, "192.0.2.1", "a@ten.example"), Fail, "-all")
	// a third void lookup
	z3 := dnsq.NewZone().Set("TXT", "void.example", "v=spf1 a:v1.example mx:v2.example exists:v3.example -all")
	o = check(t, z3, "192.0.2.1", "a@void.example")
	want(t, o, PermError, "more than 2 void")
	if o.VoidLookups != 3 {
		t.Fatalf("voids %d", o.VoidLookups)
	}
	// more than ten MX names
	z4 := dnsq.NewZone().Set("TXT", "mx.example", "v=spf1 mx -all").Set("MX", "mx.example", "m1.example", "m2.example", "m3.example",
		"m4.example", "m5.example", "m6.example", "m7.example", "m8.example", "m9.example", "m10.example", "m11.example")
	want(t, check(t, z4, "192.0.2.1", "a@mx.example"), PermError, "more than 10 MX names")
	// an include loop ends at the limit too
	z5 := dnsq.NewZone().Set("TXT", "loop.example", "v=spf1 include:loop.example -all")
	want(t, check(t, z5, "192.0.2.1", "a@loop.example"), PermError, "more than 10 DNS lookups")
}

func itoa(i int) string {
	return strings.TrimLeft(string([]byte{byte('0' + i/10), byte('0' + i%10)}), "0")
}

func TestDNSFailures(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "sender.example", "v=spf1 a:down.example -all").
		Fail("A", "down.example").
		Set("TXT", "mxdown.example", "v=spf1 mx -all").
		Set("MX", "mxdown.example", "m.mxdown.example").
		Fail("A", "m.mxdown.example").
		Set("TXT", "inc.example", "v=spf1 include:sender.example -all")
	want(t, check(t, z, "192.0.2.1", "a@sender.example"), TempError, "address lookup of down.example")
	want(t, check(t, z, "192.0.2.1", "a@mxdown.example"), TempError, "")
	want(t, check(t, z, "192.0.2.1", "a@inc.example"), TempError, "")
	// a cancelled check is temperror, not a void answer
	done, cancel := context.WithCancel(ctx)
	cancel()
	o := Checker{DNS: z}.Check(done, netip.MustParseAddr("192.0.2.1"), "h.example", "a@sender.example")
	want(t, o, TempError, "")
}

func TestPtrAndExists(t *testing.T) {
	z := dnsq.NewZone().
		Set("TXT", "sender.example", "v=spf1 ptr -all").
		Set("PTR", "192.0.2.10", "host.sender.example", "elsewhere.example").
		Set("A", "host.sender.example", "192.0.2.10").
		Set("PTR", "192.0.2.11", "liar.sender.example"). // its forward lookup does not confirm it
		Set("A", "liar.sender.example", "192.0.2.99").
		Set("TXT", "ex.example", "v=spf1 exists:%{ir}.%{v}._spf.%{d} -all").
		Set("A", "10.2.0.192.in-addr._spf.ex.example", "127.0.0.2")
	want(t, check(t, z, "192.0.2.10", "a@sender.example"), Pass, "ptr")
	want(t, check(t, z, "192.0.2.11", "a@sender.example"), Fail, "-all")
	want(t, check(t, z, "192.0.2.12", "a@sender.example"), Fail, "-all") // no PTR: a void lookup, no match
	want(t, check(t, z, "192.0.2.10", "a@ex.example"), Pass, "exists:")
	want(t, check(t, z, "192.0.2.11", "a@ex.example"), Fail, "-all")
}

func TestMacros(t *testing.T) {
	e := &eval{ip: netip.MustParseAddr("192.0.2.3"), sender: "strong-bad@email.example.com", local: "strong-bad", senderDomain: "email.example.com", helo: "mx.example.org"}
	// RFC 7208, section 7.4, with its example values
	for _, c := range [][2]string{
		{"%{s}", "strong-bad@email.example.com"},
		{"%{o}", "email.example.com"},
		{"%{d}", "email.example.com"},
		{"%{d4}", "email.example.com"},
		{"%{d3}", "email.example.com"},
		{"%{d2}", "example.com"},
		{"%{d1}", "com"},
		{"%{dr}", "com.example.email"},
		{"%{d2r}", "example.email"},
		{"%{l}", "strong-bad"},
		{"%{l-}", "strong.bad"},
		{"%{lr}", "strong-bad"},
		{"%{lr-}", "bad.strong"},
		{"%{l1r-}", "strong"},
		{"%{ir}.%{v}._spf.%{d2}", "3.2.0.192.in-addr._spf.example.com"},
		{"%{lr-}.lp._spf.%{d2}", "bad.strong.lp._spf.example.com"},
		{"%{d2}.trusted-domains.example", "example.com.trusted-domains.example"},
		{"%{h}%%%_%-", "mx.example.org% %20"},
		{"%{p}", "unknown"},
	} {
		got, err := e.expand(c[0], "email.example.com")
		if err != nil || got != c[1] {
			t.Fatalf("%s: %q %v, want %q", c[0], got, err, c[1])
		}
	}
	e.ip = netip.MustParseAddr("2001:db8::cb01")
	got, _ := e.expand("%{ir}.%{v}._spf.%{d2}", "email.example.com")
	if got != "1.0.b.c.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6._spf.example.com" {
		t.Fatal(got)
	}
	for _, bad := range []string{"%{c}", "%{t}", "%{r}", "%{x}", "%{d0}", "%{", "%", "%a", "%{}", "%{d1234}", "a b", "%{d!}"} {
		if _, err := e.expand(bad, "email.example.com"); err == nil {
			t.Fatalf("%q expanded", bad)
		}
	}
	if got, _ := e.expand("%{L}", "x.example"); got != "strong-bad" {
		t.Fatal(got) // upper case: URL-escaped, which leaves this one as it is
	}
	if got, _ := e.expand("%{S}", "x.example"); got != "strong-bad%40email.example.com" {
		t.Fatal(got)
	}
}

func TestSyntaxErrorsArePermError(t *testing.T) {
	for _, record := range []string{
		"v=spf1 ip4:192.0.2.1/33 -all",
		"v=spf1 ip4:192.0.2.01/024",
		"v=spf1 ip4:2001:db8::1",
		"v=spf1 ip6:192.0.2.1",
		"v=spf1 ip6:::ffff:192.0.2.1",
		"v=spf1 ip4",
		"v=spf1 include",
		"v=spf1 include:",
		"v=spf1 exists",
		"v=spf1 a:",
		"v=spf1 a/33",
		"v=spf1 a//129",
		"v=spf1 all:x",
		"v=spf1 frobnicate",
		"v=spf1 redirect=a.example redirect=b.example",
		"v=spf1 exp=a.example exp=b.example",
		"v=spf1 redirect=",
		"v=spf1 1x=y",
		"v=spf1 a:%{z}.example",
		"v=spf1 -ptr:",
	} {
		z := dnsq.NewZone().Set("TXT", "s.example", record)
		want(t, check(t, z, "192.0.2.1", "a@s.example"), PermError, "")
	}
	// unknown modifiers and exp= are ignored; a/mx with CIDR lengths parse
	z := dnsq.NewZone().Set("TXT", "s.example", "v=spf1 foo=bar exp=explain.%{d} a/24//64 mx:m.example/30 -all").
		Set("A", "s.example", "192.0.2.77")
	want(t, check(t, z, "192.0.2.1", "a@s.example"), Pass, "a/24//64")
}

func TestAMechanismOnTheOtherFamilyDoesNotMatch(t *testing.T) {
	z := dnsq.NewZone().Set("TXT", "s.example", "v=spf1 a -all").Set("A", "s.example", "192.0.2.1").Set("AAAA", "s.example", "2001:db8::1")
	want(t, check(t, z, "2001:db8::1", "a@s.example"), Pass, "a")
	want(t, check(t, z, "2001:db8::2", "a@s.example"), Fail, "")
}

func TestTheMechanismIsPrintableAndShort(t *testing.T) {
	long := "v=spf1 ip4:192.0.2.1/32" + strings.Repeat("", 0) + " include:" + strings.Repeat("x", 60) + ".example\x01 -all"
	z := dnsq.NewZone().Set("TXT", "s.example", long)
	o := check(t, z, "192.0.2.1", "a@s.example")
	for i := 0; i < len(o.Mechanism); i++ {
		if o.Mechanism[i] < ' ' || o.Mechanism[i] > '~' {
			t.Fatalf("%q", o.Mechanism)
		}
	}
	if len(o.Mechanism) > MaxMechanism {
		t.Fatal(len(o.Mechanism))
	}
}

// The parser and the evaluation take any record without a panic, and every outcome is one of the results with
// a short printable mechanism and no more than the limits allow.
func FuzzCheck(f *testing.F) {
	for _, s := range []string{
		"v=spf1 ip4:192.0.2.0/24 -all", "v=spf1 include:%{d} redirect=%{o}", "v=spf1 exists:%{ir}.%{l1r-}.%{d2}",
		"v=spf1 a/24//64 mx:%{d}/30 ptr:%{d} ?all", "v=spf1 %{", "v=spf1 ip6:::1/129", "v=spf1 redirect=x.example",
	} {
		f.Add(s, "a@s.example")
	}
	f.Fuzz(func(t *testing.T, record, sender string) {
		if len(record) > 4096 || len(sender) > 254 {
			return
		}
		z := dnsq.NewZone().Set("TXT", "s.example", record).Set("TXT", "x.example", record).
			Set("A", "s.example", "192.0.2.1").Set("MX", "s.example", "s.example").Set("PTR", "192.0.2.1", "s.example")
		o := Checker{DNS: z}.Check(ctx, netip.MustParseAddr("192.0.2.1"), "h.example", sender)
		ok := false
		for _, r := range Results {
			ok = ok || o.Result == r
		}
		if !ok || len(o.Mechanism) > MaxMechanism || o.Lookups > MaxLookups+1 || o.VoidLookups > MaxVoidLookups+1 {
			t.Fatalf("%+v", o)
		}
		for i := 0; i < len(o.Mechanism); i++ {
			if o.Mechanism[i] < ' ' || o.Mechanism[i] > '~' {
				t.Fatalf("%q", o.Mechanism)
			}
		}
		if z.Lookups() > 300 {
			t.Fatalf("%d lookups", z.Lookups())
		}
	})
}
