// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package webpush is the push.Transport for browsers (work item #689): web push (RFC 8030) with the message
// encrypted for the browser (RFC 8291, aes128gcm of RFC 8188) and the server identified by VAPID (RFC 8292).
// Go's standard library only.
//
//   - The VAPID key is a P-256 key pair, the private half a setting of the server (MK_MAIL_PUSH_VAPID_PRIVATE_KEY,
//     made by "mk-admin vapid-keys"); the public half is what a browser's PushManager.subscribe gets as
//     applicationServerKey, so the push service delivers only messages signed with it. The subject is a
//     mailto: or https: contact for the push service's operator.
//   - A subscription needs an https URL and the browser's keys (p256dh, auth): a message is never sent in clear.
//   - The URL is the client's choice, so the sender guards against being used to reach the server's own network
//     (SSRF): https on the default port only, no user part, and every address the name resolves to must be a
//     public unicast address, checked when the connection is made (after the DNS answer, so a name that
//     resolves to 127.0.0.1 or 10.0.0.1 is refused too). Redirects are not followed. Tests turn the address
//     check off with AllowPrivateAddresses.
//   - Every request has a time limit (Timeout) and reads at most 4 KiB of the answer.
//   - The answer: 2xx sent; 404 and 410 push.ErrGone; 429 *push.RetryLater with the Retry-After; another 4xx
//     push.ErrRefused (401 and 403 also when the VAPID key does not match the one the browser subscribed with);
//     5xx and network errors a temporary error.
package webpush

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/netguard"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
)

const (
	// MaxPlaintext is the largest message body: a push service takes at least 4096 bytes of payload, which is the
	// 86-byte header, the plaintext, its 1-byte delimiter and the 16-byte tag (RFC 8291, 4).
	MaxPlaintext = 4096 - 86 - 1 - 16
	// MaxURL is the longest subscription URL taken.
	MaxURL = 2048
	// Timeout is the time limit of one request, connection included.
	Timeout = 15 * time.Second
	// maxAnswer is how much of the push service's answer is read.
	maxAnswer = 4 << 10
	// recordSize is the aes128gcm record size: one record holds the whole message.
	recordSize = 4096
	// jwtLife is how long a VAPID token is valid (RFC 8292 allows at most 24 hours); one is used again until
	// jwtRenew before its end.
	jwtLife  = 12 * time.Hour
	jwtRenew = time.Hour
	// maxRetryAfter caps a service's Retry-After.
	maxRetryAfter = 24 * time.Hour
)

// Config is the sender's settings.
type Config struct {
	PrivateKey *ecdsa.PrivateKey // the VAPID key (P-256)
	Subject    string            // mailto: or https: contact for the push service
	// AllowPrivateAddresses lets a subscription reach loopback and private addresses and any port. Only tests set it.
	AllowPrivateAddresses bool
	// RootCAs replaces the system's roots; only tests set it (for a local https push endpoint).
	RootCAs *x509.CertPool
	// UserAgent is sent with every request; default "mailkern-push".
	UserAgent string
}

// Sender is the web push transport.
type Sender struct {
	key     *ecdsa.PrivateKey
	pub     []byte // the VAPID public key, uncompressed
	subject string
	client  *http.Client
	allowPv bool
	ua      string
	now     func() time.Time

	mu   sync.Mutex
	jwts map[string]cachedJWT // by audience (the push service's origin)
}

type cachedJWT struct {
	token string
	exp   time.Time
}

// New returns a sender, or why the settings cannot be used.
func New(cfg Config) (*Sender, error) {
	if cfg.PrivateKey == nil || cfg.PrivateKey.Curve != elliptic.P256() {
		return nil, errors.New("webpush: the VAPID key must be a P-256 key")
	}
	if err := checkSubject(cfg.Subject); err != nil {
		return nil, err
	}
	pub, err := cfg.PrivateKey.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("webpush: the VAPID key: %w", err)
	}
	s := &Sender{key: cfg.PrivateKey, pub: pub, subject: cfg.Subject, allowPv: cfg.AllowPrivateAddresses,
		ua: cfg.UserAgent, now: time.Now, jwts: map[string]cachedJWT{}}
	if s.ua == "" {
		s.ua = "mailkern-push"
	}
	dialer := &net.Dialer{Timeout: Timeout, KeepAlive: 30 * time.Second}
	if !cfg.AllowPrivateAddresses {
		dialer.Control = refusePrivate
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.RootCAs},
		TLSHandshakeTimeout:   Timeout,
		ResponseHeaderTimeout: Timeout,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
		Proxy:                 nil, // never a proxy from the environment: the address check is ours
	}
	s.client = &http.Client{
		Transport:     tr,
		Timeout:       Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return s, nil
}

func checkSubject(sub string) error {
	u, err := url.Parse(sub)
	if err != nil || len(sub) > 256 || (u.Scheme != "mailto" || u.Opaque == "" || !strings.Contains(u.Opaque, "@")) && (u.Scheme != "https" || u.Host == "") {
		return errors.New("webpush: the VAPID subject must be a mailto: address or an https: URL")
	}
	return nil
}

// Name names the transport.
func (s *Sender) Name() string { return "webpush" }

// PublicKey is the VAPID public key, base64url without padding: a browser's applicationServerKey.
func (s *Sender) PublicKey() string { return base64.RawURLEncoding.EncodeToString(s.pub) }

// Check answers nil for an https URL with the browser's keys.
func (s *Sender) Check(sub push.Subscription) error {
	if len(sub.URL) > MaxURL {
		return errors.New("the url is too long")
	}
	u, err := url.Parse(sub.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return errors.New("the url must be an https URL")
	}
	if !s.allowPv {
		if p := u.Port(); p != "" && p != "443" {
			return errors.New("the url must use the default https port")
		}
		if a, err := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); err == nil && !publicAddr(a) {
			return errors.New("the url must not name a private address")
		}
		if h := strings.ToLower(u.Hostname()); h == "localhost" || strings.HasSuffix(h, ".localhost") || !strings.Contains(h, ".") && net.ParseIP(h) == nil {
			return errors.New("the url must name a public host")
		}
	}
	if len(sub.P256DH) == 0 || len(sub.Auth) == 0 {
		return errors.New("web push needs the browser's keys (p256dh and auth)")
	}
	if len(sub.Auth) != 16 {
		return errors.New("the auth key must be 16 bytes")
	}
	if _, err := ecdh.P256().NewPublicKey(sub.P256DH); err != nil {
		return errors.New("the p256dh key is not a P-256 public key")
	}
	return nil
}

// Send encrypts the message for the browser and posts it to the push service.
func (s *Sender) Send(ctx context.Context, sub push.Subscription, msg push.Message) error {
	if err := s.Check(sub); err != nil {
		return fmt.Errorf("%w: %s", push.ErrRefused, err)
	}
	if len(msg.Body) > MaxPlaintext {
		return fmt.Errorf("%w: the message is %d bytes, more than %d", push.ErrRefused, len(msg.Body), MaxPlaintext)
	}
	body, err := Encrypt(sub.P256DH, sub.Auth, msg.Body)
	if err != nil {
		return fmt.Errorf("%w: %s", push.ErrRefused, err)
	}
	u, _ := url.Parse(sub.URL)
	token, err := s.vapid(u.Scheme + "://" + u.Host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("%w: %s", push.ErrRefused, err)
	}
	ttl := max(int(msg.TTL/time.Second), 0)
	h := req.Header
	h.Set("TTL", strconv.Itoa(ttl))
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Encoding", "aes128gcm")
	h.Set("Authorization", "vapid t="+token+", k="+s.PublicKey())
	h.Set("User-Agent", s.ua)
	if msg.Urgency != "" {
		h.Set("Urgency", msg.Urgency)
	}
	if msg.Topic != "" {
		h.Set("Topic", msg.Topic)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("webpush: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswer))
	_ = resp.Body.Close()
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		return nil
	case c == http.StatusNotFound || c == http.StatusGone:
		return push.ErrGone
	case c == http.StatusTooManyRequests:
		return &push.RetryLater{After: retryAfter(resp.Header.Get("Retry-After"), s.now())}
	case c >= 400 && c < 500:
		return fmt.Errorf("%w: HTTP %d", push.ErrRefused, c)
	default:
		return fmt.Errorf("webpush: the push service answered HTTP %d", c)
	}
}

// retryAfter reads a Retry-After of seconds or an HTTP date, within 1 second and maxRetryAfter; a minute when
// there is none.
func retryAfter(v string, now time.Time) time.Duration {
	d := time.Minute
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	return min(max(d, time.Second), maxRetryAfter)
}

// vapid is the VAPID token for an audience, made again when it is near its end.
func (s *Sender) vapid(aud string) (string, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.jwts[aud]; ok && c.exp.Sub(now) > jwtRenew {
		return c.token, nil
	}
	if len(s.jwts) > 1024 {
		clear(s.jwts) // a bound on audiences remembered; tokens are cheap to make again
	}
	exp := now.Add(jwtLife)
	token, err := signJWT(s.key, aud, s.subject, exp)
	if err != nil {
		return "", err
	}
	s.jwts[aud] = cachedJWT{token: token, exp: exp}
	return token, nil
}

// signJWT makes an ES256 JWT with the claims of RFC 8292, section 2.
func signJWT(key *ecdsa.PrivateKey, aud, sub string, exp time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": exp.Unix(), "sub": sub})
	if err != nil {
		return "", err
	}
	signing := header + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, sv, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", fmt.Errorf("webpush: signing the VAPID token: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sv.FillBytes(sig[32:])
	return signing + "." + enc.EncodeToString(sig), nil
}

// VerifyJWT checks an ES256 token against a public key (uncompressed), and returns its claims. The tests' push
// endpoint uses it as a push service would.
func VerifyJWT(token string, pub []byte) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("webpush: not a JWT")
	}
	enc := base64.RawURLEncoding
	sig, err := enc.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, errors.New("webpush: the signature is not 64 bytes")
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(key, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return nil, errors.New("webpush: the signature does not verify")
	}
	head, err := enc.DecodeString(parts[0])
	if err != nil || !strings.Contains(string(head), `"ES256"`) {
		return nil, errors.New("webpush: not an ES256 token")
	}
	body, err := enc.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var claims map[string]any
	if err := json.Unmarshal(body, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// Encrypt encrypts a message for a browser (RFC 8291) with a new key pair and salt.
func Encrypt(uaPublic, authSecret, plaintext []byte) ([]byte, error) {
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(uaPublic, authSecret, plaintext, as, salt)
}

// encrypt is Encrypt with the server's key pair and salt given (the RFC's example in the tests).
func encrypt(uaPublic, authSecret, plaintext []byte, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, errors.New("webpush: the message is too long")
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, errors.New("webpush: the p256dh key is not a P-256 public key")
	}
	secret, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPublic := as.PublicKey().Bytes()
	cek, nonce, err := deriveKeys(secret, authSecret, salt, ua.Bytes(), asPublic)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	header := make([]byte, 0, 86)
	header = append(header, salt...)
	header = binary.BigEndian.AppendUint32(header, recordSize)
	header = append(header, byte(len(asPublic)))
	header = append(header, asPublic...)
	padded := append(append(make([]byte, 0, len(plaintext)+1), plaintext...), 0x02) // the last record's delimiter
	return gcm.Seal(header, nonce, padded, nil), nil
}

// deriveKeys derives the content encryption key and nonce (RFC 8291, 3.4, and RFC 8188, 2.2).
func deriveKeys(ecdhSecret, authSecret, salt, uaPublic, asPublic []byte) (cek, nonce []byte, err error) {
	keyInfo := "WebPush: info\x00" + string(uaPublic) + string(asPublic)
	ikm, err := hkdf.Key(sha256.New, ecdhSecret, authSecret, keyInfo, 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	if cek, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	if nonce, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12); err != nil {
		return nil, nil, err
	}
	return cek, nonce, nil
}

// Decrypt reverses Encrypt with the browser's private key and auth secret: what a browser does, used by the
// tests' push endpoint.
func Decrypt(ua *ecdh.PrivateKey, authSecret, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("webpush: the body is shorter than its header")
	}
	salt, idLen := body[:16], int(body[20])
	if len(body) < 21+idLen+16 {
		return nil, errors.New("webpush: the body is shorter than its header")
	}
	asPublic := body[21 : 21+idLen]
	as, err := ecdh.P256().NewPublicKey(asPublic)
	if err != nil {
		return nil, err
	}
	secret, err := ua.ECDH(as)
	if err != nil {
		return nil, err
	}
	cek, nonce, err := deriveKeys(secret, authSecret, salt, ua.PublicKey().Bytes(), asPublic)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, body[21+idLen:], nil)
	if err != nil {
		return nil, err
	}
	i := len(plain) - 1
	for i >= 0 && plain[i] == 0 {
		i--
	}
	if i < 0 || plain[i] != 0x02 {
		return nil, errors.New("webpush: no last-record delimiter")
	}
	return plain[:i], nil
}

// refusePrivate is the dialer's check of the address it is about to connect to.
var refusePrivate = netguard.Refuse(nil)

// publicAddr: a global unicast address outside the private, shared and documentation ranges (package netguard).
func publicAddr(a netip.Addr) bool { return netguard.Public(a) }

// ParsePrivateKey reads a VAPID private key: the 32-byte P-256 scalar in base64url (with or without padding), as
// "mk-admin vapid-keys" prints it.
func ParsePrivateKey(s string) (*ecdsa.PrivateKey, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("webpush: the VAPID private key must be 32 bytes in base64url")
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, errors.New("webpush: the VAPID private key is not a P-256 key")
	}
	return key, nil
}

// GenerateKey makes a VAPID key pair: the private key for the setting and the public key, both base64url.
func GenerateKey() (private, public string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	raw, err := key.Bytes()
	if err != nil {
		return "", "", err
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), base64.RawURLEncoding.EncodeToString(pub), nil
}
