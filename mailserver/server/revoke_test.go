// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	revokeTenant = "11111111-1111-4111-8111-111111111111"
	revokeOne    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	revokeTwo    = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

// revokeControlPlane answers one@mail.example.com's recipient answer and both mailboxes' credentials, as set.
type revokeControlPlane struct {
	mu          sync.Mutex
	state       string // active or paused
	gone        bool
	changedAt   time.Time
	selectors   []string
	unavailable bool
	silentFor   string // a mailbox id whose credentials get no answer
	asked       int
}

func (cp *revokeControlPlane) serve(t *testing.T) *controlplane.Client {
	mailbox, err := os.ReadFile("../internal/controlplane/testdata/mailbox.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		cp.asked++
		if cp.unavailable || cp.silentFor != "" && strings.Contains(r.URL.Path, cp.silentFor) {
			w.WriteHeader(502)
			return
		}
		switch {
		case r.URL.Path == "/internal/v1/recipients/one@mail.example.com" && !cp.gone:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, strings.Replace(string(mailbox), `"state": "active"`, `"state": "`+cp.state+`"`, 1))
		case strings.HasSuffix(r.URL.Path, "/credentials") && !cp.gone:
			w.Header().Set("Content-Type", "application/json")
			sel := `[]`
			if len(cp.selectors) > 0 {
				sel = `["` + strings.Join(cp.selectors, `","`) + `"]`
			}
			io.WriteString(w, `{"password_changed_at":"`+cp.changedAt.UTC().Format("2006-01-02T15:04:05.000Z")+`","app_passwords":`+sel+`}`)
		case strings.HasSuffix(r.URL.Path, "/credentials"):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"unknown_mailbox"}`)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"unknown_recipient"}`)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := controlplane.New(controlplane.Config{BaseURL: srv.URL, Token: "mailkern-test-service-token-0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func add(reg *sessions.Registry, id, protocol, selector string, at time.Time) *atomic.Bool {
	var ended atomic.Bool
	reg.Add(sessions.Info{Mailbox: store.Mailbox{Tenant: revokeTenant, ID: id}, Address: map[string]string{revokeOne: "one@mail.example.com", revokeTwo: "two@mail.example.com"}[id], Protocol: protocol, Selector: selector, LoginAt: at}, func() { ended.Store(true) })
	return &ended
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// Revoking one app password ends its session and not the main password's, nor another app password's; a new
// password ends them all; the control plane not answering ends nothing.
func TestTheRevokerEndsOnlyTheRevokedCredentials(t *testing.T) {
	cp := &revokeControlPlane{state: "active", changedAt: time.Now().Add(-time.Hour), selectors: []string{"Keep"}}
	client := cp.serve(t)
	reg := sessions.New()
	r := newRevoker(reg, client, quietLog())
	now := time.Now()
	main := add(reg, revokeOne, "imap", "", now)
	revoked := add(reg, revokeOne, "imap", "Gone", now)
	kept := add(reg, revokeOne, "pop3", "Keep", now)
	other := add(reg, revokeTwo, "imap", "Gone", now)
	cred := controlplane.Change{Kind: controlplane.ChangeMailboxCredentials, Tenant: revokeTenant, Mailbox: store.Mailbox{Tenant: revokeTenant, ID: revokeOne}}
	r.handle(context.Background(), cred)
	if main.Load() || !revoked.Load() || kept.Load() || other.Load() {
		t.Fatalf("main %v revoked %v kept %v other %v", main.Load(), revoked.Load(), kept.Load(), other.Load())
	}
	// the control plane does not answer: nothing ends (C1)
	cp.mu.Lock()
	cp.unavailable, cp.changedAt = true, time.Now()
	cp.mu.Unlock()
	r.handle(context.Background(), cred)
	if main.Load() || kept.Load() {
		t.Fatal("a session ended without an answer")
	}
	// the password changed: every session of the mailbox ends, the other mailbox's stays
	cp.mu.Lock()
	cp.unavailable = false
	cp.mu.Unlock()
	r.handle(context.Background(), cred)
	if !main.Load() || !kept.Load() || other.Load() {
		t.Fatalf("main %v kept %v other %v", main.Load(), kept.Load(), other.Load())
	}
}

// A pause, a protocol taken away or a deletion ends the mailbox's sessions; an unchanged mailbox's stay.
func TestTheRevokerEndsSessionsOfAPausedOrGoneMailbox(t *testing.T) {
	cp := &revokeControlPlane{state: "active"}
	client := cp.serve(t)
	reg := sessions.New()
	r := newRevoker(reg, client, quietLog())
	imap := add(reg, revokeOne, "imap", "", time.Now())
	pop := add(reg, revokeOne, "pop3", "", time.Now()) // the fixture allows imap and smtp only
	access := controlplane.Change{Kind: controlplane.ChangeMailboxAccess, Tenant: revokeTenant, Mailbox: store.Mailbox{Tenant: revokeTenant, ID: revokeOne}}
	r.handle(context.Background(), access)
	if imap.Load() || !pop.Load() {
		t.Fatalf("imap %v pop3 %v", imap.Load(), pop.Load())
	}
	cp.mu.Lock()
	cp.state = "paused"
	cp.mu.Unlock()
	client.Forget(access) // as the poller does before the listeners
	r.handle(context.Background(), access)
	if !imap.Load() {
		t.Fatal("a paused mailbox's session stayed")
	}
	again := add(reg, revokeOne, "imap", "", time.Now())
	cp.mu.Lock()
	cp.state, cp.gone = "active", true
	cp.mu.Unlock()
	tenant := controlplane.Change{Kind: controlplane.ChangeTenantChanged, Tenant: revokeTenant}
	client.Forget(tenant)
	r.handle(context.Background(), tenant)
	if !again.Load() {
		t.Fatal("a deleted tenant's session stayed")
	}
}

// startRevoker runs a revoker with short pauses until the test ends.
func startRevoker(t *testing.T, r *revoker, give time.Duration) {
	t.Helper()
	r.firstPause, r.mostPause, r.give = 5*time.Millisecond, 20*time.Millisecond, give
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited 10 s for %s", what)
}

func (cp *revokeControlPlane) set(f func()) { cp.mu.Lock(); f(); cp.mu.Unlock() }

func (cp *revokeControlPlane) asks() int { cp.mu.Lock(); defer cp.mu.Unlock(); return cp.asked }

// The control plane does not answer when the password changes: the session stays open only until it answers again, and
// a mailbox whose own questions stay without an answer does not hold up another's.
func TestASessionEndsOnceTheControlPlaneAnswersAgain(t *testing.T) {
	for _, kind := range []string{controlplane.ChangeMailboxCredentials, controlplane.ChangeMailboxAccess} {
		t.Run(kind, func(t *testing.T) {
			cp := &revokeControlPlane{state: "paused", changedAt: time.Now(), unavailable: true}
			client := cp.serve(t)
			reg := sessions.New()
			r := newRevoker(reg, client, quietLog())
			startRevoker(t, r, time.Hour)
			open := add(reg, revokeOne, "imap", "", time.Now().Add(-time.Minute))
			r.MailChanged(controlplane.Change{ID: 7, Kind: kind, Tenant: revokeTenant, Mailbox: store.Mailbox{Tenant: revokeTenant, ID: revokeOne}})
			eventually(t, "the third question", func() bool { return cp.asks() >= 3 })
			if open.Load() {
				t.Fatal("the session ended without an answer")
			}
			cp.set(func() { cp.unavailable = false })
			eventually(t, "the session to end", open.Load)
		})
	}
}

func TestAMailboxWithoutAnAnswerDoesNotHoldUpAnother(t *testing.T) {
	cp := &revokeControlPlane{state: "active", changedAt: time.Now(), silentFor: revokeTwo}
	client := cp.serve(t)
	reg := sessions.New()
	r := newRevoker(reg, client, quietLog())
	startRevoker(t, r, time.Hour)
	one, two := add(reg, revokeOne, "imap", "", time.Now()), add(reg, revokeTwo, "imap", "", time.Now())
	for _, id := range []string{revokeTwo, revokeOne} {
		r.MailChanged(controlplane.Change{Kind: controlplane.ChangeMailboxCredentials, Tenant: revokeTenant, Mailbox: store.Mailbox{Tenant: revokeTenant, ID: id}})
	}
	eventually(t, "the first mailbox's session to end", one.Load)
	if two.Load() {
		t.Fatal("a session ended without an answer")
	}
}

// The questions stop when the session is gone by itself, and after the time to give up.
func TestTheRevokerStopsAsking(t *testing.T) {
	for _, tc := range []struct {
		name string
		give time.Duration
		gone bool
	}{{"the session is gone", time.Hour, true}, {"the time is up", 50 * time.Millisecond, false}} {
		t.Run(tc.name, func(t *testing.T) {
			cp := &revokeControlPlane{state: "active", changedAt: time.Now(), unavailable: true}
			client := cp.serve(t)
			reg := sessions.New()
			r := newRevoker(reg, client, quietLog())
			startRevoker(t, r, tc.give)
			var ended atomic.Bool
			mb := store.Mailbox{Tenant: revokeTenant, ID: revokeOne}
			remove := reg.Add(sessions.Info{Mailbox: mb, Address: "one@mail.example.com", Protocol: "imap", LoginAt: time.Now()}, func() { ended.Store(true) })
			r.MailChanged(controlplane.Change{Kind: controlplane.ChangeMailboxCredentials, Tenant: revokeTenant, Mailbox: mb})
			eventually(t, "the second question", func() bool { return cp.asks() >= 2 })
			if tc.gone {
				remove()
			}
			// quiet for ten times the longest pause
			last, since := cp.asks(), time.Now()
			eventually(t, "the questions to stop", func() bool {
				if n := cp.asks(); n != last {
					last, since = n, time.Now()
				}
				return time.Since(since) > 200*time.Millisecond
			})
			if ended.Load() {
				t.Fatal("the session ended without an answer")
			}
		})
	}
}

// A change of a whole tenant while the control plane is away: a few addresses are asked, not every open session's.
func TestATenantsChangeStopsAtAControlPlaneThatIsAway(t *testing.T) {
	cp := &revokeControlPlane{unavailable: true}
	client := cp.serve(t)
	reg := sessions.New()
	r := newRevoker(reg, client, quietLog())
	for i := range 20 {
		reg.Add(sessions.Info{Mailbox: store.Mailbox{Tenant: revokeTenant, ID: revokeOne}, Address: string(rune('a'+i)) + "@mail.example.com", Protocol: "imap", LoginAt: time.Now()}, func() { t.Error("a session ended without an answer") })
	}
	if r.handle(context.Background(), controlplane.Change{Kind: controlplane.ChangeTenantChanged, Tenant: revokeTenant}) == nil {
		t.Fatal("handled without an answer")
	}
	if n := cp.asks(); n != revokeUnanswered {
		t.Fatalf("asked %d times, want %d", n, revokeUnanswered)
	}
}
