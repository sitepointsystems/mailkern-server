// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// #2240: the active accounts past the ceiling wait for a place. They are counted, and logged when their number changes,
// not at every list.
func TestTheAccountsPastTheCeilingAreReported(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	var accounts []Account
	for i := range 4 {
		a := linkedAccount()
		a.ID = fmt.Sprintf("lnk_01J0000000000000000000010%d", i)
		a.Store.ID = fmt.Sprintf("33333333-3333-4333-8333-33333333330%d", i)
		a.Active = i != 3 // a paused one waits for nothing
		accounts = append(accounts, a)
	}
	p := newPuller(t, &fakeControl{accounts: accounts, secret: pass}, target, other.opts)
	if got := p.Status(); got != (Status{MaxSynced: 500}) {
		t.Errorf("the default ceiling: %+v", got)
	}
	var logged bytes.Buffer
	p.log = slog.New(slog.NewTextHandler(&logged, nil))
	p.MaxWorkers = 2
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); p.Wait() })
	// two workers put there by hand, so none runs, ends or logs while this looks
	p.base = ctx
	for _, a := range accounts[:2] {
		p.workers[a.ID] = &worker{version: a.Version, server: a.IMAP, cancel: func() {}, wake: make(chan struct{}, 1)}
	}
	p.take(accounts)
	p.take(accounts)
	if got := p.Status(); got != (Status{MaxSynced: 2, Synced: 2, Waiting: 1}) {
		t.Errorf("past the ceiling: %+v", got)
	}
	if n := strings.Count(logged.String(), "wait for a place"); n != 1 || !strings.Contains(logged.String(), "waiting=1") {
		t.Errorf("logged %d times: %s", n, logged.String())
	}

	ask := func(method, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, StatusPath, strings.NewReader("{}"))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		StatusHandler(http.NotFoundHandler(), p, "token", quiet()).ServeHTTP(w, r)
		return w
	}
	if w := ask(http.MethodPost, "token"); w.Code != http.StatusOK || w.Body.String() != `{"max_synced":2,"synced":2,"waiting":1}` {
		t.Errorf("the call: %d %s", w.Code, w.Body)
	}
	for _, token := range []string{"", "wrong"} {
		if w := ask(http.MethodPost, token); w.Code != http.StatusUnauthorized {
			t.Errorf("token %q: %d", token, w.Code)
		}
	}
	if w := ask(http.MethodGet, "token"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("a GET: %d", w.Code)
	}

	// the one that waited is paused: nothing waits any more
	accounts[2].Active = false
	p.take(accounts)
	if got := p.Status(); got.Waiting != 0 || !strings.Contains(logged.String(), "has a place again") {
		t.Errorf("after the pause: %+v %s", got, logged.String())
	}
}
