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
	"strings"
	"time"
)

// The erasure of an erased mailbox (work item #1546, slice S1): the control plane erased the mailbox's rows, and
// everything mk-mail keeps under its store id goes too. It is a removal (removal.go) with no owner: nothing is moved.
//
//   - BeginRemoval with Erase set refuses a mailbox on litigation hold, or one whose hold area is not empty
//     (ErrOnHold), writes the note and closes the mailbox: from then on Open and every handle refuse (ErrGone).
//   - FinishRemoval counts what there is, from what the indexes say, and writes the counts into the note. It then
//     removes, in this order, the word index, the mailbox's directory (blobs, folders, settings, imports), its
//     uploads, its quarantine, its hold directory and its calendar and contacts accounts. Then it writes the
//     tombstone, tenants/<tenant>/erased/<mailbox>.json, and removes the note last. Every step can be done again, so
//     one that a crash cut short goes on where it stopped (PendingRemovals after a start).
//   - The tombstone holds the erasure's id, its dates and counts, never a name, a subject or an address. It closes
//     the mailbox at every start, so nothing is ever made again under its id. A second erasure of it is no error.

// ErrOnHold is a mailbox an erasure may not touch: it is on litigation hold, or its hold area keeps messages.
var ErrOnHold = errors.New("store: the mailbox is on litigation hold")

// AccountStorage is a storage of the mailboxes' calendars or contacts (packages caldav and carddav), as an erasure
// uses it.
type AccountStorage interface {
	// CountAccount counts the account's objects, from what its indexes say; it writes nothing.
	CountAccount(mb Mailbox) (int, error)
	// RemoveAccount removes everything of the account; one that is not there is no error.
	RemoveAccount(mb Mailbox) error
	// CountTenant counts the objects of all the tenant's accounts, as CountAccount does (#1569).
	CountTenant(tenant string) (int, error)
	// RemoveTenant removes all the tenant's accounts and their directory, at once unreachable and crash-safe; a
	// tenant that has none is no error (#1569).
	RemoveTenant(tenant string) error
	// ListAccounts lists every account there is, with the date of its directory, for the sweep of leftovers (#1573).
	ListAccounts() ([]AccountDir, error)
}

// AccountDir is one account directory of a calendar or contacts storage.
type AccountDir struct {
	Mailbox  Mailbox
	Modified time.Time
}

// SetAccountStorages gives the storages of the calendars and the contacts an erasure removes a mailbox's accounts
// from; either may be nil when it is not in use. Call it before the first erasure.
func (s *Store) SetAccountStorages(calendars, contacts AccountStorage) {
	s.calendars, s.contacts = calendars, contacts
}

// ErasureCounts is what an erasure found, for the audit: numbers only.
type ErasureCounts struct {
	Messages        int     `json:"messages"`
	Bytes           int64   `json:"bytes"`
	Folders         int     `json:"folders"`
	Quarantined     int     `json:"quarantined"`
	CalendarObjects int     `json:"calendar_objects"`
	Contacts        int     `json:"contacts"`
	Seconds         float64 `json:"seconds"`
}

// Erasure is an erased mailbox's tombstone.
type Erasure struct {
	ID     string        `json:"id"`
	Since  time.Time     `json:"since"`
	Done   time.Time     `json:"done"`
	Counts ErasureCounts `json:"counts"`
}

const maxTombstone = 4 << 10

// ValidErasureID reports whether id is an erasure's id as the control plane makes it: "era_" and a ULID.
func ValidErasureID(id string) bool {
	rest, ok := strings.CutPrefix(id, "era_")
	if !ok || len(rest) != 26 {
		return false
	}
	for _, c := range rest {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' && c != 'I' && c != 'L' && c != 'O' && c != 'U') {
			return false
		}
	}
	return true
}

// Erased returns the tombstone of an erased mailbox; fs.ErrNotExist when it is not erased.
func (s *Store) Erased(mb Mailbox) (Erasure, error) {
	var e Erasure
	p, err := Path(s.root, Loc{Kind: KindErased, Mailbox: mb})
	if err != nil {
		return e, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return e, err
	}
	if info, err := s.fs.Lstat(p); err != nil {
		return e, err
	} else if !info.Mode().IsRegular() {
		return e, errors.New("store: a tombstone is not a regular file")
	}
	data, err := s.readFile(p, maxTombstone)
	if err != nil {
		return e, err
	}
	if err := json.Unmarshal(data, &e); err != nil || !ValidErasureID(e.ID) {
		return e, errors.New("store: a tombstone is damaged")
	}
	return e, nil
}

// ErasedMailboxes are the mailboxes with a tombstone.
func (s *Store) ErasedMailboxes() ([]Mailbox, error) {
	tenants, err := s.Tenants()
	if err != nil {
		return nil, err
	}
	var out []Mailbox
	for _, t := range tenants {
		dir, _ := Path(s.root, Loc{Kind: KindErasures, Mailbox: Mailbox{Tenant: t}})
		if err := s.realDirs(dir); err != nil {
			return nil, err
		}
		entries, err := s.fs.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
		for _, e := range entries {
			if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && ValidStoreID(id) && e.Type().IsRegular() {
				out = append(out, Mailbox{Tenant: t, ID: id})
			}
		}
	}
	return out, nil
}

// held reports whether an erasure may not touch the mailbox: it is on hold, or its hold area has anything in it.
func (s *Store) held(mb Mailbox) (bool, error) {
	if s.onHold(mb) {
		return true, nil
	}
	dir, _ := Path(s.root, Loc{Kind: KindHold, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return true, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("store: %w", err)
	}
	return len(entries) > 0, nil
}

// beginErase is BeginRemoval of an erasure. A mailbox erased already, or being removed, is no error.
func (s *Store) beginErase(mb Mailbox, r Removal) error {
	if !mb.Valid() || r.Owner != (Mailbox{}) || r.Keep || !ValidErasureID(r.Erasure) {
		return errBadID
	}
	if s.gone(mb) {
		return nil
	}
	if _, err := s.Erased(mb); err == nil {
		s.setGone(mb, true)
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if held, err := s.held(mb); err != nil {
		return err
	} else if held {
		return ErrOnHold
	}
	r = Removal{Erase: true, Erasure: r.Erasure, Since: s.now().UTC().Truncate(time.Second)}
	if h := s.opened(mb); h != nil {
		h.mu.Lock() // a change under way ends first; every later one sees the mailbox gone
		defer h.mu.Unlock()
	}
	if err := s.writeRemoval(mb, r); err != nil {
		return err
	}
	s.setGone(mb, true)
	return nil
}

// finishErase is FinishRemoval of an erasure; s.removing is held.
func (s *Store) finishErase(mb Mailbox, r Removal) error {
	if r.Counts == nil {
		c := s.countErase(mb, true)
		r.Counts = &c
		if err := s.writeRemoval(mb, r); err != nil {
			return err
		}
	}
	if held, err := s.held(mb); err != nil { // a hold set since the beginning keeps everything
		return err
	} else if held {
		return ErrOnHold
	}
	s.CloseSearch(mb) // a change of the index under way would write into the directory again
	for _, k := range []Kind{KindSearch, KindMailbox, KindUploads, KindQuarantine, KindHold} {
		dir, _ := Path(s.root, Loc{Kind: k, Mailbox: mb})
		if err := s.realDirs(dir); err != nil {
			return err
		}
		if err := s.removeTree(dir); err != nil {
			return err
		}
	}
	s.forgetHeld(mb.Tenant) // #1549: the mailbox's held files are gone; the tenant's total is counted again
	for _, st := range []AccountStorage{s.calendars, s.contacts} {
		if st != nil {
			if err := st.RemoveAccount(mb); err != nil {
				return err
			}
		}
	}
	for _, k := range []Kind{KindMailboxes, KindQuarantines, KindHolds} {
		dir, _ := Path(s.root, Loc{Kind: k, Mailbox: mb})
		if err := s.fs.SyncDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("store: %w", err)
		}
	}
	s.handlesMu.Lock()
	s.leaveTenant(s.handles[mb]) // #1550: its mail is off the tenant's storage count
	delete(s.handles, mb)
	s.handlesMu.Unlock()
	done := s.now().UTC().Truncate(time.Second)
	e := Erasure{ID: r.Erasure, Since: r.Since, Done: done, Counts: *r.Counts}
	e.Counts.Seconds = done.Sub(r.Since).Seconds()
	dir, _ := Path(s.root, Loc{Kind: KindErasures, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return err
	}
	if err := s.mkdir(dir); err != nil {
		return err
	}
	tomb, _ := Path(s.root, Loc{Kind: KindErased, Mailbox: mb})
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := s.writeAtomic(tomb, func(w io.Writer) error { _, err := w.Write(data); return err }); err != nil {
		return err
	}
	note, _ := Path(s.root, Loc{Kind: KindRemoval, Mailbox: mb})
	if err := s.fs.Remove(note); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	return s.fs.SyncDir(filepath.Dir(note))
}

// countErase counts what a closed mailbox has, from its indexes. What cannot be read is not counted, and does not
// stop the erasure: it goes with the rest. Without dav its calendars and contacts are not counted (a tenant's
// erasure counts them by tenant).
func (s *Store) countErase(mb Mailbox, dav bool) ErasureCounts {
	var c ErasureCounts
	trouble := 0
	if h, err := s.openClosed(mb); err == nil {
		c.Folders = len(h.list.Folders)
		for _, fi := range h.list.Folders {
			f, err := h.load(fi.ID)
			if err != nil {
				trouble++
				continue
			}
			c.Messages += len(f.msgs)
			for _, m := range f.msgs {
				c.Bytes += m.Size
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		trouble++
	}
	dir, _ := Path(s.root, Loc{Kind: KindQuarantine, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		trouble++
	} else if entries, err := s.fs.ReadDir(dir); err == nil {
		for _, e := range entries {
			if id, ok := strings.CutSuffix(e.Name(), ".eml"); ok && ValidBlobID(id) && e.Type().IsRegular() {
				c.Quarantined++
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		trouble++
	}
	if !dav {
		if trouble > 0 {
			s.log.Warn("mail store: an erasure could not count all it removes", "unreadable", trouble)
		}
		return c
	}
	if s.calendars != nil {
		n, err := s.calendars.CountAccount(mb)
		c.CalendarObjects = n
		if err != nil {
			trouble++
		}
	}
	if s.contacts != nil {
		n, err := s.contacts.CountAccount(mb)
		c.Contacts = n
		if err != nil {
			trouble++
		}
	}
	if trouble > 0 {
		s.log.Warn("mail store: an erasure could not count all it removes", "unreadable", trouble)
	}
	return c
}
