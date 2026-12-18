package profilesign

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const profile = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadContent</key>
	<array/>
	<key>PayloadType</key>
	<string>Configuration</string>
</dict>
</plist>
`

var at = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// chain makes a CA and a leaf for mail.example.com signed by it, with the leaf's key of the given kind.
func chain(t *testing.T, key crypto.Signer) *tls.Certificate {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Example test CA"}, NotBefore: at.Add(-time.Hour), NotAfter: at.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	leafTpl := &x509.Certificate{SerialNumber: big.NewInt(0x1234567890), Subject: pkix.Name{CommonName: "mail.example.com"}, DNSNames: []string{"mail.example.com"},
		NotBefore: at.Add(-time.Hour), NotAfter: at.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, ca, key.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{leafDER, caDER}, PrivateKey: key}
}

func rsaKey(t *testing.T) *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// A profile signed with an RSA or an ECDSA key verifies, carries the content unchanged and the whole chain, and
// its signer chains to the CA.
func TestSignAndVerify(t *testing.T) {
	for name, key := range map[string]crypto.Signer{"rsa": rsaKey(t), "ecdsa": ecKey(t)} {
		t.Run(name, func(t *testing.T) {
			cert := chain(t, key)
			der, err := Sign([]byte(profile), cert, at, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Verify(der)
			if err != nil {
				t.Fatal(err)
			}
			if string(got.Content) != profile || got.Signer.Subject.CommonName != "mail.example.com" || len(got.Chain) != 2 || !got.SigningTime.Equal(at) {
				t.Fatalf("got %q signer %v chain %d at %v", got.Content, got.Signer.Subject, len(got.Chain), got.SigningTime)
			}
			roots := x509.NewCertPool()
			roots.AddCert(got.Chain[1])
			if _, err := got.Signer.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// RSA PKCS #1 v1.5 is deterministic, so the same profile, certificate and time give the same bytes.
func TestRSASignatureIsDeterministic(t *testing.T) {
	cert := chain(t, rsaKey(t))
	a, _ := Sign([]byte(profile), cert, at, nil)
	b, _ := Sign([]byte(profile), cert, at, nil)
	if !bytes.Equal(a, b) {
		t.Fatal("two signatures of the same profile differ")
	}
}

// A changed byte anywhere in the content or the signature makes it fail; so does a signature by another key.
func TestTamperingIsFound(t *testing.T) {
	cert := chain(t, rsaKey(t))
	der, _ := Sign([]byte(profile), cert, at, nil)
	inside := bytes.Index(der, []byte("Configuration"))
	for name, pos := range map[string]int{"content": inside, "signature": len(der) - 5} {
		bad := append([]byte(nil), der...)
		bad[pos] ^= 0x01
		if _, err := Verify(bad); err == nil {
			t.Errorf("%s changed: still verified", name)
		}
	}
	other := chain(t, rsaKey(t))
	forged, _ := Sign([]byte(profile), &tls.Certificate{Certificate: cert.Certificate, PrivateKey: other.PrivateKey}, at, nil)
	if _, err := Verify(forged); err == nil {
		t.Error("a signature by another key verified")
	}
	if _, err := Verify([]byte("not der")); !errors.Is(err, ErrSignature) {
		t.Errorf("garbage: %v", err)
	}
}

// The signed attributes are a DER SET OF, sorted by their encodings, and the lengths are in their shortest form.
func TestDER(t *testing.T) {
	a, b, c := []byte{0x30, 0x01, 0x03}, []byte{0x30, 0x01, 0x01}, []byte{0x30, 0x02, 0x00, 0x00}
	if got := setOf(a, b, c); !bytes.Equal(got, []byte{0x31, 0x0a, 0x30, 0x01, 0x01, 0x30, 0x01, 0x03, 0x30, 0x02, 0x00, 0x00}) {
		t.Fatalf("set of: % x", got)
	}
	for n, want := range map[int][]byte{0: {0x04, 0x00}, 127: {0x04, 0x7f}, 128: {0x04, 0x81, 0x80}, 256: {0x04, 0x82, 0x01, 0x00}, 70000: {0x04, 0x83, 0x01, 0x11, 0x70}} {
		if got := tlv(0x04, make([]byte, n))[:len(want)]; !bytes.Equal(got, want) {
			t.Errorf("length %d: % x", n, got)
		}
	}
	// what encoding/asn1 reads back is what was written
	var back []byte
	if _, err := asn1.Unmarshal(octets(make([]byte, 300)), &back); err != nil || len(back) != 300 {
		t.Fatal(err)
	}
	if signingTime(time.Date(2051, 1, 2, 3, 4, 5, 0, time.UTC))[0] != 0x18 || signingTime(at)[0] != 0x17 {
		t.Fatal("UTCTime until 2049, GeneralizedTime after")
	}
}

func TestSignRefusesWhatItCannotSign(t *testing.T) {
	cert := chain(t, rsaKey(t))
	if _, err := Sign(nil, cert, at, nil); err == nil {
		t.Error("empty content signed")
	}
	if _, err := Sign(make([]byte, MaxContent+1), cert, at, nil); err == nil {
		t.Error("too much content signed")
	}
	if _, err := Sign([]byte(profile), &tls.Certificate{}, at, nil); !errors.Is(err, ErrNoCertificate) {
		t.Errorf("no certificate: %v", err)
	}
}

func TestIsProfile(t *testing.T) {
	if !IsProfile([]byte(profile)) {
		t.Fatal("the profile is not taken")
	}
	for name, b := range map[string]string{
		"not xml":        "hello",
		"another plist":  strings.Replace(profile, "Configuration", "Something", 1),
		"an entity":      strings.Replace(profile, "<plist", "<!DOCTYPE x [<!ENTITY a \"b\">]><plist", 1),
		"text after":     profile + "more",
		"a nul":          strings.Replace(profile, "<dict>", "<dict>\x00", 1),
		"no declaration": strings.TrimPrefix(profile, `<?xml version="1.0" encoding="UTF-8"?>`),
	} {
		if IsProfile([]byte(b)) {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestHandler(t *testing.T) {
	cert := chain(t, ecKey(t))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := Handler(func() (*tls.Certificate, error) { return cert, nil }, "service-token", func() time.Time { return at }, log)
	call := func(h http.Handler, method, token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, Path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := call(h, "POST", "service-token", profile)
	if w.Code != 200 || w.Header().Get("Content-Type") != ContentType {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got, err := Verify(w.Body.Bytes()); err != nil || string(got.Content) != profile {
		t.Fatalf("the answer does not verify: %v", err)
	}
	for name, c := range map[string]struct {
		h                 http.Handler
		method, tok, body string
		status            int
		code              string
	}{
		"no token":     {h, "POST", "", profile, 401, "unauthenticated"},
		"wrong token":  {h, "POST", "other", profile, 401, "unauthenticated"},
		"GET":          {h, "GET", "service-token", "", 405, "method_not_allowed"},
		"not profile":  {h, "POST", "service-token", "<?xml version=\"1.0\"?><x/>", 400, "not_a_profile"},
		"too large":    {h, "POST", "service-token", profile + strings.Repeat(" ", MaxContent), 413, "too_large"},
		"no cert yet":  {Handler(func() (*tls.Certificate, error) { return nil, errors.New("not yet") }, "service-token", time.Now, log), "POST", "service-token", profile, 503, "signing_unavailable"},
		"no source":    {Handler(nil, "service-token", time.Now, log), "POST", "service-token", profile, 503, "signing_unavailable"},
		"no token set": {Handler(nil, "", time.Now, log), "POST", "", profile, 401, "unauthenticated"},
	} {
		w := call(c.h, c.method, c.tok, c.body)
		if w.Code != c.status || !strings.Contains(w.Body.String(), `"`+c.code+`"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

// FuzzVerify: no input makes Verify panic, and nothing but a real signature verifies.
func FuzzVerify(f *testing.F) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "fuzz"}, NotBefore: at, NotAfter: at.Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	signed, _ := Sign([]byte(profile), &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, at, nil)
	f.Add(signed)
	f.Add([]byte{0x30, 0x00})
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := Verify(b)
		if err == nil && got.Signer == nil {
			t.Fatal("verified without a signer")
		}
	})
}
