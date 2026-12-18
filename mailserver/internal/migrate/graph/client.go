// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Graph's limits for one app and one mailbox (Outlook service limits): 4 requests at once, and a 429 with
// Retry-After when the 10,000 requests in 10 minutes are spent.
const (
	// MaxConcurrent is the most requests under way at once for one mailbox.
	MaxConcurrent = 4
	// MaxTries is how often a request is sent while Graph throttles it or cannot answer, before the run stops and is
	// tried again later.
	MaxTries = 8
	// maxRetryAfter caps a Retry-After; maxBackoff the backoff when Graph names none.
	maxRetryAfter = 10 * time.Minute
	maxBackoff    = 2 * time.Minute
	// maxListing bounds a listing page or a folder's answer.
	maxListing = 8 << 20
)

// statusError is an answer of Graph that is not a success, by its status only: Graph's error text may quote what
// was asked for.
type statusError struct {
	what   string
	status int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("graph: %s answered status %d", e.what, e.status)
}

// Permanent is true for a message Graph does not have (any more): deleted or moved out of reach during the run.
func (e *statusError) Permanent() bool {
	return e.status == http.StatusNotFound || e.status == http.StatusGone
}

// Refused is true for a failure of Graph's own (migrate.Refused).
func (e *statusError) Refused() bool { return e.status >= 500 }

// triedError is a request Graph answered with the same kind of trouble MaxTries times: ErrUnavailable, and the last
// answer's status.
type triedError struct {
	what   string
	status int
}

func (e *triedError) Error() string {
	return fmt.Sprintf("%v: %s: status %d", ErrUnavailable, e.what, e.status)
}

func (e *triedError) Unwrap() error { return ErrUnavailable }

// Refused is true for a failure of Graph's own, false for throttling (429): migrate.Refused.
func (e *triedError) Refused() bool { return e.status >= 500 }

func statusOf(err error) int {
	var s *statusError
	if errors.As(err, &s) {
		return s.status
	}
	return 0
}

// client sends Graph requests for one mailbox: within MaxConcurrent, waiting out throttling, with a fresh access
// token. Only addresses under the configured Graph address are ever sent the token.
type client struct {
	cfg    Config
	tokens *Tokens
	slots  chan struct{}

	mu       sync.Mutex
	notUntil time.Time // a 429's Retry-After holds every request of the mailbox until then
}

func newClient(cfg Config, tokens *Tokens) *client {
	return &client{cfg: cfg, tokens: tokens, slots: make(chan struct{}, MaxConcurrent)}
}

// slotBody gives the request's slot back when its body is closed.
type slotBody struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

func (b *slotBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}

// maxRedirects is how many 308s one archive read follows.
const maxRedirects = 4

// redirectError is a 308 to an address that is not Graph's beta address, or one too many: not followed, and the
// token never sent there.
type redirectError struct{ what string }

func (e *redirectError) Error() string {
	return fmt.Sprintf("graph: %s was redirected to an address outside Graph, or too often; it was not followed", e.what)
}

// get sends a GET to u (an absolute Graph address) and answers the response of a success, its body holding one of
// the slots until it is closed. what names the request in an error.
func (c *client) get(ctx context.Context, u, what string, prefer ...string) (*http.Response, error) {
	return c.do(ctx, u, what, false, prefer)
}

// getArchive is get for a read of the Online Archive: u is under Graph's beta address, and a 308 Permanent Redirect is
// followed to its full Location when that is under the beta address too (Microsoft's page: the archive's content
// can be in an auxiliary archive, which the redirect names); else it is a redirectError and nothing is sent there.
func (c *client) getArchive(ctx context.Context, u, what string, prefer ...string) (*http.Response, error) {
	return c.do(ctx, u, what, true, prefer)
}

func (c *client) do(ctx context.Context, u, what string, archive bool, prefer []string) (*http.Response, error) {
	base := c.cfg.Graph
	if archive {
		base = c.cfg.GraphBeta
	}
	if !under(u, base) {
		return nil, fmt.Errorf("graph: %s: an address outside Graph", what)
	}
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-c.slots }
	resp, err := c.send(ctx, u, what, base, archive, prefer)
	if err != nil {
		release()
		return nil, err
	}
	resp.Body = &slotBody{ReadCloser: resp.Body, release: release}
	return resp, nil
}

// under is true for an absolute address below base, on base's own scheme and host, without a user.
func under(u, base string) bool {
	if !strings.HasPrefix(u, base+"/") {
		return false
	}
	p, err := url.Parse(u)
	b, berr := url.Parse(base)
	return err == nil && berr == nil && p.User == nil && strings.EqualFold(p.Scheme, b.Scheme) && strings.EqualFold(p.Host, b.Host)
}

func (c *client) send(ctx context.Context, u, what, base string, follow bool, prefer []string) (*http.Response, error) {
	stale := ""
	refreshed := false
	hops := 0
	var last error
	for try := 0; try < MaxTries; try++ {
		if err := c.wait(ctx); err != nil {
			return nil, err
		}
		token, err := c.tokens.Access(ctx, stale)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, fmt.Errorf("graph: %s: a bad address", what)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Prefer", strings.Join(append([]string{`IdType="ImmutableId"`}, prefer...), ", "))
		resp, err := c.cfg.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			last = fmt.Errorf("%w: %s: Graph cannot be reached", ErrUnavailable, what)
			if err := c.cfg.Sleep(ctx, backoff(try)); err != nil {
				return nil, err
			}
			continue
		}
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return resp, nil
		case resp.StatusCode == http.StatusPermanentRedirect && follow:
			loc := resp.Header.Get("Location")
			drain(resp)
			// the full address as Microsoft gives it, never one made here; only below Graph's beta address
			if hops++; hops > maxRedirects || !under(loc, base) {
				return nil, &redirectError{what: what}
			}
			u = loc
			try-- // a redirect is not a try
			continue
		case resp.StatusCode == http.StatusUnauthorized && !refreshed:
			drain(resp)
			stale, refreshed = token, true
			try-- // a refresh is not a try
			continue
		case resp.StatusCode == http.StatusUnauthorized:
			drain(resp) // a fresh token refused too: the run stops and is tried again; a revoked sign-in shows at the refresh
			return nil, fmt.Errorf("%w: %s: a fresh access token was refused", ErrUnavailable, what)
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable ||
			resp.StatusCode == http.StatusGatewayTimeout || resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusInternalServerError:
			d, named := retryAfter(resp.Header.Get("Retry-After"), c.cfg.Now())
			if !named {
				d = backoff(try)
			}
			if resp.StatusCode == http.StatusTooManyRequests || named {
				c.hold(d)
			} else if err := c.cfg.Sleep(ctx, d); err != nil {
				drain(resp)
				return nil, err
			}
			drain(resp)
			last = &triedError{what: what, status: resp.StatusCode}
			continue
		default:
			drain(resp)
			return nil, &statusError{what: what, status: resp.StatusCode}
		}
	}
	return nil, last
}

// hold makes every request of the mailbox wait d from now.
func (c *client) hold(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if until := c.cfg.Now().Add(d); until.After(c.notUntil) {
		c.notUntil = until
	}
}

// wait waits out a hold.
func (c *client) wait(ctx context.Context) error {
	c.mu.Lock()
	d := c.notUntil.Sub(c.cfg.Now())
	c.mu.Unlock()
	if d <= 0 {
		return ctx.Err()
	}
	return c.cfg.Sleep(ctx, d)
}

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

// backoff is the wait before try+1 when Graph names none: 1 s, 2 s, 4 s ... up to maxBackoff.
func backoff(try int) time.Duration {
	return min(time.Second<<min(try, 10), maxBackoff)
}

// retryAfter reads a Retry-After (RFC 9110 10.2.3: seconds, or an HTTP date), capped at maxRetryAfter and at least a
// second. named is false when there is none that can be read.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	var d time.Duration
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return 0, false
		}
		d = time.Duration(min(n, int(maxRetryAfter/time.Second))) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	} else {
		return 0, false
	}
	return min(max(d, time.Second), maxRetryAfter), true
}
