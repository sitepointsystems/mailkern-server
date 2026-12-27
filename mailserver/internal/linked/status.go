// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
)

// How many linked accounts this mail server syncs at once, and how many wait for a place (#2240), on mk-mail's internal
// port (the service token as the bearer), asked by the control plane for the platform's Linked accounts page:
//
//	POST StatusPath  {}
//	200 {"max_synced": 500, "synced": 12, "waiting": 0}
//
// max_synced is MaxWorkers, synced the active accounts with a worker now, and waiting the active accounts the last list
// had no place for. It holds counts only, never an account.
const StatusPath = "/internal/v1/linked-accounts/status"

// Status is the answer; see above.
type Status struct {
	MaxSynced int `json:"max_synced"`
	Synced    int `json:"synced"`
	Waiting   int `json:"waiting"`
}

// Status counts the accounts synced and those waiting for a place.
func (p *Puller) Status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Status{MaxSynced: p.ceiling(), Synced: len(p.workers), Waiting: p.waiting}
}

func (p *Puller) ceiling() int { return max(p.MaxWorkers, 1) }

// waitingLocked keeps how many active accounts have no place, and logs it when it changes, not at every list.
func (p *Puller) waitingLocked(n int) {
	if n == p.waiting {
		return
	}
	p.waiting = n
	if n == 0 {
		p.log.Info("linked accounts: every active account has a place again", "max_synced", p.ceiling())
		return
	}
	p.log.Warn("linked accounts: more are active than are synced at once; the others wait for a place", "max_synced", p.ceiling(), "waiting", n)
}

// StatusHandler serves the status call, and hands every other path to next.
func StatusHandler(next http.Handler, p *Puller, token string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != StatusPath {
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
		out, err := json.Marshal(p.Status())
		if err != nil {
			log.Error("linked accounts: the status cannot be written", "error", err.Error())
			problem(w, http.StatusInternalServerError, "internal")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	})
}
