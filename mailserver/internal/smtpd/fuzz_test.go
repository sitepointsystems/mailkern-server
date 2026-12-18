package smtpd

import (
	"strings"
	"testing"
)

// The seeds are in testdata/fuzz/<target>/; a failing input the fuzzer finds is written there too and stays as
// a permanent seed.

// FuzzParseCommand: whatever the line, ParseCommand never panics, and what it accepts is within the limits:
// an upper-case verb of letters only, at most 10 long, and an argument of printable ASCII.
func FuzzParseCommand(f *testing.F) {
	f.Fuzz(func(t *testing.T, line string) {
		cmd, err := ParseCommand(line)
		if err != nil {
			return
		}
		if len(line)+2 > MaxCommandLine {
			t.Fatalf("a line of %d bytes was accepted", len(line))
		}
		if cmd.Verb == "" || len(cmd.Verb) > maxVerb || strings.ToUpper(cmd.Verb) != cmd.Verb {
			t.Fatalf("verb %q", cmd.Verb)
		}
		for i := 0; i < len(cmd.Verb); i++ {
			if cmd.Verb[i] < 'A' || cmd.Verb[i] > 'Z' {
				t.Fatalf("verb %q", cmd.Verb)
			}
		}
		for i := 0; i < len(cmd.Arg); i++ {
			if cmd.Arg[i] < 0x20 || cmd.Arg[i] > 0x7e {
				t.Fatalf("argument %q", cmd.Arg)
			}
		}
		if strings.HasSuffix(cmd.Arg, " ") {
			t.Fatalf("argument %q keeps a trailing space", cmd.Arg)
		}
	})
}

// FuzzParseAddress runs a MAIL or RCPT argument through ParsePathArg, ParsePath and ParseParams, as the
// session does. None panics; an accepted path is within the RFC 5321 lengths, has no control character, no
// quote and no space, has a lower-case domain, and parses again to itself from its String form; parameters
// have valid keywords and values.
func FuzzParseAddress(f *testing.F) {
	f.Fuzz(func(t *testing.T, arg string, mail bool) {
		keyword := "TO:"
		if mail {
			keyword = "FROM:"
		}
		inner, rest, err := ParsePathArg(arg, keyword)
		if err != nil {
			return
		}
		if len(inner)+2 > maxPath {
			t.Fatalf("a path of %d bytes was accepted", len(inner)+2)
		}
		if params, err := ParseParams(rest); err == nil {
			if len(params) > maxParams {
				t.Fatalf("%d parameters", len(params))
			}
			for k, v := range params {
				if !validParamKey(k) || strings.ToUpper(k) != k || v != "" && !validParamValue(v) {
					t.Fatalf("parameter %q=%q", k, v)
				}
			}
		}
		p, err := ParsePath(inner, mail)
		if err != nil {
			return
		}
		if p.Null {
			if !mail || inner != "" || p.Local != "" || p.Domain != "" {
				t.Fatalf("null path %+v from %q", p, inner)
			}
			return
		}
		addr := p.Address()
		if len(p.Local) == 0 || len(p.Local) > maxLocalPart || len(addr)+2 > maxPath {
			t.Fatalf("lengths of %+v", p)
		}
		if strings.ContainsAny(addr, "\"<> \t\r\n\x00") {
			t.Fatalf("address %q", addr)
		}
		for i := 0; i < len(addr); i++ {
			if addr[i] < 0x21 || addr[i] > 0x7e {
				t.Fatalf("address %q", addr)
			}
		}
		if p.Domain != strings.ToLower(p.Domain) {
			t.Fatalf("domain %q", p.Domain)
		}
		if p.Postmaster != (p.Domain == "") {
			t.Fatalf("%+v", p)
		}
		again, err := ParsePath(strings.Trim(p.String(), "<>"), false)
		p.SourceRoute = false
		if err != nil || again != p {
			t.Fatalf("%q parsed to %+v, whose form %s parses to %+v, %v", inner, p, p.String(), again, err)
		}
	})
}
