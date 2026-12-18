package imapd

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// sleeps replaces the server's waits with a record of them, so the tests do not wait.
type sleeps struct {
	mu sync.Mutex
	d  []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) {
	s.mu.Lock()
	s.d = append(s.d, d)
	s.mu.Unlock()
}

// of counts the recorded waits of exactly d.
func (s *sleeps) of(d time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, x := range s.d {
		if x == d {
			n++
		}
	}
	return n
}

func TestSessionsPerMailbox(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxConnectionsPerAccount = 2 })
	// A second listener (993 beside 143) shares the budget.
	other, err := New(srv.cfg, srv.auth, srv.store, slog.New(slog.NewJSONHandler(srv.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv.ShareLimits(other)
	srv2 := &testServer{Server: other, logs: srv.logs, store: srv.store, auth: srv.auth}

	a := loggedIn(t, srv)
	b := loggedIn(t, srv2)
	c, _ := greeted(t, srv)
	c.expect("LOGIN "+userOne+" "+passOne, "NO [LIMIT]")
	d, _ := greeted(t, srv2)
	d.expect("LOGIN "+strings.ToUpper(userOne)+" "+passOne, "NO [LIMIT]")
	d.ok("LOGIN " + userTwo + " " + passTwo) // another mailbox has its own count
	if n := srv.Counters()[CountAccountFull] + other.Counters()[CountAccountFull]; n != 2 {
		t.Fatalf("%d refusals counted", n)
	}

	// A session that ends gives its place back, whether it logged out or dropped.
	a.ok("LOGOUT")
	a.expectClosed()
	c.ok("LOGIN " + userOne + " " + passOne)
	_ = b.conn.Close()
	<-b.done
	e, _ := greeted(t, srv)
	e.ok("LOGIN " + userOne + " " + passOne)
	// A refused login does not hold a place either.
	f, _ := greeted(t, srv)
	f.expect("LOGIN "+userOne+" "+passOne, "NO [LIMIT]")
}

// Failed logins for one user name, from anywhere, slow down that name's next attempts; they never lock it.
func TestFailedLoginsPerAccount(t *testing.T) {
	const delay = 7 * time.Second
	srv := newTestServer(t, func(c *Config) {
		c.AuthFailuresPerAccount = 2
		c.AccountFailureDelay = delay
		c.MaxAuthFailures = 10
	})
	rec := &sleeps{}
	srv.sleep = rec.sleep

	c, _ := greeted(t, srv)
	c.expect("LOGIN "+userOne+" wrong-one", "NO [AUTHENTICATIONFAILED]")
	d, _ := greeted(t, srv) // another session, as from another address
	d.expect("LOGIN "+strings.ToUpper(userOne)+" wrong-two", "NO [AUTHENTICATIONFAILED]")
	if rec.of(delay) != 0 {
		t.Fatal("slowed down before the limit")
	}
	c.expect("LOGIN "+userTwo+" wrong", "NO [AUTHENTICATIONFAILED]")
	if rec.of(delay) != 0 {
		t.Fatal("another user name was slowed down")
	}
	c.ok("LOGIN " + userOne + " " + passOne) // the right password still works: no lock
	if rec.of(delay) != 1 || srv.Counters()[CountLoginsSlowed] != 1 {
		t.Fatalf("waits %v, counters %v", rec.d, srv.Counters())
	}
	e, _ := greeted(t, srv)
	e.send("x1 AUTHENTICATE PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00"+userOne+"\x00wrong")) + "\r\n")
	if l := e.line(); !strings.HasPrefix(l, "x1 NO [AUTHENTICATIONFAILED]") {
		t.Fatalf("%q", l)
	}
	if rec.of(delay) != 2 {
		t.Fatal("AUTHENTICATE is not slowed down as LOGIN is")
	}
	// The names are kept only as keyed hashes.
	srv.accountFails.mu.Lock()
	n := len(srv.accountFails.m)
	srv.accountFails.mu.Unlock()
	if n != 2 {
		t.Fatalf("%d names tracked", n)
	}
	if strings.Contains(srv.logs.String(), "wrong") {
		t.Fatal("a password reached the log")
	}
}

func TestAccountFailuresAreBounded(t *testing.T) {
	cfg := testConfig()
	cfg.TrackedSources, cfg.AuthFailuresPerAccount, cfg.AuthFailureWindow = 2, 1, time.Minute
	f := newAccountFailures(cfg)
	now := time.Now()
	f.fail("a@example.com", now)
	f.fail("b@example.com", now)
	f.fail("c@example.com", now) // the table is full: not counted
	if !f.slow("A@example.com", now) || f.slow("c@example.com", now) {
		t.Fatal("wrong counts")
	}
	later := now.Add(time.Minute)
	if f.slow("a@example.com", later) {
		t.Fatal("the window did not end")
	}
	f.fail("c@example.com", later) // ended windows make room
	if !f.slow("c@example.com", later) {
		t.Fatal("no room was made")
	}
}

// A session sending commands faster than the rate waits; it is not refused.
func TestCommandRate(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.CommandsPerSecond, c.CommandBurst = 2, 3 })
	clock := time.Now() // the clock stands still, so every wait is a whole command's
	srv.now = func() time.Time { return clock }
	rec := &sleeps{}
	srv.sleep = rec.sleep
	c := loggedIn(t, srv) // one command
	c.ok("NOOP")
	c.ok("NOOP")
	if len(rec.d) != 0 {
		t.Fatalf("the burst was slowed down: %v", rec.d)
	}
	c.ok("NOOP")
	c.ok("NOOP")
	if rec.of(500*time.Millisecond) != 2 || srv.Counters()[CountThrottled] != 2 {
		t.Fatalf("waits %v, counters %v", rec.d, srv.Counters())
	}
	if strings.Count(srv.logs.String(), "imap session slowed down") != 1 {
		t.Fatal("the slow-down is not logged once")
	}
	// APPEND counts as a command too.
	c.send("x1 APPEND INBOX {5+}\r\nhello\r\n")
	if l := c.line(); !strings.HasPrefix(l, "x1 OK") {
		t.Fatalf("%q", l)
	}
	if srv.Counters()[CountThrottled] != 3 {
		t.Fatal("APPEND was not counted")
	}
}

// The bucket fills again with time, up to the burst.
func TestCommandRateRefills(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.CommandsPerSecond, c.CommandBurst = 10, 2 })
	clock := time.Now()
	srv.now = func() time.Time { return clock }
	rec := &sleeps{}
	srv.sleep = rec.sleep
	s := &session{srv: srv.Server, ctx: context.Background()}
	s.throttle()
	s.throttle()
	if len(rec.d) != 0 {
		t.Fatal("the burst was slowed down")
	}
	clock = clock.Add(time.Hour) // a long pause fills the bucket to the burst, no more
	s.throttle()
	s.throttle()
	s.throttle()
	if len(rec.d) != 1 || rec.d[0] != 100*time.Millisecond {
		t.Fatalf("%v", rec.d)
	}
}

// Under IDLE the server says something now and then, so NAT and firewalls behind the client keep the line.
func TestIdleKeepalive(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.IdleKeepalive = 30 * time.Millisecond })
	c := loggedIn(t, srv)
	c.send("i1 IDLE\r\n")
	c.line()
	for i := 0; i < 2; i++ {
		if l := c.line(); l != "* OK Still here" {
			t.Fatalf("%q", l)
		}
	}
	c.send("DONE\r\n")
	if _, st := c.until("i1"); st != "OK IDLE terminated" {
		t.Fatalf("%q", st)
	}
}

func TestNewLimitsAreChecked(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"sessions per mailbox 0":    func(c *Config) { c.MaxConnectionsPerAccount = 0 },
		"sessions per mailbox over": func(c *Config) { c.MaxConnectionsPerAccount = 201 },
		"account failures over":     func(c *Config) { c.AuthFailuresPerAccount = 1001 },
		"account delay over":        func(c *Config) { c.AccountFailureDelay = 2 * time.Minute },
		"rate 0":                    func(c *Config) { c.CommandsPerSecond = 0 },
		"burst over":                func(c *Config) { c.CommandBurst = 10001 },
		"keepalive over":            func(c *Config) { c.IdleKeepalive = 30 * time.Minute },
	} {
		cfg := testConfig()
		change(&cfg)
		if cfg.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	cfg := testConfig()
	cfg.AccountFailureDelay = 0 // no slow-down is allowed
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}
