package delivery

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// crashEnv names the store root when the test binary runs as the delivery child of TestCrashDuringDelivery.
const crashEnv = "MAILKERN_CRASH_CHILD"

// crashHoldEnv names the point where that child stops and waits for its kill: "write <n>" is in the middle of writing
// a copy's file, "remove <n>" is when an entry has all its copies and is about to leave the spool, each the nth of the
// child's run, from 0. Empty: it never waits.
const crashHoldEnv = "MAILKERN_CRASH_HOLD"

// atHold is the line the child prints once it stands at that point.
const atHold = "holding"

func TestMain(m *testing.M) {
	if root := os.Getenv(crashEnv); root != "" {
		os.Exit(crashChild(root))
	}
	os.Exit(m.Run())
}

// holdSpool is the child's spool. Reading a message and removing an entry are where the delivery calls the spool while
// an entry is half done, so the child waits here and the delivery itself runs unchanged.
type holdSpool struct {
	*spool.Spool
	hold             string
	writes, removals int
}

func (s *holdSpool) at(point string, n int) {
	if s.hold != fmt.Sprintf("%s %d", point, n) {
		return
	}
	fmt.Println(atHold)
	time.Sleep(time.Minute)
	os.Exit(4) // the kill never came
}

func (s *holdSpool) Read(id string) (spool.Envelope, io.ReadSeekCloser, error) {
	env, msg, err := s.Spool.Read(id)
	if err != nil {
		return env, msg, err
	}
	return env, &holdMessage{ReadSeekCloser: msg, spool: s}, nil
}

func (s *holdSpool) Remove(id string) error {
	s.at("remove", s.removals)
	s.removals++
	return s.Spool.Remove(id)
}

// holdMessage is a spooled message as the store reads it for a copy. At the second read the first part is written and
// the copy's file is still open in tmp/.
type holdMessage struct {
	io.ReadSeekCloser
	spool *holdSpool
	reads int // since the last Seek, which starts a copy
}

func (m *holdMessage) Seek(offset int64, whence int) (int64, error) {
	m.reads = 0
	return m.ReadSeekCloser.Seek(offset, whence)
}

func (m *holdMessage) Read(p []byte) (int, error) {
	if m.reads == 1 {
		m.spool.at("write", m.spool.writes)
		m.spool.writes++
	}
	m.reads++
	return m.ReadSeekCloser.Read(p)
}

func crashResolver() *resolver {
	return &resolver{m: map[string]store.Mailbox{"one@example.com": one, "two@example.com": two}}
}

// crashChild is mk-mail's delivery on its own: it opens the spool and the store, says "ready", and delivers
// until the spool is empty, its log on standard output (a "message delivered" line per copy), or until it stands at
// the point crashHoldEnv names. Exit 0 when done, 3 when an entry could not be delivered, 4 when it waited at that
// point and was not killed.
func crashChild(root string) int {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	sp, err := spool.New(spool.DefaultConfig(filepath.Join(root, "spool", "inbound"), 1<<20), log)
	if err != nil {
		return 2
	}
	st, err := store.New(root, log)
	if err != nil {
		return 2
	}
	a, err := New(&holdSpool{Spool: sp, hold: os.Getenv(crashHoldEnv)}, st, crashResolver(), "mx.example.com", log)
	if err != nil {
		return 2
	}
	fmt.Println("ready")
	for len(sp.Pending()) > 0 {
		if a.RunOnce() == 0 {
			fmt.Fprintln(os.Stderr, a.Status().LastError)
			return 3
		}
	}
	return 0
}

// docs/MAILSERVER.md, section 9: kill the delivery in the middle of its work, a hundred times, and count. Each
// round spools three messages of about 100 KiB for one or both mailboxes, starts the delivery as its own process
// and kills it (SIGKILL). In every second round the child stops at a random point inside an entry and says so, and is
// killed there, so those kills land inside an entry however fast the machine is, and each such round checks it. In the
// others the kill comes after a random 0 to 3 delivered copies and a random 0 to 15 ms more, anywhere in the work; a
// fast machine may finish first (#1823). At the end one run without a kill finishes, and every message must be in each of its mailboxes' INBOX exactly once, whole, with one file per index record,
// nothing left in the spool or in the store's tmp/.
func TestCrashDuringDelivery(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	seed := uint64(time.Now().UnixNano())
	rng := rand.New(rand.NewPCG(seed, 409))
	t.Logf("seed %d", seed)
	e := &env{dir: root, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := spool.DefaultConfig(filepath.Join(root, "spool", "inbound"), 1<<20)
	addr := map[store.Mailbox]string{one: "one@example.com", two: "two@example.com"}
	want := map[store.Mailbox]map[string]string{one: {}, two: {}} // spool id to body
	tmpDir, _ := store.Path(root, store.Loc{Kind: store.KindTmpDir})

	const rounds = 100
	var killed, held, finished, midway, partial int
	for round := range rounds {
		if e.spool, err = spool.New(cfg, e.logger); err != nil { // a fresh replay: the child removed entries
			t.Fatal(err)
		}
		for i := range 3 {
			body := fmt.Sprintf("From: sender@example.org\r\nSubject: mailkern-crash %d-%d\r\n\r\n", round, i) +
				strings.Repeat(fmt.Sprintf("line of round %d message %d\r\n", round, i), 100<<10/30)
			var to []store.Mailbox
			switch rng.IntN(3) {
			case 0:
				to = []store.Mailbox{one}
			case 1:
				to = []store.Mailbox{two}
			default:
				to = []store.Mailbox{one, two}
			}
			var rcpts []smtpd.Path
			for _, mb := range to {
				rcpts = append(rcpts, rcpt(addr[mb]))
			}
			id, _ := e.put(t, body, rcpts...)
			for _, mb := range to {
				want[mb][id] = body
			}
		}
		before := len(e.spool.Pending())
		hold := ""
		if round%2 == 0 {
			// each round spools three new messages, so the child always comes to points 0 to 2
			hold = fmt.Sprintf("%s %d", []string{"write", "remove"}[rng.IntN(2)], rng.IntN(3))
		}
		code := runChild(t, exe, root, hold, rng.IntN(4), time.Duration(rng.IntN(16))*time.Millisecond)
		switch code {
		case -1:
			killed++
		case 0:
			finished++
		default:
			t.Fatalf("round %d: the delivery stopped with %d", round, code)
		}
		inside := false
		if code == -1 {
			sp, err := spool.New(cfg, e.logger)
			if err != nil {
				t.Fatal(err)
			}
			after := sp.Pending()
			if len(after) > 0 && len(after) < before {
				midway++ // some entries were done, others not
			}
			if tmp, _ := os.ReadDir(tmpDir); len(tmp) > 0 || copiesOfPending(t, root, after, want) {
				inside = true
				partial++ // killed inside an entry: a file being written, or some copies made and the entry still spooled
			}
		}
		if hold != "" {
			held++
			if !inside {
				t.Fatalf("round %d: the kill at %q did not land inside an entry (exit %d)", round, hold, code)
			}
		}
	}
	if code := runChild(t, exe, root, "", -1, 0); code != 0 {
		t.Fatalf("the last delivery stopped with %d", code)
	}
	t.Logf("%d rounds: %d killed (%d held at a point, %d between entries done and not, %d inside an entry), %d finished before the kill",
		rounds, killed, held, midway, partial, finished)
	if partial == 0 {
		t.Fatal("no kill landed inside an entry")
	}

	sp, err := spool.New(cfg, e.logger)
	if err != nil {
		t.Fatal(err)
	}
	if p := sp.Pending(); len(p) != 0 {
		t.Fatalf("%d entries left in the spool", len(p))
	}
	if tmp, _ := os.ReadDir(tmpDir); len(tmp) != 0 {
		t.Fatalf("%d files left in the store's tmp/", len(tmp))
	}
	st, err := store.New(root, e.logger)
	if err != nil {
		t.Fatal(err)
	}
	for mb, ids := range want {
		h, err := st.Open(mb)
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := h.Messages(h.Inbox())
		if err != nil {
			t.Fatal(err)
		}
		blobs, unknown, err := st.Blobs(mb)
		if err != nil || unknown != 0 || len(blobs) != len(msgs) || len(msgs) != len(ids) {
			t.Fatalf("%s: %d records, %d files (%d unknown), %d sent: %v", mb.ID, len(msgs), len(blobs), unknown, len(ids), err)
		}
		byBlob := map[string]store.Message{}
		for _, m := range msgs {
			byBlob[m.Blob] = m
		}
		for id, body := range ids {
			m, ok := byBlob[store.DeliveryBlobID(id, mb)]
			if has, _ := h.HasSpoolRef(h.Inbox(), id); !ok || !has {
				t.Fatalf("%s: spool entry %s is not in INBOX", mb.ID, id)
			}
			r, err := h.OpenMessage(m)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(r)
			r.Close()
			if !strings.HasSuffix(string(got), body) || !strings.Contains(string(got), "\tfor <"+addr[mb]+">;") || int64(len(got)) != m.Size {
				t.Fatalf("%s: spool entry %s is not whole", mb.ID, id)
			}
		}
	}
}

// runChild starts the delivery child and kills it: at the point hold names, or without one once it has delivered after
// copies and the pause has passed; a negative after lets it finish. It returns the exit code, -1 when the kill ended
// it.
func runChild(t *testing.T, exe, root, hold string, after int, pause time.Duration) int {
	t.Helper()
	cmd := exec.Command(exe, "-test.run=^$")
	cmd.Env = append(os.Environ(), crashEnv+"="+root, crashHoldEnv+"="+hold)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(out)
	ready := false
	for !ready { // the spool's and the store's start lines come first
		line, err := lines.ReadString('\n')
		if err != nil {
			break
		}
		ready = line == "ready\n"
	}
	switch {
	case ready && hold != "":
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				break // it ended without coming to the point: its exit code tells
			}
			if line == atHold+"\n" {
				_ = cmd.Process.Kill()
				break
			}
		}
	case ready && after >= 0:
		for copies := 0; copies < after; {
			line, err := lines.ReadString('\n')
			if err != nil {
				break // it finished first
			}
			if strings.Contains(line, `msg="message delivered"`) {
				copies++
			}
		}
		time.Sleep(pause)
		_ = cmd.Process.Kill()
	}
	_, _ = io.Copy(io.Discard, out)
	err = cmd.Wait()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() == -1:
		return -1 // ended by the signal
	case errors.As(err, &exit):
		t.Logf("child: %s", stderr.String())
		return exit.ExitCode()
	}
	t.Fatal(err)
	return 0
}

// copiesOfPending reports whether a still spooled entry already has a copy in one of its mailboxes.
func copiesOfPending(t *testing.T, root string, pending []string, want map[store.Mailbox]map[string]string) bool {
	t.Helper()
	st, err := store.New(root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range pending {
		for mb, ids := range want {
			if _, ok := ids[id]; !ok {
				continue
			}
			if has, _ := st.Has(mb, store.DeliveryBlobID(id, mb)); has {
				return true
			}
		}
	}
	return false
}
