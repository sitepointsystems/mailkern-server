package imapd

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
	"errors"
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
	testHost     = "imap.example.com"
	userOne      = "one@example.com"
	passOne      = "mailkern-test-password-one"
	userTwo      = "two@example.com"
	passTwo      = "mailkern-test-password-two"
	userPaused   = "paused@example.com"
	userDown     = "down@example.com"
	tenantStore  = "11111111-1111-4111-8111-111111111111"
	mailboxOne   = "22222222-2222-4222-8222-222222222222"
	mailboxTwo   = "33333333-3333-4333-8333-333333333333"
	mailboxPause = "44444444-4444-4444-8444-444444444444"
)

// fakeAuth knows one@ and two@; paused@ has a right password but may not log in; down@ cannot be checked.
type fakeAuth struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeAuth) Authenticate(_ context.Context, username, password string, _ netip.Addr) (Account, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	switch strings.ToLower(username) {
	case userOne:
		if password == passOne {
			return Account{Address: userOne, Tenant: "tnt_test", Mailbox: store.Mailbox{Tenant: tenantStore, ID: mailboxOne}}, nil
		}
	case userTwo:
		if password == passTwo {
			return Account{Address: userTwo, Tenant: "tnt_test", Mailbox: store.Mailbox{Tenant: tenantStore, ID: mailboxTwo}}, nil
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

func (f *fakeAuth) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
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

// testConfig is the default config without the waits; logins without TLS are allowed unless a test says not.
func testConfig() Config {
	c := DefaultConfig(testHost)
	c.AuthFailureDelay = 0
	c.InsecureAuth = true
	return c
}

type testServer struct {
	*Server
	logs  *syncBuffer
	store *store.Store
	auth  *fakeAuth
}

// newTestServer makes a server over a store in a temporary directory; change edits the config first.
func newTestServer(t *testing.T, change func(*Config)) *testServer {
	t.Helper()
	cfg := testConfig()
	if change != nil {
		change(&cfg)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	auth := &fakeAuth{}
	srv, err := New(cfg, auth, st, log)
	if err != nil {
		t.Fatal(err)
	}
	return &testServer{Server: srv, logs: logs, store: st, auth: auth}
}

// handle opens a test mailbox in the server's store.
func (ts *testServer) handle(t *testing.T, id string) *store.Handle {
	t.Helper()
	h, err := ts.store.Open(store.Mailbox{Tenant: tenantStore, ID: id})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// deliver appends a message to a folder of mailbox one.
func (ts *testServer) deliver(t *testing.T, folder string, flags store.Flag) store.Message {
	t.Helper()
	h := ts.handle(t, mailboxOne)
	f, ok := h.FolderByName(folder)
	if !ok {
		t.Fatalf("no folder %s", folder)
	}
	m, err := h.Append(f.ID, strings.NewReader("From: a@example.org\r\nSubject: test\r\n\r\nHello\r\n"), time.Now(), flags, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// client is a scripted IMAP client.
type client struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	done chan struct{}
	n    int
}

// pipe runs a session over net.Pipe and returns its client, without reading the greeting.
func pipe(t *testing.T, srv *testServer) *client {
	t.Helper()
	return pipeCtx(t, context.Background(), srv)
}

func pipeCtx(t *testing.T, ctx context.Context, srv *testServer) *client {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	c := &client{t: t, conn: clientEnd, r: bufio.NewReader(clientEnd), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		srv.ServeConn(ctx, serverEnd)
	}()
	t.Cleanup(func() {
		_ = clientEnd.Close()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
			t.Error("the session did not end after the client closed")
		}
	})
	return c
}

// greeted is pipe plus the greeting, which it returns.
func greeted(t *testing.T, srv *testServer) (*client, string) {
	t.Helper()
	c := pipe(t, srv)
	g := c.line()
	if !strings.HasPrefix(g, "* OK [CAPABILITY ") {
		t.Fatalf("greeting %q", g)
	}
	return c, g
}

// loggedIn is greeted plus a LOGIN of one@.
func loggedIn(t *testing.T, srv *testServer) *client {
	t.Helper()
	c, _ := greeted(t, srv)
	c.ok("LOGIN " + userOne + " " + passOne)
	return c
}

func (c *client) send(s string) {
	c.t.Helper()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c.conn, s); err != nil {
		c.t.Fatalf("send %q: %v", s, err)
	}
}

// line reads one line without its CRLF.
func (c *client) line() string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	l, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("reading a line: %v (so far %q)", err, l)
	}
	if !strings.HasSuffix(l, "\r\n") {
		c.t.Fatalf("line without CRLF: %q", l)
	}
	return strings.TrimSuffix(l, "\r\n")
}

// run sends a command with a new tag and returns the untagged lines and the tagged reply without its tag.
func (c *client) run(command string) (untagged []string, status string) {
	c.t.Helper()
	c.n++
	tag := "a" + string(rune('0'+c.n/10)) + string(rune('0'+c.n%10))
	c.send(tag + " " + command + "\r\n")
	return c.until(tag)
}

// until reads lines up to the one tagged tag.
func (c *client) until(tag string) (untagged []string, status string) {
	c.t.Helper()
	for {
		l := c.line()
		if rest, ok := strings.CutPrefix(l, tag+" "); ok {
			return untagged, rest
		}
		untagged = append(untagged, l)
	}
}

// ok runs a command and expects OK; it returns the untagged lines.
func (c *client) ok(command string) []string {
	c.t.Helper()
	u, st := c.run(command)
	if !strings.HasPrefix(st, "OK") {
		c.t.Fatalf("%s: got %q (untagged %q)", command, st, u)
	}
	return u
}

// expect runs a command and expects a reply starting with want.
func (c *client) expect(command, want string) []string {
	c.t.Helper()
	u, st := c.run(command)
	if !strings.HasPrefix(st, want) {
		c.t.Fatalf("%s: got %q, want %q (untagged %q)", command, st, want, u)
	}
	return u
}

// expectClosed checks that the server closes the connection, after any lines it returns.
func (c *client) expectClosed() []string {
	c.t.Helper()
	var lines []string
	for {
		_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		l, err := c.r.ReadString('\n')
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				c.t.Fatalf("the connection was not closed (lines %q)", lines)
			}
			break
		}
		lines = append(lines, strings.TrimSuffix(l, "\r\n"))
	}
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		c.t.Fatal("the session did not end")
	}
	return lines
}

func contains(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// testTLS returns a server config with a certificate made now for testHost, and a client config that trusts it.
func testTLS(t *testing.T) (server, clientCfg *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: testHost},
		DNSNames:     []string{testHost},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	server = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}}}
	clientCfg = &tls.Config{RootCAs: pool, ServerName: testHost}
	return server, clientCfg
}
