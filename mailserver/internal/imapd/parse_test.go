package imapd

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

func readAll(t *testing.T, input string, max, maxNonSync int) ([]string, []error, int) {
	t.Helper()
	conts := 0
	r := &commandReader{br: bufio.NewReader(strings.NewReader(input)), max: max, maxNonSync: maxNonSync, cont: func() error { conts++; return nil }}
	var cmds []string
	var errs []error
	for i := 0; i < 20; i++ {
		c, err := r.read()
		if err != nil {
			errs = append(errs, err)
			if !errors.Is(err, errLiteralLarge) {
				break
			}
			continue
		}
		cmds = append(cmds, string(c))
	}
	return cmds, errs, conts
}

func TestCommandReader(t *testing.T) {
	cmds, errs, conts := readAll(t, "a1 NOOP\r\na2 LOGIN {3}\r\none {5+}\r\nsecret\r\n", 1024, 16)
	if len(cmds) != 2 || cmds[0] != "a1 NOOP" || cmds[1] != "a2 LOGIN {3}\r\none {5+}\r\nsecret" {
		t.Fatalf("commands %q", cmds)
	}
	if conts != 1 {
		t.Fatalf("continuation requests: %d, want 1 (only for the synchronising literal)", conts)
	}
	if len(errs) != 1 || !errors.Is(errs[0], io.EOF) {
		t.Fatalf("errors %v", errs)
	}

	for _, tc := range []struct {
		name, input string
		want        error
	}{
		{"line too long", "a1 " + strings.Repeat("x", 200) + "\r\n", errLineTooLong},
		{"bare LF", "a1 NOOP\n", errBareLF},
		{"CR inside", "a1 NO\rOP\r\n", errBareLF},
		{"NUL inside", "a1 NO\x00OP\r\n", errBareLF},
		{"sync literal over the command", "a1 LOGIN {500}\r\n", errLiteralLarge},
		{"non-sync literal over its limit", "a1 LOGIN {17+}\r\n", errNonSyncLarge},
		{"non-sync literal over the command", "a1 LOGIN {16+}\r\n" + strings.Repeat("x", 16) + strings.Repeat("y", 100) + "\r\n", errLineTooLong},
	} {
		_, errs, _ := readAll(t, tc.input, 100, 16)
		if len(errs) == 0 || !errors.Is(errs[0], tc.want) {
			t.Errorf("%s: errors %v, want %v", tc.name, errs, tc.want)
		}
	}
}

func TestParseCommand(t *testing.T) {
	c, err := parseCommand([]byte(`A001 login "one@example.com" {4}` + "\r\n" + `pa"s`))
	if err != nil || c.tag != "A001" || c.name != "LOGIN" {
		t.Fatalf("%+v %v", c, err)
	}
	u, err := c.args.astring()
	if err != nil || u != "one@example.com" || c.args.sp() != nil {
		t.Fatalf("user %q %v", u, err)
	}
	p, err := c.args.astring()
	if err != nil || p != `pa"s` || c.args.end() != nil {
		t.Fatalf("password %q %v", p, err)
	}

	for _, bad := range []string{"", " NOOP", "a1", "a1  NOOP", "a1 NOOP ", "+ NOOP", "a(1 NOOP", "a1 " + strings.Repeat("X", 40), strings.Repeat("t", 65) + " NOOP"} {
		if _, err := parseCommand([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if tagOf([]byte("x9 LOGIN {9999}")) != "x9" || tagOf([]byte("((")) != "*" {
		t.Error("tagOf")
	}
}

func TestStrings(t *testing.T) {
	for in, want := range map[string]string{`"a\"b\\c"`: `a"b\c`, `""`: "", "{0}\r\n": "", "{2}\r\nhi": "hi", "INBOX": "INBOX", "a]b": "a]b"} {
		p := &parser{b: []byte(in)}
		got, err := p.astring()
		if err != nil || got != want || !p.done() {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{`"open`, `"bad\q"`, "{5}\r\nhi", "{2}hi", "{x}\r\nhi", "{{2}\r\nhi", "(", `"a` + "\x00" + `"`, "{1}\r\n\x00"} {
		p := &parser{b: []byte(bad)}
		if _, err := p.astring(); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if quote(`a"b\c`) != `"a\"b\\c"` || quote("ä") != "{2}\r\nä" {
		t.Error("quote")
	}
}

func TestMatchList(t *testing.T) {
	cases := []struct {
		pattern, name string
		want          bool
	}{
		{"*", "INBOX", true},
		{"*", "Projects/2026", true},
		{"%", "Projects", true},
		{"%", "Projects/2026", false},
		{"Projects/%", "Projects/2026", true},
		{"Projects/%", "Projects/2026/Q1", false},
		{"Projects/*", "Projects/2026/Q1", true},
		{"inbox", "INBOX", true},
		{"Inbox/%", "INBOX/Sub", true},
		{"sent", "Sent", false},
		{"S%t", "Sent", true},
		{"", "INBOX", false},
		{"*%*%*%*%*%*%*%*%*%*%*%*%*%*%*%*%x", strings.Repeat("a", 1000), false},
	}
	for _, tc := range cases {
		if got := matchList(tc.pattern, tc.name); got != tc.want {
			t.Errorf("match(%q, %q) = %v", tc.pattern, tc.name, got)
		}
	}
}

func TestModifiedUTF7(t *testing.T) {
	for utf8Name, wire := range map[string]string{
		"Entwürfe":          "Entw&APw-rfe",
		"A&B":               "A&-B",
		"日本語":               "&ZeVnLIqe-",
		"~user/mail/台北/日本語": "~user/mail/&U,BTFw-/&ZeVnLIqe-",
		"😀":                 "&2D3eAA-",
		"plain":             "plain",
	} {
		if got := encodeMUTF7(utf8Name); got != wire {
			t.Errorf("encode %q = %q, want %q", utf8Name, got, wire)
		}
		if got, err := decodeMUTF7(wire); err != nil || got != utf8Name {
			t.Errorf("decode %q = %q %v, want %q", wire, got, err, utf8Name)
		}
	}
	for _, bad := range []string{
		"&",               // not closed
		"&AGE-",           // encodes "a", printable ASCII
		"&ZeVnLIqe",       // not closed
		"&ZeV!-",          // not in the alphabet
		"&2D0-",           // a lone high surrogate
		"&3gA-",           // a lone low surrogate
		"&APw-&APw-",      // two runs side by side
		"Entw\xc3\xbcrfe", // raw UTF-8
		"tab\there",
		"&APx-", // padding bits not zero
	} {
		if got, err := decodeMUTF7(bad); err == nil {
			t.Errorf("%q decoded to %q", bad, got)
		}
	}
}
