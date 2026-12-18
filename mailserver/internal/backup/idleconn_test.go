// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"errors"
	"net"
	"testing"
	"time"
)

// tcpPair is a connected pair of loopback TCP connections, closed with the test.
func tcpPair(t *testing.T) (client, server net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	client, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server = <-accepted
	if server == nil {
		t.Fatal("no connection accepted")
	}
	t.Cleanup(func() { client.Close(); server.Close() })
	return client, server
}

// A stalled transfer ends with a timeout, whichever side of the connection notices it first. When the read times out,
// the HTTP transport closes the connection, and the write blocked on it fails with net.ErrClosed instead of its own
// timeout; that failure is the stall too and is reported as one, so the run says "the transfer stalled" and not "the
// target could not be reached". The order is fixed here, read first, so the test does not hang on timing: the race in
// TestAStalledTransferEnds/upload, played one way every time.
func TestAClosedConnectionAfterTheIdleTimeIsATimeout(t *testing.T) {
	client, _ := tcpPair(t)
	ic := newIdleConn(client, 50*time.Millisecond)

	// the peer sends nothing: the read ends at the idle time, as a timeout
	if _, err := ic.Read(make([]byte, 1)); !isNetTimeout(err) {
		t.Fatalf("the read of a silent peer: %v, want a timeout", err)
	}
	// the transport closes the connection after that failed read; the write that was waiting on it fails then
	ic.Close()
	_, err := ic.Write([]byte("more of the upload"))
	if err == nil {
		t.Fatal("a write on a closed connection succeeded")
	}
	if !isNetTimeout(err) {
		t.Fatalf("the write after the idle time ran out: %v, want a timeout", err)
	}
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("the cause is lost: %v, want it to wrap net.ErrClosed", err)
	}
}

// A connection closed without its idle time running out is not a stall: closing it is not a timeout.
func TestAClosedConnectionWithoutATimeoutIsNotATimeout(t *testing.T) {
	client, _ := tcpPair(t)
	ic := newIdleConn(client, time.Hour)
	ic.Close()
	_, err := ic.Write([]byte("x"))
	if err == nil || isNetTimeout(err) || !errors.Is(err, net.ErrClosed) {
		t.Fatalf("a write after a plain close: %v, want net.ErrClosed and no timeout", err)
	}
	if _, err := ic.Read(make([]byte, 1)); err == nil || isNetTimeout(err) {
		t.Fatalf("a read after a plain close: %v, want a failure that is not a timeout", err)
	}
}

// isNetTimeout looks through the whole chain: a wrapper that is a net.Error itself but does not pass Timeout on (as
// url.Error asks only the error directly under it) does not hide a timeout further down.
func TestATimeoutUnderWrappersIsSeen(t *testing.T) {
	timeout := &stalledError{err: net.ErrClosed}
	wrapped := &net.OpError{Op: "write", Net: "tcp", Err: &wrapNoTimeout{err: timeout}}
	if !isNetTimeout(wrapped) {
		t.Fatal("a timeout two wrappers down was not seen")
	}
	if isNetTimeout(&net.OpError{Op: "write", Net: "tcp", Err: net.ErrClosed}) {
		t.Fatal("a plain closed connection counted as a timeout")
	}
	if isNetTimeout(errors.Join(errors.New("a"), net.ErrClosed)) || !isNetTimeout(errors.Join(errors.New("a"), timeout)) {
		t.Fatal("a joined error is not looked through")
	}
}

// wrapNoTimeout is a net.Error that reports no timeout of its own, whatever it wraps.
type wrapNoTimeout struct{ err error }

func (w *wrapNoTimeout) Error() string   { return "wrapped: " + w.err.Error() }
func (w *wrapNoTimeout) Unwrap() error   { return w.err }
func (w *wrapNoTimeout) Timeout() bool   { return false }
func (w *wrapNoTimeout) Temporary() bool { return false }
