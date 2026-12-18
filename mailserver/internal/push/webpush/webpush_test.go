// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package webpush

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of RFC 8291, appendix A, byte for byte.
func TestEncryptRFC8291Example(t *testing.T) {
	plain := b64(t, "V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24")
	as, err := ecdh.P256().NewPrivateKey(b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	if got := base64.RawURLEncoding.EncodeToString(as.PublicKey().Bytes()); got != "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8" {
		t.Fatalf("server public key %s", got)
	}
	uaPriv, err := ecdh.P256().NewPrivateKey(b64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	uaPub := b64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	auth := b64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	salt := b64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	body, err := encrypt(uaPub, auth, plain, as, salt)
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := base64.RawURLEncoding.EncodeToString(body); got != want {
		t.Fatalf("body\n got %s\nwant %s", got, want)
	}
	back, err := Decrypt(uaPriv, auth, body)
	if err != nil || string(back) != string(plain) {
		t.Fatalf("decrypt: %q %v", back, err)
	}
}

func TestEncryptRefusals(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	if _, err := Encrypt(ua.PublicKey().Bytes(), auth, make([]byte, MaxPlaintext+1)); err == nil {
		t.Fatal("a message over the limit was encrypted")
	}
	if _, err := Encrypt([]byte{4, 1, 2}, auth, []byte("x")); err == nil {
		t.Fatal("a broken key was taken")
	}
	body, err := Encrypt(ua.PublicKey().Bytes(), auth, make([]byte, MaxPlaintext))
	if err != nil || len(body) != 4096 {
		t.Fatalf("largest message: %d bytes, %v", len(body), err)
	}
	body[len(body)-1] ^= 1
	if _, err := Decrypt(ua, auth, body); err == nil {
		t.Fatal("a changed body decrypted")
	}
}

func TestKeysAndJWT(t *testing.T) {
	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParsePrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{PrivateKey: key, Subject: "mailto:postmaster@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if s.PublicKey() != pub || len(b64(t, pub)) != 65 {
		t.Fatalf("public key %s, want %s", s.PublicKey(), pub)
	}
	tok, err := s.vapid("https://push.example.com")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := VerifyJWT(tok, b64(t, pub))
	if err != nil {
		t.Fatal(err)
	}
	if claims["aud"] != "https://push.example.com" || claims["sub"] != "mailto:postmaster@example.com" {
		t.Fatalf("claims %v", claims)
	}
	if exp := int64(claims["exp"].(float64)); exp <= time.Now().Unix() || exp > time.Now().Add(24*time.Hour).Unix() {
		t.Fatalf("exp %d", exp)
	}
	if again, _ := s.vapid("https://push.example.com"); again != tok {
		t.Fatal("the token was not kept")
	}
	if _, err := VerifyJWT(tok[:len(tok)-4]+"AAAA", b64(t, pub)); err == nil {
		t.Fatal("a changed signature verified")
	}
	for _, bad := range []string{"", "AAAA", strings.Repeat("A", 44), priv + "AA"} {
		if _, err := ParsePrivateKey(bad); err == nil {
			t.Errorf("key %q was taken", bad)
		}
	}
	for _, sub := range []string{"", "postmaster@example.com", "mailto:", "http://example.com", "https://"} {
		if _, err := New(Config{PrivateKey: key, Subject: sub}); err == nil {
			t.Errorf("subject %q was taken", sub)
		}
	}
}

func TestPublicAddr(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0",
		"::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "2002:a00:1::", "224.0.0.1", "203.0.113.5"} {
		if publicAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as public", a)
		}
		if refusePrivate("tcp", netip.AddrPortFrom(netip.MustParseAddr(a), 443).String(), nil) == nil {
			t.Errorf("the dialer would connect to %s", a)
		}
	}
	for _, a := range []string{"8.8.8.8", "2606:4700::1111", "142.250.74.10"} {
		if !publicAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s counted as private", a)
		}
	}
}

func newSender(t *testing.T, allow bool) *Sender {
	t.Helper()
	priv, _, _ := GenerateKey()
	key, _ := ParsePrivateKey(priv)
	s, err := New(Config{PrivateKey: key, Subject: "https://mail.example.com/", AllowPrivateAddresses: allow})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCheck(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	keys := push.Subscription{P256DH: ua.PublicKey().Bytes(), Auth: make([]byte, 16)}
	s := newSender(t, false)
	good := keys
	good.URL = "https://fcm.example.com/fcm/send/abc"
	if err := s.Check(good); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"http://push.example.com/x", "https://push.example.com:8443/x", "https://127.0.0.1/x", "https://[::1]/x",
		"https://10.0.0.1/x", "https://localhost/x", "https://intranet/x", "https://user:pw@push.example.com/x", "mailto:a@example.com",
		"https://push.example.com/" + strings.Repeat("a", MaxURL)} {
		sub := keys
		sub.URL = u
		if s.Check(sub) == nil {
			t.Errorf("%s taken", u)
		}
	}
	for _, sub := range []push.Subscription{{URL: good.URL}, {URL: good.URL, P256DH: keys.P256DH, Auth: make([]byte, 8)}, {URL: good.URL, P256DH: []byte{4, 0}, Auth: keys.Auth}} {
		if s.Check(sub) == nil {
			t.Errorf("keys %x/%x taken", sub.P256DH, sub.Auth)
		}
	}
	// a public-looking name that resolves to loopback is refused when connecting
	sub := keys
	sub.URL = "https://localtest.me.invalid.example/x"
	s.client.Transport.(*http.Transport).DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		if err := refusePrivate(network, "127.0.0.1:443", nil); err != nil {
			return nil, err
		}
		return nil, errors.New("unreachable")
	}
	if err := s.Send(context.Background(), sub, push.Message{Body: []byte("{}")}); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("send to loopback: %v", err)
	}
}

// endpoint is a local push service and browser in one: it checks the VAPID token, decrypts the message and keeps it.
type endpoint struct {
	t      *testing.T
	srv    *httptest.Server
	ua     *ecdh.PrivateKey
	auth   []byte
	vapid  []byte
	mu     sync.Mutex
	got    []string
	hdrs   []http.Header
	status int
	retry  string
}

func newEndpoint(t *testing.T, vapidPub string) *endpoint {
	e := &endpoint{t: t, auth: make([]byte, 16), vapid: b64(t, vapidPub), status: http.StatusCreated}
	e.ua, _ = ecdh.P256().GenerateKey(rand.Reader)
	rand.Read(e.auth)
	e.srv = httptest.NewTLSServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *endpoint) serve(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.status != http.StatusCreated {
		if e.retry != "" {
			w.Header().Set("Retry-After", e.retry)
		}
		w.WriteHeader(e.status)
		return
	}
	auth := r.Header.Get("Authorization")
	var tok, k string
	for _, p := range strings.Split(strings.TrimPrefix(auth, "vapid "), ",") {
		p = strings.TrimSpace(p)
		if v, ok := strings.CutPrefix(p, "t="); ok {
			tok = v
		}
		if v, ok := strings.CutPrefix(p, "k="); ok {
			k = v
		}
	}
	claims, err := VerifyJWT(tok, e.vapid)
	if err != nil || k != base64.RawURLEncoding.EncodeToString(e.vapid) || claims["aud"] != e.srv.URL {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(r.Body)
	plain, err := Decrypt(e.ua, e.auth, body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	e.got = append(e.got, string(plain))
	e.hdrs = append(e.hdrs, r.Header.Clone())
	w.WriteHeader(http.StatusCreated)
}

func TestSendToLocalEndpoint(t *testing.T) {
	s := newSender(t, true)
	e := newEndpoint(t, s.PublicKey())
	s.client.Transport.(*http.Transport).TLSClientConfig = e.srv.Client().Transport.(*http.Transport).TLSClientConfig
	sub := push.Subscription{URL: e.srv.URL + "/push/1", P256DH: e.ua.PublicKey().Bytes(), Auth: e.auth}
	msg := push.Message{Body: []byte(`{"@type":"StateChange"}`), TTL: time.Hour, Urgency: push.UrgencyNormal, Topic: "state"}
	if err := s.Send(context.Background(), sub, msg); err != nil {
		t.Fatal(err)
	}
	if len(e.got) != 1 || e.got[0] != `{"@type":"StateChange"}` {
		t.Fatalf("got %q", e.got)
	}
	if h := e.hdrs[0]; h.Get("TTL") != "3600" || h.Get("Topic") != "state" || h.Get("Urgency") != "normal" {
		t.Fatalf("headers %v", h)
	}
	// a key the browser did not subscribe with is refused by the service
	other := newSender(t, true)
	other.client = s.client
	if err := other.Send(context.Background(), sub, msg); !errors.Is(err, push.ErrRefused) {
		t.Fatalf("other key: %v", err)
	}
	for status, want := range map[int]func(error) bool{
		http.StatusGone:                  func(err error) bool { return errors.Is(err, push.ErrGone) },
		http.StatusNotFound:              func(err error) bool { return errors.Is(err, push.ErrGone) },
		http.StatusRequestEntityTooLarge: func(err error) bool { return errors.Is(err, push.ErrRefused) },
		http.StatusBadGateway: func(err error) bool {
			return err != nil && !errors.Is(err, push.ErrRefused) && !errors.Is(err, push.ErrGone)
		},
		http.StatusTooManyRequests: func(err error) bool {
			var rl *push.RetryLater
			return errors.As(err, &rl) && rl.After == 120*time.Second
		},
	} {
		e.mu.Lock()
		e.status, e.retry = status, "120"
		e.mu.Unlock()
		if err := s.Send(context.Background(), sub, msg); !want(err) {
			t.Errorf("HTTP %d: %v", status, err)
		}
	}
	// a redirect is not followed
	redir := httptest.NewTLSServer(http.RedirectHandler(e.srv.URL+"/push/1", http.StatusTemporaryRedirect))
	defer redir.Close()
	e.mu.Lock()
	e.status = http.StatusCreated
	e.mu.Unlock()
	n := len(e.got)
	sub.URL = redir.URL + "/x"
	if err := s.Send(context.Background(), sub, msg); err == nil || len(e.got) != n {
		t.Fatalf("redirect: %v, %d messages", err, len(e.got)-n)
	}
	if err := s.Send(context.Background(), sub, push.Message{Body: make([]byte, MaxPlaintext+1)}); !errors.Is(err, push.ErrRefused) {
		t.Fatalf("too long: %v", err)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{"": time.Minute, "30": 30 * time.Second, "0": time.Second, "999999": 24 * time.Hour,
		now.Add(5 * time.Minute).Format(http.TimeFormat): 5 * time.Minute, "soon": time.Minute} {
		if got := retryAfter(v, now); got != want {
			t.Errorf("%q: %s, want %s", v, got, want)
		}
	}
}

func TestMux(t *testing.T) {
	s := newSender(t, false)
	m := push.Mux{s}
	if err := m.Check(push.Subscription{URL: "https://push.example.com/x"}); err == nil {
		t.Fatal("a subscription without keys was taken")
	}
	if err := (push.Mux{}).Check(push.Subscription{}); !errors.Is(err, push.ErrNoTransport) {
		t.Fatalf("empty mux: %v", err)
	}
}
