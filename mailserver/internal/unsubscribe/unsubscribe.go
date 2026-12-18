// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package unsubscribe makes the one-click unsubscribe request of RFC 8058 (work item #1305, slice S2 of the manage
// subscriptions plan): a POST of the fixed body "List-Unsubscribe=One-Click" to the https URI a sender put into its
// List-Unsubscribe field. The URI is the sender's choice, so the request is guarded as the push sender's is
// (package netguard):
//
//   - https only, on the default port, no user part; the name must be a public host name or a public address.
//   - Every address the name resolves to is checked when the connection is made (the dialer's Control, after the
//     DNS answer), so the address connected to is the one checked: a name that resolves to a private address is
//     refused as a literal one is. No proxy from the environment.
//   - Redirects are never followed: a 3xx answer is a refusal, so a redirect into a private range goes nowhere.
//   - One time limit for the whole request (Timeout), and at most MaxAnswer bytes of the answer are read; a longer
//     answer is a refusal (TooLarge), so a slow or a huge reply cannot hold the server.
//   - No cookie, no credentials, no Referer; the body is always the fixed one-click text, never anything of the mail.
//
// A 2xx answer is done. Every other outcome is a *Refusal with a Reason a client can show.
package unsubscribe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/netguard"
)

const (
	// Body is the one-click POST body (RFC 8058, 3.1), the only thing sent.
	Body = "List-Unsubscribe=One-Click"
	// Timeout is the time limit of one request, connection and answer included.
	Timeout = 10 * time.Second
	// MaxAnswer is how much of the answer is read.
	MaxAnswer = 64 << 10
	// MaxURL is the longest URI taken.
	MaxURL = 2048
)

// The reasons of a Refusal.
const (
	NotHTTPS = "notHttps"       // not an https URI, a port other than 443, or a user part
	Private  = "privateAddress" // the host is, or resolves to, an address that is not public
	Redirect = "redirect"       // the sender answered with a redirect, which is not followed
	TimedOut = "timeout"        // no whole answer within Timeout
	TooLarge = "tooLarge"       // an answer longer than MaxAnswer
	Status   = "status"         // an answer that is not 2xx
	Network  = "network"        // the connection failed otherwise
)

// Refusal is a request not made, or one whose answer is not a success.
type Refusal struct {
	Reason string
	Code   int // the HTTP status, when there was an answer
	Detail string
}

func (r *Refusal) Error() string {
	s := "unsubscribe: " + r.Reason
	if r.Code != 0 {
		s += " (HTTP " + strconv.Itoa(r.Code) + ")"
	}
	if r.Detail != "" {
		s += ": " + r.Detail
	}
	return s
}

// Config is the client's settings; the zero value is the production one.
type Config struct {
	// Allow replaces the public address check, and AnyPort lifts the default-port rule. Only tests set them, to
	// reach a fake sender on loopback.
	Allow   func(netip.Addr) bool
	AnyPort bool
	// RootCAs replaces the system's roots; only tests set it.
	RootCAs *x509.CertPool
	// Timeout and MaxAnswer replace the defaults when set (tests).
	Timeout   time.Duration
	MaxAnswer int64
}

// Client makes one-click requests.
type Client struct {
	client    *http.Client
	timeout   time.Duration
	maxAnswer int64
	anyPort   bool
	allow     func(netip.Addr) bool
}

// New returns a client.
func New(cfg Config) *Client {
	c := &Client{timeout: cfg.Timeout, maxAnswer: cfg.MaxAnswer, anyPort: cfg.AnyPort, allow: cfg.Allow}
	if c.timeout <= 0 {
		c.timeout = Timeout
	}
	if c.maxAnswer <= 0 {
		c.maxAnswer = MaxAnswer
	}
	if c.allow == nil {
		c.allow = netguard.Public
	}
	dialer := &net.Dialer{Timeout: c.timeout, Control: netguard.Refuse(c.allow)}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.RootCAs},
		TLSHandshakeTimeout:   c.timeout,
		ResponseHeaderTimeout: c.timeout,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		ForceAttemptHTTP2:     true,
		Proxy:                 nil, // never a proxy from the environment: the address check is ours
	}
	c.client = &http.Client{
		Transport:     tr,
		Timeout:       c.timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c
}

// Check answers nil for a URI the client would post to, before any request: https, the default port, no user part,
// a host that is a public address or a name with a dot that is not localhost.
func (c *Client) Check(raw string) error {
	if len(raw) > MaxURL {
		return &Refusal{Reason: NotHTTPS, Detail: "the URI is too long"}
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return &Refusal{Reason: NotHTTPS, Detail: "not an https URI"}
	}
	if p := u.Port(); p != "" && p != "443" && !c.anyPort {
		return &Refusal{Reason: NotHTTPS, Detail: "not the default https port"}
	}
	host := strings.ToLower(u.Hostname())
	if a, err := netip.ParseAddr(host); err == nil {
		if !c.allow(a) {
			return &Refusal{Reason: Private, Detail: a.String() + " is not a public address"}
		}
		return nil
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || !strings.Contains(host, ".") {
		return &Refusal{Reason: Private, Detail: "not a public host name"}
	}
	return nil
}

// Post makes the one-click request: nil when the sender answered 2xx.
func (c *Client) Post(ctx context.Context, raw string) error {
	if err := c.Check(raw); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, strings.NewReader(Body))
	if err != nil {
		return &Refusal{Reason: NotHTTPS, Detail: "not a URI a request can be made to"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "mailkern-unsubscribe")
	resp, err := c.client.Do(req)
	if err != nil {
		return failure(ctx, err)
	}
	defer resp.Body.Close()
	if resp.ContentLength > c.maxAnswer {
		return &Refusal{Reason: TooLarge, Code: resp.StatusCode, Detail: "the answer is over " + strconv.FormatInt(c.maxAnswer, 10) + " bytes"}
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, c.maxAnswer+1))
	switch {
	case n > c.maxAnswer:
		return &Refusal{Reason: TooLarge, Code: resp.StatusCode, Detail: "the answer is over " + strconv.FormatInt(c.maxAnswer, 10) + " bytes"}
	case err != nil:
		return failure(ctx, err)
	}
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case code >= 300 && code < 400:
		return &Refusal{Reason: Redirect, Code: code, Detail: "a redirect is not followed"}
	default:
		return &Refusal{Reason: Status, Code: code}
	}
}

// failure is the Refusal of a request that got no whole answer.
func failure(ctx context.Context, err error) error {
	var private *netguard.PrivateError
	var ne net.Error
	switch {
	case errors.As(err, &private):
		return &Refusal{Reason: Private, Detail: private.Addr.String() + " is not a public address"}
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		return &Refusal{Reason: TimedOut, Detail: "no answer in time"}
	default:
		return &Refusal{Reason: Network, Detail: "the sender's server cannot be reached"}
	}
}
