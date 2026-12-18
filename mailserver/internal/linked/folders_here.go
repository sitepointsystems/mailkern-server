// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Folders changed here follow at the other server (#1155, S3b), after a whole sync, by the folder book (folders.go),
// which holds for each folder there its folder here and the name here both sides last agreed on:
//
//   - A folder made here is made there (CREATE), below the nearest folder above it that the other server has.
//   - A folder renamed or moved here is renamed there (RENAME), with the folders below it, a parent before them.
//   - A folder deleted here deletes the folder there (DELETE), the deepest first, never one with a folder below it there
//     that stays. Nothing else is deleted there: on Gmail DELETE removes the label, and its messages stay in All Mail;
//     on any other server what the folder still holds is moved to the Archive there first, and the folder is deleted
//     once it is empty. Until it is deleted there, the pull leaves the folder alone (Job.Place): it is not made again.
//   - A folder the other server refuses to make stays here only, and is not asked for again. One it refuses to rename is
//     renamed back here, one it refuses to delete is made again here, empty, with the name it had: the two sides are
//     the same again, and nothing is tried again by itself.
//   - Gmail's own folders and the folders with a role are never renamed or deleted there: one renamed here is renamed
//     back, and one deleted here is made again by the pull.
//   - More than half of the folders (and at least massFolders) deleted, or renamed, here at once is not carried out: it
//     looks like a mailbox gone wrong, not like a person's wish. The folders deleted here are made again by the pull,
//     and those renamed keep their names here until fewer are renamed at once.
//   - When the other server cannot be reached, or answers that it cannot now, nothing is undone here: the next sync
//     tries again, and meanwhile a folder deleted here stays deleted and one renamed here keeps its new name.

// place is Job.Place: where a folder of the other server is here, by the book.
func (s *syncer) place(f migrate.Folder) (here string, known bool) {
	b, err := s.book()
	if err != nil {
		return "", false
	}
	e, ok := b.Folders[f.ID]
	switch {
	case !ok:
		return "", false
	case e.Drop:
		return "", true // deleted here: deleted there after the sync
	}
	if fi, ok := folderByID(s.h, e.Here); ok {
		return fi.ID, true
	}
	if !s.mayDrop(b, f.ID, f.Kind) {
		return "", false // made again by its name
	}
	e.Drop = true
	b.Folders[f.ID] = e
	if err := s.writeBook(b); err != nil {
		e.Drop = false
		b.Folders[f.ID] = e
		return "", false
	}
	return "", true
}

// keptThere is a folder of the other server never renamed or deleted from here.
func keptThere(remote string, kind migrate.Kind) bool {
	return systemFolder(remote) || kind != migrate.KindOther || strings.EqualFold(remote, "INBOX")
}

// mayDrop tells whether a folder of the other server whose folder here is gone may be deleted there.
func (s *syncer) mayDrop(b *folderBook, remote string, kind migrate.Kind) bool {
	if keptThere(remote, kind) {
		return false
	}
	missing := 0
	for _, e := range b.Folders {
		if _, ok := folderByID(s.h, e.Here); !ok || e.Drop {
			missing++
		}
	}
	if tooManyGone(missing, len(b.Folders)) {
		s.p.log.Warn("linked account: more than half of the folders are gone here; they are not deleted at the other server", "linked_account", s.a.ID, "folders", missing)
		return false
	}
	return true
}

// remoteOf is the folder there of each folder here the book knows.
func remoteOf(b *folderBook) map[string]string {
	out := map[string]string{}
	for r, e := range b.Folders {
		if !e.Drop {
			out[e.Here] = r
		}
	}
	return out
}

// below is where there a folder here named name goes: the nearest folder above it here that the other server has, and
// the path of names under it.
func below(h *store.Handle, remotes map[string]string, name string) (parent string, path []string) {
	above := ""
	for _, fi := range h.Folders() {
		if r := remotes[fi.ID]; r != "" && len(fi.Name) > len(above) && strings.HasPrefix(name, fi.Name+store.FolderDelimiter) {
			above, parent = fi.Name, r
		}
	}
	rest := name
	if above != "" {
		rest = strings.TrimPrefix(name, above+store.FolderDelimiter)
	}
	return parent, strings.Split(rest, store.FolderDelimiter)
}

// followHere carries out at the other server the folders made, renamed and deleted here, after a whole sync.
func (s *syncer) followHere(ctx context.Context) error {
	placed, kinds, whole := s.p.engine.Placed(s.a.Store, s.origin)
	if !whole || len(placed) == 0 || s.partial {
		return nil
	}
	b, err := s.book()
	if err != nil {
		return err
	}
	changed := false
	// deleted here since the pull: deleted there, by the same rules as at the pull
	for r, e := range b.Folders {
		if _, ok := folderByID(s.h, e.Here); !ok && !e.Drop {
			if _, listed := placed[r]; listed && s.mayDrop(b, r, kinds[r]) {
				e.Drop = true
				b.Folders[r] = e
				changed = true
			}
		}
	}
	steps := []func() (bool, error){
		func() (bool, error) { return s.dropThere(ctx, b) },
		func() (bool, error) { return s.renameThere(ctx, b, kinds) },
		func() (bool, error) { return s.makeThere(ctx, b) },
	}
	for _, step := range steps {
		c, err := step()
		changed = changed || c
		if err != nil {
			if changed {
				_ = s.writeBook(b)
			}
			return err
		}
	}
	if !changed {
		return nil
	}
	return s.writeBook(b)
}

// archiveThere is the folder there placed at the Archive here, "" when none is.
func (s *syncer) archiveThere(b *folderBook) string {
	for _, fi := range s.h.Folders() {
		if fi.Role == "archive" {
			return remoteOf(b)[fi.ID]
		}
	}
	return ""
}

// dropThere deletes there the folders deleted here, the deepest first.
func (s *syncer) dropThere(ctx context.Context, b *folderBook) (changed bool, err error) {
	var drops []string
	for r, e := range b.Folders {
		if e.Drop {
			drops = append(drops, r)
		}
	}
	slices.SortFunc(drops, func(x, y string) int { return -cmpDepth(b.Folders[x].Name, b.Folders[y].Name) })
	for _, r := range drops {
		e := b.Folders[r]
		stays := false
		for k := range b.Folders {
			stays = stays || s.src.Under(k, r) && !b.Folders[k].Drop
		}
		if stays {
			continue // a folder below it there stays: it stays too
		}
		if !s.src.Gmail() {
			// on Gmail DELETE takes the label only; elsewhere it takes the messages with it: they go to the Archive first
			st, err := s.src.State(ctx, r)
			if errors.Is(err, imap.ErrChanged) {
				delete(b.Folders, r) // gone there already
				changed = true
				continue
			}
			if err != nil {
				return changed, err
			}
			if st.Exists > 0 {
				archive := s.archiveThere(b)
				if archive == "" || archive == r {
					continue
				}
				list, err := s.src.List(ctx, r)
				if err != nil {
					return changed, err
				}
				uids := make([]uint32, len(list))
				for i, m := range list {
					uids[i] = m.UID
				}
				if _, err := s.src.Move(ctx, r, st.Validity, uids, archive); err != nil {
					if no, _ := imap.Refused(err); no || errors.Is(err, imap.ErrChanged) {
						continue // the next sync looks again
					}
					return changed, err
				}
				if st, err = s.src.State(ctx, r); err != nil || st.Exists > 0 {
					continue // something came meanwhile, or the state cannot be read now: the next sync looks again
				}
			}
		}
		err := s.src.DeleteFolder(ctx, r)
		no, later := imap.Refused(err)
		switch {
		case err == nil:
			delete(b.Folders, r)
			changed = true
		case errors.Is(err, imap.ErrChanged) || no && later:
			// not now: tried again at the next sync; the folder stays deleted here meanwhile
		case no:
			s.p.log.Warn("linked account: the other server refused to delete a folder; it is made again here", "linked_account", s.a.ID, "error", err.Error())
			changed = true
			if e.Name == "" {
				delete(b.Folders, r) // no name to make it again with: the pull makes it by its name there
				continue
			}
			fi, ok := s.h.FolderByName(e.Name)
			if !ok {
				if fi, err = s.h.CreateFolder(e.Name); err != nil {
					delete(b.Folders, r) // the pull makes it by its name there
					continue
				}
			}
			b.Folders[r] = folderEntry{Here: fi.ID, Validity: e.Validity, Name: fi.Name}
		default:
			return changed, err
		}
	}
	return changed, nil
}

// renameThere renames there the folders renamed here, a parent before the folders below it.
func (s *syncer) renameThere(ctx context.Context, b *folderBook, kinds map[string]migrate.Kind) (changed bool, err error) {
	var list []string
	for r, e := range b.Folders {
		if e.Drop || e.Name == "" {
			continue
		}
		if fi, ok := folderByID(s.h, e.Here); ok && fi.Name != e.Name {
			list = append(list, r)
		}
	}
	if len(list) == 0 {
		return false, nil
	}
	if tooManyGone(len(list), len(b.Folders)) {
		s.p.log.Warn("linked account: more than half of the folders are renamed here at once; they are not renamed at the other server", "linked_account", s.a.ID, "folders", len(list))
		return false, nil
	}
	slices.SortFunc(list, func(x, y string) int { return cmpDepth(b.Folders[x].Name, b.Folders[y].Name) })
	done := map[string]bool{}
	for _, r := range list {
		e, ok := b.Folders[r]
		if !ok || done[e.Here] {
			continue // renamed with its parent
		}
		fi, ok := folderByID(s.h, e.Here)
		if !ok || fi.Name == e.Name {
			continue
		}
		back := func() error {
			if err := s.h.RenameFolder(fi.ID, e.Name); err != nil && !errors.Is(err, store.ErrFolderExists) && !errors.Is(err, store.ErrNoFolder) {
				return err
			}
			return nil
		}
		if kept(fi, r) || systemFolder(e.Name) || keptThere(r, kinds[r]) {
			s.p.log.Warn("linked account: a folder the other server keeps was renamed here; it is renamed back", "linked_account", s.a.ID)
			if err := back(); err != nil {
				return changed, err
			}
			continue
		}
		remotes := remoteOf(b)
		for id, rr := range remotes {
			if rr == r || s.src.Under(rr, r) {
				delete(remotes, id) // it and its own folders are no place for it
			}
		}
		parent, path := below(s.h, remotes, fi.Name)
		to, err := s.src.RenameFolder(ctx, r, parent, path)
		no, later := imap.Refused(err)
		switch {
		case err == nil:
		case errors.Is(err, imap.ErrChanged) || no && later:
			continue // not now: tried again at the next sync
		case no:
			s.p.log.Warn("linked account: the other server refused to rename a folder; it is renamed back here", "linked_account", s.a.ID, "error", err.Error())
			if err := back(); err != nil {
				return changed, err
			}
			continue
		default:
			return changed, err
		}
		// the folder and those below it, under their new names on both sides
		moved := map[string]folderEntry{}
		for k, c := range b.Folders {
			if k == r || s.src.Under(k, r) {
				if cf, ok := folderByID(s.h, c.Here); ok {
					c.Name = cf.Name
				}
				done[c.Here] = true
				delete(b.Folders, k)
				moved[to+k[len(r):]] = c
			}
		}
		for k, c := range moved {
			b.Folders[k] = c
		}
		changed = true
	}
	return changed, nil
}

// makeThere makes there the folders made here, a parent before the folders below it.
func (s *syncer) makeThere(ctx context.Context, b *folderBook) (changed bool, err error) {
	remotes := remoteOf(b)
	dropped := map[string]bool{}
	for _, e := range b.Folders {
		if e.Drop {
			dropped[e.Here] = true
		}
	}
	folders := s.h.Folders()
	var fresh []store.FolderInfo
	for _, fi := range folders {
		if remotes[fi.ID] != "" || dropped[fi.ID] || fi.Role != "" || systemFolder(fi.Name) || slices.Contains(b.Only, fi.ID) {
			continue
		}
		// a folder the pull made here only to hold one from there below it: not one a person made
		if slices.ContainsFunc(folders, func(c store.FolderInfo) bool {
			return remotes[c.ID] != "" && strings.HasPrefix(c.Name, fi.Name+store.FolderDelimiter)
		}) {
			continue
		}
		fresh = append(fresh, fi)
	}
	slices.SortFunc(fresh, func(x, y store.FolderInfo) int { return cmpDepth(x.Name, y.Name) })
	for _, fi := range fresh {
		parent, path := below(s.h, remotes, fi.Name)
		made, err := s.src.CreateFolder(ctx, parent, path)
		no, later := imap.Refused(err)
		switch {
		case err == nil:
		case no && later:
			continue
		case no:
			s.p.log.Warn("linked account: the other server refused a folder made here; it stays here only", "linked_account", s.a.ID, "error", err.Error())
			b.Only = append(b.Only, fi.ID)
			changed = true
			continue
		default:
			return changed, err
		}
		b.Folders[made] = folderEntry{Here: fi.ID, Name: fi.Name}
		remotes[fi.ID] = made
		changed = true
	}
	return changed, nil
}
