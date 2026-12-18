// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
)

// The XOAUTH2 logins of a linked Gmail account that signs in with Google (#1036). Our own IMAP and SMTP servers take
// no OAuth login, so these servers speak the exchange as Gmail's "OAuth 2.0 Mechanism" page shows it: the initial
// response on the command line (SASL-IR), or after an empty continuation; a refusal as a challenge holding base64 JSON,
// which the client must answer with an empty line before the server says NO or 535.

const (
	accessToken = "ya29.mailkern-test-access-token"
	wrongToken  = "ya29.mailkern-test-expired-token"
)

// The error challenge Google's page shows: {"status":"401","schemes":"bearer mac","scope":"https://mail.google.com/"}.
const googleChallenge = "eyJzdGF0dXMiOiI0MDEiLCJzY2hlbWVzIjoiYmVhcmVyIG1hYyIsInNjb3BlIjoiaHR0cHM6Ly9tYWlsLmdvb2dsZS5jb20vIn0K"

// lines is what a scripted server was sent, for the test to look at.
type lines struct {
	mu   sync.Mutex
	seen []string
}

func (l *lines) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, s)
}

func (l *lines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.seen...)
}

// gmailCert is one certificate for host, which both scripted servers of a test present.
type gmailCert struct {
	cert tls.Certificate
	pool *x509.CertPool
}

func newGmailCert(t *testing.T) gmailCert {
	cert, pool := certFor(t, host)
	return gmailCert{cert, pool}
}

// tlsServer accepts TLS connections for host and runs talk on each; it answers its address.
func tlsServer(t *testing.T, gc gmailCert, talk func(r *bufio.Reader, w *bufio.Writer)) string {
	t.Helper()
	cert := gc.cert
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				talk(bufio.NewReader(c), bufio.NewWriter(c))
			}()
		}
	}()
	return ln.Addr().String()
}

// gmailIMAP is an IMAP server that takes only XOAUTH2, as Gmail's does, with accessToken for user.
func gmailIMAP(t *testing.T, gc gmailCert, saslIR bool) (string, *lines) {
	seen := &lines{}
	caps := "IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA XLIST CHILDREN AUTH=XOAUTH2 AUTH=XOAUTH"
	if saslIR {
		caps = "IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA XLIST CHILDREN SASL-IR AUTH=XOAUTH2 AUTH=XOAUTH"
	}
	addr := tlsServer(t, gc, func(r *bufio.Reader, w *bufio.Writer) {
		say := func(s ...string) {
			for _, l := range s {
				_, _ = w.WriteString(l + "\r\n")
			}
			_ = w.Flush()
		}
		read := func() (string, bool) {
			line, err := r.ReadString('\n')
			if err != nil {
				return "", false
			}
			line = strings.TrimRight(line, "\r\n")
			seen.add(line)
			return line, true
		}
		say("* OK [CAPABILITY " + caps + "] Gimap ready")
		for {
			line, ok := read()
			if !ok {
				return
			}
			tag, cmd, _ := strings.Cut(line, " ")
			up := strings.ToUpper(cmd)
			switch {
			case up == "CAPABILITY":
				say("* CAPABILITY "+caps, tag+" OK Thats all she wrote!")
			case strings.HasPrefix(up, "AUTHENTICATE XOAUTH2"):
				ir := strings.TrimSpace(cmd[len("AUTHENTICATE XOAUTH2"):])
				if ir == "" {
					say("+ ")
					if ir, ok = read(); !ok {
						return
					}
				}
				if ir == imap.XOAuth2(user, accessToken) {
					say(tag + " OK [CAPABILITY IMAP4rev1 UNSELECT IDLE NAMESPACE QUOTA ID XLIST CHILDREN X-GM-EXT-1] " + user + " authenticated (Success)")
					continue
				}
				say("+ " + googleChallenge)
				if empty, ok := read(); !ok || empty != "" {
					return // the client must answer the challenge with an empty line
				}
				say(tag + " NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)")
			case strings.HasPrefix(up, "EXAMINE "):
				say("* 0 EXISTS", tag+" OK [READ-ONLY] INBOX selected. (Success)")
			case up == "LOGOUT":
				say("* BYE LOGOUT Requested", tag+" OK 73 good day (Success)")
				return
			default:
				say(tag + " BAD Unknown command")
			}
		}
	})
	return addr, seen
}

// gmailSMTP is an SMTP server over TLS that takes XOAUTH2 (and says it takes PLAIN, which it refuses), as Gmail's
// does, with accessToken for user.
func gmailSMTP(t *testing.T, gc gmailCert) (string, *lines) {
	seen := &lines{}
	addr := tlsServer(t, gc, func(r *bufio.Reader, w *bufio.Writer) {
		say := func(s string) { _, _ = w.WriteString(s); _ = w.Flush() }
		read := func() (string, bool) {
			line, err := r.ReadString('\n')
			if err != nil {
				return "", false
			}
			line = strings.TrimRight(line, "\r\n")
			seen.add(line)
			return line, true
		}
		say("220 smtp.gmail.com ESMTP ready\r\n")
		for {
			line, ok := read()
			if !ok {
				return
			}
			f := strings.Fields(line + " x")
			switch strings.ToUpper(f[0]) {
			case "EHLO":
				say("250-smtp.gmail.com at your service\r\n250-SIZE 35882577\r\n250-8BITMIME\r\n250-AUTH LOGIN PLAIN XOAUTH2 PLAIN-CLIENTTOKEN OAUTHBEARER XOAUTH\r\n250-ENHANCEDSTATUSCODES\r\n250 PIPELINING\r\n")
			case "AUTH":
				if len(f) < 4 || !strings.EqualFold(f[1], "XOAUTH2") {
					say("535 5.7.8 Username and Password not accepted\r\n")
					continue
				}
				if f[2] == imap.XOAuth2(user, accessToken) {
					say("235 2.7.0 Accepted\r\n")
					continue
				}
				say("334 " + googleChallenge + "\r\n")
				if empty, ok := read(); !ok || empty != "" {
					return
				}
				say("535-5.7.8 Username and Password not accepted. For more information, go to\r\n535 5.7.8  https://support.google.com/mail/?p=BadCredentials\r\n")
			case "QUIT":
				say("221 2.0.0 closing connection\r\n")
				return
			default:
				say("502 5.5.1 Unrecognized command\r\n")
			}
		}
	})
	return addr, seen
}

func oauthIMAP(token string) imap.Account {
	return imap.Account{Host: host, Port: 993, Username: user, AccessToken: token}
}

func oauthSMTP(token string) SMTPAccount {
	return SMTPAccount{Host: host, Port: 465, Security: SecurityTLS, Username: user, AccessToken: token}
}

// The initial client response is the one Google's page shows for its example user and token.
func TestXOAuth2InitialResponseIsGooglesExample(t *testing.T) {
	t.Parallel()
	const google = "dXNlcj1zb21ldXNlckBleGFtcGxlLmNvbQFhdXRoPUJlYXJlciB5YTI5LnZGOWRmdDRxbVRjMk52YjNSbGNrQmhkSFJoZG1semRHRXVZMjl0Q2cBAQ=="
	if got := imap.XOAuth2("someuser@example.com", "ya29.vF9dft4qmTc2Nvb3RlckBhdHRhdmlzdGEuY29tCg"); got != google {
		t.Fatalf("got %s", got)
	}
	raw, _ := base64.StdEncoding.DecodeString(googleChallenge)
	var challenge struct{ Status, Schemes, Scope string }
	if json.Unmarshal(raw, &challenge) != nil || challenge.Scope != "https://mail.google.com/" {
		t.Fatalf("the test's challenge is not Google's: %s", raw)
	}
}

func TestIMAPXOAuth2(t *testing.T) {
	t.Parallel()
	gc := newGmailCert(t)
	for _, saslIR := range []bool{true, false} {
		addr, seen := gmailIMAP(t, gc, saslIR)
		o := to(addr, gc.pool)
		if err := imap.Check(context.Background(), oauthIMAP(accessToken), o); err != nil {
			t.Fatalf("SASL-IR %v, the right token: %v", saslIR, err)
		}
		err := imap.Check(context.Background(), oauthIMAP(wrongToken), o)
		if Reason(err) != ReasonSignInRefused {
			t.Fatalf("SASL-IR %v, an expired token: %v", saslIR, err)
		}
		for _, l := range seen.all() {
			if up := strings.ToUpper(l); strings.Contains(up, "LOGIN ") || strings.Contains(up, "AUTHENTICATE PLAIN") {
				t.Errorf("SASL-IR %v: a password login was tried: %q", saslIR, l)
			}
		}
	}
}

func TestSMTPXOAuth2(t *testing.T) {
	t.Parallel()
	gc := newGmailCert(t)
	addr, seen := gmailSMTP(t, gc)
	o := to(addr, gc.pool)
	if err := CheckSMTP(context.Background(), oauthSMTP(accessToken), o); err != nil {
		t.Fatalf("the right token: %v", err)
	}
	if err := CheckSMTP(context.Background(), oauthSMTP(wrongToken), o); Reason(err) != ReasonSignInRefused {
		t.Fatalf("an expired token: %v", err)
	}
	empties := 0
	for _, l := range seen.all() {
		if strings.HasPrefix(strings.ToUpper(l), "AUTH ") && !strings.HasPrefix(strings.ToUpper(l), "AUTH XOAUTH2 ") {
			t.Errorf("another mechanism was tried: %q", l)
		}
		if l == "" {
			empties++
		}
	}
	if empties != 1 {
		t.Errorf("the challenge was answered %d times with an empty line, not once", empties)
	}
}

// Our own servers offer no XOAUTH2: a token is not sent as a password, and the check says the login was refused.
func TestNoXOAuth2OnOurOwnServers(t *testing.T) {
	t.Parallel()
	cert, pool := certFor(t, host)
	imapAddr := imapServerWith(t, cert, quiet())
	if err := imap.Check(context.Background(), oauthIMAP(accessToken), to(imapAddr, pool)); Reason(err) != ReasonSignInRefused {
		t.Fatalf("IMAP: %v", err)
	}
	smtpAddr := smtpServerWith(t, true, cert, quiet())
	if err := CheckSMTP(context.Background(), oauthSMTP(accessToken), to(smtpAddr, pool)); Reason(err) != ReasonSignInRefused {
		t.Fatalf("SMTP: %v", err)
	}
}

func TestAccessTokenFields(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]SMTPAccount{
		"a password and a token": {Host: host, Port: 465, Security: SecurityTLS, Username: user, Password: pass, AccessToken: accessToken},
		"a token with a space":   oauthSMTP("ya29.two words"),
		"a token with a ^A":      oauthSMTP("ya29.\x01auth=Bearer x"),
		"a token too long":       oauthSMTP("ya29." + strings.Repeat("a", imap.MaxAccessToken)),
		"a user with a ^A":       {Host: host, Port: 465, Security: SecurityTLS, Username: "person\x01@example.com", AccessToken: accessToken},
	} {
		if a.Check() == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if err := oauthSMTP(accessToken).Check(); err != nil {
		t.Errorf("a good token: %v", err)
	}
}

func TestHandlerChecksWithAnAccessToken(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	gc := newGmailCert(t)
	imapAddr, _ := gmailIMAP(t, gc, true)
	smtpAddr, _ := gmailSMTP(t, gc)
	h := Handler(token, imap.Options{RootCAs: gc.pool, AllowPrivate: true, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		if strings.HasSuffix(addr, ":993") {
			return d.DialContext(ctx, network, imapAddr)
		}
		return d.DialContext(ctx, network, smtpAddr)
	}}, log)
	call := func(body map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, CheckPath, strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	server := func(tok string, smtp bool) map[string]any {
		s := map[string]any{"host": host, "port": 993, "username": user, "access_token": tok}
		if smtp {
			s["port"], s["security"] = 465, "tls"
		}
		return s
	}
	rec := call(map[string]any{"imap": server(accessToken, false), "smtp": server(accessToken, true)})
	var a struct {
		IMAP Result `json:"imap"`
		SMTP Result `json:"smtp"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &a) != nil || a.IMAP.State != StateOK || a.SMTP.State != StateOK {
		t.Fatalf("the right token: %d %s", rec.Code, rec.Body)
	}
	rec = call(map[string]any{"imap": server(wrongToken, false), "smtp": server(wrongToken, true)})
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &a) != nil || a.IMAP.State != StateRefused || a.SMTP.State != StateRefused {
		t.Fatalf("an expired token: %d %s", rec.Code, rec.Body)
	}
	both := server(accessToken, false)
	both["password"] = pass
	if rec := call(map[string]any{"imap": both, "smtp": server(accessToken, true)}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a password and a token: %d", rec.Code)
	}
	if s := logs.String(); strings.Contains(s, accessToken) || strings.Contains(s, wrongToken) || strings.Contains(s, imap.XOAuth2(user, accessToken)) {
		t.Errorf("a token is in the log: %s", s)
	}
}
