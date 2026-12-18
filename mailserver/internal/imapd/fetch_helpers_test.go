package imapd

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// deliverRaw appends a message with a given date, flags and keywords to a folder of mailbox one.
func (ts *testServer) deliverRaw(t *testing.T, folder, body string, date time.Time, flags store.Flag, kws []string) store.Message {
	t.Helper()
	h := ts.handle(t, mailboxOne)
	f, ok := h.FolderByName(folder)
	if !ok {
		t.Fatalf("no folder %s", folder)
	}
	m, err := h.Append(f.ID, strings.NewReader(body), date, flags, kws)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// response reads one response with its literals inline, as the wire has them.
func (c *client) response() string {
	c.t.Helper()
	var b strings.Builder
	for {
		l := c.line()
		b.WriteString(l)
		n, _, ok := literalAtEnd([]byte(l))
		if !ok {
			return b.String()
		}
		buf := make([]byte, n)
		_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(c.r, buf); err != nil {
			c.t.Fatalf("reading a literal: %v", err)
		}
		b.WriteString("\r\n")
		b.Write(buf)
	}
}

// full runs a command and returns its untagged responses, literals included, and the tagged status.
func (c *client) full(command string) ([]string, string) {
	c.t.Helper()
	c.n++
	tag := "f" + strconv.Itoa(c.n)
	c.send(tag + " " + command + "\r\n")
	var untagged []string
	for {
		r := c.response()
		if rest, ok := strings.CutPrefix(r, tag+" "); ok {
			return untagged, rest
		}
		untagged = append(untagged, r)
	}
}

// fullOK is full and expects OK.
func (c *client) fullOK(command string) []string {
	c.t.Helper()
	u, st := c.full(command)
	if !strings.HasPrefix(st, "OK") {
		c.t.Fatalf("%s: %q (%q)", command, st, u)
	}
	return u
}

// checkSyntax checks that a response's parentheses balance outside strings and literals, that its quoted
// strings close and that each literal is as long as it says. It is the shape a client's parser relies on.
func checkSyntax(s string) error {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			for i++; ; i++ {
				if i >= len(s) {
					return errors.New("unclosed quoted string")
				}
				if s[i] == '\\' {
					i++
					continue
				}
				if s[i] == '"' {
					break
				}
				if s[i] == '\r' || s[i] == '\n' || s[i] >= 0x80 {
					return errors.New("a quoted string holds " + strconv.Quote(string(s[i])))
				}
			}
		case '{':
			end := strings.Index(s[i:], "}\r\n")
			if end < 0 {
				return errors.New("a literal without its CRLF")
			}
			n, err := strconv.Atoi(s[i+1 : i+end])
			if err != nil || i+end+3+n > len(s) {
				return errors.New("a literal longer than the response")
			}
			i += end + 2 + n
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return errors.New("a ) without its (")
			}
		case '\r', '\n':
			return errors.New("a line break outside a literal")
		}
	}
	if depth != 0 {
		return errors.New("parentheses do not balance")
	}
	return nil
}
