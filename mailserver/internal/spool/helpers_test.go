package spool

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"net/textproto"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

var (
	errInjected = errors.New("injected failure: no space left on device")
	errCrashed  = errors.New("the writer was killed")
)

// testFS is the real file system with a log of every step, and a step that fails: once (failAt or failOn), or
// for good (crash), as if the process died there and nothing after it ran.
type testFS struct {
	osFS
	root string

	mu      sync.Mutex
	ops     []string
	n       int
	failAt  int    // the n-th step from now fails; 0 for none
	failOn  string // the first step of this kind fails; "" for none
	crash   bool   // the failing step and every later one fail
	crashed bool
	before  func(op string) // called before each step, outside the lock
}

// step records an operation and decides whether it fails.
func (f *testFS) step(kind, target string) error {
	op := kind + " " + target
	if f.before != nil {
		f.before(op)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.ops = append(f.ops, op)
	switch {
	case f.crashed:
		return errCrashed
	case f.failAt == f.n || f.failOn != "" && f.failOn == kind:
		f.failOn = ""
		if f.crash {
			f.crashed = true
			return errCrashed
		}
		return errInjected
	}
	return nil
}

// rel writes a path relative to the spool, with ids as ID, so sequences can be compared.
func (f *testFS) rel(path string) string {
	r, err := filepath.Rel(f.root, path)
	if err != nil {
		return path
	}
	parts := strings.Split(filepath.ToSlash(r), "/")
	last := parts[len(parts)-1]
	if id, ext, ok := strings.Cut(last, "."); ok && ValidID(id) {
		parts[len(parts)-1] = "ID." + ext
	}
	return strings.Join(parts, "/")
}

// reset starts counting again, with a failure at the n-th step from now.
func (f *testFS) reset(failAt int, crash bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n, f.ops, f.failAt, f.crash, f.crashed, f.failOn = 0, nil, failAt, crash, false, ""
}

func (f *testFS) steps() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ops...)
}

func (f *testFS) Create(name string) (file, error) {
	if err := f.step("create", f.rel(name)); err != nil {
		return nil, err
	}
	fl, err := f.osFS.Create(name)
	if err != nil {
		return nil, err
	}
	return &testFile{fs: f, f: fl, name: name}, nil
}

func (f *testFS) Rename(o, n string) error {
	if err := f.step("rename", f.rel(o)+" -> "+f.rel(n)); err != nil {
		return err
	}
	return f.osFS.Rename(o, n)
}

func (f *testFS) Remove(name string) error {
	if err := f.step("remove", f.rel(name)); err != nil {
		return err
	}
	return f.osFS.Remove(name)
}

func (f *testFS) SyncDir(name string) error {
	if err := f.step("syncdir", f.rel(name)); err != nil {
		return err
	}
	return f.osFS.SyncDir(name)
}

func (f *testFS) MkdirAll(name string) error {
	if err := f.step("mkdir", f.rel(name)); err != nil {
		return err
	}
	return f.osFS.MkdirAll(name)
}

func (f *testFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := f.step("readdir", f.rel(name)); err != nil {
		return nil, err
	}
	return f.osFS.ReadDir(name)
}

func (f *testFS) ReadFile(name string, max int64) ([]byte, error) {
	if err := f.step("readfile", f.rel(name)); err != nil {
		return nil, err
	}
	return f.osFS.ReadFile(name, max)
}

func (f *testFS) Stat(name string) (fs.FileInfo, error) {
	if err := f.step("stat", f.rel(name)); err != nil {
		return nil, err
	}
	return f.osFS.Stat(name)
}

type testFile struct {
	fs   *testFS
	f    file
	name string
}

func (t *testFile) Write(p []byte) (int, error) {
	if err := t.fs.step("write", t.fs.rel(t.name)); err != nil {
		return 0, err
	}
	return t.f.Write(p)
}

func (t *testFile) Sync() error {
	if err := t.fs.step("sync", t.fs.rel(t.name)); err != nil {
		return err
	}
	return t.f.Sync()
}

func (t *testFile) Close() error {
	if err := t.fs.step("close", t.fs.rel(t.name)); err != nil {
		return err
	}
	return t.f.Close()
}

// testConfig is a small spool in dir.
func testConfig(dir string) Config {
	return Config{Dir: dir, MaxBytes: 1 << 20, MaxFiles: 100, MaxMessageSize: 64 << 10, AgeAlarm: 15 * time.Minute}
}

// newTestSpool makes a spool over a testFS in a new temp dir.
func newTestSpool(t *testing.T, change func(*Config)) (*Spool, *testFS, *bytes.Buffer) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "spool", "inbound")
	cfg := testConfig(dir)
	if change != nil {
		change(&cfg)
	}
	fsys := &testFS{root: dir}
	logs := &bytes.Buffer{}
	s, err := newSpool(cfg, fsys, slog.New(slog.NewJSONHandler(logs, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s, fsys, logs
}

// reopen replays the spool's directory with the plain file system, as a restarted daemon would.
func reopen(t *testing.T, s *Spool) *Spool {
	t.Helper()
	r, err := newSpool(s.cfg, osFS{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if st := r.Status(); st.State != "ok" {
		t.Fatalf("the replayed spool is %s: %s", st.State, st.Error)
	}
	return r
}

func testEnvelope() *smtpd.Envelope {
	conn := traceid.New()
	return &smtpd.Envelope{
		TraceID:        traceid.Message(conn, 1),
		SessionTraceID: conn,
		Remote:         netip.MustParseAddrPort("192.0.2.1:40000"),
		Helo:           "client.example.org",
		ESMTP:          true,
		From:           smtpd.Path{Local: "sender", Domain: "example.org"},
		Recipients:     []smtpd.Path{{Local: "known", Domain: "example.com"}, {Local: "Postmaster", Postmaster: true}},
		Body:           "8BITMIME",
		ReceivedAt:     time.Now().UTC(),
	}
}

// put spools msg in chunks of 100 bytes, as the session writes line by line.
func put(s *Spool, env *smtpd.Envelope, msg []byte) error {
	d, err := s.Open(context.Background(), env)
	if err != nil {
		return err
	}
	for rest := msg; len(rest) > 0; {
		n := min(100, len(rest))
		if _, err := d.Write(rest[:n]); err != nil {
			d.Abort()
			return err
		}
		rest = rest[n:]
	}
	return d.Commit(context.Background())
}

// entriesOnDisk lists the spool directory's files (not tmp/), and fails the test on anything in tmp/.
func entriesOnDisk(t *testing.T, dir string) []string {
	t.Helper()
	tmp, err := os.ReadDir(filepath.Join(dir, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tmp) != 0 {
		t.Fatalf("tmp/ is not empty: %v", tmp)
	}
	all, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range all {
		if e.Name() != "tmp" && e.Name() != sinceName {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// readEntry returns the envelope and message of the entry whose trace id is trace.
func readEntry(t *testing.T, dir, trace string) (Envelope, []byte) {
	t.Helper()
	envs, _ := filepath.Glob(filepath.Join(dir, "*.env"))
	for _, p := range envs {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		e, err := ReadEnvelope(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if e.TraceID == trace {
			msg, err := os.ReadFile(filepath.Join(dir, e.ID+".eml"))
			if err != nil {
				t.Fatal(err)
			}
			return e, msg
		}
	}
	t.Fatalf("no entry with trace id %s", trace)
	return Envelope{}, nil
}

// smtpServer is an SMTP server for example.com whose Deliverer is s.
func smtpServer(t *testing.T, s *Spool) *smtpd.Server {
	t.Helper()
	cfg := smtpd.DefaultConfig("mx.example.com")
	cfg.GreetingDelay, cfg.TarpitDelay = 0, 0
	cfg.MaxMessageSize = s.cfg.MaxMessageSize
	srv, err := smtpd.New(cfg, smtpd.NewLocalDomains([]string{"example.com"}), s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// pipeClient runs one session of srv over net.Pipe and returns the client, greeted and after EHLO.
func pipeClient(t *testing.T, srv *smtpd.Server) (*textproto.Conn, net.Conn) {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.ServeConn(context.Background(), serverEnd)
	}()
	t.Cleanup(func() {
		_ = clientEnd.Close()
		<-done
	})
	c := textproto.NewConn(clientEnd)
	_ = clientEnd.SetDeadline(time.Now().Add(10 * time.Second))
	mustReply(t, c, 220, "")
	_ = c.PrintfLine("EHLO client.example.org")
	mustReply(t, c, 250, "")
	return c, clientEnd
}

func mustReply(t *testing.T, c *textproto.Conn, code int, contains string) string {
	t.Helper()
	got, msg, err := c.ReadResponse(code)
	if err != nil || !strings.Contains(msg, contains) {
		t.Fatalf("got %d %q (%v), want %d with %q", got, msg, err, code, contains)
	}
	return msg
}

// sendMessage sends MAIL, RCPT and DATA and the message, dot-stuffed by the client, and returns the reply to
// the end of DATA.
func sendMessage(t *testing.T, c *textproto.Conn, mailArgs string, msg string) (int, string) {
	t.Helper()
	_ = c.PrintfLine("MAIL FROM:<sender@example.org>%s", mailArgs)
	mustReply(t, c, 250, "")
	_ = c.PrintfLine("RCPT TO:<known@example.com>")
	mustReply(t, c, 250, "")
	_ = c.PrintfLine("DATA")
	code, text, err := c.ReadResponse(354)
	if err != nil {
		return code, text
	}
	w := c.DotWriter()
	_, _ = io.WriteString(w, msg)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	code, text, _ = c.ReadResponse(0)
	return code, text
}

// traceOf picks the message trace id out of a 250 reply.
func traceOf(t *testing.T, text string) string {
	t.Helper()
	i := strings.Index(text, "tr_")
	if i < 0 {
		t.Fatalf("no trace id in %q", text)
	}
	id := strings.Fields(text[i:])[0]
	if !traceid.Valid(id) {
		t.Fatalf("%q is not a trace id", id)
	}
	return id
}
