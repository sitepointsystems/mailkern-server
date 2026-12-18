package pop3d

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

// FuzzParseCommand: any line either fails or gives a keyword of 3 or 4 upper-case letters and the rest of the
// line, with no control character in either.
func FuzzParseCommand(f *testing.F) {
	for _, s := range []string{"QUIT", "USER one@example.com", "PASS a b c", "LIST 1", "RETR 4294967296", "UIDL", "list ", "\x00", "CAPA\r"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		cmd, err := parseCommand(line)
		if err != nil {
			return
		}
		if len(cmd.name) < 3 || len(cmd.name) > 4 || strings.ToUpper(cmd.name) != cmd.name {
			t.Fatalf("keyword %q", cmd.name)
		}
		for _, c := range []byte(cmd.name + cmd.arg) {
			if c < 0x20 || c == 0x7f {
				t.Fatalf("a control character in %q", line)
			}
		}
		// The line is the keyword as sent, then " " and the argument when there is one.
		rebuilt := string(line[:len(cmd.name)])
		if cmd.spaced {
			rebuilt += " " + cmd.arg
		}
		if cmd.spaced != (cmd.arg != "") || rebuilt != string(line) || strings.ToUpper(string(line[:len(cmd.name)])) != cmd.name {
			t.Fatalf("%q gave %+v", line, cmd)
		}
		if n, ok := msgNumber(cmd.arg); ok && n <= 0 {
			t.Fatalf("message number %d", n)
		}
	})
}

// FuzzDotWriter: whatever a message holds, the body on the wire is CRLF lines whose only "." line is the last,
// and undoing the byte-stuffing gives the message with every line ending in CRLF.
func FuzzDotWriter(f *testing.F) {
	for _, s := range []string{"", "a", ".", ".\r\n", "\r\n.\r\n", "a\n.\n", "\r", "\r\r\n", "..\r\n.\r\n.", "x\n\n.\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, msg []byte) {
		var out bytes.Buffer
		w := bufio.NewWriter(&out)
		d := newDotWriter(w)
		half := len(msg) / 2
		_, _ = d.Write(msg[:half])
		_, _ = d.Write(msg[half:])
		_ = d.Close()
		_ = w.Flush()
		wire := out.Bytes()
		if !bytes.HasSuffix(wire, []byte(".\r\n")) {
			t.Fatalf("no end: %q", wire)
		}
		lines := bytes.Split(wire[:len(wire)-len(".\r\n")], []byte("\r\n"))
		if len(lines) == 0 || len(lines[len(lines)-1]) != 0 {
			t.Fatalf("the end is not on its own line: %q", wire)
		}
		lines = lines[:len(lines)-1]
		var got []byte
		for _, l := range lines {
			if bytes.Equal(l, []byte(".")) {
				t.Fatalf("an end line inside the body: %q", wire)
			}
			if bytes.IndexByte(l, '\n') >= 0 {
				t.Fatalf("a bare LF on the wire: %q", wire)
			}
			if len(l) > 0 && l[0] == '.' {
				l = l[1:]
			}
			got = append(got, l...)
			got = append(got, '\r', '\n')
		}
		if want := crlfLines(msg); !bytes.Equal(got, want) {
			t.Fatalf("%q: got %q, want %q", msg, got, want)
		}
	})
}

// FuzzCopyTop: TOP sends a prefix of the message that holds the whole header section and its blank line, ends at a
// line's end (or the message's), and has at most n body lines; with n past the line count it is the message.
func FuzzCopyTop(f *testing.F) {
	for _, s := range []string{"", "A: 1\r\n\r\nb\r\n", "A: 1\n\nb\nc", "no blank line", "\r\n\r\n\r\n", "A:\r\n\r"} {
		f.Add([]byte(s), uint8(1))
	}
	f.Fuzz(func(t *testing.T, msg []byte, n8 uint8) {
		n := int(n8 % 16)
		var out bytes.Buffer
		if err := copyTop(&out, bytes.NewReader(msg), n); err != nil {
			t.Fatal(err)
		}
		got := out.Bytes()
		if !bytes.HasPrefix(msg, got) {
			t.Fatalf("not a prefix: %q of %q", got, msg)
		}
		if len(got) < len(msg) && (len(got) == 0 || got[len(got)-1] != '\n') {
			t.Fatalf("stopped inside a line: %q of %q", got, msg)
		}
		// Where the header ends: after the first empty line (LF or CRLF alone).
		end := -1
		for i := 0; i <= len(msg); {
			j := bytes.IndexByte(msg[i:], '\n')
			if j < 0 {
				break
			}
			if line := msg[i : i+j+1]; len(line) == 1 || len(line) == 2 && line[0] == '\r' {
				end = i + j + 1
				break
			}
			i += j + 1
		}
		if end < 0 {
			if !bytes.Equal(got, msg) {
				t.Fatalf("a message without a blank line is all header: %q of %q", got, msg)
			}
			return
		}
		if len(got) < end {
			t.Fatalf("the header was cut: %q of %q", got, msg)
		}
		if lines := bytes.Count(got[end:], []byte("\n")); lines > n {
			t.Fatalf("%d body lines for %d", lines, n)
		}
		if bytes.Count(msg[end:], []byte("\n"))+1 <= n && !bytes.Equal(got, msg) {
			t.Fatalf("not the whole message: %q of %q", got, msg)
		}
	})
}

// crlfLines is the message with every bare LF as CRLF and a last line ended.
func crlfLines(msg []byte) []byte {
	var out []byte
	for i, c := range msg {
		if c == '\n' && (i == 0 || msg[i-1] != '\r') {
			out = append(out, '\r')
		}
		out = append(out, c)
	}
	if len(out) > 0 && !bytes.HasSuffix(out, []byte("\r\n")) {
		out = append(out, '\r', '\n')
	}
	return out
}
