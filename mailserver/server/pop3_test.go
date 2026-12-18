// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/pop3d"
)

// popConn is a small scripted POP3 client.
type popConn struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func newPopConn(t *testing.T, conn net.Conn) *popConn {
	t.Helper()
	t.Cleanup(func() { _ = conn.Close() })
	c := &popConn{t: t, conn: conn, r: bufio.NewReader(conn)}
	c.expect("+OK " + imapHost + " Mailkern POP3 ready")
	return c
}

func (c *popConn) line() string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	l, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("reading: %v", err)
	}
	return strings.TrimSuffix(l, "\r\n")
}

func (c *popConn) expect(prefix string) string {
	c.t.Helper()
	l := c.line()
	if !strings.HasPrefix(l, prefix) {
		c.t.Fatalf("want %q..., got %q", prefix, l)
	}
	return l
}

func (c *popConn) do(cmd, prefix string) string {
	c.t.Helper()
	if _, err := io.WriteString(c.conn, cmd+"\r\n"); err != nil {
		c.t.Fatal(err)
	}
	return c.expect(prefix)
}

// body reads a multi-line response with the byte-stuffing undone and the CRLFs kept.
func (c *popConn) body() []byte {
	c.t.Helper()
	var out []byte
	for {
		l := c.line()
		if l == "." {
			return out
		}
		out = append(out, strings.TrimPrefix(l, ".")...)
		out = append(out, '\r', '\n')
	}
}

// readBackMessage has 8-bit text, an encoded and folded Subject, lines starting with "." and an attachment.
const readBackMessage = "From: Sender <sender@example.org>\r\nTo: one@example.com\r\n" +
	"Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= with a long subject that a client\r\n folds over two lines\r\n" +
	"Message-ID: <read-back@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n" +
	"--b1\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" +
	"Gr\xc3\xbc\xc3\x9fe aus K\xc3\xb6ln.\r\n.\r\n..two dots\r\n" +
	"--b1\r\nContent-Type: application/octet-stream; name=\"a.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\nAAECAwQFBgc=\r\n--b1--\r\n"

var literalSize = regexp.MustCompile(`\{(\d+)\}$`)

// imapBody fetches a message's bytes with UID FETCH BODY.PEEK[] and its RFC822.SIZE.
func imapBody(t *testing.T, c *imapConn, uid int) ([]byte, int) {
	t.Helper()
	if _, err := io.WriteString(c.conn, "f1 UID FETCH "+strconv.Itoa(uid)+" (RFC822.SIZE BODY.PEEK[])\r\n"); err != nil {
		t.Fatal(err)
	}
	first := c.line()
	m := literalSize.FindStringSubmatch(first)
	size := regexp.MustCompile(`RFC822\.SIZE (\d+)`).FindStringSubmatch(first)
	if m == nil || size == nil {
		t.Fatalf("%q", first)
	}
	n, _ := strconv.Atoi(m[1])
	body := make([]byte, n)
	if _, err := io.ReadFull(c.r, body); err != nil {
		t.Fatal(err)
	}
	for l := c.line(); !strings.HasPrefix(l, "f1 "); l = c.line() {
	}
	s, _ := strconv.Atoi(size[1])
	return body, s
}

// The read-back (docs/MAILSERVER.md section 8, test 15, its IMAP-against-POP3 part): a message received over SMTP
// is the same bytes over IMAP (BODY.PEEK[]) and POP3 (RETR, unstuffed), with the same size. Then the daemon's POP3
// ports: 995 and 110 with STLS, one POP3 session per mailbox over both, \Seen after RETR, and DELE with QUIT
// removing the message for IMAP too.
func TestPOP3ReadsWhatIMAPReads(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	addrs := startIMAP(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
		envPOP3Addr: "127.0.0.1:0", envPOP3SAddr: "127.0.0.1:0",
	})
	if addrs.POP3 == "" || addrs.POP3S == "" {
		t.Fatalf("%+v", addrs)
	}
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, s, 220, "ESMTP")
	for _, cmd := range []string{"EHLO client.example.org", "MAIL FROM:<sender@example.org> BODY=8BITMIME", "RCPT TO:<one@example.com>"} {
		_ = s.PrintfLine("%s", cmd)
		expect(t, s, 250, "")
	}
	_ = s.PrintfLine("DATA")
	expect(t, s, 354, "")
	w := s.DotWriter()
	_, _ = io.WriteString(w, readBackMessage)
	_ = w.Close()
	expect(t, s, 250, "queued")
	_ = s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != 1.0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if l := strings.Join(anyStrings(healthz(t, addrs.Internal)["listeners"]), ","); !strings.Contains(l, "imap,imaps,pop3,pop3s") {
		t.Fatalf("healthz listeners %v", l)
	}

	tc, err := tls.Dial("tcp", addrs.IMAPS, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	imap := &imapConn{t: t, conn: tc, r: bufio.NewReader(tc)}
	imap.line()
	imap.want("LOGIN one@example.com mailkern-test-pw", "OK")
	imap.want("SELECT INBOX", "OK")
	viaIMAP, imapSize := imapBody(t, imap, 1)
	if !bytes.HasSuffix(viaIMAP, []byte(readBackMessage)) || imapSize != len(viaIMAP) {
		t.Fatalf("IMAP: %d bytes, size %d:\n%s", len(viaIMAP), imapSize, viaIMAP)
	}

	// 995: TLS from the first byte.
	pc, err := tls.Dial("tcp", addrs.POP3S, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	pop := newPopConn(t, pc)
	pop.do("USER one@example.com", "+OK")
	pop.do("PASS mailkern-test-pw", "+OK Logged in; 1 messages")
	pop.do("LIST 1", "+OK 1 "+strconv.Itoa(imapSize))
	pop.do("RETR 1", "+OK "+strconv.Itoa(imapSize)+" octets")
	if viaPOP3 := pop.body(); !bytes.Equal(viaPOP3, viaIMAP) {
		t.Fatalf("POP3 and IMAP differ:\n%q\n%q", viaPOP3, viaIMAP)
	}
	if u := imap.want("UID FETCH 1 (FLAGS)", "OK"); len(u) != 1 || !strings.Contains(u[0], `\Seen`) {
		t.Fatalf("not seen after RETR: %q", u)
	}

	// 110: USER waits for STLS; after it the login reaches the mailbox 995 holds, and is refused for now.
	raw, err := net.Dial("tcp", addrs.POP3)
	if err != nil {
		t.Fatal(err)
	}
	plain := newPopConn(t, raw)
	plain.do("USER one@example.com", "-ERR [AUTH] Send STLS first")
	plain.do("STLS", "+OK")
	up := tls.Client(raw, clientTLS)
	if err := up.Handshake(); err != nil {
		t.Fatal(err)
	}
	plain.conn, plain.r = up, bufio.NewReader(up)
	plain.do("USER one@example.com", "+OK")
	plain.do("PASS mailkern-test-pw", "-ERR [IN-USE]")

	pop.do("DELE 1", "+OK")
	pop.do("QUIT", "+OK")
	plain.do("USER one@example.com", "+OK")
	plain.do("PASS mailkern-test-pw", "+OK Logged in; 0 messages")
	plain.do("QUIT", "+OK")
	if u := imap.want("NOOP", "OK"); !contains(u, "* 1 EXPUNGE") {
		t.Fatalf("IMAP did not see the deletion: %q", u)
	}
	imap.want("LOGOUT", "OK")
}

func TestBadPOP3SettingsStopTheDaemon(t *testing.T) {
	certFile, keyFile, _ := certFiles(t)
	for name, env := range map[string]map[string]string{
		"no certificate": {envMailboxes: mailboxFile(t), envPOP3Addr: "127.0.0.1:0"},
		"no logins":      {envSMTPDomains: "example.com", envPOP3SAddr: "127.0.0.1:0", envTLSCert: certFile, envTLSKey: keyFile},
		"not an address": {envMailboxes: mailboxFile(t), envPOP3SAddr: "995", envTLSCert: certFile, envTLSKey: keyFile},
	} {
		env[envHostname] = imapHost
		env[envSpoolDir] = t.TempDir()
		env[envStoreDir] = filepath.Join(t.TempDir(), "mailkern-mail")
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the POP3 settings are not valid") {
			t.Fatalf("%s: log %s", name, logs.String())
		}
	}
}

// POP3 asks the control plane with protocol "pop3", so a mailbox with POP3 off is refused there.
func TestControlPlanePOP3Logins(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case !strings.Contains(string(body), `"protocol":"pop3"`):
			w.WriteHeader(400)
		case strings.Contains(string(body), `"username":"one@example.com"`):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
				`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["pop3"],"state":"active","accepts_mail":true}`)
		case strings.Contains(string(body), `"username":"imaponly@example.com"`):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(403)
			io.WriteString(w, `{"type":"x","title":"x","status":403,"code":"protocol_not_allowed"}`)
		case strings.Contains(string(body), `"username":"down@example.com"`):
			w.WriteHeader(503)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(401)
			io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"bad_login"}`)
		}
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	logins := controlPlanePOP3Logins{client}
	ip := netip.MustParseAddr("192.0.2.7")
	if acc, err := logins.Authenticate(context.Background(), "one@example.com", "mailkern-test-pw", ip); err != nil || acc.Mailbox != mbOne {
		t.Fatalf("%+v %v", acc, err)
	}
	var refused *pop3d.Refused
	if _, err := logins.Authenticate(context.Background(), "imaponly@example.com", "mailkern-test-pw", ip); !errors.As(err, &refused) || refused.Reason != "protocol_not_allowed" {
		t.Fatalf("POP3 off: %v", err)
	}
	if _, err := logins.Authenticate(context.Background(), "two@example.com", "mailkern-wrong", ip); !errors.Is(err, pop3d.ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := logins.Authenticate(context.Background(), "down@example.com", "mailkern-test-pw", ip); !errors.Is(err, pop3d.ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
}
