package pop3d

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
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	testHost     = "pop.example.com"
	userOne      = "one@example.com"
	passOne      = "mailkern test password one"
	userTwo      = "two@example.com"
	passTwo      = "mailkern-test-password-two"
	userPaused   = "paused@example.com"
	userDown     = "down@example.com"
	tenantStore  = "11111111-1111-4111-8111-111111111111"
	mailboxOne   = "22222222-2222-4222-8222-222222222222"
	mailboxTwo   = "33333333-3333-4333-8333-333333333333"
	ioTimeout    = 5 * time.Second
	shortTimeout = 300 * time.Millisecond
)

var (
	mbOne = store.Mailbox{Tenant: tenantStore, ID: mailboxOne}
	mbTwo = store.Mailbox{Tenant: tenantStore, ID: mailboxTwo}
)

// fakeAuth knows one@ and two@; paused@ has a right password but may not log in; down@ cannot be checked.
type fakeAuth struct{}

func (fakeAuth) Authenticate(_ context.Context, username, password string, _ netip.Addr) (Account, error) {
	switch strings.ToLower(username) {
	case userOne:
		if password == passOne {
			return Account{Address: userOne, Tenant: "tnt_test", Mailbox: mbOne}, nil
		}
	case userTwo:
		if password == passTwo {
			return Account{Address: userTwo, Tenant: "tnt_test", Mailbox: mbTwo}, nil
		}
	case userPaused:
		if password == passOne {
			return Account{}, &Refused{Reason: "mailbox_paused"}
		}
	case userDown:
		return Account{}, ErrUnavailable
	}
	return Account{}, ErrBadLogin
}

// syncBuffer collects the server's log.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type testServer struct {
	*Server
	addr  string
	roots *x509.CertPool
	logs  *syncBuffer
	store *store.Store
}

// testTLS, set as Config.TLS by a test's change, stands for the certificate newTestServer makes.
var testTLS = &tls.Config{}

// newTestServer serves on loopback over a store in a temporary directory; logins without TLS are allowed unless
// change says not. With tlsOn, the listener is TLS (a certificate made here); with Config.TLS set to testTLS,
// the server itself has the certificate (STLS, or implicit TLS).
func newTestServer(t *testing.T, tlsOn bool, change func(*Config)) *testServer {
	t.Helper()
	return newTestServerWith(t, tlsOn, change, nil)
}

// newTestServerWith is newTestServer with prepare run on the server before it serves.
func newTestServerWith(t *testing.T, tlsOn bool, change func(*Config), prepare func(*Server)) *testServer {
	t.Helper()
	cfg := DefaultConfig(testHost)
	cfg.AuthFailureDelay = 0
	cfg.InsecureAuth = true
	if change != nil {
		change(&cfg)
	}
	tlsCfg, roots := serverTLS(t)
	if cfg.TLS == testTLS {
		cfg.TLS = tlsCfg
	}
	logs := &syncBuffer{}
	log := newLog(logs)
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, fakeAuth{}, st, log)
	if err != nil {
		t.Fatal(err)
	}
	if prepare != nil {
		prepare(srv)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ts := &testServer{Server: srv, logs: logs, store: st, roots: roots}
	if tlsOn {
		ln = tls.NewListener(ln, tlsCfg)
	}
	ts.addr = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return ts
}

// deliver puts messages into a mailbox's INBOX and returns them.
func (ts *testServer) deliver(t *testing.T, mb store.Mailbox, bodies ...string) []store.Message {
	t.Helper()
	h, err := ts.store.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.Message
	for _, b := range bodies {
		m, err := h.Append(h.Inbox(), strings.NewReader(b), time.Now(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func (ts *testServer) inbox(t *testing.T, mb store.Mailbox) []store.Message {
	t.Helper()
	h, err := ts.store.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := h.Messages(h.Inbox())
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

// serverTLS is a self-signed certificate for testHost, made at run time.
func serverTLS(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: testHost}, DNSNames: []string{testHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}, roots
}

func newLog(w io.Writer) *slog.Logger { return slog.New(slog.NewJSONHandler(w, nil)) }

func newReader(r io.Reader) *bufio.Reader { return bufio.NewReader(r) }

type client struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
}

// dial connects and reads the greeting.
func (ts *testServer) dial(t *testing.T) *client {
	t.Helper()
	conn, err := net.Dial("tcp", ts.addr)
	if err != nil {
		t.Fatal(err)
	}
	return newClient(t, conn)
}

func (ts *testServer) dialTLS(t *testing.T) *client {
	t.Helper()
	conn, err := tls.Dial("tcp", ts.addr, &tls.Config{RootCAs: ts.roots, ServerName: testHost, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}
	return newClient(t, conn)
}

func newClient(t *testing.T, conn net.Conn) *client {
	t.Helper()
	t.Cleanup(func() { _ = conn.Close() })
	c := &client{t: t, conn: conn, br: bufio.NewReader(conn)}
	c.expect("+OK " + testHost + " Mailkern POP3 ready")
	return c
}

func (c *client) send(line string) {
	c.t.Helper()
	_ = c.conn.SetWriteDeadline(time.Now().Add(ioTimeout))
	if _, err := c.conn.Write([]byte(line + "\r\n")); err != nil {
		c.t.Fatalf("send %q: %v", line, err)
	}
}

// line reads one reply line without its CRLF.
func (c *client) line() string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(ioTimeout))
	s, err := c.br.ReadString('\n')
	if err != nil {
		c.t.Fatalf("read: %v (got %q)", err, s)
	}
	if !strings.HasSuffix(s, "\r\n") {
		c.t.Fatalf("a reply line without CRLF: %q", s)
	}
	return strings.TrimSuffix(s, "\r\n")
}

// expect reads a line that starts with prefix.
func (c *client) expect(prefix string) string {
	c.t.Helper()
	l := c.line()
	if !strings.HasPrefix(l, prefix) {
		c.t.Fatalf("want %q..., got %q", prefix, l)
	}
	return l
}

// do sends a command and expects a reply starting with prefix.
func (c *client) do(cmd, prefix string) string {
	c.t.Helper()
	c.send(cmd)
	return c.expect(prefix)
}

// body reads a multi-line body up to ".", with the byte-stuffing undone and the CRLFs kept.
func (c *client) body() []byte {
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

// lines reads a multi-line body as its lines.
func (c *client) lines() []string {
	c.t.Helper()
	b := strings.TrimSuffix(string(c.body()), "\r\n")
	if b == "" {
		return nil
	}
	return strings.Split(b, "\r\n")
}

// closed reports whether the server has closed the connection.
func (c *client) closed() bool {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(ioTimeout))
	_, err := c.br.ReadByte()
	return err != nil
}

// login logs in as one@.
func (c *client) login(user, pass string) string {
	c.t.Helper()
	c.do("USER "+user, "+OK")
	return c.do("PASS "+pass, "+OK")
}
