// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package fcm

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
)

// Every test runs against a fake FCM and a fake OAuth token endpoint on loopback, with a key made here: no test
// reaches Google.

const (
	testProject = "example-mail-1234"
	testEmail   = "relay@example-mail-1234.iam.gserviceaccount.com"
	testToken   = "dGVzdC1yZWdpc3RyYXRpb24tdG9rZW4:APA91bExample_token-0123456789"
)

var (
	keyOnce sync.Once
	testKey *rsa.PrivateKey
)

func key(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = k
	})
	return testKey
}

func pkcs8PEM(t *testing.T, k any) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// accountJSON is a service-account file as Firebase gives one, with fields changed by over.
func accountJSON(t *testing.T, over map[string]any) []byte {
	t.Helper()
	m := map[string]any{
		"type":                        "service_account",
		"project_id":                  testProject,
		"private_key_id":              "0123456789abcdef",
		"private_key":                 pkcs8PEM(t, key(t)),
		"client_email":                testEmail,
		"client_id":                   "123456789012345678901",
		"auth_uri":                    "https://accounts.google.com/o/oauth2/auth",
		"token_uri":                   TokenURI,
		"auth_provider_x509_cert_url": "https://www.googleapis.com/oauth2/v1/certs",
		"universe_domain":             "googleapis.com",
	}
	for k, v := range over {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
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

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// fake is the fake Google: the token endpoint at /token and FCM at /v1/.
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	clk     *clock
	fetches atomic.Int32
	delay   time.Duration // how long the token endpoint takes

	mu       sync.Mutex
	issued   []string // the access tokens given, in order
	bodies   [][]byte // the bodies of messages:send
	auths    []string // their Authorization headers
	paths    []string
	answer   func(w http.ResponseWriter) // FCM's answer; nil is 200
	badToken bool                        // the token endpoint refuses
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, clk: &clock{now: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/token":
		f.token(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/"):
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		answer := f.answer
		f.mu.Unlock()
		if answer == nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"projects/`+testProject+`/messages/0:1"}`)
			return
		}
		answer(w)
	default:
		http.NotFound(w, r)
	}
}

// token checks the assertion as Google does, with the test key's public half, and answers an access token.
func (f *fake) token(w http.ResponseWriter, r *http.Request) {
	f.fetches.Add(1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if err := r.ParseForm(); err != nil || r.Method != http.MethodPost {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
		f.t.Errorf("grant_type %q", r.Form.Get("grant_type"))
	}
	if err := f.check(r.Form.Get("assertion")); err != nil {
		f.t.Errorf("the assertion: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`)
		return
	}
	f.mu.Lock()
	bad := f.badToken
	access := fmt.Sprintf("ya29.test-access-%d", len(f.issued)+1)
	if !bad {
		f.issued = append(f.issued, access)
	}
	f.mu.Unlock()
	if bad {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"`+testEmail+` is disabled"}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":3599,"token_type":"Bearer"}`, access)
}

func (f *fake) check(jwt string) error {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return errors.New("not three parts")
	}
	enc := base64.RawURLEncoding
	var header map[string]string
	if b, err := enc.DecodeString(parts[0]); err != nil || json.Unmarshal(b, &header) != nil {
		return errors.New("the header")
	}
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		return fmt.Errorf("the header %v", header)
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil {
		return errors.New("the signature is not base64url")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key(f.t).PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		return errors.New("the signature does not verify")
	}
	var claims struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}
	if b, err := enc.DecodeString(parts[1]); err != nil || json.Unmarshal(b, &claims) != nil {
		return errors.New("the claims")
	}
	now := f.clk.Now().Unix()
	if claims.Iss != testEmail || claims.Scope != Scope || claims.Aud != TokenURI || claims.Iat != now || claims.Exp != now+3600 {
		return fmt.Errorf("the claims %+v at %d", claims, now)
	}
	return nil
}

func (f *fake) client(t *testing.T) *Client {
	t.Helper()
	acct, err := ParseServiceAccount(accountJSON(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Account: acct, Host: f.srv.URL, TokenURL: f.srv.URL + "/token", Now: f.clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fake) sent() (bodies [][]byte, auths, paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.bodies...), append([]string(nil), f.auths...), append([]string(nil), f.paths...)
}

func newMail(count string) Message {
	return Message{Token: testToken, Data: map[string]string{"type": "new-mail", "count": count}, Priority: PriorityHigh,
		CollapseKey: "new-mail", TTL: 24 * time.Hour}
}

// The request: the path of the project, the bearer access token, and the data message with nothing else.
func TestSendRequest(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	if err := c.Send(context.Background(), newMail("3")); err != nil {
		t.Fatal(err)
	}
	m := newMail("0")
	m.Data["type"], m.Priority = "count", PriorityNormal
	if err := c.Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	bodies, auths, paths := f.sent()
	if len(bodies) != 2 {
		t.Fatalf("%d sends", len(bodies))
	}
	for i := range bodies {
		if paths[i] != "POST /v1/projects/"+testProject+"/messages:send" || auths[i] != "Bearer ya29.test-access-1" {
			t.Errorf("send %d: %s, %s", i, paths[i], auths[i])
		}
	}
	want := `{"message":{"token":"` + testToken + `","data":{"count":"3","type":"new-mail"},"android":{"priority":"HIGH","collapse_key":"new-mail","ttl":"86400s"}}}`
	if string(bodies[0]) != want {
		t.Errorf("the new-mail body:\n%s\nwant\n%s", bodies[0], want)
	}
	want = `{"message":{"token":"` + testToken + `","data":{"count":"0","type":"count"},"android":{"priority":"NORMAL","collapse_key":"new-mail","ttl":"86400s"}}}`
	if string(bodies[1]) != want {
		t.Errorf("the count body:\n%s\nwant\n%s", bodies[1], want)
	}
	if strings.Contains(string(bodies[0]), "notification") {
		t.Error("a notification block went to FCM")
	}
}

// One access token serves many sends; a new one comes at 50 minutes on the test clock, and after a 401.
func TestAccessTokenRenewal(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	for range 5 {
		if err := c.Send(context.Background(), newMail("1")); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.fetches.Load(); n != 1 {
		t.Fatalf("%d token fetches for 5 sends, want 1", n)
	}
	f.clk.advance(49 * time.Minute)
	_ = c.Send(context.Background(), newMail("1"))
	if n := f.fetches.Load(); n != 1 {
		t.Fatalf("renewed at 49 minutes: %d fetches", n)
	}
	f.clk.advance(time.Minute)
	_ = c.Send(context.Background(), newMail("1"))
	if n := f.fetches.Load(); n != 2 {
		t.Fatalf("not renewed at 50 minutes: %d fetches", n)
	}
	_, auths, _ := f.sent()
	if auths[len(auths)-1] != "Bearer ya29.test-access-2" {
		t.Fatalf("the renewed token is not used: %s", auths[len(auths)-1])
	}

	// FCM answers 401: the error is temporary, and the next send fetches a new token.
	f.mu.Lock()
	f.answer = func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"Request had invalid authentication credentials."}}`)
	}
	f.mu.Unlock()
	err := c.Send(context.Background(), newMail("1"))
	if err == nil || errors.Is(err, push.ErrGone) || errors.Is(err, push.ErrRefused) {
		t.Fatalf("401: %v, want a temporary error", err)
	}
	f.mu.Lock()
	f.answer = nil
	f.mu.Unlock()
	if err := c.Send(context.Background(), newMail("1")); err != nil {
		t.Fatal(err)
	}
	if n := f.fetches.Load(); n != 3 {
		t.Fatalf("no new token after a 401: %d fetches", n)
	}
	_, auths, _ = f.sent()
	if auths[len(auths)-1] != "Bearer ya29.test-access-3" {
		t.Fatalf("after a 401: %s", auths[len(auths)-1])
	}
}

// Sends that start together fetch one access token.
func TestConcurrentSendsFetchOnce(t *testing.T) {
	f := newFake(t)
	f.delay = 50 * time.Millisecond
	c := f.client(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- c.Send(context.Background(), newMail("2"))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := f.fetches.Load(); n != 1 {
		t.Fatalf("%d token fetches for 8 sends at once, want 1", n)
	}
}

// FCM's answers map to the push errors; no error names a token, the assertion or the key.
func TestSendErrors(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	answer := func(status int, header map[string]string, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	const (
		unregistered = `{"error":{"code":404,"message":"Requested entity was not found. ` + testToken + `","status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
		badToken     = `{"error":{"code":400,"message":"The registration token is not a valid FCM registration token","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"},{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.token","description":"Invalid registration token"}]}]}}`
		badTTL       = `{"error":{"code":400,"message":"Invalid value at 'message.android.ttl'","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.android.ttl","description":"Invalid value"}]}]}}`
		quota        = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"QUOTA_EXCEEDED"}]}}`
		unavailable  = `{"error":{"code":503,"status":"UNAVAILABLE","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNAVAILABLE"}]}}`
		senderID     = `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`
	)
	var all []error
	for _, tc := range []struct {
		name   string
		answer func(http.ResponseWriter)
		check  func(error) bool
	}{
		{"404 UNREGISTERED", answer(404, nil, unregistered), func(err error) bool { return errors.Is(err, push.ErrGone) }},
		{"400 on message.token", answer(400, nil, badToken), func(err error) bool { return errors.Is(err, push.ErrGone) }},
		{"another 400", answer(400, nil, badTTL), func(err error) bool { return errors.Is(err, push.ErrRefused) && !errors.Is(err, push.ErrGone) }},
		{"403", answer(403, nil, senderID), func(err error) bool { return errors.Is(err, push.ErrRefused) }},
		{"429", answer(429, map[string]string{"Retry-After": "7"}, quota), func(err error) bool {
			var rl *push.RetryLater
			return errors.As(err, &rl) && rl.After == 7*time.Second
		}},
		{"503", answer(503, nil, unavailable), func(err error) bool {
			var e *Error
			return errors.As(err, &e) && e.Status == 503 && !errors.Is(err, push.ErrGone) && !errors.Is(err, push.ErrRefused)
		}},
		{"a closed connection", func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}, func(err error) bool {
			var rl *push.RetryLater
			return err != nil && !errors.Is(err, push.ErrGone) && !errors.Is(err, push.ErrRefused) && !errors.As(err, &rl)
		}},
	} {
		f.mu.Lock()
		f.answer = tc.answer
		f.mu.Unlock()
		err := c.Send(context.Background(), newMail("1"))
		if !tc.check(err) {
			t.Errorf("%s: %v", tc.name, err)
		}
		all = append(all, err)
	}

	// A token that is not one is gone before anything is sent; a priority that is not one is refused.
	bad := newMail("1")
	bad.Token = "not a token"
	if err := c.Send(context.Background(), bad); !errors.Is(err, push.ErrGone) {
		t.Errorf("a bad token: %v", err)
	}
	bad = newMail("1")
	bad.Priority = "URGENT"
	if err := c.Send(context.Background(), bad); !errors.Is(err, push.ErrRefused) {
		t.Errorf("a bad priority: %v", err)
	}

	// The token endpoint refusing: an error that names its code, not the account.
	f.clk.advance(2 * time.Hour)
	f.mu.Lock()
	f.badToken, f.answer = true, nil
	f.mu.Unlock()
	err := c.Send(context.Background(), newMail("1"))
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("a refused assertion: %v", err)
	}
	all = append(all, err)

	f.mu.Lock()
	issued := append([]string(nil), f.issued...)
	f.mu.Unlock()
	keyPEM := pkcs8PEM(t, key(t))
	secrets := append([]string{testToken, "ya29.", testEmail, keyPEM[40:80], key(t).D.String()[:20]}, issued...)
	for _, err := range all {
		for _, s := range secrets {
			if err != nil && strings.Contains(err.Error(), s) {
				t.Errorf("the error %q holds %q", err, s)
			}
		}
		if err != nil && strings.Contains(err.Error(), "eyJ") { // a JWT's header
			t.Errorf("the error %q holds the assertion", err)
		}
	}
}

func TestValidToken(t *testing.T) {
	for s, want := range map[string]bool{
		testToken:                   true,
		"a":                         true,
		strings.Repeat("A", 512):    true,
		"":                          false,
		strings.Repeat("A", 513):    false,
		"has space":                 false,
		"slash/":                    false,
		"dot.":                      false,
		"plus+":                     false,
		"MixedCase_Kept:As-Sent123": true,
	} {
		if got := ValidToken(s); got != want {
			t.Errorf("ValidToken(%.20q) = %v", s, got)
		}
	}
}

// The service-account file: taken as Firebase gives it, refused for each way it can be wrong, and never quoted in
// an error. Its String does not print the key.
func TestServiceAccountFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	acct, err := LoadServiceAccount(write("good.json", accountJSON(t, nil), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if acct.ProjectID != testProject || acct.ClientEmail != testEmail || acct.TokenURI != TokenURI || !acct.Key.Equal(key(t)) {
		t.Fatalf("the account: %v", acct)
	}
	for _, s := range []string{fmt.Sprint(acct), fmt.Sprintf("%v %+v %#v", acct, acct, acct)} {
		if strings.Contains(s, key(t).D.String()[:20]) || strings.Contains(s, "PRIVATE") {
			t.Fatalf("the account prints its key: %s", s)
		}
	}

	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"too large":         write("large.json", append(accountJSON(t, nil), []byte(strings.Repeat(" ", 16<<10))...), 0o600),
		"not JSON":          write("text.json", []byte("-----BEGIN PRIVATE KEY-----\n"+pkcs8PEM(t, key(t))[28:]), 0o600),
		"the wrong type":    write("user.json", accountJSON(t, map[string]any{"type": "authorized_user"}), 0o600),
		"an EC key":         write("ec.json", accountJSON(t, map[string]any{"private_key": pkcs8PEM(t, ecKey)}), 0o600),
		"a PKCS #1 key":     write("pkcs1.json", accountJSON(t, map[string]any{"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key(t))}))}), 0o600),
		"another token_uri": write("uri.json", accountJSON(t, map[string]any{"token_uri": "https://token.example.com/token"}), 0o600),
		"no project id":     write("project.json", accountJSON(t, map[string]any{"project_id": ""}), 0o600),
		"a missing file":    filepath.Join(dir, "missing.json"),
	}
	if runtime.GOOS != "windows" {
		cases["mode 0644"] = write("open.json", accountJSON(t, nil), 0o644)
		cases["mode 0640"] = write("group.json", accountJSON(t, nil), 0o640)
	}
	keyPEM := pkcs8PEM(t, key(t))
	for name, path := range cases {
		_, err := LoadServiceAccount(path)
		if err == nil {
			t.Errorf("%s: taken", name)
			continue
		}
		if strings.Contains(err.Error(), keyPEM[40:80]) || strings.Contains(err.Error(), testEmail) || strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("%s: the file is in the error: %v", name, err)
		}
	}
}

func TestNewRefusals(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Error("no account: taken")
	}
	acct, err := ParseServiceAccount(accountJSON(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Account: acct, Host: "ftp://fcm.example.com"}); err == nil {
		t.Error("an ftp host: taken")
	}
	c, err := New(Config{Account: acct})
	if err != nil || c.host != Host || c.tokenURL != TokenURI || c.ProjectID() != testProject {
		t.Fatalf("Google's hosts by default: %v %+v", err, c)
	}
}
