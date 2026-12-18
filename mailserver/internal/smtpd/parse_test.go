package smtpd

import (
	"errors"
	"strings"
	"testing"
)

func TestParseCommand(t *testing.T) {
	good := []struct {
		line, verb, arg string
	}{
		{"EHLO client.example.org", "EHLO", "client.example.org"},
		{"ehlo client.example.org", "EHLO", "client.example.org"},
		{"MAIL FROM:<a@example.org> SIZE=10", "MAIL", "FROM:<a@example.org> SIZE=10"},
		{"DATA", "DATA", ""},
		{"DATA   ", "DATA", ""},
		{"NOOP anything at all", "NOOP", "anything at all"},
		{strings.Repeat("x", 10), "XXXXXXXXXX", ""},
		{"MAIL " + strings.Repeat("a", MaxCommandLine-2-5), "MAIL", strings.Repeat("a", MaxCommandLine-2-5)},
	}
	for _, c := range good {
		got, err := ParseCommand(c.line)
		if err != nil || got.Verb != c.verb || got.Arg != c.arg {
			t.Fatalf("%q: %+v, %v", c.line, got, err)
		}
	}
	bad := []struct {
		line string
		want error
	}{
		{"", ErrSyntax},
		{" EHLO x", ErrSyntax},
		{"EHL0 x", ErrSyntax},
		{"MAIL:FROM", ErrSyntax},
		{strings.Repeat("x", 11), ErrSyntax},
		{"EHLO\tx", ErrBadCharacter},
		{"EHLO x\x00", ErrBadCharacter},
		{"EHLO x\r", ErrBadCharacter},
		{"EHLO x\ny", ErrBadCharacter},
		{"EHLO caf\xc3\xa9.example", ErrBadCharacter},
		{"EHLO x\x7f", ErrBadCharacter},
		{"MAIL " + strings.Repeat("a", MaxCommandLine-2-5+1), ErrLineTooLong},
	}
	for _, c := range bad {
		if _, err := ParseCommand(c.line); !errors.Is(err, c.want) {
			t.Fatalf("%q: %v, want %v", truncate(c.line), err, c.want)
		}
	}
}

func TestParsePathArg(t *testing.T) {
	good := []struct {
		arg, inner, params string
	}{
		{"FROM:<a@example.org>", "a@example.org", ""},
		{"from:<a@example.org>", "a@example.org", ""},
		{"FROM: <a@example.org>", "a@example.org", ""},
		{"FROM:<> SIZE=1 BODY=8BITMIME", "", "SIZE=1 BODY=8BITMIME"},
		{"FROM:<@a.example,@b.example:a@example.org>", "@a.example,@b.example:a@example.org", ""},
	}
	for _, c := range good {
		inner, params, err := ParsePathArg(c.arg, "FROM:")
		if err != nil || inner != c.inner || params != c.params {
			t.Fatalf("%q: %q %q %v", c.arg, inner, params, err)
		}
	}
	bad := []struct {
		arg  string
		want error
	}{
		{"FROM:a@example.org", ErrMissingAngleOpen},
		{"FROM a@example.org", ErrSyntax},
		{"TO:<a@example.org>", ErrSyntax},
		{"FROM:<a@example.org", ErrSyntax},
		{"FROM:<a@example.org>SIZE=1", ErrSyntax},
		{"FROM:<a <b>@example.org>", ErrSyntax},
		{"FROM:<a@exa mple.org>", ErrSyntax},
		{`FROM:<"a>b"@example.org>`, ErrQuotedLocalPart},
		{`FROM:<"a b"@example.org>`, ErrQuotedLocalPart},
		{"FROM:<" + strings.Repeat("a", 64) + "@" + strings.Repeat("b", 200) + ".example>", ErrAddressTooLong},
	}
	for _, c := range bad {
		if _, _, err := ParsePathArg(c.arg, "FROM:"); !errors.Is(err, c.want) {
			t.Fatalf("%q: %v, want %v", truncate(c.arg), err, c.want)
		}
	}
}

func TestParsePath(t *testing.T) {
	good := []struct {
		inner     string
		allowNull bool
		want      Path
	}{
		{"", true, Path{Null: true}},
		{"a@example.org", false, Path{Local: "a", Domain: "example.org"}},
		{"First.Last+tag@Mail.Example.ORG", false, Path{Local: "First.Last+tag", Domain: "mail.example.org"}},
		{"Postmaster", false, Path{Local: "Postmaster", Postmaster: true}},
		{"a@[192.0.2.1]", false, Path{Local: "a", Domain: "[192.0.2.1]", Literal: true}},
		{"a@[IPv6:2001:db8::1]", false, Path{Local: "a", Domain: "[ipv6:2001:db8::1]", Literal: true}},
		{"@relay.example:a@example.org", false, Path{Local: "a", Domain: "example.org", SourceRoute: true}},
		{"@r1.example,@r2.example:a@example.org", false, Path{Local: "a", Domain: "example.org", SourceRoute: true}},
		{"a%b.example@example.org", false, Path{Local: "a%b.example", Domain: "example.org", Percent: true}},
		{"b.example!a@example.org", false, Path{Local: "b.example!a", Domain: "example.org", Bang: true}},
		{"localhost-user@localhost", false, Path{Local: "localhost-user", Domain: "localhost"}},
		{strings.Repeat("a", 64) + "@example.org", false, Path{Local: strings.Repeat("a", 64), Domain: "example.org"}},
	}
	for _, c := range good {
		got, err := ParsePath(c.inner, c.allowNull)
		if err != nil || got != c.want {
			t.Fatalf("%q: %+v, %v; want %+v", c.inner, got, err, c.want)
		}
	}
	bad := []struct {
		inner string
		want  error
	}{
		{"", ErrNullPathRefused},
		{"a", ErrSyntax},
		{"@example.org", ErrSyntax},
		{"a@", ErrSyntax},
		{"a@@example.org", ErrSyntax},
		{"a@b@example.org", ErrSyntax},
		{".a@example.org", ErrSyntax},
		{"a.@example.org", ErrSyntax},
		{"a..b@example.org", ErrSyntax},
		{"a(b)@example.org", ErrSyntax},
		{"a,b@example.org", ErrSyntax},
		{"a@example.org.", ErrSyntax},
		{"a@-example.org", ErrSyntax},
		{"a@example-.org", ErrSyntax},
		{"a@exa_mple.org", ErrSyntax},
		{"a@" + strings.Repeat("b", 64) + ".example", ErrSyntax},
		{strings.Repeat("a", 65) + "@example.org", ErrSyntax},
		{"a@[192.0.2]", ErrSyntax},
		{"a@[2001:db8::1]", ErrSyntax},
		{"a@[IPv6:192.0.2.1]", ErrSyntax},
		{"a@[tag:anything]", ErrSyntax},
		{"a@[IPv6:fe80::1%eth0]", ErrSyntax},
		{"@relay.example", ErrSyntax},
		{"@relay.example:", ErrSyntax},
		{"@:a@example.org", ErrSyntax},
		{"@relay_x:a@example.org", ErrSyntax},
		{"@relay.example:Postmaster", ErrSyntax},
		{`"a"@example.org`, ErrQuotedLocalPart},
		{`@relay.example:"a"@example.org`, ErrQuotedLocalPart},
		{`a"b@example.org`, ErrSyntax},
		{"a b@example.org", ErrSyntax},
		{"a\x01@example.org", ErrSyntax},
		{"caf\xc3\xa9@example.org", ErrNonASCIIAddress},
		{strings.Repeat("a", 64) + "@" + strings.Repeat("b", 190) + ".example", ErrAddressTooLong},
	}
	for _, c := range bad {
		if _, err := ParsePath(c.inner, false); !errors.Is(err, c.want) {
			t.Fatalf("%q: %v, want %v", truncate(c.inner), err, c.want)
		}
	}
}

func TestPathStringAndAddress(t *testing.T) {
	for _, c := range []struct {
		p            Path
		str, address string
	}{
		{Path{Null: true}, "<>", ""},
		{Path{Local: "postmaster", Postmaster: true}, "<postmaster>", "postmaster"},
		{Path{Local: "a", Domain: "example.org", SourceRoute: true}, "<a@example.org>", "a@example.org"},
	} {
		if c.p.String() != c.str || c.p.Address() != c.address {
			t.Fatalf("%+v: %q %q", c.p, c.p.String(), c.p.Address())
		}
	}
}

func TestParseParams(t *testing.T) {
	got, err := ParseParams("size=10  BODY=8BITMIME X-Flag")
	if err != nil || len(got) != 3 || got["SIZE"] != "10" || got["BODY"] != "8BITMIME" || got["X-FLAG"] != "" {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := ParseParams(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, c := range []struct {
		s    string
		want error
	}{
		{"=1", ErrBadParameter},
		{"-A=1", ErrBadParameter},
		{"A_B=1", ErrBadParameter},
		{"SIZE=", ErrBadParameter},
		{"SIZE=1=2", ErrBadParameter},
		{"SIZE=1 size=2", ErrDuplicateParam},
		{strings.Repeat("A ", 1) + "B C D E F G H I J K", ErrTooManyParams},
		{strings.Repeat("K", 21) + "=1", ErrBadParameter},
	} {
		if _, err := ParseParams(c.s); !errors.Is(err, c.want) {
			t.Fatalf("%q: %v, want %v", c.s, err, c.want)
		}
	}
}
