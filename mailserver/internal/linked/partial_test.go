// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The partial sync during a pull, where it could do harm (#1318, the review of #1155 S1): a message removed here goes
// to the other server's Trash and never away for good until a sync after a whole pull; a message not pulled yet is
// never touched there; the limit on mail gone here at once holds in a partial round too. And a sync during the pull
// that fails does not stop the pull; only a fatal one does.
//
// The pull is run without the worker and the sync is called from inside it (Job.Between), so "during the pull" is
// certain: no clock decides it.

type partialRun struct {
	t           *testing.T
	here, there side
	b           *between
	logs        *syncBuffer
	p           *Puller
	src         *imap.Source
	sy          *syncer
}

// newPartialRun is an account whose other server holds what fill puts there; nothing is pulled yet.
func newPartialRun(t *testing.T, fill func(o *otherServer)) *partialRun {
	t.Helper()
	other := newOtherServer(t)
	fill(other)
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	s := &partialRun{t: t, here: side{t, target, linkedMB}, there: side{t, other.st, mb}, b: &between{}, logs: &syncBuffer{}}
	s.p = newPuller(t, &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}, target, s.b.start(t, other.opts))
	s.p.log = slog.New(slog.NewTextHandler(s.logs, nil))
	s.p.ScanEvery = 0
	s.p.Refresh(context.Background()) // lists the account; without a Tick no worker starts
	acct := linkedAccount().IMAP
	acct.Password = pass
	if s.src, err = imap.New(acct, s.p.IMAP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.src.Close() })
	if s.sy, err = s.p.newSyncer(linkedAccount(), s.src); err != nil {
		t.Fatal(err)
	}
	return s
}

// pull runs a pull to its end; between is called after each of its pages, the page stored.
func (s *partialRun) pull(between func(ctx context.Context)) {
	s.t.Helper()
	a := linkedAccount()
	job := migrate.Job{ID: a.ID, Mailbox: a.Store, Origin: Origin(a), Source: s.src, CatchUp: true, Dedupe: true}
	if between != nil {
		job.Between = func(ctx context.Context) error { between(ctx); return nil }
	}
	if p, err := s.p.engine.Run(context.Background(), job); err != nil || p.State != migrate.StateFinished {
		s.t.Fatalf("the pull: %v %+v", err, p)
	}
}

// during is a sync during the pull, as the worker runs it there.
func (s *partialRun) during(ctx context.Context) {
	s.t.Helper()
	if _, err := s.sy.sync(ctx, true); err != nil {
		s.t.Fatalf("the sync during the pull: %v", err)
	}
}

// whole is the sync after a pull that listed every folder.
func (s *partialRun) whole() {
	s.t.Helper()
	if _, err := s.sy.run(context.Background()); err != nil {
		s.t.Fatalf("the sync after the pull: %v", err)
	}
}

// removals is how many commands that take a message away for good the other server was sent.
func (s *partialRun) removals() int { return s.b.count("EXPUNGE") }

// written is how many commands that change something the other server was sent.
func (s *partialRun) written() int { return (&steps{b: s.b}).written() }

func TestARemovalHereDuringThePullGoesToTheTrashThereAndNeverForGood(t *testing.T) {
	const big = 250
	s := newPartialRun(t, func(o *otherServer) {
		for _, subject := range []string{"keep 1", "keep 2", "remove here"} {
			o.add(t, "INBOX", subject, strings.ReplaceAll(subject, " ", "-")+"@example.org", time.Now().UTC().Add(-time.Hour))
		}
		o.add(t, "Trash", "binned", "binned@example.org", time.Now().UTC().Add(-time.Hour))
		o.bulk(t, "Big", "big", big)
	})
	var afterInbox, afterTrash bool
	s.pull(func(ctx context.Context) {
		switch {
		case !afterInbox && s.here.in("Inbox", "remove here"):
			// the Inbox is here; Big and the Trash are not pulled yet
			afterInbox = true
			if n := count(t, s.here.st, s.here.mb); n != 3 {
				t.Fatalf("%d messages here after the Inbox's page, want its 3", n)
			}
			before := s.removals()
			s.here.remove("remove here")
			s.during(ctx)
			if !s.there.in("Trash", "remove here") {
				t.Errorf("a message removed here during the pull is not in the Trash there: %v", s.there.all()["remove here"])
			}
			if s.removals() != before {
				t.Error("a sync during the pull took a message away for good there")
			}
			// what is not pulled yet is not known here, so nothing is done to it there
			if n := s.there.count("Big"); n != big {
				t.Errorf("%d messages in Big there, want all %d: a message not pulled yet was touched", n, big)
			}
			if !s.there.in("Inbox", "keep 1") || !s.there.in("Inbox", "keep 2") || !s.there.in("Trash", "binned") {
				t.Error("a message nobody removed is gone there")
			}
		case afterInbox && !afterTrash && s.here.in("Trash", "binned"):
			// the Trash is pulled; the pull has not ended, so the sync is partial still
			afterTrash = true
			before := s.removals()
			s.here.remove("binned") // removed from the Trash here: for good there, but not before a whole sync
			s.during(ctx)
			if s.removals() != before || !s.there.in("Trash", "binned") {
				t.Errorf("a removal for good was carried out there during the pull (%d removals, there: %v)", s.removals()-before, s.there.all()["binned"])
			}
		}
	})
	if !afterInbox || !afterTrash {
		t.Fatalf("the pull's pages were not seen: after the Inbox %v, after the Trash %v", afterInbox, afterTrash)
	}
	if n := s.there.count("Big"); n != big {
		t.Errorf("%d messages in Big there after the pull, want %d", n, big)
	}

	// after a pull that listed every folder, the whole sync carries it out
	s.whole()
	if list := s.there.all()["binned"]; len(list) != 0 {
		t.Errorf("a message removed from the Trash here is still there after the whole sync: %v", list)
	}
	if !s.there.in("Trash", "remove here") || !s.there.in("Inbox", "keep 1") || !s.there.in("Inbox", "keep 2") || s.there.count("Big") != big {
		t.Error("the whole sync removed more than the message removed from the Trash")
	}
}

func TestTheLimitOnMailGoneHereHoldsInASyncDuringThePull(t *testing.T) {
	const inbox, big = 200, 250
	s := newPartialRun(t, func(o *otherServer) {
		for i := range inbox {
			id := fmt.Sprintf("m%03d@example.org", i)
			o.add(t, "INBOX", id, id, time.Now().UTC().Add(-time.Hour))
		}
		o.bulk(t, "Big", "big", big)
	})
	done := false
	s.pull(func(ctx context.Context) {
		if done || s.here.count("Inbox") != inbox {
			return
		}
		done = true // the Inbox's two pages are here; Big is not
		before := s.written()
		s.here.removeFirst(150) // more than half of the 200 here, and at least 100
		s.during(ctx)
		if in, bin, w := s.there.count("Inbox"), s.there.count("Trash"), s.written()-before; in != inbox || bin != 0 || w != 0 {
			t.Errorf("there during the pull: %d in the Inbox, %d in the Trash, %d commands that write; want %d, 0, 0", in, bin, w, inbox)
		}
		if !strings.Contains(s.logs.String(), goneHere) {
			t.Error("no warning of the mail gone here")
		}
	})
	if !done {
		t.Fatal("the pull never had the whole Inbox here")
	}
	before := s.written()
	s.whole()
	if in, bin, w := s.there.count("Inbox"), s.there.count("Trash"), s.written()-before; in != inbox || bin != 0 || w != 0 {
		t.Errorf("there after the pull: %d in the Inbox, %d in the Trash, %d commands that write; want %d, 0, 0", in, bin, w, inbox)
	}
	if n := s.there.count("Big"); n != big {
		t.Errorf("%d messages in Big there, want %d", n, big)
	}
}

// fatal is an error the pull cannot go past, as a refused sign-in is.
type fatal string

func (f fatal) Error() string       { return "fatal: " + string(f) }
func (f fatal) FatalReason() string { return string(f) }

// failingPair is a worker whose every sync during the pull fails with err, over an Inbox and a large folder.
func failingPair(t *testing.T, big int, err error) (here side, ctl *fakeControl, logs *syncBuffer) {
	t.Helper()
	other := newOtherServer(t)
	other.bulk(t, "INBOX", "inbox", duringInbox)
	other.bulk(t, "Big", "big", big)
	target, e := store.New(t.TempDir(), quiet())
	if e != nil {
		t.Fatal(e)
	}
	ctl = &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPuller(t, ctl, target, other.opts)
	logs = &syncBuffer{}
	p.log = slog.New(slog.NewTextHandler(logs, nil))
	p.SyncAgain, p.SyncDuring = time.Second, 0
	p.MaxDelay = time.Hour // as in production: a pull that stops waits 1 s, 2 s, 4 s ... before the next
	p.duringHook = func(context.Context) error { return err }
	t.Cleanup(func() { cancel(); p.Wait() })
	p.Tick(ctx)
	return side{t, target, linkedMB}, ctl, logs
}

func TestAFailingSyncDuringThePullDoesNotStopThePull(t *testing.T) {
	const big = 600 // seven pages: a pull that stopped at each would wait a minute or more between them
	here, ctl, logs := failingPair(t, big, errors.New("a malformed FETCH answer"))
	eventually(t, "the whole pull, past the failing syncs", func() bool { return count(t, here.st, here.mb) == duringInbox+big })
	if !strings.Contains(logs.String(), "a sync during the pull failed; the pull goes on") {
		t.Error("the failing sync was not logged")
	}
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("the account was paused: %v", r)
	}
}

func TestAFatalErrorInASyncDuringThePullPausesTheAccount(t *testing.T) {
	t.Parallel()
	here, ctl, _ := failingPair(t, 300, fatal("auth_failed"))
	eventually(t, "the account paused", func() bool { return len(ctl.reported()) > 0 })
	if r := ctl.reported(); r[0] != "auth_failed" {
		t.Errorf("paused with %v, want auth_failed", r)
	}
	if n := count(t, here.st, here.mb); n >= duringInbox+300 {
		t.Errorf("the pull went on to its end (%d messages) past a fatal error", n)
	}
}
