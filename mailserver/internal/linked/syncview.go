// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// run syncs after a pull until nothing is left to do now: what a round changed is read again by the next. more is true
// when a message waits for something (a sent copy to show, vanished messages to ask for again): pull and sync again
// soon.
func (s *syncer) run(ctx context.Context) (more bool, err error) { return s.sync(ctx, false) }

// sync is run; during is a sync while a pull is under way (#1155), between two of its pages. It and a sync after a pull
// that did not place every folder are partial: a message here that is in none of the folders listed may be in one not
// listed yet, so nothing is removed here for it (vanished is left out), and no folder is made there (it may be one the
// pull has not placed yet). Every other change goes both ways as in a whole sync.
func (s *syncer) sync(ctx context.Context, during bool) (more bool, err error) {
	folders, kinds, whole := s.p.engine.Placed(s.a.Store, s.origin) // the other server's folder to the folder here
	if len(folders) == 0 {
		return false, nil // no folder placed yet
	}
	s.kinds, s.partial = kinds, during || !whole
	if !s.partial {
		s.pass++ // missed in two whole syncs is gone (vanished)
	}
	for round := 0; round < 5; round++ {
		changed, m, err := s.round(ctx, folders, round == 0)
		if err != nil {
			return more || m, err
		}
		if more = m; !changed {
			return more, nil
		}
	}
	return true, nil
}

// refresh lists the folders that changed since they were last listed. whole is false when a folder is gone since the
// pull listed them: its mail may be in a folder not known yet, so the next pull lists the folders first.
func (s *syncer) refresh(ctx context.Context, folders map[string]string, look bool) (whole bool, err error) {
	for f := range s.views {
		if _, ok := folders[f]; !ok {
			delete(s.views, f)
		}
	}
	dirty := s.changedHere()
	for f := range folders {
		v := s.views[f]
		if v != nil && !v.stale && !look || !s.src.HoldsMessages(migrate.Folder{ID: f}) {
			continue
		}
		st, err := s.src.State(ctx, f)
		if errors.Is(err, imap.ErrChanged) {
			delete(s.views, f)
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if v != nil && !v.stale && v.state.Validity == st.Validity {
			since := s.p.Now().Sub(v.at) // since the folder was last listed whole
			switch {
			case st.ModSeq > 0 && v.state.ModSeq > 0:
				// CONDSTORE (#1155, S2): the folder's HIGHESTMODSEQ moves with every change of a flag there, so an
				// unchanged one is an unchanged folder, and a changed one is asked only for what changed. Every
				// RescanEvery (an hour) it is listed whole all the same: a server whose counter does not move for some
				// change would otherwise never be caught
				if since >= s.p.RescanEvery {
					break
				}
				if v.state == st {
					continue
				}
				if st.UIDNext == v.state.UIDNext && st.Exists == v.state.Exists {
					ok, err := s.changedThere(ctx, f, v, st)
					if err != nil {
						return false, err
					}
					if ok {
						continue
					}
				}
			case v.state == st && since < s.scanFor(f, v) && !dirty:
				// without CONDSTORE a change of flags does not show in the folder's state: it is listed again every
				// ScanEvery, a small Inbox every CheckEvery, and after a change here
				continue
			}
		}
		listed, err := s.src.List(ctx, f)
		if err != nil {
			return false, err
		}
		nv := &view{state: st, at: s.p.Now(), msgs: make([]remoteMsg, len(listed))}
		for i, l := range listed {
			b, _ := hex.DecodeString(migrate.BlobID(s.a.Store, s.origin, imap.MessageKey(f, st.Validity, l.UID)))
			nv.msgs[i] = remoteMsg{uid: l.UID, flags: l.Flags}
			copy(nv.msgs[i].blob[:], b)
		}
		s.views[f] = nv
	}
	return true, nil
}

// scanFor is how long a folder's listing holds on a server without CONDSTORE: CheckEvery (a minute) for an Inbox of
// at most MinuteInbox messages, ScanEvery (five) for the other folders and a larger Inbox. A whole listing costs about
// 33 bytes a message: a large Inbox listed every minute would spend much of Gmail's 2,500 MB a day of IMAP download.
func (s *syncer) scanFor(f string, v *view) time.Duration {
	if s.kinds[f] == migrate.KindInbox && s.p.CheckEvery > 0 && len(v.msgs) <= s.p.MinuteInbox {
		return min(s.p.ScanEvery, s.p.CheckEvery)
	}
	return s.p.ScanEvery
}

// changedThere brings a folder's view up to date from what changed there since it was listed (CONDSTORE's
// CHANGEDSINCE), the folder's UIDs the same: no message added or expunged. ok is false when it cannot (a message the
// view does not hold), and the folder is then listed whole.
func (s *syncer) changedThere(ctx context.Context, f string, v *view, st imap.FolderState) (ok bool, err error) {
	listed, err := s.src.ListChanged(ctx, f, v.state.ModSeq)
	if errors.Is(err, imap.ErrNoCondstore) || errors.Is(err, imap.ErrChanged) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	at := make(map[uint32]int, len(v.msgs))
	for i, m := range v.msgs {
		at[m.uid] = i
	}
	msgs := slices.Clone(v.msgs)
	gone := map[uint32]bool{}
	for _, l := range listed {
		i, known := at[l.UID]
		if !known {
			return false, nil
		}
		if l.Deleted {
			gone[l.UID] = true // on its way out there, as List leaves it out
			continue
		}
		msgs[i].flags = l.Flags
	}
	msgs = slices.DeleteFunc(msgs, func(m remoteMsg) bool { return gone[m.uid] })
	s.views[f] = &view{state: st, at: v.at, msgs: msgs} // at stays the last whole listing, for RescanEvery
	return true, nil
}

// moveHere moves a message here; more is true when it could not be now, and the next pull and sync see to it.
func (s *syncer) moveHere(l local, to string) (more bool, err error) {
	_, err = s.h.Move(l.folder, l.msg.UID, to)
	switch {
	case err == nil || errors.Is(err, store.ErrNoMessage): // moved or removed here meanwhile
		return false, nil
	case errors.Is(err, store.ErrNoFolder) || errors.Is(err, store.ErrFolderFull):
		return true, nil
	}
	return false, err
}

// archivedHere writes back the changes to a message that the other server has in All Mail only. Changes there to such
// a message's flags are not seen: All Mail is not listed.
func (s *syncer) archivedHere(ctx context.Context, rec syncRecord, l local, mb *mailbox) (changed bool, err error) {
	mine := l.msg.Flags & imap.Writable
	away := mb.archive != "" && l.folder != mb.archive
	if mine == rec.Flags && !away {
		return false, nil
	}
	all, id := s.src.AllMail(), s.messageID(l.msg)
	if all == "" || id == "" {
		return false, nil
	}
	// settle: whether the server did it; what it refuses for good parts the two sides
	settle := func(err error) (bool, error) {
		no, later := imap.Refused(err)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, imap.ErrChanged) || no && later:
			return false, nil
		case no:
			s.p.log.Warn("linked account: the other server refused a change to an archived message", "linked_account", s.a.ID, "error", err.Error())
			return false, s.st.put(syncRecord{Blob: rec.Blob, Parted: true})
		}
		return false, err
	}
	validity, uids, err := s.src.Find(ctx, all, id)
	if ok, err := settle(err); !ok {
		return false, err
	}
	if len(uids) == 0 { // removed there for good
		return false, s.st.put(syncRecord{Blob: rec.Blob, Parted: true})
	}
	for _, f := range syncedFlags {
		if (mine^rec.Flags)&f != 0 {
			if ok, err := settle(s.src.SetFlags(ctx, all, validity, uids, f, mine&f != 0)); !ok {
				return false, err
			}
		}
	}
	rec.Flags = mine
	if !away {
		return false, s.st.put(rec)
	}
	to, _, err := s.targetOf(ctx, l.folder, mb)
	if err != nil && !errors.Is(err, store.ErrNoFolder) {
		return false, err
	}
	if err != nil || to == "" {
		return false, s.st.put(rec)
	}
	moved, err := s.src.Move(ctx, all, validity, uids[:1], to)
	if ok, err := settle(err); !ok {
		return false, err
	}
	if v := s.views[to]; v != nil {
		v.stale = true
	}
	if at, told := moved[uids[0]]; told {
		if err := s.p.engine.Alias(s.a.Store, s.origin, imap.MessageKey(to, at.Validity, at.UID), rec.Blob); err != nil {
			return true, err
		}
		rec = syncRecord{Blob: rec.Blob, Remote: to, Validity: at.Validity, UID: at.UID, Flags: mine}
	}
	return true, s.st.put(rec)
}
