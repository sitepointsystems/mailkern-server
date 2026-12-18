// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// How far each linked account's copy has got (#1155, S4), on mk-mail's internal port (the service token as the bearer),
// asked by the control plane for LinkedAccount/get (docs/MAILSERVER.md, "How far a linked account has got"):
//
//	POST ProgressPath  {"tenant_store_id": "...", "mailbox_store_id": "..."}   the person's own mailbox
//	200 {"accounts": {"lnk_...": {"state": "copying", "pulled": 7620, "total": 19000, "last_sync": "2026-12-16T05:00:00Z"}}}
//
// Each of that mailbox's linked accounts the worker knows is there, and no other's:
//   - state: "starting" until this mk-mail has seen a pull of it begin, "copying" while the pull has not reached the end
//     of the other server's mail once, "in_step" after that (the sync goes on: changes either side follow);
//   - pulled: the messages in the copy here now;
//   - total: the messages at the other server within the account's history, counted when a pull begins while it copies
//     (Gmail's All Mail, else every folder); null until counted. Labels share messages and the copy keeps one of each,
//     so it is "about": the copy may end a little above or below it;
//   - last_sync: when a sync of the two sides last ended, in UTC; null before the first since this mk-mail started.
//
// It is kept in memory: after a restart of mk-mail an account is "starting" until its worker's first pull begins (a
// minute or so), and its total is counted again.
const (
	ProgressPath    = "/internal/v1/linked-accounts/progress"
	maxProgressBody = 1 << 10
)

// Progress is how far one account has got; see the top of the file.
type Progress struct {
	State    string     `json:"state"`
	Pulled   int64      `json:"pulled"`
	Total    *int64     `json:"total"`
	LastSync *time.Time `json:"last_sync"`
}

// The states of Progress.
const (
	ProgressStarting = "starting"
	ProgressCopying  = "copying"
	ProgressInStep   = "in_step"
)

// runProgress is what the worker knows of an account's pull; p.mu guards it.
type runProgress struct {
	begun, done bool
	total       *int64
	lastSync    time.Time
}

// noted changes an account's progress.
func (p *Puller) noted(id string, change func(r *runProgress)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.progress[id]
	if r == nil {
		r = &runProgress{}
		p.progress[id] = r
	}
	change(r)
}

func (p *Puller) copied(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.progress[id]
	return r != nil && r.done
}

// countTotal counts the messages at the other server within the account's history, when its pull has not reached the
// end once. A count that fails leaves the total unknown: it is only shown.
func (p *Puller) countTotal(ctx context.Context, a Account, src *imap.Source) {
	if p.copied(a.ID) {
		return
	}
	folders, err := src.Folders(ctx)
	if err != nil {
		return
	}
	var names []string
	if all := src.AllMail(); all != "" {
		names = []string{all} // every message once; Spam and Trash are not in it
	} else {
		for _, f := range folders {
			if src.HoldsMessages(f) {
				names = append(names, f.ID)
			}
		}
	}
	since := p.window(a)
	var total int64
	for _, n := range names {
		c, err := src.Count(ctx, n, since)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Info("linked account: its messages at the other server could not be counted", "linked_account", a.ID, "error", err.Error())
			}
			return
		}
		total += c
	}
	p.noted(a.ID, func(r *runProgress) { r.total = &total })
}

// Progress is how far each linked account of the mailbox owner has got.
func (p *Puller) Progress(owner store.Mailbox) map[string]Progress {
	p.mu.Lock()
	accounts := append([]Account(nil), p.byOwner[owner]...)
	runs := map[string]runProgress{}
	for _, a := range accounts {
		if r := p.progress[a.ID]; r != nil {
			runs[a.ID] = *r
		}
	}
	p.mu.Unlock()
	out := map[string]Progress{}
	for _, a := range accounts {
		r := runs[a.ID]
		pr := Progress{State: ProgressStarting, Total: r.total}
		switch {
		case r.done:
			pr.State = ProgressInStep
		case r.begun:
			pr.State = ProgressCopying
		}
		if h, err := p.st.Open(a.Store); err == nil {
			_, n := h.Usage()
			pr.Pulled = int64(n)
		}
		if !r.lastSync.IsZero() {
			t := r.lastSync.UTC().Truncate(time.Second)
			pr.LastSync = &t
		}
		out[a.ID] = pr
	}
	return out
}

// ProgressHandler serves the progress call, and hands every other path to next.
func ProgressHandler(next http.Handler, p *Puller, token string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ProgressPath {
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
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProgressBody))
		if err != nil {
			problem(w, http.StatusRequestEntityTooLarge, "too_large")
			return
		}
		var a struct {
			Tenant  string `json:"tenant_store_id"`
			Mailbox string `json:"mailbox_store_id"`
		}
		owner := store.Mailbox{}
		if json.Unmarshal(body, &a) == nil {
			owner = store.Mailbox{Tenant: a.Tenant, ID: a.Mailbox}
		}
		if !owner.Valid() {
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		}
		out, err := json.Marshal(map[string]any{"accounts": p.Progress(owner)})
		if err != nil {
			log.Error("linked accounts: the progress cannot be written", "error", err.Error())
			problem(w, http.StatusInternalServerError, "internal")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	})
}
