// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package erasure serves the erasure of an erased mailbox's or tenant's mail on mk-mail's internal port (work item
// #1570, slice S3 of #1546; docs/MAILSERVER.md, section 2, "Retention and erasure"). The control plane, the only
// caller, with the service token as the bearer, asks once it has erased the rows:
//
//	POST Path       {"id": "era_...", "tenant_store_id": "...", "mailbox_store_id": "..." | null}
//	GET  Path/{id}
//	200 {"state": "erased" | "erasing", "counts": {...}}
//
// A null mailbox is the whole tenant. Before an erasure begins, the control plane is asked whether it still knows the
// store id (GET /internal/v1/store-ids/{tenant}[/{mailbox}]): one it knows, live or soft-deleted, is refused, 409
// still_known, and nothing changes; when it does not answer, 503 and nothing is begun. A mailbox on litigation hold,
// or whose hold area keeps messages, is refused with 409 on_hold. Once begun the erasure goes on by itself, after a
// restart too (Start), and the answer is erasing until it is done. Counts are numbers only: never a name, a subject
// or an address. 404 is an erasure id the store does not know (any more); 409 mismatch an id that is another
// target's erasure.
package erasure

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The call's paths and limits.
const (
	Path    = "/internal/v1/erasures"
	maxBody = 1 << 10
	// answerWait is how long a POST waits for the erasure to be done before it answers erasing.
	answerWait = 8 * time.Second
	maxBackoff = 5 * time.Minute
)

// Errors of Erase and Status.
var (
	ErrStillKnown  = errors.New("erasure: the control plane still knows the store id")
	ErrMismatch    = errors.New("erasure: the erasure id is another target's")
	ErrUnknown     = errors.New("erasure: no such erasure")
	ErrUnavailable = errors.New("erasure: cannot be begun now")
	errInvalid     = errors.New("erasure: the request is not in its form")
)

// Control is the control plane, as an erasure asks it.
type Control interface {
	// StoreIDKnown reports whether the control plane still knows the store ids: a mailbox when mailbox is not empty,
	// else the tenant. An error is no answer: nothing may be begun then.
	StoreIDKnown(ctx context.Context, tenant, mailbox string) (bool, error)
}

// Request is one erasure. Mailbox is empty for a tenant's.
type Request struct {
	ID      string
	Tenant  string
	Mailbox string
}

func (r Request) target() store.Mailbox { return store.Mailbox{Tenant: r.Tenant, ID: r.Mailbox} }

// Answer is what the call answers.
type Answer struct {
	State  string               `json:"state"`
	Counts *store.ErasureCounts `json:"counts,omitempty"`
}

func answerOf(st store.ErasureState) Answer {
	if !st.Done {
		return Answer{State: "erasing"}
	}
	c := st.Erasure.Counts
	return Answer{State: "erased", Counts: &c}
}

// Eraser carries the erasures out.
type Eraser struct {
	st   *store.Store
	cp   Control
	log  *slog.Logger
	wait time.Duration

	// waiting removes the target's entries from the outbound spool (#1553); nil without one
	waiting func(tenant, mailbox string) (int, error)

	mu      sync.Mutex
	base    context.Context
	running map[store.Mailbox]chan struct{} // closed when that target's erasure is done or stopped
	wg      sync.WaitGroup
}

// New makes the eraser; cp nil refuses every erasure (no control plane to ask).
func New(st *store.Store, cp Control, log *slog.Logger) *Eraser {
	return &Eraser{st: st, cp: cp, log: log, wait: answerWait, base: context.Background(), running: map[store.Mailbox]chan struct{}{}}
}

// SetWaiting makes every erasure first remove its target's mail waiting in the outbound spool (#1553): f gets the
// store ids, mailbox empty for a tenant's, and says how many it removed. Call it before Start.
func (e *Eraser) SetWaiting(f func(tenant, mailbox string) (int, error)) { e.waiting = f }

// Start goes on with the erasures a stop of mk-mail cut short, and ties every erasure carried on in the background to
// ctx.
func (e *Eraser) Start(ctx context.Context) {
	e.mu.Lock()
	e.base = ctx
	e.mu.Unlock()
	list, err := e.st.Erasures()
	if err != nil {
		e.log.Error("erasure: the erasures under way cannot be read", "error", err.Error())
		return
	}
	n := 0
	for _, s := range list {
		if !s.Done {
			e.finish(s.Mailbox)
			n++
		}
	}
	if n > 0 {
		e.log.Info("erasure: the erasures under way go on", "count", n)
	}
}

// Wait waits for the erasures carried on in the background to end; call it once their context is cancelled.
func (e *Eraser) Wait() { e.wg.Wait() }

// state is the target's erasure; fs.ErrNotExist when none is begun.
func (e *Eraser) state(target store.Mailbox) (store.ErasureState, error) {
	if target.ID == "" {
		return e.st.TenantErasure(target.Tenant)
	}
	return e.st.MailboxErasure(target)
}

// Erase begins the erasure of req, or goes on with it, and answers once it is done or answerWait has passed.
func (e *Eraser) Erase(ctx context.Context, req Request) (Answer, error) {
	if !validRequest(req) {
		return Answer{}, errInvalid
	}
	target := req.target()
	switch s, err := e.state(target); {
	case err == nil && s.Done:
		return answerOf(s), nil // erased already: under this id or an earlier one, it is gone either way
	case err == nil && s.Erasure.ID != req.ID:
		return Answer{}, ErrMismatch
	case err == nil:
		return e.await(ctx, target, e.finish(target))
	case !errors.Is(err, fs.ErrNotExist):
		return Answer{}, errors.Join(ErrUnavailable, err)
	}
	if e.cp == nil {
		return Answer{}, ErrUnavailable
	}
	known, err := e.cp.StoreIDKnown(ctx, req.Tenant, req.Mailbox)
	if err != nil {
		return Answer{}, errors.Join(ErrUnavailable, err)
	}
	if known {
		return Answer{}, ErrStillKnown
	}
	if target.ID == "" {
		err = e.st.BeginTenantErasure(req.Tenant, req.ID)
	} else {
		err = e.st.BeginRemoval(target, store.Removal{Erase: true, Erasure: req.ID})
	}
	if errors.Is(err, store.ErrOnHold) {
		return Answer{}, err
	}
	if err != nil {
		return Answer{}, errors.Join(ErrUnavailable, err)
	}
	e.log.Info("erasure: begun", "erasure", req.ID, "tenant_erasure", target.ID == "")
	return e.await(ctx, target, e.finish(target))
}

// await answers once the erasure is done, ctx ends or the wait has passed.
func (e *Eraser) await(ctx context.Context, target store.Mailbox, done <-chan struct{}) (Answer, error) {
	t := time.NewTimer(e.wait)
	defer t.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-t.C:
	}
	s, err := e.state(target)
	if err != nil {
		return Answer{}, errors.Join(ErrUnavailable, err)
	}
	return answerOf(s), nil
}

// finish carries out the target's erasure in the background, tried again with a growing pause until it is done; the
// channel is closed when it is, or when it stops for the base context. One already running is not started twice.
func (e *Eraser) finish(target store.Mailbox) <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ch, ok := e.running[target]; ok {
		return ch
	}
	ch := make(chan struct{})
	e.running[target] = ch
	base := e.base
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			delete(e.running, target)
			e.mu.Unlock()
			close(ch)
		}()
		for delay := time.Second; ; delay = min(2*delay, maxBackoff) {
			var err error
			if e.waiting != nil {
				// the target's mail still waiting in the outbound spool goes with it (#1553), never handed over
				var n int
				if n, err = e.waiting(target.Tenant, target.ID); n > 0 {
					e.log.Info("erasure: waiting outbound mail removed", "tenant_erasure", target.ID == "", "outbound_waiting", n)
				}
			}
			switch {
			case err != nil:
			case target.ID == "":
				err = e.st.FinishTenantErasure(target.Tenant)
			default:
				err = e.st.FinishRemoval(target)
			}
			if err == nil {
				if s, err := e.state(target); err == nil {
					c := s.Erasure.Counts
					e.log.Info("erasure: done", "erasure", s.Erasure.ID, "tenant_erasure", target.ID == "", "messages", c.Messages,
						"bytes", c.Bytes, "folders", c.Folders, "quarantined", c.Quarantined, "calendar_objects", c.CalendarObjects,
						"contacts", c.Contacts, "seconds", c.Seconds)
				}
				return
			}
			e.log.Error("erasure: stopped, and tried again", "tenant_erasure", target.ID == "", "retry_in", delay.String(), "error", err.Error())
			t := time.NewTimer(delay)
			select {
			case <-base.Done():
				t.Stop()
				return // it goes on after the restart
			case <-t.C:
			}
		}
	}()
	return ch
}

// Status answers the erasure id's state: ErrUnknown when the store does not know it.
func (e *Eraser) Status(id string) (Answer, error) {
	if !store.ValidErasureID(id) {
		return Answer{}, ErrUnknown
	}
	list, err := e.st.Erasures()
	if err != nil {
		return Answer{}, errors.Join(ErrUnavailable, err)
	}
	for _, s := range list {
		if s.Erasure.ID == id {
			return answerOf(s), nil
		}
	}
	return Answer{}, ErrUnknown
}

func validRequest(r Request) bool {
	if !store.ValidErasureID(r.ID) || !store.ValidStoreID(r.Tenant) {
		return false
	}
	return r.Mailbox == "" || store.ValidStoreID(r.Mailbox)
}

// DecodeErasure reads a POST's body: every field in its form, nothing else.
func DecodeErasure(data []byte) (Request, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var w struct {
		ID      *string `json:"id"`
		Tenant  *string `json:"tenant_store_id"`
		Mailbox *string `json:"mailbox_store_id"`
	}
	if err := dec.Decode(&w); err != nil {
		return Request{}, errInvalid
	}
	if dec.More() {
		return Request{}, errInvalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Request{}, errInvalid
	}
	if w.ID == nil || w.Tenant == nil {
		return Request{}, errInvalid
	}
	r := Request{ID: *w.ID, Tenant: *w.Tenant}
	if w.Mailbox != nil {
		if *w.Mailbox == "" {
			return Request{}, errInvalid
		}
		r.Mailbox = *w.Mailbox
	}
	if !validRequest(r) {
		return Request{}, errInvalid
	}
	return r, nil
}

// Handler serves the call on the internal port. A nil e (no store here) answers 503.
func Handler(e *Eraser, token string, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			problem(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		id, status := "", r.URL.Path != Path
		if status {
			var ok bool
			id, ok = strings.CutPrefix(r.URL.Path, Path+"/")
			if !ok || id == "" || strings.Contains(id, "/") {
				problem(w, http.StatusNotFound, "not_found")
				return
			}
		}
		switch {
		case status && r.Method != http.MethodGet:
			w.Header().Set("Allow", "GET")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		case !status && r.Method != http.MethodPost:
			w.Header().Set("Allow", "POST")
			problem(w, http.StatusMethodNotAllowed, "method_not_allowed")
			return
		}
		if e == nil {
			problem(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var a Answer
		var err error
		if status {
			a, err = e.Status(id)
		} else {
			body, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
			if rerr != nil {
				problem(w, http.StatusRequestEntityTooLarge, "too_large")
				return
			}
			req, derr := DecodeErasure(body)
			if derr != nil {
				problem(w, http.StatusUnprocessableEntity, "invalid")
				return
			}
			a, err = e.Erase(r.Context(), req)
		}
		switch {
		case err == nil:
		case errors.Is(err, ErrUnknown):
			problem(w, http.StatusNotFound, "not_found")
			return
		case errors.Is(err, ErrStillKnown):
			problem(w, http.StatusConflict, "still_known")
			return
		case errors.Is(err, store.ErrOnHold):
			problem(w, http.StatusConflict, "on_hold")
			return
		case errors.Is(err, ErrMismatch):
			problem(w, http.StatusConflict, "mismatch")
			return
		case errors.Is(err, errInvalid):
			problem(w, http.StatusUnprocessableEntity, "invalid")
			return
		default:
			log.Warn("erasure: not begun now", "error", err.Error())
			problem(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		data, _ := json.Marshal(a)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	})
}

func problem(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code})
}
