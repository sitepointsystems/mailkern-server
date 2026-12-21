package smtpd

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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testHost = "mx.example.com"

// testConfig is the default config without the delays, so tests run fast; a test sets what it checks.
func testConfig() Config {
	c := DefaultConfig(testHost)
	c.GreetingDelay = 0
	c.TarpitDelay = 0
	c.ErrorsBeforeTarpit = 100
	c.MaxErrors = 100
	return c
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

// fakeRecipients: in example.com, known@ and other@ exist; later.example.com cannot be checked now; unchecked.example.net
// cannot be checked and was not seen as ours lately (#1553); every other domain is not local.
type fakeRecipients struct{}

func (fakeRecipients) Lookup(_ context.Context, p Path) RecipientVerdict {
	switch {
	case p.Domain == "later.example.com":
		return RecipientTempFail
	case p.Domain == "unchecked.example.net":
		return RecipientUnreachable
	case p.Domain != "example.com":
		return RecipientNotLocal
	case p.Local == "known" || p.Local == "other":
		return RecipientAccept
	}
	return RecipientUnknown
}

// fakeDeliverer keeps what it is given.
type fakeDeliverer struct {
	mu        sync.Mutex
	opened    int
	committed int
	aborted   int
	envs      []*Envelope
	messages  [][]byte
	openErr   error
	commitErr error
	panicText string
	written   int
	readable  bool // its deliveries give back what was written (Contents), as the spool's do
}

type fakeDelivery struct {
	f   *fakeDeliverer
	env *Envelope
	buf bytes.Buffer
}

func (f *fakeDeliverer) Open(_ context.Context, env *Envelope) (Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.panicText != "" {
		panic(f.panicText)
	}
	f.opened++
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.readable {
		return readableDelivery{&fakeDelivery{f: f, env: env}}, nil
	}
	return &fakeDelivery{f: f, env: env}, nil
}

type readableDelivery struct{ *fakeDelivery }

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

func (d readableDelivery) Contents() (io.ReaderAt, int64, io.Closer, error) {
	b := bytes.Clone(d.buf.Bytes())
	return bytes.NewReader(b), int64(len(b)), nopCloser{}, nil
}

func (d *fakeDelivery) Write(p []byte) (int, error) {
	d.f.mu.Lock()
	d.f.written += len(p)
	d.f.mu.Unlock()
	return d.buf.Write(p)
}

func (d *fakeDelivery) Commit(context.Context) error {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	if d.f.commitErr != nil {
		return d.f.commitErr
	}
	d.f.committed++
	d.f.envs = append(d.f.envs, d.env)
	d.f.messages = append(d.f.messages, bytes.Clone(d.buf.Bytes()))
	return nil
}

func (d *fakeDelivery) Abort() {
	d.f.mu.Lock()
	d.f.aborted++
	d.f.mu.Unlock()
}

func (f *fakeDeliverer) counts() (opened, committed, aborted int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened, f.committed, f.aborted
}

// newTestServer makes a server; change edits the config first.
func newTestServer(t *testing.T, change func(*Config), rec Recipients, del Deliverer) (*Server, *syncBuffer) {
	t.Helper()
	cfg := testConfig()
	if change != nil {
		change(&cfg)
	}
	if rec == nil {
		rec = fakeRecipients{}
	}
	if del == nil {
		del = &fakeDeliverer{}
	}
	logs := &syncBuffer{}
	srv, err := New(cfg, rec, del, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return srv, logs
}

// client is a scripted SMTP client.
type client struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	done chan struct{}
}

// pipe runs a session over net.Pipe and returns its client, without reading the greeting.
func pipe(t *testing.T, srv *Server) *client {
	t.Helper()
	return pipeCtx(t, context.Background(), srv)
}

func pipeCtx(t *testing.T, ctx context.Context, srv *Server) *client {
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

// greeted is pipe plus the greeting.
func greeted(t *testing.T, srv *Server) *client {
	t.Helper()
	c := pipe(t, srv)
	c.expect(220, testHost+" ESMTP")
	return c
}

// ehlo is greeted plus EHLO.
func ehlo(t *testing.T, srv *Server) *client {
	t.Helper()
	c := greeted(t, srv)
	c.cmd("EHLO client.example.org", 250)
	return c
}

func (c *client) send(s string) {
	c.t.Helper()
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c.conn, s); err != nil {
		c.t.Fatalf("send %q: %v", truncate(s), err)
	}
}

// reply reads one reply, all its lines, and returns its code and its text (lines joined with \n, codes
// removed).
func (c *client) reply() (int, string) {
	c.t.Helper()
	code, text, err := c.tryReply(5 * time.Second)
	if err != nil {
		c.t.Fatalf("reading a reply: %v", err)
	}
	return code, text
}

func (c *client) tryReply(wait time.Duration) (int, string, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(wait))
	var lines []string
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return 0, strings.Join(lines, "\n"), err
		}
		if !strings.HasSuffix(line, "\r\n") || len(line) < 6 {
			return 0, line, errors.New("malformed reply line " + strconv.Quote(line))
		}
		line = strings.TrimSuffix(line, "\r\n")
		code, err := strconv.Atoi(line[:3])
		if err != nil {
			return 0, line, err
		}
		lines = append(lines, line[4:])
		if line[3] == ' ' {
			return code, strings.Join(lines, "\n"), nil
		}
		if line[3] != '-' {
			return 0, line, errors.New("malformed reply line " + strconv.Quote(line))
		}
	}
}

// expect reads a reply and checks its code and that its text has each of contains.
func (c *client) expect(code int, contains ...string) string {
	c.t.Helper()
	got, text := c.reply()
	if got != code {
		c.t.Fatalf("got %d %q, want %d", got, text, code)
	}
	for _, s := range contains {
		if !strings.Contains(text, s) {
			c.t.Fatalf("reply %d %q lacks %q", got, text, s)
		}
	}
	return text
}

// cmd sends one command line and expects its reply.
func (c *client) cmd(line string, code int, contains ...string) string {
	c.t.Helper()
	c.send(line + "\r\n")
	return c.expect(code, contains...)
}

// expectClosed checks that the server closes the connection without saying more.
func (c *client) expectClosed() {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := c.r.ReadString('\n')
	if err == nil {
		c.t.Fatalf("the connection is open; it said %q", line)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		c.t.Fatal("the connection was not closed")
	}
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		c.t.Fatal("the session did not end")
	}
}

func truncate(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

// testTLS returns a server config with a certificate made now for testHost, and a client config that
// trusts it.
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
