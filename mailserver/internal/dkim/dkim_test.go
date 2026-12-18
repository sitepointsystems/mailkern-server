package dkim

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func lines(l ...string) string { return strings.Join(l, "\r\n") }

// The example of RFC 8463, appendix A: a message with an Ed25519 and an RSA signature and the keys' DNS
// records. The names in it are the RFC's own example values, verbatim, because the signatures cover them.
var rfc8463Message = lines(
	"DKIM-Signature: v=1; a=ed25519-sha256; c=relaxed/relaxed;",
	" d=football.example.com; i=@football.example.com;",
	" q=dns/txt; s=brisbane; t=1528637909; h=from : to :",
	" subject : date : message-id : from : subject : date;",
	" bh=2jUSOH9NhtVGCQWNr9BrIAPreKQjO6Sn7XIkfJVOzv8=;",
	" b=/gCrinpcQOoIfuHNQIbq4pgh9kyIK3AQUdt9OdqQehSwhEIug4D11Bus",
	" Fa3bT3FY5OsU7ZbnKELq+eXdp1Q1Dw==",
	"DKIM-Signature: v=1; a=rsa-sha256; c=relaxed/relaxed;",
	" d=football.example.com; i=@football.example.com;",
	" q=dns/txt; s=test; t=1528637909; h=from : to : subject :",
	" date : message-id : from : subject : date;",
	" bh=2jUSOH9NhtVGCQWNr9BrIAPreKQjO6Sn7XIkfJVOzv8=;",
	" b=F45dVWDfMbQDGHJFlXUNB2HKfbCeLRyhDXgFpEL8GwpsRe0IeIixNTe3",
	" DhCVlUrSjV4BwcVcOF6+FF3Zo9Rpo1tFOeS9mPYQTnGdaSGsgeefOsk2Jz",
	" dA+L10TeYt9BgDfQNZtKdN1WO//KgIqXP7OdEFE4LjFYNcUxZQ4FADY+8=",
	"From: Joe SixPack <joe@football.example.com>",
	"To: Suzie Q <suzie@shopping.example.net>",
	"Subject: Is dinner ready?",
	"Date: Fri, 11 Jul 2003 21:00:37 -0700 (PDT)",
	"Message-ID: <20030712040037.46341.5F8J@football.example.com>",
	"",
	"Hi.",
	"",
	"We lost the game.  Are you hungry yet?",
	"",
	"Joe.",
	"")

var rfc8463Keys = map[string]string{
	"brisbane._domainkey.football.example.com": "v=DKIM1; k=ed25519; p=11qYAYKxCrfVS/7TyWQHOg7hcvPapiMlrwIaaPcHURo=",
	"test._domainkey.football.example.com": "v=DKIM1; k=rsa; p=MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDkHlOQoBTzWR" +
		"iGs5V6NpP3idY6Wk08a5qhdR6wy5bdOKb2jLQiY/J16JYi0Qvx/byYzCNb3W91y3FutAC" +
		"DfzwQ/BC/e/8uBsCR+yz1Lxj+PL6lHvqMKrM3rG4hstT5QjvHO9PzoxZyVYLzBfO2EeC3" +
		"Ip3G+2kryOTIKT+l/K4w3QIDAQAB",
}

func zone(records map[string]string) Lookup {
	return func(_ context.Context, name string) ([]string, error) {
		if v, ok := records[name]; ok {
			return []string{v}, nil
		}
		return nil, nil
	}
}

func verify(t *testing.T, msg string, lookup Lookup) []Result {
	t.Helper()
	res, err := Verify(context.Background(), strings.NewReader(msg), lookup, time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRFC8463Example(t *testing.T) {
	res := verify(t, rfc8463Message, zone(rfc8463Keys))
	if len(res) != 2 || res[0].Status != Pass || res[1].Status != Pass {
		t.Fatalf("%+v", res)
	}
	if res[0].Algorithm != Ed25519SHA256 || res[0].Selector != "brisbane" || res[1].Algorithm != RSASHA256 || res[0].Domain != "football.example.com" {
		t.Fatalf("%+v", res)
	}
	// one changed byte in the body fails both; in a signed field, fails both on the signature
	res = verify(t, strings.Replace(rfc8463Message, "hungry", "Hungry", 1), zone(rfc8463Keys))
	if res[0].Status != Fail || res[0].Reason != "the body hash does not match" || res[1].Status != Fail {
		t.Fatalf("%+v", res)
	}
	res = verify(t, strings.Replace(rfc8463Message, "Is dinner", "Was dinner", 1), zone(rfc8463Keys))
	if res[0].Status != Fail || res[0].Reason != "the signature does not verify" || res[1].Status != Fail {
		t.Fatalf("%+v", res)
	}
	// relaxed: white space and trailing blank lines do not matter
	res = verify(t, strings.Replace(rfc8463Message, "Subject: Is dinner ready?", "SUBJECT:   Is   dinner ready?  ", 1)+"\r\n\r\n", zone(rfc8463Keys))
	if res[0].Status != Pass || res[1].Status != Pass {
		t.Fatalf("%+v", res)
	}
}

// RFC 6376, section 3.4.6: the canonicalization examples.
func TestCanonicalizationExamples(t *testing.T) {
	hdr := "A: X\r\nB : Y\t\r\n\tZ  \r\n"
	br := bufio.NewReader(strings.NewReader(hdr + "\r\n"))
	fields, err := readHeader(br)
	if err != nil || len(fields) != 2 {
		t.Fatal(fields, err)
	}
	if got := string(relaxedHeader(fields[0].raw)) + string(relaxedHeader(fields[1].raw)); got != "a:X\r\nb:Y Z\r\n" {
		t.Fatalf("relaxed header %q", got)
	}
	if got := string(canonHeader(fields[1].raw, Simple)); got != "B : Y\t\r\n\tZ  \r\n" {
		t.Fatalf("simple header %q", got)
	}
	body := " C \r\nD \t E\r\n\r\n\r\n"
	for c, want := range map[string]string{Relaxed: " C\r\nD E\r\n", Simple: " C \r\nD \t E\r\n"} {
		if got := canonBody(body, c, -1); got != want {
			t.Fatalf("%s body %q, want %q", c, got, want)
		}
	}
	// empty bodies (RFC 6376, 3.4.3 and 3.4.4, with erratum 3192 for relaxed)
	if canonBody("", Simple, -1) != "\r\n" || canonBody("\r\n\r\n", Simple, -1) != "\r\n" || canonBody("", Relaxed, -1) != "" || canonBody(" \r\n\r\n", Relaxed, -1) != "" {
		t.Fatal("empty body forms")
	}
	// a last line without CRLF gets one; a bare LF ends a line; a lone CR is content
	if canonBody("a\nb", Relaxed, -1) != "a\r\nb\r\n" || canonBody("a\rb\r\n", Simple, -1) != "a\rb\r\n" {
		t.Fatal("line ends")
	}
	if canonBody("abc\r\ndef\r\n", Simple, 4) != "abc\r" {
		t.Fatal("l= limit")
	}
}

// canonBody canonicalizes in one go and returns the bytes, by hashing them through a recorder.
func canonBody(s, c string, limit int64) string {
	var rec recorder
	b := newBodyHasher(c, &rec, limit)
	b.Write([]byte(s))
	b.finish()
	return rec.String()
}

type recorder struct{ bytes.Buffer }

func (r *recorder) Sum(b []byte) []byte { return append(b, r.Bytes()...) }
func (r *recorder) Reset()              { r.Buffer.Reset() }
func (r *recorder) Size() int           { return 0 }
func (r *recorder) BlockSize() int      { return 1 }

var (
	keysOnce sync.Once
	rsaKey   *rsa.PrivateKey
	edKey    ed25519.PrivateKey
)

func testKeys(t *testing.T) (*rsa.PrivateKey, ed25519.PrivateKey) {
	t.Helper()
	keysOnce.Do(func() {
		var err error
		if rsaKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		_, edKey, _ = ed25519.GenerateKey(rand.Reader)
	})
	return rsaKey, edKey
}

func ourZone(t *testing.T) (*Signer, Lookup) {
	t.Helper()
	r, e := testKeys(t)
	s, err := NewSigner([]Key{{"example.com", "mailkern-202612r", r}, {"example.com", "mailkern-202612e", e}})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC) }
	rr, _ := PublicKeyRecord(r)
	er, _ := PublicKeyRecord(e)
	return s, zone(map[string]string{"mailkern-202612r._domainkey.example.com": rr, "mailkern-202612e._domainkey.example.com": er})
}

const ourMessage = "From: One <one@example.com>\r\nTo: two@example.net\r\nSubject: A\r\n folded subject\r\n" +
	"Date: Sun, 06 Dec 2026 07:00:00 +0000\r\nMessage-ID: <x@example.com>\r\nX-Not-Signed: y\r\n" +
	"Received: by somewhere\r\n\r\nBody line one\r\n\r\nline  three \t\r\n\r\n\r\n"

func sign(t *testing.T, s *Signer, msg string) string {
	t.Helper()
	sig, err := s.Sign(strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	return string(sig) + msg
}

func TestSignThenVerify(t *testing.T) {
	s, lookup := ourZone(t)
	signed := sign(t, s, ourMessage)
	for _, l := range strings.Split(signed, "\r\n") {
		if len(l) > 998 {
			t.Fatalf("a line of %d characters", len(l))
		}
	}
	if !strings.HasPrefix(signed, "DKIM-Signature: v=1;\r\n\ta=rsa-sha256;\r\n\tc=relaxed/relaxed;\r\n\td=example.com;\r\n\ts=mailkern-202612r;\r\n\tt=1796540400;\r\n\th=from:from:to:subject:date:message-id;") {
		t.Fatalf("%q", signed[:200])
	}
	res := verify(t, signed, lookup)
	if len(res) != 2 || res[0].Status != Pass || res[1].Status != Pass || res[1].Algorithm != Ed25519SHA256 || res[0].BodyLength != -1 {
		t.Fatalf("%+v", res)
	}

	for name, change := range map[string]func(string) string{
		"a second From": func(m string) string {
			return strings.Replace(m, "From: One", "From: Other <other@example.org>\r\nFrom: One", 1)
		},
		"a From added at the end": func(m string) string {
			return strings.Replace(m, "Received: by somewhere\r\n", "Received: by somewhere\r\nFrom: x@example.org\r\n", 1)
		},
		"the subject":       func(m string) string { return strings.Replace(m, "folded subject", "other subject", 1) },
		"the body":          func(m string) string { return strings.Replace(m, "Body line one", "Body line 1", 1) },
		"a body line added": func(m string) string { return m + "more\r\n" },
	} {
		for _, r := range verify(t, change(signed), lookup) {
			if r.Status != Fail {
				t.Fatalf("%s: %+v", name, r)
			}
		}
	}
	for name, change := range map[string]func(string) string{
		"an unsigned field":        func(m string) string { return strings.Replace(m, "X-Not-Signed: y", "X-Not-Signed: changed", 1) },
		"a field added at the top": func(m string) string { return "Received: by a relay\r\n" + m },
		"refolded and respaced":    func(m string) string { return strings.Replace(m, "Subject: A\r\n folded", "Subject:  A folded ", 1) },
		"trailing blank lines":     func(m string) string { return m + "\r\n\r\n" },
		"a Cc added (not signed)": func(m string) string {
			return strings.Replace(m, "X-Not-Signed", "Cc: three@example.org\r\nX-Not-Signed", 1)
		},
	} {
		for _, r := range verify(t, change(signed), lookup) {
			if r.Status != Pass {
				t.Fatalf("%s: %+v", name, r)
			}
		}
	}
	// a message without a body, and one that is only a header without the blank line
	for _, m := range []string{"From: one@example.com\r\n\r\n", "From: one@example.com\r\nSubject: x\r\n"} {
		for _, r := range verify(t, sign(t, s, m), lookup) {
			if r.Status != Pass {
				t.Fatalf("%q: %+v", m, r)
			}
		}
	}
}

func TestVerifyRefusals(t *testing.T) {
	s, lookup := ourZone(t)
	signed := sign(t, s, ourMessage)
	edOnly := signed[strings.Index(signed, "DKIM-Signature: v=1;\r\n\ta=ed25519"):]
	cases := []struct {
		name   string
		msg    string
		lookup Lookup
		status string
		reason string
	}{
		{"no key", edOnly, zone(nil), PermError, "no key record"},
		{"a lookup failure", edOnly, func(context.Context, string) ([]string, error) {
			return nil, &TempLookupError{errors.New("timeout")}
		}, TempError, "the key could not be looked up"},
		{"two key records", edOnly, func(context.Context, string) ([]string, error) { return []string{"a", "b"}, nil }, PermError, "more than one key record"},
		{"a revoked key", edOnly, zone(map[string]string{"mailkern-202612e._domainkey.example.com": "v=DKIM1; k=ed25519; p="}), PermError, errRevoked.Error()},
		{"the wrong key type", edOnly, zone(map[string]string{"mailkern-202612e._domainkey.example.com": "v=DKIM1; k=rsa; p=" + rsaP(t)}), PermError, "the key is not Ed25519"},
		{"rsa-sha1", strings.Replace(edOnly, "a=ed25519-sha256", "a=rsa-sha1", 1), lookup, Fail, "rsa-sha1 is not accepted (RFC 8301)"},
		{"an unknown algorithm", strings.Replace(edOnly, "a=ed25519-sha256", "a=x-sha512", 1), lookup, PermError, "unknown algorithm x-sha512"},
		{"no From in h=", strings.Replace(edOnly, "h=from:from:to", "h=to", 1), lookup, PermError, "h= does not sign From"},
		{"expired", strings.Replace(edOnly, "t=1796540400;", "t=1796540400; x=1700000000;", 1), lookup, PermError, "x= is before t="},
		{"expired after t", strings.Replace(edOnly, "t=1796540400;", "t=1600000000; x=1700000000;", 1), lookup, Fail, "the signature has expired"},
		{"i= elsewhere", strings.Replace(edOnly, "d=example.com;", "d=example.com; i=@example.org;", 1), lookup, PermError, "i= is not in the d= domain"},
		{"a duplicate tag", strings.Replace(edOnly, "d=example.com;", "d=example.com; d=example.org;", 1), lookup, PermError, "the signature's tag list is malformed"},
		{"bad base64", strings.Replace(edOnly, "bh=", "bh=!!", 1), lookup, PermError, "bh= is not a SHA-256 hash in base64"},
		{"l= past the body", strings.Replace(edOnly, "t=1796540400;", "t=1796540400; l=99999;", 1), lookup, PermError, "l= is longer than the body"},
		{"version 2", strings.Replace(edOnly, "v=1;", "v=2;", 1), lookup, PermError, "the signature's version is not 1"},
	}
	for _, c := range cases {
		res := verify(t, c.msg, c.lookup)
		if len(res) != 1 || res[0].Status != c.status || res[0].Reason != c.reason {
			t.Errorf("%s: %+v", c.name, res)
		}
	}
	// at most five signatures are checked
	many := strings.Repeat(edOnly[:strings.Index(edOnly, "From:")], 7) + ourMessage
	if res := verify(t, many, lookup); len(res) != MaxSignatures || res[4].Status != Pass {
		t.Fatalf("%d results", len(res))
	}
	// no signature: no result
	if res := verify(t, ourMessage, lookup); res != nil {
		t.Fatal(res)
	}
	// a header past the bounds is refused, not checked
	if _, err := Verify(context.Background(), strings.NewReader(strings.Repeat("X: y\r\n", MaxHeaderFields+1)), lookup, time.Now()); err == nil {
		t.Fatal("1001 fields read")
	}
	if _, err := Verify(context.Background(), strings.NewReader("X: "+strings.Repeat("y", maxLine)+"\r\n"), lookup, time.Now()); err == nil {
		t.Fatal("a 64 KiB line read")
	}
}

// l= signs only the start of the body; the result says how much.
func TestBodyLengthIsReported(t *testing.T) {
	_, e := testKeys(t)
	msg := "From: one@example.com\r\n\r\nsigned part\r\nadded later\r\n"
	bh := sha256.Sum256([]byte("signed part\r\n"))
	value := "v=1; a=ed25519-sha256; c=relaxed/relaxed; d=example.com; s=sel; l=13; h=from; bh=" + base64.StdEncoding.EncodeToString(bh[:]) + "; b="
	h := sha256.New()
	h.Write([]byte("from:one@example.com\r\n"))
	self := relaxedHeader([]byte("DKIM-Signature: " + value))
	h.Write(self[:len(self)-2])
	sig := ed25519.Sign(e, h.Sum(nil))
	rec, _ := PublicKeyRecord(e)
	res := verify(t, "DKIM-Signature: "+value+base64.StdEncoding.EncodeToString(sig)+"\r\n"+msg, zone(map[string]string{"sel._domainkey.example.com": rec}))
	if len(res) != 1 || res[0].Status != Pass || res[0].BodyLength != 13 {
		t.Fatalf("%+v", res)
	}
}

func rsaP(t *testing.T) string {
	r, _ := testKeys(t)
	der, _ := x509.MarshalPKIXPublicKey(&r.PublicKey)
	return base64.StdEncoding.EncodeToString(der)
}

func TestKeys(t *testing.T) {
	r, e := testKeys(t)
	for _, k := range []any{r, e} {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParsePrivateKey(der)
		if err != nil || !got.Public().(interface{ Equal(crypto.PublicKey) bool }).Equal(k.(crypto.Signer).Public()) {
			t.Fatalf("%T: %v", k, err)
		}
	}
	if _, err := ParsePrivateKey([]byte("not a key")); err == nil {
		t.Fatal("garbage parsed")
	}
	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	if _, err := NewSigner([]Key{{"example.com", "s", small}}); err == nil {
		t.Fatal("signs with 1024 bits")
	}
	for _, keys := range [][]Key{nil, {{"example.com", "s", e}, {"example.com", "s", e}, {"example.com", "s", e}, {"example.com", "s", e}, {"example.com", "s", e}},
		{{"", "s", e}}, {{"example.com", "bad selector", e}}, {{"-x.example.com", "s", e}}, {{"example.com", "s", nil}}} {
		if _, err := NewSigner(keys); err == nil {
			t.Fatalf("accepted %v", keys)
		}
	}
	for _, rec := range []string{"v=DKIM1; k=ed25519; p=AAAA", "v=DKIM2; p=AAAA", "k=rsa; v=DKIM1; p=" + rsaP(t), "v=DKIM1; h=sha1; p=" + rsaP(t),
		"v=DKIM1; s=other; p=" + rsaP(t), "v=DKIM1; k=dsa; p=AAAA", "v=DKIM1; p=!!", "v=DKIM1", "v=DKIM1; p=" + strings.Repeat("A", maxKeyRecord)} {
		if _, err := parseKeyRecord(rec); err == nil {
			t.Errorf("key record %q accepted", rec)
		}
	}
	for _, rec := range []string{"p=" + rsaP(t), "v=DKIM1; k=rsa; h=sha1:sha256; s=email; t=y; n=note; p=" + rsaP(t)[:20] + " " + rsaP(t)[20:]} {
		if _, err := parseKeyRecord(rec); err != nil {
			t.Errorf("key record %q refused: %v", rec, err)
		}
	}
}
