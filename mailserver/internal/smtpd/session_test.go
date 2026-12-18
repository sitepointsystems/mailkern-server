package smtpd

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

func TestTheGreetingAndEhloAnnounceTheExtensions(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := greeted(t, srv)
	text := c.cmd("EHLO client.example.org", 250)
	want := testHost + "\nPIPELINING\nSIZE 26214400\n8BITMIME\nENHANCEDSTATUSCODES"
	if text != want {
		t.Fatalf("EHLO said %q, want %q", text, want)
	}
	c.cmd("HELO client.example.org", 250, testHost)
	c.cmd("HELP", 214, "EHLO HELO MAIL RCPT DATA RSET NOOP QUIT VRFY HELP")
	c.cmd("QUIT", 221, "2.0.0")
	c.expectClosed()
}

func TestAMessageIsHandedOverWithItsEnvelopeAndExactBytes(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org> BODY=8BITMIME SIZE=100", 250, "2.1.0")
	c.cmd("RCPT TO:<known@example.com>", 250, "2.1.5")
	c.cmd("RCPT TO:<other@EXAMPLE.com>", 250, "2.1.5")
	c.cmd("RCPT TO:<known@example.com>", 250, "2.1.5") // a repeat is accepted once
	c.cmd("DATA", 354)
	c.send("Subject: caf\xc3\xa9\r\n\r\n..a line that starts with a dot\r\n.\r\n")
	text := c.expect(250, "2.0.0", "queued as tr_")
	trace := text[strings.Index(text, "tr_"):]
	if !traceid.Valid(trace) || !strings.HasSuffix(trace, ".1") {
		t.Fatalf("the reply's trace id %q is not a message trace id", trace)
	}

	c.cmd("MAIL FROM:<>", 250)
	c.cmd("RCPT TO:<nobody@example.com>", 550, "5.1.1")
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(".\r\n")
	second := c.expect(250, "queued as")
	c.cmd("QUIT", 221)

	_, committed, _ := del.counts()
	if committed != 2 {
		t.Fatalf("%d messages handed over, want 2", committed)
	}
	if got := string(del.messages[0]); got != "Subject: caf\xc3\xa9\r\n\r\n.a line that starts with a dot\r\n" {
		t.Fatalf("the bytes handed over: %q", got)
	}
	if len(del.messages[1]) != 0 {
		t.Fatalf("an empty message became %q", del.messages[1])
	}
	env := del.envs[0]
	if env.TraceID != trace || env.SessionTraceID+".1" != trace || !traceid.Valid(env.SessionTraceID) {
		t.Fatalf("trace ids: %q %q, reply %q", env.TraceID, env.SessionTraceID, trace)
	}
	if !strings.HasSuffix(second, env.SessionTraceID+".2") {
		t.Fatalf("the second message's reply %q does not carry %s.2", second, env.SessionTraceID)
	}
	if env.From.Address() != "sender@example.org" || env.Body != "8BITMIME" || env.DeclaredSize != 100 || env.Helo != "client.example.org" || !env.ESMTP || env.TLS {
		t.Fatalf("envelope: %+v", env)
	}
	if len(env.Recipients) != 2 || env.Recipients[0].Address() != "known@example.com" || env.Recipients[1].Address() != "other@example.com" {
		t.Fatalf("recipients: %+v", env.Recipients)
	}
	if env.ReceivedAt.IsZero() || !del.envs[1].From.Null || del.envs[1].Body != "7BIT" {
		t.Fatalf("second envelope: %+v", del.envs[1])
	}
}

func TestLocalDomainsAcceptTheirRecipientsAndDeferAllWithoutDomains(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, NewLocalDomains([]string{"example.com"}), del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<anyone@example.com>", 250)
	c.cmd("RCPT TO:<Postmaster>", 250)
	c.cmd("RCPT TO:<anyone@example.net>", 550, "5.7.1", "Relaying denied")
	c.cmd("DATA", 354)
	c.send("Subject: test\r\n\r\nbody\r\n.\r\n")
	c.expect(250, "queued as tr_")
	if n := srv.Counters()[CountDelivered]; n != 1 || len(del.envs[0].Recipients) != 2 {
		t.Fatalf("%d messages handed over, envelopes %+v", n, del.envs)
	}

	nobody, _ := newTestServer(t, nil, NewLocalDomains(nil), &fakeDeliverer{})
	c = ehlo(t, nobody)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<anyone@example.com>", 451, "4.3.0")
}

func TestCommandsOutOfOrderAreRefused(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := greeted(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 503, "5.5.1", "EHLO or HELO first")
	c.cmd("RCPT TO:<known@example.com>", 503, "5.5.1")
	c.cmd("DATA", 503, "5.5.1")
	c.cmd("EHLO client.example.org", 250)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("MAIL FROM:<sender@example.org>", 503, "Sender already given")
	c.cmd("DATA", 554, "5.5.1", "No valid recipients")
	c.cmd("RSET", 250)
	c.cmd("RCPT TO:<known@example.com>", 503)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("EHLO client.example.org", 250) // EHLO resets the transaction too
	c.cmd("RCPT TO:<known@example.com>", 503)
	if n := srv.Counters()[CountBadSequence]; n != 7 {
		t.Fatalf("bad sequence counted %d times, want 7", n)
	}
}

func TestTheSmallCommands(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := greeted(t, srv)
	c.cmd("NOOP", 250, "2.0.0")
	c.cmd("NOOP with an argument", 250)
	c.cmd("VRFY known", 252, "2.0.0")
	c.cmd("VRFY", 501, "5.5.4")
	for _, verb := range []string{"EXPN list", "ETRN example.com", "TURN", "BDAT 10 LAST", "AUTH PLAIN"} {
		c.cmd(verb, 502, "5.5.1", "is not supported")
	}
	c.cmd("STARTTLS", 502, "5.5.1")
	c.cmd("RSET now", 501)
	c.cmd("DATA now", 501)
	c.cmd("XYZZY", 500, "5.5.2")
	c.cmd("EHLO", 501, "Syntax: EHLO hostname")
	c.cmd("HELO two words", 501)
	c.cmd("EHLO "+strings.Repeat("a", 256), 501)
	c.cmd("MAIL FROM:<x@example.org>", 503)
	c.cmd("EHLO [192.0.2.1]", 250)
	c.cmd("quit", 221)
	c.expectClosed()
}

// The no-open-relay cases of e2e test 3 (docs/MAILSERVER.md, section 8), as Go tests: an outside domain, %
// routes, source routes, quoted local parts, ! paths and address literals are all refused, and nothing is
// handed over.
func TestThePort25ListenerIsNoOpenRelay(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	cases := []string{
		"<someone@example.net>",
		"<someone@EXAMPLE.NET>",
		"<someone%example.net@example.com>",
		"<known%example.com@example.com>",
		"<@example.com:someone@example.net>",
		"<@example.com,@relay.example.com:known@example.com>",
		`<"someone@example.net"@example.com>`,
		`<"someone>"@example.com>`,
		`<"known"@example.com>`,
		"<example.net!someone@example.com>",
		"<known@[192.0.2.1]>",
		"<known@[IPv6:2001:db8::1]>",
		"<known@example.com.example.net>",
	}
	for _, path := range cases {
		c.cmd("RCPT TO:"+path, 550, "5.7.1", "Relaying denied")
	}
	c.cmd("DATA", 554, "No valid recipients")
	if opened, _, _ := del.counts(); opened != 0 {
		t.Fatalf("the deliverer was opened %d times", opened)
	}
	if n := srv.Counters()[CountRelayDenied]; n != uint64(len(cases)) {
		t.Fatalf("relay refusals counted %d, want %d", n, len(cases))
	}
}

func TestRecipientsAreRefusedOrDeferredAsTheLookupSays(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<nobody@example.com>", 550, "5.1.1")
	c.cmd("RCPT TO:<someone@later.example.com>", 451, "4.3.0")
	c.cmd("RCPT TO:known@example.com", 501, "5.5.4")
	c.cmd("RCPT TO:<>", 501, "5.1.3")
	c.cmd("RCPT TO:<a..b@example.com>", 501, "5.1.3")
	c.cmd("RCPT TO:<"+strings.Repeat("a", 64)+"@"+strings.Repeat("b", 200)+".example>", 501, "5.1.3", "too long")
	c.cmd("RCPT TO:<known@example.com> NOTIFY=NEVER", 555, "5.5.4")
	c.cmd("RCPT FROM:<known@example.com>", 501, "5.5.4")
	c.cmd("RCPT TO:<caf\xc3\xa9@example.com>", 500, "printable ASCII")
	counts := srv.Counters()
	if counts[CountUnknownRecipient] != 1 || counts[CountRecipientTempFail] != 1 {
		t.Fatalf("counters: %v", counts)
	}
}

func TestTheSenderIsParsedStrictly(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := ehlo(t, srv)
	c.cmd(`MAIL FROM:<"quoted"@example.org>`, 553, "5.1.7")
	c.cmd("MAIL FROM:<a@b@example.org>", 501, "5.1.7")
	c.cmd("MAIL FROM:sender@example.org", 501, "5.5.4")
	c.cmd("MAIL TO:<sender@example.org>", 501, "5.5.4")
	c.cmd("MAIL FROM:<sender@example.org> BODY=BINARYMIME", 555, "5.5.4")
	c.cmd("MAIL FROM:<sender@example.org> SMTPUTF8", 555, "5.5.4", "SMTPUTF8 is not supported")
	c.cmd("MAIL FROM:<sender@example.org> SIZE=ten", 501, "5.5.4")
	c.cmd("MAIL FROM:<sender@example.org> SIZE=26214401", 552, "5.3.4")
	c.cmd("MAIL FROM:<sender@example.org> SIZE=1 SIZE=2", 555)
	// A source route in the reverse-path is ignored, as RFC 5321 allows.
	c.cmd("MAIL FROM:<@relay.example.org:sender@example.org>", 250)
	c.cmd("RSET", 250)
	c.cmd("HELO client.example.org", 250)
	c.cmd("MAIL FROM:<sender@example.org> SIZE=10", 555, "not recognised")
	c.cmd("MAIL FROM:<sender@example.org>", 250)
}

func TestTheMessageSizeIsEnforcedAndTheSessionGoesOn(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, func(c *Config) { c.MaxMessageSize = 1000 }, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	line := strings.Repeat("x", 98) + "\r\n" // 100 bytes
	c.send(strings.Repeat(line, 10) + ".\r\n")
	c.expect(250) // exactly the limit
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(strings.Repeat(line, 50) + ".\r\n")
	c.expect(552, "5.3.4", "at most 1000 bytes", "(trace tr_")
	c.cmd("NOOP", 250)
	_, committed, aborted := del.counts()
	if committed != 1 || aborted != 1 {
		t.Fatalf("committed %d, aborted %d", committed, aborted)
	}
	del.mu.Lock()
	written := del.written
	del.mu.Unlock()
	if written > 2000 {
		t.Fatalf("%d bytes were written to the deliveries; the limit is 1000 each", written)
	}
}

func TestLineLimits(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("NOOP "+strings.Repeat("a", MaxCommandLine-2-5), 250)
	c.cmd("NOOP "+strings.Repeat("a", MaxCommandLine-2-5+1), 500, "5.5.2", "Line too long")
	c.cmd("NOOP "+strings.Repeat("a", 5000), 500, "Line too long") // longer than the read buffer
	c.cmd("NOOP", 250)

	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(strings.Repeat("x", 998) + "\r\n." + strings.Repeat("y", 998) + "\r\n.\r\n") // 1000 with CRLF; stuffed
	c.expect(250)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(strings.Repeat("x", 999) + "\r\nmore\r\n.\r\n")
	c.expect(554, "5.6.0", "longer than 1000")
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(strings.Repeat("x", 10000) + "\r\n.\r\n")
	c.expect(554, "5.6.0")
	if _, committed, aborted := del.counts(); committed != 1 || aborted != 2 {
		t.Fatalf("committed %d, aborted %d", committed, aborted)
	}
	if got := del.messages[0]; len(got) != 2000 || got[1000] != 'y' {
		t.Fatalf("the stuffed line was not unstuffed: %d bytes", len(got))
	}
}

func TestALineWithoutEndIsCut(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := ehlo(t, srv)
	// net.Pipe has no buffer: the write blocks once the server stops reading, so it runs on its own.
	flood := "NOOP " + strings.Repeat("a", maxDiscardedLine+4*readBufferSize)
	go func() { _, _ = c.conn.Write([]byte(flood)) }()
	c.expect(421, "4.7.0", "Line far too long")
	c.expectClosed()
}

func TestBareLineEndsCloseTheSession(t *testing.T) {
	for name, script := range map[string][]string{
		"a bare LF ends a command":     {"NOOP\n"},
		"a bare CR inside a command":   {"NO\rOP\r\n"},
		"a bare LF inside DATA":        {"MAIL FROM:<s@example.org>\r\n", "RCPT TO:<known@example.com>\r\n", "DATA\r\n", "Subject: x\n\r\n.\r\n"},
		"a bare CR inside DATA":        {"MAIL FROM:<s@example.org>\r\n", "RCPT TO:<known@example.com>\r\n", "DATA\r\n", "Subject: x\r\r\n.\r\n"},
		"the smuggling end <LF>.<LF>":  {"MAIL FROM:<s@example.org>\r\n", "RCPT TO:<known@example.com>\r\n", "DATA\r\n", "Subject: x\r\n\r\nbody\n.\nMAIL FROM:<x@example.org>\r\n"},
		"the smuggling end <CR>.<CR>":  {"MAIL FROM:<s@example.org>\r\n", "RCPT TO:<known@example.com>\r\n", "DATA\r\n", "body\r.\rMAIL FROM:<x@example.org>\r\n"},
		"a bare LF behind a long line": {"NOOP " + strings.Repeat("a", 6000) + "\n"},
		"a bare CR inside a long line": {"NOOP " + strings.Repeat("a", 5000) + "\rb" + strings.Repeat("c", 5000) + "\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			del := &fakeDeliverer{}
			srv, _ := newTestServer(t, nil, nil, del)
			c := ehlo(t, srv)
			for i, part := range script {
				if i == len(script)-1 {
					// The server stops reading at the bare CR or LF; net.Pipe has no buffer for the rest.
					go func() { _, _ = io.WriteString(c.conn, part) }()
					break
				}
				c.send(part)
				c.reply()
			}
			c.expect(521, "5.5.2", "Bare CR or LF")
			c.expectClosed()
			if _, committed, _ := del.counts(); committed != 0 {
				t.Fatal("a message was handed over")
			}
			if srv.Counters()[CountBareLineEnding] != 1 {
				t.Fatalf("counters: %v", srv.Counters())
			}
		})
	}
}

func TestPipelinedCommandsAreAnsweredInOrder(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	c := greeted(t, srv)
	c.send("EHLO client.example.org\r\nMAIL FROM:<sender@example.org>\r\nRCPT TO:<known@example.com>\r\nRCPT TO:<nobody@example.com>\r\nRCPT TO:<other@example.com>\r\nDATA\r\n")
	for _, want := range []int{250, 250, 250, 550, 250, 354} {
		if code, text := c.reply(); code != want {
			t.Fatalf("got %d %q, want %d", code, text, want)
		}
	}
	c.send("hello\r\n.\r\nRSET\r\nNOOP\r\nQUIT\r\n")
	for _, want := range []int{250, 250, 250, 221} {
		if code, text := c.reply(); code != want {
			t.Fatalf("got %d %q, want %d", code, text, want)
		}
	}
	c.expectClosed()
	if len(del.envs) != 1 || len(del.envs[0].Recipients) != 2 {
		t.Fatalf("envelopes: %+v", del.envs)
	}
}

func TestStartTLSIsOfferedOnlyWithAConfigAndResetsTheSession(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	del := &fakeDeliverer{}
	srv, logs := newTestServer(t, func(c *Config) { c.TLS = serverTLS }, nil, del)
	c := greeted(t, srv)
	if text := c.cmd("EHLO client.example.org", 250); !strings.HasSuffix(text, "\nSTARTTLS") {
		t.Fatalf("STARTTLS is not offered: %q", text)
	}
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("STARTTLS", 220, "2.0.0")
	tc := tls.Client(c.conn, clientTLS)
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if v := tc.ConnectionState().Version; v < tls.VersionTLS12 {
		t.Fatalf("TLS version %x", v)
	}
	c.conn, c.r = tc, bufio.NewReader(tc)
	c.cmd("RCPT TO:<known@example.com>", 503) // the transaction before TLS is gone
	c.cmd("MAIL FROM:<sender@example.org>", 503, "EHLO or HELO first")
	if text := c.cmd("EHLO client.example.org", 250); strings.Contains(text, "STARTTLS") {
		t.Fatalf("STARTTLS is offered again: %q", text)
	}
	c.cmd("STARTTLS", 503, "already active")
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("secret-body-marker\r\n.\r\n")
	c.expect(250)
	if !del.envs[0].TLS {
		t.Fatal("the envelope does not say TLS")
	}
	c.cmd("QUIT", 221)
	if !strings.Contains(logs.String(), `"msg":"smtp tls"`) || !strings.Contains(logs.String(), `"version":"TLS 1.3"`) {
		t.Fatalf("the TLS event is not logged:\n%s", logs.String())
	}
}

func TestTLSBelow12IsRefusedWhateverTheConfigSays(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	serverTLS.MinVersion = tls.VersionTLS10
	srv, _ := newTestServer(t, func(c *Config) { c.TLS = serverTLS }, nil, nil)
	if srv.cfg.TLS.MinVersion != tls.VersionTLS12 || serverTLS.MinVersion != tls.VersionTLS10 {
		t.Fatalf("the server's minimum is %x; the caller's config became %x", srv.cfg.TLS.MinVersion, serverTLS.MinVersion)
	}
	c := ehlo(t, srv)
	c.cmd("STARTTLS", 220)
	clientTLS.MaxVersion = tls.VersionTLS11
	clientTLS.MinVersion = tls.VersionTLS10
	if err := tls.Client(c.conn, clientTLS).Handshake(); err == nil {
		t.Fatal("a TLS 1.1 handshake succeeded")
	}
	_ = c.conn.Close()
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end")
	}
	if srv.Counters()[CountTLSHandshakeFailed] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestCommandsPipelinedBehindStartTLSEndTheSession(t *testing.T) {
	serverTLS, _ := testTLS(t)
	srv, _ := newTestServer(t, func(c *Config) { c.TLS = serverTLS }, nil, nil)
	c := ehlo(t, srv)
	c.send("STARTTLS\r\nMAIL FROM:<injected@example.org>\r\n")
	c.expect(554, "before the TLS handshake")
	c.expectClosed()
	if srv.Counters()[CountPipelinedStartTLS] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestADelivererReplyCannotInjectALine(t *testing.T) {
	del := &fakeDeliverer{commitErr: Reply{554, "5.7.1", "refused\r\n250 2.0.0 Ok"}}
	srv, _ := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(".\r\n")
	c.expect(554, "refused??250 2.0.0 Ok (trace tr_")
	c.cmd("NOOP", 250)
}

func TestDelivererErrorsBecomeTemporaryFailures(t *testing.T) {
	del := &fakeDeliverer{openErr: errors.New("disk full")}
	srv, _ := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 451, "4.3.0", "Local error", "(trace tr_")
	del.mu.Lock()
	del.openErr = nil
	del.commitErr = errors.New("disk full")
	del.mu.Unlock()
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(".\r\n")
	if text := c.expect(451, "4.3.0"); strings.Contains(text, "disk") {
		t.Fatalf("an internal error reached the client: %q", text)
	}
}

func TestAPanicEndsOnlyItsSession(t *testing.T) {
	del := &fakeDeliverer{panicText: "secret-panic-marker"}
	srv, logs := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.send("DATA\r\n")
	c.expectClosed()
	if srv.Counters()[CountPanics] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
	if strings.Contains(logs.String(), "secret-panic-marker") {
		t.Fatal("the panic value was logged")
	}
	del.mu.Lock()
	del.panicText = ""
	del.mu.Unlock()
	ehlo(t, srv).cmd("NOOP", 250)
}

func TestTheLogHasTheTraceIdButNoAddressOrBody(t *testing.T) {
	del := &fakeDeliverer{}
	srv, logs := newTestServer(t, nil, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<secret-sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("RCPT TO:<secret-unknown@example.com>", 550)
	c.cmd("DATA", 354)
	c.send("Subject: secret-subject\r\n\r\nsecret-body\r\n.\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)
	c.expectClosed()
	out := logs.String()
	for _, secret := range []string{"secret-sender", "known@", "secret-unknown", "secret-subject", "secret-body"} {
		if strings.Contains(out, secret) {
			t.Fatalf("the log has %q:\n%s", secret, out)
		}
	}
	trace := del.envs[0].SessionTraceID
	for _, want := range []string{`"msg":"smtp connected"`, `"msg":"smtp helo"`, `"msg":"smtp mail"`, `"msg":"smtp rcpt"`, `"msg":"smtp data"`, `"msg":"smtp closed"`, `"trace_id":"` + trace + `"`, `"reason":"quit"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("the log lacks %s:\n%s", want, out)
		}
	}
}

// Limits per session.

func TestTooManyCommandsCloseTheSession(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.MaxCommands = 3 }, nil, nil)
	c := greeted(t, srv)
	c.cmd("NOOP", 250)
	c.cmd("NOOP", 250)
	c.cmd("NOOP", 250)
	c.cmd("NOOP", 421, "4.7.0", "Too many commands")
	c.expectClosed()
	if srv.Counters()[CountTooManyCommands] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestTooManyRecipientsPerMessageAndPerSession(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) {
		c.MaxRecipientsPerMessage = 2
		c.MaxRecipientsPerSession = 4
	}, NewLocalDomains([]string{"example.com"}), &fakeDeliverer{})
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<a@example.com>", 250)
	c.cmd("RCPT TO:<b@example.com>", 250)
	c.cmd("RCPT TO:<c@example.com>", 452, "4.5.3", "for this message")
	c.cmd("RSET", 250)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<d@example.com>", 250)
	c.cmd("RCPT TO:<e@example.com>", 452, "4.5.3", "in this session")
	if srv.Counters()[CountTooManyRecipients] != 2 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestTooManyMessagesCloseTheSession(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.MaxMessages = 2 }, nil, nil)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RSET", 250)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RSET", 250)
	c.cmd("MAIL FROM:<sender@example.org>", 421, "Too many messages")
	c.expectClosed()
}

func TestAnIdleClientIsDropped(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.IdleTimeout = 150 * time.Millisecond }, nil, nil)
	c := ehlo(t, srv)
	start := time.Now()
	c.expect(421, "4.4.2", "Idle timeout")
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("dropped after %v", d)
	}
	c.expectClosed()
	if srv.Counters()[CountIdleTimeout] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestAStalledMessageIsDroppedAfterTheDataTimeout(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, func(c *Config) { c.DataTimeout = 150 * time.Millisecond }, nil, del)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<sender@example.org>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: half a message\r\n")
	c.expect(421, "Idle timeout")
	c.expectClosed()
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d, aborted %d", committed, aborted)
	}
}

func TestTheSessionTimeLimitHoldsForABusyClient(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.SessionTimeout = 300 * time.Millisecond }, nil, nil)
	c := greeted(t, srv)
	// The writer runs on its own: the 421 can come while a NOOP is on its way, and net.Pipe has no buffer.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if _, err := io.WriteString(c.conn, "NOOP\r\n"); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if code, text := c.reply(); code == 421 {
			if !strings.Contains(text, "Session time limit") {
				t.Fatalf("421 %q", text)
			}
			c.expectClosed()
			if srv.Counters()[CountSessionTimeout] != 1 {
				t.Fatalf("counters: %v", srv.Counters())
			}
			return
		}
	}
	t.Fatal("the session outlived its limit")
}

func TestErrorsAreTarpittedThenTheSessionIsDropped(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) {
		c.ErrorsBeforeTarpit = 1
		c.TarpitDelay = 150 * time.Millisecond
		c.MaxErrors = 4
	}, nil, nil)
	c := greeted(t, srv)
	timed := func(line string, code int) time.Duration {
		start := time.Now()
		c.cmd(line, code)
		return time.Since(start)
	}
	if d := timed("XYZZY", 500); d > 100*time.Millisecond {
		t.Fatalf("the first error waited %v", d)
	}
	if d := timed("NOOP", 250); d > 100*time.Millisecond {
		t.Fatalf("a good command waited %v", d)
	}
	for i := 2; i <= 3; i++ {
		if d := timed("XYZZY", 500); d < 140*time.Millisecond {
			t.Fatalf("error %d was not delayed: %v", i, d)
		}
	}
	c.cmd("XYZZY", 421, "4.7.0", "Too many errors")
	c.expectClosed()
	counts := srv.Counters()
	if counts[CountTarpitted] != 2 || counts[CountTooManyErrors] != 1 {
		t.Fatalf("counters: %v", counts)
	}
}

func TestAClientThatTalksBeforeTheGreetingIsDropped(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.GreetingDelay = 300 * time.Millisecond }, nil, nil)
	c := pipe(t, srv)
	c.send("EHLO eager.example.org\r\n")
	c.expect(554, "5.7.0", "before the greeting")
	c.expectClosed()
	if srv.Counters()[CountEarlyTalker] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}

	patient := pipe(t, srv)
	start := time.Now()
	patient.expect(220)
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Fatalf("greeted after %v", d)
	}
	patient.cmd("EHLO patient.example.org", 250)
}

func TestAnHTTPRequestEndsTheSession(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	c := greeted(t, srv)
	c.cmd("GET / HTTP/1.1", 421, "This is an SMTP server")
	c.expectClosed()
	if srv.Counters()[CountHTTPCommand] != 1 {
		t.Fatalf("counters: %v", srv.Counters())
	}
}

func TestTheSizeAnnouncedIsTheSetting(t *testing.T) {
	srv, _ := newTestServer(t, func(c *Config) { c.MaxMessageSize = 12345 }, nil, nil)
	c := greeted(t, srv)
	if text := c.cmd("EHLO client.example.org", 250); !strings.Contains(text, "\nSIZE "+strconv.Itoa(12345)+"\n") {
		t.Fatalf("EHLO: %q", text)
	}
}

func TestAShutdownEndsAWaitingSessionWith421(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	c := pipeCtx(t, ctx, srv)
	c.expect(220)
	c.cmd("EHLO client.example.org", 250)
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
		srv.wake()
	}()
	c.expect(421, "4.3.2", "shutting down")
	c.expectClosed()
}

// While the certificate is not there yet (the ACME client's first order, M1.21), STARTTLS is neither offered nor
// taken; once it is, the next session gets it, without a restart.
func TestStartTLSWaitsForTheCertificate(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	var ready atomic.Bool
	srv, _ := newTestServer(t, func(c *Config) { c.TLS, c.TLSReady = serverTLS, ready.Load }, nil, &fakeDeliverer{})
	c := greeted(t, srv)
	if text := c.cmd("EHLO client.example.org", 250); strings.Contains(text, "STARTTLS") {
		t.Fatalf("STARTTLS offered without a certificate: %q", text)
	}
	c.cmd("STARTTLS", 502, "5.5.1")
	c.cmd("QUIT", 221)
	ready.Store(true)
	c = greeted(t, srv)
	if text := c.cmd("EHLO client.example.org", 250); !strings.HasSuffix(text, "\nSTARTTLS") {
		t.Fatalf("STARTTLS is not offered: %q", text)
	}
	c.cmd("STARTTLS", 220, "2.0.0")
	if err := tls.Client(c.conn, clientTLS).Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
}
