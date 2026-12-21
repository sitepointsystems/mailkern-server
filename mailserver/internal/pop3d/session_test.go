package pop3d

import (
	"context"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Three messages: a plain one, one with lines starting with "." (stuffed on the wire), and one that does not end
// in CRLF and has a bare LF (sent as CRLF).
var testBodies = []string{
	"From: a@example.org\r\nSubject: one\r\n\r\nHello.\r\n",
	"From: b@example.org\r\nSubject: two\r\n\r\n.\r\n..two dots\r\n.hidden\r\nend\r\n",
	"From: c@example.org\r\nSubject: three\r\n\r\nbare\nline without an end",
}

var wantBodies = []string{
	testBodies[0],
	testBodies[1],
	"From: c@example.org\r\nSubject: three\r\n\r\nbare\r\nline without an end\r\n",
}

// The whole round: log in, see the maildrop, read every message, delete one, and QUIT removes it from the store;
// the next session sees the rest under the same unique ids.
func TestRetrieveAndDelete(t *testing.T) {
	ts := newTestServer(t, false, nil)
	msgs := ts.deliver(t, mbOne, testBodies...)
	var total int64
	for _, m := range msgs {
		total += m.Size
	}
	c := ts.dial(t)
	if got := c.login(userOne, passOne); got != "+OK Logged in; 3 messages ("+strconv.FormatInt(total, 10)+" octets)" {
		t.Fatal(got)
	}
	c.do("STAT", "+OK 3 "+strconv.FormatInt(total, 10))
	c.do("LIST", "+OK 3 messages")
	list := c.lines()
	if len(list) != 3 || list[1] != "2 "+strconv.FormatInt(msgs[1].Size, 10) {
		t.Fatalf("%q", list)
	}
	c.do("LIST 2", "+OK 2 "+strconv.FormatInt(msgs[1].Size, 10))
	c.do("UIDL", "+OK")
	uidl := c.lines()
	for i, m := range msgs {
		if uidl[i] != strconv.Itoa(i+1)+" "+m.Blob {
			t.Fatalf("%q", uidl)
		}
	}
	c.do("UIDL 3", "+OK 3 "+msgs[2].Blob)
	for i := range msgs {
		c.do("RETR "+strconv.Itoa(i+1), "+OK "+strconv.FormatInt(msgs[i].Size, 10)+" octets")
		if got := string(c.body()); got != wantBodies[i] {
			t.Fatalf("message %d: %q", i+1, got)
		}
	}
	c.do("dele 2", "+OK Message 2 deleted")
	c.do("DELE 2", "-ERR Message 2 is deleted")
	c.do("RETR 2", "-ERR Message 2 is deleted")
	c.do("LIST 2", "-ERR")
	c.do("UIDL 2", "-ERR")
	c.do("STAT", "+OK 2 "+strconv.FormatInt(total-msgs[1].Size, 10))
	c.do("LIST", "+OK 2 messages")
	if list := c.lines(); len(list) != 2 || !strings.HasPrefix(list[1], "3 ") {
		t.Fatalf("numbers must not move after DELE: %q", list)
	}
	if len(ts.inbox(t, mbOne)) != 3 {
		t.Fatal("DELE removed the message before QUIT")
	}
	c.do("QUIT", "+OK "+testHost+" Mailkern POP3 signing off (2 messages left)")
	if !c.closed() {
		t.Fatal("still open after QUIT")
	}
	left := ts.inbox(t, mbOne)
	if len(left) != 2 || left[0].Blob != msgs[0].Blob || left[1].Blob != msgs[2].Blob {
		t.Fatalf("%+v", left)
	}

	c = ts.dial(t)
	c.login(userOne, passOne)
	c.do("UIDL", "+OK")
	if uidl := c.lines(); len(uidl) != 2 || uidl[0] != "1 "+msgs[0].Blob || uidl[1] != "2 "+msgs[2].Blob {
		t.Fatalf("%q", uidl)
	}
	c.do("QUIT", "+OK")
	if n := ts.Counters()[CountDeleted]; n != 1 {
		t.Fatalf("deleted %d", n)
	}
	if strings.Contains(ts.logs.String(), passOne) {
		t.Fatal("the password is in the log")
	}
}

// RSET unmarks; a session that ends without QUIT deletes nothing.
func TestOnlyQuitDeletes(t *testing.T) {
	ts := newTestServer(t, false, nil)
	ts.deliver(t, mbOne, testBodies...)
	c := ts.dial(t)
	c.login(userOne, passOne)
	c.do("DELE 1", "+OK")
	c.do("DELE 3", "+OK")
	c.do("RSET", "+OK Maildrop has 3 messages")
	c.do("RETR 1", "+OK")
	c.body()
	c.do("DELE 1", "+OK")
	c.do("NOOP", "+OK")
	_ = c.conn.Close()
	waitFor(t, func() bool { return ts.Counters()[CountLoggedIn] == 1 && sessionsOpen(ts) == 0 })
	if n := len(ts.inbox(t, mbOne)); n != 3 {
		t.Fatalf("%d messages left after a dropped session", n)
	}
	// QUIT before a login deletes nothing either and is answered.
	c = ts.dial(t)
	c.do("QUIT", "+OK "+testHost+" Mailkern POP3 signing off")
}

// An empty maildrop and an empty listing.
func TestEmptyMaildrop(t *testing.T) {
	ts := newTestServer(t, false, nil)
	c := ts.dial(t)
	c.login(userTwo, passTwo)
	c.do("STAT", "+OK 0 0")
	c.do("LIST", "+OK 0 messages (0 octets)")
	if l := c.lines(); l != nil {
		t.Fatalf("%q", l)
	}
	c.do("RETR 1", "-ERR No message 1")
	c.do("QUIT", "+OK")
}

// Without TLS no password is taken: USER is refused, so the client never sends PASS, and CAPA does not list
// USER. Over TLS the same login works.
func TestLoginOnlyOverTLS(t *testing.T) {
	plain := newTestServer(t, false, func(c *Config) { c.InsecureAuth = false })
	plain.deliver(t, mbOne, testBodies[0])
	c := plain.dial(t)
	c.do("CAPA", "+OK")
	if capa := c.lines(); strings.Contains(strings.Join(capa, " "), "USER") || !strings.Contains(strings.Join(capa, " "), "UIDL") {
		t.Fatalf("%q", capa)
	}
	c.do("USER "+userOne, "-ERR [AUTH] Log in over TLS only")
	c.do("PASS "+passOne, "-ERR Send USER first")
	if plain.Counters()[CountLoginNeedsTLS] != 1 || plain.Counters()[CountLoggedIn] != 0 {
		t.Fatalf("%v", plain.Counters())
	}

	secure := newTestServer(t, true, func(c *Config) { c.InsecureAuth = false })
	secure.deliver(t, mbOne, testBodies[0])
	c = secure.dialTLS(t)
	c.do("CAPA", "+OK")
	if capa := c.lines(); capa[0] != "USER" {
		t.Fatalf("%q", capa)
	}
	c.login(userOne, passOne)
	c.do("RETR 1", "+OK")
	if got := string(c.body()); got != testBodies[0] {
		t.Fatalf("%q", got)
	}
	c.do("CAPA", "+OK")
	if capa := c.lines(); capa[0] == "USER" {
		t.Fatalf("USER after the login: %q", capa)
	}
	c.do("QUIT", "+OK")
}

// Failed logins wait, are not logged with the name or password, and end the session after MaxAuthFailures; a
// mailbox that may not log in and a check that cannot be made are answered apart.
func TestLogins(t *testing.T) {
	ts := newTestServer(t, false, nil)
	c := ts.dial(t)
	c.do("PASS "+passOne, "-ERR Send USER first")
	c.do("USER "+userPaused, "+OK")
	c.do("PASS "+passOne, "-ERR [AUTH] This mailbox may not log in now")
	c.do("USER "+userDown, "+OK")
	c.do("PASS x", "-ERR [SYS/TEMP] Logins cannot be checked now")
	c.do("USER "+userOne, "+OK")
	c.do("STAT", "-ERR Log in first")
	c.do("PASS "+passOne, "-ERR Send USER first") // anything between USER and PASS cancels USER
	c.do("USER", "-ERR USER takes one address")
	c.do("USER a b", "-ERR USER takes one address")
	c.do("USER "+strings.Repeat("a", maxUsername+1), "-ERR USER takes one address")
	for i := 0; i < 3; i++ {
		c.do("USER "+userOne, "+OK")
		c.do("PASS wrong-password-"+strconv.Itoa(i), "-ERR [AUTH] Authentication failed")
	}
	c.expect("-ERR Too many failed logins")
	if !c.closed() {
		t.Fatal("still open after too many failed logins")
	}
	cs := ts.Counters()
	if cs[CountLoginFailed] != 3 || cs[CountTooManyAuthFails] != 1 || cs[CountLoginRefused] != 1 || cs[CountLoginUnavailable] != 1 {
		t.Fatalf("%v", cs)
	}
	waitFor(t, func() bool { return strings.Contains(ts.logs.String(), "pop3 session ended") })
	if logs := ts.logs.String(); strings.Contains(logs, "wrong-password") || strings.Contains(logs, passOne) || !strings.Contains(logs, "pop3 login failed") {
		t.Fatal(logs)
	}
	// The ban tool's fixed shape (#1689 S1), the same on smtp, imap and pop3.
	if logs := ts.logs.String(); !regexp.MustCompile(`"msg":"pop3 login failed","trace_id":"[^"]+","remote_ip":"[0-9a-fA-F.:]+","attempt":3[,}]`).MatchString(logs) {
		t.Fatalf("the failed login line is not in the ban tool's shape: %s", logs)
	}

	// The longest password fits on a line (a longer one makes the line too long).
	c = ts.dial(t)
	c.do("USER "+userOne, "+OK")
	c.do("PASS "+strings.Repeat("p", maxPassword), "-ERR [AUTH] Authentication failed")
	// The password is the rest of the line, spaces and all (passOne has them).
	c.login(userOne, passOne)
	c.do("USER "+userOne, "-ERR Already logged in")
	c.do("QUIT", "+OK")
}

// A second POP3 session for the same mailbox waits until the first one ends; another mailbox is not held up.
func TestOneSessionPerMailbox(t *testing.T) {
	ts := newTestServer(t, false, nil)
	first := ts.dial(t)
	first.login(userOne, passOne)
	second := ts.dial(t)
	second.do("USER "+userOne, "+OK")
	second.do("PASS "+passOne, "-ERR [IN-USE]")
	other := ts.dial(t)
	other.login(userTwo, passTwo)
	first.do("QUIT", "+OK")
	first.closed()
	waitFor(t, func() bool { return sessionsOpen(ts) == 2 })
	second.login(userOne, passOne)
	if ts.Counters()[CountLoginInUse] != 1 {
		t.Fatalf("%v", ts.Counters())
	}
}

// A client may log in again as soon as it has read the last reply of a session, before the server has closed the
// connection: the mailbox is given back before that reply is written (it was once given back after the close, and
// a quick reconnect got [IN-USE]).
func TestReconnectAtOnce(t *testing.T) {
	locks := NewLocks()
	ts := newTestServer(t, false, func(c *Config) { c.MaxErrors, c.Locks = 1, locks })
	ts.deliver(t, mbOne, testBodies[0])
	for i := 0; i < 50; i++ {
		c := ts.dial(t)
		c.login(userOne, passOne)
		if i%2 == 0 {
			c.do("QUIT", "+OK")
		} else {
			c.send("XYZZY")
			c.expect("-ERR")
			c.expect("-ERR Too many errors")
		}
		// The last reply has been read: the mailbox must be free now, not once the server gets round to it.
		if !locks.take(mbOne) {
			t.Fatalf("round %d: the mailbox is still held after the session's last reply", i)
		}
		locks.release(mbOne)
		if i%10 == 0 {
			c = ts.dial(t)
			c.login(userOne, passOne)
			c.do("QUIT", "+OK")
		}
	}
	c := ts.dial(t)
	c.login(userOne, passOne)
	c.do("QUIT", "+OK")
	if n := ts.Counters()[CountLoginInUse]; n != 0 {
		t.Fatalf("%d logins refused as in use", n)
	}
}

// Messages expunged over IMAP after the login: RETR says so, DELE and QUIT go through.
func TestExpungedMeanwhile(t *testing.T) {
	ts := newTestServer(t, false, nil)
	msgs := ts.deliver(t, mbOne, testBodies...)
	c := ts.dial(t)
	c.login(userOne, passOne)
	h, err := ts.store.Open(mbOne)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	c.do("RETR 1", "-ERR Message 1 is no longer there")
	c.do("DELE 1", "+OK")
	c.do("DELE 2", "+OK")
	c.do("QUIT", "+OK")
	if left := ts.inbox(t, mbOne); len(left) != 1 || left[0].Blob != msgs[2].Blob {
		t.Fatalf("%+v", left)
	}
}

// Commands are checked strictly; too many errors end the session.
func TestCommandsAreStrict(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.MaxErrors = 13 })
	ts.deliver(t, mbOne, testBodies[0])
	c := ts.dial(t)
	c.do("NOOP", "-ERR NOOP is not valid here")
	c.login(userOne, passOne)
	for _, cmd := range []string{"LIST 0", "LIST x", "LIST 1 2", "LIST +1", "RETR", "STAT 1", "RSET x", "QUIT now", "TOP 1", "XYZZY", "LIST ", "NOOP 1"} {
		c.send(cmd)
		if l := c.line(); !strings.HasPrefix(l, "-ERR") {
			t.Fatalf("%s: %q", cmd, l)
		}
	}
	c.expect("-ERR Too many errors")
	if !c.closed() {
		t.Fatal("still open")
	}
	c = ts.dial(t)
	c.login(userOne, passOne)
	c.do("LIST 99", "-ERR No message 99")
	c.do("list 1", "+OK 1 ")
	c.do("QUIT", "+OK")
}

// A line beyond the limit, a bare LF or a control character: the first two end the session.
func TestLines(t *testing.T) {
	ts := newTestServer(t, false, nil)
	c := ts.dial(t)
	c.send("USER " + strings.Repeat("a", maxLine))
	c.expect("-ERR Command line too long")
	if !c.closed() {
		t.Fatal("still open after a long line")
	}
	c = ts.dial(t)
	_, _ = c.conn.Write([]byte("CAPA\n"))
	c.expect("-ERR Lines must end in CRLF")
	if !c.closed() {
		t.Fatal("still open after a bare LF")
	}
	c = ts.dial(t)
	c.do("USER a\x00b", "-ERR Command not understood")
	if cs := ts.Counters(); cs[CountTooLong] != 1 || cs[CountBareLF] != 1 {
		t.Fatalf("%v", cs)
	}
}

// The login and idle timeouts end the session without deleting what is marked.
func TestTimeouts(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.LoginTimeout, c.IdleTimeout = shortTimeout, shortTimeout })
	ts.deliver(t, mbOne, testBodies[0])
	c := ts.dial(t)
	c.expect("-ERR No login in time")
	c = ts.dial(t)
	c.login(userOne, passOne)
	c.do("DELE 1", "+OK")
	c.expect("-ERR Idle for too long; nothing was deleted")
	if !c.closed() || len(ts.inbox(t, mbOne)) != 1 {
		t.Fatal("the idle session deleted or stayed open")
	}
}

// A shutdown ends open sessions without deleting.
func TestShutdown(t *testing.T) {
	cfg := DefaultConfig(testHost)
	cfg.InsecureAuth = true
	logs := &syncBuffer{}
	srv, err := New(cfg, fakeAuth{}, nil, newLog(logs))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- srv.Serve(ctx, ln) }()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, conn)
	// Without a store a right password still cannot open the mailbox.
	c.do("USER "+userOne, "+OK")
	c.do("PASS "+passOne, "-ERR [SYS/TEMP] The mail store is not available")
	cancel()
	c.expect("-ERR [SYS/TEMP] Server shutting down")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Past MaxConnections a connection is refused at once.
func TestMaxConnections(t *testing.T) {
	ts := newTestServer(t, false, func(c *Config) { c.MaxConnections = 1 })
	ts.dial(t)
	conn, err := net.Dial("tcp", ts.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := &client{t: t, conn: conn, br: newReader(conn)}
	c.expect("-ERR [SYS/TEMP] Too many connections")
	if ts.Counters()[CountRefusedTotal] != 1 {
		t.Fatalf("%v", ts.Counters())
	}
}

func TestConfig(t *testing.T) {
	if err := DefaultConfig(testHost).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"hostname":        func(c *Config) { c.Hostname = "pop .example.com" },
		"no connections":  func(c *Config) { c.MaxConnections = 0 },
		"too many":        func(c *Config) { c.MaxConnections = Ceilings.MaxConnections + 1 },
		"negative delay":  func(c *Config) { c.AuthFailureDelay = -time.Second },
		"idle above":      func(c *Config) { c.IdleTimeout = 3 * time.Hour },
		"no write window": func(c *Config) { c.WriteTimeout = 0 },
		"995 without TLS": func(c *Config) { c.ImplicitTLS = true },
		"no handshake":    func(c *Config) { c.HandshakeTimeout = 0 },
		"no burst":        func(c *Config) { c.CommandBurst = 0 },
	} {
		cfg := DefaultConfig(testHost)
		change(&cfg)
		if cfg.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := New(DefaultConfig(testHost), nil, nil, newLog(&syncBuffer{})); err == nil {
		t.Fatal("no authenticator accepted")
	}
}

func sessionsOpen(ts *testServer) int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return len(ts.active)
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(ioTimeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
