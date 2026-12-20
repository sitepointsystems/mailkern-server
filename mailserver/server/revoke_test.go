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
}

func (cp *revokeControlPlane) serve(t *testing.T) *controlplane.Client {
	mailbox, err := os.ReadFile("../internal/controlplane/testdata/mailbox.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		if cp.unavailable {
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
