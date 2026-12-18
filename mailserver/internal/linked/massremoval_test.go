// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// More than half of the mail gone on one side at once is not carried out on the other (#1105 for mail gone here). The
// pulls and syncs are run one by one, without the worker, so each removal is one round's.

type steps struct {
	t           *testing.T
	here, there side
	b           *between
	logs        *syncBuffer
	p           *Puller
	src         *imap.Source
	sy          *syncer
}

// newSteps pulls and syncs an account with n messages in its INBOX, the first twice of them in a second folder too.
func newSteps(t *testing.T, n, twice int) *steps {
	t.Helper()
	other := newOtherServer(t)
	for i := range n {
		id := fmt.Sprintf("m%03d@example.org", i)
		other.add(t, "INBOX", id, id, time.Now().UTC().Add(-time.Hour))
		if i < twice {
			other.add(t, "Second", id, id, time.Now().UTC().Add(-time.Hour))
		}
	}
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	s := &steps{t: t, here: side{t, target, linkedMB}, there: side{t, other.st, mb}, b: &between{}, logs: &syncBuffer{}}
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
	s.restart()
	s.sync()
	if got := s.here.count("Inbox"); got != n {
		t.Fatalf("%d messages pulled, want %d", got, n)
	}
	return s
}

// restart forgets what the syncer holds in memory, as a new start of mk-mail does.
func (s *steps) restart() {
	s.t.Helper()
	s.p.forgetState(linkedAccount())
	sy, err := s.p.newSyncer(linkedAccount(), s.src)
	if err != nil {
		s.t.Fatal(err)
	}
	s.sy = sy
}

func (s *steps) sync() {
	s.t.Helper()
	a := linkedAccount()
	if _, err := s.p.engine.Run(context.Background(), migrate.Job{ID: a.ID, Mailbox: a.Store, Origin: Origin(a), Source: s.src, CatchUp: true, Dedupe: true}); err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.sy.run(context.Background()); err != nil {
		s.t.Fatal(err)
	}
}

// written is how many commands that change something the other server was sent.
func (s *steps) written() int {
	n := 0
	for _, c := range []string{"STORE", "MOVE", "COPY", "EXPUNGE", "APPEND", "CREATE"} {
		n += s.b.count(c)
	}
	return n
}

func (s side) count(folder string) int {
	s.t.Helper()
	h := s.handle()
	f, ok := h.FolderByName(folder)
	if !ok {
		return 0
	}
	msgs, err := h.Messages(f.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	return len(msgs)
}

// removeFirst removes the first n messages of the Inbox at once.
func (s side) removeFirst(n int) {
	s.t.Helper()
	h := s.handle()
	f, ok := h.FolderByName("Inbox")
	if !ok {
		s.t.Fatal("no Inbox")
	}
	msgs, err := h.Messages(f.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	slices.SortFunc(msgs, func(a, b store.Message) int { return int(a.UID) - int(b.UID) })
	uids := make([]uint32, n)
	for i := range uids {
		uids[i] = msgs[i].UID
	}
	if _, err := h.Expunge(f.ID, uids); err != nil {
		s.t.Fatal(err)
	}
}

const goneHere = "more than half of the mail is gone here"

func TestMostOfTheMailGoneHereAtOnceStaysAtTheOtherServer(t *testing.T) {
	t.Parallel()
	s := newSteps(t, 200, 0)
	before := s.written()
	s.here.removeFirst(150)
	s.sync()
	s.sync()
	s.restart()
	s.sync()
	if in, bin, w := s.there.count("Inbox"), s.there.count("Trash"), s.written()-before; in != 200 || bin != 0 || w != 0 {
		t.Errorf("there: %d in the Inbox, %d in the Trash, %d commands that write; want 200, 0, 0", in, bin, w)
	}
	if got := s.here.count("Inbox"); got != 50 {
		t.Errorf("%d messages here, want the 50 left", got)
	}
	if l := s.logs.String(); strings.Count(l, goneHere) != 1 || !strings.Contains(l, "messages=150 of=200") {
		t.Errorf("want one warning with the counts: %s", l)
	}

	// the account is not blocked: what a person deletes here next goes there
	s.here.removeFirst(30)
	s.sync()
	if in, bin := s.there.count("Inbox"), s.there.count("Trash"); in != 170 || bin != 30 {
		t.Errorf("after the next removal: %d in the Inbox there, %d in the Trash; want 170, 30", in, bin)
	}
}

func TestARemovalHereWithinTheLimitIsCarriedOut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                 string
		held, twice, removed int
	}{
		{"a quarter", 200, 0, 50},
		{"half", 200, 0, 100},
		{"most of a small account", 110, 0, 99},
		{"messages in two folders count once", 110, 60, 60},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSteps(t, c.held, c.twice)
			s.here.removeFirst(c.removed)
			s.sync()
			if in, bin := s.there.count("Inbox"), s.there.count("Trash"); in != c.held-c.removed || bin != c.removed+c.twice {
				t.Errorf("there: %d in the Inbox, %d in the Trash; want %d, %d", in, bin, c.held-c.removed, c.removed+c.twice)
			}
			if strings.Contains(s.logs.String(), goneHere) {
				t.Errorf("a warning: %s", s.logs.String())
			}
		})
	}
}

func TestMostOfTheMailGoneThereAtOnceStaysHere(t *testing.T) {
	t.Parallel()
	s := newSteps(t, 200, 0)
	s.there.removeFirst(150)
	s.sync()
	s.sync() // missed twice is gone
	s.sync()
	if got := s.here.count("Inbox"); got != 200 {
		t.Errorf("%d messages here, want 200", got)
	}
	if l := s.logs.String(); !strings.Contains(l, "gone at the other server; the copies here stay") || strings.Contains(l, goneHere) {
		t.Errorf("log: %s", l)
	}
}
