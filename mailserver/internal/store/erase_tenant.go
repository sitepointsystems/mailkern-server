// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The erasure of an erased tenant (work item #1569, slice S2 of #1546): the control plane erased the tenant's rows,
// and everything mk-mail keeps under its store id goes too.
//
//   - BeginTenantErasure refuses a tenant one of whose mailboxes is on litigation hold, or keeps messages in its hold
//     area (ErrOnHold). It writes the note erased/<tenant>.json under the store's root and closes every mailbox of
//     the tenant: from then on Open and every handle refuse (ErrGone), and nothing is made again under its id.
//   - FinishTenantErasure counts what there is and writes the counts into the note, renames tenants/<tenant> to
//     trash/<tenant> in one step, so all of it is unreachable at once, removes the tenant's calendar and contacts
//     accounts, removes the trash tree and then writes the date it was done into the note, which stays as the
//     tenant's tombstone. Every step can be done again, so one a crash cut short goes on where it stopped
//     (PendingTenantErasures after a start).
//   - The note holds the erasure's id, its dates and counts: never a name, a subject or an address.

// tenantErasure is a tenant's note, and once Done is set its tombstone.
type tenantErasure struct {
	ID     string         `json:"id"`
	Since  time.Time      `json:"since"`
	Done   time.Time      `json:"done,omitzero"`
	Counts *ErasureCounts `json:"counts,omitempty"`
}

func (s *Store) setTenantGone(tenant string) {
	s.goneMu.Lock()
	defer s.goneMu.Unlock()
	s.erasedTenants[tenant] = true
}

func (s *Store) readTenantErasure(tenant string) (tenantErasure, error) {
	var e tenantErasure
	p, err := Path(s.root, Loc{Kind: KindTenantErased, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return e, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return e, err
	}
	if info, err := s.fs.Lstat(p); err != nil {
		return e, err
	} else if !info.Mode().IsRegular() {
		return e, errors.New("store: a tenant's tombstone is not a regular file")
	}
	data, err := s.readFile(p, maxTombstone)
	if err != nil {
		return e, err
	}
	if err := json.Unmarshal(data, &e); err != nil || !ValidErasureID(e.ID) {
		return e, errors.New("store: a tenant's tombstone is damaged")
	}
	return e, nil
}

func (s *Store) writeTenantErasure(tenant string, e tenantErasure) error {
	dir, _ := Path(s.root, Loc{Kind: KindTenantErasures})
	if err := s.realDirs(dir); err != nil {
		return err
	}
	if err := s.mkdir(dir); err != nil {
		return err
	}
	p, err := Path(s.root, Loc{Kind: KindTenantErased, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return s.writeAtomic(p, func(w io.Writer) error { _, err := w.Write(data); return err })
}

// TenantErased returns an erased tenant's tombstone; fs.ErrNotExist when no erasure of it is begun. Done is zero
// while the erasure is not finished.
func (s *Store) TenantErased(tenant string) (Erasure, error) {
	e, err := s.readTenantErasure(tenant)
	if err != nil {
		return Erasure{}, err
	}
	out := Erasure{ID: e.ID, Since: e.Since, Done: e.Done}
	if e.Counts != nil {
		out.Counts = *e.Counts
	}
	return out, nil
}

// ErasedTenants are the tenants whose erasure is begun or done, sorted.
func (s *Store) ErasedTenants() ([]string, error) {
	dir, _ := Path(s.root, Loc{Kind: KindTenantErasures})
	if err := s.realDirs(dir); err != nil {
		return nil, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	var out []string
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && ValidStoreID(id) && e.Type().IsRegular() {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// PendingTenantErasures are the tenants whose erasure is begun and not finished.
func (s *Store) PendingTenantErasures() ([]string, error) {
	all, err := s.ErasedTenants()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range all {
		e, err := s.readTenantErasure(t)
		if err != nil {
			return nil, err
		}
		if e.Done.IsZero() {
			out = append(out, t)
		}
	}
	return out, nil
}

// tenantMailboxes are the ids of the tenant's mailboxes the store has anything of: a directory, a quarantine or a
// hold area.
func (s *Store) tenantMailboxes(tenant string) ([]string, error) {
	var out []string
	for _, k := range []Kind{KindMailboxes, KindQuarantines, KindHolds} {
		dir, _ := Path(s.root, Loc{Kind: k, Mailbox: Mailbox{Tenant: tenant}})
		ids, _, err := s.listIDs(dir)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// tenantHeld reports whether an erasure may not touch the tenant: one of its mailboxes is on hold or keeps messages
// in its hold area.
func (s *Store) tenantHeld(tenant string) (bool, error) {
	ids, err := s.tenantMailboxes(tenant)
	if err != nil {
		return true, err
	}
	for _, id := range ids {
		if held, err := s.held(Mailbox{Tenant: tenant, ID: id}); err != nil || held {
			return true, err
		}
	}
	return false, nil
}

// tenantHandles are the open handles of the tenant's mailboxes.
func (s *Store) tenantHandles(tenant string) []*Handle {
	s.handlesMu.Lock()
	defer s.handlesMu.Unlock()
	var out []*Handle
	for mb, h := range s.handles {
		if mb.Tenant == tenant {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b *Handle) int { return strings.Compare(a.mb.ID, b.mb.ID) })
	return out
}

// BeginTenantErasure begins the erasure of the tenant: ErrOnHold, and nothing changed, when a mailbox of it is on
// hold. A tenant whose erasure is begun already, or done, is no error; a tenant the store never had gets its
// tombstone all the same, so nothing is ever made under its id.
func (s *Store) BeginTenantErasure(tenant, erasure string) error {
	if !ValidStoreID(tenant) || !ValidErasureID(erasure) {
		return errBadID
	}
	if _, err := s.readTenantErasure(tenant); err == nil {
		s.setTenantGone(tenant)
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if held, err := s.tenantHeld(tenant); err != nil {
		return err
	} else if held {
		return ErrOnHold
	}
	for _, h := range s.tenantHandles(tenant) {
		h.mu.Lock() // a change under way ends first; every later one sees the mailbox gone
		defer h.mu.Unlock()
	}
	if err := s.writeTenantErasure(tenant, tenantErasure{ID: erasure, Since: s.now().UTC().Truncate(time.Second)}); err != nil {
		return err
	}
	s.setTenantGone(tenant)
	return nil
}

// FinishTenantErasure carries out the erasure BeginTenantErasure began: it returns once nothing of the tenant is
// left but its tombstone, or with the error that stopped it, and can then be called again. One done already is no
// error.
func (s *Store) FinishTenantErasure(tenant string) error {
	s.removing.Lock()
	defer s.removing.Unlock()
	e, err := s.readTenantErasure(tenant)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("store: no erasure of this tenant is begun")
	}
	if err != nil {
		return err
	}
	if !e.Done.IsZero() {
		return nil
	}
	live, _ := Path(s.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: tenant}})
	trash, _ := Path(s.root, Loc{Kind: KindTrash})
	gone, _ := Path(s.root, Loc{Kind: KindTrashTenant, Mailbox: Mailbox{Tenant: tenant}})
	tenants, _ := Path(s.root, Loc{Kind: KindTenants})
	for _, d := range []string{tenants, live, trash} {
		if err := s.realDirs(d); err != nil {
			return err
		}
	}
	_, statErr := s.fs.Lstat(live)
	there := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", statErr)
	}
	if there {
		ids, err := s.tenantMailboxes(tenant)
		if err != nil {
			return err
		}
		if e.Counts == nil {
			c := ErasureCounts{}
			for _, id := range ids {
				m := s.countErase(Mailbox{Tenant: tenant, ID: id}, false)
				c.Messages += m.Messages
				c.Bytes += m.Bytes
				c.Folders += m.Folders
				c.Quarantined += m.Quarantined
			}
			s.countTenantDAV(tenant, &c)
			e.Counts = &c
			if err := s.writeTenantErasure(tenant, e); err != nil {
				return err
			}
		}
		if held, err := s.tenantHeld(tenant); err != nil { // a hold set since the beginning keeps everything
			return err
		} else if held {
			return ErrOnHold
		}
		for _, id := range ids {
			s.CloseSearch(Mailbox{Tenant: tenant, ID: id})
		}
		for _, h := range s.tenantHandles(tenant) {
			s.CloseSearch(h.mb)
		}
		if err := s.mkdir(trash); err != nil {
			return err
		}
		if err := s.removeTree(gone); err != nil { // never there, unless the store was copied over
			return err
		}
		if err := s.fs.Rename(live, gone); err != nil {
			return fmt.Errorf("store: %w", err)
		}
		s.forgetHeld(tenant) // #1549: its held files are gone with it
		if err := s.fs.SyncDir(tenants); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	} else if e.Counts == nil {
		c := ErasureCounts{}
		s.countTenantDAV(tenant, &c)
		e.Counts = &c
		if err := s.writeTenantErasure(tenant, e); err != nil {
			return err
		}
	}
	for _, st := range []AccountStorage{s.calendars, s.contacts} {
		if st != nil {
			if err := st.RemoveTenant(tenant); err != nil {
				return err
			}
		}
	}
	if err := s.removeTree(gone); err != nil {
		return err
	}
	if err := s.fs.SyncDir(trash); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	s.handlesMu.Lock()
	for mb := range s.handles {
		if mb.Tenant == tenant {
			delete(s.handles, mb)
		}
	}
	s.forgetTenantUsage(tenant) // #1550: none of its mailboxes is left
	s.handlesMu.Unlock()
	e.Done = s.now().UTC().Truncate(time.Second)
	e.Counts.Seconds = e.Done.Sub(e.Since).Seconds()
	return s.writeTenantErasure(tenant, e)
}

// countTenantDAV adds the tenant's calendar objects and contacts to c.
func (s *Store) countTenantDAV(tenant string, c *ErasureCounts) {
	trouble := 0
	if s.calendars != nil {
		n, err := s.calendars.CountTenant(tenant)
		c.CalendarObjects = n
		if err != nil {
			trouble++
		}
	}
	if s.contacts != nil {
		n, err := s.contacts.CountTenant(tenant)
		c.Contacts = n
		if err != nil {
			trouble++
		}
	}
	if trouble > 0 {
		s.log.Warn("mail store: a tenant's erasure could not count all it removes", "unreadable", trouble)
	}
}
