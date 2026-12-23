// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DefaultPort is IMAP over TLS (RFC 8314): the only way this source speaks to a server.
const DefaultPort = 993

// Timeouts of the connection.
const (
	dialTimeout    = 30 * time.Second
	commandTimeout = 2 * time.Minute
	// bodyTimeout is the longest a message's download may take.
	bodyTimeout = 15 * time.Minute
)

// Account is the mailbox to read: where it is and how to log in. The password is the one supplied for this import
// (an app password where the provider has them); it is used to log in and for nothing else, never logged or put in an
// error.
type Account struct {
	Host     string
	Port     int
	Username string
	Password string
	// AccessToken, instead of a password, is an OAuth 2.0 access token (#1036, a linked Gmail account that signs in
	// with Google): the login is then SASL XOAUTH2, as Gmail's "OAuth 2.0 Mechanism" describes it. Like the password,
	// it is used to log in and for nothing else.
	AccessToken string
}

// MaxAccessToken is the longest access token taken: Google's limit is 2048 bytes, with room.
const MaxAccessToken = 4096

// Options are what tests change, and for a linked account Local, Since and Token; an import has the zero value.
type Options struct {
	// RootCAs are the certificates a server's chain must end in; nil is the system's.
	RootCAs *x509.CertPool
	// AllowPrivate lets the source connect to a loopback or private address. Only tests set it: the daemon refuses
	// them, so an import cannot be pointed at the mail server's own network.
	AllowPrivate bool
	// Dial replaces the dialler (tests); it gets the address the guard let through.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Local gives the listener of this mail server behind one of its own public addresses ("host:port"), "" for every
	// other address (#1875, linked accounts). The connection is made to the listener, without the guard; the
	// certificate is still checked against the public name. Nil: no address is its own.
	Local func(addr string) string
	// Since is a linked account's window (package linked): only the messages the server received on or after its day
	// are listed. Zero, as an import has it, lists every message.
	Since time.Time
	// Token gives a fresh access token when a source that logged in with one (Account.AccessToken) connects again
	// after it lost its connection: an access token lasts about an hour, and the server ends the connection with it.
	// Nil for a password.
	Token func(ctx context.Context) (string, error)
}

// The reasons an import over IMAP cannot go on (migrate.Fatal), and a check is refused with.
const (
	ReasonSignInRefused      = "sign_in_refused"
	ReasonCertificateRefused = "certificate_refused"
	ReasonTLSUnavailable     = "tls_unavailable"
	ReasonAddressRefused     = "address_refused"
)

// fatal is an error no later run mends: the import ends with its reason.
type fatal struct {
	reason string
	why    string
}

func (f *fatal) Error() string       { return "imap: " + f.why }
func (f *fatal) FatalReason() string { return f.reason }

// Reason is the reason of a fatal error, "" for any other.
func Reason(err error) string {
	var f *fatal
	if errors.As(err, &f) {
		return f.reason
	}
	return ""
}

// ErrUnavailable is a server that could not be reached or stopped answering: tried again later.
var ErrUnavailable = errors.New("imap: the server could not be reached")

// errNo is a command the server answered NO or BAD to.
type errNo struct {
	status string
	code   string // the response code's name, upper case: AUTHENTICATIONFAILED, NONEXISTENT, ...
}

func (e *errNo) Error() string { return "imap: the server answered " + e.status }

// conn is one logged-in connection.
type conn struct {
	c    net.Conn
	r    *bufio.Reader
	tag  int
	caps map[string]bool
	// broken is set after an error that leaves the connection unusable.
	broken bool
	// condstore is CONDSTORE (RFC 7162) in use: the server offers it, and it is enabled with ENABLE or, on a server
	// without ENABLE, asked for with each EXAMINE and SELECT (enabled false)
	condstore, enabled bool
}

// Name is how the control plane names the account (its source_account, which with the source is the engine's
// origin): "<host>/<user name>", the host in lower case, with ":<port>" after it when the port is not 993. No
// password is in it.
func (a Account) Name() string {
	host := strings.ToLower(a.Host)
	if a.Port != 0 && a.Port != DefaultPort {
		host += ":" + strconv.Itoa(a.Port)
	}
	return host + "/" + a.Username
}

// ParseName reads a Name back into an account without its password.
func ParseName(name string) (Account, error) {
	hostPort, user, ok := strings.Cut(name, "/")
	if !ok {
		return Account{}, errors.New("imap: an account name without its user name")
	}
	a := Account{Host: hostPort, Port: DefaultPort, Username: user, Password: "-"}
	if h, p, found := strings.Cut(hostPort, ":"); found {
		n, err := strconv.Atoi(p)
		if err != nil || strconv.Itoa(n) != p {
			return Account{}, errors.New("imap: an account name with a bad port")
		}
		a.Host, a.Port = h, n
	}
	if err := a.Check(); err != nil {
		return Account{}, err
	}
	a.Password = ""
	return a, nil
}

// Check checks the account: a host name, a port, a user name it can use, and either a password or an access token.
func (a Account) Check() error {
	switch {
	case !validHost(a.Host):
		return errors.New("imap: the host is not a domain name")
	case a.Port < 1 || a.Port > 65535:
		return errors.New("imap: the port is not one")
	case a.Username == "" || len(a.Username) > 254 || strings.ContainsFunc(a.Username, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return errors.New("imap: the user name is not one")
	case a.AccessToken != "":
		if a.Password != "" {
			return errors.New("imap: a password and an access token at once")
		}
		if !ValidAccessToken(a.AccessToken) || strings.ContainsRune(a.Username, 0x01) {
			return errors.New("imap: the access token is not one")
		}
	case a.Password == "" || len(a.Password) > 1024 || strings.ContainsAny(a.Password, "\r\n\x00"):
		return errors.New("imap: the password is not one")
	}
	return nil
}

// ValidAccessToken: printable ASCII without spaces, at most MaxAccessToken bytes, as an OAuth bearer token is (RFC
// 6750's b64token), so it cannot break the XOAUTH2 line it goes in.
func ValidAccessToken(t string) bool {
	if t == "" || len(t) > MaxAccessToken {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < 0x21 || t[i] > 0x7e {
			return false
		}
	}
	return true
}

// XOAuth2 is the SASL XOAUTH2 initial client response for user and token, base64 encoded: "user=" user "^Aauth=Bearer "
// token "^A^A", ^A being 0x01 (Gmail's "OAuth 2.0 Mechanism").
func XOAuth2(user, token string) string {
	return base64.StdEncoding.EncodeToString([]byte("user=" + user + "\x01auth=Bearer " + token + "\x01\x01"))
}

// validHost: a domain name of letters, digits, hyphens and dots (no address: an address cannot be checked against
// its certificate as the import needs).
func validHost(s string) bool {
	if s == "" || len(s) > 253 || strings.HasSuffix(s, ".") {
		return false
	}
	letters := false
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
				letters = true
			case c >= '0' && c <= '9', c == '-':
			default:
				return false
			}
		}
	}
	_, isAddr := netip.ParseAddr(s)
	return letters && isAddr != nil
}

// dial connects over TLS and logs in.
func dial(ctx context.Context, a Account, o Options) (*conn, error) {
	if err := a.Check(); err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(a.Host, strconv.Itoa(a.Port))
	raw, err := dialGuarded(ctx, addr, o)
	if err != nil {
		if errors.Is(err, errPrivate) {
			return nil, &fatal{ReasonAddressRefused, "the server's address is not on the internet"}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, shortNetError(err))
	}
	tc := tls.Client(raw, &tls.Config{ServerName: a.Host, MinVersion: tls.VersionTLS12, RootCAs: o.RootCAs})
	_ = tc.SetDeadline(deadline(ctx, dialTimeout))
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		var verr *tls.CertificateVerificationError
		var rec tls.RecordHeaderError
		switch {
		case errors.As(err, &verr):
			return nil, &fatal{ReasonCertificateRefused, "the server's certificate is not valid for its name"}
		case errors.As(err, &rec):
			return nil, &fatal{ReasonTLSUnavailable, "the server does not speak TLS on this port"}
		case ctx.Err() != nil:
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: the TLS handshake failed", ErrUnavailable)
	}
	c := &conn{c: tc, r: bufio.NewReaderSize(tc, 64<<10), caps: map[string]bool{}}
	if err := c.greeting(ctx); err != nil {
		_ = tc.Close()
		return nil, err
	}
	if err := c.login(ctx, a); err != nil {
		_ = tc.Close()
		return nil, err
	}
	return c, nil
}

var errPrivate = errors.New("imap: a private address")

// ErrPrivateAddress is what DialPublic answers for an address that is not on the internet.
var ErrPrivateAddress = errPrivate

// DialPublic dials addr ("host:port") with the same guard as the IMAP source: no address that is not on the internet
// (unless o.AllowPrivate), o.Dial in tests. The SMTP check of a linked account (package linked) connects through it.
func DialPublic(ctx context.Context, addr string, o Options) (net.Conn, error) {
	return dialGuarded(ctx, addr, o)
}

// dialGuarded dials addr, refusing every address that is not a public one (unless o.AllowPrivate): the check is on
// the address the connection is made to, after the name is resolved, so a name that resolves to the mail server's
// own network is refused too. An address of this server itself (o.Local) goes to its listener instead.
func dialGuarded(ctx context.Context, addr string, o Options) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout}
	if o.Local != nil {
		if own := o.Local(addr); own != "" {
			return d.DialContext(ctx, "tcp", own)
		}
	}
	if !o.AllowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !public(ap.Addr()) {
				return errPrivate
			}
			return nil
		}
	}
	if o.Dial != nil {
		host, _, _ := net.SplitHostPort(addr)
		if ip, err := netip.ParseAddr(host); err == nil && !o.AllowPrivate && !public(ip) {
			return nil, errPrivate
		}
		return o.Dial(ctx, "tcp", addr)
	}
	return d.DialContext(ctx, "tcp", addr)
}

// nonPublic are the ranges besides netip's own tests that are not the internet.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // shared address space (carrier-grade NAT)
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// public is an address on the internet: not loopback, private, link-local, multicast or reserved.
func public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// shortNetError says what went wrong with a connection without the address or anything the server said.
func shortNetError(err error) string {
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout():
		return "no answer in time"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return "the name does not resolve"
	}
	return "the connection failed"
}

func deadline(ctx context.Context, d time.Duration) time.Time {
	t := time.Now().Add(d)
	if cd, ok := ctx.Deadline(); ok && cd.Before(t) {
		return cd
	}
	return t
}

// greeting reads the server's greeting: OK (or PREAUTH, which the import does not take: it logs in itself).
func (c *conn) greeting(ctx context.Context) error {
	_ = c.c.SetDeadline(deadline(ctx, dialTimeout))
	resp, err := readResponse(c.r, 0)
	if err != nil {
		return c.ioError(ctx, err)
	}
	s := newScanner(resp)
	if s.word() != "*" {
		return fmt.Errorf("%w: no greeting", errProtocol)
	}
	switch strings.ToUpper(s.word()) {
	case "OK":
		c.takeCapabilities(s.rest())
		return nil
	case "BYE":
		return fmt.Errorf("%w: the server refused the connection", ErrUnavailable)
	}
	return fmt.Errorf("%w: an unexpected greeting", errProtocol)
}

// takeCapabilities takes a [CAPABILITY ...] response code, if text starts with one.
func (c *conn) takeCapabilities(text string) {
	code, _ := responseCode(text)
	if f := strings.Fields(code); len(f) > 0 && strings.EqualFold(f[0], "CAPABILITY") {
		c.setCapabilities(f[1:])
	}
}

func (c *conn) setCapabilities(caps []string) {
	c.caps = map[string]bool{}
	for _, cp := range caps {
		c.caps[strings.ToUpper(cp)] = true
	}
}

// responseCode is the text in brackets at the start of a status response's text, and its name.
func responseCode(text string) (code, name string) {
	if !strings.HasPrefix(text, "[") {
		return "", ""
	}
	end := strings.IndexByte(text, ']')
	if end < 0 {
		return "", ""
	}
	code = text[1:end]
	name, _, _ = strings.Cut(code, " ")
	return code, strings.ToUpper(name)
}

// login logs in: AUTHENTICATE PLAIN when the server offers it, LOGIN otherwise. A refusal is fatal (the password or
// the user name is wrong, or the server does not let this account in over IMAP).
func (c *conn) login(ctx context.Context, a Account) error {
	if len(c.caps) == 0 {
		if _, err := c.run(ctx, "CAPABILITY"); err != nil {
			return err
		}
	}
	var err error
	switch {
	case a.AccessToken != "":
		// XOAUTH2 (#1036). A refusal comes as a continuation holding base64 JSON (status, schemes, scope), which is
		// answered with an empty line; the server then says NO. The JSON is not read: it says only that it failed.
		if !c.caps["AUTH=XOAUTH2"] {
			return &fatal{ReasonSignInRefused, "the server does not take an OAuth login"}
		}
		ir := XOAuth2(a.Username, a.AccessToken)
		if c.caps["SASL-IR"] {
			_, err = c.runContinued(ctx, "AUTHENTICATE XOAUTH2 "+ir, []string{""})
		} else {
			_, err = c.runContinued(ctx, "AUTHENTICATE XOAUTH2", []string{ir, ""})
		}
	case c.caps["AUTH=PLAIN"]:
		ir := base64.StdEncoding.EncodeToString([]byte("\x00" + a.Username + "\x00" + a.Password))
		if c.caps["SASL-IR"] {
			_, err = c.run(ctx, "AUTHENTICATE PLAIN "+ir)
		} else {
			_, err = c.runContinued(ctx, "AUTHENTICATE PLAIN", []string{ir})
		}
	case c.caps["LOGINDISABLED"]:
		return &fatal{ReasonSignInRefused, "the server does not take a password login"}
	default:
		err = c.loginCommand(ctx, a)
	}
	var no *errNo
	if errors.As(err, &no) {
		// #1850: a server that takes no login now (too many wrong ones from this address, too many sessions, out of
		// order) says nothing about this one. RFC 5530's codes for what passes by itself; any other NO is a refusal.
		switch no.code {
		case "UNAVAILABLE", "INUSE", "LIMIT", "SERVERBUG":
			return fmt.Errorf("%w: the server takes no login now", ErrUnavailable)
		}
		return &fatal{ReasonSignInRefused, "the server refused the login"}
	}
	if err != nil {
		return err
	}
	// The capabilities change after a login; ask again, unless the answer carried them.
	if _, err = c.run(ctx, "CAPABILITY"); err != nil {
		return err
	}
	return c.enableCondstore(ctx)
}

// enableCondstore turns CONDSTORE on where the server offers it (#1155, S2): a server reports HIGHESTMODSEQ on
// EXAMINE and SELECT, and takes CHANGEDSINCE, only once it is (RFC 7162 §3.1). A refused ENABLE leaves it off.
func (c *conn) enableCondstore(ctx context.Context) error {
	if !c.caps["CONDSTORE"] {
		return nil
	}
	if !c.caps["ENABLE"] {
		c.condstore = true // asked for with each EXAMINE and SELECT
		return nil
	}
	enabled := false
	_, err := c.runWith(ctx, "ENABLE CONDSTORE", func(name string, _ uint32, sc *scanner) error {
		if name == "ENABLED" {
			for _, w := range strings.Fields(sc.rest()) {
				enabled = enabled || strings.EqualFold(w, "CONDSTORE")
			}
		}
		return nil
	}, 0, commandTimeout)
	if isNo(err) {
		return nil
	}
	c.condstore, c.enabled = enabled, enabled
	return err
}

// loginCommand sends LOGIN, each argument quoted or, when it cannot be, as a literal.
func (c *conn) loginCommand(ctx context.Context, a Account) error {
	user, okUser := quote(a.Username)
	pass, okPass := quote(a.Password)
	if okUser && okPass {
		_, err := c.run(ctx, "LOGIN "+user+" "+pass)
		return err
	}
	// Literals: LOGIN {n}, the user name, " {m}", the password.
	parts := []string{"LOGIN"}
	var lits []string
	for _, arg := range []string{a.Username, a.Password} {
		if q, ok := quote(arg); ok {
			parts[len(parts)-1] += " " + q
			continue
		}
		parts[len(parts)-1] += " {" + strconv.Itoa(len(arg)) + "}"
		lits = append(lits, arg)
		parts = append(parts, "")
	}
	_, err := c.runLiterals(ctx, parts, lits)
	return err
}

// untagged hears the untagged responses of a command: name is the response's name (upper case), num the number
// before it (EXISTS, FETCH), 0 when there is none; the scanner is past both.
type untagged func(name string, num uint32, s *scanner) error

// status is a command's tagged answer: OK and its text.
type status struct{ text string }

// run sends one command and reads to its tagged answer. NO and BAD are an *errNo.
func (c *conn) run(ctx context.Context, cmd string) (status, error) {
	return c.runLiterals(ctx, []string{cmd}, nil)
}

// runContinued sends a command, then each line after a continuation request (AUTHENTICATE without SASL-IR).
func (c *conn) runContinued(ctx context.Context, cmd string, lines []string) (status, error) {
	return c.exec(ctx, []string{cmd}, lines, true, nil, 0, commandTimeout)
}

// runLiterals sends parts[0], then for each literal waits for the server's go-ahead, sends it and parts[i+1].
func (c *conn) runLiterals(ctx context.Context, parts, lits []string) (status, error) {
	return c.exec(ctx, parts, lits, false, nil, 0, commandTimeout)
}

// runWith sends one command, hands its untagged responses to on, and allows a literal of up to big bytes that is a
// message.
func (c *conn) runWith(ctx context.Context, cmd string, on untagged, big int64, timeout time.Duration) (status, error) {
	return c.exec(ctx, []string{cmd}, nil, false, on, big, timeout)
}

// exec is every command: parts and literals as runLiterals (or, with lines, as runContinued), the untagged responses
// to on (CAPABILITY is always taken), and the tagged answer.
func (c *conn) exec(ctx context.Context, parts, extra []string, lines bool, on untagged, big int64, timeout time.Duration) (status, error) {
	if c.broken {
		return status{}, fmt.Errorf("%w: the connection was lost", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return status{}, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	_ = c.c.SetDeadline(deadline(ctx, timeout))
	c.tag++
	tag := "k" + strconv.Itoa(c.tag)
	send := func(s string) error {
		_, err := c.c.Write([]byte(s + "\r\n"))
		return err
	}
	if err := send(tag + " " + parts[0]); err != nil {
		return status{}, c.ioError(ctx, err)
	}
	next := 0 // the next literal or line to send after a continuation request
	for {
		resp, err := readResponse(c.r, big)
		if err != nil {
			return status{}, c.ioError(ctx, err)
		}
		s := newScanner(resp)
		switch w := s.word(); w {
		case "+":
			if next >= len(extra) {
				c.broken = true // the server waits for something this command does not have: cancel it
				_ = send("*")
				return status{}, fmt.Errorf("%w: an unexpected continuation", errProtocol)
			}
			out := extra[next] // a line after a continuation request
			if !lines {
				// a literal, then the rest of the command up to the next literal or its end
				if _, err := c.c.Write([]byte(extra[next])); err != nil {
					return status{}, c.ioError(ctx, err)
				}
				out = parts[next+1]
			}
			next++
			if err := send(out); err != nil {
				return status{}, c.ioError(ctx, err)
			}
		case "*":
			name := strings.ToUpper(s.word())
			var num uint32
			if n, err := strconv.ParseUint(name, 10, 32); err == nil {
				num, name = uint32(n), strings.ToUpper(s.word()) // "* 3 EXISTS", "* 3 FETCH (...)"
			}
			switch name {
			case "BYE":
				c.broken = true
				return status{}, fmt.Errorf("%w: the server closed the connection", ErrUnavailable)
			case "CAPABILITY":
				c.setCapabilities(strings.Fields(s.rest()))
				continue
			}
			if on != nil {
				if err := on(name, num, s); err != nil {
					c.broken = true
					return status{}, err
				}
			}
		case tag:
			st := strings.ToUpper(s.word())
			text := s.rest()
			c.takeCapabilities(text)
			if st == "OK" {
				return status{text: text}, nil
			}
			if st != "NO" && st != "BAD" {
				c.broken = true
				return status{}, fmt.Errorf("%w: a bad answer", errProtocol)
			}
			_, code := responseCode(text)
			return status{}, &errNo{status: st, code: code}
		default:
			c.broken = true
			return status{}, fmt.Errorf("%w: an answer to another command", errProtocol)
		}
	}
}

// ioError marks the connection broken and says what happened, without the server's words.
func (c *conn) ioError(ctx context.Context, err error) error {
	c.broken = true
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, errTooLarge) || errors.Is(err, errProtocol) {
		return err
	}
	return fmt.Errorf("%w: %s", ErrUnavailable, shortNetError(err))
}

// idle sends IDLE and waits for the server to tell of a new message (EXISTS), at most max; then it ends the IDLE
// with DONE and reads the tagged answer. DONE is written from a timer while the answer is read, which a TLS
// connection allows.
func (c *conn) idle(ctx context.Context, max time.Duration, wake <-chan struct{}) (woke bool, err error) {
	if c.broken {
		return false, fmt.Errorf("%w: the connection was lost", ErrUnavailable)
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	stop := context.AfterFunc(ctx, func() { _ = c.c.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	_ = c.c.SetDeadline(deadline(ctx, max+commandTimeout))
	c.tag++
	tag := "k" + strconv.Itoa(c.tag)
	if _, err := c.c.Write([]byte(tag + " IDLE\r\n")); err != nil {
		return false, c.ioError(ctx, err)
	}
	var once sync.Once
	done := func() { once.Do(func() { _, _ = c.c.Write([]byte("DONE\r\n")) }) }
	ended := make(chan struct{})
	defer close(ended)
	waiting := false
	listen := func() { // once the server idles: a DONE before that could be lost
		if wake == nil || waiting {
			return
		}
		waiting = true
		go func() {
			select {
			case <-wake:
				done()
			case <-ended:
			}
		}()
	}
	t := time.AfterFunc(max, done)
	defer t.Stop()
	for {
		resp, err := readResponse(c.r, 0)
		if err != nil {
			return woke, c.ioError(ctx, err)
		}
		s := newScanner(resp)
		switch w := s.word(); w {
		case "+": // idling
			listen()
		case "*":
			name := strings.ToUpper(s.word())
			if _, err := strconv.ParseUint(name, 10, 32); err == nil {
				name = strings.ToUpper(s.word()) // "* 3 EXISTS"
			}
			switch name {
			case "BYE":
				c.broken = true
				return woke, fmt.Errorf("%w: the server closed the connection", ErrUnavailable)
			case "EXISTS":
				woke = true
				done()
			}
		case tag:
			st := strings.ToUpper(s.word())
			text := s.rest()
			if st == "OK" {
				return woke, nil
			}
			c.broken = true
			if st == "NO" || st == "BAD" {
				_, code := responseCode(text)
				return woke, &errNo{status: st, code: code}
			}
			return woke, fmt.Errorf("%w: a bad answer", errProtocol)
		default:
			c.broken = true
			return woke, fmt.Errorf("%w: an answer to another command", errProtocol)
		}
	}
}

// close logs out, briefly, and closes.
func (c *conn) close() {
	if !c.broken {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = c.run(ctx, "LOGOUT")
		cancel()
	}
	_ = c.c.Close()
}
