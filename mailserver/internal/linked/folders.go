// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Folders changed at the other server follow here (#1155, S3a). The sync keeps the other server's folders as it last
// saw them all, each with the folder here it is placed at and its UIDVALIDITY (the folder book, beside the sync's
// state), and compares each new listing with it:
//
//   - A folder (a Gmail label) made there is made here by the pull, as before.
//   - A folder renamed there renames its folder here, before the pull places the folders, so the mail stays where it
//     is and nothing is made anew. IMAP gives a folder no id that outlives a rename: a folder gone from the listing,
//     with a new one that has its very UIDVALIDITY, is that folder renamed. A server keeps a folder's UIDVALIDITY
//     through RENAME, and gives a new folder a new one; Gmail's own behaviour is the owner's test (S5).
//   - A folder deleted there removes its folder here once its mail has gone where the sync puts it: a message that is
//     still in another folder there is moved here to that one, and one in no folder there to the Archive (Gmail keeps
//     it in All Mail) or, when the other server does not have it any more, removed (syncer.vanished). What is left of
//     this server's own (a message made here, one parted) goes to the Archive here, and the empty folder is removed.
//     A label hidden from IMAP at Gmail ("Show in IMAP" off) looks deleted, and comes back as a new folder.
//   - Never removed or renamed here: a folder with a role (Inbox, Sent, Drafts, Trash, Junk, Archive), Gmail's own
//     [Gmail] and [GoogleMail] folders, and a folder with a folder below it that stays. More than half of the folders
//     gone at once looks like a listing gone wrong, not like a person's wish: nothing is removed or renamed then.

// folderEntry is one folder of the other server as the sync last saw it.
type folderEntry struct {
	Here     string `json:"h"`           // the folder here, its store id
	Validity uint32 `json:"v,omitempty"` // its UIDVALIDITY there, 0 when not known (a folder without messages)
	// Name is the folder's name here both sides last agreed on: one renamed here is renamed there (folders_here.go).
	Name string `json:"n,omitempty"`
	// Drop is a folder deleted here, to delete there: the pull does not make it again here.
	Drop bool `json:"d,omitempty"`
}

type folderBook struct {
	Version int                    `json:"version"`
	Folders map[string]folderEntry `json:"folders"`
	// Only are the folders here (store ids) the other server refused to make: they stay here only.
	Only []string `json:"only,omitempty"`
}

const bookVersion = 1

// massFolders is the number from which more than half of the folders gone at once is not followed.
const massFolders = 3

func bookKey(mb store.Mailbox, origin string) string {
	sum := sha256.Sum256([]byte("mailkern linked folders v1\x00" + mb.Tenant + "\x00" + mb.ID + "\x00" + origin))
	return hex.EncodeToString(sum[:16])
}

// book is the account's folder book, read on first use.
func (s *syncer) book() (*folderBook, error) {
	if s.folders != nil {
		return s.folders, nil
	}
	data, err := s.p.st.ReadImportLog(s.a.Store, bookKey(s.a.Store, s.origin))
	if err != nil {
		return nil, err
	}
	b := &folderBook{Version: bookVersion, Folders: map[string]folderEntry{}}
	if data = bytes.TrimSpace(data); len(data) > 0 {
		if err := json.Unmarshal(data, b); err != nil || b.Version != bookVersion || b.Folders == nil {
			return nil, errors.New("linked: the sync's folder book is damaged")
		}
	}
	s.folders = b
	return b, nil
}

func (s *syncer) writeBook(b *folderBook) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return s.p.st.ReplaceImportLog(s.a.Store, bookKey(s.a.Store, s.origin), append(data, '\n'))
}

// systemFolder is one of Gmail's own folders, by its name there or here.
func systemFolder(name string) bool {
	u := strings.ToUpper(name)
	return strings.HasPrefix(u, "[GMAIL]") || strings.HasPrefix(u, "[GOOGLEMAIL]")
}

// kept is a folder here that changes at the other server never remove or rename.
func kept(fi store.FolderInfo, remote string) bool {
	return fi.Role != "" || systemFolder(fi.Name) || systemFolder(remote)
}

func folderByID(h *store.Handle, id string) (store.FolderInfo, bool) {
	for _, fi := range h.Folders() {
		if fi.ID == id {
			return fi, true
		}
	}
	return store.FolderInfo{}, false
}

func tooManyGone(gone, known int) bool { return gone >= massFolders && gone*2 > known }

// followRenames renames here the folders renamed at the other server, before a pull places the folders.
func (s *syncer) followRenames(ctx context.Context) error {
	b, err := s.book()
	if err != nil || len(b.Folders) == 0 {
		return err
	}
	folders, err := s.src.Folders(ctx)
	if err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, f := range folders {
		listed[f.ID] = true
	}
	gone, byValidity := 0, map[uint32][]string{}
	for r, e := range b.Folders {
		if !listed[r] {
			gone++
			if e.Validity != 0 {
				byValidity[e.Validity] = append(byValidity[e.Validity], r)
			}
		}
	}
	if len(byValidity) == 0 {
		return nil
	}
	if tooManyGone(gone, len(b.Folders)) {
		s.p.log.Warn("linked account: more than half of the folders are gone at the other server; nothing is renamed here", "linked_account", s.a.ID, "folders", gone)
		return nil
	}
	var fresh []string
	for _, f := range folders {
		if _, known := b.Folders[f.ID]; !known && s.src.HoldsMessages(f) {
			fresh = append(fresh, f.ID)
		}
	}
	// a parent before its children: renaming it here renames them with it
	slices.SortFunc(fresh, func(a, b string) int {
		return cmpDepth(a, b)
	})
	changed := false
	for _, n := range fresh {
		st, err := s.src.State(ctx, n)
		if errors.Is(err, imap.ErrChanged) {
			continue
		}
		if err != nil {
			return err
		}
		olds := byValidity[st.Validity]
		if len(olds) != 1 {
			continue // none, or not one folder it can be
		}
		old := olds[0]
		delete(byValidity, st.Validity)
		e := b.Folders[old]
		fi, ok := folderByID(s.h, e.Here)
		if !ok || kept(fi, old) || systemFolder(n) {
			continue // the pull places the new one; the old one is seen to after the sync
		}
		name, ok := migrate.PlaceName(s.h, folders, n)
		if !ok {
			continue
		}
		if name != fi.Name {
			if err := s.h.RenameFolder(fi.ID, name); err != nil {
				s.p.log.Warn("linked account: a folder renamed at the other server could not be renamed here", "linked_account", s.a.ID, "error", err.Error())
				continue
			}
		}
		delete(b.Folders, old)
		b.Folders[n] = folderEntry{Here: fi.ID, Validity: st.Validity, Name: name}
		changed = true
	}
	if !changed {
		return nil
	}
	return s.writeBook(b)
}

// cmpDepth orders folder names by their depth, then by name.
func cmpDepth(a, b string) int {
	da, db := strings.Count(a, "/"), strings.Count(b, "/")
	if da != db {
		return da - db
	}
	return strings.Compare(a, b)
}

// followDeletes removes here the folders deleted at the other server whose mail the sync has seen to, and keeps the
// book up to date with the folders the last pull placed, after a whole sync.
func (s *syncer) followDeletes() error {
	placed, _, whole := s.p.engine.Placed(s.a.Store, s.origin)
	if !whole || len(placed) == 0 {
		return nil
	}
	b, err := s.book()
	if err != nil {
		return err
	}
	changed := false
	inUse := map[string]bool{}
	for _, here := range placed {
		inUse[here] = true
	}
	var gone []string
	for r, e := range b.Folders {
		if _, ok := placed[r]; !ok && !e.Drop { // one deleted here is not placed: it is deleted there (folders_here.go)
			gone = append(gone, r)
		}
	}
	if tooManyGone(len(gone), len(b.Folders)) {
		s.p.log.Warn("linked account: more than half of the folders are gone at the other server; nothing is removed here", "linked_account", s.a.ID, "folders", len(gone))
		gone = nil
	}
	names := map[string]string{}
	for _, r := range gone {
		if fi, ok := folderByID(s.h, b.Folders[r].Here); ok {
			names[r] = fi.Name
		}
	}
	// the deepest first: a folder with a folder below it stays until that one has gone
	slices.SortFunc(gone, func(a, b string) int { return -cmpDepth(names[a], names[b]) })
	came, err := s.p.engine.Came(s.a.Store, s.origin)
	if err != nil {
		return err
	}
	for _, r := range gone {
		e := b.Folders[r]
		fi, ok := folderByID(s.h, e.Here)
		if !ok || kept(fi, r) || inUse[fi.ID] {
			delete(b.Folders, r) // gone here already, never removed here, or the place of another folder there
			changed = true
			continue
		}
		if slices.ContainsFunc(s.h.Folders(), func(c store.FolderInfo) bool { return strings.HasPrefix(c.Name, fi.Name+store.FolderDelimiter) }) {
			continue
		}
		msgs, err := s.h.Messages(fi.ID)
		if err != nil {
			return err
		}
		waiting := slices.ContainsFunc(msgs, func(m store.Message) bool {
			rec, has := s.st.get(m.Blob)
			_, _, ours := came(m.Blob)
			return ours && !(has && rec.Parted)
		})
		if waiting {
			continue // the sync sees to its mail first
		}
		if len(msgs) > 0 {
			archive := ""
			for _, f := range s.h.Folders() {
				if f.Role == "archive" {
					archive = f.ID
				}
			}
			if archive == "" {
				continue
			}
			for _, m := range msgs {
				if _, err := s.h.Move(fi.ID, m.UID, archive); err != nil && !errors.Is(err, store.ErrNoMessage) {
					return err
				}
			}
		}
		if err := s.h.DeleteEmptyFolder(fi.ID); err != nil {
			if errors.Is(err, store.ErrFolderNotEmpty) || errors.Is(err, store.ErrNoFolder) {
				continue // changed meanwhile: the next sync looks again
			}
			return err
		}
		delete(b.Folders, r)
		changed = true
	}
	for r, here := range placed {
		e := b.Folders[r]
		v := e.Validity
		if view := s.views[r]; view != nil {
			v = view.state.Validity
		}
		name := e.Name
		if e.Here != here || name == "" {
			name = "" // a name agreed on is changed here only by a rename that follows there (folders_here.go)
			if fi, ok := folderByID(s.h, here); ok {
				name = fi.Name
			}
		}
		if e.Here != here || e.Validity != v || e.Name != name || e.Drop {
			b.Folders[r] = folderEntry{Here: here, Validity: v, Name: name}
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.writeBook(b)
}
