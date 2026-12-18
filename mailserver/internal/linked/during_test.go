// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The sync while a long first pull is under way (#1155, slice S1): with the plan's 5,000 messages a change at either
// side travels before the pull has ended; a message gone at the other server is removed here only once every folder
// has been listed; and a restart half-way through loses nothing and stores nothing twice. The last two take fewer
// messages: what they show does not need more, and a pull of 5,000 takes minutes.
//
// None of them races a clock (#1318): a pacer holds the pull between two of its pages, where the sync during it runs,
// and lets it on one page at a time. "While the pull is under way" is then a fact of the test, on a fast machine or a
// slow one.

// pacer holds a pull between two of its pages (Puller.duringHook): step lets it on to the next one, after the sync
// there; free lets it run to the end.
type pacer struct {
	steps chan struct{}
	once  sync.Once
}

func newPacer() *pacer { return &pacer{steps: make(chan struct{})} }

func (pc *pacer) hold(ctx context.Context) error {
	select {
	case <-pc.steps:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// step lets the pull, held between two pages, run the sync there and go on to the next page, where it is held again.
func (pc *pacer) step(t *testing.T) {
	t.Helper()
	select {
	case pc.steps <- struct{}{}:
	case <-time.After(time.Minute):
		t.Fatal("the pull did not get to its next page within a minute")
	}
}

func (pc *pacer) free() { pc.once.Do(func() { close(pc.steps) }) }

const (
	duringInbox = 20
	duringBig   = 4980 // with the Inbox, the 5,000 messages of the plan's fake mailbox
)

// eventuallyWithin is eventually with a deadline of its own: a pull of thousands of messages takes longer than 20 s.
func eventuallyWithin(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not within %s: %s", d, what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// bulk puts n messages into a folder there, one handle for all of them.
func (o *otherServer) bulk(t *testing.T, folder, prefix string, n int) {
	t.Helper()
	h, err := o.st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := h.FolderByName(folder)
	if !ok {
		if f, err = h.CreateFolder(folder); err != nil {
			t.Fatal(err)
		}
	}
	date := time.Now().UTC().Add(-time.Hour)
	for i := 1; i <= n; i++ {
		subject := fmt.Sprintf("%s %d", prefix, i)
		raw := "From: sender@example.org\r\nTo: " + user + "\r\nMessage-ID: <" + strings.ReplaceAll(subject, " ", "-") + "@example.org>\r\nSubject: " +
			subject + "\r\n\r\nThe text of " + subject + ".\r\n"
		if _, err := h.Append(f.ID, strings.NewReader(raw), date, 0, nil); err != nil {
			t.Fatal(err)
		}
	}
}

// count is how many messages a store mailbox holds, in all of its folders.
func count(t *testing.T, st *store.Store, box store.Mailbox) int {
	t.Helper()
	h, err := st.Open(box)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range h.Folders() {
		msgs, err := h.Messages(f.ID)
		if err == nil {
			n += len(msgs)
		}
	}
	return n
}

// duringPair is the other server with a small Inbox and one large folder of big messages; start starts a worker, which
// begins with the first pull.
func duringPair(t *testing.T, big int) (here, there side, other *otherServer, ctl *fakeControl, start func(pc *pacer) (*Puller, context.CancelFunc)) {
	t.Helper()
	other = newOtherServer(t)
	began := time.Now()
	other.bulk(t, "INBOX", "inbox", duringInbox)
	other.bulk(t, "Big", "big", big)
	t.Logf("%d messages there in %s", duringInbox+big, time.Since(began).Round(time.Millisecond))
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl = &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	start = func(pc *pacer) (*Puller, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		p := newPuller(t, ctl, target, other.opts)
		p.ScanEvery = 100 * time.Millisecond       // our own server tells nothing of changed flags
		p.SyncAgain, p.SyncDuring = time.Second, 0 // a sync between every two pages
		if pc != nil {
			p.duringHook = pc.hold
		}
		t.Cleanup(func() { cancel(); p.Wait() })
		p.Tick(ctx)
		return p, cancel
	}
	return side{t, target, linkedMB}, side{t, other.st, mb}, other, ctl, start
}

func TestTheSyncRunsWhileTheFirstPullIsUnderWay(t *testing.T) {
	here, there, _, ctl, start := duringPair(t, duringBig)
	pc := newPacer()
	start(pc)
	// the Inbox is one page: the pull is held after it, before the sync there
	eventually(t, "the Inbox here", func() bool { return len(subjects(t, here.st, here.mb, "Inbox")) == duringInbox })

	there.flag("inbox 1", store.FlagSeen, 0) // unread set at the other server: the owner's report
	there.remove("inbox 2")
	here.flag("inbox 3", store.FlagFlagged, 0)

	pc.step(t) // the sync after the Inbox runs; the pull is held again after its next page
	eventually(t, "the changes of both sides", func() bool {
		return here.flagsIn("Inbox", "inbox 1") == store.FlagSeen && there.flagsIn("Inbox", "inbox 3") == store.FlagFlagged
	})
	t.Logf("the changes travelled with %d messages here", count(t, here.st, here.mb))
	// a few more syncs during the pull: the message gone there is not in a folder listed, but the sync has not seen
	// every folder yet, so here it stays
	for range 3 {
		pc.step(t)
	}
	pc.step(t) // the third of those syncs has ended once the pull is held again
	pulled := count(t, here.st, here.mb)
	if pulled >= duringInbox+duringBig-1 {
		t.Fatalf("the pull had ended (%d messages here) before the changes travelled: this test shows nothing", pulled)
	}
	if got := subjects(t, here.st, here.mb, "Inbox")["inbox 2"]; got != 1 {
		t.Errorf("a message gone there was removed here while the pull was under way (%d here)", got)
	}
	if here.flagsIn("Inbox", "inbox 1") != store.FlagSeen || there.flagsIn("Inbox", "inbox 3") != store.FlagFlagged || here.flagsIn("Inbox", "inbox 4") != 0 {
		t.Error("a flag changed back, or one nobody set")
	}
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("the account was paused: %v", r)
	}
}

func TestAMessageGoneThereIsRemovedHereOnceThePullHasListedEveryFolder(t *testing.T) {
	const big = 400
	here, there, _, ctl, start := duringPair(t, big)
	pc := newPacer()
	start(pc)
	eventually(t, "the Inbox here", func() bool { return len(subjects(t, here.st, here.mb, "Inbox")) == duringInbox })
	there.remove("inbox 2")
	there.flag("inbox 1", store.FlagSeen, 0)
	pc.step(t) // the sync after the Inbox
	eventually(t, "a sync during the pull", func() bool { return here.flagsIn("Inbox", "inbox 1") == store.FlagSeen })
	pc.step(t) // and one more: the pull is held after its next page, so the sync before has ended
	if n := count(t, here.st, here.mb); n >= duringInbox+big {
		t.Fatalf("the pull had ended (%d messages here) before a sync during it: this test shows nothing", n)
	}
	if got := subjects(t, here.st, here.mb, "Inbox")["inbox 2"]; got != 1 {
		t.Errorf("a message gone there was removed here while the pull was under way (%d here)", got)
	}

	// the pull ends; then the message gone there is gone here, and nothing else is
	pc.free()
	eventuallyWithin(t, 3*time.Minute, "the end of the pull", func() bool { return count(t, here.st, here.mb) >= duringInbox+big-1 })
	eventuallyWithin(t, time.Minute, "the message gone there, gone here", func() bool { return subjects(t, here.st, here.mb, "Inbox")["inbox 2"] == 0 })
	settled()
	if n := count(t, here.st, here.mb); n != duringInbox+big-1 {
		t.Errorf("%d messages here, want %d", n, duringInbox+big-1)
	}
	for subject, list := range here.all() {
		if len(list) != 1 {
			t.Errorf("%q is here %d times", subject, len(list))
		}
	}
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("the account was paused: %v", r)
	}
}

// flagsIn is the flags of a message in one folder, read from that folder only; 0xff when it is not there once.
func (s side) flagsIn(folder, subject string) store.Flag {
	s.t.Helper()
	h := s.handle()
	f, ok := h.FolderByName(folder)
	if !ok {
		return 0xff
	}
	msgs, err := h.Messages(f.ID)
	if err != nil {
		return 0xff
	}
	flags, n := store.Flag(0xff), 0
	for _, m := range msgs {
		r, err := h.OpenMessage(m)
		if err != nil {
			continue
		}
		head := make([]byte, 512)
		k, _ := io.ReadFull(r, head)
		_ = r.Close()
		if strings.Contains(string(head[:k]), "\r\nSubject: "+subject+"\r\n") {
			flags, n = m.Flags, n+1
		}
	}
	if n != 1 {
		return 0xff
	}
	return flags
}

func TestARestartHalfWayThroughThePullLosesNothingAndStoresNothingTwice(t *testing.T) {
	const big = 1000
	here, there, _, ctl, start := duringPair(t, big)
	pc := newPacer()
	p, cancel := start(pc)
	eventually(t, "the Inbox here", func() bool { return len(subjects(t, here.st, here.mb, "Inbox")) == duringInbox })
	there.flag("inbox 1", store.FlagSeen, 0)
	pc.step(t)
	eventually(t, "a sync during the pull", func() bool { return here.flagsIn("Inbox", "inbox 1") == store.FlagSeen })
	// on, page by page, until a part of the large folder is here; the pull is held, so it stops half-way for certain
	for count(t, here.st, here.mb) < duringInbox+200 {
		pc.step(t)
	}

	cancel() // mk-mail stops half-way through, held between two pages
	p.Wait()
	half := count(t, here.st, here.mb)
	t.Logf("stopped with %d messages here", half)
	if half >= duringInbox+big {
		t.Fatalf("the pull had ended (%d messages here) before the restart: this test shows nothing", half)
	}
	here.flag("inbox 4", store.FlagFlagged, 0) // while it is down
	there.flag("big 1", store.FlagSeen, 0)

	start(nil) // no pacer: it runs to the end
	eventually(t, "the change made while it was down, there", func() bool { return there.flagsIn("Inbox", "inbox 4") == store.FlagFlagged })
	eventuallyWithin(t, 5*time.Minute, "the end of the pull", func() bool { return count(t, here.st, here.mb) >= duringInbox+big })
	eventuallyWithin(t, time.Minute, "the flag set there while it was down", func() bool { return here.flagsIn("Big", "big 1") == store.FlagSeen })
	settled()
	if n := count(t, here.st, here.mb); n != duringInbox+big {
		t.Errorf("%d messages here, want %d", n, duringInbox+big)
	}
	all := here.all()
	for i := 1; i <= big; i++ {
		if list := all[fmt.Sprintf("big %d", i)]; len(list) != 1 || list[0].folder != "big" {
			t.Fatalf("big %d is here %d times: %v", i, len(list), list)
		}
	}
	if here.flagsIn("Inbox", "inbox 1") != store.FlagSeen {
		t.Error("the flag that travelled before the restart changed back")
	}
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("the account was paused: %v", r)
	}
}
