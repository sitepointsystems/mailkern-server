// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package forward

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
	"math/big"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

// The fake receiver: an SMTP server on loopback. No test here connects anywhere else.

type received struct {
	from, to string // the arguments of MAIL and RCPT
	data     []byte
	tls      bool
}

type fakeMX struct {
	port    uint16
	cert    tls.Certificate
	noTLS   bool
	ext     []string          // the EHLO lines after STARTTLS
	answers map[string]string // by verb, "GREETING" and "END" (of the data); "DROP" closes the connection
	hold    chan struct{}     // when set, the end of the data waits for it

	mu       sync.Mutex
	mails    []received
	sessions int
	commands []string
}

var testCA = sync.OnceValues(func() (*x509.Certificate, *ecdsa.PrivateKey) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	ca, _ := x509.ParseCertificate(der)
	return ca, key
})

func testCert(t *testing.T, name string) tls.Certificate {
	t.Helper()
	ca, caKey := testCA()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// startMX listens on ip and port (0 for any).
func startMX(t *testing.T, ip string, port uint16, change func(*fakeMX)) *fakeMX {
	t.Helper()
	ln, err := net.Listen("tcp", netip.AddrPortFrom(netip.MustParseAddr(ip), port).String())
	if err != nil {
		t.Fatal(err)
	}
	m := &fakeMX{port: netip.MustParseAddrPort(ln.Addr().String()).Port(), cert: testCert(t, "mx1.example.net"),
		ext: []string{"SIZE 52428800", "8BITMIME"}, answers: map[string]string{}}
	if change != nil {
		change(m)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				m.serve(c)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return m
}

func (m *fakeMX) answer(verb, usual string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.answers[verb]; ok {
		return a
	}
	return usual
}

func (m *fakeMX) set(verb, answer string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if answer == "" {
		delete(m.answers, verb)
	} else {
		m.answers[verb] = answer
	}
}

func (m *fakeMX) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	m.mu.Lock()
	m.sessions++
	m.mu.Unlock()
	r := bufio.NewReader(c)
	var got received
	say := func(verb, usual string) bool {
		a := m.answer(verb, usual)
		if a == "DROP" {
			return false
		}
		_, err := io.WriteString(c, a+"\r\n")
		return err == nil
	}
	if !say("GREETING", "220 mx1.example.net ready") {
		return
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		m.mu.Lock()
		m.commands = append(m.commands, line)
		m.mu.Unlock()
		verb, _, _ := strings.Cut(line, " ")
		switch verb {
		case "EHLO":
			lines := []string{"mx1.example.net"}
			if got.tls {
				lines = append(lines, m.ext...)
			} else if !m.noTLS {
				lines = append(lines, "STARTTLS")
			}
			usual := ""
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				usual += "250" + sep + l + "\r\n"
			}
			if !say("EHLO", strings.TrimSuffix(usual, "\r\n")) {
				return
			}
		case "STARTTLS":
			if !say("STARTTLS", "220 go ahead") {
				return
			}
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{m.cert}})
			if tc.Handshake() != nil {
				return
			}
			c, r, got.tls = tc, bufio.NewReader(tc), true
		case "MAIL":
			got.from = strings.TrimPrefix(line, "MAIL FROM:")
			if !say("MAIL", "250 2.1.0 ok") {
				return
			}
		case "RCPT":
			got.to = strings.TrimPrefix(line, "RCPT TO:")
			if !say("RCPT", "250 2.1.5 ok") {
				return
			}
		case "DATA":
			if !say("DATA", "354 go on") {
				return
			}
			if a := m.answer("DATA", "354"); !strings.HasPrefix(a, "354") {
				continue
			}
			if m.answer("END", "") == "DROP EARLY" {
				_, _ = r.ReadString('\n')
				return
			}
			data, err := readData(r)
			if err != nil {
				return
			}
			got.data = data
			if m.hold != nil {
				<-m.hold
			}
			m.mu.Lock()
			m.mails = append(m.mails, got)
			m.mu.Unlock()
			if !say("END", "250 2.0.0 queued") {
				return
			}
		case "QUIT":
			_ = say("QUIT", "221 bye")
			return
		default:
			_ = say("OTHER", "500 what")
		}
	}
}

// readData reads up to the final dot, byte for byte (textproto's reader would turn CRLF into LF).
func readData(r *bufio.Reader) ([]byte, error) {
	var out bytes.Buffer
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		if string(line) == ".\r\n" {
			return out.Bytes(), nil
		}
		out.Write(bytes.TrimPrefix(line, []byte(".")))
	}
}

func (m *fakeMX) got() []received {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]received(nil), m.mails...)
}

// connections is how many there were. How many are open at a time is not known here: a server hears of a close later than
// the side that closes. openConns counts that.
func (m *fakeMX) connections() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions
}

func (m *fakeMX) command(i int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.commands[i]
}

// openConns counts the open connections of a sender on its own side: from the connect until Close has returned.
type openConns struct {
	mu         sync.Mutex
	open, most int
}

func (o *openConns) wrap(nc net.Conn) net.Conn {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.open++
	o.most = max(o.most, o.open)
	return &countedConn{Conn: nc, conns: o}
}

// counts is how many are open now, and the most there were at a time.
func (o *openConns) counts() (open, most int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.open, o.most
}

type countedConn struct {
	net.Conn
	conns *openConns
	once  sync.Once
}

func (c *countedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		c.conns.mu.Lock()
		defer c.conns.mu.Unlock()
		c.conns.open--
	})
	return err
}

func loopback(a netip.Addr) bool { return a.IsLoopback() }

func testZone() *dnsq.Zone {
	return dnsq.NewZone().Set("MX", "in.example.net", "mx1.example.net").Set("A", "mx1.example.net", "127.0.0.1")
}

func testSender(port uint16, zone *dnsq.Zone) *sender {
	ca, _ := testCA()
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return &sender{dns: zone, hostname: "mx.example.com", port: port, allow: loopback, roots: roots,
		times: timeouts{connect: 5 * time.Second, command: 5 * time.Second, chunk: 5 * time.Second, final: 5 * time.Second, total: 30 * time.Second}}
}

var (
	testTarget = target{address: "box@in.example.net", domain: "in.example.net"}
	testMsg    = []byte("X-Original-To: help@example.com\r\nFrom: Someone <someone@example.org>\r\nSubject: secret-subject\r\n\r\nsecret-body\r\n")
)

func sendTo(s *sender, from string, msg []byte) outcome {
	return s.send(context.Background(), testTarget, from, msg)
}

func TestTheMessageArrivesByteForByte(t *testing.T) {
	m := startMX(t, "127.0.0.1", 0, nil)
	s := testSender(m.port, testZone())
	big := bytes.NewBuffer(nil)
	big.WriteString("X-Original-To: help@example.com\r\nSubject: bl\xc3\xa5b\xc3\xa6r\r\n\r\n.\r\n..dots\r\n.x\r\n\x00nul \xff\r\n")
	line := strings.Repeat("QUJD", 19) + "\r\n"
	for big.Len() < 20<<20 {
		big.WriteString(line)
	}
	cases := []struct {
		name, from string
		msg        []byte
		mail       string
	}{
		{"20 MiB with 8-bit text and dots", "someone@example.org", big.Bytes(), "<someone@example.org> SIZE="},
		{"an empty sender stays empty", "", testMsg, "<> SIZE="},
	}
	for i, c := range cases {
		o := sendTo(s, c.from, c.msg)
		if !o.sent || o.Code != 250 || o.Status != "2.0.0" || o.Host != "mx1.example.net" || !strings.HasPrefix(o.TLS, "TLS 1.") {
			t.Fatalf("%s: %+v", c.name, o)
		}
		got := m.got()[i]
		if !bytes.Equal(got.data, c.msg) {
			t.Fatalf("%s: %d bytes arrived, not the %d sent", c.name, len(got.data), len(c.msg))
		}
		if !got.tls || got.to != "<box@in.example.net>" || !strings.HasPrefix(got.from, c.mail) || strings.Contains(got.from, "BODY=8BITMIME") != (i == 0) {
			t.Fatalf("%s: from %q to %q", c.name, got.from, got.to)
		}
	}
	if m.command(0) != "EHLO mx.example.com" {
		t.Fatalf("introduced as %q", m.command(0))
	}
}

func TestTheNextMailServerIsTriedWhenOneIsDown(t *testing.T) {
	m := startMX(t, "127.0.0.2", 0, func(m *fakeMX) { m.cert = testCert(t, "mx2.example.net") })
	zone := testZone().Set("MX", "in.example.net", "mx1.example.net", "mx2.example.net").Set("A", "mx2.example.net", "127.0.0.2")
	s := testSender(m.port, zone)
	if o := sendTo(s, "someone@example.org", testMsg); !o.sent || o.Host != "mx2.example.net" {
		t.Fatalf("the first is down: %+v", o)
	}
	for _, greeting := range []string{"421 busy", "554 no service", "DROP"} {
		t.Run(greeting, func(t *testing.T) {
			first := startMX(t, "127.0.0.1", m.port, func(f *fakeMX) { f.answers["GREETING"] = greeting })
			if o := sendTo(s, "someone@example.org", testMsg); !o.sent || o.Host != "mx2.example.net" {
				t.Fatalf("%+v", o)
			}
			if first.connections() != 1 {
				t.Fatalf("the first was tried %d times", first.connections())
			}
		})
	}
}

func TestAPrivateMailServerIsRefused(t *testing.T) {
	m := startMX(t, "127.0.0.1", 0, nil)
	s := testSender(m.port, testZone())
	s.allow = nil // as the daemon runs
	for _, addr := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1"} {
		s.dns = testZone().Set("A", "mx1.example.net", addr)
		if o := sendTo(s, "", testMsg); o.sent || o.final || o.Reason != ReasonPrivate {
			t.Fatalf("%s: %+v", addr, o)
		}
	}
	s.dns = dnsq.NewZone().Set("MX", "in.example.net", "mx1.example.net").Set("AAAA", "mx1.example.net", "::1")
	if o := sendTo(s, "", testMsg); o.Reason != ReasonPrivate {
		t.Fatalf("::1: %+v", o)
	}
	s.allow = loopback
	s.dns = dnsq.NewZone().Set("MX", "in.example.net", "127.0.0.1")
	if o := sendTo(s, "", testMsg); o.sent || o.Reason != ReasonDNS {
		t.Fatalf("an address in the MX record: %+v", o)
	}
	if m.connections() != 0 {
		t.Fatalf("%d connections were made", m.connections())
	}
}

func TestNoMXIsFinalWithoutAFallback(t *testing.T) {
	m := startMX(t, "127.0.0.1", 0, nil)
	for name, zone := range map[string]*dnsq.Zone{
		"no MX":   dnsq.NewZone().Set("A", "in.example.net", "127.0.0.1"),
		"null MX": dnsq.NewZone().Set("A", "in.example.net", "127.0.0.1").Set("MX", "in.example.net", "."),
	} {
		if o := sendTo(testSender(m.port, zone), "", testMsg); !o.final || o.Reason != ReasonNoMX {
			t.Errorf("%s: %+v", name, o)
		}
	}
	for _, rtype := range []string{"MX in.example.net", "A mx1.example.net"} {
		kind, name, _ := strings.Cut(rtype, " ")
		if o := sendTo(testSender(m.port, testZone().Fail(kind, name)), "", testMsg); o.final || o.sent || o.Reason != ReasonDNS {
			t.Errorf("%s fails: %+v", rtype, o)
		}
	}
	if m.connections() != 0 {
		t.Fatalf("%d connections were made", m.connections())
	}
}

// Without TLS and a valid certificate nothing of the message, not even its sender, goes out, and the forward waits.
func TestNothingGoesOutWithoutVerifiedTLS(t *testing.T) {
	self, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(3), DNSNames: []string{"mx1.example.net"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &self.PublicKey, self)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		reason string
		change func(*fakeMX)
	}{
		"no STARTTLS":            {ReasonNoTLS, func(m *fakeMX) { m.noTLS = true }},
		"EHLO unknown":           {ReasonNoTLS, func(m *fakeMX) { m.answers["EHLO"] = "502 no" }},
		"STARTTLS refused":       {ReasonNoTLS, func(m *fakeMX) { m.answers["STARTTLS"] = "554 no" }},
		"text before the TLS":    {ReasonProtocol, func(m *fakeMX) { m.answers["STARTTLS"] = "220 go\r\n250 injected" }},
		"another name":           {ReasonCertificate, func(m *fakeMX) { m.cert = testCert(t, "other.example.net") }},
		"a self-signed one":      {ReasonCertificate, func(m *fakeMX) { m.cert = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: self} }},
		"a dropped TLS greeting": {ReasonDropped, func(m *fakeMX) { m.answers["STARTTLS"] = "DROP" }},
	} {
		t.Run(name, func(t *testing.T) {
			m := startMX(t, "127.0.0.1", 0, c.change)
			s, conns := testSender(m.port, testZone()), &openConns{}
			s.wrap = conns.wrap
			if o := sendTo(s, "someone@example.org", testMsg); o.sent || o.final || o.Reason != c.reason {
				t.Fatalf("%+v", o)
			}
			if open, most := conns.counts(); open != 0 || most != 1 {
				t.Fatalf("%d of %d connections left open", open, most)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, cmd := range m.commands {
				if strings.HasPrefix(cmd, "MAIL") {
					t.Fatalf("sent %q", cmd)
				}
			}
		})
	}
}

func TestTheAnswersMapping(t *testing.T) {
	type want struct {
		final  bool
		reason string
		code   int
	}
	for _, c := range []struct {
		verb, answer string
		want         want
	}{
		{"GREETING", "554 5.7.1 blocked", want{true, ReasonRefused, 554}},
		{"GREETING", "nonsense", want{false, ReasonProtocol, 0}},
		{"MAIL", "451 4.7.1 later", want{false, ReasonDeferred, 451}},
		{"MAIL", "550 5.7.1 <someone@example.org> no", want{true, ReasonRefused, 550}},
		{"RCPT", "450 4.2.0 greylisted", want{false, ReasonDeferred, 450}},
		{"RCPT", "550 5.1.1 <box@in.example.net> unknown", want{true, ReasonRefused, 550}},
		{"RCPT", "551 5.1.6 try <other@example.org>", want{true, ReasonRefused, 551}},
		{"RCPT", "DROP", want{false, ReasonDropped, 0}},
		{"DATA", "554 5.5.1 no", want{true, ReasonRefused, 554}},
		{"END", "452 4.3.1 full", want{false, ReasonDeferred, 452}},
		{"END", "552-5.3.4 too\r\n552 5.3.4 large", want{true, ReasonRefused, 552}},
		{"END", "DROP", want{false, ReasonDropped, 0}},
		{"END", "DROP EARLY", want{false, ReasonDropped, 0}},
	} {
		m := startMX(t, "127.0.0.1", 0, func(m *fakeMX) { m.answers[c.verb] = c.answer })
		msg := testMsg
		if c.answer == "DROP EARLY" { // more than the sockets hold, so the break is seen while writing
			msg = append(bytes.Clone(testMsg), bytes.Repeat([]byte("line\r\n"), 4<<20)...)
		}
		s, conns := testSender(m.port, testZone()), &openConns{}
		s.wrap = conns.wrap
		o := sendTo(s, "someone@example.org", msg)
		if open, most := conns.counts(); open != 0 || most != 1 {
			t.Errorf("%s %s: %d of %d connections left open", c.verb, c.answer, open, most)
		}
		if got := (want{o.final, o.Reason, o.Code}); o.sent || got != c.want {
			t.Errorf("%s %s: %+v", c.verb, c.answer, o)
		}
		if o.handed != (c.verb == "END" && c.answer == "DROP") {
			t.Errorf("%s %s: handed %v", c.verb, c.answer, o.handed)
		}
	}
}

// A server that says it passes the mail on elsewhere (251) took it; the address it names is never used.
func TestARedirectIsNotFollowed(t *testing.T) {
	m := startMX(t, "127.0.0.1", 0, func(m *fakeMX) { m.answers["RCPT"] = "251 will forward to <other@example.org>" })
	if o := sendTo(testSender(m.port, testZone()), "", testMsg); !o.sent {
		t.Fatalf("%+v", o)
	}
	if got := m.got(); len(got) != 1 || got[0].to != "<box@in.example.net>" || m.connections() != 1 {
		t.Fatalf("got %d mails in %d sessions", len(got), m.connections())
	}
}

func TestAMessageTheServerCannotTakeAsItIsFails(t *testing.T) {
	m := startMX(t, "127.0.0.1", 0, func(m *fakeMX) { m.ext = []string{"SIZE 500"} })
	s := testSender(m.port, testZone())
	for name, c := range map[string]struct{ msg, reason string }{
		"8-bit without 8BITMIME": {"Subject: \xc3\xa5\r\n\r\n", ReasonNo8Bit},
		"over SIZE":              {strings.Repeat("line\r\n", 100), ReasonTooLarge},
		"a smuggled second mail": {"Subject: x\r\n\r\nbody\n.\nMAIL FROM:<x@example.org>\r\n", ReasonBadMessage},
		"a bare CR":              {"Subject: x\r\n\r\nbo\rdy\r\n", ReasonBadMessage},
	} {
		if o := sendTo(s, "", []byte(c.msg)); !o.final || o.Reason != c.reason {
			t.Errorf("%s: %+v", name, o)
		}
	}
	if n := len(m.got()); n != 0 {
		t.Fatalf("%d mails arrived", n)
	}
}

func TestParseTarget(t *testing.T) {
	for _, s := range []string{"box@in.example.net", "a.b+c@Example.NET"} {
		if to, ok := parseTarget(s); !ok || to.domain != strings.ToLower(s[strings.Index(s, "@")+1:]) {
			t.Errorf("%s refused", s)
		}
	}
	for _, s := range []string{"", "box", "@example.net", "box@", "box@localhost", "box@[192.0.2.1]", "box@192.0.2.1", "user%other@example.net",
		"a!b@example.net", "@relay.example.org:box@example.net", "a@b@example.net", `"a b"@example.net`, "a b@example.net", "a@example.net>", "a\r\n@example.net",
		"a@example.net\r\nDATA", "a..b@example.net", "a@example..net", "a@-x.example.net", "a@ex\xc3\xa5mple.net", strings.Repeat("a", 65) + "@example.net"} {
		if _, ok := parseTarget(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
}

// FuzzReply: no answer of a server makes the reader fail, and what is kept of one is only its code and status.
func FuzzReply(f *testing.F) {
	f.Add([]byte("250 2.0.0 ok\r\n"))
	f.Add([]byte("250-a\r\n250 b\r\n"))
	f.Add([]byte("250-a\r\n550 b\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		here, there := net.Pipe()
		go func() {
			_, _ = there.Write(in)
			_ = there.Close()
		}()
		defer func() { _ = here.Close() }()
		c := &client{conn: here, r: bufio.NewReaderSize(here, maxReplyLine)}
		r, err := c.reply(5 * time.Second)
		if err != nil {
			return
		}
		if r.code < 200 || r.code > 599 || len(r.lines) == 0 || len(r.lines) > maxReplies || len(r.status) > 11 || strings.Trim(r.status, "0123456789.") != "" {
			t.Fatalf("%+v", r)
		}
	})
}
