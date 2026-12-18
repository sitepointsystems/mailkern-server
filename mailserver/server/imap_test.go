// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
)

const imapHost = "imap.example.com"

// certFiles writes a certificate for imapHost and its key as PEM files, and returns them with a client config
// that trusts the certificate.
func certFiles(t *testing.T) (certFile, keyFile string, client *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: imapHost},
		DNSNames:     []string{imapHost},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "mailkern-test.crt"), filepath.Join(dir, "mailkern-test.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return certFile, keyFile, &tls.Config{RootCAs: pool, ServerName: imapHost}
}

// startIMAP runs serve with SMTP and both IMAP listeners on loopback ports.
func startIMAP(t *testing.T, env map[string]string) listening {
	t.Helper()
	env[envIMAPAddr], env[envIMAPSAddr] = "127.0.0.1:0", "127.0.0.1:0"
	if env[envSpoolDir] == "" {
		env[envSpoolDir] = t.TempDir()
	}
	if env[envTraceDir] == "" {
		env[envTraceDir] = filepath.Join(t.TempDir(), "trace")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan listening, 1)
	done := make(chan int, 1)
	var logs bytes.Buffer
	getenv := func(k string) string { return env[k] }
	go func() {
		done <- run(ctx, []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, ready)
	}()
	var addrs listening
	select {
	case addrs = <-ready:
	case code := <-done:
		cancel()
		t.Fatalf("serve ended with %d: %s", code, logs.String())
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("serve did not start")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("serve exit %d: %s", code, logs.String())
			}
		case <-time.After(20 * time.Second):
			t.Fatal("serve did not stop")
		}
		listeners := 3
		for _, k := range []string{envSubmissionAddr, envSubmissionsAddr, envPOP3Addr, envPOP3SAddr, envJMAPAddr} {
			if env[k] != "" {
				listeners++
			}
		}
		for _, want := range []string{`"mail_listeners":` + strconv.Itoa(listeners), `"msg":"imap login"`, `"msg":"mk-mail stopped"`} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("the log lacks %s:\n%s", want, logs.String())
			}
		}
		if strings.Contains(logs.String(), "mailkern-test-pw") {
			t.Errorf("the log holds the password:\n%s", logs.String())
		}
	})
	return addrs
}

// imapConn is a small scripted IMAP client.
type imapConn struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	n    int
}

func (c *imapConn) line() string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	l, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("reading: %v", err)
	}
	return strings.TrimSuffix(l, "\r\n")
}

// cmd sends a command and returns the untagged lines and the tagged status.
func (c *imapConn) cmd(command string) ([]string, string) {
	c.t.Helper()
	c.n++
	tag := "m" + string(rune('a'+c.n))
	if _, err := io.WriteString(c.conn, tag+" "+command+"\r\n"); err != nil {
		c.t.Fatal(err)
	}
	var untagged []string
	for {
		l := c.line()
		if rest, ok := strings.CutPrefix(l, tag+" "); ok {
			return untagged, rest
		}
		untagged = append(untagged, l)
	}
}

func (c *imapConn) want(command, prefix string) []string {
	c.t.Helper()
	u, st := c.cmd(command)
	if !strings.HasPrefix(st, prefix) {
		c.t.Fatalf("%s: %q, want %q (%q)", command, st, prefix, u)
	}
	return u
}

func TestIMAPServesTheMailboxes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	addrs := startIMAP(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
	})
	if addrs.IMAP == "" || addrs.IMAPS == "" {
		t.Fatalf("%+v", addrs)
	}
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, s, 220, "ESMTP")
	for _, cmd := range []string{"HELO client.example.org", "MAIL FROM:<sender@example.org>", "RCPT TO:<one@example.com>"} {
		_ = s.PrintfLine("%s", cmd)
		expect(t, s, 250, "")
	}
	_ = s.PrintfLine("DATA")
	expect(t, s, 354, "")
	w := s.DotWriter()
	_, _ = io.WriteString(w, "Subject: for IMAP\r\n\r\nHello.\r\n")
	_ = w.Close()
	expect(t, s, 250, "queued")
	_ = s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != 1.0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if l := healthz(t, addrs.Internal)["listeners"]; !strings.Contains(strings.Join(anyStrings(l), ","), "imap,imaps") {
		t.Fatalf("healthz listeners %v", l)
	}

	// 993: TLS from the first byte.
	tc, err := tls.Dial("tcp", addrs.IMAPS, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	c := &imapConn{t: t, conn: tc, r: bufio.NewReader(tc)}
	if g := c.line(); !strings.HasPrefix(g, "* OK [CAPABILITY IMAP4rev1") || !strings.Contains(g, "AUTH=PLAIN") || !strings.Contains(g, imapHost) {
		t.Fatalf("greeting %q", g)
	}
	c.want("LOGIN One@example.com mailkern-test-pw", "OK")
	if u := c.want("SELECT INBOX", "OK [READ-WRITE]"); !contains(u, "* 1 EXISTS") {
		t.Fatalf("%q", u)
	}
	c.want("LOGOUT", "OK")

	// 143: no password before STARTTLS.
	pc, err := net.Dial("tcp", addrs.IMAP)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	p := &imapConn{t: t, conn: pc, r: bufio.NewReader(pc)}
	if g := p.line(); !strings.Contains(g, "STARTTLS") || !strings.Contains(g, "LOGINDISABLED") || strings.Contains(g, "AUTH=PLAIN") {
		t.Fatalf("greeting %q", g)
	}
	p.want("LOGIN two@example.com mailkern-test-pw", "NO [PRIVACYREQUIRED]")
	p.want("STARTTLS", "OK")
	up := tls.Client(pc, clientTLS)
	if err := up.Handshake(); err != nil {
		t.Fatal(err)
	}
	p.conn, p.r = up, bufio.NewReader(up)
	p.want("LOGIN two@example.com mailkern-test-pw", "OK")
	if u := p.want("STATUS INBOX (MESSAGES)", "OK"); len(u) != 1 || u[0] != `* STATUS "INBOX" (MESSAGES 0)` {
		t.Fatalf("mailbox two: %q", u)
	}
}

func anyStrings(v any) []string {
	var out []string
	if list, ok := v.([]any); ok {
		for _, x := range list {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func contains(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func TestBadIMAPSettingsStopTheDaemon(t *testing.T) {
	certFile, keyFile, _ := certFiles(t)
	for name, c := range map[string]struct {
		smtp string
		env  map[string]string
	}{
		"no certificate":    {"127.0.0.1:0", map[string]string{envMailboxes: mailboxFile(t), envIMAPAddr: "127.0.0.1:0"}},
		"no key":            {"127.0.0.1:0", map[string]string{envMailboxes: mailboxFile(t), envIMAPSAddr: "127.0.0.1:0", envTLSCert: certFile}},
		"key is not a key":  {"127.0.0.1:0", map[string]string{envMailboxes: mailboxFile(t), envIMAPSAddr: "127.0.0.1:0", envTLSCert: certFile, envTLSKey: certFile}},
		"no logins":         {"127.0.0.1:0", map[string]string{envSMTPDomains: "example.com", envIMAPAddr: "127.0.0.1:0", envTLSCert: certFile, envTLSKey: keyFile}},
		"SMTP off":          {"off", map[string]string{envMailboxes: mailboxFile(t), envIMAPAddr: "127.0.0.1:0", envTLSCert: certFile, envTLSKey: keyFile}},
		"not an address":    {"127.0.0.1:0", map[string]string{envMailboxes: mailboxFile(t), envIMAPAddr: "143", envTLSCert: certFile, envTLSKey: keyFile}},
		"an address in use": {"127.0.0.1:0", map[string]string{envMailboxes: mailboxFile(t), envTLSCert: certFile, envTLSKey: keyFile}},
	} {
		env := c.env
		if name == "an address in use" {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			env[envIMAPSAddr] = ln.Addr().String()
		}
		env[envHostname] = imapHost
		env[envSpoolDir] = t.TempDir()
		env[envStoreDir] = filepath.Join(t.TempDir(), "mailkern-mail")
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", c.smtp}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		want := "the IMAP settings are not valid"
		if name == "key is not a key" {
			// Port 25 reads the same certificate first (#682) and stops the daemon before IMAP does.
			want = "the SMTP TLS settings are not valid"
		}
		if !strings.Contains(logs.String(), want) || strings.Contains(logs.String(), "PRIVATE KEY") {
			t.Fatalf("%s: log %s", name, logs.String())
		}
	}
}

// The control plane's /internal/v1/auth answers mapped to IMAP's: a login, a wrong one, a refused one and an
// unavailable control plane.
func TestControlPlaneLogins(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]string
		if r.URL.Path != "/internal/v1/auth" || r.Header.Get("Authorization") != "Bearer "+testServiceToken || json.NewDecoder(r.Body).Decode(&req) != nil || req["protocol"] != "imap" {
			w.WriteHeader(400)
			return
		}
		problem := func(status int, code string) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			io.WriteString(w, `{"type":"x","title":"x","status":`+strconv.Itoa(status)+`,"code":"`+code+`"}`)
		}
		switch {
		case req["username"] == "one@example.com" && req["password"] == "mailkern-test-pw" && req["remote_ip"] == "192.0.2.7":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
				`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["imap","smtp"],"state":"active","accepts_mail":true}`)
		case req["username"] == "paused@example.com":
			problem(403, "mailbox_paused")
		case req["username"] == "down@example.com":
			w.WriteHeader(503)
		default:
			problem(401, "bad_login")
		}
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	logins := controlPlaneLogins{client}
	ip := netip.MustParseAddr("192.0.2.7")
	acc, err := logins.Authenticate(context.Background(), "one@example.com", "mailkern-test-pw", ip)
	if err != nil || acc.Mailbox != mbOne || acc.Address != "one@example.com" {
		t.Fatalf("%+v %v", acc, err)
	}
	if _, err := logins.Authenticate(context.Background(), "one@example.com", "mailkern-wrong", ip); !errors.Is(err, imapd.ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	var refused *imapd.Refused
	if _, err := logins.Authenticate(context.Background(), "paused@example.com", "mailkern-test-pw", ip); !errors.As(err, &refused) || refused.Reason != "mailbox_paused" {
		t.Fatalf("paused: %v", err)
	}
	if _, err := logins.Authenticate(context.Background(), "down@example.com", "mailkern-test-pw", ip); !errors.Is(err, imapd.ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
}
