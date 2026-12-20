// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Remove icons (work item #1495 of the plan "Mailkern: domain icons from logo.dev"): a tenant's owner presses it on
// the Domain icons page, or the tenant is erased, and the control plane asks mk-mail over the internal port
// (Handler). Then:
//
//   - the tenant's own references go: its state (the domains seen, what logo.dev answered, its cursors and backoff);
//   - its own store is emptied: every icon there, so nothing of it is left on disk;
//   - in the shared store of the operator key (#1498), an icon of one of its domains is deleted, with what logo.dev
//     answered for it, only when no other tenant references that domain. Another tenant's state is read for that
//     only, and the answer says nothing of it.
//
// A lookup job of the tenant, or the shared one, that is running is stopped first and waited for, and none starts
// until the removal is done, so no run writes its state back over it. Turning the setting on again fetches the icons
// anew, as nothing of them is kept.

// Removed is what a removal did: the icons the tenant held, now gone from its view (no domain).
type Removed struct {
	Icons int
}

// Remove removes a tenant's icons by its store id.
func (r *Runner) Remove(ctx context.Context, tenant string) (Removed, error) {
	if !store.ValidStoreID(tenant) {
		return Removed{}, errors.New("domainicons: not a store id")
	}
	// one removal at a time: two that each held one of the marks could otherwise wait for each other
	r.removeMu.Lock()
	defer r.removeMu.Unlock()
	release, err := r.hold(ctx, tenant, sharedJob)
	if err != nil {
		return Removed{}, err
	}
	defer release()
	defer func() {
		// a tick that asked for its list before now does not run the tenant from it
		r.mu.Lock()
		r.seq++
		r.removed[tenant] = r.seq
		r.mu.Unlock()
	}()

	s, err := loadState(r.store, tenant)
	if err != nil {
		return Removed{}, fmt.Errorf("domainicons: the state cannot be read: %w", err)
	}
	found, _ := s.counts()

	// The shared store first: the tenant's state is what says which of its domains are its own to let go, so it is
	// removed last, and a removal cut short is done again in full.
	if len(s.Domains) > 0 {
		if err := r.letGoShared(tenant, s); err != nil {
			return Removed{}, err
		}
	}
	own, err := r.store.TenantIcons(tenant).Empty()
	if err != nil {
		return Removed{}, fmt.Errorf("domainicons: the tenant's icons cannot be removed: %w", err)
	}
	r.log.Info("domain icons: removed", "tenant", tenant, "icons", max(found, own))
	return Removed{Icons: max(found, own)}, nil
}

// letGoShared deletes from the shared store what only this tenant references: the icon and the record of each of
// its domains that no other tenant's state holds.
func (r *Runner) letGoShared(tenant string, s *tenantState) error {
	shared := r.store.SharedIcons()
	ss, err := loadStateOf(shared)
	if err != nil {
		return fmt.Errorf("domainicons: the shared state cannot be read: %w", err)
	}
	mine := map[string]bool{}
	for d := range s.Domains {
		if ss.Domains[d] != nil {
			mine[d] = true
		}
	}
	if len(mine) == 0 {
		return nil
	}
	others, err := r.store.Tenants()
	if err != nil {
		return fmt.Errorf("domainicons: the tenants cannot be listed: %w", err)
	}
	for _, o := range others {
		if o == tenant || len(mine) == 0 {
			continue
		}
		st, err := loadState(r.store, o)
		if err != nil {
			// one that cannot be read may reference any: nothing is deleted from the shared store this time
			return fmt.Errorf("domainicons: another tenant's state cannot be read: %w", err)
		}
		for d := range st.Domains {
			delete(mine, d)
		}
	}
	for d := range mine {
		if err := shared.Remove(d); err != nil {
			return fmt.Errorf("domainicons: a shared icon cannot be removed: %w", err)
		}
		delete(ss.Domains, d)
	}
	if err := ss.saveTo(shared); err != nil {
		return fmt.Errorf("domainicons: the shared state cannot be written: %w", err)
	}
	return nil
}

// removalPoll is how often a removal looks again at a mark held without a job (not expected: removals are one at a
// time).
const removalPoll = 50 * time.Millisecond

// hold takes the running marks of the named jobs, stopping and waiting for each one that runs, so no job of them
// runs until release is called.
func (r *Runner) hold(ctx context.Context, names ...string) (release func(), err error) {
	held := map[string]bool{}
	release = func() {
		r.mu.Lock()
		for n := range held {
			delete(r.running, n)
		}
		r.mu.Unlock()
	}
	for len(held) < len(names) {
		var wait []chan struct{}
		var busyHeld bool
		r.mu.Lock()
		for _, n := range names {
			if held[n] {
				continue
			}
			if !r.running[n] {
				r.running[n] = true
				held[n] = true
				continue
			}
			if j := r.jobs[n]; j != nil {
				j.cancel()
				wait = append(wait, j.done)
			} else {
				busyHeld = true // another removal holds it
			}
		}
		r.mu.Unlock()
		for _, d := range wait {
			select {
			case <-d:
			case <-ctx.Done():
				release()
				return nil, ctx.Err()
			}
		}
		if busyHeld && len(wait) == 0 {
			if err := sleep(ctx, removalPoll); err != nil {
				release()
				return nil, err
			}
		}
	}
	return release, nil
}
