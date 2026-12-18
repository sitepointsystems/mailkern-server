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

// Litigation hold (M8.3, docs/MAILSERVER.md, section 7): while a mailbox is on hold, nothing removed from it is
// lost. Every message that Expunge or DeleteFolder removes, whoever asks (a client, the retention sweep), is kept
// first in the mailbox's hold area, outside the mailbox, so no folder and no client sees it:
//
//	tenants/<tenant id>/holds/<mailbox id>/<blob id>.eml   the message's file: a second name of the same file
//	tenants/<tenant id>/holds/<mailbox id>/<blob id>.json  its folder, dates and size when it was removed
//
// The copy is a hard link made before the index record that removes the message, so a crash leaves the message
// in its folder and in the hold area, never in neither; when a link cannot be made the file is copied, and when
// that fails too the removal fails and the message stays where it was. A message kept once is not kept again.
// The hold area is not counted in the mailbox's quota. Whether a mailbox is on hold is the HoldSource's to say, at
// once and from memory, as it is asked with the mailbox's lock held; one that cannot say answers that it is.
// When the hold is lifted, ReleaseHold removes what was kept.

// HoldSource says whether a mailbox is on litigation hold. It must answer at once, without waiting on a network,
// and answer true whenever it does not know.
type HoldSource interface {
	Held(mb Mailbox) bool
}

// Limits of the hold area.
const (
	maxHeldNote = 4 << 10
	// MaxHeldList is the most kept messages HeldCopies lists at once.
	MaxHeldList = 100_000
)

// ErrHoldFailed is a removal refused because the message could not be kept for the mailbox's litigation hold.
var ErrHoldFailed = errors.New("store: the message could not be kept for the mailbox's litigation hold")

// SetHolds sets where the store learns which mailboxes are on hold; nil, the default, puts none on hold. Call it
// before the store is used.
func (s *Store) SetHolds(h HoldSource) { s.holds = h }

func (s *Store) onHold(mb Mailbox) bool { return s.holds != nil && s.holds.Held(mb) }

// HeldCopy is one message a litigation hold kept.
type HeldCopy struct {
	Blob string `json:"-"`
	// Folder is the name of the folder it was removed from.
	Folder       string    `json:"folder"`
	InternalDate time.Time `json:"internal_date"`
	Removed      time.Time `json:"removed"`
	Size         int64     `json:"size"`
}

// keepLocked keeps msgs, about to be removed from the folder named folder, in the hold area when the mailbox is on
// hold. Call it with h.mu held, before the records that remove them.
func (h *Handle) keepLocked(msgs []Message, folder string) error {
	if len(msgs) == 0 || !h.s.onHold(h.mb) {
		return nil
	}
	return h.s.holdCopies(h.mb, h.mb, msgs, folder)
}

// holdCopies keeps messages of the mailbox from in the hold area of the mailbox into; call it with the lock of into's
// handle held.
func (s *Store) holdCopies(from, into Mailbox, msgs []Message, folder string) error {
	dir, err := Path(s.root, Loc{Kind: KindHold, Mailbox: into})
	if err != nil {
		return err
	}
	if err := s.realDirs(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrHoldFailed, err)
	}
	if err := s.mkdirs(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrHoldFailed, err)
	}
	now := s.now().UTC().Truncate(time.Second)
	linked := false
	for _, m := range msgs {
		dst, _ := Path(s.root, Loc{Kind: KindHeldCopy, Mailbox: into, Blob: m.Blob})
		notePath, _ := Path(s.root, Loc{Kind: KindHeldNote, Mailbox: into, Blob: m.Blob})
		if _, err := s.fs.Lstat(dst); err == nil {
			if _, err := s.fs.Lstat(notePath); err == nil {
				continue // kept already, at its first removal
			}
			// kept by a removal that failed before its note: the note is written now
		} else {
			src, err := Path(s.root, Loc{Kind: KindBlob, Mailbox: from, Blob: m.Blob})
			if err != nil {
				return err
			}
			if err := s.fs.Link(src, dst); err != nil {
				if err := s.copyToHold(src, dst); err != nil {
					return fmt.Errorf("%w: %v", ErrHoldFailed, err)
				}
			} else {
				linked = true
			}
		}
		note, _ := json.Marshal(HeldCopy{Folder: folder, InternalDate: m.InternalDate.UTC(), Removed: now, Size: m.Size})
		if err := s.writeAtomic(notePath, func(w io.Writer) error { _, err := w.Write(note); return err }); err != nil {
			return fmt.Errorf("%w: %v", ErrHoldFailed, err)
		}
	}
	if linked {
		if err := s.fs.SyncDir(dir); err != nil {
			return fmt.Errorf("%w: %v", ErrHoldFailed, err)
		}
	}
	return nil
}

// copyToHold copies a message's file into the hold area, for a file system without hard links.
func (s *Store) copyToHold(src, dst string) error {
	r, err := s.fs.Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	return s.writeAtomic(dst, func(w io.Writer) error {
		_, err := io.Copy(w, io.LimitReader(r, maxBlobSize+1))
		return err
	})
}

// MailboxIDs lists the mailboxes of a tenant in the store, sorted.
func (s *Store) MailboxIDs(tenant string) ([]string, error) {
	dir, err := Path(s.root, Loc{Kind: KindMailboxes, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return nil, err
	}
	ids, _, err := s.listIDs(dir)
	return ids, err
}

// HeldMailboxes lists the mailboxes of a tenant that have a hold area, sorted.
func (s *Store) HeldMailboxes(tenant string) ([]string, error) {
	dir, err := Path(s.root, Loc{Kind: KindHolds, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return nil, err
	}
	ids, _, err := s.listIDs(dir)
	return ids, err
}

// HeldCopies lists what the hold area of a mailbox keeps, by blob id, at most MaxHeldList; unknown counts what is
// in it and not the store's. A message whose note is missing or unreadable is listed with its size alone.
func (s *Store) HeldCopies(mb Mailbox) (held []HeldCopy, unknown int, err error) {
	dir, err := Path(s.root, Loc{Kind: KindHold, Mailbox: mb})
	if err != nil {
		return nil, 0, err
	}
	if err := s.realDirs(dir); err != nil {
		return nil, 0, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if id, ok := strings.CutSuffix(name, ".json"); ok && ValidBlobID(id) {
			continue
		}
		id, ok := strings.CutSuffix(name, ".eml")
		if !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
			unknown++
			continue
		}
		if len(held) >= MaxHeldList {
			break
		}
		c := HeldCopy{}
		notePath, _ := Path(s.root, Loc{Kind: KindHeldNote, Mailbox: mb, Blob: id})
		if data, err := s.readFile(notePath, maxHeldNote); err == nil {
			_ = json.Unmarshal(data, &c)
		}
		if info, err := e.Info(); err == nil {
			c.Size = info.Size()
		}
		c.Blob = id
		held = append(held, c)
	}
	slices.SortFunc(held, func(a, b HeldCopy) int { return strings.Compare(a.Blob, b.Blob) })
	return held, unknown, nil
}

// OpenHeldCopy opens a kept message's file for reading.
func (s *Store) OpenHeldCopy(mb Mailbox, blob string) (io.ReadCloser, error) {
	p, err := Path(s.root, Loc{Kind: KindHeldCopy, Mailbox: mb, Blob: blob})
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, err
	}
	info, err := s.fs.Lstat(p)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("store: a kept message's path is not a regular file")
	}
	return s.fs.Open(p)
}

// ReleaseHold removes what a lifted hold kept of the mailbox: every kept message, its note, then the hold area. It
// does nothing while the mailbox is on hold, asked again with the mailbox's lock held, so no removal can be kept
// into an area that is going. It returns how many messages it removed.
func (s *Store) ReleaseHold(mb Mailbox) (int, error) {
	if !mb.Valid() {
		return 0, errBadID
	}
	h, err := s.Open(mb)
	if err != nil {
		return 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.onHold(mb) {
		return 0, nil
	}
	dir, _ := Path(s.root, Loc{Kind: KindHold, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return 0, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		kind := KindHeldCopy
		id, ok := strings.CutSuffix(name, ".eml")
		if !ok {
			kind = KindHeldNote
			id, ok = strings.CutSuffix(name, ".json")
		}
		if !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
			continue // not the store's: left for a person to look at
		}
		p, _ := Path(s.root, Loc{Kind: kind, Mailbox: mb, Blob: id})
		if err := s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("store: %w", err)
		}
		if kind == KindHeldCopy {
			removed++
		}
	}
	if err := s.fs.SyncDir(dir); err != nil {
		return removed, fmt.Errorf("store: %w", err)
	}
	if err := s.fs.Remove(dir); err == nil { // an area with something unknown in it stays
		holds, _ := Path(s.root, Loc{Kind: KindHolds, Mailbox: Mailbox{Tenant: mb.Tenant}})
		_ = s.fs.SyncDir(holds)
	}
	return removed, nil
}
