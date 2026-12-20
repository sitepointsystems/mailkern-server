// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pim

import (
	"errors"
	"net/http"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The copy rules between two calendars of a mailbox (work item #1144, slice S2). The control plane keeps the rules and
// hands one here to run, right after it is made or changed and every 5 minutes, or to remove with its copies:
//
//	/internal/v1/calendars/copy-rules/run     {tenant, mailbox, address, rule: {id, a, b, direction, detail, skip_all_day}}
//	                                          the copies brought in line with their originals; the counts
//	/internal/v1/calendars/copy-rules/remove  {tenant, mailbox, rule: {id}}: every copy of the rule removed; the count
//
// The engine is caldav's (copyrule.go). A calendar the mailbox does not have is 404 not_found, one that takes no events
// 409 no_events, a rule that is not one 400 invalid_rule, a mailbox busy with another write 429 busy.

// CopyRules is what the calls run: caldav.Server.
type CopyRules interface {
	SyncCopyRule(acc caldav.Account, r caldav.CopyRule) (caldav.CopyReport, error)
	RemoveCopyRule(acc caldav.Account, ruleID string) (int, error)
}

// RuleArg is the rule of a copy rules call.
type RuleArg struct {
	ID         string `json:"id"`
	A          string `json:"a,omitempty"`
	B          string `json:"b,omitempty"`
	Direction  string `json:"direction,omitempty"`
	Detail     string `json:"detail,omitempty"`
	SkipAllDay bool   `json:"skip_all_day,omitempty"`
}

func (h *handler) copyRules() CopyRules {
	cr, _ := h.cal.(CopyRules)
	return cr
}

func (h *handler) copyRuleRun(w http.ResponseWriter, req Request) {
	cr := h.copyRules()
	if cr == nil {
		answer(w, http.StatusServiceUnavailable, problem{"calendars_unavailable"})
		return
	}
	r := req.Rule
	if r == nil || req.Address == "" || !store.ValidStoreID(r.ID) || !store.ValidStoreID(r.A) || !store.ValidStoreID(r.B) {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	rep, err := cr.SyncCopyRule(req.account(), caldav.CopyRule{ID: r.ID, A: r.A, B: r.B, Direction: r.Direction, Detail: r.Detail, SkipAllDay: r.SkipAllDay})
	if err != nil {
		h.copyRuleFailed(w, req, "running a copy rule", err)
		return
	}
	answer(w, http.StatusOK, map[string]int{
		"created": rep.Created, "updated": rep.Updated, "removed": rep.Removed, "unchanged": rep.Unchanged, "skipped": rep.Skipped,
	})
}

func (h *handler) copyRuleRemove(w http.ResponseWriter, req Request) {
	cr := h.copyRules()
	if cr == nil {
		answer(w, http.StatusServiceUnavailable, problem{"calendars_unavailable"})
		return
	}
	if req.Rule == nil || !store.ValidStoreID(req.Rule.ID) {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	n, err := cr.RemoveCopyRule(req.account(), req.Rule.ID)
	if err != nil {
		h.copyRuleFailed(w, req, "removing a copy rule", err)
		return
	}
	answer(w, http.StatusOK, map[string]int{"removed": n})
}

func (h *handler) copyRuleFailed(w http.ResponseWriter, req Request, what string, err error) {
	switch {
	case errors.Is(err, caldav.ErrBadRule):
		answer(w, http.StatusBadRequest, problem{"invalid_rule"})
	case errors.Is(err, caldav.ErrNoEvents):
		answer(w, http.StatusConflict, problem{"no_events"})
	default:
		h.failed(w, req, what, err)
	}
}
