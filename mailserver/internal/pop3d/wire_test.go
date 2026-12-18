package pop3d

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestParseCommand(t *testing.T) {
	for line, want := range map[string]command{
		"QUIT":             {name: "QUIT"},
		"stat":             {name: "STAT"},
		"List 3":           {name: "LIST", arg: "3", spaced: true},
		"PASS a b  c":      {name: "PASS", arg: "a b  c", spaced: true},
		"PASS p\xc3\xa4ss": {name: "PASS", arg: "p\xc3\xa4ss", spaced: true},
		"TOP 1 10":         {name: "TOP", arg: "1 10", spaced: true},
	} {
		got, err := parseCommand([]byte(line))
		if err != nil || got != want {
			t.Errorf("%q: %+v %v", line, got, err)
		}
	}
	for _, line := range []string{"", "QU", "QUITS", "QU1T", "LIST ", " LIST", "USER a\tb", "USER a\x00", "NOOP\x7f", "ÄBC"} {
		if _, err := parseCommand([]byte(line)); err == nil {
			t.Errorf("%q accepted", line)
		}
	}
}

func TestMsgNumber(t *testing.T) {
	for s, want := range map[string]int{"1": 1, "007": 7, "4294967295": 4294967295} {
		if n, ok := msgNumber(s); !ok || n != want {
			t.Errorf("%q: %d %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "0", "00", "-1", "+1", "1.0", "12345678901", " 1", "1 "} {
		if _, ok := msgNumber(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestReadLine(t *testing.T) {
	br := bufio.NewReaderSize(strings.NewReader("CAPA\r\nSTAT\n"), 16)
	if l, err := readLine(br); err != nil || string(l) != "CAPA" {
		t.Fatalf("%q %v", l, err)
	}
	if _, err := readLine(br); err != errBareLF {
		t.Fatal(err)
	}
	// Longer than the reader's buffer but within the limit, then one byte past the limit.
	long := "PASS " + strings.Repeat("p", maxPassword)
	br = bufio.NewReaderSize(strings.NewReader(long+"\r\n"+long+"p\r\n"), 16)
	if l, err := readLine(br); err != nil || string(l) != long {
		t.Fatalf("%d %v", len(l), err)
	}
	if _, err := readLine(br); err != errLineTooLong {
		t.Fatal(err)
	}
}

func TestDotWriter(t *testing.T) {
	for in, want := range map[string]string{
		"":                  ".\r\n",
		"a\r\n":             "a\r\n.\r\n",
		"a":                 "a\r\n.\r\n",
		".\r\n":             "..\r\n.\r\n",
		"a\r\n.b\r\n..\r\n": "a\r\n..b\r\n...\r\n.\r\n",
		"a\n.\nb":           "a\r\n..\r\nb\r\n.\r\n",
		"a\rb\r\n":          "a\rb\r\n.\r\n",
		"a\r":               "a\r\r\n.\r\n",
		"x.\r\n":            "x.\r\n.\r\n",
	} {
		var b bytes.Buffer
		w := bufio.NewWriter(&b)
		d := newDotWriter(w)
		// Written a byte at a time and all at once give the same.
		for i := 0; i < len(in); i++ {
			_, _ = d.Write([]byte{in[i]})
		}
		_ = d.Close()
		_ = w.Flush()
		if b.String() != want {
			t.Errorf("%q: %q", in, b.String())
		}
	}
}

func TestCopyTop(t *testing.T) {
	long := strings.Repeat("x", 10000)
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"A: 1\r\nB: 2\r\n\r\none\r\ntwo\r\n", 0, "A: 1\r\nB: 2\r\n\r\n"},
		{"A: 1\r\nB: 2\r\n\r\none\r\ntwo\r\n", 1, "A: 1\r\nB: 2\r\n\r\none\r\n"},
		{"A: 1\r\nB: 2\r\n\r\none\r\ntwo\r\n", 5, "A: 1\r\nB: 2\r\n\r\none\r\ntwo\r\n"},
		{"A: 1\n\nbody\nmore\n", 1, "A: 1\n\nbody\n"},
		{"A: 1\r\nno body", 3, "A: 1\r\nno body"},
		{"A: " + long + "\r\n\r\n" + long + "\r\nsecond\r\n", 1, "A: " + long + "\r\n\r\n" + long + "\r\n"},
		{"A: 1\r\n\r\n\r\n\r\nthird\r\n", 2, "A: 1\r\n\r\n\r\n\r\n"},
		{"", 3, ""},
	} {
		var b bytes.Buffer
		if err := copyTop(&b, strings.NewReader(c.in), c.n); err != nil || b.String() != c.want {
			t.Errorf("%.40q %d: %.60q %v", c.in, c.n, b.String(), err)
		}
	}
	for s, want := range map[string]int{"0": 0, "1": 1, "100": 100} {
		if n, ok := lineCount(s); !ok || n != want {
			t.Errorf("%q: %d %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "-1", "x", "00", "12345678901"} {
		if _, ok := lineCount(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
}
