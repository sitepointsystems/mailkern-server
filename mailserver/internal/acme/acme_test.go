package acme

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

var names = []string{"mx.mailkern.example", "mail.mailkern.example"}

func newKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

type setup struct {
	ca        *fakeCA
	client    *Client
	responder *Responder
	account   *ecdsa.PrivateKey
	logs      *bytes.Buffer
}

func newSetup(t *testing.T) *setup {
	t.Helper()
	s := &setup{responder: NewResponder(), account: newKey(t), logs: &bytes.Buffer{}}
	s.ca = newFakeCA(t, s.responder)
	var err error
	s.client, err = New(Config{DirectoryURL: s.ca.url("/dir"), AccountKey: s.account, AgreeTerms: true, Contact: []string{"mailto:postmaster@mailkern.example"},
		HTTPClient: s.ca.srv.Client(), PollInterval: 5 * time.Millisecond, Log: slog.New(slog.NewJSONHandler(s.logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The whole order: account, order, two HTTP-01 challenges answered by the responder, finalize, the chain checked.
func TestObtain(t *testing.T) {
	s := newSetup(t)
	s.ca.pendingPolls = 2 // the CA takes a while
	certKey := newKey(t)
	cert, err := s.client.Obtain(ctx, names, certKey, s.responder)
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.Chain) != 2 || !cert.Leaf.PublicKey.(*ecdsa.PublicKey).Equal(&certKey.PublicKey) || cert.Leaf.VerifyHostname("mail.mailkern.example") != nil {
		t.Fatalf("%+v", cert.Leaf)
	}
	again, err := ParseChain(cert.PEM, &certKey.PublicKey, names, time.Now())
	if err != nil || len(again.Chain) != 2 {
		t.Fatalf("the PEM to store does not read back: %v", err)
	}
	if s.responder.Pending() != 0 {
		t.Fatal("the responder still answers the tokens")
	}
	// A second certificate uses the same account.
	if _, err := s.client.Obtain(ctx, names[:1], newKey(t), s.responder); err != nil {
		t.Fatal(err)
	}
	if s.ca.created != 1 {
		t.Fatalf("%d accounts", s.ca.created)
	}
	// A new client with the same key finds its account instead of making one.
	c2, _ := New(Config{DirectoryURL: s.ca.url("/dir"), AccountKey: s.account, AgreeTerms: true, HTTPClient: s.ca.srv.Client(), Log: slog.Default()})
	kid, err := c2.Register(ctx)
	if err != nil || s.ca.created != 1 || kid != s.ca.url("/acct/1") {
		t.Fatalf("%s %v %d", kid, err, s.ca.created)
	}
	// The log names the names and never a key or token.
	for _, bad := range []string{"token", "BEGIN", "nonce"} {
		if strings.Contains(s.logs.String(), bad) {
			t.Fatalf("the log holds %q: %s", bad, s.logs.String())
		}
	}
	if !strings.Contains(s.logs.String(), "acme certificate issued") {
		t.Fatal(s.logs.String())
	}
}

func TestABadNonceIsTriedAgain(t *testing.T) {
	s := newSetup(t)
	s.ca.badNonceOnce = true
	if _, err := s.client.Obtain(ctx, names, newKey(t), s.responder); err != nil {
		t.Fatal(err)
	}
}

func TestAFailedChallengeEndsTheOrder(t *testing.T) {
	s := newSetup(t)
	s.ca.wrongKeyAuth = true
	_, err := s.client.Obtain(ctx, names, newKey(t), s.responder)
	var p *Problem
	if !errors.As(err, &p) || !strings.HasSuffix(p.Type, "incorrectResponse") || !strings.Contains(err.Error(), "mx.mailkern.example was not proved") {
		t.Fatalf("%v", err)
	}
	if s.responder.Pending() != 0 {
		t.Fatal("the token stays")
	}
}

func TestTheResponderAnswersOnlyPendingTokens(t *testing.T) {
	r := NewResponder()
	token := "abcdefghijklmnopqrstuvwxyz012345-_"
	if err := r.set(token, token+".thumb"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		code         int
		body         string
	}{
		{http.MethodGet, ChallengePath + token, 200, token + ".thumb"},
		{http.MethodHead, ChallengePath + token, 200, ""},
		{http.MethodPost, ChallengePath + token, 405, "method not allowed\n"},
		{http.MethodGet, ChallengePath + "unknowntokenunknowntoken", 404, "404 page not found\n"},
		{http.MethodGet, ChallengePath + "short", 404, "404 page not found\n"},
		{http.MethodGet, ChallengePath + "mailkern-probe", 404, "404 page not found\n"},
		{http.MethodGet, "/healthz", 404, "404 page not found\n"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.code || rec.Body.String() != tc.body {
			t.Fatalf("%s %s: %d %q", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	if err := r.set("bad token with spaces!!", "x"); err == nil {
		t.Fatal("a bad token")
	}
	for i := range MaxPending {
		if err := r.set(strings.Repeat("a", 20)+string(rune('A'+i)), "x"); err != nil && i < MaxPending-1 {
			t.Fatal(err)
		}
	}
	if err := r.set(strings.Repeat("b", 20), "x"); err == nil {
		t.Fatal("more than MaxPending")
	}
	r.remove(token)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ChallengePath+token, nil))
	if rec.Code != 404 {
		t.Fatal("a removed token still answers")
	}
}

func TestNewRefusesBadSettings(t *testing.T) {
	good := Config{DirectoryURL: "https://acme.example/dir", AccountKey: newKey(t), AgreeTerms: true, Log: slog.Default()}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	three := []string{"mailto:a@x.example", "mailto:b@x.example", "mailto:c@x.example"}
	for name, change := range map[string]func(*Config){
		"http directory":   func(c *Config) { c.DirectoryURL = "http://acme.example/dir" },
		"no host":          func(c *Config) { c.DirectoryURL = "https:///dir" },
		"user info":        func(c *Config) { c.DirectoryURL = "https://user:pass@acme.example/dir" },
		"no key":           func(c *Config) { c.AccountKey = nil },
		"P-384":            func(c *Config) { c.AccountKey = p384 },
		"terms not agreed": func(c *Config) { c.AgreeTerms = false },
		"bad contact":      func(c *Config) { c.Contact = []string{"postmaster@mailkern.example"} },
		"three contacts":   func(c *Config) { c.Contact = three },
		"no log":           func(c *Config) { c.Log = nil },
	} {
		c := good
		change(&c)
		if _, err := New(c); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
}

func TestObtainRefusesBadNames(t *testing.T) {
	s := newSetup(t)
	tooMany := []string{}
	for i := range MaxNames + 1 {
		tooMany = append(tooMany, string(rune('a'+i))+".mailkern.example")
	}
	for name, list := range map[string][]string{
		"none": nil, "wildcard": {"*.mailkern.example"}, "upper case": {"MX.mailkern.example"}, "one label": {"localhost"},
		"repeated": {"mx.mailkern.example", "mx.mailkern.example"}, "too many": tooMany, "trailing dot": {"mx.mailkern.example."},
		"underscore": {"m_x.mailkern.example"}, "dash at the end": {"mx-.mailkern.example"},
	} {
		if _, err := s.client.Obtain(ctx, list, newKey(t), s.responder); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := s.client.Obtain(ctx, names, s.account, s.responder); err == nil {
		t.Fatal("the account key as the certificate key")
	}
	if _, err := s.client.Obtain(ctx, names, newKey(t), nil); err == nil {
		t.Fatal("no responder")
	}
	if len(s.ca.posts) != 0 {
		t.Fatalf("the CA was asked: %v", s.ca.posts)
	}
}

func TestAnswersOutsideTheContract(t *testing.T) {
	t.Run("a directory URL that is not https", func(t *testing.T) {
		s := newSetup(t)
		s.ca.directoryBody = `{"newNonce":"http://acme.example/nonce","newAccount":"` + s.ca.url("/acct") + `","newOrder":"` + s.ca.url("/order") + `"}`
		if _, err := s.client.Register(ctx); err == nil || !strings.Contains(err.Error(), "https") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a redirect is not followed", func(t *testing.T) {
		s := newSetup(t)
		s.ca.redirectDir = true
		if _, err := s.client.Register(ctx); err == nil {
			t.Fatal("followed")
		}
	})
	t.Run("an answer larger than the limit", func(t *testing.T) {
		s := newSetup(t)
		s.ca.bigOrder = true
		if _, err := s.client.Obtain(ctx, names, newKey(t), s.responder); err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a certificate for another key", func(t *testing.T) {
		s := newSetup(t)
		s.ca.chainKey = &newKey(t).PublicKey
		if _, err := s.client.Obtain(ctx, names, newKey(t), s.responder); err == nil || !strings.Contains(err.Error(), "not for our key") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a cancelled context stops the polling", func(t *testing.T) {
		s := newSetup(t)
		s.ca.pendingPolls = 1000
		c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if _, err := s.client.Obtain(c, names, newKey(t), s.responder); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%v", err)
		}
		if s.responder.Pending() != 0 {
			t.Fatal("the token stays")
		}
	})
}

// The signature is ES256 over the protected header and payload, R and S of 32 bytes each, and verifies.
func TestSign(t *testing.T) {
	k := newKey(t)
	for _, payload := range [][]byte{nil, []byte(`{"a":1}`)} {
		data, err := sign(k, "", "nonce1", "https://acme.example/x", payload)
		if err != nil {
			t.Fatal(err)
		}
		var body jwsBody
		if err := json.Unmarshal(data, &body); err != nil {
			t.Fatal(err)
		}
		hdr, _ := b64.DecodeString(body.Protected)
		var h protected
		if err := json.Unmarshal(hdr, &h); err != nil || h.Alg != "ES256" || h.JWK == nil || h.KID != "" || h.URL != "https://acme.example/x" {
			t.Fatalf("%s", hdr)
		}
		if (payload == nil) != (body.Payload == "") {
			t.Fatalf("payload %q", body.Payload)
		}
		sig, _ := b64.DecodeString(body.Signature)
		sum := sha256.Sum256([]byte(body.Protected + "." + body.Payload))
		if len(sig) != 64 || !ecdsa.Verify(&k.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Fatal("the signature does not verify")
		}
	}
	// With the account's URL the key is not sent again.
	data, _ := sign(k, "https://acme.example/acct/1", "n", "https://acme.example/y", nil)
	var body jwsBody
	_ = json.Unmarshal(data, &body)
	hdr, _ := b64.DecodeString(body.Protected)
	if strings.Contains(string(hdr), `"jwk"`) || !strings.Contains(string(hdr), `"kid":"https://acme.example/acct/1"`) {
		t.Fatalf("%s", hdr)
	}
}

// The thumbprint is SHA-256 over the JWK's required members in order, without white space (RFC 7638 section 3).
func TestThumbprint(t *testing.T) {
	k := newKey(t)
	raw, _ := k.PublicKey.Bytes()
	want := `{"crv":"P-256","kty":"EC","x":"` + b64.EncodeToString(raw[1:33]) + `","y":"` + b64.EncodeToString(raw[33:]) + `"}`
	sum := sha256.Sum256([]byte(want))
	tp, err := Thumbprint(&k.PublicKey)
	if err != nil || tp != b64.EncodeToString(sum[:]) || len(tp) != 43 {
		t.Fatalf("%s %v", tp, err)
	}
	ka, _ := KeyAuthorization("tok", &k.PublicKey)
	if ka != "tok."+tp {
		t.Fatal(ka)
	}
}

func selfSigned(t testing.TB, key *ecdsa.PrivateKey, signer *ecdsa.PrivateKey, parent *x509.Certificate, dns []string, notAfter time.Time) *x509.Certificate {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "x"}, DNSNames: dns,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter, IsCA: parent == nil, BasicConstraintsValid: true}
	if parent == nil {
		parent = tmpl
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c
}

func pemOf(certs ...*x509.Certificate) []byte {
	var b bytes.Buffer
	for _, c := range certs {
		_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return b.Bytes()
}

func TestParseChain(t *testing.T) {
	caKey, leafKey := newKey(t), newKey(t)
	ca := selfSigned(t, caKey, caKey, nil, nil, time.Now().Add(48*time.Hour))
	leaf := selfSigned(t, leafKey, caKey, ca, names, time.Now().Add(24*time.Hour))
	expired := selfSigned(t, leafKey, caKey, ca, names, time.Now().Add(-time.Minute))
	otherCA := selfSigned(t, newKey(t), newKey(t), nil, nil, time.Now().Add(48*time.Hour))
	now := time.Now()
	if _, err := ParseChain(pemOf(leaf, ca), &leafKey.PublicKey, names, now); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"empty":              nil,
		"wrong order":        pemOf(ca, leaf),
		"not signed by next": pemOf(leaf, otherCA),
		"expired":            pemOf(expired, ca),
		"trailing text":      append(pemOf(leaf, ca), []byte("junk")...),
		"another block":      append(pemOf(leaf), pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: []byte{1}})...),
		"too long":           pemOf(leaf, ca, ca, ca, ca, ca, ca, ca, ca),
		"not DER":            pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("nope")}),
	} {
		if _, err := ParseChain(data, &leafKey.PublicKey, names, now); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := ParseChain(pemOf(leaf, ca), &newKey(t).PublicKey, names, now); err == nil {
		t.Fatal("another key")
	}
	if _, err := ParseChain(pemOf(leaf, ca), &leafKey.PublicKey, []string{"other.mailkern.example"}, now); err == nil {
		t.Fatal("another name")
	}
}

func TestDecodeOrderAndAuthorization(t *testing.T) {
	ok := `{"status":"pending","identifiers":[{"type":"dns","value":"mail.mailkern.example"},{"type":"dns","value":"mx.mailkern.example"}],` +
		`"authorizations":["https://acme.example/a/1","https://acme.example/a/2"],"finalize":"https://acme.example/f/1"}`
	if _, err := DecodeOrder([]byte(ok), names); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"unknown status": strings.Replace(ok, `"pending"`, `"weird"`, 1),
		"other names":    strings.Replace(ok, "mail.mailkern", "evil", 1),
		"ip identifier":  strings.Replace(ok, `"type":"dns"`, `"type":"ip"`, 1),
		"http finalize":  strings.Replace(ok, "https://acme.example/f/1", "http://acme.example/f/1", 1),
		"http authz":     strings.Replace(ok, "https://acme.example/a/1", "http://acme.example/a/1", 1),
		"too many authz": strings.Replace(ok, `"https://acme.example/a/2"`, `"https://acme.example/a/2","https://acme.example/a/3"`, 1),
		"valid, no cert": strings.Replace(ok, `"pending"`, `"valid"`, 1),
		"not JSON":       "{",
	} {
		if _, err := DecodeOrder([]byte(data), names); err == nil {
			t.Fatal(name)
		}
	}
	az := `{"status":"pending","identifier":{"type":"dns","value":"mx.mailkern.example"},"challenges":[` +
		`{"type":"http-01","url":"https://acme.example/c/1","status":"pending","token":"abcdefghijklmnopqrstuvwxyz0123456789-_ABCDE"}]}`
	if a, err := DecodeAuthorization([]byte(az), names); err != nil || a.http01() == nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"other name":    strings.Replace(az, "mx.mailkern", "evil", 1),
		"wildcard":      strings.Replace(az, `"challenges"`, `"wildcard":true,"challenges"`, 1),
		"bad token":     strings.Replace(az, "abcdefghijklmnopqrstuvwxyz0123456789-_ABCDE", "../../etc/passwd", 1),
		"http url":      strings.Replace(az, "https://acme.example/c/1", "http://acme.example/c/1", 1),
		"no http-01":    strings.Replace(az, "http-01", "tls-alpn-01", 1),
		"unknown state": strings.Replace(az, `"status":"pending","identifier"`, `"status":"maybe","identifier"`, 1),
	} {
		if _, err := DecodeAuthorization([]byte(data), names); err == nil {
			t.Fatal(name)
		}
	}
}

func FuzzDecodeOrder(f *testing.F) {
	f.Add([]byte(`{"status":"valid","identifiers":[{"type":"dns","value":"mx.mailkern.example"},{"type":"dns","value":"mail.mailkern.example"}],"authorizations":["https://a.example/1"],"finalize":"https://a.example/f","certificate":"https://a.example/c"}`))
	f.Add([]byte(`{"status":"invalid","error":{"type":"x","detail":"y"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		o, err := DecodeOrder(data, names)
		if err != nil {
			return
		}
		if checkURL(o.Finalize) != nil || len(o.Authorizations) > len(names) || (o.Status == "valid" && checkURL(o.Certificate) != nil) {
			t.Fatalf("%+v", o)
		}
	})
}

func FuzzDecodeAuthorization(f *testing.F) {
	f.Add([]byte(`{"status":"pending","identifier":{"type":"dns","value":"mx.mailkern.example"},"challenges":[{"type":"http-01","url":"https://a.example/c","token":"abcdefghijklmnopqrstuvwxyz012345"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		a, err := DecodeAuthorization(data, names)
		if err != nil {
			return
		}
		if ch := a.http01(); ch != nil && (!validToken(ch.Token) || checkURL(ch.URL) != nil) {
			t.Fatalf("%+v", ch)
		}
		if a.Status == "pending" && a.http01() == nil {
			t.Fatal("pending without http-01")
		}
	})
}

func FuzzParseChain(f *testing.F) {
	caKey, leafKey := newKey(f), newKey(f)
	ca := selfSigned(f, caKey, caKey, nil, nil, time.Now().Add(48*time.Hour))
	leaf := selfSigned(f, leafKey, caKey, ca, names, time.Now().Add(24*time.Hour))
	f.Add(pemOf(leaf, ca))
	f.Add(pemOf(leaf))
	f.Add([]byte("junk"))
	now := time.Now()
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := ParseChain(data, &leafKey.PublicKey, names, now)
		if err != nil {
			return
		}
		if len(c.Chain) == 0 || len(c.Chain) > MaxChainCerts || !c.Leaf.PublicKey.(*ecdsa.PublicKey).Equal(&leafKey.PublicKey) {
			t.Fatal("accepted a chain outside the rules")
		}
	})
}
