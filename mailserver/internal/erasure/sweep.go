// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package erasure

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/backup"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The sweep of leftovers (work item #1573, the addendum of #1546's plan): once after each start and then once a day,
// it finds what the store and the calendar and contacts storages keep of tenants and mailboxes the control plane no
// longer knows, the leftovers of erasures from before the erase call or of one it missed, and erases them through the
// same erasure (Eraser.Erase), with an erasure id of its own.
//
// It erases only what is all of these: the control plane answers unknown for it; its directories are older than a
// day, by their own dates, so a mailbox being made is never taken; and it has no hold. When the control plane does
// not answer, the round stops: unknown is never assumed. It logs one line a round with its counts and never an
// address; what it erased keeps a tombstone, as every erasure does. A second round changes nothing.
//
// It asks about everything before it erases anything (#1772). When too much is unknown (tooMuchUnknown), the control
// plane's database is more likely empty, wrong or an older dump than right: the round erases nothing, logs an error
// and raises the alarm on /healthz (Status), until a later round finds the answers believable.

// AlarmTooMuchUnknown is the alarm of a round that erased nothing because too much of the store is unknown.
const AlarmTooMuchUnknown = "too_much_unknown"

// Sweep timings and limits.
const (
	SweepEvery = 24 * time.Hour
	// SweepMinAge is how old a leftover's directories must be before the sweep takes it.
	SweepMinAge = 24 * time.Hour
	// TombstoneKeep is how long a tombstone stops a restore from bringing erased mail back (#1572, decision E4): the
	// backup sets' default retention and 30 days more. The sweep prunes older ones.
	TombstoneKeep = time.Duration(backup.DefaultDays+30) * 24 * time.Hour
	// A round erases nothing when more than SweepMaxUnknown stores and more than SweepMaxUnknownPercent of them all
	// are unknown.
	SweepMaxUnknown        = 2
	SweepMaxUnknownPercent = 10
)

// SweepReport is one round's counts.
type SweepReport struct {
	LookedAt   int `json:"looked_at"`
	StillKnown int `json:"still_known"`
	Erased     int `json:"erased"`
	Young      int `json:"skipped_young"`
	Held       int `json:"skipped_hold"`
	Failed     int `json:"failed"`
	// Pruned are the tombstones older than TombstoneKeep that went.
	Pruned int `json:"tombstones_pruned"`
	// Stores are the mailboxes, and the tenants without one; Unknown those the control plane does not know, young and
	// held ones too. The limit is measured on them.
	Stores  int `json:"stores"`
	Unknown int `json:"unknown"`
	// Stopped is set when the control plane did not answer and the round ended there.
	Stopped bool `json:"stopped"`
	// Refused is set when too much is unknown: the round erased nothing.
	Refused bool `json:"refused"`
}

// SweepStatus is the sweep's part of /healthz: the last round in which the control plane answered for everything, so
// a round without its answers never clears an alarm.
type SweepStatus struct {
	Alarm   string     `json:"alarm,omitempty"` // AlarmTooMuchUnknown, or none
	AskedAt *time.Time `json:"asked_at,omitempty"`
	Stores  int        `json:"stores"`
	Unknown int        `json:"unknown"`
}

// Sweeper is the sweep.
type Sweeper struct {
	e   *Eraser
	cp  Control
	log *slog.Logger
	now func() time.Time

	mu     sync.Mutex
	status SweepStatus
}

// NewSweep makes the sweep over e's store, asking cp.
func NewSweep(e *Eraser, cp Control, log *slog.Logger) *Sweeper {
	return &Sweeper{e: e, cp: cp, log: log, now: time.Now}
}

// Run sweeps at once and then every SweepEvery, until ctx ends.
func (s *Sweeper) Run(ctx context.Context) {
	t := time.NewTicker(SweepEvery)
	defer t.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce sweeps once.
func (s *Sweeper) RunOnce(ctx context.Context) SweepReport {
	var r SweepReport
	defer func() {
		s.log.Info("erasure sweep: a round", "looked_at", r.LookedAt, "still_known", r.StillKnown, "erased", r.Erased,
			"skipped_young", r.Young, "skipped_hold", r.Held, "failed", r.Failed, "tombstones_pruned", r.Pruned,
			"stores", r.Stores, "unknown", r.Unknown, "stopped", r.Stopped, "refused", r.Refused)
	}()
	if n, err := s.e.st.PruneTombstones(s.now().Add(-TombstoneKeep)); err != nil {
		s.log.Error("erasure sweep: old tombstones cannot be pruned", "error", err.Error())
		r.Failed++
	} else {
		r.Pruned = n
	}
	if s.cp == nil {
		r.Stopped = true
		return r
	}
	list, err := s.e.st.Leftovers()
	if err != nil {
		s.log.Error("erasure sweep: the store cannot be listed", "error", err.Error())
		r.Failed++
		return r
	}
	mailboxesOf := map[string][]store.Mailbox{}
	for _, l := range list {
		if l.Mailbox.ID != "" {
			mailboxesOf[l.Mailbox.Tenant] = append(mailboxesOf[l.Mailbox.Tenant], l.Mailbox)
		}
	}
	// Ask about everything first: nothing is erased before all the answers are in.
	knows := make(map[store.Mailbox]bool, len(list))
	anyKnown := false
	for _, l := range list {
		if ctx.Err() != nil {
			r.Stopped = true
			return r
		}
		known, err := s.cp.StoreIDKnown(ctx, l.Mailbox.Tenant, l.Mailbox.ID)
		if err != nil {
			r.Stopped = true
			return r
		}
		knows[l.Mailbox] = known
		anyKnown = anyKnown || known
		if l.Mailbox.ID != "" || len(mailboxesOf[l.Mailbox.Tenant]) == 0 {
			r.Stores++
			if !known {
				r.Unknown++
			}
		}
	}
	r.Refused = tooMuchUnknown(r.Stores, r.Unknown, anyKnown)
	s.setStatus(r)
	if r.Refused {
		s.log.Error("erasure sweep: too much of the store is unknown to the control plane, nothing is erased; is its database the right one?",
			"stores", r.Stores, "unknown", r.Unknown)
		return r
	}
	erasedTenant := map[string]bool{}
	for _, l := range list {
		if ctx.Err() != nil {
			r.Stopped = true
			return r
		}
		if erasedTenant[l.Mailbox.Tenant] {
			continue // went with its tenant
		}
		r.LookedAt++
		known := knows[l.Mailbox]
		if l.Mailbox.ID == "" {
			// A tenant's erasure takes all its mailboxes: one the control plane still knows, even under a tenant
			// it does not (odd rows), keeps the whole tenant, and its unknown mailboxes go one by one.
			for _, mb := range mailboxesOf[l.Mailbox.Tenant] {
				known = known || knows[mb]
			}
		}
		if known {
			r.StillKnown++
			continue
		}
		if s.now().Sub(l.Modified) < SweepMinAge {
			r.Young++
			continue
		}
		var held bool
		if l.Mailbox.ID == "" {
			held, err = s.e.st.TenantHeld(l.Mailbox.Tenant)
		} else {
			var empty bool
			empty, err = s.e.st.HoldAreaEmpty(l.Mailbox)
			held = !empty
		}
		if err != nil {
			r.Failed++
			continue
		}
		if held {
			r.Held++
			continue
		}
		_, err = s.e.Erase(ctx, Request{ID: NewErasureID(s.now()), Tenant: l.Mailbox.Tenant, Mailbox: l.Mailbox.ID})
		switch {
		case err == nil:
			r.Erased++
			if l.Mailbox.ID == "" {
				erasedTenant[l.Mailbox.Tenant] = true
			}
		case errors.Is(err, store.ErrOnHold):
			r.Held++
		case errors.Is(err, ErrStillKnown):
			r.StillKnown++
		default:
			r.Failed++
		}
	}
	return r
}

// tooMuchUnknown reports whether the control plane's answers are not to be believed: it knows nothing at all of what is
// here, or more than SweepMaxUnknown stores and more than SweepMaxUnknownPercent of them all are unknown.
func tooMuchUnknown(stores, unknown int, anyKnown bool) bool {
	if unknown == 0 {
		return false
	}
	return !anyKnown || (unknown > SweepMaxUnknown && unknown*100 > stores*SweepMaxUnknownPercent)
}

// setStatus keeps a round in which the control plane answered for everything, for Status.
func (s *Sweeper) setStatus(r SweepReport) {
	at := s.now().UTC()
	st := SweepStatus{AskedAt: &at, Stores: r.Stores, Unknown: r.Unknown}
	if r.Refused {
		st.Alarm = AlarmTooMuchUnknown
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = st
}

// Status is the sweep's state for /healthz.
func (s *Sweeper) Status() SweepStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// crockford is the ULID alphabet.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewErasureID makes an erasure id, "era_" and a ULID of the time at.
func NewErasureID(at time.Time) string {
	var b [16]byte
	ms := uint64(at.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:])
	out := make([]byte, 26)
	// 128 bits as 26 characters of 5 bits, the first one carrying 3
	var acc uint64
	bits := 0
	n := 25
	for i := 15; i >= 0; i-- {
		acc |= uint64(b[i]) << bits
		bits += 8
		for bits >= 5 && n >= 0 {
			out[n] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			n--
		}
	}
	if n >= 0 {
		out[n] = crockford[acc&31]
	}
	return "era_" + string(out)
}
