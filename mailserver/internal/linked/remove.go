// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The removal of a linked account's copy (work item #1033, slice L3), on mk-mail's internal port (the service token as
// the bearer), called by the control plane before it removes the account's row:
//
//	POST RemovePath  {"id": "lnk_...", "tenant_store_id", "mailbox_store_id", "store_id", "keep_mail": true}
//	200 {"state": "removed"} or {"state": "removing"}
//
// keep_mail true moves the copied mail into a folder named after the linked address in the person's own mailbox, false
// deletes it; either way nothing of the copy is left then. The answer comes once that is done, or once it is written
// down and under way (removing): it then goes on by itself, after a restart of mk-mail too. Nothing changes at the
// other server.
//
// Any other answer changed nothing: 404 not_found for an account that is not listed, 409 mismatch when the store ids
// are not that account's, 507 over_quota when the person's mailbox has no room for the mail, 409 too_many_folders or
// folder_full, 503 unavailable. A copy is only ever removed as the one of the account the control plane lists it for,
// so no other mailbox can be named.
const (
	RemovePath    = "/internal/v1/linked-accounts/remove"
	maxRemoveBody = 2 << 10
	// removeWait is how long the answer waits for the removal to be done; stopWait for the account's worker to end.
	removeWait = 8 * time.Second
	stopWait   = 10 * time.Second
)

// Errors of Remove.
var (
	ErrUnknownAccount = errors.New("linked: no such linked account")
	ErrMismatch       = errors.New("linked: the mailboxes are not that linked account's")
)

// Remove removes the copy of the linked account id, kept in box and belonging to owner; see the top of the file. done
// is false while it still goes on.
func (p *Puller) Remove(ctx context.Context, id string, owner, box store.Mailbox, keep bool) (done bool, err error) {
	p.mu.Lock()
	a, known := p.accounts[id]
	again, was := p.removed[id]
	p.mu.Unlock()
	if was { // asked again: the row was not removed
		if again.Owner != owner || again.Store != box {
			return false, ErrMismatch
		}
		return p.finish(ctx, box), nil
	}
	if !known {
		p.Refresh(ctx) // added a moment ago
		p.mu.Lock()
		a, known = p.accounts[id]
		p.mu.Unlock()
	}
	if !known {
		return false, ErrUnknownAccount
	}
	if a.Owner != owner || a.Store != box {
		return false, ErrMismatch
	}

	p.mu.Lock()
	p.removing[id] = true
	w := p.workers[id]
	if w != nil {
		w.cancel()
	}
	p.mu.Unlock()
	back := func() { // as it was: the next list starts its worker again
		p.mu.Lock()
		delete(p.removing, id)
		p.mu.Unlock()
	}
	if w != nil {
		t := time.NewTimer(stopWait)
		defer t.Stop()
		select {
		case <-w.done:
		case <-ctx.Done():
			back()
			return false, ctx.Err()
		case <-t.C:
			back()
			return false, errors.New("linked: the account's worker did not stop")
		}
	}
	if err := p.st.BeginRemoval(box, store.Removal{Owner: owner, Keep: keep, Folder: folderFor(a.Address)}); err != nil {
		back()
		return false, err
	}
	p.mu.Lock()
	p.removed[id] = a
	p.hide(a)
	p.mu.Unlock()
	p.forgetState(a)
	p.engine.Forget(box, Origin(a))
	p.log.Info("linked account: its copy is removed", "linked_account", id, "keep_mail", keep)
	if p.Changed != nil {
		p.Changed(owner)
	}
	return p.finish(ctx, box), nil
}

// hide takes an account off the list; p.mu is held.
func (p *Puller) hide(a Account) {
	delete(p.accounts, a.ID)
	delete(p.byStore, a.Store)
	delete(p.progress, a.ID)
	var rest []Account
	for _, o := range p.byOwner[a.Owner] {
		if o.ID != a.ID {
			rest = append(rest, o)
		}
	}
	if len(rest) == 0 {
		delete(p.byOwner, a.Owner)
	} else {
		p.byOwner[a.Owner] = rest
	}
}

// folderFor is the folder of the person's mailbox the kept mail of an address goes into.
func folderFor(address string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 || strings.ContainsRune(`/*%`, r) {
			return '_'
		}
		return r
	}, address)
}

// finish carries out a removal that is begun, until it is done: true when that was within removeWait.
func (p *Puller) finish(ctx context.Context, box store.Mailbox) bool {
	done := make(chan struct{})
	p.mu.Lock()
	base := p.base
	p.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer close(done)
		for delay := time.Second; ; delay = min(2*delay, 5*time.Minute) {
			err := p.st.FinishRemoval(box)
			if err == nil {
				return
			}
			p.log.Error("linked account: the removal of its copy stopped and is tried again", "store_tenant", box.Tenant, "mailbox", box.ID, "error", err.Error())
			if !sleep(base, delay) { // it goes on after the restart
				return
			}
		}
	}()
	t := time.NewTimer(removeWait)
	defer t.Stop()
	select {
	case <-done:
		return !p.pending(box)
	case <-ctx.Done():
	case <-t.C:
	}
	return false
}

func (p *Puller) pending(box store.Mailbox) bool {
	list, err := p.st.PendingRemovals()
	if err != nil {
		return true
	}
	for _, mb := range list {
		if mb == box {
			return true
		}
	}
	return false
}

// resumeRemovals goes on with the removals a stop of mk-mail cut short.
func (p *Puller) resumeRemovals(ctx context.Context) {
	list, err := p.st.PendingRemovals()
	if err != nil {
		p.log.Error("linked accounts: the removals under way cannot be read", "error", err.Error())
		return
	}
	for _, box := range list {
		ended, cancel := context.WithCancel(ctx)
		cancel() // not waited for
		p.finish(ended, box)
	}
}

// RemovalHandler serves the removal call, and hands every other path to next.
func RemovalHandler(next http.Handler, p *Puller, token string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RemovePath {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRemoveBody))
		if err != nil {
			problem(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		var a struct {
			ID      string `json:"id"`
			Tenant  string `json:"tenant_store_id"`
			Mailbox string `json:"mailbox_store_id"`
			Store   string `json:"store_id"`
			Keep    *bool  `json:"keep_mail"`
		}
		owner, box := store.Mailbox{}, store.Mailbox{}
		if json.Unmarshal(body, &a) == nil {
			owner, box = store.Mailbox{Tenant: a.Tenant, ID: a.Mailbox}, store.Mailbox{Tenant: a.Tenant, ID: a.Store}
		}
		if a.ID == "" || a.Keep == nil || !owner.Valid() || !box.Valid() || owner == box {
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		}
		done, err := p.Remove(r.Context(), a.ID, owner, box, *a.Keep)
		switch {
		case err == nil:
		case errors.Is(err, ErrUnknownAccount):
			problem(w, http.StatusNotFound, "not_found")
			return
		case errors.Is(err, ErrMismatch):
			problem(w, http.StatusConflict, "mismatch")
			return
		case errors.Is(err, store.ErrOverQuota):
			problem(w, http.StatusInsufficientStorage, "over_quota")
			return
		case errors.Is(err, store.ErrTooManyFolders):
			problem(w, http.StatusConflict, "too_many_folders")
			return
		case errors.Is(err, store.ErrFolderFull):
			problem(w, http.StatusConflict, "folder_full")
			return
		default:
			log.Error("linked account: its copy cannot be removed", "linked_account", a.ID, "error", err.Error())
			problem(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		state := "removing"
		if done {
			state = "removed"
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"state": state})
	})
}

// Holds is the store's hold source with the linked accounts' copies: one is on hold while the mailbox it belongs to
// is, so what the sync removes from it is kept too.
type Holds struct {
	Pull   *Puller
	Others store.HoldSource
}

// Held answers from memory (store.HoldSource); before the linked accounts are known every mailbox is on hold.
func (h Holds) Held(mb store.Mailbox) bool {
	if h.Others.Held(mb) {
		return true
	}
	h.Pull.mu.Lock()
	listed := h.Pull.listed
	a, ok := h.Pull.byStore[mb]
	h.Pull.mu.Unlock()
	return !listed || ok && h.Others.Held(a.Owner)
}
