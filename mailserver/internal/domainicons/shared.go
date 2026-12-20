// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"context"
	"fmt"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// One icon store per logo.dev account (work item #1498 of the plan "Mailkern: domain icons from logo.dev"). logo.dev
// lets a customer store what its API answers and serve it from its own servers, once per customer. So the tenants
// that the control plane puts on the platform operator's key (Tenant.Account, AccountOperator: the setting on, no key
// of their own, an operator key set) share one store, one cap and one cost:
//
//   - Each tenant gathers its own references as before (its mail, its contacts, without its own domains), into its
//     own state. Only those are its references.
//   - The domains due are those of the references of the tenants on the key, each without what is on that tenant's
//     own never look up list. A tenant that has turned the setting off is not listed, so nothing of its mail is
//     asked for. Each domain is asked at most once for all of them, with the operator key, into the shared store
//     (store.SharedIcons), with the account's cap, spend and pause (the same on each listed tenant).
//   - Then each tenant's own state takes a copy of the shared store's answers for its own references. The webmail
//     is served from those only (Served), never from the shared state, so one tenant cannot learn what another gets
//     mail from.
//   - A tenant that ran on its own key before keeps its icons: they move into the shared store without a lookup, a
//     domain the shared store already holds is kept once, and the tenant's own files go. It can be run again (an
//     interrupted move is picked up at the next run). A tenant that gets its own key back starts its own store
//     again, with its own key (runTenant), as the key owner is the store owner.
//   - The operator key's run is written back once (Control.OperatorReport), and each tenant's counts and the pause
//     to its own status (Control.Report), with nothing spent and no refusal of its own.

// sharedID is the name the operator key's run goes by in the log lines.
const sharedID = "operator"

type member struct {
	t Tenant
	s *tenantState
}

func (r *Runner) runShared(ctx context.Context, tenants []Tenant) {
	now := r.Now()
	acct := tenants[0]
	if acct.Source != SourceAPI && acct.Source != SourceCDN {
		return
	}
	shared := r.store.SharedIcons()
	ss, err := loadStateOf(shared)
	if err != nil {
		r.log.Warn("domain icons: the shared state cannot be read", "error", err.Error())
		return
	}
	var members []member
	for _, t := range tenants {
		if ctx.Err() != nil {
			return
		}
		if !store.ValidStoreID(t.Store) {
			continue
		}
		ids, err := r.store.MailboxIDs(t.Store)
		if err != nil || len(ids) == 0 {
			continue // no mail here yet
		}
		s, err := loadState(r.store, t.Store)
		if err != nil {
			r.log.Warn("domain icons: the state cannot be read", "tenant", t.ID, "error", err.Error())
			continue
		}
		if s.Account != AccountOperator {
			if err := r.moveToShared(t, s, ss); err != nil {
				r.log.Warn("domain icons: the icons cannot be moved to the shared store", "tenant", t.ID, "error", err.Error())
				continue // tried again next run
			}
		}
		r.gather(t, s, now)
		members = append(members, member{t, s})
	}
	if len(members) == 0 {
		return
	}

	// The references of the tenants on the key, each without its own never look up list.
	for _, rec := range ss.Domains {
		rec.Seen, rec.Contact = 0, false
	}
	for _, m := range members {
		never := ownSet(m.t.Never)
		for d, rec := range m.s.Domains {
			if never[d] {
				continue
			}
			sr := ss.Domains[d]
			if sr == nil {
				if len(ss.Domains) >= MaxDomains {
					continue
				}
				sr = &domainRec{}
				ss.Domains[d] = sr
			}
			sr.Seen, sr.Contact = max(sr.Seen, rec.Seen), sr.Contact || rec.Contact
		}
	}
	ss.prune(now, r.Window)

	x := &run{r: r, s: ss, icons: shared, keyOf: r.control.OperatorKey,
		t: Tenant{ID: sharedID, Account: AccountOperator, Source: acct.Source, Cap: acct.Cap, Spent: acct.Spent}}
	paused := !acct.PausedUntil.IsZero() && acct.PausedUntil.After(now)
	if paused {
		x.report.PausedUntil, x.report.PausedReason = acct.PausedUntil, acct.PausedReason // nothing is sent until it ends
	} else {
		x.do(ctx, now)
	}
	if err := ss.saveTo(shared); err != nil {
		r.log.Warn("domain icons: the shared state cannot be written", "error", err.Error())
	}
	if !paused {
		x.report.IconsFound, x.report.WithoutLogo = ss.counts()
		if err := r.control.OperatorReport(context.WithoutCancel(ctx), x.report); err != nil {
			r.log.Warn("domain icons: the operator key's status did not reach the control plane", "error", err.Error())
		}
	}

	for _, m := range members {
		for d, rec := range m.s.Domains {
			if sr := ss.Domains[d]; sr != nil {
				rec.State, rec.Checked, rec.Source, rec.ETag = sr.State, sr.Checked, sr.Source, sr.ETag
			} else {
				rec.State, rec.Checked, rec.Source, rec.ETag = "", 0, "", ""
			}
		}
		m.s.Account = AccountOperator
		if err := m.s.save(r.store, m.t.Store); err != nil {
			r.log.Warn("domain icons: the state cannot be written", "tenant", m.t.ID, "error", err.Error())
		}
		rep := Report{PausedUntil: x.report.PausedUntil, PausedReason: x.report.PausedReason}
		rep.IconsFound, rep.WithoutLogo = m.s.counts()
		if err := r.control.Report(context.WithoutCancel(ctx), m.t.ID, rep); err != nil {
			r.log.Warn("domain icons: the status did not reach the control plane", "tenant", m.t.ID, "error", err.Error())
		}
	}
}

// moveToShared moves a tenant's icons from its own store into the shared one (the migration of #1498): what logo.dev
// answered comes along, so nothing is asked again; a domain the shared store has an icon for already is kept once.
// The shared state is written before the tenant's own files go, so an interrupted move is picked up again. The
// tenant's state is marked AccountOperator by the caller once it is written.
func (r *Runner) moveToShared(t Tenant, s *tenantState, ss *tenantState) error {
	own, shared := r.store.TenantIcons(t.Store), r.store.SharedIcons()
	var moved []string
	for d, rec := range s.Domains {
		if rec.State == "" {
			continue
		}
		sr := ss.Domains[d]
		if sr != nil && sr.State == stateFound {
			if rec.State == stateFound {
				moved = append(moved, d) // kept once: the shared one
			}
			continue
		}
		if sr == nil && len(ss.Domains) >= MaxDomains {
			continue
		}
		if rec.State == stateFound {
			png, err := own.Read(d)
			if err != nil {
				rec.State, rec.Checked = "", 0 // no file after all: asked again
				continue
			}
			if err := shared.Write(d, png); err != nil {
				return fmt.Errorf("an icon: %w", err)
			}
			moved = append(moved, d)
		}
		if sr == nil {
			sr = &domainRec{}
			ss.Domains[d] = sr
		}
		sr.State, sr.Checked, sr.Source, sr.ETag = rec.State, rec.Checked, rec.Source, rec.ETag
	}
	if err := ss.saveTo(shared); err != nil {
		return fmt.Errorf("the shared state: %w", err)
	}
	for _, d := range moved {
		if err := own.Remove(d); err != nil {
			r.log.Warn("domain icons: a moved icon cannot be removed from the tenant's store", "tenant", t.ID, "error", err.Error())
		}
	}
	if len(moved) > 0 {
		r.log.Info("domain icons: moved to the shared store", "tenant", t.ID, "icons", len(moved))
	}
	return nil
}
