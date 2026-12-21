package smtpd

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	submitUser = "known@example.com"
	submitPass = "mailkern-test-submit-password"

	// stand-ins for API keys with smtp:send: any domain, example.com only, no live domain left, and a key without
	// the scope
	keyAnyPass     = "mailkern-test-key-any-domain"
	keyOnePass     = "mailkern-test-key-one-domain"
	keyNonePass    = "mailkern-test-key-no-domain"
	keyNoScopePass = "mailkern-test-key-no-scope"
	testKeyID      = "key_01J00000000000000000000000"
)

// fakeLogins knows known@example.com; paused@example.com has a right password but may not send; down@ cannot
// be checked.
type fakeLogins struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeLogins) Authenticate(_ context.Context, user, pass string, _ netip.Addr) (Account, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	switch pass { // API keys (M2.8): any user name
	case keyAnyPass:
		return Account{APIKey: testKeyID, Tenant: "tnt_test", AnyDomain: true}, nil
	case keyOnePass:
		return Account{APIKey: testKeyID, Tenant: "tnt_test", Domains: []string{"example.com"}}, nil
	case keyNonePass:
		return Account{APIKey: testKeyID, Tenant: "tnt_test", Domains: []string{}}, nil
	case keyNoScopePass:
		return Account{}, &Refused{Reason: "missing_scope"}
	}
	switch strings.ToLower(user) {
	case submitUser:
		if pass == submitPass {
			return Account{Address: "Known@Example.com", Aliases: []string{"Hello@Example.com", "sales@example.org"}, Tenant: "tnt_test"}, nil
		}
	case "paused@example.com":
		if pass == submitPass {
			return Account{}, &Refused{Reason: "mailbox_paused"}
		}
	case "down@example.com":
		return Account{}, errors.New("the control plane is down")
	}
	return Account{}, ErrBadLogin
}

// waits records the server's waits after failed logins, so the tests do not wait.
type waits struct {
	mu sync.Mutex
	d  []time.Duration
}

func (w *waits) sleep(_ context.Context, d time.Duration) {
	w.mu.Lock()
	w.d = append(w.d, d)
	w.mu.Unlock()
}

func (w *waits) of(d time.Duration) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, x := range w.d {
		if x == d {
			n++
		}
	}
	return n
}

type submitServer struct {
	*Server
	logs      *syncBuffer
	del       *fakeDeliverer
	waits     *waits
	clientTLS *tls.Config
}

// newSubmitServer makes a submission server (587 unless implicit) with a certificate.
func newSubmitServer(t *testing.T, implicit bool, change func(*Config)) *submitServer {
	t.Helper()
	serverTLS, clientTLS := testTLS(t)
	cfg := DefaultSubmissionConfig(testHost, implicit)
	cfg.TLS = serverTLS
	cfg.TarpitDelay, cfg.ErrorsBeforeTarpit, cfg.MaxErrors = 0, 100, 100
	if change != nil {
		change(&cfg)
	}
	logs := &syncBuffer{}
	del := &fakeDeliverer{}
	srv, err := NewSubmission(cfg, &fakeLogins{}, fakeRecipients{}, del, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	w := &waits{}
	srv.sleep = w.sleep
	return &submitServer{Server: srv, logs: logs, del: del, waits: w, clientTLS: clientTLS}
}

// upgrade runs the client's side of the TLS handshake.
func (c *client) upgrade(cfg *tls.Config) {
	c.t.Helper()
	tc := tls.Client(c.conn, cfg)
	if err := tc.Handshake(); err != nil {
		c.t.Fatalf("handshake: %v", err)
	}
	c.conn, c.r = tc, bufio.NewReader(tc)
}

// startTLS is a 587 session up to EHLO after STARTTLS.
func (s *submitServer) startTLS(t *testing.T) *client {
	t.Helper()
	c := greeted(t, s.Server)
	c.cmd("EHLO client.example.org", 250)
	c.cmd("STARTTLS", 220)
	c.upgrade(s.clientTLS)
	c.cmd("EHLO client.example.org", 250, "AUTH PLAIN LOGIN")
	return c
}

// #1689 S1: a failed login on submission writes one line a ban tool (fail2ban) can match, with the client
// address and without the user name or the password, in the same fixed shape as "imap login failed".
func TestSubmissionFailedLoginLineHasTheClientAddress(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	c := spfClient(t, s.Server) // a session from 192.0.2.7, up to EHLO
	c.cmd("STARTTLS", 220)
	c.upgrade(s.clientTLS)
	c.cmd("EHLO client.example.org", 250, "AUTH PLAIN LOGIN")
	c.cmd("AUTH PLAIN "+plain(submitUser, "wrong-password-s1"), 535, "5.7.8")
	logs := s.logs.String()
	if !regexp.MustCompile(`"msg":"smtp login failed","trace_id":"tr_[^"]+","remote_ip":"192\.0\.2\.7","attempt":1,"mechanism":"PLAIN"}`).MatchString(logs) {
		t.Fatalf("no failed login line with the client address: %s", logs)
	}
	if strings.Contains(logs, "wrong-password-s1") || strings.Contains(logs, submitUser) {
		t.Fatalf("a failed login's user name or password is in the log: %s", logs)
	}
}

func plain(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + pass))
}

func TestSubmissionOn587(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	c := greeted(t, s.Server)
	text := c.cmd("EHLO client.example.org", 250)
	if strings.Contains(text, "AUTH") || !strings.Contains(text, "STARTTLS") {
		t.Fatalf("before TLS: %q", text)
	}
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 538, "5.7.11")
	c.cmd("MAIL FROM:<known@example.com>", 530, "5.7.0")
	c.cmd("STARTTLS", 220)
	c.upgrade(s.clientTLS)
	c.cmd("MAIL FROM:<known@example.com>", 503) // EHLO again first
	c.cmd("EHLO client.example.org", 250, "AUTH PLAIN LOGIN")
	c.cmd("MAIL FROM:<known@example.com>", 530)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235, "2.7.0")
	if text := c.cmd("EHLO client.example.org", 250); strings.Contains(text, "AUTH") {
		t.Fatalf("AUTH offered after login: %q", text)
	}
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 503, "Already")
	c.cmd("MAIL FROM:<someone@example.com>", 553, "5.7.1")
	c.cmd("MAIL FROM:<>", 553, "5.7.1")
	c.cmd("MAIL FROM:<KNOWN@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 550, "5.7.1", "only addresses on this server") // no Outbound set
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("From: known@example.com\r\nTo: other@example.com\r\nSubject: hi\r\n\r\nHello.\r\n.\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)
	if len(s.del.messages) != 1 {
		t.Fatalf("%d messages", len(s.del.messages))
	}
	msg, env := string(s.del.messages[0]), s.del.envs[0]
	if env.Auth != submitUser || !env.TLS {
		t.Fatalf("envelope %+v", env)
	}
	// Date and Message-ID are added at the top; the rest is as sent.
	date, rest, _ := strings.Cut(msg, "\r\n")
	msgID, rest, _ := strings.Cut(rest, "\r\n")
	if !strings.HasPrefix(date, "Date: ") || msgID != "Message-ID: <"+env.TraceID+"@"+testHost+">" ||
		rest != "From: known@example.com\r\nTo: other@example.com\r\nSubject: hi\r\n\r\nHello.\r\n" {
		t.Fatalf("%q", msg)
	}
	if _, err := time.Parse(time.RFC1123Z, strings.TrimPrefix(date, "Date: ")); err != nil {
		t.Fatalf("Date %q: %v", date, err)
	}
	if strings.Contains(s.logs.String(), submitPass) {
		t.Fatal("the password reached the log")
	}
}

// M5.2b: a mailbox may give one of its aliases as the envelope sender, in any case; the spool and the outbound call
// still name the mailbox that logged in, with the alias as the sender. An address that is neither stays refused.
func TestSubmissionSendsAsAlias(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	out := &fakeOutbound{}
	s.SetOutbound(out)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	c.cmd("MAIL FROM:<other@example.org>", 553, "5.7.1", "not owned")
	c.cmd("MAIL FROM:<SALES@example.org>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send("From: sales@example.org\r\nTo: other@example.com, friend@example.net\r\nSubject: hi\r\n\r\nHello.\r\n.\r\n")
	c.expect(250)
	c.cmd("MAIL FROM:<hello@example.com>", 250)
	c.cmd("RSET", 250)
	c.cmd("QUIT", 221)
	if len(s.del.envs) != 1 || len(out.msgs) != 1 {
		t.Fatalf("%d delivered, %d relayed", len(s.del.envs), len(out.msgs))
	}
	env, msg := s.del.envs[0], out.msgs[0]
	if env.Auth != submitUser || env.From.Address() != "SALES@example.org" {
		t.Fatalf("envelope %+v", env)
	}
	if msg.Account != submitUser || msg.From != "sales@example.org" || msg.APIKey != "" {
		t.Fatalf("outbound %+v", msg)
	}
	if s.Counters()[CountSenderNotOwned] != 1 {
		t.Fatalf("%v", s.Counters())
	}
}

func TestSubmissionOn465(t *testing.T) {
	s := newSubmitServer(t, true, nil)
	c := pipe(t, s.Server)
	c.upgrade(s.clientTLS)
	c.expect(220, testHost+" ESMTP")
	text := c.cmd("EHLO client.example.org", 250, "AUTH PLAIN LOGIN")
	if strings.Contains(text, "STARTTLS") {
		t.Fatalf("STARTTLS offered on 465: %q", text)
	}
	c.cmd("STARTTLS", 503)
	// AUTH LOGIN, step by step.
	c.cmd("AUTH LOGIN", 334, "VXNlcm5hbWU6")
	c.cmd(base64.StdEncoding.EncodeToString([]byte(submitUser)), 334, "UGFzc3dvcmQ6")
	c.cmd(base64.StdEncoding.EncodeToString([]byte(submitPass)), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("DATA", 354)
	body := "Date: Sun, 06 Dec 2026 06:00:00 +0000\r\nmessage-id: <x@example.com>\r\nSubject: kept\r\n\r\nBody\r\n"
	c.send(body + ".\r\n")
	c.expect(250)
	if got := string(s.del.messages[0]); got != body {
		t.Fatalf("a message with Date and Message-ID was changed: %q", got)
	}
}

// A 465 client that does not speak TLS is dropped without a reply in clear text.
func TestSubmission465NeedsTLS(t *testing.T) {
	s := newSubmitServer(t, true, nil)
	c := pipe(t, s.Server)
	c.send("EHLO client.example.org\r\n")
	c.expectClosed()
}

func TestSubmissionAuthRefusals(t *testing.T) {
	s := newSubmitServer(t, false, func(c *Config) { c.MaxAuthFailures = 3 })
	c := s.startTLS(t)
	c.cmd("AUTH CRAM-MD5", 504, "PLAIN and LOGIN")
	c.cmd("AUTH PLAIN not-base64!", 501, "base64")
	c.cmd("AUTH PLAIN", 334)
	c.cmd("*", 501, "cancelled")
	c.cmd("AUTH PLAIN "+plain("paused@example.com", submitPass), 535, "may not send")
	c.cmd("AUTH PLAIN "+plain("down@example.com", submitPass), 454, "4.7.0")
	c.cmd("AUTH PLAIN "+plain(submitUser, "wrong-one"), 535, "5.7.8")
	c.cmd("AUTH LOGIN "+base64.StdEncoding.EncodeToString([]byte(submitUser)), 334, "UGFzc3dvcmQ6")
	c.cmd(base64.StdEncoding.EncodeToString([]byte("wrong-two")), 535)
	c.cmd("AUTH PLAIN "+plain("nobody@example.com", "wrong-three"), 421, "Too many failed logins")
	c.expectClosed()
	logs := s.logs.String()
	for _, secret := range []string{"wrong-one", "wrong-two", "wrong-three", "nobody@", submitPass} {
		if strings.Contains(logs, secret) {
			t.Fatalf("%q reached the log", secret)
		}
	}
	if n := s.waits.of(time.Second); n != 3 {
		t.Fatalf("%d waits after failures", n)
	}
	// Each failed login writes the ban tool's line (#1689 S1), in the same fixed shape as imap and pop3. The test's
	// connection is a pipe, so remote_ip is empty here; on a real connection it is the client address.
	for _, attempt := range []string{"1", "2", "3"} {
		line := `"msg":"smtp login failed","trace_id":"[^"]+","remote_ip":"[0-9a-fA-F.:]*","attempt":` + attempt + `[,}]`
		if !regexp.MustCompile(line).MatchString(logs) {
			t.Fatalf("no failed login line %s in the ban tool's shape: %s", attempt, logs)
		}
	}
	// AUTH inside a transaction, and on port 25.
	d := s.startTLS(t)
	d.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	d.cmd("MAIL FROM:<known@example.com>", 250)
	d.cmd("RSET", 250)
	port25, _ := newTestServer(t, nil, nil, nil)
	e := ehlo(t, port25)
	e.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 502)
}

// Failed logins for one user name slow its next attempts down, from any session; never a lock.
func TestSubmissionFailuresPerAccount(t *testing.T) {
	const delay = 7 * time.Second
	s := newSubmitServer(t, false, func(c *Config) {
		c.AuthFailuresPerAccount, c.AccountFailureDelay, c.MaxAuthFailures = 2, delay, 10
	})
	other := newSubmitServer(t, true, nil)
	s.ShareLimits(other.Server)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, "wrong"), 535)
	c.cmd("AUTH PLAIN "+plain("KNOWN@example.com", "wrong"), 535)
	if s.waits.of(delay) != 0 {
		t.Fatal("slowed down before the limit")
	}
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235) // the right password still works
	if s.waits.of(delay) != 1 || s.Counters()[CountAuthSlowed] != 1 {
		t.Fatalf("waits %v", s.waits.d)
	}
	if other.authFails != s.authFails {
		t.Fatal("ShareLimits did not share the failures")
	}
}

func TestAuthFailuresPerSourceAndBounds(t *testing.T) {
	cfg := testConfig()
	cfg.AuthFailuresPerSource, cfg.AuthFailureWindow, cfg.TrackedSources = 2, time.Minute, 2
	f := newAuthFailures(cfg)
	now := time.Now()
	src := sourceFailKey(netip.MustParsePrefix("192.0.2.1/32"))
	f.fail(src, now)
	f.fail(src, now)
	if !f.over(src, 2, now) || f.over(src, 2, now.Add(time.Minute)) {
		t.Fatal("the window is wrong")
	}
	f.fail(f.nameKey("a@example.com"), now)
	f.fail(f.nameKey("b@example.com"), now)
	f.fail(f.nameKey("c@example.com"), now) // full: not counted
	if f.over(f.nameKey("c@example.com"), 1, now) || !f.over(f.nameKey("A@example.com"), 1, now) {
		t.Fatal("the table is not bounded, or names are case-sensitive")
	}
	if strings.Contains(f.nameKey("a@example.com"), "example") {
		t.Fatal("a name is kept in clear text")
	}
}

func TestSubmissionConfig(t *testing.T) {
	serverTLS, _ := testTLS(t)
	log := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	cfg := DefaultSubmissionConfig(testHost, true)
	cfg.TLS = serverTLS
	if _, err := NewSubmission(cfg, nil, fakeRecipients{}, &fakeDeliverer{}, log); err == nil {
		t.Fatal("no authenticator accepted")
	}
	cfg.TLS = nil
	if _, err := NewSubmission(cfg, &fakeLogins{}, fakeRecipients{}, &fakeDeliverer{}, log); err == nil {
		t.Fatal("no certificate accepted")
	}
	port25 := testConfig()
	port25.ImplicitTLS, port25.TLS = true, serverTLS
	if port25.Validate() == nil {
		t.Fatal("implicit TLS without submission accepted")
	}
	for name, change := range map[string]func(*Config){
		"failures 0":    func(c *Config) { c.MaxAuthFailures = 0 },
		"per source":    func(c *Config) { c.AuthFailuresPerSource = 101 },
		"window":        func(c *Config) { c.AuthFailureWindow = 25 * time.Hour },
		"per account":   func(c *Config) { c.AuthFailuresPerAccount = 1001 },
		"account delay": func(c *Config) { c.AccountFailureDelay = 2 * time.Minute },
		"failure delay": func(c *Config) { c.AuthFailureDelay = time.Minute },
	} {
		c := DefaultSubmissionConfig(testHost, false)
		c.TLS = serverTLS
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The header fixer adds only what is missing, finds fields in any case and only at the start of a line, and
// passes a header section longer than it scans on unchanged.
func TestHeaderFixer(t *testing.T) {
	now := time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC)
	run := func(chunks ...string) string {
		d := &fakeDeliverer{}
		del, _ := d.Open(context.Background(), &Envelope{})
		h := newHeaderFixer(del, now, "tr_x", testHost)
		for _, c := range chunks {
			if _, err := h.Write([]byte(c)); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		return string(d.messages[0])
	}
	add := "Date: Sun, 06 Dec 2026 06:00:00 +0000\r\nMessage-ID: <tr_x@" + testHost + ">\r\n"
	for _, tc := range []struct {
		name   string
		chunks []string
		want   string
	}{
		{"split over writes", []string{"Subj", "ect: a\r\n\r", "\nbody\r\n"}, add + "Subject: a\r\n\r\nbody\r\n"},
		{"has both", []string{"DATE: x\r\nMessage-Id: <y@example.com>\r\n\r\nb\r\n"}, "DATE: x\r\nMessage-Id: <y@example.com>\r\n\r\nb\r\n"},
		{"only in a folded line", []string{"Subject: a\r\n Date: x\r\n\r\n"}, add + "Subject: a\r\n Date: x\r\n\r\n"},
		{"in the body", []string{"Subject: a\r\n\r\nDate: x\r\nMessage-ID: y\r\n"}, add + "Subject: a\r\n\r\nDate: x\r\nMessage-ID: y\r\n"},
		{"header only", []string{"Subject: a\r\n"}, add + "Subject: a\r\n"},
		{"no header", []string{"\r\nbody\r\n"}, add + "\r\nbody\r\n"},
		{"empty", nil, add},
		{"our verdict forged, folded and split", []string{"Subject: a\r\nAuthentication-Results: MX.example.com;\r\n\tspf=pa", "ss\r\nX: y\r\n\r\nAuthentication-Results: mx.example.com; body\r\n"},
			add + "Subject: a\r\nX: y\r\n\r\nAuthentication-Results: mx.example.com; body\r\n"},
		{"forged in every form", []string{"authentication-results :(c (nested\\)) )mx.example.com (x); dkim=pass\r\n" +
			"Authentication-Results: \"mx.example.com\"; spf=pass\r\nAuthentication-Results: mx.example.com\r\nSubject: a\r\n" +
			"Authentication-Results: \"mx.ex\\ample.com\" 1; none\r\n\r\n"}, add + "Subject: a\r\n\r\n"},
		{"another server's verdict and lookalikes stay", []string{"Authentication-Results: mx.example.org; spf=pass\r\n" +
			"Authentication-Results: mx.example.com.evil.example; spf=pass\r\nX-Authentication-Results: mx.example.com; spf=pass\r\n" +
			"Authentication-Results: (unterminated mx.example.com; spf=pass\r\n\r\n"},
			add + "Authentication-Results: mx.example.org; spf=pass\r\nAuthentication-Results: mx.example.com.evil.example; spf=pass\r\n" +
				"X-Authentication-Results: mx.example.com; spf=pass\r\nAuthentication-Results: (unterminated mx.example.com; spf=pass\r\n\r\n"},
		{"forged and no blank line", []string{"Date: x\r\nMessage-ID: <y@example.com>\r\nAuthentication-Results: mx.example.com; auth=pass"},
			"Date: x\r\nMessage-ID: <y@example.com>\r\n"},
	} {
		if got := run(tc.chunks...); got != tc.want {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	long := "X-Long: " + strings.Repeat("a", maxHeaderFix) + "\r\n\r\nbody\r\n"
	if got := run(long[:1000], long[1000:]); got != long {
		t.Fatal("a long header section was changed")
	}
	long = "Authentication-Results: mx.example.com; spf=pass\r\n" + long
	if got := run(long); got != long {
		t.Fatal("a long header section was changed")
	}
}
