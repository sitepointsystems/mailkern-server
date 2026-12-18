// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The two-way sync (#1033) with our own IMAP server as the other provider: what is changed here is there, and what is
// changed there is here, once, without coming back as a change or as a new message.

// side is one of the two mailboxes, by the messages' subjects.
type side struct {
	t  *testing.T
	st *store.Store
	mb store.Mailbox
}

func (s side) handle() *store.Handle {
	s.t.Helper()
	h, err := s.st.Open(s.mb)
	if err != nil {
		s.t.Fatal(err)
	}
	return h
}

type found struct {
	folder string // its name
	id     string // and id
	msg    store.Message
}

func (s side) all() map[string][]found {
	s.t.Helper()
	h := s.handle()
	out := map[string][]found{}
	for _, f := range h.Folders() {
		msgs, err := h.Messages(f.ID)
		if err != nil {
			continue
		}
		for _, m := range msgs {
			r, err := h.OpenMessage(m)
			if err != nil {
				continue // moved or removed meanwhile
			}
			data, _ := io.ReadAll(r)
			_ = r.Close()
			for _, line := range strings.Split(string(data), "\r\n") {
				if subj, ok := strings.CutPrefix(line, "Subject: "); ok {
					out[subj] = append(out[subj], found{strings.ToLower(f.Name), f.ID, m})
					break
				}
			}
		}
	}
	return out
}

// in reports whether the side has the message once, in that folder.
func (s side) in(folder, subject string) bool {
	list := s.all()[subject]
	return len(list) == 1 && list[0].folder == strings.ToLower(folder)
}

func (s side) one(subject string) found {
	s.t.Helper()
	list := s.all()[subject]
	if len(list) != 1 {
		s.t.Fatalf("%q is there %d times, want once: %v", subject, len(list), list)
	}
	return list[0]
}

func (s side) flags(subject string) store.Flag {
	list := s.all()[subject]
	if len(list) != 1 {
		return 0xff
	}
	return list[0].msg.Flags
}

func (s side) flag(subject string, add, remove store.Flag) {
	s.t.Helper()
	f := s.one(subject)
	if _, err := s.handle().ChangeFlags(f.id, f.msg.UID, add, remove); err != nil {
		s.t.Fatal(err)
	}
}

func (s side) folder(name string) string {
	s.t.Helper()
	h := s.handle()
	if f, ok := h.FolderByName(name); ok {
		return f.ID
	}
	f, err := h.CreateFolder(name)
	if err != nil {
		s.t.Fatal(err)
	}
	return f.ID
}

func (s side) move(subject, folder string) {
	s.t.Helper()
	f := s.one(subject)
	if _, err := s.handle().Move(f.id, f.msg.UID, s.folder(folder)); err != nil {
		s.t.Fatal(err)
	}
}

func (s side) remove(subject string) {
	s.t.Helper()
	f := s.one(subject)
	if _, err := s.handle().Expunge(f.id, []uint32{f.msg.UID}); err != nil {
		s.t.Fatal(err)
	}
}

// linkedPair is the other server with those messages in its INBOX, pulled here by a running worker.
func linkedPair(t *testing.T, subjects ...string) (here, there side, p *Puller, ctl *fakeControl) {
	t.Helper()
	return linkedPairVia(t, nil, subjects...)
}

// linkedPairVia is linkedPair with the worker's way to the other server changed by via, when not nil.
func linkedPairVia(t *testing.T, via func(imap.Options) imap.Options, subjects ...string) (here, there side, p *Puller, ctl *fakeControl) {
	t.Helper()
	other := newOtherServer(t)
	opts := other.opts
	if via != nil {
		opts = via(opts)
	}
	for _, s := range subjects {
		other.add(t, "INBOX", s, strings.ReplaceAll(s, " ", "-")+"@example.org", time.Now().UTC().Add(-time.Hour))
	}
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl = &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	p = newPuller(t, ctl, target, opts)
	p.ScanEvery = 100 * time.Millisecond // our own server tells nothing of changed flags
	p.SyncAgain = time.Second
	t.Cleanup(func() { cancel(); p.Wait() })
	p.Tick(ctx)
	here, there = side{t, target, linkedMB}, side{t, other.st, mb}
	eventually(t, "the first pull", func() bool {
		for _, s := range subjects {
			if !here.in("Inbox", s) {
				return false
			}
		}
		return true
	})
	return here, there, p, ctl
}

// settled waits a few pulls and syncs: what would echo has had its time to.
func settled() { time.Sleep(4 * time.Second) }

func TestAChangeHereIsAtTheOtherServerAndNotEchoed(t *testing.T) {
	t.Parallel()
	here, there, _, _ := linkedPair(t, "read me", "flag me", "file me", "trash me", "delete me", "leave me")

	here.flag("read me", store.FlagSeen, 0)
	here.flag("flag me", store.FlagFlagged|store.FlagAnswered, 0)
	here.move("file me", "Projects/New one")
	here.move("trash me", "Trash")
	here.remove("delete me")

	eventually(t, "the flags there", func() bool {
		return there.flags("read me") == store.FlagSeen && there.flags("flag me") == store.FlagFlagged|store.FlagAnswered
	})
	eventually(t, "the moves there", func() bool { return there.in("Projects/New one", "file me") && there.in("Trash", "trash me") })
	eventually(t, "the deletion in the Trash there", func() bool { return there.in("Trash", "delete me") })
	settled()

	for folder, subject := range map[string]string{"Projects/New one": "file me", "Trash": "trash me"} {
		if !here.in(folder, subject) || !there.in(folder, subject) {
			t.Errorf("%q: here %v, there %v", subject, here.all()[subject], there.all()[subject])
		}
	}
	if got := here.all()["delete me"]; len(got) != 0 {
		t.Errorf("the deleted message came back: %v", got)
	}
	if here.flags("read me") != store.FlagSeen || here.flags("leave me") != 0 || there.flags("leave me") != 0 || !there.in("Inbox", "leave me") {
		t.Error("a message nobody touched changed, or a flag came back")
	}

	// taken back, and out of the Trash for good
	here.flag("read me", 0, store.FlagSeen)
	here.remove("trash me")
	eventually(t, "unread there", func() bool { return there.flags("read me") == 0 })
	eventually(t, "gone from the Trash there", func() bool { return len(there.all()["trash me"]) == 0 })
}

func TestAChangeThereIsHere(t *testing.T) {
	t.Parallel()
	here, there, _, _ := linkedPair(t, "read me", "file me", "delete me", "leave me")

	there.flag("read me", store.FlagSeen|store.FlagFlagged, 0)
	there.move("file me", "Other folder")
	there.remove("delete me")
	eventually(t, "the flags here", func() bool { return here.flags("read me") == store.FlagSeen|store.FlagFlagged })
	eventually(t, "the move here", func() bool { return here.in("Other folder", "file me") })
	eventually(t, "the deletion here", func() bool { return len(here.all()["delete me"]) == 0 })
	settled()
	if !there.in("Other folder", "file me") || !there.in("Inbox", "leave me") || !here.in("Inbox", "leave me") || len(there.all()["delete me"]) != 0 {
		t.Errorf("echoed: there %v, here %v", there.all(), here.all())
	}
}

func TestTheOtherServerWinsAClash(t *testing.T) {
	t.Parallel()
	here, there, p, ctl := linkedPair(t, "both moved", "moved there, removed here")
	// while the worker is stopped, each side changes
	ctl.mu.Lock()
	ctl.accounts[0].Active = false
	ctl.mu.Unlock()
	p.Refresh(context.Background())
	p.wg.Wait()
	here.move("both moved", "Mine")
	there.move("both moved", "Theirs")
	here.remove("moved there, removed here")
	there.move("moved there, removed here", "Theirs")
	ctl.mu.Lock()
	ctl.accounts[0].Active = true
	ctl.accounts[0].Version++
	ctl.mu.Unlock()
	p.Refresh(context.Background())

	eventually(t, "the other server's folder here", func() bool { return here.in("Theirs", "both moved") })
	settled()
	if !there.in("Theirs", "both moved") || !there.in("Theirs", "moved there, removed here") {
		t.Errorf("there: %v", there.all())
	}
}

func TestRetentionHereRemovesNothingThere(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "past the policy", "stays")
	f := here.one("past the policy")
	if err := p.BeforeRemoval(linkedMB, []store.Message{f.msg}); err != nil {
		t.Fatal(err)
	}
	here.remove("past the policy")
	settled()
	if !there.in("Inbox", "past the policy") {
		t.Errorf("the retention policy here removed mail there: %v", there.all())
	}
	if len(here.all()["past the policy"]) != 0 {
		t.Error("the removed message was pulled again")
	}
	// before the accounts are known, nothing may be removed
	fresh := newPuller(t, &fakeControl{}, here.st, p.IMAP)
	if fresh.BeforeRemoval(linkedMB, []store.Message{f.msg}) == nil {
		t.Error("a removal before the accounts are known")
	}
}

func TestAChangeMadeWhileMkMailWasDownIsWrittenBackAfterARestart(t *testing.T) {
	t.Parallel()
	here, there, p, ctl := linkedPair(t, "read me", "file me")
	settled()
	ctl.mu.Lock()
	ctl.accounts[0].Active = false
	ctl.mu.Unlock()
	p.Refresh(context.Background())
	p.wg.Wait()
	here.flag("read me", store.FlagSeen, 0)
	here.move("file me", "Archive")
	ctl.mu.Lock()
	ctl.accounts[0].Active = true
	ctl.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	p2 := newPuller(t, ctl, here.st, p.IMAP)
	defer func() { cancel(); p2.Wait() }()
	p2.Tick(ctx)
	eventually(t, "both there", func() bool { return there.flags("read me") == store.FlagSeen && there.in("Archive", "file me") })
}
