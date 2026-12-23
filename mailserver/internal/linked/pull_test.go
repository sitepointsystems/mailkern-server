// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The continuous pull (#1032) from our own IMAP server (the other provider here) into a linked account's own store
// mailbox: the window, the dedupe by Message-ID, new mail within the wait, nothing twice after a restart, and a
// refused sign-in pausing the account with its reason.

const linkedID = "lnk_01J00000000000000000000001"

var (
	ownerMB  = store.Mailbox{Tenant: mb.Tenant, ID: "33333333-3333-4333-8333-333333333333"}
	linkedMB = store.Mailbox{Tenant: mb.Tenant, ID: "44444444-4444-4444-8444-444444444444"}
)

// fakeControl is the control plane of the pull.
type fakeControl struct {
	mu       sync.Mutex
	accounts []Account
	secret   string // the password
	token    string // the access token, instead (#1036)
	asked    int
	reports  []string
}

func (f *fakeControl) Accounts(context.Context) ([]Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.accounts), nil
}

func (f *fakeControl) Secret(context.Context, string) (Secret, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.secret == "" && f.token == "" {
		return Secret{}, ErrNoSecret
	}
	return Secret{Password: f.secret, AccessToken: f.token}, nil
}

func (f *fakeControl) Report(_ context.Context, _ string, reason string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, reason)
	for i := range f.accounts {
		f.accounts[i].Active = false
	}
	return false, nil
}

func (f *fakeControl) reported() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reports)
}

// otherServer is our IMAP server over TLS with the store it serves; the linked mailbox is mb there.
type otherServer struct {
	st   *store.Store
	opts imap.Options
}

func newOtherServer(t *testing.T) *otherServer {
	t.Helper()
	st, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	cert, pool := certFor(t, host)
	cfg := imapd.DefaultConfig(host)
	cfg.TLS, cfg.ImplicitTLS, cfg.AuthFailureDelay = &tls.Config{Certificates: []tls.Certificate{cert}}, true, 0
	srv, err := imapd.New(cfg, imapAuth{}, st, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	serve(t, func(ctx context.Context) error { return srv.Serve(ctx, ln) })
	return &otherServer{st: st, opts: to(ln.Addr().String(), pool)}
}

// add puts a message into a folder there; id is its Message-ID.
func (o *otherServer) add(t *testing.T, folder, subject, id string, date time.Time) {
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
	raw := "From: sender@example.org\r\nTo: " + user + "\r\nMessage-ID: <" + id + ">\r\nSubject: " + subject + "\r\n\r\nThe text of " + subject + ".\r\n"
	if _, err := h.Append(f.ID, strings.NewReader(raw), date, 0, nil); err != nil {
		t.Fatal(err)
	}
}

// subjects is what a folder of a store mailbox holds, by subject, each counted.
func subjects(t *testing.T, st *store.Store, box store.Mailbox, folder string) map[string]int {
	t.Helper()
	h, err := st.Open(box)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := h.FolderByName(folder)
	if !ok {
		return map[string]int{}
	}
	msgs, err := h.Messages(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, m := range msgs {
		r, err := h.OpenMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(r)
		_ = r.Close()
		for _, line := range strings.Split(string(data), "\r\n") {
			if s, ok := strings.CutPrefix(line, "Subject: "); ok {
				out[s]++
				break
			}
		}
	}
	return out
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 20 s: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func linkedAccount() Account {
	return Account{ID: linkedID, Owner: ownerMB, Store: linkedMB, Address: user,
		IMAP: imap.Account{Host: host, Port: imap.DefaultPort, Username: user}, Auth: "password", HistoryMonths: 12, Active: true, Version: 1}
}

func newPuller(t *testing.T, ctl Control, st *store.Store, opts imap.Options) *Puller {
	t.Helper()
	p, err := NewPuller(ctl, st, quiet())
	if err != nil {
		t.Fatal(err)
	}
	p.IMAP, p.IdleFor, p.PollEvery, p.BaseDelay = opts, 2*time.Second, time.Second, time.Second
	return p
}

func TestThePullBringsNewMailOnceWithinTheWindowAndGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	now := time.Now().UTC()
	other.add(t, "INBOX", "recent one", "recent@example.org", now.Add(-24*time.Hour))
	other.add(t, "INBOX", "old one", "old@example.org", now.AddDate(-2, 0, 0))       // before the window of 12 months
	other.add(t, "Work", "recent one", "recent@example.org", now.Add(-24*time.Hour)) // the same message under a label
	other.add(t, "Work", "work one", "work@example.org", now.Add(-time.Hour))
	other.add(t, "Sent", "sent one", "sent@example.org", now.Add(-2*time.Hour))

	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl := &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPuller(t, ctl, target, other.opts)
	p.Tick(ctx)
	eventually(t, "the first pull", func() bool {
		return subjects(t, target, linkedMB, "Inbox")["recent one"] == 1 && subjects(t, target, linkedMB, "Work")["work one"] == 1 &&
			subjects(t, target, linkedMB, "Sent")["sent one"] == 1
	})
	if got := subjects(t, target, linkedMB, "Inbox"); got["old one"] != 0 {
		t.Errorf("a message from before the window was pulled: %v", got)
	}
	if got := subjects(t, target, linkedMB, "Work"); got["recent one"] != 0 {
		t.Errorf("the message in the Inbox was stored again from the other folder: %v", got)
	}
	if got := p.Of(ownerMB); len(got) != 1 || got[0].Store != linkedMB {
		t.Errorf("the session's linked accounts: %v", got)
	}
	if got := p.Of(linkedMB); len(got) != 0 {
		t.Errorf("the linked store has linked accounts of its own: %v", got)
	}

	// New mail arrives: in the INBOX it wakes the IDLE; in another folder the next pull brings it.
	other.add(t, "INBOX", "new one", "new@example.org", time.Now().UTC())
	other.add(t, "Work", "new work one", "new-work@example.org", time.Now().UTC())
	eventually(t, "the new mail", func() bool {
		return subjects(t, target, linkedMB, "Inbox")["new one"] == 1 && subjects(t, target, linkedMB, "Work")["new work one"] == 1
	})

	// A restart of mk-mail: a new pull over the same store goes on where the last one stopped and stores nothing twice.
	cancel()
	p.Wait()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	p2 := newPuller(t, ctl, target, other.opts)
	p2.Tick(ctx2)
	other.add(t, "INBOX", "after the restart", "after@example.org", time.Now().UTC())
	eventually(t, "the mail after the restart", func() bool { return subjects(t, target, linkedMB, "Inbox")["after the restart"] == 1 })
	for folder, want := range map[string]map[string]int{
		"Inbox": {"recent one": 1, "new one": 1, "after the restart": 1},
		"Work":  {"work one": 1, "new work one": 1},
		"Sent":  {"sent one": 1},
	} {
		if got := subjects(t, target, linkedMB, folder); !mapsEqual(got, want) {
			t.Errorf("%s holds %v, want %v", folder, got, want)
		}
	}
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("the account was paused: %v", r)
	}
	// Nothing changed at the other server: the pull reads only.
	h, _ := other.st.Open(mb)
	inbox, _ := h.Messages(h.Inbox())
	for _, m := range inbox {
		if m.Flags&store.FlagSeen != 0 {
			t.Errorf("the pull set \\Seen at the other server")
		}
	}
	cancel2()
	p2.Wait()
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestARefusedSignInPausesTheAccountNeverASilentStop(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl := &fakeControl{accounts: []Account{linkedAccount()}, secret: wrongPwd}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPuller(t, ctl, target, other.opts)
	p.Tick(ctx)
	eventually(t, "the pause", func() bool { return len(ctl.reported()) > 0 })
	if r := ctl.reported(); !slices.Equal(r, []string{imap.ReasonSignInRefused}) {
		t.Errorf("reported %v, want sign_in_refused once", r)
	}
	// the next list has it paused: no worker, and its mail is still served
	p.Tick(ctx)
	p.mu.Lock()
	workers := len(p.workers)
	p.mu.Unlock()
	if workers != 0 {
		t.Errorf("%d workers on a paused account", workers)
	}
	if got := p.Of(ownerMB); len(got) != 1 || got[0].Active {
		t.Errorf("the paused account: %v", got)
	}
	cancel()
	p.Wait()
}

// #1850: a server that takes no logins for now (ours, after too many wrong ones from one address: NO [UNAVAILABLE])
// has not refused this one. The linked accounts at it wait and go on by themselves; before, whoever typed a few wrong
// passwords in Add account paused everyone's.
func TestWrongPasswordsOfAnotherDoNotPauseTheAccount(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	typed := linkedAccount().IMAP
	typed.Password = wrongPwd
	for i := range imapd.DefaultConfig(host).AuthFailuresPerSource {
		if err := imap.Check(context.Background(), typed, other.opts); imap.Reason(err) != imap.ReasonSignInRefused {
			t.Fatalf("wrong password %d: %v", i+1, err)
		}
	}
	typed.Password = pass
	if err := imap.Check(context.Background(), typed, other.opts); !errors.Is(err, imap.ErrUnavailable) {
		t.Errorf("the right password at a server that takes no logins now: %v, want ErrUnavailable", err)
	}

	ctl := &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPuller(t, ctl, target, other.opts)
	p.Tick(ctx)
	eventually(t, "a second try, or a pause", func() bool {
		ctl.mu.Lock()
		defer ctl.mu.Unlock()
		return ctl.asked > 1 || len(ctl.reports) > 0
	})
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("the account was paused: %v", r)
	}
	cancel()
	p.Wait()
}

func TestAPausedOrChangedAccountStopsItsWorker(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl := &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPuller(t, ctl, target, other.opts)
	p.Tick(ctx)
	p.mu.Lock()
	first := p.workers[linkedID]
	p.mu.Unlock()
	if first == nil {
		t.Fatal("no worker on an active account")
	}
	// a changed account (a new password, another server): the worker starts again
	ctl.mu.Lock()
	ctl.accounts[0].Version = 2
	ctl.mu.Unlock()
	p.Tick(ctx)
	p.mu.Lock()
	second := p.workers[linkedID]
	p.mu.Unlock()
	if second == nil || second == first {
		t.Error("the worker of a changed account did not start again")
	}
	// #1840: an account on this installation follows a changed port without a new version, and keeps its ledger
	ctl.mu.Lock()
	ctl.accounts[0].Here = true
	was := Origin(ctl.accounts[0])
	ctl.accounts[0].IMAP.Port = 1993
	now := Origin(ctl.accounts[0])
	ctl.mu.Unlock()
	if was != now {
		t.Errorf("another port is another ledger: %q, %q", was, now)
	}
	p.Tick(ctx)
	p.mu.Lock()
	third := p.workers[linkedID]
	p.mu.Unlock()
	if third == nil || third == second {
		t.Error("the worker did not follow the changed port")
	}
	// paused by a person: no worker
	ctl.mu.Lock()
	ctl.accounts[0].Active = false
	ctl.mu.Unlock()
	p.Tick(ctx)
	p.mu.Lock()
	n := len(p.workers)
	p.mu.Unlock()
	if n != 0 {
		t.Errorf("%d workers on a paused account", n)
	}
	cancel()
	p.Wait()
}

func TestQuotasAreTheLinkedAccounts(t *testing.T) {
	t.Parallel()
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	a := linkedAccount()
	a.Active, a.Quota = false, store.Quota{Bytes: 1000}
	p := newPuller(t, &fakeControl{accounts: []Account{a}}, target, imap.Options{})
	p.Tick(context.Background())
	if q, ok := p.Quota(linkedMB); !ok || q.Bytes != 1000 {
		t.Errorf("the linked account's quota %v %v", q, ok)
	}
	if _, ok := p.Quota(ownerMB); ok {
		t.Error("the owner's quota is not the pull's")
	}
	if _, err := NewPuller(nil, target, quiet()); err == nil {
		t.Error("a pull without its control plane")
	}
}

// The copies of all linked accounts of one mailbox, paused ones included, share one allowance; another mailbox's
// copies are not in it (#1199).
func TestTheCopiesOfOneMailboxAreOnePool(t *testing.T) {
	t.Parallel()
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	a, b, c := linkedAccount(), linkedAccount(), linkedAccount()
	a.Active, a.Quota = false, store.Quota{Bytes: 1000}
	b.ID, b.Store, b.Active, b.Quota = "lnk_01J00000000000000000000002", store.Mailbox{Tenant: mb.Tenant, ID: "55555555-5555-4555-8555-555555555555"}, false, store.Quota{Bytes: 1000}
	otherOwner := store.Mailbox{Tenant: mb.Tenant, ID: "66666666-6666-4666-8666-666666666666"}
	c.ID, c.Owner, c.Store, c.Active = "lnk_01J00000000000000000000003", otherOwner, store.Mailbox{Tenant: mb.Tenant, ID: "77777777-7777-4777-8777-777777777777"}, false
	p := newPuller(t, &fakeControl{accounts: []Account{a, b, c}}, target, imap.Options{})
	p.Tick(context.Background())
	for _, s := range []store.Mailbox{a.Store, b.Store} {
		q, ok := p.Quota(s)
		if !ok || q.Bytes != 1000 || len(q.Pool) != 2 || !slices.Contains(q.Pool, a.Store) || !slices.Contains(q.Pool, b.Store) {
			t.Errorf("the pool of %s: %+v %v", s.ID, q, ok)
		}
	}
	if q, _ := p.Quota(c.Store); len(q.Pool) != 1 || q.Pool[0] != c.Store {
		t.Errorf("another mailbox's copy: %+v", q)
	}
}
