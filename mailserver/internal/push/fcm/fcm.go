// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package fcm sends data messages to Firebase Cloud Messaging (the FCM HTTP v1 API) for the Android app, as the
// second target of the push relay (work item #1504, the server half of plan #1488; package apns is the first).
//
//   - The operator's Firebase service account is a JSON key file named by its path in the settings. It is read once
//     at start, and refused when its group or others may read it, when it is over 16 KiB, when it is not a
//     service_account, when its token_uri is not Google's, or when its key is not RSA in PKCS #8. Its contents never
//     appear in an error or a log.
//   - The access token comes from Google's OAuth 2 token endpoint for an RS256 JWT assertion signed with the
//     account's key (scope firebase.messaging, an hour). It serves every send until 10 minutes before it runs out, is
//     fetched by one caller at a time, and is dropped when FCM answers 401.
//   - Send maps FCM's answers to the push package's errors: 404 UNREGISTERED and a 400 INVALID_ARGUMENT that names
//     message.token are push.ErrGone (the registration token is dead: drop the device), 429 is a *push.RetryLater,
//     401 and a 5xx or the network are temporary errors, any other 4xx is push.ErrRefused (our own message's fault,
//     which must not remove every device).
//   - No registration token, access token, assertion or part of the key appears in an error: errors name the status
//     and FCM's error code only.
//   - Standard library only: no Firebase SDK and no OAuth package.
package fcm

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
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

// Google's endpoints and the scope of the access token.
const (
	Host     = "https://fcm.googleapis.com"
	TokenURI = "https://oauth2.googleapis.com/token"
	Scope    = "https://www.googleapis.com/auth/firebase.messaging"
)

// The priorities of an Android message.
const (
	PriorityHigh   = "HIGH"
	PriorityNormal = "NORMAL"
)

const (
	assertionLife  = time.Hour
	renewBefore    = 10 * time.Minute // an access token is renewed this long before it runs out
	requestTimeout = 15 * time.Second
	maxFile        = 16 << 10
	maxAnswer      = 16 << 10
	maxData        = 4096 // FCM's limit for a data payload
	maxToken       = 512
)

// ServiceAccount is what the client takes from Firebase's service-account key. Its String names the project and
// the account, never the key.
type ServiceAccount struct {
	ProjectID   string
	ClientEmail string
	TokenURI    string
	Key         *rsa.PrivateKey
}

func (a *ServiceAccount) String() string {
	return fmt.Sprintf("fcm service account %s of project %s", a.ClientEmail, a.ProjectID)
}

// GoString keeps the key out of %#v as well.
func (a *ServiceAccount) GoString() string { return a.String() }

// Config is how the client reaches FCM. Host is FCM's base URL and TokenURL the OAuth token endpoint; "" is
// Google's (Host, and the account's token_uri), and tests point them at a local fake. HTTPClient nil is a client
// with TLS 1.2 or later that uses no proxy from the environment and follows no redirect. Now nil is time.Now.
type Config struct {
	Account    *ServiceAccount // from LoadServiceAccount
	Host       string
	TokenURL   string
	HTTPClient *http.Client
	Now        func() time.Time
}

// Message is one data message to one device.
type Message struct {
	Token       string            // the FCM registration token
	Data        map[string]string // the data payload: FCM's values are strings
	Priority    string            // PriorityHigh or PriorityNormal
	CollapseKey string            // a message with the same key replaces one FCM still holds; "" for none
	TTL         time.Duration     // how long FCM keeps it for a device that is offline
}

// Error is FCM's answer to a message it did not take: the status and FCM's error code, nothing else.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("fcm: status %d", e.Status)
	}
	return fmt.Sprintf("fcm: status %d (%s)", e.Status, e.Code)
}

// Client sends messages.
type Client struct {
	acct     *ServiceAccount
	host     string
	tokenURL string
	http     *http.Client
	now      func() time.Time

	mu      sync.Mutex // held while an access token is fetched, so one caller fetches and the others wait
	access  string
	renewAt time.Time
}

// LoadServiceAccount reads a Firebase service-account key from its file. A file that its group or others may read
// is refused (where the system has such modes), as is one over 16 KiB. The error never holds the file's contents.
func LoadServiceAccount(path string) (*ServiceAccount, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("fcm: the service-account file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("fcm: the service-account file is not a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("fcm: the service-account file may be read by others (mode %04o); make it 0600", info.Mode().Perm())
	}
	if info.Size() > maxFile {
		return nil, errors.New("fcm: the service-account file is too large to be a service-account key")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("fcm: the service-account file: %w", err)
	}
	if len(data) > maxFile {
		return nil, errors.New("fcm: the service-account file is too large to be a service-account key")
	}
	return ParseServiceAccount(data)
}

// ParseServiceAccount reads a Firebase service-account key: JSON of type service_account, with Google's token_uri,
// a project id, a client email and an RSA key in PKCS #8 PEM. The error never holds the contents.
func ParseServiceAccount(data []byte) (*ServiceAccount, error) {
	var f struct {
		Type        string `json:"type"`
		ProjectID   string `json:"project_id"`
		PrivateKey  string `json:"private_key"`
		ClientEmail string `json:"client_email"`
		TokenURI    string `json:"token_uri"`
	}
	if len(data) > maxFile {
		return nil, errors.New("fcm: the service account is too large to be a service-account key")
	}
	if json.Unmarshal(data, &f) != nil {
		return nil, errors.New("fcm: the service account is not a JSON object")
	}
	switch {
	case f.Type != "service_account":
		return nil, errors.New("fcm: the service account's type is not service_account")
	case !projectLike(f.ProjectID):
		return nil, errors.New("fcm: the service account has no project id of lower-case letters, digits and hyphens")
	case f.ClientEmail == "" || len(f.ClientEmail) > 320 || !strings.Contains(f.ClientEmail, "@") || strings.ContainsAny(f.ClientEmail, " \t\r\n\"\\"):
		return nil, errors.New("fcm: the service account has no client email")
	case f.TokenURI != TokenURI:
		return nil, fmt.Errorf("fcm: the service account's token_uri is not %s", TokenURI)
	}
	block, _ := pem.Decode([]byte(f.PrivateKey))
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, errors.New("fcm: the service account's key is not a PEM PRIVATE KEY block")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("fcm: the service account's key is not a PKCS #8 private key")
	}
	key, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("fcm: the service account's key is not an RSA key")
	}
	if key.N.BitLen() < 2048 {
		return nil, errors.New("fcm: the service account's RSA key is shorter than 2048 bits")
	}
	return &ServiceAccount{ProjectID: f.ProjectID, ClientEmail: f.ClientEmail, TokenURI: f.TokenURI, Key: key}, nil
}

func projectLike(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// New checks the settings and makes a client.
func New(cfg Config) (*Client, error) {
	if cfg.Account == nil || cfg.Account.Key == nil {
		return nil, errors.New("fcm: no service account")
	}
	c := &Client{acct: cfg.Account, host: strings.TrimSuffix(cfg.Host, "/"), tokenURL: cfg.TokenURL, http: cfg.HTTPClient, now: cfg.Now}
	if c.host == "" {
		c.host = Host
	}
	if c.tokenURL == "" {
		c.tokenURL = cfg.Account.TokenURI
	}
	for _, u := range []string{c.host, c.tokenURL} {
		p, err := url.Parse(u)
		if err != nil || p.Scheme != "https" && p.Scheme != "http" || p.Host == "" {
			return nil, errors.New("fcm: a host is not an http(s) URL")
		}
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

// ProjectID is the Firebase project the client sends for.
func (c *Client) ProjectID() string { return c.acct.ProjectID }

// ValidToken reports whether s has the form of an FCM registration token: 1 to 512 characters of letters, digits,
// '_', ':' and '-'. The token is opaque otherwise, and kept as sent.
func ValidToken(s string) bool {
	if s == "" || len(s) > maxToken {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == ':' || r == '-') {
			return false
		}
	}
	return true
}

// accessToken is the OAuth 2 access token, fetched when there is none or it is due for renewal.
func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.access != "" && now.Before(c.renewAt) {
		return c.access, nil
	}
	token, life, err := c.fetchToken(ctx, now)
	if err != nil {
		return "", err
	}
	if life > 2*renewBefore {
		life -= renewBefore
	} else {
		life /= 2
	}
	c.access, c.renewAt = token, now.Add(life)
	return token, nil
}

// dropToken forgets the access token FCM refused, unless another caller has renewed it since.
func (c *Client) dropToken(used string) {
	c.mu.Lock()
	if c.access == used {
		c.access = ""
	}
	c.mu.Unlock()
}

// assertion is the RS256 JWT the token endpoint takes for an access token.
func (c *Client) assertion(now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{
		"iss":   c.acct.ClientEmail,
		"scope": Scope,
		"aud":   c.acct.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(assertionLife).Unix(),
	})
	if err != nil {
		return "", err
	}
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.acct.Key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("fcm: signing the assertion failed")
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// fetchToken exchanges a new assertion for an access token and its life.
func (c *Client) fetchToken(ctx context.Context, now time.Time) (string, time.Duration, error) {
	jwt, err := c.assertion(now)
	if err != nil {
		return "", 0, err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {jwt}}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, errors.New("fcm: the token request could not be made")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, requestFailed("the token request", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode != http.StatusOK {
		var answer struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &answer)
		if code := printable(answer.Error); code != "" {
			return "", 0, fmt.Errorf("fcm: the token endpoint answered status %d (%s)", resp.StatusCode, code)
		}
		return "", 0, fmt.Errorf("fcm: the token endpoint answered status %d", resp.StatusCode)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.AccessToken == "" || strings.ContainsAny(answer.AccessToken, " \t\r\n") ||
		answer.TokenType != "" && !strings.EqualFold(answer.TokenType, "Bearer") {
		return "", 0, errors.New("fcm: the token endpoint's answer holds no bearer access token")
	}
	life := time.Duration(answer.ExpiresIn) * time.Second
	if answer.ExpiresIn <= 0 || life > assertionLife {
		life = assertionLife
	}
	return answer.AccessToken, life, nil
}

// requestFailed names what failed, never the URL or anything sent.
func requestFailed(what string, err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return fmt.Errorf("fcm: %s failed: %w", what, uerr.Err)
	}
	return fmt.Errorf("fcm: %s failed", what)
}

// The request body of messages:send.
type sendBody struct {
	Message struct {
		Token   string            `json:"token"`
		Data    map[string]string `json:"data"`
		Android struct {
			Priority    string `json:"priority"`
			CollapseKey string `json:"collapse_key,omitempty"`
			TTL         string `json:"ttl"`
		} `json:"android"`
	} `json:"message"`
}

// Send sends one data message.
func (c *Client) Send(ctx context.Context, m Message) error {
	if !ValidToken(m.Token) {
		return push.ErrGone
	}
	if m.Priority != PriorityHigh && m.Priority != PriorityNormal || m.TTL < 0 {
		return push.ErrRefused
	}
	var b sendBody
	b.Message.Token = m.Token
	b.Message.Data = m.Data
	if b.Message.Data == nil {
		b.Message.Data = map[string]string{}
	}
	b.Message.Android.Priority = m.Priority
	b.Message.Android.CollapseKey = m.CollapseKey
	b.Message.Android.TTL = strconv.FormatInt(int64(m.TTL/time.Second), 10) + "s"
	data, err := json.Marshal(b.Message.Data)
	if err != nil || len(data) > maxData {
		return push.ErrRefused
	}
	payload, err := json.Marshal(b)
	if err != nil {
		return push.ErrRefused
	}
	access, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+"/v1/projects/"+c.acct.ProjectID+"/messages:send", bytes.NewReader(payload))
	if err != nil {
		return push.ErrRefused
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return requestFailed("the request", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	code, tokenField := answerOf(body)
	fcmErr := &Error{Status: resp.StatusCode, Code: code}
	switch {
	case resp.StatusCode == http.StatusNotFound && code == "UNREGISTERED",
		resp.StatusCode == http.StatusBadRequest && code == "INVALID_ARGUMENT" && tokenField:
		return fmt.Errorf("%w: %w", push.ErrGone, fcmErr)
	case resp.StatusCode == http.StatusTooManyRequests:
		return &push.RetryLater{After: retryAfter(resp.Header.Get("Retry-After"))}
	case resp.StatusCode == http.StatusUnauthorized:
		c.dropToken(access)
		return fcmErr // temporary: the next try has a new access token
	case resp.StatusCode >= 500:
		return fcmErr
	default:
		return fmt.Errorf("%w: %w", push.ErrRefused, fcmErr)
	}
}

// answerOf reads FCM's error answer: its error code (the FcmError's errorCode, else the status) and whether a field
// violation names message.token. Nothing else of the answer is kept.
func answerOf(body []byte) (string, bool) {
	var answer struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Type            string `json:"@type"`
				ErrorCode       string `json:"errorCode"`
				FieldViolations []struct {
					Field string `json:"field"`
				} `json:"fieldViolations"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return "", false
	}
	code, tokenField := "", false
	for _, d := range answer.Error.Details {
		if d.ErrorCode != "" && code == "" {
			code = d.ErrorCode
		}
		for _, v := range d.FieldViolations {
			if v.Field == "message.token" {
				tokenField = true
			}
		}
	}
	if code == "" {
		code = answer.Error.Status
	}
	return printable(code), tokenField
}

func retryAfter(v string) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 && s <= 3600 {
		return time.Duration(s) * time.Second
	}
	return time.Minute
}

// printable keeps an error code short and plain, for a log.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 64 {
			break
		}
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
