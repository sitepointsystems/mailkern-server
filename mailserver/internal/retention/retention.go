// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package retention applies each tenant's retention policy and litigation hold to its mailboxes (M8.3,
// docs/MAILSERVER.md, sections 2 "Retention and erasure" and 7).
//
// The control plane keeps the policy (Source): how many days a message stays in Trash and in Junk, counted from when
// it came into that folder (for mail indexed before M8.3, from the mailbox's first sweep: #969), how old any message may grow before it goes (none by default: mail is the user's), and
// which mailboxes are on litigation hold, every one of the tenant's or some.
//
//   - The hold. The Service is the store's HoldSource: it answers from the policies it last read, at once. A tenant
//     whose policy it has not read in StaleAfter, or whose store no live tenant has, is on hold: while the control
//     plane cannot say, nothing removed is lost. Everything a held mailbox loses, by a client or by the sweep, is
//     kept in its hold area (store/hold.go).
//   - The sweep, every SweepEvery: each folder of each mailbox of a tenant with a fresh policy, the messages past
//     the policy expunged through the store, at most MaxExpungePerMailbox a mailbox a sweep. A held mailbox is swept
//     too: what it loses is kept.
//   - The release. A mailbox whose hold is lifted keeps what was kept until the policy has said it is not on hold for
//     ReleaseAfter without a break, so one wrong answer cannot empty a hold area; then the sweep removes it.
package retention

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Limits and periods.
const (
	MaxDays              = 36_500 // a hundred years: the most any number of days in a policy may be
	MaxHeldMailboxes     = 10_000
	MaxExpungePerMailbox = 5_000
	expungeBatch         = 500
	RefreshEvery         = time.Minute
	StaleAfter           = 10 * time.Minute
	SweepEvery           = time.Hour
	ReleaseAfter         = 24 * time.Hour
)

// maxExpungePerMailbox is MaxExpungePerMailbox; the tests make it smaller.
var maxExpungePerMailbox = MaxExpungePerMailbox

// Policy is one tenant's retention policy and litigation hold.
type Policy struct {
	// TrashDays and JunkDays: a message in the Trash or Junk folder goes this many days after it came into it;
	// 0 keeps it.
	TrashDays, JunkDays int
	// MailDays: a message in any folder goes this many days after its internal date; 0, the default, keeps it.
	MailDays int
	// Hold puts every mailbox of the tenant on hold; Held, the mailboxes named by their store ids.
	Hold bool
	Held map[string]bool
}

// Valid reports whether every number is between 0 and MaxDays and the list of held mailboxes is within its limit.
func (p Policy) Valid() bool {
	for _, d := range []int{p.TrashDays, p.JunkDays, p.MailDays} {
		if d < 0 || d > MaxDays {
			return false
		}
	}
	return len(p.Held) <= MaxHeldMailboxes
}

// Holds reports whether the policy puts the mailbox with store id mailbox on hold.
func (p Policy) Holds(mailbox string) bool { return p.Hold || p.Held[mailbox] }

// Source reads a tenant's policy, the tenant named by its store id. found is false when no live tenant has that
// store.
type Source interface {
	Policy(ctx context.Context, storeTenant string) (p Policy, found bool, err error)
}

type known struct {
	p     Policy
	found bool
	at    time.Time
}

// Service keeps the tenants' policies, answers the store's hold questions and sweeps. It is safe for concurrent use.
type Service struct {
	st  *store.Store
	src Source
	log *slog.Logger
	now func() time.Time

	mu       sync.Mutex
	policies map[string]known
	// clear is when each mailbox with a hold area was first seen not on hold, by a fresh policy, without a break
	clear map[store.Mailbox]time.Time
	// before is asked before a sweep removes messages (BeforeRemoval)
	before func(store.Mailbox, []store.Message) error
}

// New makes the service. Make it the store's HoldSource (store.SetHolds) and Run it.
func New(st *store.Store, src Source, log *slog.Logger) (*Service, error) {
	if st == nil || src == nil || log == nil {
		return nil, errors.New("retention: a store, a source and a logger are required")
	}
	return &Service{st: st, src: src, log: log, now: time.Now, policies: map[string]known{}, clear: map[store.Mailbox]time.Time{}}, nil
}

// BeforeRemoval has f told of the messages of a mailbox a sweep is about to remove; an error leaves them for the next
// sweep. Call it before Run.
func (s *Service) BeforeRemoval(f func(store.Mailbox, []store.Message) error) { s.before = f }

// fresh returns the tenant's policy when it was read in the last StaleAfter and a live tenant has the store.
func (s *Service) fresh(tenant string) (Policy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.policies[tenant]
	if !ok || !k.found || s.now().Sub(k.at) > StaleAfter {
		return Policy{}, false
	}
	return k.p, true
}

// Held is the store's question: is the mailbox on hold? Yes unless a fresh policy says no.
func (s *Service) Held(mb store.Mailbox) bool {
	p, ok := s.fresh(mb.Tenant)
	return !ok || p.Holds(mb.ID)
}

// Refresh reads the policy of every tenant in the store. A tenant whose policy cannot be read keeps the one it had,
// until it is stale.
func (s *Service) Refresh(ctx context.Context) {
	tenants, err := s.st.Tenants()
	if err != nil {
		s.log.Error("retention: the store's tenants cannot be listed", "error", err.Error())
		return
	}
	for _, t := range tenants {
		if ctx.Err() != nil {
			return
		}
		p, found, err := s.src.Policy(ctx, t)
		if err == nil && found && !p.Valid() {
			err = errors.New("a policy out of its limits")
		}
		if err != nil {
			s.log.Warn("retention: the policy cannot be read; the tenant's mailboxes are kept as if on hold once it is stale", "store_tenant", t, "error", err.Error())
			s.forgetClear(t) // a break in what the policy says
			continue
		}
		s.mu.Lock()
		s.policies[t] = known{p: p, found: found, at: s.now()}
		for mb := range s.clear {
			if mb.Tenant == t && (!found || p.Holds(mb.ID)) {
				delete(s.clear, mb) // on hold again, if only for a minute: the wait starts again
			}
		}
		s.mu.Unlock()
	}
}

// Sweep applies every fresh policy once: what is past it is expunged, and what lifted holds kept is released.
func (s *Service) Sweep(ctx context.Context) {
	tenants, err := s.st.Tenants()
	if err != nil {
		s.log.Error("retention: the store's tenants cannot be listed", "error", err.Error())
		return
	}
	for _, t := range tenants {
		if ctx.Err() != nil {
			return
		}
		p, ok := s.fresh(t)
		if !ok {
			s.forgetClear(t) // a break: a lifted hold counts its ReleaseAfter again from the next fresh policy
			continue
		}
		if p.TrashDays > 0 || p.JunkDays > 0 || p.MailDays > 0 {
			mailboxes, err := s.st.MailboxIDs(t)
			if err != nil {
				s.log.Error("retention: the tenant's mailboxes cannot be listed", "store_tenant", t, "error", err.Error())
			}
			for _, id := range mailboxes {
				if ctx.Err() != nil {
					return
				}
				s.sweepMailbox(store.Mailbox{Tenant: t, ID: id}, p)
			}
		}
		s.release(t, p)
	}
}

// expired reports whether a message in a folder of the role is past the policy at now. A message indexed before
// M8.3 has no record of when it came into its folder (Added is zero); in Trash and Junk its days count from
// firstSweep, when the sweep first saw its mailbox (work item #969), never from its internal date, so old mail there
// does not go at once on the first sweep. With firstSweep zero (it could not be read or kept) such a message stays.
func expired(p Policy, role string, m store.Message, now, firstSweep time.Time) bool {
	days := 0
	switch role {
	case "trash":
		days = p.TrashDays
	case "junk":
		days = p.JunkDays
	}
	if days > 0 {
		in := m.Added
		if in.IsZero() && !firstSweep.IsZero() {
			in = firstSweep
			if m.InternalDate.After(in) {
				in = m.InternalDate
			}
		}
		if !in.IsZero() && in.Before(now.AddDate(0, 0, -days)) {
			return true
		}
	}
	return p.MailDays > 0 && m.InternalDate.Before(now.AddDate(0, 0, -p.MailDays))
}

// clockSetting is the mailbox setting that keeps when the sweep first saw the mailbox (store.SettingNames).
const clockSetting = "retention"

type clockDoc struct {
	FirstSweep int64 `json:"first_sweep"` // Unix seconds
}

// firstSweep is when the sweep first saw the mailbox, kept in its "retention" setting, so it survives a restart and
// goes with the mailbox's backup; the first sweep writes it. Zero when it cannot be read or written: then mail from
// before M8.3 in Trash and Junk is kept by this sweep.
func (s *Service) firstSweep(mb store.Mailbox, now time.Time) time.Time {
	data, err := s.st.ReadSetting(mb, clockSetting)
	if err == nil {
		var doc clockDoc
		if json.Unmarshal(data, &doc) == nil && doc.FirstSweep > 0 {
			return time.Unix(doc.FirstSweep, 0).UTC()
		}
		s.log.Warn("retention: the mailbox's first sweep time is unreadable; it starts again", "store_tenant", mb.Tenant, "mailbox", mb.ID)
	} else if !errors.Is(err, fs.ErrNotExist) {
		s.log.Error("retention: the mailbox's first sweep time cannot be read", "store_tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
		return time.Time{}
	}
	data, _ = json.Marshal(clockDoc{FirstSweep: now.Unix()})
	if err := s.st.WriteSetting(mb, clockSetting, data); err != nil {
		s.log.Error("retention: the mailbox's first sweep time cannot be kept", "store_tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
		return time.Time{}
	}
	return time.Unix(now.Unix(), 0).UTC()
}

func (s *Service) sweepMailbox(mb store.Mailbox, p Policy) {
	h, err := s.st.Open(mb)
	if err != nil {
		s.log.Error("retention: a mailbox cannot be opened", "store_tenant", mb.Tenant, "mailbox", mb.ID, "error", err.Error())
		return
	}
	now := s.now()
	var first time.Time
	if p.TrashDays > 0 || p.JunkDays > 0 {
		first = s.firstSweep(mb, now)
	}
	budget := maxExpungePerMailbox
	for _, fi := range h.Folders() {
		if budget == 0 {
			return
		}
		if p.MailDays == 0 && !(fi.Role == "trash" && p.TrashDays > 0) && !(fi.Role == "junk" && p.JunkDays > 0) {
			continue
		}
		msgs, err := h.Messages(fi.ID)
		if err != nil {
			s.log.Error("retention: a folder cannot be read", "store_tenant", mb.Tenant, "mailbox", mb.ID, "folder", fi.ID, "error", err.Error())
			continue
		}
		var uids []uint32
		var past []store.Message
		for _, m := range msgs {
			if len(uids) == budget {
				break
			}
			if expired(p, fi.Role, m, now, first) {
				uids, past = append(uids, m.UID), append(past, m)
			}
		}
		if s.before != nil && len(past) > 0 {
			if err := s.before(mb, past); err != nil {
				s.log.Warn("retention: messages past the policy are left for the next sweep", "store_tenant", mb.Tenant, "mailbox", mb.ID, "folder", fi.ID, "error", err.Error())
				continue
			}
		}
		removed := 0
		for len(uids) > 0 {
			n := min(len(uids), expungeBatch)
			done, err := h.Expunge(fi.ID, uids[:n])
			removed += len(done)
			if err != nil {
				s.log.Error("retention: messages past the policy cannot be expunged", "store_tenant", mb.Tenant, "mailbox", mb.ID, "folder", fi.ID, "error", err.Error())
				break
			}
			uids = uids[n:]
		}
		budget -= removed
		if removed > 0 {
			s.log.Info("retention: messages past the policy expunged", "store_tenant", mb.Tenant, "mailbox", mb.ID, "folder", fi.ID, "role", fi.Role,
				"messages", removed, "trash_days", p.TrashDays, "junk_days", p.JunkDays, "mail_days", p.MailDays, "on_hold", s.Held(mb))
		}
	}
}

// release removes what the holds of the tenant's mailboxes kept, for each mailbox the policy has said for
// ReleaseAfter is not on hold.
func (s *Service) release(tenant string, p Policy) {
	held, err := s.st.HeldMailboxes(tenant)
	if err != nil {
		s.log.Error("retention: the tenant's hold areas cannot be listed", "store_tenant", tenant, "error", err.Error())
		return
	}
	now := s.now()
	for _, id := range held {
		mb := store.Mailbox{Tenant: tenant, ID: id}
		s.mu.Lock()
		if p.Holds(id) {
			delete(s.clear, mb)
			s.mu.Unlock()
			continue
		}
		since, seen := s.clear[mb]
		if !seen {
			s.clear[mb] = now
		}
		s.mu.Unlock()
		if !seen || now.Sub(since) < ReleaseAfter {
			continue
		}
		n, err := s.st.ReleaseHold(mb)
		if err != nil {
			s.log.Error("retention: what a lifted hold kept cannot be removed", "store_tenant", tenant, "mailbox", id, "error", err.Error())
			continue
		}
		s.mu.Lock()
		delete(s.clear, mb)
		s.mu.Unlock()
		if n > 0 {
			s.log.Info("retention: what a lifted hold kept was removed", "store_tenant", tenant, "mailbox", id, "messages", n)
		}
	}
}

func (s *Service) forgetClear(tenant string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for mb := range s.clear {
		if mb.Tenant == tenant {
			delete(s.clear, mb)
		}
	}
}

// Run reads the policies every RefreshEvery and sweeps every SweepEvery, the first sweep after the first reading,
// until ctx ends.
func (s *Service) Run(ctx context.Context) {
	s.Refresh(ctx)
	s.Sweep(ctx)
	refresh := time.NewTicker(RefreshEvery)
	defer refresh.Stop()
	sweep := time.NewTicker(SweepEvery)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-refresh.C:
			s.Refresh(ctx)
		case <-sweep.C:
			s.Sweep(ctx)
		}
	}
}
