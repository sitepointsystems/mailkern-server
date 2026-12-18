// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// One round of the sync (sync.go): read both sides, compare each message, and make the plan.

// plan is what a round writes to the other server.
type plan struct {
	flags map[flagGroup][]change
	moves map[[2]string][]change // from and to, at the other server
	drops map[string][]change    // to its Trash, or out of it
	agree []syncRecord
}

type flagGroup struct {
	folder string
	flag   store.Flag
	on     bool
}

// change is one message's part in a plan.
type change struct {
	blob string
	at   place
	here local
	rec  syncRecord // the agreed state once it is done
}

// mailbox is the account's mail here, read at one moment.
type mailbox struct {
	state          string
	msgs           map[string]local
	names          map[string]string // the folders, by id
	archive        string
	remoteOf, home map[string]string // the other server's folder of one here, and the other way round
}

// errBusyHere is a mailbox that kept changing while it was read.
var errBusyHere = errors.New("linked: the mailbox changes too fast to be read")

// readHere reads every message here, all of them as they were at one moment: a message moved from a folder not read
// yet to one read already would look removed. A folder that cannot be read stops the sync: its messages are not gone.
func (s *syncer) readHere(folders map[string]string) (*mailbox, error) {
	for try := 0; try < 10; try++ {
		mb := &mailbox{state: s.h.State(), msgs: map[string]local{}, names: map[string]string{}, remoteOf: map[string]string{}, home: folders}
		for _, f := range s.h.Folders() {
			msgs, err := s.h.Messages(f.ID)
			if errors.Is(err, store.ErrNoFolder) {
				break // removed meanwhile: the state is another
			}
			if err != nil {
				return nil, err
			}
			mb.names[f.ID] = f.Name
			if f.Role == "archive" {
				mb.archive = f.ID
			}
			for _, m := range msgs {
				if _, twice := mb.msgs[m.Blob]; !twice {
					mb.msgs[m.Blob] = local{f.ID, m}
				}
			}
		}
		if s.h.State() != mb.state {
			continue
		}
		for r, l := range folders {
			if old := mb.remoteOf[l]; s.views[r] != nil && (old == "" || r < old) {
				mb.remoteOf[l] = r
			}
		}
		return mb, nil
	}
	return nil, errBusyHere
}

// round compares the two sides once and carries out what differs.
func (s *syncer) round(ctx context.Context, folders map[string]string, look bool) (changed, more bool, err error) {
	whole, err := s.refresh(ctx, folders, look)
	if err != nil || !whole {
		return false, !whole, err
	}
	mb, err := s.readHere(folders)
	if errors.Is(err, errBusyHere) {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	there, unknown, err := s.there()
	if err != nil {
		return false, false, err
	}
	came, err := s.p.engine.Came(s.a.Store, s.origin)
	if err != nil {
		return false, false, err
	}

	pl := plan{flags: map[flagGroup][]change{}, moves: map[[2]string][]change{}, drops: map[string][]change{}}
	var missing []local
	held := 0
	for blob, l := range mb.msgs {
		rec, has := s.st.get(blob)
		base, known, ours := came(blob)
		if !ours || has && rec.Parted {
			continue // made here, or parted
		}
		held++
		if has && rec.Sent == 0 {
			base, known = rec.Flags, true
		}
		places := there[blob]
		if rec.Sent != 0 && !slices.ContainsFunc(places, func(pc place) bool { return s.kinds[pc.folder] == migrate.KindSent }) {
			m, err := s.placeSent(ctx, rec, l)
			if err != nil {
				return changed, more, err
			}
			more = more || m
			continue
		}
		at, moved := s.agreedPlace(rec, has, places)
		if at == nil {
			if !rec.Archived {
				missing = append(missing, l)
				continue
			}
			c, err := s.archivedHere(ctx, rec, l, mb)
			if err != nil {
				return changed, more, err
			}
			changed = changed || c
			continue
		}
		delete(s.suspects, blob)
		c, m, err := s.compare(ctx, &pl, mb, l, base, known, *at, moved, places)
		changed, more = changed || c, more || m
		if err != nil {
			return changed, more, err
		}
	}

	// Removed here, and still there.
	var removed []syncRecord // one a message, which may have several places there
	for blob, places := range there {
		if _, ok := mb.msgs[blob]; ok {
			continue
		}
		rec, has := s.st.get(blob)
		_, known, ours := came(blob)
		if !ours || has && rec.Parted {
			continue
		}
		at, moved := s.agreedPlace(rec, has, places)
		if moved || at == nil || !has && !known {
			// moved there meanwhile: the other server wins, and it stays there. Or removed before this server wrote
			// anything back (slice L2, whose ledger has no flags): nobody was told then that it is removed there too.
			pl.agree = append(pl.agree, syncRecord{Blob: blob, Parted: true})
			continue
		}
		gone := syncRecord{Blob: blob, Parted: true}
		removed = append(removed, gone)
		for _, pc := range places {
			pl.drops[pc.folder] = append(pl.drops[pc.folder], change{blob: blob, at: pc, rec: gone})
		}
	}
	// More than half of the mail gone here at once looks like a copy that was lost (an old backup put back, a bug), not
	// like a person's wish: nothing is removed there, and those messages are parted, as vanished does the other way
	// round. Waiting for a second round that says the same would not help: a lost copy says the same each time. A
	// person who does want that much gone deletes it at the other server, or here in steps: fewer than massRemoval
	// messages, or at most half, a sync. What they delete here afterwards goes there as always.
	if total := held + len(removed); len(removed) >= massRemoval && len(removed)*2 > total {
		s.p.log.Warn("linked account: more than half of the mail is gone here; it stays at the other server", "linked_account", s.a.ID, "messages", len(removed), "of", total)
		pl.agree = append(pl.agree, removed...)
		pl.drops = nil
	}

	if err := s.st.put(pl.agree...); err != nil {
		return changed, more, err
	}
	c, m, err := s.carryOut(ctx, pl, folders)
	changed, more = changed || c, more || m
	if err != nil {
		return changed, more, err
	}
	if s.partial {
		// not in a folder listed is not gone while folders are not listed: the next whole sync sees to these
		more = more || len(missing) > 0
	} else {
		c, m, err = s.vanished(ctx, missing, held, unknown, mb.archive)
		changed, more = changed || c, more || m
		if err != nil {
			return changed, more, err
		}
	}
	if !changed {
		s.seen = mb.state
	}
	return changed, more, nil
}

// syncedFlags are the flags synced, one by one.
var syncedFlags = []store.Flag{store.FlagSeen, store.FlagFlagged, store.FlagAnswered}

// compare compares a message that is on both sides: what the other server changed is done here, and what was changed
// here goes into the plan.
func (s *syncer) compare(ctx context.Context, pl *plan, mb *mailbox, l local, base store.Flag, known bool, at place, moved bool, places []place) (changed, more bool, err error) {
	blob := l.msg.Blob
	mine, theirs := l.msg.Flags&imap.Writable, at.flags&imap.Writable
	if !known {
		base = mine // not known what it came with: the other server has it right
	}
	changedThere := theirs ^ base&imap.Writable
	want := theirs&changedThere | mine&^changedThere
	if want != mine {
		if err := s.setHere(l, want); err != nil {
			return changed, more, err
		}
		changed = true
	}
	next := syncRecord{Blob: blob, Remote: at.folder, Validity: at.validity, UID: at.uid, Flags: want}
	pushed := false
	// another copy there (a label, a second folder) gets what changed here too
	for _, pc := range places {
		for _, f := range syncedFlags {
			if (pc.flags^want)&f != 0 && (mine^base)&^changedThere&f != 0 {
				g := flagGroup{pc.folder, f, want&f != 0}
				pl.flags[g] = append(pl.flags[g], change{blob: blob, at: pc, here: l, rec: next})
				pushed = true
			}
		}
	}

	home := mb.home[at.folder]
	if l.folder != home {
		to, all := "", false
		if !moved {
			if to, all, err = s.targetOf(ctx, l.folder, mb); errors.Is(err, store.ErrNoFolder) {
				return changed, true, nil
			} else if err != nil {
				return changed, more, err
			}
		}
		if to != "" && to != at.folder {
			next.Remote, next.Validity, next.UID, next.Archived = "", 0, 0, all
			k := [2]string{at.folder, to}
			pl.moves[k] = append(pl.moves[k], change{blob: blob, at: at, here: l, rec: next})
			return changed, more, nil // the agreed state is written once it is moved
		}
		// moved there, or a folder the other server does not take: here it goes where it is there
		m, err := s.moveHere(l, home)
		if err != nil {
			return changed, more, err
		}
		changed, more = true, more || m
	}
	if !pushed {
		pl.agree = append(pl.agree, next)
	}
	return changed, more, nil
}

// there is where each message here is at the other server, and the folders that hold messages the pull cannot tell
// (older than its window, arrived since, or a copy from before the ledger told of which message it is one).
func (s *syncer) there() (map[string][]place, []string, error) {
	out := map[string][]place{}
	var unknown []string
	for f, v := range s.views {
		blobs := make([]string, len(v.msgs))
		for i, m := range v.msgs {
			blobs[i] = hex.EncodeToString(m.blob[:])
		}
		primary, _, err := s.p.engine.Known(s.a.Store, s.origin, blobs)
		if err != nil {
			return nil, nil, err
		}
		strange := false
		for i, m := range v.msgs {
			b := primary[i]
			if b == "" {
				strange = true
				continue
			}
			out[b] = append(out[b], place{folder: f, validity: v.state.Validity, uid: m.uid, flags: m.flags, own: b == blobs[i]})
		}
		if strange {
			unknown = append(unknown, f)
		}
	}
	slices.Sort(unknown)
	return out, unknown, nil
}

// agreedPlace is the message's place at the other server: the agreed one while it is there (moved false), else the one
// it is in now; nil when it is in none.
func (s *syncer) agreedPlace(rec syncRecord, has bool, places []place) (at *place, moved bool) {
	agreed := has && rec.Sent == 0
	for i, pc := range places {
		switch {
		case rec.Sent != 0: // sent from here: its place is Sent
			if s.kinds[pc.folder] == migrate.KindSent {
				return &places[i], false
			}
		case agreed:
			if !rec.Archived && pc.folder == rec.Remote && pc.uid == rec.UID && pc.validity == rec.Validity {
				return &places[i], false
			}
		case pc.own:
			return &places[i], false
		}
	}
	if len(places) == 0 {
		return nil, false
	}
	slices.SortFunc(places, func(a, b place) int {
		if c := migrate.RankOf(s.kinds[a.folder]) - migrate.RankOf(s.kinds[b.folder]); c != 0 {
			return c
		}
		if c := strings.Compare(a.folder, b.folder); c != 0 {
			return c
		}
		return int(int64(a.uid) - int64(b.uid))
	})
	if agreed && rec.Archived {
		// in All Mail it may have labels still; only the Inbox, Junk and Trash say that it left the archive
		for i, pc := range places {
			switch s.kinds[pc.folder] {
			case migrate.KindInbox, migrate.KindJunk, migrate.KindTrash:
				return &places[i], true
			}
		}
		return nil, false
	}
	return &places[0], true
}

// setHere gives a message here the flags want, of those that are synced.
func (s *syncer) setHere(l local, want store.Flag) error {
	_, err := s.h.ChangeFlags(l.folder, l.msg.UID, want, imap.Writable&^want)
	if errors.Is(err, store.ErrNoMessage) || errors.Is(err, store.ErrNoFolder) {
		return nil // moved or removed here meanwhile: the next round sees it
	}
	return err
}

// targetOf is the other server's folder for a folder here, made there when it has none, below the nearest folder above
// it that it has; all is true for Gmail's archive, its All Mail. "" is a folder the server refuses to make, and
// store.ErrNoFolder one that is not here any more.
func (s *syncer) targetOf(ctx context.Context, folder string, mb *mailbox) (to string, all bool, err error) {
	if r := mb.remoteOf[folder]; r != "" {
		return r, false, nil
	}
	if a := s.src.AllMail(); folder == mb.archive && a != "" {
		return a, true, nil
	}
	name := mb.names[folder]
	if name == "" || s.partial {
		// a partial sync makes no folder there: this one may be one the pull has not placed yet ("Sent" here for
		// Gmail's "[Gmail]/Sent Mail"); the message waits for the whole sync
		return "", false, store.ErrNoFolder
	}
	above, parent := "", ""
	for id, n := range mb.names {
		if r := mb.remoteOf[id]; r != "" && len(n) > len(above) && strings.HasPrefix(name, n+store.FolderDelimiter) {
			above, parent = n, r
		}
	}
	path := strings.Split(strings.TrimPrefix(strings.TrimPrefix(name, above), store.FolderDelimiter), store.FolderDelimiter)
	made, err := s.src.CreateFolder(ctx, parent, path)
	if no, later := imap.Refused(err); no && !later {
		s.p.log.Warn("linked account: the other server refused a new folder", "linked_account", s.a.ID, "error", err.Error())
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	mb.remoteOf[folder] = made
	return made, false, nil
}
