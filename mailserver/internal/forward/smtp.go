// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package forward

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/netguard"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
)

// The reasons a try can end with. A reason, a reply code and an enhanced status code are all that is kept of a try:
// the other server's text may name the address and is never kept or logged.
const (
	ReasonNoMX        = "no_mx"           // the domain has no MX record, or a null MX: final
	ReasonBadAddress  = "bad_address"     // the saved address is not one mail is sent to: final
	ReasonBadMessage  = "bad_message"     // a bare CR or LF, which could smuggle a second message: final
	ReasonTooLarge    = "too_large"       // over the size the server offers: final
	ReasonNo8Bit      = "no_8bit"         // 8-bit text and a server that does not take it: final
	ReasonRefused     = "refused"         // a 5xx reply: final
	ReasonExpired     = "expired"         // three days of trying: final
	ReasonDeferred    = "deferred"        // a 4xx reply
	ReasonDNS         = "dns"             // a DNS lookup failed
	ReasonPrivate     = "private_address" // the mail server's address is not public
	ReasonConnect     = "connect"         // no connection
	ReasonDropped     = "dropped"         // the connection ended or timed out
	ReasonProtocol    = "protocol"        // a reply that is not SMTP, or not one that fits
	ReasonNoTLS       = "no_tls"          // the server does not offer STARTTLS
	ReasonTLS         = "tls"             // the TLS handshake failed
	ReasonCertificate = "certificate"     // the certificate is not valid for the mail server's name
)

const (
	maxHosts     = 5 // of the MX records
	maxAddrs     = 3 // of each host
	maxReplyLine = 2048
	maxReplies   = 100
	dataChunk    = 64 << 10
)

// timeouts of one try (RFC 5321, section 4.5.3.2, shortened where a forward can simply be tried again).
type timeouts struct {
	connect, command, chunk, final, total time.Duration
}

var defaultTimeouts = timeouts{connect: 30 * time.Second, command: 2 * time.Minute, chunk: 2 * time.Minute, final: 10 * time.Minute, total: 30 * time.Minute}

// target is a checked outside address. Only parseTarget makes one.
type target struct{ address, domain string }

// parseTarget takes a plain address: a local part of ordinary characters without the old relay notations (%, !) and a
// domain name. Address literals, IP addresses, source routes and quoted local parts are refused.
func parseTarget(s string) (target, bool) {
	local, domain, ok := strings.Cut(s, "@")
	if !ok || len(s) > 254 || local == "" || len(local) > 64 || local[0] == '.' || local[len(local)-1] == '.' || strings.Contains(local, "..") {
		return target{}, false
	}
	for i := 0; i < len(local); i++ {
		if c := local[i]; !alnum(c) && strings.IndexByte(".#$&'*+-/=?^_`{|}~", c) < 0 {
			return target{}, false
		}
	}
	domain = strings.ToLower(domain)
	if !hostName(domain) {
		return target{}, false
	}
	return target{address: local + "@" + domain, domain: domain}, true
}

func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// hostName: at least two labels of letters, digits and hyphens, the last not a number (so never an IP address).
func hostName(s string) bool {
	labels := strings.Split(s, ".")
	if len(s) > 253 || len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			if !alnum(l[i]) && l[i] != '-' {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// outcome is how a try ended.
type outcome struct {
	spool.ForwardTry
	sent  bool
	final bool // not tried again
	// handed: the whole message went over, so the other side may have it whatever was heard after that.
	handed bool
	next   bool // the domain's next mail server may be tried
}

func waits(reason string) outcome {
	return outcome{ForwardTry: spool.ForwardTry{Reason: reason}, next: true}
}

func ends(reason string) outcome {
	return outcome{ForwardTry: spool.ForwardTry{Reason: reason}, final: true}
}

// sender delivers one message to the mail servers of the target's domain.
type sender struct {
	dns      dnsq.Resolver
	hostname string // our name in EHLO
	port     uint16
	allow    func(netip.Addr) bool   // the addresses connected to; nil is netguard.Public
	wrap     func(net.Conn) net.Conn // the tests count the open connections with it; nil in the daemon
	roots    *x509.CertPool          // nil is the system's
	times    timeouts
}

// send tries the domain's mail servers in order until one gives an answer that stands. The recipient is always to;
// nothing a server answers can change it.
func (s *sender) send(ctx context.Context, to target, from string, msg []byte) outcome {
	eightBit, ok := inspect(msg)
	if !ok {
		return ends(ReasonBadMessage)
	}
	ctx, cancel := context.WithTimeout(ctx, s.times.total)
	defer cancel()
	hosts, err := s.dns.MX(ctx, to.domain)
	switch {
	case errors.Is(err, dnsq.ErrNotFound), err == nil && len(hosts) == 0:
		return ends(ReasonNoMX) // no fallback to the domain's own address
	case err != nil:
		return waits(ReasonDNS)
	}
	// Every server has to refuse before a greeting's refusal is final.
	var last outcome
	for i, host := range hosts[:min(len(hosts), maxHosts)] {
		o := s.sendToHost(ctx, host, to, from, msg, eightBit)
		if !o.next {
			return o
		}
		if i == 0 || last.final || !o.final {
			last = o
		}
	}
	return last
}

func (s *sender) sendToHost(ctx context.Context, host string, to target, from string, msg []byte, eightBit bool) outcome {
	at := func(o outcome) outcome { o.Host = host; return o }
	if !hostName(host) {
		return waits(ReasonDNS) // an address or a broken name in the MX record; not kept as a host
	}
	// IPv4 first: a server's IPv6 address often has no reverse name, which receivers refuse.
	addrs, err := s.dns.IP(ctx, "ip4", host)
	if errors.Is(err, dnsq.ErrNotFound) {
		addrs, err = s.dns.IP(ctx, "ip6", host)
	}
	if err != nil {
		return at(waits(ReasonDNS))
	}
	dialer := &net.Dialer{Timeout: s.times.connect, Control: netguard.Refuse(s.allow)}
	reason := ReasonConnect
	for _, a := range addrs[:min(len(addrs), maxAddrs)] {
		nc, err := dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(a, s.port).String())
		if err == nil {
			if s.wrap != nil {
				nc = s.wrap(nc)
			}
			return at(s.converse(ctx, nc, host, to, from, msg, eightBit))
		}
		if private := (*netguard.PrivateError)(nil); errors.As(err, &private) {
			reason = ReasonPrivate
		}
	}
	return at(waits(reason))
}

// converse is the SMTP conversation over one connection, which it closes.
func (s *sender) converse(ctx context.Context, nc net.Conn, host string, to target, from string, msg []byte, eightBit bool) outcome {
	stop := context.AfterFunc(ctx, func() { _ = nc.Close() })
	defer stop()
	c := &client{conn: nc, r: bufio.NewReaderSize(nc, maxReplyLine), times: s.times}
	defer func() { _ = c.conn.Close() }()

	r, err := c.reply(s.times.command)
	if o, bad := unlike(r, err, 2); bad {
		o.next = true
		return o
	}
	ext, o, bad := c.ehlo(s.hostname)
	if bad {
		return o
	}
	if _, ok := ext["STARTTLS"]; !ok {
		return waits(ReasonNoTLS)
	}
	if r, err = c.command("STARTTLS"); err != nil {
		return waits(ReasonDropped)
	} else if r.code != 220 {
		o := waits(ReasonNoTLS) // even a 5xx: without TLS the forward waits
		o.Code, o.Status = r.code, r.status
		return o
	}
	if c.r.Buffered() > 0 {
		return waits(ReasonProtocol) // text sent before the handshake would be read as if it came inside TLS
	}
	tc := tls.Client(nc, &tls.Config{ServerName: host, RootCAs: s.roots, MinVersion: tls.VersionTLS12})
	hctx, cancel := context.WithTimeout(ctx, s.times.command)
	_ = nc.SetDeadline(time.Now().Add(s.times.command))
	err = tc.HandshakeContext(hctx)
	cancel()
	if err != nil {
		if cert := (*tls.CertificateVerificationError)(nil); errors.As(err, &cert) {
			return waits(ReasonCertificate)
		}
		return waits(ReasonTLS)
	}
	c.conn, c.r = tc, bufio.NewReaderSize(tc, maxReplyLine)
	version := tls.VersionName(tc.ConnectionState().Version)
	o = c.message(s.hostname, to, from, msg, eightBit)
	o.TLS = version
	return o
}

// message sends the message over the encrypted connection.
func (c *client) message(hostname string, to target, from string, msg []byte, eightBit bool) outcome {
	ext, o, bad := c.ehlo(hostname)
	if bad {
		return o
	}
	mail := "MAIL FROM:<" + from + ">"
	if size, ok := ext["SIZE"]; ok {
		if limit, err := strconv.ParseInt(size, 10, 64); err == nil && limit > 0 && int64(len(msg)) > limit {
			return ends(ReasonTooLarge)
		}
		mail += " SIZE=" + strconv.Itoa(len(msg))
	}
	if eightBit {
		if _, ok := ext["8BITMIME"]; !ok {
			return ends(ReasonNo8Bit) // rewriting the message would break its DKIM signature
		}
		mail += " BODY=8BITMIME"
	}
	for _, step := range []struct {
		line  string
		class int
	}{{mail, 2}, {"RCPT TO:<" + to.address + ">", 2}, {"DATA", 3}} {
		r, err := c.command(step.line)
		if o, bad := unlike(r, err, step.class); bad {
			return o
		}
	}
	// From here on no other server is tried: this one may have taken the message.
	if err := c.data(msg); err != nil {
		// a server that refuses in the middle answers before it closes
		r, rerr := c.reply(min(c.times.command, 5*time.Second))
		if rerr != nil || r.code < 400 {
			o := waits(ReasonDropped)
			o.next = false
			return o
		}
		o, _ := unlike(r, nil, 2)
		o.next = false
		return o
	}
	r, err := c.reply(c.times.final)
	if o, bad := unlike(r, err, 2); bad {
		o.next, o.handed = false, r.code < 400
		return o
	}
	_ = c.conn.SetDeadline(time.Now().Add(min(c.times.command, 5*time.Second)))
	_, _ = c.conn.Write([]byte("QUIT\r\n"))
	return outcome{ForwardTry: spool.ForwardTry{Code: r.code, Status: r.status}, sent: true, handed: true}
}

// unlike turns a reply that is not of the class wanted (2 or 3) into its outcome: 4xx waits, 5xx ends it.
func unlike(r reply, err error, class int) (outcome, bool) {
	var o outcome
	switch {
	case errors.Is(err, errProtocol):
		return waits(ReasonProtocol), true
	case err != nil:
		return waits(ReasonDropped), true
	case r.code/100 == class:
		return outcome{}, false
	case r.code/100 == 4:
		o = waits(ReasonDeferred)
	case r.code/100 == 5:
		o = ends(ReasonRefused)
	default:
		o = waits(ReasonProtocol)
	}
	o.Code, o.Status = r.code, r.status
	return o, true
}

// client is the connection of one try.
type client struct {
	conn  net.Conn
	r     *bufio.Reader
	times timeouts
}

type reply struct {
	code   int
	status string
	lines  []string
}

var errProtocol = errors.New("forward: not an SMTP reply")

func (c *client) command(line string) (reply, error) {
	_ = c.conn.SetDeadline(time.Now().Add(c.times.command))
	if _, err := c.conn.Write([]byte(line + "\r\n")); err != nil {
		return reply{}, err
	}
	return c.reply(c.times.command)
}

// reply reads one reply, of one or more lines.
func (c *client) reply(within time.Duration) (reply, error) {
	_ = c.conn.SetDeadline(time.Now().Add(within))
	var r reply
	for {
		raw, err := c.r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return reply{}, errProtocol
		}
		if err != nil {
			return reply{}, err
		}
		line := strings.TrimRight(string(raw), "\r\n")
		if len(line) < 3 || len(line) > 3 && line[3] != ' ' && line[3] != '-' {
			return reply{}, errProtocol
		}
		code, err := strconv.Atoi(line[:3])
		if err != nil || code < 200 || code > 599 || r.code != 0 && code != r.code || len(r.lines) == maxReplies {
			return reply{}, errProtocol
		}
		r.code = code
		text := ""
		if len(line) > 4 {
			text = line[4:]
		}
		r.lines = append(r.lines, text)
		if len(line) == 3 || line[3] == ' ' {
			r.status = enhanced(r.lines[0])
			return r, nil
		}
	}
}

// enhanced is the enhanced status code (RFC 3463) a reply's text starts with, or "".
func enhanced(text string) string {
	word, _, _ := strings.Cut(text, " ")
	parts := strings.Split(word, ".")
	if len(parts) != 3 {
		return ""
	}
	for _, p := range parts {
		if p == "" || len(p) > 3 || strings.Trim(p, "0123456789") != "" {
			return ""
		}
	}
	return word
}

// ehlo greets the server and returns the extensions it offers, by upper-case keyword. EHLO is needed for STARTTLS, so
// a server that does not know it is one without TLS.
func (c *client) ehlo(hostname string) (map[string]string, outcome, bool) {
	r, err := c.command("EHLO " + hostname)
	if o, bad := unlike(r, err, 2); bad {
		if o.final {
			o.Reason = ReasonNoTLS
		}
		o.final, o.next = false, true
		return nil, o, true
	}
	ext := map[string]string{}
	for _, l := range r.lines[1:] {
		word, arg, _ := strings.Cut(l, " ")
		ext[strings.ToUpper(word)] = arg
	}
	return ext, outcome{}, false
}

// data writes the message with its dots doubled and the final dot.
func (c *client) data(msg []byte) error {
	w := bufio.NewWriterSize(chunkWriter{c}, dataChunk)
	for rest := msg; len(rest) > 0; {
		n := bytes.IndexByte(rest, '\n') + 1
		if n == 0 {
			n = len(rest)
		}
		if rest[0] == '.' {
			_ = w.WriteByte('.')
		}
		if _, err := w.Write(rest[:n]); err != nil {
			return err
		}
		rest = rest[n:]
	}
	if !bytes.HasSuffix(msg, []byte("\r\n")) {
		_, _ = w.WriteString("\r\n")
	}
	_, _ = w.WriteString(".\r\n")
	return w.Flush() // bufio keeps the first error
}

// chunkWriter gives every write its own time limit.
type chunkWriter struct{ c *client }

func (w chunkWriter) Write(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		_ = w.c.conn.SetDeadline(time.Now().Add(w.c.times.chunk))
		m, err := w.c.conn.Write(p[n:min(len(p), n+dataChunk)])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// inspect reports whether the message has 8-bit text, and false when it has a CR or LF on its own.
func inspect(msg []byte) (eightBit, ok bool) {
	for i, b := range msg {
		switch {
		case b >= 0x80:
			eightBit = true
		case b == '\r' && (i+1 == len(msg) || msg[i+1] != '\n'), b == '\n' && (i == 0 || msg[i-1] != '\r'):
			return false, false
		}
	}
	return eightBit, true
}
