// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package forward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
)

// users are the packages that may use this one: it is the only code that sends to an outside server, so a new user is
// a decision, not an import. The daemon joins it to the delivery (#1755).
var users = []string{"server"}

func TestNoOtherPackageUsesTheSender(t *testing.T) {
	root := filepath.Join("..", "..")
	const self = "github.com/sitepointsystems/mailkern-server/mailserver/internal/forward"
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		files++
		if !strings.HasSuffix(path, "_test.go") {
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if bytes.Contains(src, []byte(".SetRoute(")) {
				t.Errorf("%s sends forwards elsewhere than to port 25 at a public address", path)
			}
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == self && !slices.Contains(users, filepath.ToSlash(rel)) {
				t.Errorf("%s uses the forward sender", path)
			}
		}
		return nil
	})
	if err != nil || files < 100 {
		t.Fatalf("read %d files: %v", files, err)
	}
}

type fakeTargets struct {
	mu      sync.Mutex
	address string
	err     error
	asked   int
}

func (f *fakeTargets) ForwardTarget(context.Context, Mailbox) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return f.address, f.err
}

func (f *fakeTargets) set(address string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.address, f.err = address, err
}

type fakeObserver struct {
	mu      sync.Mutex
	events  []string
	failErr error
}

func (o *fakeObserver) add(format string, args ...any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, fmt.Sprintf(format, args...))
}

func (o *fakeObserver) Sent(e spool.ForwardEntry) { o.add("sent %d after %d", e.Last.Code, e.Attempts) }
func (o *fakeObserver) Waiting(e spool.ForwardEntry) {
	o.add("waiting %s after %d", e.Last.Reason, e.Attempts)
}
func (o *fakeObserver) Skipped(_ spool.ForwardEntry, reason string) { o.add("skipped %s", reason) }
func (o *fakeObserver) Failed(_ context.Context, e spool.ForwardEntry) error {
	o.add("failed %s after %d", e.Last.Reason, e.Attempts)
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.failErr
}

func (o *fakeObserver) take() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := strings.Join(o.events, "; ")
	o.events = nil
	return s
}

// lockedLog is a log buffer several goroutines may write to.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

type bench struct {
	*Worker
	dir     string
	sp      *spool.Forward
	mx      *fakeMX
	conns   openConns
	targets *fakeTargets
	tell    *fakeObserver
	logs    *lockedLog
	start   time.Time
	clock   time.Time
	n       int
}

func newBench(t *testing.T, change func(*fakeMX)) *bench {
	t.Helper()
	b := &bench{mx: startMX(t, "127.0.0.1", 0, change), targets: &fakeTargets{address: "box@in.example.net"}, tell: &fakeObserver{}, logs: &lockedLog{},
		start: time.Now().UTC().Truncate(time.Second)}
	b.clock = b.start
	log := slog.New(slog.NewJSONHandler(b.logs, nil))
	var err error
	b.dir = filepath.Join(t.TempDir(), "forward")
	if b.sp, err = spool.NewForward(spool.DefaultForwardConfig(b.dir), log); err != nil {
		t.Fatal(err)
	}
	if b.Worker, err = New(b.sp, b.targets, b.tell, testZone(), "mx.example.com", log); err != nil {
		t.Fatal(err)
	}
	if b.send.port != 25 || b.send.allow != nil || b.send.roots != nil || b.send.wrap != nil {
		t.Fatal("the daemon's sender does not use port 25, public addresses only and the system's roots")
	}
	b.send = testSender(b.mx.port, testZone())
	b.send.wrap = b.conns.wrap
	b.Worker.now = func() time.Time { return b.clock }
	t.Cleanup(func() {
		b.logs.mu.Lock()
		defer b.logs.mu.Unlock()
		if s := b.logs.b.String(); strings.Contains(s, "@") || strings.Contains(s, "secret") {
			t.Errorf("the log holds an address or something of the message:\n%s", s)
		}
	})
	return b
}

func (b *bench) queue(t *testing.T, change func(*spool.ForwardEntry)) {
	t.Helper()
	b.n++
	e := spool.ForwardEntry{Ref: "ref-" + strconv.Itoa(b.n), TraceID: "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA." + strconv.Itoa(b.n), Mailbox: "support@example.com",
		StoreTenant: "st-tenant", StoreMailbox: "st-support", Domain: "in.example.net", From: "someone@example.org", QueuedAt: b.clock}
	if change != nil {
		change(&e)
	}
	if made, err := b.sp.Put(e, nil, testMsg); err != nil || !made {
		t.Fatalf("Put: %v, %v", made, err)
	}
}

// round does what is due now, to the end of the tries it starts, and returns the wait until the next.
func (b *bench) round() time.Duration {
	wait := b.dispatch(context.Background())
	b.wg.Wait()
	return wait
}

func TestAForwardIsSentOnce(t *testing.T) {
	b := newBench(t, nil)
	b.queue(t, nil)
	b.round()
	b.round()
	if ev := b.tell.take(); ev != "sent 250 after 1" || len(b.mx.got()) != 1 || len(b.sp.Entries()) != 0 {
		t.Fatalf("%s; %d mails, %d waiting", ev, len(b.mx.got()), len(b.sp.Entries()))
	}
	if got := b.mx.got()[0]; got.to != "<box@in.example.net>" || !bytes.Equal(got.data, testMsg) {
		t.Fatalf("to %s", got.to)
	}
}

// A forward that was sent, but that the disk does not let go of, is not sent again.
func TestASentForwardThatStaysInTheSpoolIsNotSentAgain(t *testing.T) {
	b := newBench(t, nil)
	b.queue(t, nil)
	marks := filepath.Join(b.dir, "done")
	if err := os.Remove(marks); err != nil {
		t.Fatal(err)
	}
	b.round()
	if len(b.sp.Entries()) != 1 {
		t.Fatal("the entry was removed without its mark")
	}
	b.clock = b.clock.Add(repeatWait)
	b.round()
	if err := os.Mkdir(marks, 0o700); err != nil {
		t.Fatal(err)
	}
	b.clock = b.clock.Add(repeatWait)
	b.round()
	if ev := b.tell.take(); ev != "sent 250 after 1" || len(b.mx.got()) != 1 || len(b.sp.Entries()) != 0 || len(b.sent) != 0 {
		t.Fatalf("%s; %d mails, %d waiting", ev, len(b.mx.got()), len(b.sp.Entries()))
	}
}

// After 1, 5, 15 and 30 minutes, then every hour, for three days.
func TestTheRetriesAndTheThreeDays(t *testing.T) {
	b := newBench(t, func(m *fakeMX) { m.answers["RCPT"] = "451 4.3.0 <box@in.example.net> later" })
	b.queue(t, nil)
	var waits []time.Duration
	tries := 0
	for {
		b.round()
		ev := b.tell.take()
		if strings.HasPrefix(ev, "failed") {
			if ev != fmt.Sprintf("failed expired after %d", tries) || b.clock.Sub(b.start) != MaxAge {
				t.Fatalf("%s at %s", ev, b.clock.Sub(b.start))
			}
			break
		}
		tries++
		if ev != fmt.Sprintf("waiting deferred after %d", tries) || tries > 100 {
			t.Fatalf("try %d: %s", tries, ev)
		}
		next := b.sp.Entries()[0].NextAt
		waits = append(waits, next.Sub(b.clock))
		b.clock = next.Add(-time.Second)
		if b.round(); b.tell.take() != "" {
			t.Fatal("tried before its time")
		}
		b.clock = next
	}
	want := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour}
	if !slices.Equal(waits[:6], want) || slices.Max(waits) != time.Hour {
		t.Fatalf("waits %v", waits)
	}
	if b.mx.connections() != tries || len(b.sp.Entries()) != 0 {
		t.Fatalf("%d connections in %d tries", b.mx.connections(), tries)
	}
}

func TestARefusalEndsItAndIsToldUntilItIsTaken(t *testing.T) {
	b := newBench(t, func(m *fakeMX) { m.answers["END"] = "550 5.7.1 secret-text <someone@example.org>" })
	b.tell.failErr = errors.New("the mailbox is away")
	b.queue(t, nil)
	b.round()
	if ev := b.tell.take(); ev != "failed refused after 1" || len(b.sp.Entries()) != 1 {
		t.Fatalf("%s", ev)
	}
	if last := b.sp.Entries()[0].Last; last.Code != 550 || last.Status != "5.7.1" || last.Host != "mx1.example.net" {
		t.Fatalf("%+v", last)
	}
	b.clock = b.clock.Add(repeatWait)
	b.round()
	b.tell.failErr = nil
	b.clock = b.clock.Add(repeatWait)
	b.round()
	if ev := b.tell.take(); ev != "failed refused after 1; failed refused after 1" || len(b.sp.Entries()) != 0 || b.mx.connections() != 1 {
		t.Fatalf("%s; %d connections", ev, b.mx.connections())
	}
	// one that is never taken goes after a day
	b.tell.failErr = errors.New("gone")
	b.queue(t, nil)
	b.round()
	b.clock = b.clock.Add(tellFor)
	b.round()
	if len(b.sp.Entries()) != 0 {
		t.Fatal("a failure that cannot be told is kept for ever")
	}
}

// The address is asked for before every try: taking it away drops a waiting forward, and no answer sends nothing.
func TestItIsAllowedAgainBeforeEveryTry(t *testing.T) {
	b := newBench(t, func(m *fakeMX) { m.answers["GREETING"] = "421 later" })
	b.queue(t, nil)
	b.round()
	b.tell.take()
	b.mx.set("GREETING", "")
	b.clock = b.clock.Add(time.Minute)

	b.targets.set("box@in.example.net", errors.New("503 for support@example.com"))
	wait := b.round()
	if wait = b.dispatch(context.Background()); wait != pauseFirst {
		t.Fatalf("the pause is %s", wait)
	}
	b.wg.Wait()
	if ev := b.tell.take(); ev != "" || b.mx.connections() != 1 || b.sp.Entries()[0].Attempts != 1 {
		t.Fatalf("without an answer: %s, %d connections", ev, b.mx.connections())
	}
	b.clock = b.clock.Add(pauseFirst)
	b.round()
	if wait := b.round(); wait != 2*pauseFirst {
		t.Fatalf("the second pause is %s", wait)
	}

	b.clock = b.clock.Add(2 * pauseFirst)
	b.targets.set("", nil)
	b.round()
	if ev := b.tell.take(); ev != "skipped not_allowed" || b.mx.connections() != 1 || len(b.sp.Entries()) != 0 {
		t.Fatalf("no longer allowed: %s, %d connections", ev, b.mx.connections())
	}
	if b.targets.asked != 4 {
		t.Fatalf("asked %d times", b.targets.asked)
	}
}

func TestAChangedAddressIsUsedAndABadOneFails(t *testing.T) {
	b := newBench(t, nil)
	b.targets.set("New@in.example.org", nil)
	b.send.dns = testZone().Set("MX", "in.example.org", "mx1.example.net")
	b.queue(t, nil)
	b.round()
	if e := b.sp.Entries()[0]; e.Domain != "in.example.org" || e.Attempts != 0 {
		t.Fatalf("%+v", e)
	}
	b.round()
	if got := b.mx.got(); len(got) != 1 || got[0].to != "<New@in.example.org>" {
		t.Fatalf("%d mails", len(got))
	}
	b.tell.take()
	b.targets.set("user%other@in.example.org", nil)
	b.queue(t, nil)
	b.round()
	if ev := b.tell.take(); ev != "failed bad_address after 1" || b.mx.connections() != 1 {
		t.Fatal(ev)
	}
}

func TestTheLimits(t *testing.T) {
	hold := make(chan struct{})
	b := newBench(t, func(m *fakeMX) { m.hold = hold })
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release) // a failure before the release would leave the fake server waiting
	for range 5 {
		b.queue(t, nil)
	}
	b.dispatch(context.Background())
	for deadline := time.Now().Add(10 * time.Second); b.dataSeen() < DomainConns && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	b.dispatch(context.Background())
	b.mu.Lock()
	running := len(b.running)
	b.mu.Unlock()
	if running != DomainConns {
		t.Fatalf("%d tries to one domain at a time", running)
	}
	release()
	b.wg.Wait()
	for range 3 {
		b.round()
	}
	if open, most := b.conns.counts(); len(b.mx.got()) != 5 || most != DomainConns || open != 0 {
		t.Fatalf("%d mails, %d connections at a time, %d left open", len(b.mx.got()), most, open)
	}

	// the mailbox's hour: what is over it waits, another mailbox's goes, and a try that sent nothing does not count
	b.mu.Lock()
	for box := range b.hour {
		for len(b.hour[box]) < HourCap-1 {
			b.hour[box] = append(b.hour[box], b.clock)
		}
	}
	b.mu.Unlock()
	b.mx.set("RCPT", "450 later")
	b.queue(t, nil)
	b.round()
	b.mx.set("RCPT", "")
	b.clock = b.clock.Add(time.Minute)
	b.queue(t, nil)
	b.queue(t, nil)
	b.queue(t, func(e *spool.ForwardEntry) { e.StoreMailbox = "st-other" })
	for range 4 {
		b.round()
	}
	if got, left := len(b.mx.got()), len(b.sp.Entries()); got != 7 || left != 2 {
		t.Fatalf("%d mails, %d waiting", got, left)
	}
	b.clock = b.start.Add(time.Hour)
	for range 3 {
		b.round()
	}
	if left := len(b.sp.Entries()); left != 0 {
		t.Fatalf("%d waiting after the hour", left)
	}
}

func (b *bench) targetsAsked() []struct{} {
	b.targets.mu.Lock()
	defer b.targets.mu.Unlock()
	return make([]struct{}, b.targets.asked)
}

// An erasure while its forward is being sent: nothing comes back and nobody is told of a forward that is gone.
func TestAnErasureDuringATry(t *testing.T) {
	hold := make(chan struct{})
	b := newBench(t, func(m *fakeMX) { m.hold = hold; m.answers["END"] = "451 later" })
	b.queue(t, nil)
	b.dispatch(context.Background())
	for deadline := time.Now().Add(10 * time.Second); len(b.targetsAsked()) == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	for deadline := time.Now().Add(10 * time.Second); b.dataSeen() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if n, err := b.sp.RemoveStore("st-tenant", "st-support"); n != 1 || err != nil {
		t.Fatalf("erased %d, %v", n, err)
	}
	close(hold)
	b.wg.Wait()
	if ev := b.tell.take(); ev != "" || len(b.sp.Entries()) != 0 {
		t.Fatalf("%s; %d waiting", ev, len(b.sp.Entries()))
	}
}

func (b *bench) dataSeen() int {
	b.mx.mu.Lock()
	defer b.mx.mu.Unlock()
	n := 0
	for _, c := range b.mx.commands {
		if c == "DATA" {
			n++
		}
	}
	return n
}

// Run sends what is queued while it runs, and a stop in the middle of a try is not a try.
func TestRunAndStop(t *testing.T) {
	hold := make(chan struct{})
	b := newBench(t, func(m *fakeMX) { m.hold = hold })
	b.Worker.now = time.Now
	b.clock = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.Run(ctx) }()
	b.queue(t, nil)
	for deadline := time.Now().Add(10 * time.Second); b.dataSeen() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run does not stop")
	}
	close(hold)
	if e := b.sp.Entries(); len(e) != 1 || e[0].Attempts != 0 || b.tell.take() != "" {
		t.Fatalf("after the stop: %+v", e)
	}
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() { defer close(done); b.Run(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); len(b.sp.Entries()) > 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if ev := b.tell.take(); ev != "sent 250 after 1" {
		t.Fatal(ev)
	}
}
