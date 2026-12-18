// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// The targets over HTTPS (WebDAV for the Storage Box, S3-compatible storage) share their client and the way a
// failure is put into words: an operator reading "the login was refused" knows what to change, one reading
// "unexpected status 401" has to look it up.

const (
	// dialTimeout bounds a connection and its TLS handshake; responseTimeout bounds the wait for an answer once a
	// request is sent (an upload's body included in the request, so its length does not count).
	dialTimeout     = 30 * time.Second
	responseTimeout = 5 * time.Minute
	// transferIdleTimeout ends a connection on which nothing moved, either way, for this long: a peer that stalls
	// a body (an upload it stops reading, a download it stops sending) would otherwise hold a run for ever, since
	// a run has no overall deadline (a large tenant takes as long as it takes). It is not shorter than
	// responseTimeout, so a store that thinks long before it answers is still waited for.
	transferIdleTimeout = responseTimeout
	// maxReply bounds what is read of a listing or an error's body.
	maxReply  = 32 << 20
	maxErrMsg = 4 << 10
	userAgent = "mailkern-backup"
)

// NewHTTPClient is the client of the remote targets: TLS 1.2 or later against the system's roots (or roots, for
// tests), no proxy from the environment, no redirect followed (a credential is never sent on to another host; a
// redirect is reported as such), no transparent decompression (a .tar.gz the server labels Content-Encoding: gzip
// comes back as the bytes that were stored, so its checksum holds), and no overall timeout, since an upload of a
// large tenant takes as long as it takes: a request ends with its context, or when nothing moved on its
// connection for transferIdleTimeout.
func NewHTTPClient(roots *x509.CertPool) *http.Client {
	return newHTTPClient(roots, transferIdleTimeout)
}

func newHTTPClient(roots *x509.CertPool, idle time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return newIdleConn(c, idle), nil
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext:           dial,
			DisableCompression:    true,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
			TLSHandshakeTimeout:   dialTimeout,
			ResponseHeaderTimeout: responseTimeout,
			MaxIdleConns:          8,
			IdleConnTimeout:       90 * time.Second,
			ForceAttemptHTTP2:     true,
			Proxy:                 nil,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// remoteURL checks a target's address: https, a host, no user or password in it (they are separate fields, kept
// out of every log line), no query or fragment.
func remoteURL(kind, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		// never echo it: a password typed into the address would show
		return nil, fmt.Errorf("backup: the %s address does not parse as a URL", kind)
	case u.Host == "" || u.Opaque != "":
		return nil, fmt.Errorf("backup: the %s address %q is not a URL", kind, redactURL(raw))
	case u.Scheme != "https":
		return nil, fmt.Errorf("backup: the %s address must start with https://", kind)
	case u.User != nil:
		return nil, fmt.Errorf("backup: the %s address must not hold a user or password; they are fields of their own", kind)
	case u.RawQuery != "" || u.Fragment != "" || u.ForceQuery:
		return nil, fmt.Errorf("backup: the %s address must not have a query or a fragment", kind)
	}
	return u, nil
}

// StatusError is an answer of the target that is not the one wanted, put into words.
type StatusError struct {
	Target string
	Op     string
	Code   int
	S3Code string // the error code an S3 store gave in its body
	Why    string
}

func (e *StatusError) Error() string {
	s := fmt.Sprintf("backup: %s on %s: HTTP %d", e.Op, e.Target, e.Code)
	if e.S3Code != "" {
		s += " " + e.S3Code
	}
	return s + ": " + e.Why
}

// statusWhy says in words what an HTTP status means for a backup target.
func statusWhy(code int, resp *http.Response) string {
	switch {
	case code == http.StatusUnauthorized:
		return "the login was refused; check the user and the password"
	case code == http.StatusForbidden:
		return "access is refused; check that the account may write there (and, on a Storage Box, that WebDAV is switched on)"
	case code == http.StatusNotFound:
		return "the path does not exist on the target"
	case code == http.StatusConflict:
		return "a directory on the way does not exist; make the target's base directory first"
	case code == http.StatusRequestEntityTooLarge:
		return "the target refused the file as too large"
	case code == http.StatusInsufficientStorage:
		return "the target is full"
	case code == http.StatusMethodNotAllowed:
		return "the server does not allow this here; check that the address is a WebDAV directory"
	case code >= 300 && code < 400:
		loc := ""
		if resp != nil {
			loc = resp.Header.Get("Location")
		}
		if loc != "" {
			return "the server redirects to " + redactURL(loc) + "; use that address instead (redirects are not followed)"
		}
		return "the server redirects; use the address it redirects to (redirects are not followed)"
	case code == http.StatusTooManyRequests || code == http.StatusServiceUnavailable:
		return "the target is busy; the next run tries again"
	case code >= 500:
		return "the target failed on its side"
	}
	return "the target gave an answer that was not expected"
}

// redactURL is a URL without a user or password, for a message.
func redactURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(an address that does not parse)"
	}
	u.User = nil
	return u.String()
}

// describe puts a failure to reach a target into words, keeping the error underneath for errors.Is. A context
// that ended is returned as it is.
func describe(target, op string, err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && !isNetTimeout(err) {
		return err
	}
	var (
		dnsErr   *net.DNSError
		unknown  x509.UnknownAuthorityError
		hostname x509.HostnameError
		invalid  x509.CertificateInvalidError
		verify   *tls.CertificateVerificationError
		recordHd tls.RecordHeaderError
	)
	why := ""
	switch {
	case errors.As(err, &dnsErr):
		why = fmt.Sprintf("the name %s does not resolve; check the address", dnsErr.Name)
	case errors.As(err, &hostname):
		why = "the server's TLS certificate is not for this name; check the address (a CNAME to a Storage Box does not work with WebDAV)"
	case errors.As(err, &unknown), errors.As(err, &verify), errors.As(err, &invalid):
		why = "the server's TLS certificate is not trusted"
	case errors.As(err, &recordHd), strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		why = "the server does not speak TLS on this port; check the address and the port"
	case errors.Is(err, syscall.ECONNREFUSED):
		why = "the connection was refused; check the address and the port, and that the service is switched on"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		why = "the connection was closed by the other side"
	case isNetTimeout(err):
		why = "no answer in time, or the transfer stalled; check the address and that this machine may reach it"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		why = "the network cannot reach the server"
	default:
		why = "the target could not be reached"
	}
	return &reachError{msg: fmt.Sprintf("backup: %s on %s: %s", op, target, why), err: err}
}

// isNetTimeout reports whether err is, or wraps, a timeout. It looks through the whole chain, not only the first
// net.Error in it: url.Error is one itself and asks only the error directly under it, so a timeout further down
// (a stalled transfer seen as a closed connection, stalledError) would be hidden by errors.As.
func isNetTimeout(err error) bool {
	for err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return true
		}
		switch u := err.(type) {
		case interface{ Unwrap() error }:
			err = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				if isNetTimeout(e) {
					return true
				}
			}
			return false
		default:
			return false
		}
	}
	return false
}

// reachError is a target that could not be reached: the words, and the cause underneath.
type reachError struct {
	msg string
	err error
}

func (e *reachError) Error() string { return e.msg + " (" + e.err.Error() + ")" }
func (e *reachError) Unwrap() error { return e.err }

// drain reads a little of a body and closes it, so the connection can be used again.
func drain(resp *http.Response) {
	_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
	_ = resp.Body.Close()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// countingReader counts what an upload read. The HTTP transport reads it on a goroutine of its own, which may
// still run when the request has returned, so the count is atomic.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// idleConn is a connection that fails a read or a write once nothing moved on it, either way, for idle. Each read
// or write pushes the deadline on, a pending read's included, so a connection that is sending an upload is not
// timed out on the read that waits for the answer.
type idleConn struct {
	net.Conn
	idle time.Duration
	last     atomic.Int64 // when the deadline was last pushed on, in UnixNano
	timedOut atomic.Bool  // a read or a write ran into the idle time
}

func newIdleConn(c net.Conn, idle time.Duration) *idleConn {
	ic := &idleConn{Conn: c, idle: idle}
	ic.extend()
	return ic
}

// extend pushes the deadline on, at most once in a sixteenth of idle, so a busy transfer does not pay for it on
// every small read.
func (c *idleConn) extend() {
	now := time.Now()
	if last := c.last.Load(); last != 0 && now.UnixNano()-last < int64(c.idle/16) {
		return
	}
	c.last.Store(now.UnixNano())
	_ = c.Conn.SetDeadline(now.Add(c.idle))
}

func (c *idleConn) Read(p []byte) (int, error) {
	c.extend()
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.extend()
	}
	return n, c.mark(err)
}

func (c *idleConn) Write(p []byte) (int, error) {
	c.extend()
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.extend()
	}
	return n, c.mark(err)
}

// mark remembers that the idle time ran out on the connection, and reports a failure that comes of it as the stall it
// is: when one direction times out, the HTTP transport closes the connection, and the other direction, blocked at
// the same moment, fails with net.ErrClosed instead of its own timeout. Which one the transport answers is a race;
// either way the transfer stalled.
func (c *idleConn) mark(err error) error {
	switch {
	case err == nil:
		return nil
	case isNetTimeout(err):
		c.timedOut.Store(true)
		return err
	case c.timedOut.Load() && errors.Is(err, net.ErrClosed):
		return &stalledError{err: err}
	}
	return err
}

// stalledError is a connection closed after its idle time ran out: a timeout, with the cause kept for errors.Is.
type stalledError struct{ err error }

func (e *stalledError) Error() string   { return "the transfer stalled: " + e.err.Error() }
func (e *stalledError) Unwrap() error   { return e.err }
func (e *stalledError) Timeout() bool   { return true }
func (e *stalledError) Temporary() bool { return false }

// checkSegments checks a target's base path (a WebDAV path, an S3 prefix): segments of ValidName joined by "/".
func checkSegments(kind, p string) error {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	for _, s := range strings.Split(p, "/") {
		if !ValidName(s) {
			return fmt.Errorf("backup: the %s %q may hold only letters, digits, '.', '_' and '-' in each part", kind, p)
		}
	}
	return nil
}
