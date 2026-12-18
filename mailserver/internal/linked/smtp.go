// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package linked is the mail server's side of a linked account (work item #1031, slice L1 of the live linked
// accounts): another provider's mailbox (Gmail, or any IMAP and SMTP server) that a mailbox reads and answers from.
// In L1 it is the connection test the control plane asks before it keeps an account: an IMAP login (the IMAP source's
// own check, package migrate/imap) and an SMTP login, both over TLS only, with the certificate checked against the
// host name and no address that is not on the internet. The password is used for the logins and dropped; it is never
// logged, put in an error, or answered.
package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
)

// How an SMTP server is reached: TLS from the first byte (RFC 8314, usually 465), or STARTTLS before anything else
// (usually 587). There is no clear text way.
const (
	SecurityTLS      = "tls"
	SecurityStartTLS = "starttls"
)

// The reasons a check is refused with, besides the IMAP source's (imap.Reason*).
const (
	ReasonSignInRefused      = imap.ReasonSignInRefused
	ReasonCertificateRefused = imap.ReasonCertificateRefused
	ReasonTLSUnavailable     = imap.ReasonTLSUnavailable
	ReasonAddressRefused     = imap.ReasonAddressRefused
)

const (
	smtpTimeout   = 20 * time.Second
	maxReplyLine  = 4096 // longer than RFC 5321's 512, as servers send long EHLO lines
	maxReplyLines = 100
	ehloName      = "localhost"
)

// SMTPAccount is the account to send through: where it is and how to log in.
type SMTPAccount struct {
	Host     string
	Port     int
	Security string
	Username string
	Password string
	// AccessToken, instead of a password, is an OAuth 2.0 access token (#1036): the login is then AUTH XOAUTH2.
	AccessToken string
}

// Check checks the account's fields: a host name, a port, a security, a user name, and a password or an access token
// it can use.
func (a SMTPAccount) Check() error {
	// The same rules as an IMAP account's (a domain name, a user name without control characters, a password
	// without line breaks, an access token of printable characters).
	if err := (imap.Account{Host: a.Host, Port: a.Port, Username: a.Username, Password: a.Password, AccessToken: a.AccessToken}).Check(); err != nil {
		return errors.New("linked: " + strings.TrimPrefix(err.Error(), "imap: "))
	}
	if a.Security != SecurityTLS && a.Security != SecurityStartTLS {
		return errors.New("linked: the security is tls or starttls")
	}
	return nil
}

// refused is a check the server said no to, with its reason.
type refused struct {
	reason string
	why    string
}

func (r *refused) Error() string { return "linked: " + r.why }

// Reason is the reason of a refusal (an SMTP one, or an IMAP one from imap.Check), "" for any other error.
func Reason(err error) string {
	var r *refused
	if errors.As(err, &r) {
		return r.reason
	}
	return imap.Reason(err)
}

// ErrUnavailable is an SMTP server that could not be reached or stopped answering.
var ErrUnavailable = errors.New("linked: the SMTP server could not be reached")

// CheckSMTP connects to the account's SMTP server over TLS, logs in with AUTH PLAIN (or LOGIN when that is all the
// server offers), and says QUIT. No message is sent. A refusal is an error with a Reason; a server that cannot be
// reached is ErrUnavailable.
func CheckSMTP(ctx context.Context, a SMTPAccount, o imap.Options) error {
	if err := a.Check(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()
	c, _, err := openSMTP(ctx, a, o)
	if err != nil {
		return err
	}
	defer c.c.Close()
	_ = c.command("QUIT", 221)
	return nil
}

// openSMTP connects to the account's SMTP server over TLS and logs in, within ctx's deadline (smtpTimeout when it
// has none): the connection, for the caller to close, and the extensions the server offers.
func openSMTP(ctx context.Context, a SMTPAccount, o imap.Options) (conn *smtpConn, caps map[string]bool, err error) {
	raw, err := imap.DialPublic(ctx, net.JoinHostPort(a.Host, strconv.Itoa(a.Port)), o)
	if err != nil {
		if errors.Is(err, imap.ErrPrivateAddress) {
			return nil, nil, &refused{ReasonAddressRefused, "the server's address is not on the internet"}
		}
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("%w: no answer in time", ErrUnavailable)
		}
		return nil, nil, fmt.Errorf("%w: the connection failed", ErrUnavailable)
	}
	defer func() {
		if err != nil {
			_ = raw.Close()
		}
	}()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(smtpTimeout)
	}
	_ = raw.SetDeadline(deadline)
	tlsConfig := &tls.Config{ServerName: a.Host, MinVersion: tls.VersionTLS12, RootCAs: o.RootCAs}
	var c *smtpConn
	if a.Security == SecurityTLS {
		tc := tls.Client(raw, tlsConfig)
		if err := handshake(ctx, tc); err != nil {
			return nil, nil, err
		}
		c = newSMTPConn(tc)
		if _, err := c.expect(220); err != nil {
			return nil, nil, err
		}
	} else {
		c = newSMTPConn(raw)
		if _, err := c.expect(220); err != nil {
			return nil, nil, err
		}
		offered, err := c.ehlo()
		if err != nil {
			return nil, nil, err
		}
		if !offered["STARTTLS"] {
			return nil, nil, &refused{ReasonTLSUnavailable, "the server does not offer STARTTLS"}
		}
		if err := c.command("STARTTLS", 220); err != nil {
			return nil, nil, &refused{ReasonTLSUnavailable, "the server refused STARTTLS"}
		}
		tc := tls.Client(raw, tlsConfig)
		if err := handshake(ctx, tc); err != nil {
			return nil, nil, err
		}
		c = newSMTPConn(tc)
	}
	caps, err = c.ehlo()
	if err != nil {
		return nil, nil, err
	}
	if err := c.login(caps, a); err != nil {
		return nil, nil, err
	}
	return c, caps, nil
}

func handshake(ctx context.Context, tc *tls.Conn) error {
	if err := tc.HandshakeContext(ctx); err != nil {
		var verr *tls.CertificateVerificationError
		var rec tls.RecordHeaderError
		switch {
		case errors.As(err, &verr):
			return &refused{ReasonCertificateRefused, "the server's certificate is not valid for its name"}
		case errors.As(err, &rec):
			return &refused{ReasonTLSUnavailable, "the server does not speak TLS on this port"}
		}
		return fmt.Errorf("%w: the TLS handshake failed", ErrUnavailable)
	}
	return nil
}

// smtpConn is the client's side of one SMTP session.
type smtpConn struct {
	c net.Conn
	r *bufio.Reader
}

func newSMTPConn(c net.Conn) *smtpConn {
	return &smtpConn{c: c, r: bufio.NewReaderSize(c, maxReplyLine)}
}

// errReply is a reply with another code than the one expected.
type errReply struct {
	code int
	// text is the reply as the server gave it, on one line: for the person who sends (send.go), never for the log.
	text string
}

func (e *errReply) Error() string { return "linked: the SMTP server answered " + strconv.Itoa(e.code) }

// reply reads one reply, every line of it: its code and the text of its lines (without the code). A reply that does
// not read as SMTP, a line too long or too many lines is ErrUnavailable: the server is not one this check can talk to.
func (c *smtpConn) reply() (int, []string, error) {
	var code int
	var lines []string
	for {
		line, err := c.r.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return 0, nil, fmt.Errorf("%w: a reply line too long", ErrUnavailable)
			}
			return 0, nil, fmt.Errorf("%w: the connection ended", ErrUnavailable)
		}
		s := strings.TrimRight(string(line), "\r\n")
		if len(s) < 3 {
			return 0, nil, fmt.Errorf("%w: a reply that is not SMTP", ErrUnavailable)
		}
		n, err := strconv.Atoi(s[:3])
		if err != nil || n < 200 || n > 599 || code != 0 && n != code || len(s) > 3 && s[3] != ' ' && s[3] != '-' {
			return 0, nil, fmt.Errorf("%w: a reply that is not SMTP", ErrUnavailable)
		}
		code = n
		if len(s) > 4 {
			lines = append(lines, s[4:])
		} else {
			lines = append(lines, "")
		}
		if len(lines) > maxReplyLines {
			return 0, nil, fmt.Errorf("%w: a reply of too many lines", ErrUnavailable)
		}
		if len(s) == 3 || s[3] == ' ' {
			return code, lines, nil
		}
	}
}

// expect reads a reply and wants that code.
func (c *smtpConn) expect(want int) ([]string, error) {
	code, lines, err := c.reply()
	if err != nil {
		return nil, err
	}
	if code != want {
		return nil, &errReply{code, strings.Join(lines, " ")}
	}
	return lines, nil
}

func (c *smtpConn) send(line string) error {
	if _, err := c.c.Write([]byte(line + "\r\n")); err != nil {
		return fmt.Errorf("%w: the connection ended", ErrUnavailable)
	}
	return nil
}

// command sends a command and wants that code.
func (c *smtpConn) command(line string, want int) error {
	if err := c.send(line); err != nil {
		return err
	}
	_, err := c.expect(want)
	return err
}

// ehlo says EHLO and answers the extensions, upper case; AUTH's mechanisms as "AUTH=<mechanism>".
func (c *smtpConn) ehlo() (map[string]bool, error) {
	if err := c.send("EHLO " + ehloName); err != nil {
		return nil, err
	}
	lines, err := c.expect(250)
	if err != nil {
		return nil, err
	}
	caps := map[string]bool{}
	for i, l := range lines {
		if i == 0 {
			continue // the server's name and greeting
		}
		f := strings.Fields(strings.ToUpper(l))
		if len(f) == 0 {
			continue
		}
		caps[f[0]] = true
		if f[0] == "AUTH" {
			for _, m := range f[1:] {
				caps["AUTH="+m] = true
			}
		}
	}
	return caps, nil
}

// login logs in: AUTH XOAUTH2 with an access token (#1036), otherwise AUTH PLAIN, or AUTH LOGIN when the server offers
// only that. 235 is in; any 5xx is the server saying no to the account (sign_in_refused); a 4xx is "try later".
func (c *smtpConn) login(caps map[string]bool, a SMTPAccount) error {
	var err error
	switch {
	case a.AccessToken != "":
		if !caps["AUTH=XOAUTH2"] {
			return &refused{ReasonSignInRefused, "the server does not take an OAuth login"}
		}
		err = c.xoauth2(a)
	case caps["AUTH=PLAIN"]:
		err = c.command("AUTH PLAIN "+base64.StdEncoding.EncodeToString([]byte("\x00"+a.Username+"\x00"+a.Password)), 235)
	case caps["AUTH=LOGIN"]:
		if err = c.command("AUTH LOGIN", 334); err == nil {
			if err = c.command(base64.StdEncoding.EncodeToString([]byte(a.Username)), 334); err == nil {
				err = c.command(base64.StdEncoding.EncodeToString([]byte(a.Password)), 235)
			}
		}
	default:
		return &refused{ReasonSignInRefused, "the server does not take a password login"}
	}
	var r *errReply
	if errors.As(err, &r) {
		if r.code >= 500 {
			return &refused{ReasonSignInRefused, "the server refused the login"}
		}
		return fmt.Errorf("%w: the server cannot take a login now", ErrUnavailable)
	}
	return err
}

// xoauth2 sends AUTH XOAUTH2 with the initial response (Gmail's "OAuth 2.0 Mechanism"). A refusal comes first as a 334
// challenge holding base64 JSON (status, schemes, scope), which is answered with an empty line; the server then gives
// its 5xx. The challenge is not read: it says only that the token was not taken.
func (c *smtpConn) xoauth2(a SMTPAccount) error {
	if err := c.send("AUTH XOAUTH2 " + imap.XOAuth2(a.Username, a.AccessToken)); err != nil {
		return err
	}
	code, _, err := c.reply()
	if err != nil {
		return err
	}
	if code == 334 {
		if err := c.send(""); err != nil {
			return err
		}
		if code, _, err = c.reply(); err != nil {
			return err
		}
	}
	if code != 235 {
		return &errReply{code: code}
	}
	return nil
}
