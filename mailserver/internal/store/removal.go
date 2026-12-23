// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"time"
)

// The removal of a mailbox that is a copy of another (a linked account's, work item #1033): the messages go into the
// mailbox of the person it belongs to, or are deleted, and then nothing of it is left on disk.
//
//   - BeginRemoval checks that it can be done, writes it down and closes the mailbox: from then on Open and every
//     handle of it refuse (ErrGone), so nothing is added to it any more. What it wrote,
//     tenants/<tenant id>/removals/<mailbox id>.json, is there until the removal is done.
//   - FinishRemoval carries it out. Every step can be done again, so one that a crash or an error cut short goes on
//     where it stopped (PendingRemovals after a start); a message is in the person's mailbox once, under a reference
//     made from where it came from.
//   - Kept messages keep their folder, below the removal's Folder, their date, flags and keywords. A message's file
//     gets a second name there (a hard link, or a copy where none can be made) before the mailbox's own goes. The
//     person's quota is checked once, at the beginning, so a removal never stops half-way for it.
//   - A litigation hold on either mailbox keeps what is deleted, in the hold area of the person's mailbox, named as
//     it would have been kept; what the mailbox's own hold area has goes there too.

// Removal is how a mailbox is removed.
type Removal struct {
	// Owner is the mailbox the messages belong to, of the same tenant: where they go when Keep is set.
	Owner Mailbox `json:"owner"`
	Keep  bool    `json:"keep"`
	// Folder is the folder of Owner the kept folders go below.
	Folder string `json:"folder"`
	// Moved is set once every message is where it belongs: only the files are left to remove.
	Moved bool      `json:"moved,omitempty"`
	Since time.Time `json:"since"`

	// Erase makes it an erasure (#1546, erase.go): a removal with no Owner, where nothing is moved and everything of
	// the mailbox goes. Erasure is the erasure's id, from the control plane; Counts what there was, counted once
	// before anything is removed.
	Erase   bool           `json:"erase,omitempty"`
	Erasure string         `json:"erasure,omitempty"`
	Counts  *ErasureCounts `json:"counts,omitempty"`
}

// ErrGone is a mailbox that is removed, or being removed.
var ErrGone = errors.New("store: the mailbox is removed")

const maxRemovalNote = 8 << 10

// gone reports whether the mailbox is removed, or being removed.
func (s *Store) gone(mb Mailbox) bool {
	s.goneMu.RLock()
	defer s.goneMu.RUnlock()
	return s.removals[mb] || s.erasedTenants[mb.Tenant]
}

// Gone reports whether a mailbox is removed since the start, or being removed. It may be asked with any lock held.
func (s *Store) Gone(mb Mailbox) bool { return s.gone(mb) }

func (s *Store) setGone(mb Mailbox, on bool) {
	s.goneMu.Lock()
	defer s.goneMu.Unlock()
	if on {
		s.removals[mb] = true
	} else {
		delete(s.removals, mb)
	}
}

// PendingRemovals are the mailboxes whose removal is begun and not finished.
func (s *Store) PendingRemovals() ([]Mailbox, error) {
	tenants, err := s.Tenants()
	if err != nil {
		return nil, err
	}
	var out []Mailbox
	for _, t := range tenants {
		dir, _ := Path(s.root, Loc{Kind: KindRemovals, Mailbox: Mailbox{Tenant: t}})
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

// loadRemovals closes, at the start, the mailboxes whose removal is begun.
func (s *Store) loadRemovals() error {
	list, err := s.PendingRemovals()
	if err != nil {
		return err
	}
	for _, mb := range list {
		s.setGone(mb, true)
	}
	erased, err := s.ErasedMailboxes()
	if err != nil {
		return err
	}
	for _, mb := range erased {
		s.setGone(mb, true)
	}
	tenants, err := s.ErasedTenants()
	if err != nil {
		return err
	}
	for _, t := range tenants {
		s.setTenantGone(t)
	}
	return nil
}

func (s *Store) readRemoval(mb Mailbox) (Removal, error) {
	var r Removal
	p, err := Path(s.root, Loc{Kind: KindRemoval, Mailbox: mb})
	if err != nil {
		return r, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return r, err
	}
	data, err := s.readFile(p, maxRemovalNote)
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(data, &r)
	switch {
	case err != nil:
	case r.Erase:
		if r.Owner == (Mailbox{}) && !r.Keep && ValidErasureID(r.Erasure) {
			return r, nil
		}
	case r.Owner.Valid() && r.Owner.Tenant == mb.Tenant && r.Owner != mb:
		return r, nil
	}
	return r, errors.New("store: a removal's note is damaged")
}

func (s *Store) writeRemoval(mb Mailbox, r Removal) error {
	p, err := Path(s.root, Loc{Kind: KindRemoval, Mailbox: mb})
	if err != nil {
		return err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.writeAtomic(p, func(w io.Writer) error { _, err := w.Write(data); return err })
}

// keptFolder is the owner's folder for a folder of the removed mailbox.
func keptFolder(under, name string) string {
	if rest, ok := strings.CutPrefix(name, inboxName); ok && (rest == "" || strings.HasPrefix(rest, FolderDelimiter)) {
		name = "Inbox" + rest
	}
	if full, err := CheckFolderName(under + FolderDelimiter + name); err == nil {
		return full
	}
	return under + FolderDelimiter + name[strings.LastIndex(name, FolderDelimiter)+1:] // too deep or too long with one more level
}

// BeginRemoval begins the removal of mb. An error leaves everything as it was: ErrOverQuota when the owner's mailbox
// has no room for what is kept, ErrTooManyFolders when it cannot have the folders, ErrFolderFull when one would hold
// too many messages. A mailbox whose removal is begun already, or done, is no error.
func (s *Store) BeginRemoval(mb Mailbox, r Removal) error {
	if r.Erase {
		return s.beginErase(mb, r)
	}
	if !mb.Valid() || !r.Owner.Valid() || r.Owner == mb || r.Owner.Tenant != mb.Tenant {
		return errBadID
	}
	under, err := CheckFolderName(r.Folder)
	if err != nil || strings.Contains(under, FolderDelimiter) || under == inboxName {
		return ErrFolderName
	}
	r.Folder, r.Moved, r.Since = under, false, s.now().UTC().Truncate(time.Second)
	if s.gone(mb) {
		return nil
	}
	h, err := s.Open(mb)
	if err != nil {
		return err
	}
	owner, err := s.Open(r.Owner)
	if err != nil {
		return err
	}
	if r.Keep {
		bytes, messages := h.Usage()
		if !owner.fitsAll(bytes, messages) {
			return ErrOverQuota
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	names := map[string]int{}
	for _, fi := range h.list.Folders {
		f, err := h.folder(fi.ID)
		if err != nil {
			if r.Keep || s.onHold(mb) || s.onHold(r.Owner) {
				return err // its messages are not known, so they cannot be kept
			}
			continue
		}
		if len(f.msgs) > 0 {
			names[keptFolder(under, fi.Name)] += len(f.msgs)
		}
	}
	if r.Keep {
		if err := owner.takesFolders(names); err != nil {
			return err
		}
	}
	if err := s.writeRemoval(mb, r); err != nil {
		return err
	}
	s.setGone(mb, true)
	return nil
}

// fitsAll reports whether that much more mail is within the mailbox's quota.
func (h *Handle) fitsAll(bytes int64, messages int) bool {
	q := h.s.quotaOf(h.mb)
	h.s.countPool(q, h.mb)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.within(q, bytes, messages)
}

// takesFolders reports whether the mailbox can have those folders with that many more messages in each.
func (h *Handle) takesFolders(names map[string]int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	missing := map[string]bool{}
	for name, n := range names {
		if i := h.indexOf(name); i >= 0 {
			f, err := h.folder(h.list.Folders[i].ID)
			if err != nil {
				return err
			}
			n += len(f.msgs)
		}
		if n > MaxMessagesPerFolder {
			return ErrFolderFull
		}
		parts := strings.Split(name, FolderDelimiter)
		for i := range parts {
			if p := strings.Join(parts[:i+1], FolderDelimiter); h.indexOf(p) < 0 {
				missing[p] = true
			}
		}
	}
	if len(h.list.Folders)+len(missing) > MaxFolders {
		return ErrTooManyFolders
	}
	return nil
}

// FinishRemoval carries out the removal of mb that BeginRemoval began: it returns once nothing of the mailbox is left,
// or with the error that stopped it, and can then be called again. One that is done already is no error.
func (s *Store) FinishRemoval(mb Mailbox) error {
	s.removing.Lock() // one at a time: two would do each other's work
	defer s.removing.Unlock()
	r, err := s.readRemoval(mb)
	if errors.Is(err, fs.ErrNotExist) {
		if s.gone(mb) {
			return nil
		}
		return errors.New("store: no removal of this mailbox is begun")
	}
	if err != nil {
		return err
	}
	if r.Erase {
		return s.finishErase(mb, r)
	}
	if !r.Moved {
		if err := s.moveOut(mb, r); err != nil {
			return err
		}
		r.Moved = true
		if err := s.writeRemoval(mb, r); err != nil {
			return err
		}
	}
	s.CloseSearch(mb) // a change of the index under way would write into the directory again
	for _, k := range []Kind{KindMailbox, KindUploads, KindQuarantine, KindHold} {
		dir, _ := Path(s.root, Loc{Kind: k, Mailbox: mb})
		if err := s.realDirs(dir); err != nil {
			return err
		}
		if err := s.removeTree(dir); err != nil {
			return err
		}
	}
	s.handlesMu.Lock()
	s.leaveTenant(s.handles[mb]) // #1550: its mail is off the tenant's storage count
	delete(s.handles, mb)
	s.handlesMu.Unlock()
	note, _ := Path(s.root, Loc{Kind: KindRemoval, Mailbox: mb})
	if err := s.fs.Remove(note); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	return s.fs.SyncDir(filepath.Dir(note))
}

// moveOut puts the messages of a closed mailbox where they belong.
func (s *Store) moveOut(mb Mailbox, r Removal) error {
	owner, err := s.Open(r.Owner)
	if err != nil {
		return err
	}
	if !r.Keep && !s.onHold(mb) && !s.onHold(r.Owner) {
		return s.moveHeld(mb, owner, r.Folder) // the rest is deleted, whatever state it is in
	}
	h, err := s.openClosed(mb)
	if err != nil {
		return err
	}
	for _, fi := range h.list.Folders {
		f, err := h.load(fi.ID)
		if err != nil {
			return err
		}
		if len(f.msgs) == 0 {
			continue
		}
		name := keptFolder(r.Folder, fi.Name)
		if !r.Keep {
			if err := s.keepHeld(mb, owner, f.msgs, name); err != nil {
				return err
			}
			continue
		}
		to, ok := owner.FolderByName(name)
		if !ok {
			if to, err = owner.CreateFolder(name); err != nil {
				return err
			}
		}
		for _, m := range f.msgs {
			if err := s.takeOver(mb, owner, to.ID, m); err != nil {
				return err
			}
		}
	}
	return s.moveHeld(mb, owner, r.Folder)
}

// openClosed reads a closed mailbox's folder list, for its removal alone: the handle is in no session's hands.
func (s *Store) openClosed(mb Mailbox) (*Handle, error) {
	h := &Handle{s: s, mb: mb, folders: map[string]*folder{}, broken: map[string]error{}, changes: newChangeLog()}
	h.changes.notify = func() {}
	p, _ := Path(s.root, Loc{Kind: KindFolderList, Mailbox: mb})
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, err
	}
	data, err := s.readFile(p, maxFolderList)
	if err != nil {
		return nil, err
	}
	h.list, err = parseFolderList(data)
	return h, err
}

// takeOver puts a message of a closed mailbox into a folder of the owner's, once.
func (s *Store) takeOver(from Mailbox, owner *Handle, folder string, m Message) error {
	sum := sha256.Sum256([]byte("mailkern removed mailbox v1\x00" + from.Tenant + "\x00" + from.ID + "\x00" + m.Blob))
	blob := hex.EncodeToString(sum[:16])
	ref := ImportRef(blob)
	if done, err := owner.HasSpoolRef(folder, ref); err != nil || done {
		return err
	}
	src, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: from, Blob: m.Blob})
	dst, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: owner.mb, Blob: blob})
	if err := s.linkOrCopy(src, dst); err != nil {
		return err
	}
	ti := owner.messageThreadInfo(blob)
	owner.mu.Lock()
	defer owner.mu.Unlock()
	f, err := owner.folder(folder)
	if err != nil {
		return err
	}
	_, err = owner.appendWithin(Quota{}, f, blob, m.Size, m.InternalDate, m.Flags, m.Keywords, ref, ti)
	return err
}

// linkOrCopy makes dst a second name of the file src, or a copy of it; one that is there already is left as it is.
func (s *Store) linkOrCopy(src, dst string) error {
	dir := filepath.Dir(dst)
	if err := s.realDirs(dir); err != nil {
		return err
	}
	if info, err := s.fs.Lstat(dst); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("store: a message's path is not a regular file")
		}
		return nil
	}
	if info, err := s.fs.Lstat(src); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("store: a message's file cannot be kept: %w", errors.Join(err, fs.ErrInvalid))
	}
	if err := s.mkdirs(dir); err != nil {
		return err
	}
	if s.fs.Link(src, dst) == nil {
		return s.fs.SyncDir(dir)
	}
	r, err := s.fs.Open(src)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	defer r.Close()
	return s.writeAtomic(dst, func(w io.Writer) error {
		_, err := io.Copy(w, io.LimitReader(r, maxBlobSize+1))
		return err
	})
}

// keepHeld keeps messages of a closed mailbox in the owner's hold area, as removed from the folder named folder.
func (s *Store) keepHeld(from Mailbox, owner *Handle, msgs []Message, folder string) error {
	owner.mu.Lock() // as for every change of a hold area (ReleaseHold)
	defer owner.mu.Unlock()
	return s.holdCopies(from, owner.mb, msgs, folder)
}

// moveHeld moves what a closed mailbox's own hold area has into the owner's.
func (s *Store) moveHeld(from Mailbox, owner *Handle, under string) error {
	held, _, err := s.HeldCopies(from)
	if err != nil || len(held) == 0 {
		return err
	}
	owner.mu.Lock()
	defer owner.mu.Unlock()
	for _, c := range held {
		src, _ := Path(s.root, Loc{Kind: KindHeldCopy, Mailbox: from, Blob: c.Blob})
		dst, _ := Path(s.root, Loc{Kind: KindHeldCopy, Mailbox: owner.mb, Blob: c.Blob})
		note, _ := Path(s.root, Loc{Kind: KindHeldNote, Mailbox: owner.mb, Blob: c.Blob})
		if err := s.linkOrCopy(src, dst); err != nil {
			return err
		}
		c.Folder = under + FolderDelimiter + c.Folder
		data, _ := json.Marshal(c)
		if err := s.writeAtomic(note, func(w io.Writer) error { _, err := w.Write(data); return err }); err != nil {
			return err
		}
	}
	return nil
}

// removeTree removes a directory of a closed mailbox and all that is in it; a link in it goes, never what it names.
func (s *Store) removeTree(dir string) error {
	info, err := s.fs.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if info.IsDir() {
		entries, err := s.fs.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		for _, e := range entries {
			if err := s.removeTree(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	if err := s.fs.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}
