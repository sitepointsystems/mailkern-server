package spool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

const sample = "Subject: caf\xc3\xa9\r\n\r\n.a line that was dot-stuffed\r\n\r\nend\r\n"

// commitSteps is the write sequence of one small message, with consecutive writes as one.
var commitSteps = []string{
	"create tmp/ID.eml",
	"write tmp/ID.eml",
	"sync tmp/ID.eml",
	"close tmp/ID.eml",
	"create tmp/ID.env",
	"write tmp/ID.env",
	"sync tmp/ID.env",
	"close tmp/ID.env",
	"rename tmp/ID.eml -> ID.eml",
	"syncdir .",
	"rename tmp/ID.env -> ID.env",
	"syncdir .",
}

func collapse(ops []string) []string {
	var out []string
	for _, op := range ops {
		if len(out) > 0 && out[len(out)-1] == op && strings.HasPrefix(op, "write ") {
			continue
		}
		out = append(out, op)
	}
	return out
}

func TestTheWriteOrderAndTheFilesOnDisk(t *testing.T) {
	s, fsys, _ := newTestSpool(t, nil)
	fsys.reset(0, false)
	env := testEnvelope()
	if err := put(s, env, []byte(sample)); err != nil {
		t.Fatal(err)
	}
	if got := collapse(fsys.steps()); strings.Join(got, "\n") != strings.Join(commitSteps, "\n") {
		t.Fatalf("the steps were\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(commitSteps, "\n"))
	}

	e, msg := readEntry(t, s.cfg.Dir, env.TraceID)
	if string(msg) != sample {
		t.Fatalf("the message on disk: %q", msg)
	}
	sum := sha256.Sum256([]byte(sample))
	want := Envelope{
		Version: 2, ID: e.ID, TraceID: env.TraceID, SessionTraceID: env.SessionTraceID, ReceivedAt: env.ReceivedAt,
		RemoteIP: "192.0.2.1", Helo: "client.example.org", MailFrom: "sender@example.org",
		Recipients: []string{"known@example.com", "Postmaster"}, Body: "8BITMIME",
		Size: int64(len(sample)), SHA256: hex.EncodeToString(sum[:]), Verdict: "accept",
	}
	if fmt.Sprint(e) != fmt.Sprint(want) || !e.ReceivedAt.Equal(env.ReceivedAt) {
		t.Fatalf("envelope\n%+v\nwant\n%+v", e, want)
	}
	for _, p := range []string{e.ID + ".eml", e.ID + ".env"} {
		info, err := os.Stat(filepath.Join(s.cfg.Dir, p))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", p, info.Mode(), err)
		}
	}
	for _, d := range []string{s.cfg.Dir, filepath.Join(s.cfg.Dir, "tmp")} {
		info, err := os.Stat(d)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, info.Mode(), err)
		}
	}
	st := s.Status()
	if st.Files != 1 || st.Bytes != int64(len(sample)) || st.Spooled != 1 || s.reservedFiles != 0 || s.reservedBytes != 0 {
		t.Fatalf("status %+v, reserved %d %d", st, s.reservedFiles, s.reservedBytes)
	}
}

// Nothing is acknowledged before it is on disk: the 250 waits for the last directory sync.
func TestThe250WaitsForTheLastDirectorySync(t *testing.T) {
	s, fsys, _ := newTestSpool(t, nil)
	release := make(chan struct{})
	reached := make(chan struct{})
	var syncs int
	var mu sync.Mutex
	fsys.before = func(op string) {
		if op != "syncdir ." {
			return
		}
		mu.Lock()
		syncs++
		last := syncs == 2
		mu.Unlock()
		if last {
			close(reached)
			<-release
		}
	}
	c, conn := pipeClient(t, smtpServer(t, s))
	_ = c.PrintfLine("MAIL FROM:<sender@example.org>")
	mustReply(t, c, 250, "")
	_ = c.PrintfLine("RCPT TO:<known@example.com>")
	mustReply(t, c, 250, "")
	_ = c.PrintfLine("DATA")
	mustReply(t, c, 354, "")
	w := c.DotWriter()
	_, _ = io.WriteString(w, sample)
	_ = w.Close()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the commit never reached its last directory sync")
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, _, err := c.ReadResponse(0); err == nil {
		t.Fatal("a reply came before the last directory sync")
	}
	close(release)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	trace := traceOf(t, mustReply(t, c, 250, "queued as"))
	if _, msg := readEntry(t, s.cfg.Dir, trace); string(msg) != sample {
		t.Fatalf("spooled %q", msg)
	}
}

// Each step of a commit that fails (a full disk, an I/O error) gives an error and leaves nothing behind; the
// spool then takes the next message.
func TestEveryFailingStepLeavesNothingBehind(t *testing.T) {
	for k := 1; k <= len(commitSteps)+2; k++ { // +2: the message is written in more than one chunk
		t.Run(fmt.Sprint("step ", k), func(t *testing.T) {
			s, fsys, _ := newTestSpool(t, nil)
			fsys.reset(k, false)
			msg := bytes.Repeat([]byte("x"), 250)
			err := put(s, testEnvelope(), msg)
			steps := fsys.steps()
			if k > len(steps) {
				if err != nil {
					t.Fatalf("no step failed, yet %v", err)
				}
				return
			}
			if !errors.Is(err, errInjected) {
				t.Fatalf("step %q failed, yet put returned %v", steps[k-1], err)
			}
			if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 0 {
				t.Fatalf("after %q failed, the spool holds %v", steps[k-1], names)
			}
			st := s.Status()
			if st.Files != 0 || st.Bytes != 0 || st.Failed != 1 || s.reservedFiles != 0 || s.reservedBytes != 0 {
				t.Fatalf("status %+v, reserved %d %d", st, s.reservedFiles, s.reservedBytes)
			}
			if err := put(s, testEnvelope(), msg); err != nil {
				t.Fatalf("the next message: %v", err)
			}
		})
	}
}

// The crash matrix: the writer is killed at each step of writing a message (nothing it would do afterwards
// runs). After a restart, every message acknowledged before is there, intact; the interrupted one is either
// gone or, only when the kill came after its last rename, there and intact; nothing half is kept.
func TestTheCrashMatrix(t *testing.T) {
	msg := bytes.Repeat([]byte("y"), 250)
	for k := 1; ; k++ {
		s, fsys, _ := newTestSpool(t, nil)
		var acked []*smtpd.Envelope
		for range 2 {
			env := testEnvelope()
			if err := put(s, env, []byte(sample)); err != nil {
				t.Fatal(err)
			}
			acked = append(acked, env)
		}
		fsys.reset(k, true)
		victim := testEnvelope()
		err := put(s, victim, msg)
		steps := fsys.steps()
		if err == nil {
			if k <= len(steps) {
				t.Fatalf("killed at step %d, yet the commit succeeded", k)
			}
			return // every step has been a crash point
		}
		killedAt := steps[k-1]

		r := reopen(t, s)
		for _, env := range acked {
			if _, got := readEntry(t, s.cfg.Dir, env.TraceID); string(got) != sample {
				t.Fatalf("killed at %q: an acknowledged message became %q", killedAt, got)
			}
		}
		names := entriesOnDisk(t, s.cfg.Dir)
		want := 4
		if killedAt == "syncdir ." && strings.Count(strings.Join(steps[:k], "\n"), "syncdir .") == 2 {
			// Killed after both renames: the entry is complete, and only the 250 is missing, so the sender
			// sends it again (the duplicate SMTP itself allows, docs/MAILSERVER.md section 2).
			if _, got := readEntry(t, s.cfg.Dir, victim.TraceID); !bytes.Equal(got, msg) {
				t.Fatalf("killed at the last sync: the entry holds %q", got)
			}
			want = 6
		}
		if len(names) != want || r.Status().Files != want/2 {
			t.Fatalf("killed at %q: the spool holds %v after the replay (%+v)", killedAt, names, r.Status().Replay)
		}
	}
}

func TestTheReplayKeepsCompleteEntriesAndDropsTheRest(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	dir := s.cfg.Dir
	keep := testEnvelope()
	if err := put(s, keep, []byte(sample)); err != nil {
		t.Fatal(err)
	}
	old := testEnvelope()
	old.ReceivedAt = time.Now().Add(-time.Hour).UTC()
	if err := put(s, old, []byte(sample)); err != nil {
		t.Fatal(err)
	}
	good, _ := readEntry(t, dir, keep.TraceID)
	goodEnv, _ := os.ReadFile(filepath.Join(dir, good.ID+".env"))

	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	id := func() string { return newID() }
	// A message without an envelope: an interrupted commit.
	write(id()+".eml", sample)
	// An envelope without its message.
	lone := id()
	write(lone+".env", strings.Replace(string(goodEnv), good.ID, lone, 1))
	// An envelope whose size does not match its message.
	short := id()
	write(short+".env", strings.Replace(string(goodEnv), good.ID, short, 1))
	write(short+".eml", sample[:10])
	// A broken envelope.
	broken := id()
	write(broken+".env", `{"version":1,`)
	write(broken+".eml", sample)
	// An envelope that names another id.
	other := id()
	write(other+".env", string(goodEnv))
	write(other+".eml", sample)
	// Interrupted writes in tmp/.
	write("tmp/"+id()+".eml", "half")
	write("tmp/"+id()+".env", "{")
	// Not ours: left alone.
	write("notes.txt", "kept")
	if err := os.Mkdir(filepath.Join(dir, "other"), 0o700); err != nil {
		t.Fatal(err)
	}

	r := reopen(t, s)
	st := r.Status()
	if st.Replay != (ReplayReport{Kept: 2, Dropped: 5, TmpRemoved: 2, Unknown: 2}) {
		t.Fatalf("replay %+v", st.Replay)
	}
	names := entriesOnDisk(t, dir)
	if len(names) != 6 || !strings.Contains(strings.Join(names, " "), "notes.txt") {
		t.Fatalf("after the replay: %v", names)
	}
	if _, msg := readEntry(t, dir, keep.TraceID); string(msg) != sample {
		t.Fatal("the complete entry changed")
	}
	// The old entry is reported, never deleted.
	if st.Files != 2 || st.OlderThanAlarm != 1 || st.OldestAgeSeconds < 3599 || st.AgeAlarmSeconds != 900 {
		t.Fatalf("status %+v", st)
	}
	if _, msg := readEntry(t, dir, old.TraceID); string(msg) != sample {
		t.Fatal("the old entry changed")
	}
}

func TestTheCapRefusesBeforeData(t *testing.T) {
	t.Run("files", func(t *testing.T) {
		s, _, _ := newTestSpool(t, func(c *Config) { c.MaxFiles = 2 })
		for range 2 {
			if err := put(s, testEnvelope(), []byte(sample)); err != nil {
				t.Fatal(err)
			}
		}
		_, err := s.Open(context.Background(), testEnvelope())
		var r smtpd.Reply
		if !errors.As(err, &r) || r.Code != 452 || r.Status != "4.3.1" {
			t.Fatalf("at the cap: %v", err)
		}
		if st := s.Status(); st.RefusedFull != 1 || st.UsedPercent != 100 || !st.Alarm {
			t.Fatalf("status %+v", st)
		}
	})
	t.Run("bytes, reserved for messages being written", func(t *testing.T) {
		// Room for two messages of the largest size; a third open one would not fit.
		s, _, _ := newTestSpool(t, func(c *Config) { c.MaxMessageSize = 1000; c.MaxBytes = 2500 })
		first, err := s.Open(context.Background(), testEnvelope())
		if err != nil {
			t.Fatal(err)
		}
		second, err := s.Open(context.Background(), testEnvelope())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Open(context.Background(), testEnvelope()); !errors.Is(err, ReplyFull) {
			t.Fatalf("a third: %v", err)
		}
		// A declared SIZE reserves only that much.
		small := testEnvelope()
		small.DeclaredSize = 400
		third, err := s.Open(context.Background(), small)
		if err != nil {
			t.Fatalf("a declared small one: %v", err)
		}
		first.Abort()
		_, _ = second.Write([]byte("x"))
		if err := second.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		// Writing past the declared size grows the reservation while the cap allows, and fails beyond it.
		if _, err := third.Write(bytes.Repeat([]byte("z"), 900)); err != nil {
			t.Fatalf("growing within the cap: %v", err)
		}
		if _, err := third.Write(bytes.Repeat([]byte("z"), 1700)); err == nil {
			t.Fatal("a write past the cap succeeded")
		}
		if err := third.Commit(context.Background()); err == nil {
			t.Fatal("a message past the cap was committed")
		}
		if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 2 {
			t.Fatalf("spool: %v", names)
		}
		if s.reservedFiles != 0 || s.reservedBytes != 0 {
			t.Fatalf("reserved %d %d", s.reservedFiles, s.reservedBytes)
		}
	})
	t.Run("over SMTP the answer is 452 4.3.1 to DATA", func(t *testing.T) {
		s, _, _ := newTestSpool(t, func(c *Config) { c.MaxFiles = 1 })
		c, _ := pipeClient(t, smtpServer(t, s))
		if code, text := sendMessage(t, c, "", sample); code != 250 {
			t.Fatalf("%d %s", code, text)
		}
		if code, text := sendMessage(t, c, "", sample); code != 452 || !strings.Contains(text, "4.3.1") {
			t.Fatalf("at the cap: %d %s", code, text)
		}
		_ = c.PrintfLine("NOOP")
		mustReply(t, c, 250, "")
	})
}

func TestTheAlarmAt80Percent(t *testing.T) {
	s, _, logs := newTestSpool(t, func(c *Config) { c.MaxFiles = 5 })
	for i := 1; i <= 4; i++ {
		if err := put(s, testEnvelope(), []byte(sample)); err != nil {
			t.Fatal(err)
		}
		if st := s.Status(); st.Alarm != (i >= 4) || st.UsedPercent != i*20 {
			t.Fatalf("after %d: %+v", i, st)
		}
	}
	if strings.Count(logs.String(), "above its alarm figure") != 1 {
		t.Fatalf("log:\n%s", logs.String())
	}
}

func TestAFullDiskDuringDataAnswers451AndLeavesNothing(t *testing.T) {
	for _, kind := range []string{"write", "sync", "rename", "syncdir"} {
		t.Run(kind, func(t *testing.T) {
			s, fsys, _ := newTestSpool(t, nil)
			c, _ := pipeClient(t, smtpServer(t, s))
			fsys.mu.Lock()
			fsys.failOn = kind
			fsys.mu.Unlock()
			code, text := sendMessage(t, c, "", sample)
			if code != 451 || !strings.Contains(text, "4.3.0") || !strings.Contains(text, "trace tr_") {
				t.Fatalf("%d %s", code, text)
			}
			if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 0 {
				t.Fatalf("left behind: %v", names)
			}
			if code, _ := sendMessage(t, c, "", sample); code != 250 {
				t.Fatalf("the next message: %d", code)
			}
		})
	}
}

func TestTheBytesInTheSpoolAreTheBytesReceived(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	c, conn := pipeClient(t, smtpServer(t, s))
	var b strings.Builder
	b.WriteString("From: sender@example.org\r\nSubject: =?utf-8?q?caf=C3=A9?=\r\n\r\n")
	b.WriteString(".\r\n..\r\n...three dots\r\n. a dot and a space\r\n\r\n\r\n")
	b.WriteString("8-bit: \xc3\xa6\xc3\xb8\xc3\xa5 \xe2\x82\xac \x01\x7f\r\n")
	b.WriteString(strings.Repeat("w", 998) + "\r\n")
	b.WriteString("." + strings.Repeat("v", 997) + "\r\n")
	b.WriteString("the end without a final empty line\r\n")
	want := b.String()
	// The client writes the message dot-stuffed on the wire; the spool must hold it unstuffed, exactly.
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	code, text := sendMessage(t, c, " BODY=8BITMIME", want)
	if code != 250 {
		t.Fatalf("%d %s", code, text)
	}
	e, got := readEntry(t, s.cfg.Dir, traceOf(t, text))
	if string(got) != want {
		t.Fatalf("spooled %d bytes, received %d", len(got), len(want))
	}
	sum := sha256.Sum256([]byte(want))
	if e.Size != int64(len(want)) || e.SHA256 != hex.EncodeToString(sum[:]) || e.Body != "8BITMIME" {
		t.Fatalf("envelope %+v", e)
	}
}

// M1.11: the verdict reads the message as written before the commit, and its outcome is in the envelope.
func TestTheVerdictReadsTheMessageAndIsRecorded(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	env := testEnvelope()
	d, err := s.Open(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Write([]byte(sample)); err != nil {
		t.Fatal(err)
	}
	c, ok := d.(smtpd.Contents)
	if !ok {
		t.Fatal("the spool's delivery cannot be read")
	}
	ra, size, closer, err := c.Contents()
	if err != nil || size != int64(len(sample)) {
		t.Fatalf("%d %v", size, err)
	}
	got, err := io.ReadAll(io.NewSectionReader(ra, 0, size))
	_ = closer.Close()
	if err != nil || string(got) != sample {
		t.Fatalf("%q %v", got, err)
	}
	env.Spam = &smtpd.SpamOutcome{Outcome: spam.Tag, Result: spam.Result{Score: 60, Hits: []spam.Hit{{Rule: "date_missing", Score: 10}, {Rule: "executable_attachment", Score: 50}}}}
	if err := d.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := c.Contents(); err == nil {
		t.Fatal("read after the commit")
	}
	e, _ := readEntry(t, s.cfg.Dir, env.TraceID)
	if e.Verdict != VerdictTag || e.Spam == nil || e.Spam.Score != 60 || fmt.Sprint(e.Spam.Rules) != "[{date_missing 10} {executable_attachment 50}]" {
		t.Fatalf("%s %+v", e.Verdict, e.Spam)
	}
	// judged clean: accept with the score
	env = testEnvelope()
	env.Spam = &smtpd.SpamOutcome{Outcome: spam.Accept}
	if err := put(s, env, []byte(sample)); err != nil {
		t.Fatal(err)
	}
	if e, _ := readEntry(t, s.cfg.Dir, env.TraceID); e.Verdict != VerdictAccept || e.Spam == nil || e.Spam.Score != 0 || e.Spam.Rules == nil {
		t.Fatalf("%s %+v", e.Verdict, e.Spam)
	}
}

func TestConcurrentSessionsGetTheirOwnEntries(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	srv := smtpServer(t, s)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()
	defer func() { cancel(); <-served }()

	const n = 10 // the per-source limit of the default config
	traces := make([]string, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				errs <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			c := textproto.NewConn(conn)
			steps := []struct {
				line string
				code int
			}{{"", 220}, {"EHLO client.example.org", 250}, {"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<known@example.com>", 250}, {"DATA", 354}}
			for _, st := range steps {
				if st.line != "" {
					_ = c.PrintfLine("%s", st.line)
				}
				if _, msg, err := c.ReadResponse(st.code); err != nil {
					errs <- fmt.Errorf("%s: %v %s", st.line, err, msg)
					return
				}
			}
			w := c.DotWriter()
			_, _ = io.WriteString(w, concurrentMessage(i))
			_ = w.Close()
			_, msg, err := c.ReadResponse(250)
			if err != nil {
				errs <- err
				return
			}
			traces[i] = msg[strings.Index(msg, "tr_"):]
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 2*n {
		t.Fatalf("%d files for %d messages", len(names), n)
	}
	ids := map[string]bool{}
	for i, trace := range traces {
		e, msg := readEntry(t, s.cfg.Dir, trace)
		if ids[e.ID] || ids[e.SessionTraceID] {
			t.Fatalf("an id came twice: %s", e.ID)
		}
		ids[e.ID], ids[e.SessionTraceID] = true, true
		if want := concurrentMessage(i); string(msg) != want {
			t.Fatalf("session %d's entry holds another message", i)
		}
	}
	if st := s.Status(); st.Files != n || st.Spooled != n {
		t.Fatalf("status %+v", st)
	}
}

// concurrentMessage is the n-th session's message in TestConcurrentSessionsGetTheirOwnEntries: short lines,
// 3 KB in all.
func concurrentMessage(n int) string {
	return fmt.Sprintf("Subject: message %d\r\n\r\n", n) + strings.Repeat(strings.Repeat(fmt.Sprint(n), 60)+"\r\n", 50)
}

func TestAnUnusableDirectoryIsRetriedAndRecovers(t *testing.T) {
	base := t.TempDir()
	blocker := filepath.Join(base, "data")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	clock := func() time.Time { return now }
	s, err := newSpool(testConfig(filepath.Join(blocker, "inbound")), osFS{}, slog.New(slog.NewTextHandler(io.Discard, nil)), clock)
	if err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != "unavailable" || st.Error == "" {
		t.Fatalf("status %+v", st)
	}
	if _, err := s.Open(context.Background(), testEnvelope()); !errors.Is(err, ReplyUnavailable) {
		t.Fatalf("open: %v", err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(context.Background(), testEnvelope()); !errors.Is(err, ReplyUnavailable) {
		t.Fatalf("retried before its interval: %v", err)
	}
	now = now.Add(retryEvery)
	if err := put(s, testEnvelope(), []byte(sample)); err != nil {
		t.Fatalf("after the retry: %v", err)
	}
	if st := s.Status(); st.State != "ok" || st.Files != 1 {
		t.Fatalf("status %+v", st)
	}
}

func TestTheConfigHasCeilings(t *testing.T) {
	if err := DefaultConfig(DefaultDir, 25<<20).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"relative dir":    func(c *Config) { c.Dir = "spool" },
		"no dir":          func(c *Config) { c.Dir = "" },
		"bytes over":      func(c *Config) { c.MaxBytes = 64<<30 + 1 },
		"bytes zero":      func(c *Config) { c.MaxBytes = 0 },
		"files over":      func(c *Config) { c.MaxFiles = 1000001 },
		"files negative":  func(c *Config) { c.MaxFiles = -1 },
		"message over":    func(c *Config) { c.MaxMessageSize = 50<<20 + 1 },
		"age over":        func(c *Config) { c.AgeAlarm = 25 * time.Hour },
		"age zero":        func(c *Config) { c.AgeAlarm = 0 },
		"cap below a msg": func(c *Config) { c.MaxBytes = c.MaxMessageSize - 1 },
	} {
		cfg := DefaultConfig(DefaultDir, 25<<20)
		change(&cfg)
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if _, err := New(cfg, slog.Default()); err == nil {
			t.Fatalf("%s: New accepted it", name)
		}
	}
}

func TestIdsAreUnguessableShapes(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id := newID()
		if !ValidID(id) || seen[id] {
			t.Fatalf("id %q", id)
		}
		seen[id] = true
	}
	for _, bad := range []string{"", "../etc", strings.Repeat("A", 25), strings.Repeat("a", 26), strings.Repeat("A", 25) + "1", strings.Repeat("A", 25) + "/"} {
		if ValidID(bad) {
			t.Fatalf("%q was valid", bad)
		}
	}
}
