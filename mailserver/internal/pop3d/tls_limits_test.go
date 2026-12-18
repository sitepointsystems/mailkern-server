package pop3d

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// TOP sends the header section, the blank line and n body lines, byte-stuffed; it does not mark the message
// seen. RETR does, and keeps the flags an IMAP session set meanwhile.
func TestTopAndSeen(t *testing.T) {
	ts := newTestServer(t, false, nil)
	msgs := ts.deliver(t, mbOne, testBodies...)
	h, err := ts.store.Open(mbOne)
	if err != nil {
		t.Fatal(err)
	}
	c := ts.dial(t)
	c.login(userOne, passOne)
	c.do("TOP 2 0", "+OK Top of message 2 follows")
	if got := string(c.body()); got != "From: b@example.org\r\nSubject: two\r\n\r\n" {
		t.Fatalf("%q", got)
	}
	c.do("TOP 2 2", "+OK")
	if got := string(c.body()); got != "From: b@example.org\r\nSubject: two\r\n\r\n.\r\n..two dots\r\n" {
		t.Fatalf("%q", got)
	}
	c.do("TOP 3 99", "+OK")
	if got := string(c.body()); got != wantBodies[2] {
		t.Fatalf("%q", got)
	}
	c.do("TOP 9 1", "-ERR No message 9")
	c.do("TOP 1 x", "-ERR TOP takes")
	c.do("TOP 1 1 1", "-ERR TOP takes")
	for _, m := range ts.inbox(t, mbOne) {
		if m.Flags&store.FlagSeen != 0 {
			t.Fatal("TOP marked a message seen")
		}
	}
	// Flagged over IMAP after the POP3 login; RETR adds \Seen and keeps it.
	if _, err := h.SetFlags(h.Inbox(), msgs[0].UID, store.FlagFlagged, nil); err != nil {
		t.Fatal(err)
	}
	c.do("RETR 1", "+OK")
	c.body()
	if got := ts.inbox(t, mbOne)[0].Flags; got != store.FlagSeen|store.FlagFlagged {
		t.Fatalf("flags %v", got)
	}
	c.do("QUIT", "+OK")
	if cs := ts.Counters(); cs[CountTop] != 3 || cs[CountRetrieved] != 1 {
		t.Fatalf("%v", cs)
	}
}

// Port 110: USER waits for STLS; after it, CAPA lists USER and no STLS, and the login works.
func TestSTLS(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.TLS, c.InsecureAuth = testTLS, false })
	ts.deliver(t, mbOne, testBodies[0])
	c := ts.dial(t)
	c.do("CAPA", "+OK")
	if capa := strings.Join(c.lines(), " "); !strings.HasPrefix(capa, "STLS TOP UIDL") {
		t.Fatalf("%q", capa)
	}
	c.do("USER "+userOne, "-ERR [AUTH] Send STLS first")
	c.do("STLS now", "-ERR STLS takes no arguments")
	c.do("STLS", "+OK Begin TLS negotiation")
	tc := tls.Client(c.conn, &tls.Config{RootCAs: ts.roots, ServerName: testHost, MinVersion: tls.VersionTLS12})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	c.conn, c.br = tc, newReader(tc)
	c.do("CAPA", "+OK")
	if capa := strings.Join(c.lines(), " "); !strings.HasPrefix(capa, "USER TOP UIDL") {
		t.Fatalf("%q", capa)
	}
	c.do("STLS", "-ERR STLS is not available")
	c.login(userOne, passOne)
	c.do("STLS", "-ERR Already logged in")
	c.do("RETR 1", "+OK")
	if got := string(c.body()); got != testBodies[0] {
		t.Fatalf("%q", got)
	}
	c.do("QUIT", "+OK")
	if ts.Counters()[CountLoginNeedsTLS] != 1 {
		t.Fatalf("%v", ts.Counters())
	}
}

// A command sent with STLS, before the handshake, could have been injected in clear text: the session ends.
func TestPipelinedSTLSEndsTheSession(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.TLS = testTLS })
	c := ts.dial(t)
	if _, err := c.conn.Write([]byte("STLS\r\nUSER " + userOne + "\r\n")); err != nil {
		t.Fatal(err)
	}
	c.expect("+OK Begin TLS negotiation")
	if !c.closed() {
		t.Fatal("still open")
	}
	if ts.Counters()[CountPipelinedSTLS] != 1 {
		t.Fatalf("%v", ts.Counters())
	}
}

// Port 995: TLS from the first byte; no STLS. A client that does not speak TLS is dropped, and a refused
// connection is closed without a word, since the client waits for a handshake.
func TestImplicitTLS(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) {
		c.TLS, c.ImplicitTLS, c.InsecureAuth, c.MaxConnections = testTLS, true, false, 1
	})
	ts.deliver(t, mbOne, testBodies[0])
	plain, err := net.Dial("tcp", ts.addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = plain.Write([]byte("CAPA\r\n"))
	_ = plain.SetReadDeadline(time.Now().Add(ioTimeout))
	if b, _ := io.ReadAll(plain); strings.Contains(string(b), "+OK") {
		t.Fatalf("answered in clear text: %q", b)
	}
	plain.Close()
	waitFor(t, func() bool { return sessionsOpen(ts) == 0 })

	c := ts.dialTLS(t)
	c.do("CAPA", "+OK")
	if capa := strings.Join(c.lines(), " "); !strings.HasPrefix(capa, "USER TOP") || strings.Contains(capa, "STLS") {
		t.Fatalf("%q", capa)
	}
	c.login(userOne, passOne)
	refused, err := net.Dial("tcp", ts.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer refused.Close()
	_ = refused.SetReadDeadline(time.Now().Add(ioTimeout))
	if b, _ := io.ReadAll(refused); len(b) != 0 {
		t.Fatalf("wrote %q to a refused TLS client", b)
	}
	c.do("QUIT", "+OK")
	if cs := ts.Counters(); cs[CountTLSHandshakeFailed] != 1 || cs[CountRefusedTotal] != 1 {
		t.Fatalf("%v", cs)
	}
}

// Connections at once and per minute from one source.
func TestConnectionsPerSource(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.MaxConnectionsPerSource = 2 })
	ts.dial(t)
	ts.dial(t)
	conn, err := net.Dial("tcp", ts.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	(&client{t: t, conn: conn, br: newReader(conn)}).expect("-ERR [SYS/TEMP] Too many connections")

	rate := newTestServer(t, false, func(c *Config) { c.ConnectionsPerMinute = 2 })
	for range 2 {
		rate.dial(t).do("QUIT", "+OK")
	}
	conn, err = net.Dial("tcp", rate.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	(&client{t: t, conn: conn, br: newReader(conn)}).expect("-ERR [SYS/TEMP] Too many connections")
	if ts.Counters()[CountRefusedPerSource] != 1 || rate.Counters()[CountRefusedRate] != 1 {
		t.Fatalf("%v %v", ts.Counters(), rate.Counters())
	}
}

// Past AuthFailuresPerSource, logins from that source are refused unchecked, even with the right password, on
// a new connection too.
func TestFailedLoginsPerSource(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.AuthFailuresPerSource = 2 })
	c := ts.dial(t)
	for range 2 {
		c.do("USER "+userOne, "+OK")
		c.do("PASS wrong", "-ERR [AUTH] Authentication failed")
	}
	c.do("USER "+userOne, "+OK")
	c.do("PASS "+passOne, "-ERR [SYS/TEMP] Too many failed logins from your address")
	c = ts.dial(t)
	c.do("USER "+userTwo, "+OK")
	c.do("PASS "+passTwo, "-ERR [SYS/TEMP] Too many failed logins")
	if cs := ts.Counters(); cs[CountLoginsBlocked] != 2 || cs[CountLoggedIn] != 0 {
		t.Fatalf("%v", cs)
	}
}

// Past AuthFailuresPerAccount, each login for that name waits first, from any source; the right password still
// logs in (a slow-down, never a lock).
func TestFailedLoginsPerAccount(t *testing.T) {
	var mu sync.Mutex
	var waits []time.Duration
	ts := newTestServerWith(t, false, func(c *Config) {
		c.AuthFailuresPerAccount, c.AccountFailureDelay, c.MaxAuthFailures = 2, 30*time.Second, 5
	}, func(s *Server) {
		s.sleep = func(_ context.Context, d time.Duration) {
			mu.Lock()
			waits = append(waits, d)
			mu.Unlock()
		}
	})
	c := ts.dial(t)
	for range 2 {
		c.do("USER "+strings.ToUpper(userOne), "+OK")
		c.do("PASS wrong", "-ERR [AUTH]")
	}
	c = ts.dial(t)
	c.login(userOne, passOne)
	mu.Lock()
	defer mu.Unlock()
	if ts.Counters()[CountLoginsSlowed] != 1 || len(waits) != 3 || waits[2] != 30*time.Second {
		t.Fatalf("%v %v", ts.Counters(), waits)
	}
}

// A burst past CommandBurst is slowed down, not refused.
func TestCommandRate(t *testing.T) {
	ts := newTestServerWith(t, false, func(c *Config) { c.CommandBurst, c.CommandsPerSecond = 3, 1 }, func(s *Server) {
		s.sleep = func(context.Context, time.Duration) {}
	})
	c := ts.dial(t)
	c.login(userOne, passOne)
	for range 5 {
		c.do("NOOP", "+OK")
	}
	if ts.Counters()[CountThrottled] == 0 {
		t.Fatalf("%v", ts.Counters())
	}
}

// 110 and 995 share the failed logins and the mailbox locks.
func TestShareLimits(t *testing.T) {
	log := newLog(&syncBuffer{})
	a, err := New(DefaultConfig(testHost), fakeAuth{}, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(DefaultConfig(testHost), fakeAuth{}, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	a.ShareLimits(b)
	if a.failures != b.failures || a.accountFails != b.accountFails || a.locks != b.locks || a.sources == b.sources {
		t.Fatal("not shared")
	}
	if !a.locks.take(mbOne) || b.locks.take(mbOne) {
		t.Fatal("the lock is not shared")
	}
}
