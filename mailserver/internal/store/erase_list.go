// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"
)

// What the store knows of its erasures (#1570), for the internal erase call: which are under way, which are done,
// and whether a mailbox is erased.

// ErasureState is one erasure the store knows of. Mailbox.ID is empty for a tenant's.
type ErasureState struct {
	Mailbox Mailbox
	Erasure Erasure
	// Done is false while it is begun and not finished.
	Done bool
}

// Erasures lists every erasure begun or done that the store still knows of: the tenants' and the mailboxes'.
func (s *Store) Erasures() ([]ErasureState, error) {
	var out []ErasureState
	tenants, err := s.ErasedTenants()
	if err != nil {
		return nil, err
	}
	for _, t := range tenants {
		e, err := s.TenantErased(t)
		if err != nil {
			return nil, err
		}
		out = append(out, ErasureState{Mailbox: Mailbox{Tenant: t}, Erasure: e, Done: !e.Done.IsZero()})
	}
	pending, err := s.PendingRemovals()
	if err != nil {
		return nil, err
	}
	for _, mb := range pending {
		r, err := s.readRemoval(mb)
		if err != nil {
			return nil, err
		}
		if r.Erase {
			out = append(out, ErasureState{Mailbox: mb, Erasure: Erasure{ID: r.Erasure, Since: r.Since}})
		}
	}
	erased, err := s.ErasedMailboxes()
	if err != nil {
		return nil, err
	}
	for _, mb := range erased {
		e, err := s.Erased(mb)
		if err != nil {
			return nil, err
		}
		out = append(out, ErasureState{Mailbox: mb, Erasure: e, Done: true})
	}
	return out, nil
}

// IsErased reports whether the mailbox is erased or being erased: its own erasure or its tenant's. A mailbox removed
// as a linked account's copy is not.
func (s *Store) IsErased(mb Mailbox) bool {
	if !mb.Valid() {
		return false
	}
	s.goneMu.RLock()
	tenant := s.erasedTenants[mb.Tenant]
	s.goneMu.RUnlock()
	if tenant {
		return true
	}
	if _, err := s.Erased(mb); err == nil {
		return true
	}
	r, err := s.readRemoval(mb)
	return err == nil && r.Erase
}

// MailboxErasure returns the state of the mailbox's erasure; fs.ErrNotExist when none is begun.
func (s *Store) MailboxErasure(mb Mailbox) (ErasureState, error) {
	if e, err := s.Erased(mb); err == nil {
		return ErasureState{Mailbox: mb, Erasure: e, Done: true}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return ErasureState{}, err
	}
	r, err := s.readRemoval(mb)
	if err != nil {
		return ErasureState{}, err
	}
	if !r.Erase {
		return ErasureState{}, fs.ErrNotExist
	}
	st := ErasureState{Mailbox: mb, Erasure: Erasure{ID: r.Erasure, Since: r.Since}}
	if r.Counts != nil {
		st.Erasure.Counts = *r.Counts
	}
	return st, nil
}

// TenantErasure returns the state of the tenant's erasure; fs.ErrNotExist when none is begun.
func (s *Store) TenantErasure(tenant string) (ErasureState, error) {
	e, err := s.TenantErased(tenant)
	if err != nil {
		return ErasureState{}, err
	}
	return ErasureState{Mailbox: Mailbox{Tenant: tenant}, Erasure: e, Done: !e.Done.IsZero()}, nil
}

// Leftover is a tenant's (Mailbox.ID empty) or a mailbox's directories in the store and the account storages, not
// erased, for the sweep of leftovers (#1573). Modified is the newest date of its directories, so one being made, or
// in use, is young.
type Leftover struct {
	Mailbox  Mailbox
	Modified time.Time
}

// Leftovers lists the tenants and mailboxes the store or its account storages have anything of and that are not
// erased or being erased, sorted, tenants before their mailboxes. It writes nothing.
func (s *Store) Leftovers() ([]Leftover, error) {
	newest := map[Mailbox]time.Time{}
	see := func(mb Mailbox, at time.Time) {
		if was, ok := newest[mb]; !ok || at.After(was) {
			newest[mb] = at
		}
	}
	tenants, err := s.Tenants()
	if err != nil {
		return nil, err
	}
	for _, t := range tenants {
		dir, _ := Path(s.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: t}})
		info, err := s.fs.Lstat(dir)
		if err != nil {
			continue // removed a moment ago
		}
		see(Mailbox{Tenant: t}, info.ModTime())
		ids, err := s.tenantMailboxes(t)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			mb := Mailbox{Tenant: t, ID: id}
			for _, k := range []Kind{KindMailbox, KindQuarantine, KindHold, KindUploads} {
				p, _ := Path(s.root, Loc{Kind: k, Mailbox: mb})
				if info, err := s.fs.Lstat(p); err == nil {
					see(mb, info.ModTime())
				}
			}
		}
	}
	for _, st := range []AccountStorage{s.calendars, s.contacts} {
		if st == nil {
			continue
		}
		list, err := st.ListAccounts()
		if err != nil {
			return nil, err
		}
		for _, a := range list {
			see(a.Mailbox, a.Modified)
			see(Mailbox{Tenant: a.Mailbox.Tenant}, a.Modified)
		}
	}
	out := make([]Leftover, 0, len(newest))
	for mb, at := range newest {
		if mb.ID == "" {
			if s.tenantErased(mb.Tenant) {
				continue
			}
		} else if s.IsErased(mb) {
			continue
		}
		out = append(out, Leftover{Mailbox: mb, Modified: at})
	}
	slices.SortFunc(out, func(a, b Leftover) int {
		if c := strings.Compare(a.Mailbox.Tenant, b.Mailbox.Tenant); c != 0 {
			return c
		}
		return strings.Compare(a.Mailbox.ID, b.Mailbox.ID)
	})
	return out, nil
}

func (s *Store) tenantErased(tenant string) bool {
	s.goneMu.RLock()
	defer s.goneMu.RUnlock()
	return s.erasedTenants[tenant]
}

// TenantHeld reports whether a mailbox of the tenant is on hold or keeps messages in its hold area.
func (s *Store) TenantHeld(tenant string) (bool, error) { return s.tenantHeld(tenant) }

// PruneTombstones removes the tombstones of erasures done before cutoff (#1572, decision E4): by then no backup that
// still holds the erased mail is left, so no restore can bring it back. A tenant's erasure not done yet keeps its
// note. It answers how many went.
func (s *Store) PruneTombstones(cutoff time.Time) (int, error) {
	n := 0
	tenants, err := s.ErasedTenants()
	if err != nil {
		return 0, err
	}
	for _, t := range tenants {
		e, err := s.readTenantErasure(t)
		if err != nil || e.Done.IsZero() || !e.Done.Before(cutoff) {
			continue
		}
		p, _ := Path(s.root, Loc{Kind: KindTenantErased, Mailbox: Mailbox{Tenant: t}})
		if err := s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, err
		}
		n++
	}
	mailboxes, err := s.ErasedMailboxes()
	if err != nil {
		return n, err
	}
	for _, mb := range mailboxes {
		e, err := s.Erased(mb)
		if err != nil || !e.Done.Before(cutoff) {
			continue
		}
		p, _ := Path(s.root, Loc{Kind: KindErased, Mailbox: mb})
		if err := s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, err
		}
		n++
	}
	return n, nil
}

// HoldAreaEmpty reports whether nothing is kept in the mailbox's hold area and it is not on hold: whether an erasure
// may take it.
func (s *Store) HoldAreaEmpty(mb Mailbox) (bool, error) {
	held, err := s.held(mb)
	return !held, err
}
