// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// refusedErr is the source's own failure about one message, as Graph's 500.
type refusedErr struct{}

func (refusedErr) Error() string { return "the source answered status 500" }
func (refusedErr) Refused() bool { return true }

// refusing is a source that refuses some messages, or all of them while its listings still work.
type refusing struct {
	*fakeSource
	ids   map[string]bool
	all   bool
	asked []string
}

func (s *refusing) Open(ctx context.Context, f Folder, m Message) (io.ReadCloser, error) {
	s.asked = append(s.asked, m.ID)
	if s.all || s.ids[m.ID] {
		return nil, refusedErr{}
	}
	return s.fakeSource.Open(ctx, f, m)
}

func refuse(ids ...string) *refusing {
	s := &refusing{fakeSource: exchangeLike(), ids: map[string]bool{}}
	for _, id := range ids {
		s.ids[id] = true
	}
	return s
}

func runs(t *testing.T, e *Engine, src Source) (Progress, error) {
	t.Helper()
	j := job(src)
	j.CatchUp = true // as the Runner runs every import
	return e.Run(ctx, j)
}

// #1133: a message the source refuses for ever is left out at the third run, and the import finishes with everything
// else in the mailbox once. The second and third runs import nothing, so the count cannot rest on that.
func TestAMessageRefusedInThreeRunsIsLeftOut(t *testing.T) {
	st := newStore(t)
	src := refuse("in-2")
	src.add("AAMk-inbox", Message{ID: "in-4"}) // on the page after the refused one's
	r := &fakeReporter{}
	logs := &bytes.Buffer{}
	e, err := New(st, r, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 2; n++ {
		p, err := runs(t, e, src)
		if !errors.Is(err, ErrIncomplete) || p.State != StateRunning || p.Errors != 1 || p.Messages != 10 || p.FoldersDone != 9 {
			t.Fatalf("run %d: %+v %v", n, p, err)
		}
	}
	p, err := runs(t, e, src)
	if err != nil || p.State != StateFinished || p.Errors != 1 || p.Messages != 12 || p.FoldersDone != 10 || total(t, st) != 12 {
		t.Fatalf("%+v %v, %d stored", p, err, total(t, st))
	}
	if p.LastError != "the source would not give 1 message, asked for in 3 runs; it was left out" || r.last() != p {
		t.Fatalf("%+v, reported %+v", p, r.last())
	}
	if s := logs.String(); strings.Contains(s, "in-2") || strings.Contains(s, "Inbox") || !strings.Contains(s, "received=2024-05-06T08:08:09") {
		t.Errorf("the log: %s", s)
	}
	// a repeat asks for nothing again and stores nothing twice, and still says what was left out
	src.asked = nil
	p, err = runs(t, e, src)
	if err != nil || p.State != StateFinished || p.Errors != 1 || p.Messages != 12 || len(src.asked) != 0 || total(t, st) != 12 || !strings.Contains(p.LastError, "left out") {
		t.Fatalf("%+v %v, asked %v, %d stored", p, err, src.asked, total(t, st))
	}
}

// The source refuses every message while its listings work, in more runs than a message gets: none counts, whether
// the trouble starts with the import or in its middle, and once the source is well everything comes over.
func TestASourceThatIsDownLeavesNothingOut(t *testing.T) {
	for name, before := range map[string]bool{"from the start": false, "after some mail": true} {
		st := newStore(t)
		e, _ := newEngine(t, st)
		src := refuse()
		want := 12
		if before {
			if _, err := runs(t, e, src); err != nil {
				t.Fatal(err)
			}
			src.add("AAMk-inbox", Message{ID: "in-4"})
			src.add("AAMk-sent", Message{ID: "sent-2"})
			want = 14
		}
		src.all = true
		for n := 1; n <= MaxRefusals+2; n++ {
			src.asked = nil
			p, err := runs(t, e, src)
			if !errors.Is(err, ErrIncomplete) || p.State != StateRunning {
				t.Fatalf("%s, run %d: %+v %v", name, n, p, err)
			}
			// the source is not asked for a known message once more after every refusal
			if len(src.asked) > 12+maxWitnesses {
				t.Errorf("%s, run %d: asked %d times", name, n, len(src.asked))
			}
		}
		src.all = false
		p, err := runs(t, e, src)
		if err != nil || p.State != StateFinished || p.Errors != 0 || p.Messages != int64(want) || total(t, st) != want || p.LastError != "" {
			t.Fatalf("%s: %+v %v, %d stored", name, p, err, total(t, st))
		}
	}
}

// The count is in the ledger: a restart of mk-mail (a new engine and Runner) goes on counting.
func TestRefusalsSurviveARestart(t *testing.T) {
	src := refuse("in-2")
	r, rep, q, c, _ := newRunner(t, src, nil)
	for range 2 {
		r.tickWait(ctx)
		c.add(time.Hour)
	}
	if last := rep.last(); last.State != StateRunning || last.Errors != 1 {
		t.Fatalf("%+v", last)
	}
	e2, rep2 := newEngine(t, r.engine.store)
	r2, err := NewRunner(e2, q, func(context.Context, Queued) (Source, error) { return src, nil }, quiet())
	if err != nil {
		t.Fatal(err)
	}
	r2.tickWait(ctx)
	if last := rep2.last(); last.State != StateFinished || last.Errors != 1 || last.Messages != 11 {
		t.Fatalf("%+v", last)
	}
}

// A message the source gives again after two refusals comes over, and one listed twice in a run counts once.
func TestARefusedMessageThatIsGivenAgain(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := refuse("in-2")
	src.pageSize = 10
	src.messages["AAMk-inbox"] = append(src.messages["AAMk-inbox"], src.messages["AAMk-inbox"][1], src.messages["AAMk-inbox"][1])
	for range 2 {
		if p, err := runs(t, e, src); !errors.Is(err, ErrIncomplete) || p.Messages != 11 {
			t.Fatalf("%+v %v", p, err)
		}
	}
	src.ids = nil
	p, err := runs(t, e, src)
	if err != nil || p.State != StateFinished || p.Errors != 0 || p.Messages != 12 || total(t, st) != 12 || p.LastError != "" {
		t.Fatalf("%+v %v, %d stored", p, err, total(t, st))
	}
}

// What the source is asked for after a refusal: a message that is gone since says nothing, one that is refused too is
// not the source being down, and a source that cannot be reached is; with no message to ask for, nothing counts.
func TestTheSourceIsAskedForAMessageItGave(t *testing.T) {
	count := func(st *store.Store, id string) int {
		l, err := openLedger(st, mb, origin)
		if err != nil {
			t.Fatal(err)
		}
		return l.refused[blobID(mb, origin, id)]
	}
	for _, c := range []struct {
		name string
		mend func(*refusing)
		want int
	}{
		{"given", func(*refusing) {}, 1},
		{"the first gone", func(s *refusing) { s.goneOpen["in-1"] = true }, 1},
		{"the first refused too", func(s *refusing) { s.ids["in-1"] = true }, 1},
		{"not reached", func(s *refusing) {
			for id := range s.bodies {
				s.failOpen[id] = true
			}
		}, 0},
		{"all gone", func(s *refusing) {
			for id := range s.bodies {
				s.goneOpen[id] = true
			}
		}, 0},
	} {
		st := newStore(t)
		e, _ := newEngine(t, st)
		src := refuse()
		if _, err := runs(t, e, src); err != nil {
			t.Fatal(err)
		}
		src.add("AAMk-inbox", Message{ID: "new"})
		src.ids["new"] = true
		c.mend(src)
		if _, err := runs(t, e, src); !errors.Is(err, ErrIncomplete) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if n := count(st, "new"); n != c.want {
			t.Errorf("%s: counted %d, want %d", c.name, n, c.want)
		}
	}

	// the only message of the source: nothing to compare with, so it is never left out
	st := newStore(t)
	e, _ := newEngine(t, st)
	only := &refusing{fakeSource: newFake(), ids: map[string]bool{"one": true}}
	only.folder("i", "", "Inbox", KindInbox)
	only.add("i", Message{ID: "one"})
	for range MaxRefusals + 1 {
		if _, err := runs(t, e, only); !errors.Is(err, ErrIncomplete) {
			t.Fatal(err)
		}
	}
	if n := count(st, "one"); n != 0 {
		t.Errorf("counted %d", n)
	}
}

// A sign-in revoked while the source is asked for a known message ends the run as it does anywhere else.
type revokedAfterRefusal struct{ *refusing }

func (s revokedAfterRefusal) Open(ctx context.Context, f Folder, m Message) (io.ReadCloser, error) {
	if m.ID == "new" {
		return nil, refusedErr{}
	}
	return nil, revokedErr{}
}

func TestARevokedSignInWhileAskingEndsTheRun(t *testing.T) {
	e, _ := newEngine(t, newStore(t))
	src := refuse()
	if _, err := runs(t, e, src); err != nil {
		t.Fatal(err)
	}
	src.add("AAMk-inbox", Message{ID: "new"})
	if _, err := runs(t, e, revokedAfterRefusal{src}); FatalReason(err) != "sign_in_revoked" {
		t.Fatal(err)
	}
}

func TestLedgerRefusals(t *testing.T) {
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	line := func(s string) string { return s + "\n" }
	ref, skip := line(`{"r":"`+a+`"}`), line(`{"x":"`+a+`"}`)
	for _, c := range []struct {
		data    string
		refused int
		skipped int
		gaveUp  int
	}{
		{ref, 1, 0, 0},
		{ref + ref + ref + skip, 3, 1, 1},
		{skip, 0, 1, 0},       // gone, or too large: not refused
		{ref + skip, 1, 1, 0}, // refused once, then gone
	} {
		var l ledger
		if err := l.load([]byte(c.data)); err != nil {
			t.Fatal(err)
		}
		if l.refused[a] != c.refused || l.skipped != c.skipped || l.gaveUp() != c.gaveUp || l.gave(a) {
			t.Errorf("%q: %+v", c.data, l.refused)
		}
	}
	for _, bad := range []string{`{"r":"short"}`, `{"r":"` + a + `","x":"` + b + `"}`, `{"r":"` + a + `","n":1}`, `{"r":"` + a + `","k":[]}`} {
		var l ledger
		if err := l.load([]byte(line(bad))); !errors.Is(err, ErrLedgerDamaged) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if got := refusedWhy(5); !strings.Contains(got, "5 messages") || refusedWhy(0) != "" {
		t.Errorf("%q, %q", got, refusedWhy(0))
	}
}
