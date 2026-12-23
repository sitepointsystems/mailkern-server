// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeQueue struct {
	mu     sync.Mutex
	queued []Queued
	fail   bool
}

func (q *fakeQueue) Runnable(context.Context) ([]Queued, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.fail {
		return nil, errors.New("the control plane cannot be reached")
	}
	return append([]Queued(nil), q.queued...), nil
}

type revokedErr struct{}

func (revokedErr) Error() string       { return "the sign-in is no longer valid" }
func (revokedErr) FatalReason() string { return "sign_in_revoked" }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newRunner(t *testing.T, src Source, openErr error) (*Runner, *fakeReporter, *fakeQueue, *clock, *int) {
	t.Helper()
	st := newStore(t)
	e, rep := newEngine(t, st)
	q := &fakeQueue{queued: []Queued{{ID: "mim_TEST", Source: "microsoft_365", Mailbox: mb, Account: "Person@Source.Example"}}}
	opened := 0
	r, err := NewRunner(e, q, func(_ context.Context, got Queued) (Source, error) {
		opened++
		if got.ID != "mim_TEST" {
			t.Errorf("opened %+v", got)
		}
		return src, openErr
	}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: t0}
	r.Now, r.MaxAttempts, r.BaseDelay, r.MaxDelay = c.now, 3, time.Minute, 90*time.Second
	return r, rep, q, c, &opened
}

func (r *Runner) tickWait(ctx context.Context) {
	r.Tick(ctx)
	r.Wait()
}

func TestRunnerRunsAnImportToItsEnd(t *testing.T) {
	src := exchangeLike()
	r, rep, _, _, opened := newRunner(t, src, nil)
	r.tickWait(ctx)
	if *opened != 1 || rep.last().State != StateFinished || rep.last().Messages != 12 {
		t.Fatalf("%d %+v", *opened, rep.last())
	}
	if len(r.tries) != 0 {
		t.Fatal(r.tries)
	}
	// the origin is the source and the account, so a second import of the account stores nothing twice
	if got := Origin(Queued{ID: "mim_X", Source: "microsoft_365", Account: " Person@Source.Example"}); got != "microsoft365:person@source.example" {
		t.Fatal(got)
	}
	if got := Origin(Queued{ID: "mim_X", Source: "microsoft_365"}); got != "microsoft365:import:mim_X" {
		t.Fatal(got)
	}
	// a shared mailbox's is the mailbox, whoever signed in, and never an account's of the same address (#1855)
	for _, who := range []string{"", "one@source.example", "support@source.example"} {
		if got := Origin(Queued{ID: "mim_X", Source: "microsoft_365", Account: who, SharedMailbox: "Support@source.example"}); got != "microsoft365:shared:support@source.example" {
			t.Fatal(got)
		}
	}
}

// A run that keeps leaving messages behind is tried again after a backoff, and after MaxAttempts ended as failed:
// a folder that stays full does not repeat for ever.
func TestRunnerBacksOffAndGivesUp(t *testing.T) {
	src := exchangeLike()
	src.failOpen["in-2"] = true
	r, rep, _, c, opened := newRunner(t, src, nil)
	r.tickWait(ctx)
	if *opened != 1 || rep.last().State != StateRunning || r.tries["mim_TEST"].n != 1 {
		t.Fatalf("%d %+v", *opened, rep.last())
	}
	r.tickWait(ctx) // not due yet
	c.add(59 * time.Second)
	r.tickWait(ctx)
	if *opened != 1 {
		t.Fatalf("ran again before its backoff: %d", *opened)
	}
	c.add(time.Second)
	r.tickWait(ctx)
	if *opened != 2 || r.tries["mim_TEST"].n != 2 || !r.tries["mim_TEST"].next.Equal(c.now().Add(90*time.Second)) {
		t.Fatalf("%d %+v", *opened, r.tries["mim_TEST"])
	}
	c.add(90 * time.Second)
	r.tickWait(ctx)
	last := rep.last()
	if *opened != 3 || last.State != StateFailed || last.Reason != ReasonIncomplete || last.Messages != 10 || last.LastError == "" {
		t.Fatalf("%d %+v", *opened, last)
	}
	if len(r.tries) != 0 {
		t.Fatal(r.tries)
	}
}

// A source that cannot be reached is tried again the same way, and ended as source_unavailable.
func TestRunnerGivesUpOnASourceThatCannotBeRead(t *testing.T) {
	src := exchangeLike()
	src.foldersOK = false
	r, rep, _, c, _ := newRunner(t, src, nil)
	for range 3 {
		r.tickWait(ctx)
		c.add(time.Hour)
	}
	if last := rep.last(); last.State != StateFailed || last.Reason != ReasonSourceUnavailable {
		t.Fatalf("%+v", last)
	}
}

// A paused or cancelled import leaves the queue: its tries are forgotten, so a resume starts again from the first.
func TestRunnerForgetsAnImportThatLeftTheQueue(t *testing.T) {
	src := exchangeLike()
	src.failOpen["in-2"] = true
	r, _, q, c, opened := newRunner(t, src, nil)
	r.tickWait(ctx)
	r.tickWait(ctx)
	q.mu.Lock()
	saved := q.queued
	q.queued = nil
	q.mu.Unlock()
	r.tickWait(ctx)
	if len(r.tries) != 0 {
		t.Fatal(r.tries)
	}
	q.mu.Lock()
	q.queued = saved
	q.mu.Unlock()
	r.tickWait(ctx)
	if *opened != 2 {
		t.Fatalf("%d", *opened)
	}
	// a queue that cannot be read starts nothing
	q.mu.Lock()
	q.fail = true
	q.mu.Unlock()
	c.add(time.Hour)
	r.tickWait(ctx)
	if *opened != 2 {
		t.Fatalf("%d", *opened)
	}
}

// A Fatal error ends the import at once, whether the opener or the source gives it.
func TestRunnerEndsAnImportOnAFatalError(t *testing.T) {
	r, rep, _, _, _ := newRunner(t, nil, revokedErr{})
	r.tickWait(ctx)
	if last := rep.last(); last.State != StateFailed || last.Reason != "sign_in_revoked" {
		t.Fatalf("%+v", last)
	}
	src := exchangeLike()
	r2, rep2, _, _, _ := newRunner(t, fatalOpen{src}, nil)
	r2.tickWait(ctx)
	last := rep2.last()
	if last.State != StateFailed || last.Reason != "sign_in_revoked" || src.opened != nil {
		t.Fatalf("%+v %v", last, src.opened)
	}
}

// closing is a source over a connection: the Runner closes it after its run.
type closing struct {
	*fakeSource
	closed int
}

func (c *closing) Close() error {
	c.closed++
	return nil
}

func TestRunnerClosesASourceAfterItsRun(t *testing.T) {
	src := &closing{fakeSource: exchangeLike()}
	r, rep, _, _, _ := newRunner(t, src, nil)
	r.tickWait(ctx)
	if src.closed != 1 || rep.last().State != StateFinished {
		t.Fatalf("closed %d times, %+v", src.closed, rep.last())
	}
	src = &closing{fakeSource: exchangeLike()}
	src.foldersOK = false
	r, _, _, _, _ = newRunner(t, src, nil)
	r.tickWait(ctx)
	if src.closed != 1 {
		t.Fatalf("a run that stopped for an error: closed %d times", src.closed)
	}
}

func TestRunnerSaysWhyAnImportEnded(t *testing.T) {
	for reason, word := range map[string]string{"sign_in_refused": "user name and password", "certificate_refused": "certificate",
		"tls_unavailable": "TLS", "address_refused": "internet", "sign_in_revoked": "sign in again"} {
		if !strings.Contains(fatalWhy(reason), word) {
			t.Errorf("%s: %q", reason, fatalWhy(reason))
		}
	}
}

// fatalOpen is a source whose sign-in is revoked before the first message.
type fatalOpen struct{ *fakeSource }

func (fatalOpen) Open(context.Context, Folder, Message) (io.ReadCloser, error) {
	return nil, revokedErr{}
}
