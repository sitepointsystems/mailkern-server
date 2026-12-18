package dnsq

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

var ctx = context.Background()

func TestZoneAnswersAndCounts(t *testing.T) {
	z := NewZone().
		Set("TXT", "Example.COM.", "v=spf1 -all", "other").
		Set("A", "example.com", "192.0.2.1", "not an address", "::ffff:192.0.2.2").
		Set("AAAA", "example.com", "2001:db8::1").
		Set("MX", "example.com", "MX1.example.com.", "mx2.example.com").
		Set("MX", "null.example", ".").
		Set("PTR", "192.0.2.1", "Host.Example.com.").
		Fail("TXT", "down.example")
	if txt, err := z.TXT(ctx, "example.com"); err != nil || len(txt) != 2 || txt[0] != "v=spf1 -all" {
		t.Fatal(txt, err)
	}
	if a, err := z.IP(ctx, "ip4", "EXAMPLE.com"); err != nil || len(a) != 2 || a[1] != netip.MustParseAddr("192.0.2.2") {
		t.Fatal(a, err) // the mapped address comes back as IPv4; the bad value is left out
	}
	if a, err := z.IP(ctx, "ip6", "example.com"); err != nil || len(a) != 1 {
		t.Fatal(a, err)
	}
	if _, err := z.IP(ctx, "ip9", "example.com"); err == nil {
		t.Fatal("a bad network")
	}
	if mx, err := z.MX(ctx, "example.com"); err != nil || strings.Join(mx, ",") != "mx1.example.com,mx2.example.com" {
		t.Fatal(mx, err)
	}
	if mx, err := z.MX(ctx, "null.example"); err != nil || len(mx) != 0 {
		t.Fatal(mx, err) // a null MX: an answer without hosts
	}
	if p, err := z.PTR(ctx, netip.MustParseAddr("::ffff:192.0.2.1")); err != nil || p[0] != "host.example.com" {
		t.Fatal(p, err)
	}
	if _, err := z.TXT(ctx, "nothing.example"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := z.TXT(ctx, "down.example"); !errors.Is(err, ErrTemporary) {
		t.Fatal(err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := z.TXT(done, "example.com"); !errors.Is(err, ErrTemporary) {
		t.Fatal(err)
	}
	if z.Lookups() != 8 { // a bad network and a cancelled lookup are not asked
		t.Fatal(z.Lookups())
	}
}

func TestTXTHasLimits(t *testing.T) {
	big := strings.Repeat("x", MaxTXT/2+1)
	if _, err := NewZone().Set("TXT", "big.example", big, big).TXT(ctx, "big.example"); !errors.Is(err, ErrTemporary) {
		t.Fatal(err)
	}
	many := make([]string, MaxAnswers+5)
	for i := range many {
		many[i] = "t"
	}
	if txt, err := NewZone().Set("TXT", "many.example", many...).TXT(ctx, "many.example"); err != nil || len(txt) != MaxAnswers {
		t.Fatal(len(txt), err)
	}
}

func TestErrorsAreClassified(t *testing.T) {
	if err := classify(&net.DNSError{Err: "no such host", Name: "x.example", IsNotFound: true}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := classify(&net.DNSError{Err: "server misbehaving", Name: "x.example", IsTemporary: true}); !errors.Is(err, ErrTemporary) {
		t.Fatal(err)
	}
	if err := classify(context.DeadlineExceeded); !errors.Is(err, ErrTemporary) {
		t.Fatal(err)
	}
	if Name(" Mail.Example.COM. ") != "mail.example.com" {
		t.Fatal(Name(" Mail.Example.COM. "))
	}
	if NewSystem(0).timeout != LookupTimeout {
		t.Fatal("the default timeout")
	}
}
