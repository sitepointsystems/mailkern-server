// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// How far a linked account has got (#1155, S4): copying, with the messages pulled against those counted at the other
// server within the history, then in step, with the time of the last sync; for the account's own mailbox only.

func askProgress(p *Puller, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, ProgressPath, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	ProgressHandler(http.NotFoundHandler(), p, "token", quiet()).ServeHTTP(w, r)
	return w
}

func progressBody(mb store.Mailbox) string {
	return `{"tenant_store_id":"` + mb.Tenant + `","mailbox_store_id":"` + mb.ID + `"}`
}

func TestTheProgressCountsThePullAgainstTheOtherServerThenTheSync(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	now := time.Now().UTC()
	other.add(t, "INBOX", "one", "one@example.org", now.Add(-time.Hour))
	other.add(t, "INBOX", "two", "two@example.org", now.Add(-2*time.Hour))
	other.add(t, "Work", "three", "three@example.org", now.Add(-3*time.Hour))
	other.add(t, "INBOX", "old", "old@example.org", now.AddDate(-2, 0, 0)) // before the history of 12 months
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	a := linkedAccount()
	if a.HistoryMonths != 12 {
		t.Fatalf("the test account's history: %d months", a.HistoryMonths)
	}
	ctl := &fakeControl{accounts: []Account{a}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPuller(t, ctl, target, other.opts)
	p.ScanEvery, p.SyncAgain, p.SyncDuring = 100*time.Millisecond, time.Second, 0
	var mu sync.Mutex
	var during *Progress
	p.duringHook = func(context.Context) error { // the pull, held after its first page: what is shown then
		mu.Lock()
		defer mu.Unlock()
		if during == nil {
			pr := p.Progress(a.Owner)[a.ID]
			during = &pr
		}
		return nil
	}
	t.Cleanup(func() { cancel(); p.Wait() })
	p.Tick(ctx)

	var got Progress
	eventually(t, "in step", func() bool {
		got = p.Progress(a.Owner)[a.ID]
		return got.State == ProgressInStep && got.LastSync != nil
	})
	mu.Lock()
	seen := during
	mu.Unlock()
	if seen == nil || seen.State != ProgressCopying || seen.Total == nil || *seen.Total != 3 {
		t.Fatalf("during the pull: %+v", seen)
	}
	if got.Total == nil || *got.Total != 3 || got.Pulled != 3 {
		t.Errorf("at the end: %+v, total %v", got, got.Total)
	}
	if d := time.Since(*got.LastSync); d < 0 || d > time.Minute || got.LastSync.Location() != time.UTC {
		t.Errorf("last sync: %v", got.LastSync)
	}

	// the call: the owner's accounts, with the service token only
	w := askProgress(p, "token", progressBody(a.Owner))
	var answer struct {
		Accounts map[string]struct {
			State    string  `json:"state"`
			Pulled   int64   `json:"pulled"`
			Total    *int64  `json:"total"`
			LastSync *string `json:"last_sync"`
		} `json:"accounts"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if pr, ok := answer.Accounts[a.ID]; !ok || len(answer.Accounts) != 1 || pr.State != "in_step" || pr.Pulled != 3 || pr.Total == nil || *pr.Total != 3 || pr.LastSync == nil || !strings.HasSuffix(*pr.LastSync, "Z") {
		t.Errorf("%s", w.Body)
	}
	if w := askProgress(p, "token", progressBody(store.Mailbox{Tenant: a.Owner.Tenant, ID: "99999999-9999-4999-8999-999999999999"})); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"accounts":{}}` {
		t.Errorf("another mailbox: %d %s", w.Code, w.Body)
	}
	if w := askProgress(p, "", progressBody(a.Owner)); w.Code != http.StatusUnauthorized {
		t.Errorf("without the token: %d", w.Code)
	}
	if w := askProgress(p, "wrong", progressBody(a.Owner)); w.Code != http.StatusUnauthorized {
		t.Errorf("with another token: %d", w.Code)
	}
	if w := askProgress(p, "token", `{"tenant_store_id":"x"}`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("without a mailbox: %d", w.Code)
	}
}
