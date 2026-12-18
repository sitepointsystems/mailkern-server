// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package apns sends notifications to Apple's push service (APNs) over HTTP/2, signed with a JWT made from the
// operator's APNs key (work item #1477, the server half of the iOS app's push).
//
//   - The key is a file (Apple's AuthKey_<key id>.p8, PKCS #8 in PEM) named by its path in the settings. It is read
//     once at start, and refused when anyone but its owner may read it. Its contents never appear in an error or
//     a log.
//   - The provider token is an ES256 JWT (header kid, claims iss and iat). It is made again after tokenLife, so no
//     token Apple sees is an hour old, and at most once every minTokenRenewal, as Apple asks.
//   - Send maps Apple's answers to the push package's errors: 410 and BadDeviceToken are push.ErrGone (the device
//     token is dead: drop it), 429 is a *push.RetryLater, an expired or refused provider token makes a new one and
//     is a temporary error, a 5xx or the network is a temporary error, any other 4xx is push.ErrRefused.
//   - No device token appears in an error: errors name the status and Apple's reason only.
package apns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
)

// The environments of a device token and Apple's hosts for them.
const (
	Production = "production"
	Sandbox    = "sandbox"

	ProductionHost = "https://api.push.apple.com"
	SandboxHost    = "https://api.sandbox.push.apple.com"
)

const (
	tokenLife       = 50 * time.Minute // Apple refuses a provider token older than an hour
	minTokenRenewal = 20 * time.Minute // and asks for a new one no more often than this
	requestTimeout  = 15 * time.Second
	maxAnswer       = 4 << 10
	maxPayload      = 4096 // Apple's limit for a notification
	maxToken        = 200  // hex characters of a device token
)

// Config is how the client reaches APNs. Hosts are the base URLs by environment; nil is Apple's (ProductionHost,
// SandboxHost), and tests point them at a local fake. HTTPClient nil is a client that speaks HTTP/2 with TLS 1.2
// or later, uses no proxy from the environment and follows no redirect. Now nil is time.Now.
type Config struct {
	Key        *ecdsa.PrivateKey // from LoadKey
	KeyID      string            // the key's id (10 characters)
	TeamID     string            // the Apple team's id (10 characters)
	Topic      string            // the app's bundle id
	Hosts      map[string]string // by environment
	HTTPClient *http.Client      // the client for the requests
	Now        func() time.Time  // the clock
}

// Notification is one notification to one device.
type Notification struct {
	Token       string        // the device token, hex
	Environment string        // Production or Sandbox
	PushType    string        // apns-push-type: "alert" (shown, or a badge only)
	Priority    int           // apns-priority: 10 now, 5 when the device may wait
	CollapseID  string        // apns-collapse-id, or "" for none
	TTL         time.Duration // how long Apple keeps it for a device that is offline; 0 is not at all
	Payload     []byte        // the JSON object with "aps"
}

// Error is Apple's answer to a notification it did not take.
type Error struct {
	Status int
	Reason string
}

func (e *Error) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("apns: status %d", e.Status)
	}
	return fmt.Sprintf("apns: status %d (%s)", e.Status, e.Reason)
}

// Client sends notifications.
type Client struct {
	cfg   Config
	hosts map[string]string
	http  *http.Client
	now   func() time.Time

	mu      sync.Mutex
	token   string
	made    time.Time
	invalid bool // Apple refused the token: make a new one as soon as minTokenRenewal allows
}

// LoadKey reads an APNs key from a .p8 file. A file that its group or others may read is refused (where the
// system has such modes). The error never holds the file's contents.
func LoadKey(path string) (*ecdsa.PrivateKey, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("apns: the key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("apns: the key file is not a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("apns: the key file may be read by others (mode %04o); make it 0600", info.Mode().Perm())
	}
	if info.Size() > 16<<10 {
		return nil, errors.New("apns: the key file is too large to be an APNs key")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("apns: the key file: %w", err)
	}
	return ParseKey(data)
}

// ParseKey reads an APNs key: a PEM "PRIVATE KEY" block with a PKCS #8 P-256 key.
func ParseKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("apns: the key is not a PEM PRIVATE KEY block")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("apns: the key is not a PKCS #8 private key")
	}
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("apns: the key is not a P-256 key")
	}
	return key, nil
}

// New checks the settings and makes a client.
func New(cfg Config) (*Client, error) {
	switch {
	case cfg.Key == nil:
		return nil, errors.New("apns: no key")
	case !idLike(cfg.KeyID):
		return nil, errors.New("apns: the key id is not 10 letters and digits")
	case !idLike(cfg.TeamID):
		return nil, errors.New("apns: the team id is not 10 letters and digits")
	case cfg.Topic == "" || len(cfg.Topic) > 255 || strings.ContainsAny(cfg.Topic, " \t\r\n/"):
		return nil, errors.New("apns: the topic is not a bundle id")
	}
	c := &Client{cfg: cfg, hosts: cfg.Hosts, http: cfg.HTTPClient, now: cfg.Now}
	if c.hosts == nil {
		c.hosts = map[string]string{Production: ProductionHost, Sandbox: SandboxHost}
	}
	if c.http == nil {
		c.http = &http.Client{
			Transport: &http.Transport{
				Proxy:               nil,
				ForceAttemptHTTP2:   true,
				TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     10 * time.Minute,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c, nil
}

func idLike(s string) bool {
	if len(s) != 10 {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// ValidToken reports whether s has the form of a device token: hex, of an even length, at most 200 characters.
func ValidToken(s string) bool {
	if s == "" || len(s) > maxToken || len(s)%2 != 0 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Topic is the app's bundle id the client sends for.
func (c *Client) Topic() string { return c.cfg.Topic }

// providerToken is the JWT, made again when it is old or Apple refused it.
func (c *Client) providerToken() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	age := now.Sub(c.made)
	if c.token != "" && age < tokenLife && !(c.invalid && age >= minTokenRenewal) {
		return c.token, nil
	}
	token, err := signJWT(c.cfg.Key, c.cfg.KeyID, c.cfg.TeamID, now)
	if err != nil {
		return "", err
	}
	c.token, c.made, c.invalid = token, now, false
	return token, nil
}

func (c *Client) refused() {
	c.mu.Lock()
	c.invalid = true
	c.mu.Unlock()
}

// signJWT makes the ES256 provider token Apple asks for.
func signJWT(key *ecdsa.PrivateKey, keyID, teamID string, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header, err := json.Marshal(map[string]string{"alg": "ES256", "kid": keyID})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{"iss": teamID, "iat": now.Unix()})
	if err != nil {
		return "", err
	}
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", errors.New("apns: signing the provider token failed")
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + enc.EncodeToString(sig), nil
}

// Send sends one notification.
func (c *Client) Send(ctx context.Context, n Notification) error {
	if !ValidToken(n.Token) {
		return push.ErrGone
	}
	host, ok := c.hosts[n.Environment]
	if !ok {
		return push.ErrRefused
	}
	if len(n.Payload) == 0 || len(n.Payload) > maxPayload {
		return push.ErrRefused
	}
	token, err := c.providerToken()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+n.Token, bytes.NewReader(n.Payload))
	if err != nil {
		return push.ErrRefused
	}
	req.Header.Set("Authorization", "bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("apns-topic", c.cfg.Topic)
	pushType := n.PushType
	if pushType == "" {
		pushType = "alert"
	}
	req.Header.Set("apns-push-type", pushType)
	if n.Priority != 0 {
		req.Header.Set("apns-priority", strconv.Itoa(n.Priority))
	}
	if n.CollapseID != "" {
		req.Header.Set("apns-collapse-id", n.CollapseID)
	}
	expiration := int64(0)
	if n.TTL > 0 {
		expiration = c.now().Add(n.TTL).Unix()
	}
	req.Header.Set("apns-expiration", strconv.FormatInt(expiration, 10))
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL holds the device token: the error names only what failed, never the URL.
		var uerr *url.Error
		if errors.As(err, &uerr) && uerr.Err != nil {
			return fmt.Errorf("apns: the request failed: %w", uerr.Err)
		}
		return errors.New("apns: the request failed")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var answer struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(body, &answer)
	reason := printable(answer.Reason)
	apnsErr := &Error{Status: resp.StatusCode, Reason: reason}
	switch {
	case resp.StatusCode == http.StatusGone, resp.StatusCode == http.StatusBadRequest && reason == "BadDeviceToken":
		return fmt.Errorf("%w: %w", push.ErrGone, apnsErr)
	case resp.StatusCode == http.StatusTooManyRequests:
		return &push.RetryLater{After: retryAfter(resp.Header.Get("Retry-After"))}
	case resp.StatusCode == http.StatusForbidden && (reason == "ExpiredProviderToken" || reason == "InvalidProviderToken"):
		c.refused()
		return apnsErr // temporary: the next try has a new token
	case resp.StatusCode >= 500:
		return apnsErr
	default:
		return fmt.Errorf("%w: %w", push.ErrRefused, apnsErr)
	}
}

func retryAfter(v string) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 && s <= 3600 {
		return time.Duration(s) * time.Second
	}
	return time.Minute
}

// printable keeps Apple's reason short and plain, for a log.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 64 {
			break
		}
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
