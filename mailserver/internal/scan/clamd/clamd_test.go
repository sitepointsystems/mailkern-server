// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package clamd

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
)

// marker is what the fake clamd reports as found: a harmless string, so no test signature or test virus is in
// the repository (docs/VIRUS-SCANNING.md, section 11).
const marker = "MAILKERN-FAKE-VIRUS-MARKER"

// fakeClamd is a net.Listener that speaks clamd's protocol (zINSTREAM and zVERSION) as the measured ClamAV 1.5.5
// did, with knobs for the failures the client must survive.
type fakeClamd struct {
	t  *testing.T
	ln net.Listener

	streamMax int           // bytes a stream may have before the size-limit answer (0: no limit)
	dropAt    int           // bytes a stream may have before the fake closes with no reply (0: never)
	version   string        // the VERSION answer
	delay     time.Duration // before each answer
	silent    bool          // close after the stream with no reply
	raw       []byte        // when set, the INSTREAM answer as is (no NUL added)
	gate      chan struct{} // when set, each INSTREAM waits for it before answering
	quit      chan struct{} // closed at the test's end: every wait of the fake ends

	mu       sync.Mutex
	streams  [][]byte // every stream received in full
	chunks   []int    // every chunk length, in order
	active   atomic.Int32
	maxSeen  atomic.Int32
	accepted atomic.Int32
}

func newFake(t *testing.T) *fakeClamd {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return startFake(t, ln)
}

func startFake(t *testing.T, ln net.Listener) *fakeClamd {
	f := &fakeClamd{t: t, ln: ln, version: "ClamAV 1.5.5/28196/Sun Nov 29 06:25:42 2026", quit: make(chan struct{})}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		close(f.quit)
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.accepted.Add(1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				f.serve(conn)
			}()
		}
	}()
	return f
}

func (f *fakeClamd) addr() string { return "tcp://" + f.ln.Addr().String() }

func (f *fakeClamd) client(t *testing.T) *Client {
	t.Helper()
	c, err := New(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fakeClamd) serve(conn net.Conn) {
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		m := f.maxSeen.Load()
		if n <= m || f.maxSeen.CompareAndSwap(m, n) {
			break
		}
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	cmd, err := readCommand(conn)
	if err != nil {
		return
	}
	switch cmd {
	case "zVERSION":
		f.wait(f.delay)
		conn.Write([]byte(f.version + "\x00"))
	case "zINSTREAM":
		f.instream(conn)
	default:
		conn.Write([]byte("UNKNOWN COMMAND\x00"))
	}
}

func (f *fakeClamd) instream(conn net.Conn) {
	var data []byte
	var head [4]byte
	for {
		if _, err := io.ReadFull(conn, head[:]); err != nil {
			return
		}
		n := binary.BigEndian.Uint32(head[:])
		f.mu.Lock()
		f.chunks = append(f.chunks, int(n))
		f.mu.Unlock()
		if n == 0 {
			break
		}
		if f.dropAt > 0 && len(data)+int(n) > f.dropAt {
			return // as clamd past 120 MiB: the connection closes with no reply
		}
		if f.streamMax > 0 && len(data)+int(n) > f.streamMax {
			// As clamd: the answer, then no more reading; the connection closes when the client goes.
			conn.Write([]byte("INSTREAM size limit exceeded. ERROR\x00"))
			f.wait(5 * time.Second)
			return
		}
		chunk := make([]byte, n)
		if _, err := io.ReadFull(conn, chunk); err != nil {
			return
		}
		data = append(data, chunk...)
	}
	f.mu.Lock()
	f.streams = append(f.streams, data)
	f.mu.Unlock()
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-f.quit:
		}
	}
	f.wait(f.delay)
	switch {
	case f.silent:
		return
	case f.raw != nil:
		conn.Write(f.raw)
	case bytes.Contains(data, []byte(marker)):
		conn.Write([]byte("stream: Mailkern.Fake.Marker FOUND\x00"))
	default:
		conn.Write([]byte("stream: OK\x00"))
	}
}

// wait sleeps for d, or until the test ends.
func (f *fakeClamd) wait(d time.Duration) {
	select {
	case <-time.After(d):
	case <-f.quit:
	}
}

// got is what the fake received: the streams it read whole and every chunk length.
func (f *fakeClamd) got() (streams [][]byte, chunks []int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.streams...), append([]int(nil), f.chunks...)
}

func readCommand(r io.Reader) (string, error) {
	var b [1]byte
	var cmd []byte
	for len(cmd) < 64 {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		if b[0] == 0 {
			return string(cmd), nil
		}
		cmd = append(cmd, b[0])
	}
	return "", errors.New("command too long")
}

func msg(s string) scan.Message {
	return scan.Message{R: strings.NewReader(s), Size: int64(len(s))}
}

func ctxFor(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestACleanMessageIsCleanAndArrivesWhole(t *testing.T) {
	f := newFake(t)
	body := strings.Repeat("Subject: hello\r\n\r\nA clean line of text.\r\n", 10000) // about 400 KiB
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg(body))
	if v.Result != scan.Clean || v.Reason != "" || v.Names != nil {
		t.Fatalf("verdict %+v, want clean", v)
	}
	if v.Bytes != int64(len(body)) {
		t.Fatalf("bytes %d, want %d", v.Bytes, len(body))
	}
	streams, chunks := f.got()
	if len(streams) != 1 || string(streams[0]) != body {
		t.Fatalf("the fake got %d streams; the first is not the message", len(streams))
	}
	want := (len(body) + ChunkBytes - 1) / ChunkBytes
	if len(chunks) != want+1 || chunks[len(chunks)-1] != 0 {
		t.Fatalf("chunks %v, want %d and the zero-length one", chunks, want)
	}
	for _, n := range chunks[:want-1] {
		if n != ChunkBytes {
			t.Fatalf("chunks %v: each but the last must be %d", chunks, ChunkBytes)
		}
	}
}

func TestAnEmptyMessageIsJustTheZeroChunk(t *testing.T) {
	f := newFake(t)
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg(""))
	if v.Result != scan.Clean || v.Bytes != 0 {
		t.Fatalf("verdict %+v", v)
	}
	if _, chunks := f.got(); len(chunks) != 1 || chunks[0] != 0 {
		t.Fatalf("chunks %v, want only the zero-length one", chunks)
	}
}

func TestAFindIsInfectedWithItsName(t *testing.T) {
	f := newFake(t)
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg("Subject: x\r\n\r\n"+marker+"\r\n"))
	if v.Result != scan.Infected || len(v.Names) != 1 || v.Names[0] != "Mailkern.Fake.Marker" {
		t.Fatalf("verdict %+v, want infected with Mailkern.Fake.Marker", v)
	}
}

func TestTheSizeLimitIsTooLargeEvenWhenTheWriteIsCutShort(t *testing.T) {
	f := newFake(t)
	f.streamMax = 100 << 10
	// Far more than the socket buffers hold, so the client is still writing when the fake stops reading.
	body := strings.Repeat("x", 32<<20)
	start := time.Now()
	v := f.client(t).Scan(ctxFor(t, 10*time.Second), msg(body))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonTooLarge {
		t.Fatalf("verdict %+v, want unscanned, too_large", v)
	}
	if v.Bytes >= int64(len(body)) {
		t.Fatalf("bytes %d: the client should have stopped writing", v.Bytes)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("took %s: the client waited on a reader that had stopped", time.Since(start))
	}
}

func TestAnErrorReplyIsAnError(t *testing.T) {
	f := newFake(t)
	f.raw = []byte("Error processing stream. ERROR\x00")
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError {
		t.Fatalf("verdict %+v, want unscanned, error", v)
	}
}

func TestAClosedConnectionWithNoReplyIsAnError(t *testing.T) {
	f := newFake(t)
	f.silent = true
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError {
		t.Fatalf("verdict %+v, want unscanned, error", v)
	}
}

func TestAConnectionClosedMidStreamIsAnError(t *testing.T) {
	f := newFake(t)
	f.dropAt = 100 << 10
	v := f.client(t).Scan(ctxFor(t, 10*time.Second), msg(strings.Repeat("x", 32<<20)))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError {
		t.Fatalf("verdict %+v, want unscanned, error", v)
	}
}

func TestAReplyWithoutItsNulIsAnError(t *testing.T) {
	f := newFake(t)
	f.raw = []byte("stream: OK")
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError {
		t.Fatalf("verdict %+v, want unscanned, error: a reply cut off is not an answer", v)
	}
}

func TestAReplyOverOneKiBIsAnError(t *testing.T) {
	f := newFake(t)
	f.raw = []byte("stream: " + strings.Repeat("A", 2000) + " FOUND\x00")
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError {
		t.Fatalf("verdict %+v, want unscanned, error", v)
	}
	// Exactly 1 KiB is still read.
	f.raw = []byte("stream: " + strings.Repeat("B", MaxReplyBytes-len("stream: ")-len(" FOUND")) + " FOUND\x00")
	v = f.client(t).Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Result != scan.Infected || len(v.Names[0]) != scan.MaxNameBytes {
		t.Fatalf("verdict %+v, want infected with the name cut to %d bytes", v, scan.MaxNameBytes)
	}
}

func TestASlowAnswerPastTheDeadlineIsATimeout(t *testing.T) {
	f := newFake(t)
	f.delay = 3 * time.Second
	start := time.Now()
	v := f.client(t).Scan(ctxFor(t, 200*time.Millisecond), msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonTimeout {
		t.Fatalf("verdict %+v, want unscanned, timeout", v)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("took %s: the deadline was not kept", took)
	}
	if v.Took <= 0 || v.Took > 2*time.Second {
		t.Fatalf("Took %s", v.Took)
	}
}

func TestACancelledContextEndsTheScan(t *testing.T) {
	f := newFake(t)
	f.delay = 3 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	v := f.client(t).Scan(ctx, msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonTimeout {
		t.Fatalf("verdict %+v, want unscanned, timeout", v)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the cancel did not end the scan")
	}
}

func TestARefusedConnectionIsUnavailable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := "tcp://" + ln.Addr().String()
	ln.Close()
	c, err := New(addr)
	if err != nil {
		t.Fatal(err)
	}
	v := c.Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonUnavailable {
		t.Fatalf("verdict %+v, want unscanned, unavailable", v)
	}
	if st := c.Status(ctxFor(t, 5*time.Second)); st.Reachable || st.CheckedAt.IsZero() {
		t.Fatalf("status %+v, want unreachable and checked", st)
	}
}

func TestAMessageThatCannotBeReadIsAnError(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	v := c.Scan(ctxFor(t, 5*time.Second), scan.Message{R: failingReader{}, Size: 1 << 20})
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError {
		t.Fatalf("verdict %+v, want unscanned, error", v)
	}
	if v := c.Scan(ctxFor(t, 5*time.Second), scan.Message{Size: 10}); v.Reason != scan.ReasonError {
		t.Fatalf("no reader: verdict %+v, want unscanned, error", v)
	}
	if streams, _ := f.got(); len(streams) != 0 {
		t.Fatal("a stream that could not be read whole must not reach clamd's answer")
	}
}

type failingReader struct{}

func (failingReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= 70<<10 {
		return 0, errors.New("disk gone")
	}
	return len(p), nil
}

func TestAReaderShorterThanTheSizeIsAnError(t *testing.T) {
	// Size says more than the reader has: clamd judged other bytes than the caller meant, so it is not clean.
	f := newFake(t)
	v := f.client(t).Scan(ctxFor(t, 5*time.Second), scan.Message{R: strings.NewReader("hello"), Size: 100})
	if v.Result != scan.Unscanned || v.Reason != scan.ReasonError || v.Bytes != 5 {
		t.Fatalf("verdict %+v, want unscanned, error", v)
	}
}

func TestVersionGivesTheEngineAndSignaturesToEachVerdict(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	if v := c.Scan(ctxFor(t, 5*time.Second), msg("hello")); v.Engine != "" {
		t.Fatalf("before any VERSION the engine is unknown, got %q", v.Engine)
	}
	st := c.Status(ctxFor(t, 5*time.Second))
	want := time.Date(2026, time.November, 29, 6, 25, 42, 0, time.UTC)
	if !st.Reachable || st.Engine != "clamav 1.5.5" || st.Signatures != "28196" || !st.SignaturesDate.Equal(want) || st.CheckedAt.IsZero() {
		t.Fatalf("status %+v", st)
	}
	v := c.Scan(ctxFor(t, 5*time.Second), msg("hello"))
	if v.Engine != "clamav 1.5.5" || v.Signatures != "28196" {
		t.Fatalf("verdict %+v", v)
	}
	if scan.Header(v) != "clean (clamav 1.5.5/28196)" {
		t.Fatalf("header %q", scan.Header(v))
	}
}

func TestVersionWithoutTheOfficialDatabase(t *testing.T) {
	f := newFake(t)
	f.version = "ClamAV 1.5.5"
	st := f.client(t).Status(ctxFor(t, 5*time.Second))
	if !st.Reachable || st.Engine != "clamav 1.5.5" || st.Signatures != "" || !st.SignaturesDate.IsZero() {
		t.Fatalf("status %+v", st)
	}
}

func TestAnUnreadableVersionIsUnreachable(t *testing.T) {
	f := newFake(t)
	f.version = "HELLO WORLD"
	if st := f.client(t).Status(ctxFor(t, 5*time.Second)); st.Reachable || st.Engine != "" {
		t.Fatalf("status %+v", st)
	}
}

func TestTheSemaphoreBoundsTheConnections(t *testing.T) {
	f := newFake(t)
	f.gate = make(chan struct{})
	s := scan.Limit(f.client(t), scan.Limits{Concurrency: 2, Timeout: 3 * time.Second})

	var wg sync.WaitGroup
	verdicts := make([]scan.Verdict, 2)
	for i := range verdicts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			verdicts[i] = s.Scan(context.Background(), msg("hello"))
		}()
	}
	waitFor(t, func() bool { streams, _ := f.got(); return len(streams) == 2 })

	// Both slots are taken: a third waits within its own deadline and is busy, without connecting.
	ctx := ctxFor(t, 300*time.Millisecond)
	if v := s.Scan(ctx, msg("hello")); v.Result != scan.Unscanned || v.Reason != scan.ReasonBusy {
		t.Fatalf("third scan %+v, want unscanned, busy", v)
	}
	if n := f.accepted.Load(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}

	close(f.gate)
	wg.Wait()
	for i, v := range verdicts {
		if v.Result != scan.Clean {
			t.Fatalf("scan %d: %+v", i, v)
		}
	}
	if m := f.maxSeen.Load(); m != 2 {
		t.Fatalf("at most %d connections at once, want 2", m)
	}
	// The slots are free again.
	if v := s.Scan(ctxFor(t, 3*time.Second), msg("hello")); v.Result != scan.Clean {
		t.Fatalf("after: %+v", v)
	}
}

func TestLimitRefusesTooLargeWithoutConnecting(t *testing.T) {
	f := newFake(t)
	s := scan.Limit(f.client(t), scan.Limits{MaxBytes: 4})
	if v := s.Scan(context.Background(), msg("hello")); v.Reason != scan.ReasonTooLarge {
		t.Fatalf("verdict %+v, want too_large", v)
	}
	if f.accepted.Load() != 0 {
		t.Fatal("Limit connected for a message it refused")
	}
}

func TestAUnixSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix:///path is read as a POSIX path")
	}
	path := filepath.Join(t.TempDir(), "clamd.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	f := startFake(t, ln)
	c, err := New("unix://" + path)
	if err != nil {
		t.Fatal(err)
	}
	if v := c.Scan(ctxFor(t, 5*time.Second), msg(marker)); v.Result != scan.Infected {
		t.Fatalf("verdict %+v", v)
	}
	if st := c.Status(ctxFor(t, 5*time.Second)); !st.Reachable {
		t.Fatalf("status %+v", st)
	}
	_ = f
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestParseAddr(t *testing.T) {
	good := map[string][2]string{
		"tcp://clamav:3310":       {"tcp", "clamav:3310"},
		"tcp://127.0.0.1:3310/":   {"tcp", "127.0.0.1:3310"},
		"tcp://[::1]:3310":        {"tcp", "[::1]:3310"},
		"unix:///tmp/clamd.sock":  {"unix", "/tmp/clamd.sock"},
		"unix:///run/clamav/sock": {"unix", "/run/clamav/sock"},
	}
	for in, want := range good {
		n, a, err := ParseAddr(in)
		if err != nil || n != want[0] || a != want[1] {
			t.Errorf("ParseAddr(%q) = %q, %q, %v; want %q, %q", in, n, a, err, want[0], want[1])
		}
	}
	for _, in := range []string{
		"", "clamav:3310", "tcp://clamav", "tcp://:3310", "tcp://clamav:0", "tcp://clamav:65536", "tcp://clamav:+3310",
		"tcp://clamav:3310/x", "tcp://u:p@clamav:3310", "tcp://clamav:3310?a=b", "tcp://clamav:3310#f", "udp://clamav:3310",
		"http://clamav:3310", "unix://host/tmp/sock", "unix://", "unix:///", "unix:tmp/sock",
	} {
		if _, _, err := ParseAddr(in); err == nil {
			t.Errorf("ParseAddr(%q) took it", in)
		}
		if _, err := New(in); err == nil {
			t.Errorf("New(%q) took it", in)
		}
	}
}

func TestParseReply(t *testing.T) {
	cases := []struct {
		in     string
		result scan.Result
		name   string
		reason string
	}{
		{"stream: OK", scan.Clean, "", ""},
		{"stream: OK\n", scan.Clean, "", ""},
		{"stream: Eicar-Test-Signature FOUND", scan.Infected, "Eicar-Test-Signature", ""},
		{"stream: Mailkern.Test.EICAR.UNOFFICIAL FOUND", scan.Infected, "Mailkern.Test.EICAR.UNOFFICIAL", ""},
		{"stream: Win.Test.With Spaces FOUND", scan.Infected, "Win.Test.With Spaces", ""},
		{"stream: bad\r\nX-Injected: 1 FOUND", scan.Infected, "bad??X-Injected: 1", ""},
		{"INSTREAM size limit exceeded. ERROR", scan.Unscanned, "", scan.ReasonTooLarge},
		{"Error processing stream. ERROR", scan.Unscanned, "", scan.ReasonError},
		{"UNKNOWN COMMAND", scan.Unscanned, "", scan.ReasonError},
		{"stream:  FOUND", scan.Unscanned, "", scan.ReasonError},
		{"stream: FOUND", scan.Unscanned, "", scan.ReasonError},
		{"stream: OK FOUND", scan.Infected, "OK", ""},
		{"stream: ok", scan.Unscanned, "", scan.ReasonError},
		{"", scan.Unscanned, "", scan.ReasonError},
		{"OK", scan.Unscanned, "", scan.ReasonError},
	}
	for _, c := range cases {
		v := parseReply(c.in)
		name := ""
		if len(v.Names) > 0 {
			name = v.Names[0]
		}
		if v.Result != c.result || name != c.name || v.Reason != c.reason {
			t.Errorf("parseReply(%q) = %+v; want %s %q %q", c.in, v, c.result, c.name, c.reason)
		}
	}
}

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in           string
		engine, sigs string
		date         time.Time
		ok           bool
	}{
		{"ClamAV 1.5.5/28196/Sun Nov 29 06:25:42 2026", "clamav 1.5.5", "28196", time.Date(2026, 11, 29, 6, 25, 42, 0, time.UTC), true},
		{"ClamAV 1.5.5/28196/Mon Dec  7 09:05:00 2026\n", "clamav 1.5.5", "28196", time.Date(2026, 12, 7, 9, 5, 0, 0, time.UTC), true},
		{"ClamAV 1.5.5/28196/not a date", "clamav 1.5.5", "28196", time.Time{}, true},
		{"ClamAV 1.5.5", "clamav 1.5.5", "", time.Time{}, true},
		{"ClamAV 1.6.0-rc", "clamav 1.6.0-rc", "", time.Time{}, true},
		{"ClamAV 1.5.5/abc/Sun Nov 29 06:25:42 2026", "", "", time.Time{}, false},
		{"ClamAV 1.5.5/28196", "", "", time.Time{}, false},
		{"ClamAV ", "", "", time.Time{}, false},
		{"ClamAV 1.5.5\r\nX: y", "", "", time.Time{}, false},
		{"clamav 1.5.5", "", "", time.Time{}, false},
		{"", "", "", time.Time{}, false},
	}
	for _, c := range cases {
		e, s, d, ok := parseVersion(c.in)
		if e != c.engine || s != c.sigs || !d.Equal(c.date) || ok != c.ok {
			t.Errorf("parseVersion(%q) = %q %q %v %v", c.in, e, s, d, ok)
		}
	}
}

func FuzzParseReply(f *testing.F) {
	for _, s := range []string{
		"stream: OK", "stream: Eicar-Test-Signature FOUND", "INSTREAM size limit exceeded. ERROR",
		"Error processing stream. ERROR", "stream:  FOUND", "stream: \x00\xff FOUND", "",
		"stream: " + strings.Repeat("A", 300) + " FOUND",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v := parseReply(s)
		switch v.Result {
		case scan.Clean:
			if v.Names != nil || v.Reason != "" {
				t.Fatalf("clean with %+v", v)
			}
		case scan.Infected:
			if len(v.Names) != 1 || v.Reason != "" {
				t.Fatalf("infected with %+v", v)
			}
			n := v.Names[0]
			if n == "" || len(n) > scan.MaxNameBytes || n != strings.TrimSpace(n) {
				t.Fatalf("name %q", n)
			}
			for i := 0; i < len(n); i++ {
				if n[i] < 0x20 || n[i] > 0x7e {
					t.Fatalf("name %q has byte %#x", n, n[i])
				}
			}
			if h := scan.Header(v); strings.ContainsAny(h, "\r\n") {
				t.Fatalf("header %q", h)
			}
		case scan.Unscanned:
			if v.Reason != scan.ReasonTooLarge && v.Reason != scan.ReasonError {
				t.Fatalf("reason %q", v.Reason)
			}
		default:
			t.Fatalf("result %q", v.Result)
		}
		// parseVersion on the same input must not panic, and what it keeps is bounded.
		if e, s, _, ok := parseVersion(s); ok && (len(e) > 40 || len(s) > 16 || strings.ContainsAny(e+s, "\r\n\x00")) {
			t.Fatalf("version %q %q", e, s)
		}
	})
}
