package smtpd

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// listen runs srv on a loopback listener until the test ends.
func listen(t *testing.T, srv *Server) (addr string, stop func() error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ctx, ln) }()
	var once sync.Once
	var result error
	stop = func() error {
		once.Do(func() {
			cancel()
			select {
			case result = <-errc:
			case <-time.After(ShutdownTimeout + 5*time.Second):
				t.Error("Serve did not return")
			}
		})
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return ln.Addr().String(), stop
}

// dial connects a scripted client over TCP.
func dial(t *testing.T, addr string) *client {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := &client{t: t, conn: conn, r: bufio.NewReader(conn), done: make(chan struct{})}
	close(c.done) // the session runs in the server; only the connection is ours
	return c
}

func TestAWholeSessionOverALoopbackListener(t *testing.T) {
	del := &fakeDeliverer{}
	srv, logs := newTestServer(t, nil, nil, del)
	addr, stop := listen(t, srv)
	c := dial(t, addr)
	c.expect(220, testHost)
	c.cmd("EHLO client.example.org", 250, "PIPELINING")
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: over TCP\r\n\r\nhello\r\n.\r\n")
	c.expect(250, "queued as tr_")
	c.cmd("QUIT", 221)
	c.expectClosed()
	if err := stop(); err != nil {
		t.Fatalf("Serve returned %v after the shutdown", err)
	}
	if !del.envs[0].Remote.Addr().IsLoopback() {
		t.Fatalf("the envelope's remote address is %v", del.envs[0].Remote)
	}
	if !strings.Contains(logs.String(), `"remote_ip":"127.0.0.1"`) {
		t.Fatalf("the log lacks the remote address:\n%s", logs.String())
	}
}

func TestConnectionsOverTheTotalAreRefusedWith421(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.MaxConnections = 2 }, nil, nil)
	addr, _ := listen(t, srv)
	first, second := dial(t, addr), dial(t, addr)
	first.expect(220)
	second.expect(220)
	third := dial(t, addr)
	third.expect(421, "4.7.0", "Too many connections", "(trace tr_")
	third.expectClosed()
	first.cmd("QUIT", 221)
	first.expectClosed()
	waitFor(t, func() bool { return activeSessions(srv) == 1 })
	dial(t, addr).expect(220)
	if srv.Counters()[CountRefusedTotal] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestConnectionsPerSourceAndTheRatePerSourceAreLimited(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	srv, _ := newTestServer(t, func(c *Config) {
		c.MaxConnectionsPerSource = 2
		c.ConnectionsPerMinute = 3
	}, nil, nil)
	srv.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	addr, _ := listen(t, srv)

	a, b := dial(t, addr), dial(t, addr)
	a.expect(220)
	b.expect(220)
	over := dial(t, addr)
	over.expect(421, "Too many connections")
	over.expectClosed()

	a.cmd("QUIT", 221)
	a.expectClosed()
	waitFor(t, func() bool { return activeSessions(srv) == 1 })
	c := dial(t, addr) // the third in this minute
	c.expect(220)
	c.cmd("QUIT", 221)
	c.expectClosed()
	waitFor(t, func() bool { return activeSessions(srv) == 1 })
	fast := dial(t, addr) // the fourth in this minute
	fast.expect(421)
	fast.expectClosed()

	mu.Lock()
	now = now.Add(time.Minute)
	mu.Unlock()
	dial(t, addr).expect(220)

	counts := srv.Counters()
	if counts[CountRefusedPerSource] != 1 || counts[CountRefusedRate] != 1 {
		t.Fatalf("counters: %v", counts)
	}
}

func TestAShutdownTellsOpenSessions421AndServeReturns(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	addr, stop := listen(t, srv)
	c := dial(t, addr)
	c.expect(220)
	c.cmd("EHLO client.example.org", 250)
	done := make(chan error, 1)
	go func() { done <- stop() }()
	c.expect(421, "4.3.2")
	c.expectClosed()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(ShutdownTimeout):
		t.Fatal("Serve did not return")
	}
	if _, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		t.Fatal("the listener is still open")
	}
}

func TestServeReturnsTheErrorOfAListenerClosedUnderIt(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(context.Background(), ln) }()
	_ = ln.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("Serve returned nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func TestSourceKeysCountIPv4AddressesAndIPv6Slash64s(t *testing.T) {
	cases := []struct {
		addr string
		key  string
	}{
		{"192.0.2.7:25", "192.0.2.7/32"},
		{"[::ffff:192.0.2.7]:25", "192.0.2.7/32"},
		{"[2001:db8:1:2:aaaa::1]:25", "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:bbbb::9]:25", "2001:db8:1:2::/64"},
	}
	for _, c := range cases {
		key, ap, ok := sourceKey(net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.addr)))
		if !ok || key.String() != c.key || ap.Port() != 25 {
			t.Fatalf("%s: %v %v %v", c.addr, key, ap, ok)
		}
	}
	if _, _, ok := sourceKey(pipeAddr{}); ok {
		t.Fatal("an address without an IP gave a key")
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func TestTheSourceTableIsBounded(t *testing.T) {
	cfg := testConfig()
	cfg.TrackedSources = 2
	cfg.ConnectionsPerMinute = 100
	s := newSources(cfg)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	a, b, c := netip.MustParsePrefix("192.0.2.1/32"), netip.MustParsePrefix("192.0.2.2/32"), netip.MustParsePrefix("192.0.2.3/32")
	if s.admit(a, now) != "" || s.admit(b, now) != "" {
		t.Fatal("the first two sources were refused")
	}
	if got := s.admit(c, now); got != CountRefusedSourcesFull {
		t.Fatalf("a third source in a full table: %q", got)
	}
	s.release(a)
	if got := s.admit(c, now.Add(30*time.Second)); got != CountRefusedSourcesFull {
		t.Fatalf("a source was forgotten inside its minute: %q", got)
	}
	if got := s.admit(c, now.Add(time.Minute)); got != "" {
		t.Fatalf("an idle source past its minute was not forgotten: %q", got)
	}
	if s.len() != 2 {
		t.Fatalf("%d sources tracked", s.len())
	}
}

func TestTheConfigHasCeilings(t *testing.T) {
	if err := DefaultConfig(testHost).Validate(); err != nil {
		t.Fatalf("the defaults: %v", err)
	}
	if err := Ceilings.withHost().Validate(); err != nil {
		t.Fatalf("the ceilings themselves: %v", err)
	}
	for name, change := range map[string]func(*Config){
		"no hostname":                 func(c *Config) { c.Hostname = "" },
		"a hostname with a space":     func(c *Config) { c.Hostname = "mx example.com" },
		"connections over":            func(c *Config) { c.MaxConnections = 2001 },
		"connections zero":            func(c *Config) { c.MaxConnections = 0 },
		"per source over":             func(c *Config) { c.MaxConnectionsPerSource = 101 },
		"rate over":                   func(c *Config) { c.ConnectionsPerMinute = 601 },
		"sources over":                func(c *Config) { c.TrackedSources = 1<<20 + 1 },
		"commands over":               func(c *Config) { c.MaxCommands = 10001 },
		"messages over":               func(c *Config) { c.MaxMessages = 1001 },
		"recipients per message over": func(c *Config) { c.MaxRecipientsPerMessage = 1001 },
		"recipients per session over": func(c *Config) { c.MaxRecipientsPerSession = 10001 },
		"size over 50 MiB":            func(c *Config) { c.MaxMessageSize = 50<<20 + 1 },
		"size negative":               func(c *Config) { c.MaxMessageSize = -1 },
		"greeting delay over":         func(c *Config) { c.GreetingDelay = 31 * time.Second },
		"greeting delay negative":     func(c *Config) { c.GreetingDelay = -time.Second },
		"idle over":                   func(c *Config) { c.IdleTimeout = 31 * time.Minute },
		"idle zero":                   func(c *Config) { c.IdleTimeout = 0 },
		"data over":                   func(c *Config) { c.DataTimeout = 31 * time.Minute },
		"session over":                func(c *Config) { c.SessionTimeout = 2*time.Hour + 1 },
		"tarpit after over":           func(c *Config) { c.ErrorsBeforeTarpit = 101 },
		"tarpit delay over":           func(c *Config) { c.TarpitDelay = 31 * time.Second },
		"errors over":                 func(c *Config) { c.MaxErrors = 101 },
		"errors zero":                 func(c *Config) { c.MaxErrors = 0 },
	} {
		cfg := DefaultConfig(testHost)
		change(&cfg)
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if _, err := New(cfg, fakeRecipients{}, &fakeDeliverer{}, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
			t.Fatalf("%s: New accepted it", name)
		}
	}
	if _, err := New(DefaultConfig(testHost), nil, &fakeDeliverer{}, slog.Default()); err == nil {
		t.Fatal("New without Recipients")
	}
}

func (c Config) withHost() Config {
	c.Hostname = testHost
	return c
}

func activeSessions(srv *Server) int {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return len(srv.active)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
