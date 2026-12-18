// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// logo.dev (docs read 2026-12-17 and 2026-12-18: api-reference/logos/get-a-logo, account/get-your-account,
// platform/self-hosting, platform/rate-limits):
//
//   - API (source "api", the secret key as Authorization: Bearer): GET /v2/account (not billed) answers
//     data.credits.remaining, monthly_allowance and renews_at; GET /v2/brands/logo?domain= answers data.url (a
//     temporary download on img.logo.dev/assets/), data.etag and data.status, with Credits-Charged. 202 is still
//     indexing (Retry-After), 404 no brand or no logo, 402 no credits, 429 the rate limit (RateLimit-Remaining,
//     RateLimit-Reset), 401 and 403 a key refused. The download takes format and size and is not billed.
//   - CDN (source "cdn_test", the owner's test mode of 2026-12-18; the publishable key in the token parameter):
//     GET https://img.logo.dev/<domain>?format=jpg&fallback=monogram&redirect=follow&token=<key>, a JPEG.
//
// The key is never in a log line or an error: an error of the HTTP client names the URL, and the CDN's URL holds
// the key, so no error of a call is passed on as it is.

// The fixed places and limits.
const (
	APIBase = "https://api.logo.dev"
	CDNHost = "img.logo.dev"
	// CDNFallback is what the CDN answers for a domain it has no logo for: "monogram", a generated image, the
	// owner's order; "404" would tell missing from found.
	CDNFallback = "monogram"
	// MaxDownload is the largest image taken, from the API's download or the CDN.
	MaxDownload = 256 << 10
	// MaxPixels is the largest side of an image taken.
	MaxPixels = 1024
	// DownloadSize is the size the API's download is asked in, as a PNG.
	DownloadSize = 128
	// Timeout bounds each call, the connection and the answer included.
	Timeout = 10 * time.Second
	// maxJSON is the most of a JSON answer read.
	maxJSON = 64 << 10
)

// Client calls logo.dev.
type Client struct {
	// apiBase is APIBase, and cdnHost the host of the CDN and of the API's downloads (CDNHost); tests point both at a
	// fake on the loopback (NewTestClient).
	apiBase string
	cdnHost string
	http    *http.Client
}

// NewClient is the client of logo.dev's own hosts.
func NewClient() *Client { return newClient(APIBase, CDNHost, nil) }

// NewTestClient is a client of a fake logo.dev: api is its API's base (https://127.0.0.1:port), cdnHost the
// host:port its CDN and downloads answer on, roots the certificate it uses. Tests only.
func NewTestClient(api, cdnHost string, roots *x509.CertPool) *Client {
	return newClient(api, cdnHost, roots)
}

func newClient(api, cdnHost string, roots *x509.CertPool) *Client {
	dialer := &net.Dialer{Timeout: Timeout}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		TLSHandshakeTimeout:   Timeout,
		ResponseHeaderTimeout: Timeout,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
		Proxy:                 nil, // never a proxy from the environment
	}
	return &Client{apiBase: api, cdnHost: cdnHost, http: &http.Client{
		Transport:     tr,
		Timeout:       Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // no redirect followed
	}}
}

// Outcome is what one call came to.
type Outcome int

// The outcomes.
const (
	Found    Outcome = iota // an icon (PNG, or the etag unchanged)
	NoLogo                  // logo.dev knows the domain without a logo, or no brand: remembered, asked again later
	Pending                 // logo.dev is still indexing it (202): asked again, not remembered as not found
	Unusable                // an answer or a download that is not taken (a host, a size, a type): not stored
	Refused                 // 401 or 403: the key is refused
	Credits                 // 402: the credits are used up
	Rate                    // 429: too many requests
	Failed                  // 5xx, a network failure or an answer that does not read: back off
)

// Result is one call's outcome.
type Result struct {
	Outcome Outcome
	// PNG is the icon (Found with a new image); Unchanged is Found with the etag the caller had.
	PNG       []byte
	Unchanged bool
	ETag      string
	// Charged is what the call spent: API credits (Credits-Charged, else 2 for a 200), or 1 for every CDN request.
	Charged int
	// Wait is the wait logo.dev asks for (Pending, Rate); Exhausted is Rate with RateLimit-Remaining 0.
	Wait      time.Duration
	Exhausted bool
	// Credits is Credits-Remaining, -1 when not given.
	Credits int
}

// Account is what GET /v2/account answers.
type Account struct {
	Remaining, Allowance *int
	RenewsAt             time.Time // zero when not given
}

// AccountCheck asks GET /v2/account with the secret key. The Outcome is Found for an answer.
func (c *Client) AccountCheck(ctx context.Context, key Key) (Account, Result) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+"/v2/account", nil)
	if err != nil {
		return Account{}, Result{Outcome: Failed, Credits: -1}
	}
	req.Header.Set("Authorization", "Bearer "+key.value)
	req.Header.Set("Accept", "application/json")
	status, h, body, res := c.send(req, maxJSON)
	if res.Outcome != Found {
		return Account{}, res
	}
	if res = classify(status, h); res.Outcome != Found {
		return Account{}, res
	}
	var w struct {
		Data struct {
			Credits struct {
				Remaining        *int    `json:"remaining"`
				MonthlyAllowance *int    `json:"monthly_allowance"`
				RenewsAt         *string `json:"renews_at"`
			} `json:"credits"`
		} `json:"data"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &w) != nil {
		return Account{}, Result{Outcome: Failed, Credits: -1}
	}
	a := Account{Remaining: w.Data.Credits.Remaining, Allowance: w.Data.Credits.MonthlyAllowance}
	if w.Data.Credits.RenewsAt != nil {
		if t, err := time.Parse(time.RFC3339, *w.Data.Credits.RenewsAt); err == nil {
			a.RenewsAt = t.UTC()
		}
	}
	return a, Result{Outcome: Found, Credits: -1}
}

// Logo asks GET /v2/brands/logo for a domain (Plain already) with the secret key and downloads the icon as a PNG
// unless its etag is etag.
func (c *Client) Logo(ctx context.Context, key Key, domain, etag string) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+"/v2/brands/logo?domain="+url.QueryEscape(domain), nil)
	if err != nil {
		return Result{Outcome: Failed, Credits: -1}
	}
	req.Header.Set("Authorization", "Bearer "+key.value)
	req.Header.Set("Accept", "application/json")
	status, h, body, res := c.send(req, maxJSON)
	if res.Outcome != Found {
		return res
	}
	res = classify(status, h)
	res.Credits = headerInt(h, "Credits-Remaining", -1)
	charged := headerInt(h, "Credits-Charged", -1)
	switch status {
	case http.StatusOK:
		res.Charged = 2
	case http.StatusAccepted:
		res.Outcome = Pending
		res.Wait = time.Duration(headerInt(h, "Retry-After", 30)) * time.Second
	case http.StatusNotFound:
		res.Outcome = NoLogo
	default:
		if res.Outcome == Found {
			res.Outcome = Unusable // a 400 or another answer outside the contract
		}
	}
	if charged >= 0 {
		res.Charged = charged
	}
	if status != http.StatusOK || res.Outcome != Found {
		return res
	}
	var w struct {
		Data struct {
			Status string `json:"status"`
			URL    string `json:"url"`
			ETag   string `json:"etag"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &w) != nil {
		res.Outcome = Unusable
		return res
	}
	if w.Data.URL == "" {
		res.Outcome = NoLogo // a brand without a logo, billed
		return res
	}
	res.ETag = w.Data.ETag
	if etag != "" && w.Data.ETag == etag {
		res.Unchanged = true
		return res
	}
	img, ok := c.download(ctx, w.Data.URL)
	if !ok {
		res.Outcome = Unusable
		return res
	}
	res.PNG = img
	return res
}

// download fetches the API's download URL: only https on the CDN's host and under /assets/, asked as a PNG of
// DownloadSize, at most MaxDownload bytes, taken only when it decodes as a PNG.
func (c *Client) download(ctx context.Context, raw string) ([]byte, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != c.cdnHost || u.User != nil || u.Opaque != "" || !strings.HasPrefix(u.EscapedPath(), "/assets/") {
		return nil, false
	}
	q := u.Query()
	q.Set("format", "png")
	q.Set("size", strconv.Itoa(DownloadSize))
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, false
	}
	status, h, body, res := c.send(req, MaxDownload)
	if res.Outcome != Found || status != http.StatusOK {
		return nil, false
	}
	if ct, _, _ := mime.ParseMediaType(h.Get("Content-Type")); ct != "" && ct != "image/png" {
		return nil, false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(body))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxPixels || cfg.Height > MaxPixels {
		return nil, false
	}
	if _, err := png.Decode(bytes.NewReader(body)); err != nil {
		return nil, false
	}
	return body, true
}

// CDNURL is the CDN's URL of a domain (Plain already) with the publishable key, exactly as the owner gave it.
func (c *Client) CDNURL(domain string, key Key) string {
	return "https://" + c.cdnHost + "/" + domain + "?format=jpg&fallback=" + CDNFallback + "&redirect=follow&token=" + url.QueryEscape(key.value)
}

// CDN fetches a domain's image from the CDN with the publishable key: a JPEG of at most MaxDownload bytes, which is
// stored as a PNG. Every request counts one.
func (c *Client) CDN(ctx context.Context, key Key, domain string) Result {
	if _, ok := Plain(domain); !ok {
		return Result{Outcome: Unusable, Credits: -1}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.CDNURL(domain, key), nil)
	if err != nil {
		return Result{Outcome: Failed, Credits: -1}
	}
	req.Header.Set("Accept", "image/jpeg")
	status, h, body, res := c.send(req, MaxDownload)
	res.Charged = 1
	if res.Outcome != Found {
		return res
	}
	res = classify(status, h)
	res.Charged, res.Credits = 1, -1
	if status == http.StatusNotFound {
		res.Outcome = NoLogo // only with fallback=404
	}
	if res.Outcome != Found {
		return res
	}
	if status != http.StatusOK {
		res.Outcome = Unusable
		return res
	}
	if ct, _, _ := mime.ParseMediaType(h.Get("Content-Type")); ct != "image/jpeg" {
		res.Outcome = Unusable
		return res
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxPixels || cfg.Height > MaxPixels {
		res.Outcome = Unusable
		return res
	}
	img, err := jpeg.Decode(bytes.NewReader(body))
	if err != nil {
		res.Outcome = Unusable
		return res
	}
	out, err := encodePNG(img)
	if err != nil {
		res.Outcome = Unusable
		return res
	}
	res.PNG = out
	return res
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, img); err != nil {
		return nil, err
	}
	if buf.Len() > 1<<20 {
		return nil, errors.New("domainicons: the icon is too large as a PNG")
	}
	return buf.Bytes(), nil
}

// send makes the call and reads at most limit bytes of the answer; more is Unusable. A call that gets no answer is
// Failed, without the client's error, which would name the URL.
func (c *Client) send(req *http.Request, limit int64) (int, http.Header, []byte, Result) {
	req.Header.Set("User-Agent", "Mailkern-domain-icons/1")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, Result{Outcome: Failed, Credits: -1}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, nil, Result{Outcome: Failed, Credits: -1}
	}
	if int64(len(body)) > limit {
		return resp.StatusCode, resp.Header, nil, Result{Outcome: Unusable, Credits: -1}
	}
	return resp.StatusCode, resp.Header, body, Result{Outcome: Found, Credits: -1}
}

// classify reads the status codes every call shares; the rest is Found for the caller to read.
func classify(status int, h http.Header) Result {
	res := Result{Outcome: Found, Credits: -1}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		res.Outcome = Refused
	case status == http.StatusPaymentRequired:
		res.Outcome = Credits
	case status == http.StatusTooManyRequests:
		res.Outcome = Rate
		res.Exhausted = h.Get("RateLimit-Remaining") == "0"
		secs := headerInt(h, "RateLimit-Reset", -1)
		if secs < 0 {
			secs = headerInt(h, "Retry-After", 0)
		}
		res.Wait = time.Duration(secs) * time.Second
	case status >= 500 || status < 200 || status >= 300 && status < 400:
		res.Outcome = Failed
	}
	return res
}

func headerInt(h http.Header, name string, def int) int {
	v := strings.TrimSpace(h.Get(name))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 1<<30 {
		return def
	}
	return n
}

// Key is a tenant's logo.dev key, kept in memory for one run. It is never printed.
type Key struct{ value string }

// NewKey wraps a key the control plane gave.
func NewKey(v string) Key { return Key{value: v} }

// Empty reports whether there is no key.
func (k Key) Empty() bool { return k.value == "" }

// String keeps the key out of formatted text.
func (Key) String() string { return "[key]" }

// GoString does the same for %#v.
func (Key) GoString() string { return "[key]" }

// Format keeps it out of every verb.
func (Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[key]") }

// LogValue keeps it out of the log.
func (Key) LogValue() slog.Value { return slog.StringValue("[key]") }

// MarshalJSON keeps it out of any JSON.
func (Key) MarshalJSON() ([]byte, error) { return []byte(`"[key]"`), nil }
