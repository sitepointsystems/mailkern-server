// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package apns

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
)

const testToken = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"

// fakeAPNs is a local APNs over HTTP/2 with TLS: it checks what Apple checks and answers what the test says.
type fakeAPNs struct {
	t   *testing.T
	pub *ecdsa.PublicKey
	srv *httptest.Server

	mu       sync.Mutex
	requests []fakeRequest
	answer   func(n int) (int, string, http.Header) // status, reason, headers for the n-th request (from 1)
}

type fakeRequest struct {
	proto   int
	path    string
	header  http.Header
	claims  map[string]any
	kid     string
	payload []byte
}

func newFakeAPNs(t *testing.T, pub *ecdsa.PublicKey) *fakeAPNs {
	f := &fakeAPNs{t: t, pub: pub}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.EnableHTTP2 = true
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPNs) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := fakeRequest{proto: r.ProtoMajor, path: r.URL.Path, header: r.Header.Clone(), payload: body}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "bearer ") {
		req.kid, req.claims = verifyJWT(f.t, strings.TrimPrefix(auth, "bearer "), f.pub)
	}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	n := len(f.requests)
	answer := f.answer
	f.mu.Unlock()
	status, reason, header := http.StatusOK, "", http.Header(nil)
	if answer != nil {
		status, reason, header = answer(n)
	}
	for k, v := range header {
		w.Header()[k] = v
	}
	w.Header().Set("apns-id", "00000000-0000-0000-0000-000000000001")
	if status == http.StatusOK {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"reason": reason})
}

func (f *fakeAPNs) got() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.requests...)
}

// verifyJWT checks an ES256 provider token as Apple would and returns its kid and claims.
func verifyJWT(t *testing.T, token string, pub *ecdsa.PublicKey) (string, map[string]any) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Errorf("the provider token is not a JWT")
		return "", nil
	}
	enc := base64.RawURLEncoding
	sig, err := enc.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Errorf("the signature is not 64 bytes")
		return "", nil
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Errorf("the provider token's signature does not verify")
	}
	var head map[string]string
	var claims map[string]any
	h, _ := enc.DecodeString(parts[0])
	c, _ := enc.DecodeString(parts[1])
	if json.Unmarshal(h, &head) != nil || json.Unmarshal(c, &claims) != nil {
		t.Errorf("the provider token's header or claims are not JSON")
	}
	if head["alg"] != "ES256" {
		t.Errorf("alg = %q, want ES256", head["alg"])
	}
	return head["kid"], claims
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func testClient(t *testing.T) (*Client, *fakeAPNs, *clock) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeAPNs(t, &key.PublicKey)
	clk := &clock{now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	cfg := Config{Key: key, KeyID: "ABCDE12345", TeamID: "TEAM123456", Topic: "com.example.mail", HTTPClient: f.srv.Client(), Now: clk.Now}
	cfg.Hosts = map[string]string{Production: f.srv.URL, Sandbox: f.srv.URL + "/sandbox"}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, f, clk
}

func alert() Notification {
	return Notification{Token: testToken, Environment: Production, PushType: "alert", Priority: 10,
		CollapseID: "new-mail", TTL: time.Hour, Payload: []byte(`{"aps":{"badge":1}}`)}
}

func TestSendOverHTTP2(t *testing.T) {
	c, f, clk := testClient(t)
	if err := c.Send(context.Background(), alert()); err != nil {
		t.Fatalf("Send: %v", err)
	}
	n := alert()
	n.Environment, n.Priority, n.CollapseID, n.TTL = Sandbox, 5, "", 0
	if err := c.Send(context.Background(), n); err != nil {
		t.Fatalf("Send to the sandbox: %v", err)
	}
	reqs := f.got()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	r := reqs[0]
	if r.proto != 2 {
		t.Errorf("HTTP/%d, want HTTP/2", r.proto)
	}
	if r.path != "/3/device/"+testToken || reqs[1].path != "/sandbox/3/device/"+testToken {
		t.Errorf("paths %q and %q", r.path, reqs[1].path)
	}
	want := map[string]string{"Apns-Topic": "com.example.mail", "Apns-Push-Type": "alert", "Apns-Priority": "10",
		"Apns-Collapse-Id": "new-mail", "Apns-Expiration": strconv.FormatInt(clk.Now().Add(time.Hour).Unix(), 10)}
	for k, v := range want {
		if got := r.header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if got := reqs[1].header.Get("Apns-Priority"); got != "5" {
		t.Errorf("the second notification's priority = %q, want 5", got)
	}
	if got := reqs[1].header.Get("Apns-Collapse-Id"); got != "" {
		t.Errorf("a collapse id was sent without one: %q", got)
	}
	if got := reqs[1].header.Get("Apns-Expiration"); got != "0" {
		t.Errorf("apns-expiration without a TTL = %q, want 0", got)
	}
	if r.kid != "ABCDE12345" || r.claims["iss"] != "TEAM123456" || r.claims["iat"] != float64(clk.Now().Unix()) {
		t.Errorf("the provider token: kid %q, claims %v", r.kid, r.claims)
	}
	if string(r.payload) != `{"aps":{"badge":1}}` {
		t.Errorf("payload %s", r.payload)
	}
}

func TestProviderTokenRenewal(t *testing.T) {
	c, f, clk := testClient(t)
	send := func() string {
		t.Helper()
		_ = c.Send(context.Background(), alert())
		reqs := f.got()
		return reqs[len(reqs)-1].header.Get("Authorization")
	}
	first := send()
	clk.add(49 * time.Minute)
	if send() != first {
		t.Fatal("the provider token was made again within its life")
	}
	clk.add(2 * time.Minute)
	second := send()
	if second == first {
		t.Fatal("the provider token was not made again after 50 minutes")
	}

	// Apple calls the token expired: a new one, but not sooner than 20 minutes after the last.
	f.mu.Lock()
	f.answer = func(int) (int, string, http.Header) { return http.StatusForbidden, "ExpiredProviderToken", nil }
	f.mu.Unlock()
	err := c.Send(context.Background(), alert())
	var aerr *Error
	if !errors.As(err, &aerr) || aerr.Status != 403 || errors.Is(err, push.ErrRefused) || errors.Is(err, push.ErrGone) {
		t.Fatalf("an expired provider token: %v, want a temporary *Error", err)
	}
	f.mu.Lock()
	f.answer = nil
	f.mu.Unlock()
	clk.add(10 * time.Minute)
	if send() != second {
		t.Fatal("a refused provider token was made again within 20 minutes")
	}
	clk.add(10 * time.Minute)
	if send() == second {
		t.Fatal("a refused provider token was not made again after 20 minutes")
	}
}

func TestAnswers(t *testing.T) {
	cases := []struct {
		status  int
		reason  string
		header  http.Header
		gone    bool
		refused bool
		retry   time.Duration
	}{
		{status: 410, reason: "Unregistered", gone: true},
		{status: 400, reason: "BadDeviceToken", gone: true},
		{status: 400, reason: "BadCollapseId", refused: true},
		{status: 400, reason: "DeviceTokenNotForTopic", refused: true},
		{status: 413, reason: "PayloadTooLarge", refused: true},
		{status: 429, reason: "TooManyRequests", header: http.Header{"Retry-After": {"120"}}, retry: 2 * time.Minute},
		{status: 429, reason: "TooManyRequests", retry: time.Minute},
		{status: 500, reason: "InternalServerError"},
		{status: 503, reason: "ServiceUnavailable"},
	}
	for _, tc := range cases {
		c, f, _ := testClient(t)
		f.answer = func(int) (int, string, http.Header) { return tc.status, tc.reason, tc.header }
		err := c.Send(context.Background(), alert())
		if err == nil {
			t.Errorf("%d %s: no error", tc.status, tc.reason)
			continue
		}
		var rl *push.RetryLater
		if errors.Is(err, push.ErrGone) != tc.gone || errors.Is(err, push.ErrRefused) != tc.refused ||
			errors.As(err, &rl) != (tc.retry > 0) || tc.retry > 0 && rl.After != tc.retry {
			t.Errorf("%d %s: %v", tc.status, tc.reason, err)
		}
		if strings.Contains(err.Error(), testToken) {
			t.Errorf("%d %s: the error holds the device token", tc.status, tc.reason)
		}
	}
}

func TestRefusedBeforeSending(t *testing.T) {
	c, f, _ := testClient(t)
	for _, n := range []Notification{
		{Token: "not-hex/../x", Environment: Production, Payload: []byte(`{}`)},
		{Token: testToken + "0", Environment: Production, Payload: []byte(`{}`)},
		{Token: strings.Repeat("ab", 101), Environment: Production, Payload: []byte(`{}`)},
		{Token: testToken, Environment: "staging", Payload: []byte(`{}`)},
		{Token: testToken, Environment: Production, Payload: []byte(strings.Repeat("x", 4097))},
	} {
		if err := c.Send(context.Background(), n); !errors.Is(err, push.ErrGone) && !errors.Is(err, push.ErrRefused) {
			t.Errorf("%q in %q: %v, want gone or refused", n.Token, n.Environment, err)
		}
	}
	if n := len(f.got()); n != 0 {
		t.Errorf("%d requests reached APNs, want none", n)
	}
}

func TestNetworkErrorHoldsNoToken(t *testing.T) {
	c, f, _ := testClient(t)
	f.srv.Close()
	err := c.Send(context.Background(), alert())
	if err == nil || errors.Is(err, push.ErrGone) || errors.Is(err, push.ErrRefused) {
		t.Fatalf("a closed APNs: %v, want a temporary error", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("the error holds the device token: %v", err)
	}
}

func writeKey(t *testing.T, mode os.FileMode) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "AuthKey_ABCDE12345.p8")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path, key
}

func TestLoadKey(t *testing.T) {
	path, key := writeKey(t, 0o600)
	got, err := LoadKey(path)
	if err != nil {
		t.Fatalf("LoadKey: %v", err)
	}
	if !got.Equal(key) {
		t.Fatal("LoadKey read another key")
	}

	if runtime.GOOS != "windows" {
		open, _ := writeKey(t, 0o644)
		if _, err := LoadKey(open); err == nil || !strings.Contains(err.Error(), "0600") {
			t.Errorf("a key others may read: %v, want refused", err)
		}
	}

	bad := filepath.Join(t.TempDir(), "bad.p8")
	secretish := "THIS-IS-NOT-A-KEY-BUT-MUST-NOT-BE-ECHOED"
	if err := os.WriteFile(bad, []byte("-----BEGIN PRIVATE KEY-----\n"+secretish+"\n-----END PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKey(bad); err == nil || strings.Contains(err.Error(), secretish) {
		t.Errorf("a damaged key: %v, want refused without its contents", err)
	}

	rsaish, err := x509.MarshalPKCS8PrivateKey(mustP384(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rsaish})); err == nil {
		t.Error("a P-384 key was taken")
	}
	if _, err := LoadKey(filepath.Join(t.TempDir(), "missing.p8")); err == nil {
		t.Error("a missing key file was taken")
	}
}

func mustP384(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestNewChecksTheSettings(t *testing.T) {
	key := mustP256(t)
	good := Config{Key: key, KeyID: "ABCDE12345", TeamID: "TEAM123456", Topic: "com.example.mail"}
	if _, err := New(good); err != nil {
		t.Fatalf("New: %v", err)
	}
	for name, mod := range map[string]func(*Config){
		"no key":        func(c *Config) { c.Key = nil },
		"short key id":  func(c *Config) { c.KeyID = "ABC" },
		"lower team id": func(c *Config) { c.TeamID = "team123456" },
		"no topic":      func(c *Config) { c.Topic = "" },
		"a path topic":  func(c *Config) { c.Topic = "com.example/mail" },
	} {
		cfg := good
		mod(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func mustP256(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestValidToken(t *testing.T) {
	for s, want := range map[string]bool{testToken: true, "ab": true, "": false, "a": false, "zz": false,
		strings.Repeat("ab", 100): true, strings.Repeat("ab", 101): false, "ab/cd": false} {
		if ValidToken(s) != want {
			t.Errorf("ValidToken(%q) = %v", s, !want)
		}
	}
}
