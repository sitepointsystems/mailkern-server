package imapd

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func TestGreetingAndCapabilities(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.InsecureAuth = false })
	c, greeting := greeted(t, srv)
	for _, want := range []string{"IMAP4rev1", "LITERAL-", "SASL-IR", "ID", "ENABLE", "NAMESPACE", "UNSELECT", "SPECIAL-USE", "LOGINDISABLED", "trace "} {
		if !strings.Contains(greeting, want) {
			t.Errorf("greeting %q lacks %q", greeting, want)
		}
	}
	if strings.Contains(greeting, "AUTH=PLAIN") || strings.Contains(greeting, "STARTTLS") {
		t.Errorf("without TLS neither AUTH=PLAIN nor STARTTLS: %q", greeting)
	}
	u := c.ok("CAPABILITY")
	if len(u) != 1 || !strings.HasPrefix(u[0], "* CAPABILITY IMAP4rev1 ") {
		t.Fatalf("%q", u)
	}
	// Without TLS a password is never taken.
	c.expect("LOGIN "+userOne+" "+passOne, "NO [PRIVACYREQUIRED]")
	c.expect("AUTHENTICATE PLAIN "+plain(userOne, passOne), "NO [PRIVACYREQUIRED]")
	if srv.auth.count() != 0 {
		t.Fatal("the authenticator was asked without TLS")
	}
	c.expect("STARTTLS", "BAD")
	c.expect("SELECT INBOX", "BAD")
	c.ok("NOOP")
	u = c.ok("LOGOUT")
	if !contains(u, "* BYE Logging out") {
		t.Fatalf("%q", u)
	}
	c.expectClosed()
}

func plain(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + pass))
}

func TestStartTLSThenLogin(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	srv := newTestServer(t, func(c *Config) { c.InsecureAuth = false; c.TLS = serverTLS })
	c, greeting := greeted(t, srv)
	if !strings.Contains(greeting, "STARTTLS") || !strings.Contains(greeting, "LOGINDISABLED") {
		t.Fatalf("greeting %q", greeting)
	}
	c.ok("STARTTLS")
	tc := tls.Client(c.conn, clientTLS)
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	if tc.ConnectionState().Version < tls.VersionTLS12 {
		t.Fatal("TLS below 1.2")
	}
	c.conn, c.r = tc, bufio.NewReader(tc)
	u := c.ok("CAPABILITY")
	if !strings.Contains(u[0], "AUTH=PLAIN") || strings.Contains(u[0], "STARTTLS") || strings.Contains(u[0], "LOGINDISABLED") {
		t.Fatalf("after TLS: %q", u)
	}
	c.expect("STARTTLS", "BAD")
	st := c.ok("LOGIN " + userOne + " " + passOne)
	_ = st
	c.ok("SELECT INBOX")
}

func TestPipelinedStartTLSEndsTheSession(t *testing.T) {
	serverTLS, _ := testTLS(t)
	srv := newTestServer(t, func(c *Config) { c.InsecureAuth = false; c.TLS = serverTLS })
	c, _ := greeted(t, srv)
	c.send("a1 STARTTLS\r\na2 LOGIN " + userOne + " " + passOne + "\r\n")
	if l := c.line(); !strings.HasPrefix(l, "a1 OK") {
		t.Fatalf("%q", l)
	}
	c.expectClosed()
	if srv.Counters()[CountPipelinedStartTLS] != 1 || srv.auth.count() != 0 {
		t.Fatal("the injected command was not dropped")
	}
}

func TestImplicitTLS(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	srv := newTestServer(t, func(c *Config) { c.InsecureAuth = false; c.TLS = serverTLS; c.ImplicitTLS = true })
	serverEnd, clientEnd := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); srv.ServeConn(context.Background(), serverEnd) }()
	tc := tls.Client(clientEnd, clientTLS)
	c := &client{t: t, conn: tc, r: bufio.NewReader(tc), done: done}
	t.Cleanup(func() { _ = clientEnd.Close(); <-done })
	g := c.line()
	if !strings.Contains(g, "AUTH=PLAIN") || strings.Contains(g, "STARTTLS") || strings.Contains(g, "LOGINDISABLED") {
		t.Fatalf("greeting %q", g)
	}
	c.ok("LOGIN " + userOne + " " + passOne)

	// A client that does not speak TLS gets nothing and is closed.
	bad := pipe(t, srv)
	bad.send("a1 CAPABILITY\r\n")
	bad.expectClosed()
	if srv.Counters()[CountTLSHandshakeFailed] != 1 {
		t.Fatal("the failed handshake was not counted")
	}
}

func TestLogins(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxAuthFailures = 10 })
	c, _ := greeted(t, srv)
	c.expect("LOGIN "+userOne+" wrong-password-here", "NO [AUTHENTICATIONFAILED]")
	c.expect("LOGIN "+userPaused+" "+passOne, "NO [AUTHORIZATIONFAILED]")
	c.expect("LOGIN "+userDown+" "+passOne, "NO [UNAVAILABLE]")
	c.expect(`LOGIN "" ""`, "NO [AUTHENTICATIONFAILED]")
	c.expect("LOGIN "+strings.Repeat("u", 255)+" x", "NO [AUTHENTICATIONFAILED]")
	if srv.auth.count() != 3 {
		t.Fatalf("authenticator asked %d times; empty and overlong logins are refused without asking", srv.auth.count())
	}
	// A literal password, any case of the user name.
	c.send("a9 LOGIN ONE@example.com {" + itoa(len(passOne)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(passOne + "\r\n")
	if _, st := c.until("a9"); !strings.HasPrefix(st, "OK [CAPABILITY IMAP4rev1") {
		t.Fatalf("%q", st)
	}
	c.expect("LOGIN "+userOne+" "+passOne, "BAD")
	logs := srv.logs.String()
	for _, secret := range []string{passOne, "wrong-password-here"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("the log holds a password: %s", logs)
		}
	}
	if !strings.Contains(logs, `"msg":"imap login","trace_id"`) || !strings.Contains(logs, `"account":"one@example.com"`) {
		t.Fatalf("no login line: %s", logs)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestTooManyFailedLoginsEndTheSession(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxAuthFailures = 2 })
	c, _ := greeted(t, srv)
	c.expect("LOGIN "+userOne+" nope-nope-nope", "NO [AUTHENTICATIONFAILED]")
	c.send("a2 LOGIN " + userOne + " nope-nope-nope\r\n")
	lines := c.expectClosed()
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "a2 NO [AUTHENTICATIONFAILED]") || lines[1] != "* BYE Too many failed logins" {
		t.Fatalf("%q", lines)
	}
	// The end of the session says it never logged in and how often it tried; the failed user name is not logged.
	logs := srv.logs.String()
	if !strings.Contains(logs, `"msg":"imap session ended"`) || !strings.Contains(logs, `"logged_in":false,"login_attempts":2,"failed_logins":2`) {
		t.Fatalf("no session summary: %s", logs)
	}
	if !strings.Contains(logs, `"msg":"imap login failed"`) || !strings.Contains(logs, `"attempt":2`) {
		t.Fatalf("no numbered failure: %s", logs)
	}
	// The ban tool's fixed shape (#1689 S1), the same on smtp, imap and pop3. The test's connection is a pipe, so
	// remote_ip is empty here; on a real connection it is the client address.
	if !regexp.MustCompile(`"msg":"imap login failed","trace_id":"[^"]+","remote_ip":"[0-9a-fA-F.:]*","attempt":2[,}]`).MatchString(logs) {
		t.Fatalf("the failed login line is not in the ban tool's shape: %s", logs)
	}
	if strings.Contains(logs, "nope-nope-nope") || strings.Contains(logs, userOne) {
		t.Fatalf("a failed login's user name or password is in the log: %s", logs)
	}
}

// loginLine returns the only log line with this message.
func loginLine(t *testing.T, logs, msg string) string {
	t.Helper()
	found := ""
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, `"msg":"`+msg+`"`) {
			if found != "" {
				t.Fatalf("more than one %q line: %s", msg, logs)
			}
			found = line
		}
	}
	if found == "" {
		t.Fatalf("no %q line: %s", msg, logs)
	}
	return found
}

func TestLoginLogLinesNameTheMailProgram(t *testing.T) {
	srv := newTestServer(t, nil)
	c, _ := greeted(t, srv)
	c.ok(`ID ("NAME" "Example Mail" "version" "4.2 (build 7)" "os" "marker-os" "vendor" "marker-vendor" "marker-field" "marker-value")`)
	c.expect("LOGIN marker-user@example.com marker-password", "NO [AUTHENTICATIONFAILED]")
	c.ok("LOGIN " + userOne + " " + passOne)
	logs := srv.logs.String()
	want := `"client_name":"Example Mail","client_version":"4.2 (build 7)"}`
	if line := loginLine(t, logs, "imap login failed"); !strings.Contains(line, `"attempt":1,`+want) {
		t.Errorf("failed login: %s", line)
	}
	if line := loginLine(t, logs, "imap login"); !strings.Contains(line, want) {
		t.Errorf("login: %s", line)
	}
	// DATA-4: nothing else of ID, and neither the failed user name nor a password.
	if strings.Contains(logs, "marker-") || strings.Contains(logs, passOne) {
		t.Errorf("the log holds more than name and version: %s", logs)
	}
}

func TestLoginLogLinesWithoutAMailProgram(t *testing.T) {
	for name, id := range map[string]string{"no ID": "", "ID NIL": "ID NIL", "NIL values": `ID ("name" NIL "version" NIL)`, "other fields only": `ID ("os" "marker-os")`} {
		t.Run(name, func(t *testing.T) {
			srv := newTestServer(t, nil)
			c, _ := greeted(t, srv)
			if id != "" {
				c.ok(id)
			}
			c.expect("LOGIN "+userOne+" nope-nope-nope", "NO [AUTHENTICATIONFAILED]")
			if line := loginLine(t, srv.logs.String(), "imap login failed"); !strings.Contains(line, `"client_name":"","client_version":""}`) {
				t.Errorf("%s", line)
			}
		})
	}
}

func TestMailProgramInTheLogIsShortPrintableASCII(t *testing.T) {
	srv := newTestServer(t, nil)
	c, _ := greeted(t, srv)
	// A literal carries what a quoted string cannot: line breaks and other control characters.
	value := "Ex\r\n\t\x1b\x7fam\u00e9ple\"\\" + strings.Repeat("x", 100)
	c.send(`b1 ID ("name" {` + itoa(len(value)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(value + ` "version" "` + strings.Repeat("9", 41) + "\")\r\n")
	if _, st := c.until("b1"); !strings.HasPrefix(st, "OK") {
		t.Fatalf("%q", st)
	}
	c.expect("LOGIN "+userOne+" nope-nope-nope", "NO [AUTHENTICATIONFAILED]")
	want := `"client_name":"Example` + strings.Repeat("x", 33) + `","client_version":"` + strings.Repeat("9", 40) + `"}`
	if line := loginLine(t, srv.logs.String(), "imap login failed"); !strings.Contains(line, want) {
		t.Errorf("%s", line)
	}
}

func TestASessionThatLogsInSaysSoWhenItEnds(t *testing.T) {
	srv := newTestServer(t, nil)
	c, _ := greeted(t, srv)
	c.expect("LOGIN "+userOne+" "+passOne, "OK")
	c.send("a2 LOGOUT\r\n")
	c.expectClosed()
	if logs := srv.logs.String(); !strings.Contains(logs, `"account":"one@example.com","logged_in":true,"login_attempts":1,"failed_logins":0`) {
		t.Fatalf("no session summary: %s", logs)
	}
}

func TestFailedLoginsPerSourceAreLimited(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.AuthFailuresPerSource = 2; c.MaxAuthFailures = 10 })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(ctx, ln) }()
	t.Cleanup(func() { cancel(); <-served })
	dial := func() *client {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		c := &client{t: t, conn: conn, r: bufio.NewReader(conn)}
		c.line()
		return c
	}
	a := dial()
	a.expect("LOGIN "+userOne+" nope-nope-nope", "NO [AUTHENTICATIONFAILED]")
	b := dial()
	b.expect("LOGIN "+userOne+" nope-nope-nope", "NO [AUTHENTICATIONFAILED]")
	// Two failures from this address: even the right password is not checked now.
	asked := srv.auth.count()
	b.expect("LOGIN "+userOne+" "+passOne, "NO [UNAVAILABLE]")
	if srv.auth.count() != asked || srv.Counters()[CountLoginsBlocked] != 1 {
		t.Fatal("a blocked source's login was checked")
	}
	// The window ends: logins work again.
	srv.now = func() time.Time { return time.Now().Add(11 * time.Minute) }
	dial().ok("LOGIN " + userOne + " " + passOne)
}

func TestAuthenticatePlain(t *testing.T) {
	srv := newTestServer(t, nil)
	c, _ := greeted(t, srv)
	c.expect("AUTHENTICATE CRAM-MD5", "NO [CANNOT]")
	c.expect("AUTHENTICATE PLAIN "+plain(userOne, "wrong-wrong-wrong"), "NO [AUTHENTICATIONFAILED]")
	c.expect("AUTHENTICATE PLAIN not-base64!", "BAD")
	// Another identity than the one authenticated is refused.
	c.expect("AUTHENTICATE PLAIN "+base64.StdEncoding.EncodeToString([]byte(userTwo+"\x00"+userOne+"\x00"+passOne)), "NO [AUTHENTICATIONFAILED]")
	// Cancelled after the "+".
	c.send("b1 AUTHENTICATE PLAIN\r\n")
	if l := c.line(); l != "+ " {
		t.Fatalf("%q", l)
	}
	c.send("*\r\n")
	if _, st := c.until("b1"); !strings.HasPrefix(st, "BAD") {
		t.Fatalf("%q", st)
	}
	// The response after the "+".
	c.send("b2 AUTHENTICATE PLAIN\r\n")
	c.line()
	c.send(plain(userOne, passOne) + "\r\n")
	if _, st := c.until("b2"); !strings.HasPrefix(st, "OK") {
		t.Fatalf("%q", st)
	}

	d, _ := greeted(t, srv)
	d.ok("AUTHENTICATE PLAIN " + base64.StdEncoding.EncodeToString([]byte(userTwo+"\x00"+userTwo+"\x00"+passTwo)))
}

func TestListAndFolders(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	u := c.ok(`LIST "" ""`)
	if len(u) != 1 || u[0] != `* LIST (\Noselect) "/" ""` {
		t.Fatalf("%q", u)
	}
	u = c.ok(`LIST "" "*"`)
	want := []string{
		`* LIST (\HasNoChildren) "/" "INBOX"`,
		`* LIST (\HasNoChildren \Archive) "/" "Archive"`,
		`* LIST (\HasNoChildren \Drafts) "/" "Drafts"`,
		`* LIST (\HasNoChildren \Junk) "/" "Junk"`,
		`* LIST (\HasNoChildren \Sent) "/" "Sent"`,
		`* LIST (\HasNoChildren \Trash) "/" "Trash"`,
	}
	if strings.Join(u, "\n") != strings.Join(want, "\n") {
		t.Fatalf("LIST:\n%s", strings.Join(u, "\n"))
	}
	c.ok(`CREATE "Projects/2026/"`)
	c.ok("CREATE Entw&APw-rfe-alt")
	c.expect("CREATE INBOX", "NO [ALREADYEXISTS]")
	c.expect(`CREATE "bad*name"`, "NO [CANNOT]")
	c.expect("CREATE &Jjo", "BAD")
	u = c.ok(`LIST "" "%"`)
	if !contains(u, `* LIST (\HasChildren) "/" "Projects"`) || !contains(u, `* LIST (\HasNoChildren) "/" "Entw&APw-rfe-alt"`) || contains(u, `* LIST (\HasNoChildren) "/" "Projects/2026"`) {
		t.Fatalf("%q", u)
	}
	u = c.ok(`LIST "Projects/" "%"`)
	if len(u) != 1 || u[0] != `* LIST (\HasNoChildren) "/" "Projects/2026"` {
		t.Fatalf("%q", u)
	}
	u = c.ok(`LIST "" "inbox"`)
	if len(u) != 1 {
		t.Fatalf("INBOX in any case: %q", u)
	}
	c.ok("RENAME Entw&APw-rfe-alt Old")
	c.expect("RENAME INBOX Elsewhere", "NO [CANNOT]")
	c.expect("RENAME Nowhere Somewhere", "NO [NONEXISTENT]")
	c.expect("RENAME Old Sent", "NO [ALREADYEXISTS]")
	c.ok("SUBSCRIBE Old")
	u = c.ok(`LSUB "" "*"`)
	if !contains(u, `* LSUB () "/" "Old"`) {
		t.Fatalf("%q", u)
	}
	c.ok("UNSUBSCRIBE Old")
	if u = c.ok(`LSUB "" "Old"`); len(u) != 0 {
		t.Fatalf("%q", u)
	}
	c.expect("DELETE Projects", "NO [CANNOT]")
	c.ok("DELETE Projects/2026")
	c.ok("DELETE Projects")
	c.ok("DELETE Old")
	c.expect("DELETE INBOX", "NO [CANNOT]")
	c.expect("DELETE Nowhere", "NO [NONEXISTENT]")
	c.expect(`LIST (SPECIAL-USE) "" "*"`, "BAD")
	if u = c.ok(`LIST "" "*"`); len(u) != 6 {
		t.Fatalf("%q", u)
	}
	u = c.ok("NAMESPACE")
	if len(u) != 1 || u[0] != `* NAMESPACE (("" "/")) NIL NIL` {
		t.Fatalf("%q", u)
	}
}

func TestSelectStatusAndUpdates(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	srv.deliver(t, "INBOX", store.FlagSeen)
	second := srv.deliver(t, "INBOX", 0)
	u := c.ok("STATUS INBOX (MESSAGES UNSEEN UIDNEXT RECENT)")
	if len(u) != 1 || u[0] != `* STATUS "INBOX" (MESSAGES 2 UNSEEN 1 UIDNEXT 3 RECENT 0)` {
		t.Fatalf("%q", u)
	}
	c.expect("STATUS INBOX (BOGUS)", "BAD")
	c.expect("STATUS Nowhere (MESSAGES)", "NO [NONEXISTENT]")

	u, st := c.run("SELECT INBOX")
	if st != "OK [READ-WRITE] SELECT completed" {
		t.Fatalf("%q", st)
	}
	for _, want := range []string{
		`* FLAGS (\Answered \Flagged \Deleted \Seen \Draft)`,
		`* OK [PERMANENTFLAGS (\Answered \Flagged \Deleted \Seen \Draft \*)] Flags permitted`,
		"* 2 EXISTS", "* 0 RECENT", "* OK [UNSEEN 2] First unseen", "* OK [UIDNEXT 3] Predicted next UID",
	} {
		if !contains(u, want) {
			t.Errorf("SELECT lacks %q: %q", want, u)
		}
	}
	// A new message, then one expunged by another session: NOOP tells both.
	srv.deliver(t, "INBOX", 0)
	if u = c.ok("NOOP"); len(u) != 1 || u[0] != "* 3 EXISTS" {
		t.Fatalf("%q", u)
	}
	h := srv.handle(t, mailboxOne)
	if _, err := h.Expunge(h.Inbox(), []uint32{second.UID}); err != nil {
		t.Fatal(err)
	}
	if u = c.ok("CHECK"); len(u) != 1 || u[0] != "* 2 EXPUNGE" {
		t.Fatalf("%q", u)
	}
	if u = c.ok("NOOP"); len(u) != 0 {
		t.Fatalf("nothing new: %q", u)
	}

	// CLOSE removes the messages flagged \Deleted; UNSELECT and EXAMINE do not.
	if _, err := h.SetFlags(h.Inbox(), 1, store.FlagSeen|store.FlagDeleted, nil); err != nil {
		t.Fatal(err)
	}
	c.ok("UNSELECT")
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 2 {
		t.Fatal("UNSELECT expunged")
	}
	u, st = c.run("EXAMINE INBOX")
	if st != "OK [READ-ONLY] EXAMINE completed" || !contains(u, "* OK [PERMANENTFLAGS ()] No permanent flags in read-only mode") {
		t.Fatalf("%q %q", u, st)
	}
	c.ok("CLOSE")
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 2 {
		t.Fatal("CLOSE after EXAMINE expunged")
	}
	c.ok("SELECT INBOX")
	c.ok("CLOSE")
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 {
		t.Fatal("CLOSE did not expunge the deleted message")
	}
	c.expect("CLOSE", "BAD")
	c.expect("SELECT Nowhere", "NO [NONEXISTENT]")
	c.ok("SELECT Sent")
	c.expect("DELETE Sent", "NO [INUSE]")
	c.expect("SELECT Nowhere", "NO [NONEXISTENT]")
	c.expect("CLOSE", "BAD")
}

func TestOneLoginSeesOnlyItsMailbox(t *testing.T) {
	srv := newTestServer(t, nil)
	srv.deliver(t, "INBOX", 0)
	two, _ := greeted(t, srv)
	two.ok("LOGIN " + userTwo + " " + passTwo)
	u := two.ok("SELECT INBOX")
	if !contains(u, "* 0 EXISTS") {
		t.Fatalf("mailbox two sees mailbox one's mail: %q", u)
	}
	two.ok("CREATE Private")
	one := loggedIn(t, srv)
	if u = one.ok(`LIST "" "Private"`); len(u) != 0 {
		t.Fatalf("mailbox one sees mailbox two's folder: %q", u)
	}
}

func TestOtherCommands(t *testing.T) {
	srv := newTestServer(t, nil)
	c, _ := greeted(t, srv)
	u := c.ok(`ID ("name" "a client" "version" "1.0")`)
	if len(u) != 1 || u[0] != `* ID ("name" "Mailkern")` {
		t.Fatalf("%q", u)
	}
	c.ok("ID NIL")
	c.expect(`ID ("name")`, "BAD")
	c.expect(`ID ("name""x")`, "BAD")
	c.expect("ENABLE CONDSTORE", "BAD")
	c.ok("LOGIN " + userOne + " " + passOne)
	if u = c.ok("ENABLE CONDSTORE UTF8=ACCEPT"); len(u) != 1 || u[0] != "* ENABLED" {
		t.Fatalf("%q", u)
	}
	c.ok("SELECT INBOX")
	c.expect("APPEND INBOX", "BAD") // without its message
	c.expect("UID FROBNICATE 1", "BAD Unknown UID command")
	c.expect("FROBNICATE", "BAD Unknown command")
	c.expect("CAPABILITY now", "BAD")
}

func TestTooManyErrorsEndTheSession(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxErrors = 3 })
	c, _ := greeted(t, srv)
	c.expect("NONSENSE", "BAD")
	c.expect("NONSENSE", "BAD")
	c.send("a9 NONSENSE\r\n")
	lines := c.expectClosed()
	if len(lines) != 2 || lines[1] != "* BYE Too many errors" {
		t.Fatalf("%q", lines)
	}
}

func TestLimitsOnTheWire(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxCommandBytes = 256; c.MaxNonSyncLiteral = 128 })
	c, _ := greeted(t, srv)
	// A synchronising literal over the limit: BAD, no "+", the session goes on.
	c.send("t1 LOGIN {1000}\r\n")
	if l := c.line(); l != "t1 BAD [TOOBIG] Literal too large" {
		t.Fatalf("%q", l)
	}
	c.ok("NOOP")
	// A non-synchronising literal over its limit ends the session: its bytes are already on the way.
	c.send("t2 LOGIN one {200+}\r\n")
	if lines := c.expectClosed(); len(lines) != 1 || lines[0] != "* BYE [TOOBIG] Literal too large" {
		t.Fatalf("%q", lines)
	}

	d, _ := greeted(t, srv)
	d.send("t3 NOOP " + strings.Repeat("x", 300) + "\r\n")
	if lines := d.expectClosed(); len(lines) != 1 || lines[0] != "* BYE [TOOBIG] Command line too long" {
		t.Fatalf("%q", lines)
	}
	e, _ := greeted(t, srv)
	e.send("t4 NOOP\n")
	if lines := e.expectClosed(); len(lines) != 1 || lines[0] != "* BYE Lines must end in CRLF" {
		t.Fatalf("%q", lines)
	}
	// A non-synchronising literal within the limit needs no "+".
	f, _ := greeted(t, srv)
	f.send("t5 LOGIN {" + itoa(len(userOne)) + "+}\r\n" + userOne + " {" + itoa(len(passOne)) + "+}\r\n" + passOne + "\r\n")
	if _, st := f.until("t5"); !strings.HasPrefix(st, "OK") {
		t.Fatalf("%q", st)
	}
}

func TestTimeouts(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.LoginTimeout = 200 * time.Millisecond; c.IdleTimeout = 300 * time.Millisecond })
	c, _ := greeted(t, srv)
	if lines := c.expectClosed(); len(lines) != 1 || lines[0] != "* BYE Autologout; no login in time" {
		t.Fatalf("%q", lines)
	}
	d := loggedIn(t, srv)
	d.ok("NOOP")
	if lines := d.expectClosed(); len(lines) != 1 || lines[0] != "* BYE Autologout; idle for too long" {
		t.Fatalf("%q", lines)
	}
}

func TestConnectionLimitAndShutdown(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxConnections = 1 })
	ctx, cancel := context.WithCancel(context.Background())
	c := pipeCtx(t, ctx, srv)
	c.line()
	second := pipe(t, srv)
	if lines := second.expectClosed(); len(lines) != 1 || !strings.HasPrefix(lines[0], "* BYE [UNAVAILABLE]") {
		t.Fatalf("%q", lines)
	}
	cancel()
	stopped := make(chan struct{})
	go func() { defer close(stopped); srv.shutdown() }()
	if lines := c.expectClosed(); len(lines) != 1 || lines[0] != "* BYE Server shutting down" {
		t.Fatalf("%q", lines)
	}
	<-stopped
}

func TestNoStoreMeansUnavailable(t *testing.T) {
	srv := newTestServer(t, nil)
	srv.Server.store = nil
	c, _ := greeted(t, srv)
	c.expect("LOGIN "+userOne+" "+passOne, "NO [UNAVAILABLE]")
}

func TestConfigValidate(t *testing.T) {
	if err := DefaultConfig(testHost).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"hostname":          func(c *Config) { c.Hostname = "not a host" },
		"implicit, no cert": func(c *Config) { c.ImplicitTLS = true },
		"zero":              func(c *Config) { c.MaxConnections = 0 },
		"over ceiling":      func(c *Config) { c.MaxCommandBytes = 2 << 20 },
		"non-sync":          func(c *Config) { c.MaxNonSyncLiteral = 8 << 10 },
		"negative delay":    func(c *Config) { c.AuthFailureDelay = -1 },
	} {
		c := DefaultConfig(testHost)
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
