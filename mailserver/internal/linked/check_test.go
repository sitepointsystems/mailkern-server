// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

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
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// These tests check accounts on our own IMAP server (internal/imapd) and our own SMTP submission server
// (internal/smtpd), over TLS on loopback ports.

const (
	host     = "mail.example.com"
	user     = "person@example.com"
	pass     = "mailkern-test-linked-password"
	token    = "mailkern-test-service-token"
	wrongPwd = "mailkern-test-wrong-password"
)

var mb = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}

func certFor(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

type imapAuth struct{}

func (imapAuth) Authenticate(_ context.Context, u, p string, _ netip.Addr) (imapd.Account, error) {
	if strings.EqualFold(u, user) && p == pass {
		return imapd.Account{Address: user, Tenant: "tnt_test", Mailbox: mb}, nil
	}
	return imapd.Account{}, imapd.ErrBadLogin
}

type smtpAuth struct{}

func (smtpAuth) Authenticate(_ context.Context, u, p string, _ netip.Addr) (smtpd.Account, error) {
	if strings.EqualFold(u, user) && p == pass {
		return smtpd.Account{Address: user, Tenant: "tnt_test"}, nil
	}
	return smtpd.Account{}, smtpd.ErrBadLogin
}

type noDelivery struct{}

func (noDelivery) Open(context.Context, *smtpd.Envelope) (smtpd.Delivery, error) {
	return nil, errors.New("the check sends nothing")
}

// syncBuffer is a log both servers and the handler write to.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func serve(t *testing.T, run func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

// imapServerWith is our IMAP server over TLS with that certificate; it answers its address.
func imapServerWith(t *testing.T, cert tls.Certificate, log *slog.Logger) string {
	t.Helper()
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	cfg := imapd.DefaultConfig(host)
	cfg.TLS, cfg.ImplicitTLS, cfg.AuthFailureDelay = &tls.Config{Certificates: []tls.Certificate{cert}}, true, 0
	srv, err := imapd.New(cfg, imapAuth{}, st, log)
	if err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	serve(t, func(ctx context.Context) error { return srv.Serve(ctx, ln) })
	return ln.Addr().String()
}

// smtpServer is our submission server: implicit TLS (465) or STARTTLS (587), with a certificate for certName.
func smtpServer(t *testing.T, implicit bool, certName string, log *slog.Logger) (string, *x509.CertPool) {
	t.Helper()
	cert, pool := certFor(t, certName)
	return smtpServerWith(t, implicit, cert, log), pool
}

func smtpServerWith(t *testing.T, implicit bool, cert tls.Certificate, log *slog.Logger) string {
	t.Helper()
	cfg := smtpd.DefaultSubmissionConfig(host, implicit)
	cfg.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	cfg.AuthFailureDelay, cfg.AccountFailureDelay, cfg.TarpitDelay = 0, 0, 0
	srv, err := smtpd.NewSubmission(cfg, smtpAuth{}, smtpd.NewLocalDomains([]string{"example.com"}), noDelivery{}, log)
	if err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	serve(t, func(ctx context.Context) error { return srv.Serve(ctx, ln) })
	return ln.Addr().String()
}

// to dials every connection to addr, whatever host it names; the guard lets loopback through.
func to(addr string, pool *x509.CertPool) imap.Options {
	return imap.Options{RootCAs: pool, AllowPrivate: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}}
}

func smtpAccount(security, password string) SMTPAccount {
	port := 465
	if security == SecurityStartTLS {
		port = 587
	}
	return SMTPAccount{Host: host, Port: port, Security: security, Username: user, Password: password}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestSMTPLoginOnOurOwnServer(t *testing.T) {
	t.Parallel()
	for _, implicit := range []bool{true, false} {
		security := SecurityStartTLS
		if implicit {
			security = SecurityTLS
		}
		t.Run(security, func(t *testing.T) {
			addr, pool := smtpServer(t, implicit, host, quiet())
			if err := CheckSMTP(context.Background(), smtpAccount(security, pass), to(addr, pool)); err != nil {
				t.Fatalf("the right password: %v", err)
			}
			err := CheckSMTP(context.Background(), smtpAccount(security, wrongPwd), to(addr, pool))
			if Reason(err) != ReasonSignInRefused {
				t.Fatalf("a wrong password: %v, want %s", err, ReasonSignInRefused)
			}
			if strings.Contains(err.Error(), wrongPwd) || strings.Contains(err.Error(), user) {
				t.Errorf("the error tells the account: %v", err)
			}
		})
	}
}

func TestSMTPCertificateMustNameTheHost(t *testing.T) {
	t.Parallel()
	addr, pool := smtpServer(t, true, "other.example.net", quiet())
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool)); Reason(err) != ReasonCertificateRefused {
		t.Fatalf("a certificate for another name: %v", err)
	}
	addr, _ = smtpServer(t, true, host, quiet())
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, x509.NewCertPool())); Reason(err) != ReasonCertificateRefused {
		t.Fatalf("a certificate nobody vouches for: %v", err)
	}
	addr, pool = smtpServer(t, false, "other.example.net", quiet())
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityStartTLS, pass), to(addr, pool)); Reason(err) != ReasonCertificateRefused {
		t.Fatalf("STARTTLS with a certificate for another name: %v", err)
	}
}

func TestSMTPNeverInClearText(t *testing.T) {
	t.Parallel()
	// A STARTTLS server checked as implicit TLS: it greets in clear text.
	addr, pool := smtpServer(t, false, host, quiet())
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool)); Reason(err) != ReasonTLSUnavailable {
		t.Fatalf("clear text on the TLS port: %v", err)
	}
	// A server that does not offer STARTTLS (our port 25 server without a certificate): the password is not sent.
	srv, err := smtpd.New(smtpd.DefaultConfig(host), smtpd.NewLocalDomains([]string{"example.com"}), noDelivery{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	serve(t, func(ctx context.Context) error { return srv.Serve(ctx, ln) })
	o := to(ln.Addr().String(), nil)
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityStartTLS, pass), o); Reason(err) != ReasonTLSUnavailable {
		t.Fatalf("no STARTTLS: %v", err)
	}
}

func TestSMTPOnlyToTheInternet(t *testing.T) {
	t.Parallel()
	a := smtpAccount(SecurityTLS, pass)
	a.Host = "localhost"
	if err := CheckSMTP(context.Background(), a, imap.Options{}); Reason(err) != ReasonAddressRefused {
		t.Fatalf("a name on loopback: %v", err)
	}
	o := imap.Options{Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("never dialled") }}
	a.Host = "mail.example.com"
	if err := CheckSMTP(context.Background(), a, o); Reason(err) == ReasonAddressRefused || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a dial that fails: %v, want unavailable", err)
	}
}

func TestSMTPAccountFields(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]SMTPAccount{
		"an address as host":    {Host: "192.0.2.1", Port: 465, Security: SecurityTLS, Username: user, Password: pass},
		"no port":               {Host: host, Security: SecurityTLS, Username: user, Password: pass},
		"clear text":            {Host: host, Port: 25, Security: "none", Username: user, Password: pass},
		"a line break in it":    {Host: host, Port: 465, Security: SecurityTLS, Username: user, Password: "a\r\nRSET"},
		"no user name":          {Host: host, Port: 465, Security: SecurityTLS, Password: pass},
		"a control in the user": {Host: host, Port: 465, Security: SecurityTLS, Username: "a\x00b", Password: pass},
	} {
		if a.Check() == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// scripted is an SMTP server over TLS that answers from a script: AUTH LOGIN only, odd replies.
func scripted(t *testing.T, ehlo string, onAuth func(w *bufio.Writer, r *bufio.Reader)) (string, *x509.CertPool) {
	t.Helper()
	cert, pool := certFor(t, host)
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
				r, w := bufio.NewReader(c), bufio.NewWriter(c)
				_, _ = w.WriteString("220 " + host + " ESMTP\r\n")
				_ = w.Flush()
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch cmd := strings.ToUpper(strings.Fields(line + " x")[0]); cmd {
					case "EHLO":
						_, _ = w.WriteString(ehlo)
					case "AUTH":
						onAuth(w, r)
					case "QUIT":
						_, _ = w.WriteString("221 bye\r\n")
						_ = w.Flush()
						return
					default:
						_, _ = w.WriteString("502 no\r\n")
					}
					_ = w.Flush()
				}
			}()
		}
	}()
	return ln.Addr().String(), pool
}

func TestSMTPAuthLoginWhenThatIsAll(t *testing.T) {
	t.Parallel()
	var got []string
	var mu sync.Mutex
	addr, pool := scripted(t, "250-"+host+"\r\n250-SIZE 1000\r\n250 AUTH LOGIN\r\n", func(w *bufio.Writer, r *bufio.Reader) {
		_, _ = w.WriteString("334 VXNlcm5hbWU6\r\n")
		_ = w.Flush()
		u, _ := r.ReadString('\n')
		_, _ = w.WriteString("334 UGFzc3dvcmQ6\r\n")
		_ = w.Flush()
		p, _ := r.ReadString('\n')
		mu.Lock()
		got = append(got, strings.TrimSpace(u), strings.TrimSpace(p))
		mu.Unlock()
		if strings.TrimSpace(p) == "bWFpbGtlcm4tdGVzdC1saW5rZWQtcGFzc3dvcmQ=" {
			_, _ = w.WriteString("235 ok\r\n")
		} else {
			_, _ = w.WriteString("535 5.7.8 no\r\n")
		}
	})
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool)); err != nil {
		t.Fatalf("AUTH LOGIN: %v", err)
	}
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, wrongPwd), to(addr, pool)); Reason(err) != ReasonSignInRefused {
		t.Fatalf("AUTH LOGIN, wrong password: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 4 || got[0] != "cGVyc29uQGV4YW1wbGUuY29t" {
		t.Errorf("the exchange: %q", got)
	}
}

func TestSMTPWithoutAPasswordLogin(t *testing.T) {
	t.Parallel()
	addr, pool := scripted(t, "250-"+host+"\r\n250 AUTH XOAUTH2\r\n", func(w *bufio.Writer, _ *bufio.Reader) {
		_, _ = w.WriteString("504 no\r\n")
	})
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool)); Reason(err) != ReasonSignInRefused {
		t.Fatalf("no PLAIN or LOGIN: %v", err)
	}
}

func TestSMTPBusyServerIsNotARefusal(t *testing.T) {
	t.Parallel()
	addr, pool := scripted(t, "250-"+host+"\r\n250 AUTH PLAIN\r\n", func(w *bufio.Writer, _ *bufio.Reader) {
		_, _ = w.WriteString("454 4.7.0 try later\r\n")
	})
	err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool))
	if Reason(err) != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a 4xx to AUTH: %v", err)
	}
	addr, pool = scripted(t, "250-"+host+"\r\n"+strings.Repeat("250-X\r\n", 200)+"250 AUTH PLAIN\r\n", nil)
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a reply of too many lines: %v", err)
	}
	addr, pool = scripted(t, "250-"+host+"\r\nhello\r\n", nil)
	if err := CheckSMTP(context.Background(), smtpAccount(SecurityTLS, pass), to(addr, pool)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a reply that is not SMTP: %v", err)
	}
}

// The handler on our own IMAP and SMTP servers: both halves at once, the passwords in no answer and no log.
func TestHandlerChecksBothServers(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	cert, pool := certFor(t, host) // one certificate for both servers, as one host name
	imapAddr := imapServerWith(t, cert, log)
	smtpAddr := smtpServerWith(t, true, cert, log)
	o := imap.Options{RootCAs: pool, AllowPrivate: true, Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		if strings.HasSuffix(addr, ":993") {
			return d.DialContext(ctx, network, imapAddr)
		}
		return d.DialContext(ctx, network, smtpAddr)
	}}
	h := Handler(token, o, log)
	call := func(auth, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, CheckPath, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	body := func(imapPass, smtpPass string) string {
		b, _ := json.Marshal(map[string]any{
			"imap": map[string]any{"host": host, "port": 993, "username": user, "password": imapPass},
			"smtp": map[string]any{"host": host, "port": 465, "security": "tls", "username": user, "password": smtpPass},
		})
		return string(b)
	}
	type answer struct {
		IMAP Result `json:"imap"`
		SMTP Result `json:"smtp"`
	}
	read := func(rec *httptest.ResponseRecorder) answer {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), pass) || strings.Contains(rec.Body.String(), wrongPwd) {
			t.Fatalf("the answer holds a password: %s", rec.Body)
		}
		var a answer
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := read(call(token, body(pass, pass))); a.IMAP.State != StateOK || a.SMTP.State != StateOK {
		t.Fatalf("both right: %+v", a)
	}
	a := read(call(token, body(wrongPwd, pass)))
	if a.IMAP.State != StateRefused || a.IMAP.Reason == nil || *a.IMAP.Reason != ReasonSignInRefused || a.SMTP.State != StateOK {
		t.Fatalf("a wrong IMAP password: %+v", a)
	}
	a = read(call(token, body(pass, wrongPwd)))
	if a.SMTP.State != StateRefused || a.SMTP.Reason == nil || *a.SMTP.Reason != ReasonSignInRefused || a.IMAP.State != StateOK {
		t.Fatalf("a wrong SMTP password: %+v", a)
	}
	if rec := call("", body(pass, pass)); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := call("not-the-token", body(pass, pass)); rec.Code != http.StatusUnauthorized {
		t.Errorf("a wrong token: %d", rec.Code)
	}
	for _, bad := range []string{`{}`, `{"imap":{}}`, `not json`, strings.Replace(body(pass, pass), `"tls"`, `"none"`, 1), strings.Replace(body(pass, pass), host, "10.0.0.1", 1)} {
		if rec := call(token, bad); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, CheckPath, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
	if strings.Contains(logs.String(), pass) || strings.Contains(logs.String(), wrongPwd) {
		t.Errorf("a password is in the log: %s", logs.String())
	}
}

// The handler says unreachable, without a reason, for a server it cannot reach (the refusal of an address that is
// not on the internet is TestSMTPOnlyToTheInternet's and the IMAP source's own tests').
func TestHandlerUnreachable(t *testing.T) {
	t.Parallel()
	h := Handler(token, imap.Options{Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("down")
	}}, quiet())
	b, _ := json.Marshal(map[string]any{
		"imap": map[string]any{"host": host, "username": user, "password": pass},
		"smtp": map[string]any{"host": host, "port": 587, "security": "starttls", "username": user, "password": pass},
	})
	req := httptest.NewRequest(http.MethodPost, CheckPath, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var a struct {
		IMAP Result `json:"imap"`
		SMTP Result `json:"smtp"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if a.IMAP.State != StateUnreachable || a.IMAP.Reason != nil {
		t.Errorf("imap: %+v", a.IMAP)
	}
	if a.SMTP.State != StateUnreachable || a.SMTP.Reason != nil {
		t.Errorf("smtp: %+v", a.SMTP)
	}
}
