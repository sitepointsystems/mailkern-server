// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package clamd is the client of ClamAV's clamd (docs/VIRUS-SCANNING.md, section 4, "The clamd client"): a
// message is sent with INSTREAM, the engine and signatures are asked with VERSION, over TCP or a Unix socket, one
// connection per call. Standard library only. The limits (size, concurrency, timeout) are scan.Limit's; this
// client honours the context's deadline and cancellation, and bounds what it reads.
package clamd

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
)

// ChunkBytes is the largest INSTREAM chunk the client writes.
const ChunkBytes = 64 << 10

// MaxReplyBytes is the longest reply the client reads, its terminating NUL not counted; a longer one is an error.
const MaxReplyBytes = 1 << 10

// Client is a clamd scanner. Its zero value is not usable: make one with New.
type Client struct {
	network, address string
	dialer           net.Dialer

	mu   sync.Mutex
	last scan.Status // the last VERSION answer, whose engine and signatures go into each verdict
}

// New is a client of the clamd at addr: tcp://host:port or unix:///path. It does not connect.
func New(addr string) (*Client, error) {
	network, address, err := ParseAddr(addr)
	if err != nil {
		return nil, err
	}
	return &Client{network: network, address: address}, nil
}

// ParseAddr reads a scanner address (MK_MAIL_SCAN_ADDR): tcp://host:port, with a port from 1 to 65535, or
// unix:///absolute/path. Nothing else: no user, query or fragment.
func ParseAddr(addr string) (network, address string, err error) {
	u, err := url.Parse(addr)
	if err != nil {
		return "", "", fmt.Errorf("scanner address %q: %w", addr, err)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", "", fmt.Errorf("scanner address %q: only tcp://host:port or unix:///path", addr)
	}
	switch u.Scheme {
	case "tcp":
		host, port := u.Hostname(), u.Port()
		if host == "" || port == "" || (u.Path != "" && u.Path != "/") {
			return "", "", fmt.Errorf("scanner address %q: tcp needs host:port and nothing after it", addr)
		}
		var n int
		if _, err := fmt.Sscanf(port, "%d", &n); err != nil || n < 1 || n > 65535 || fmt.Sprint(n) != port {
			return "", "", fmt.Errorf("scanner address %q: the port must be 1 to 65535", addr)
		}
		return "tcp", net.JoinHostPort(host, port), nil
	case "unix":
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") || len(u.Path) < 2 {
			return "", "", fmt.Errorf("scanner address %q: unix needs an absolute path, unix:///path", addr)
		}
		return "unix", u.Path, nil
	default:
		return "", "", fmt.Errorf("scanner address %q: the scheme must be tcp or unix", addr)
	}
}

// Name is "clamav", for the trace and the logs.
func (c *Client) Name() string { return "clamav" }

// Scan sends the message with INSTREAM and reads clamd's answer. Every failure is an Unscanned verdict:
// unavailable when it cannot connect, timeout when the context ends first, error for anything else, too_large
// when clamd says its stream limit was exceeded.
func (c *Client) Scan(ctx context.Context, m scan.Message) scan.Verdict {
	start := time.Now()
	v := c.scan(ctx, m)
	c.mu.Lock()
	v.Engine, v.Signatures = c.last.Engine, c.last.Signatures
	c.mu.Unlock()
	v.Took = time.Since(start)
	return v
}

func (c *Client) scan(ctx context.Context, m scan.Message) scan.Verdict {
	if m.R == nil || m.Size < 0 {
		return scan.Unscannable(scan.ReasonError)
	}
	conn, v, ok := c.dial(ctx)
	if !ok {
		return v
	}
	defer conn.Close()

	// The reply is read while the message is written: clamd answers its size limit (or a find) before the stream
	// ends and then stops reading, so a writer that waited for its last write would wait for nothing. When the reply
	// comes, the writer is stopped through the write deadline.
	replies := make(chan reply, 1)
	go func() {
		r := readReply(conn)
		_ = conn.SetWriteDeadline(time.Unix(1, 0))
		replies <- r
	}()

	sent, complete, local := writeStream(conn, io.NewSectionReader(m.R, 0, m.Size))
	if local != nil {
		conn.Close() // ends the reader
		<-replies
		return scan.Verdict{Result: scan.Unscanned, Reason: scan.ReasonError, Bytes: sent}
	}
	r := <-replies
	v = c.judge(ctx, r)
	v.Bytes = sent
	if v.Result == scan.Clean && (!complete || sent != m.Size) {
		// clamd said OK to a stream it did not get whole, or to other bytes than the message's size says: it did
		// not judge the message.
		v = scan.Verdict{Result: scan.Unscanned, Reason: scan.ReasonError, Bytes: sent}
	}
	return v
}

// Status asks clamd's VERSION and keeps the answer, whose engine and signatures then go into each verdict.
func (c *Client) Status(ctx context.Context) scan.Status {
	st := scan.Status{CheckedAt: time.Now()}
	conn, _, ok := c.dial(ctx)
	if !ok {
		return st
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("zVERSION\x00")); err != nil {
		return st
	}
	r := readReply(conn)
	if r.err != nil {
		return st
	}
	engine, sigs, date, ok := parseVersion(r.text)
	if !ok {
		return st
	}
	st.Reachable, st.Engine, st.Signatures, st.SignaturesDate = true, engine, sigs, date
	c.mu.Lock()
	c.last = st
	c.mu.Unlock()
	return st
}

// dial connects with the context's deadline on the connection, and closes it when the context ends.
func (c *Client) dial(ctx context.Context) (net.Conn, scan.Verdict, bool) {
	conn, err := c.dialer.DialContext(ctx, c.network, c.address)
	if err != nil {
		if ctx.Err() != nil {
			return nil, scan.Unscannable(scan.ReasonTimeout), false
		}
		return nil, scan.Unscannable(scan.ReasonUnavailable), false
	}
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	return &stoppingConn{Conn: conn, stop: stop}, scan.Verdict{}, true
}

// stoppingConn unregisters the context's close when it is closed itself.
type stoppingConn struct {
	net.Conn
	stop func() bool
	once sync.Once
}

func (s *stoppingConn) Close() error {
	var err error
	s.once.Do(func() {
		s.stop()
		err = s.Conn.Close()
	})
	return err
}

// writeStream writes zINSTREAM, the message in chunks of at most ChunkBytes, each after its 4-byte big-endian
// length, and the zero-length chunk. It returns the message bytes written, whether the whole stream was, and an
// error only when the message itself could not be read (a write error just ends the stream: the reply says why).
func writeStream(w io.Writer, r io.Reader) (sent int64, complete bool, local error) {
	if _, err := w.Write([]byte("zINSTREAM\x00")); err != nil {
		return 0, false, nil
	}
	buf := make([]byte, 4+ChunkBytes)
	for {
		n, err := io.ReadFull(r, buf[4:])
		if n > 0 {
			binary.BigEndian.PutUint32(buf[:4], uint32(n))
			if _, werr := w.Write(buf[:4+n]); werr != nil {
				return sent, false, nil
			}
			sent += int64(n)
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return sent, false, err
		}
	}
	if _, err := w.Write([]byte{0, 0, 0, 0}); err != nil {
		return sent, false, nil
	}
	return sent, true, nil
}

type reply struct {
	text string
	err  error
}

var errReplyTooLong = errors.New("clamd reply over 1 KiB")

// readReply reads one reply up to its NUL, at most MaxReplyBytes before it. A connection closed before the NUL,
// with or without bytes, is an error.
func readReply(r io.Reader) reply {
	buf := make([]byte, 0, 256)
	chunk := make([]byte, 256)
	for {
		n, err := r.Read(chunk)
		for _, b := range chunk[:n] {
			if b == 0 {
				return reply{text: string(buf)}
			}
			if len(buf) == MaxReplyBytes {
				return reply{err: errReplyTooLong}
			}
			buf = append(buf, b)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return reply{err: err}
		}
	}
}

// judge turns a reply into a verdict: a read that failed because the context ended is a timeout, any other failure
// an error, and a reply is parseReply's.
func (c *Client) judge(ctx context.Context, r reply) scan.Verdict {
	if r.err != nil {
		var ne net.Error
		if ctx.Err() != nil || (errors.As(r.err, &ne) && ne.Timeout()) {
			return scan.Unscannable(scan.ReasonTimeout)
		}
		return scan.Unscannable(scan.ReasonError)
	}
	return parseReply(r.text)
}

// parseReply reads clamd's answer to INSTREAM, without its NUL:
//   - "stream: OK" is Clean;
//   - "stream: <name> FOUND" is Infected with that name (bounded by scan.CleanName);
//   - "INSTREAM size limit exceeded. ERROR" is Unscanned, too_large;
//   - anything else, an "… ERROR" included, is Unscanned, error.
func parseReply(s string) scan.Verdict {
	s = strings.TrimSuffix(s, "\n")
	switch {
	case s == "stream: OK":
		return scan.Verdict{Result: scan.Clean}
	case s == "INSTREAM size limit exceeded. ERROR":
		return scan.Unscannable(scan.ReasonTooLarge)
	case strings.HasPrefix(s, "stream: ") && strings.HasSuffix(s, " FOUND") && len(s) > len("stream: ")+len(" FOUND"):
		name := scan.CleanName(s[len("stream: ") : len(s)-len(" FOUND")])
		if name == "" {
			return scan.Unscannable(scan.ReasonError)
		}
		return scan.Verdict{Result: scan.Infected, Names: []string{name}}
	default:
		return scan.Unscannable(scan.ReasonError)
	}
}

// versionDate is the layout of the signatures' date in clamd's VERSION answer: "Sun Nov 29 06:25:42 2026".
const versionDate = "Mon Jan _2 15:04:05 2006"

// parseVersion reads clamd's answer to VERSION: "ClamAV 1.5.5/28196/Sun Nov 29 06:25:42 2026", or "ClamAV 1.5.5"
// alone when clamd has no official database. The engine is lower case ("clamav 1.5.5"); the signatures are digits;
// the date, read as UTC, is zero when it does not parse.
func parseVersion(s string) (engine, signatures string, date time.Time, ok bool) {
	s = strings.TrimSuffix(s, "\n")
	parts := strings.Split(s, "/")
	if len(parts) != 1 && len(parts) != 3 {
		return "", "", time.Time{}, false
	}
	version, found := strings.CutPrefix(parts[0], "ClamAV ")
	if !found || version == "" || len(version) > 32 || strings.Trim(version, "0123456789.-abcdefghijklmnopqrstuvwxyz") != "" {
		return "", "", time.Time{}, false
	}
	engine = "clamav " + version
	if len(parts) == 1 {
		return engine, "", time.Time{}, true
	}
	if parts[1] == "" || len(parts[1]) > 16 || strings.Trim(parts[1], "0123456789") != "" {
		return "", "", time.Time{}, false
	}
	if d, err := time.Parse(versionDate, parts[2]); err == nil {
		date = d
	}
	return engine, parts[1], date, true
}
