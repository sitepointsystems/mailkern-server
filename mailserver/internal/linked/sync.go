// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The two-way sync of a linked account (work item #1033, slice L3; docs/MAILSERVER.md section 7), after each pull and
// over its connection, and during a long pull between its pages (#1155, partial: syncer.sync). The pull brings new mail;
// the sync makes what happened since to the mail that is here the same on both sides: read, flagged and answered, the
// folder, and whether it is there at all.
//
//   - It compares three states of each message: the last one both sides agreed on (syncstate.go, or for a message not
//     synced yet what the pull's ledger says), the one here, and the one at the other server. A change on one side goes
//     to the other. When both sides moved or removed the same message, the other server wins. A flag has two values,
//     so a flag both sides changed is the same on both.
//   - A change written there is in the agreed state at once, and a moved message's new id is in the pull's ledger, so it
//     does not come back as a change or as a new message. A change written here is in the agreed state too.
//   - A change the server refuses is undone here, so the two sides are the same again; a removal it refuses cannot be,
//     and the message stays there (parted). A refusal that may pass, and a connection lost half-way, leave the agreed
//     state as it was, and the next sync sees what is left to do.
//   - A message removed here goes to the other server's Trash, and one removed from its Trash is removed there for good.
//     So nothing this server does removes mail there that was not in Trash first (a server without a Trash folder
//     excepted). More than half of the mail removed here at once is not carried out: it stays there, parted (round).
//   - A message that is in no folder there is asked for by its Message-ID before it is removed here, in All Mail (Gmail:
//     then it was archived, and goes to Archive here) and in every folder with messages the pull does not know. More
//     than half of the mail gone at once is not carried out: the copies stay here, parted.
//   - What this installation's own rules remove from the copy (retention) changes nothing there (Puller.BeforeRemoval).
//   - A message made here and not sent (a copy put into the account's folders) stays here only.

// Periods and limits of the sync.
const (
	// sentGrace is how long a provider that may keep what its SMTP server sends has before the message is put into
	// its Sent folder from here; gmailGrace for Gmail, which always does.
	sentGrace  = 15 * time.Second
	gmailGrace = 10 * time.Minute
	// scanEvery is how often the flags of a folder other than the Inbox are read again on a server that does not tell
	// of changes to them (no CONDSTORE); the Inbox's are every checkEvery (#1155, S2).
	scanEvery = 5 * time.Minute
	// checkEvery is the most time between two syncs of a worker that waits: with CONDSTORE a change in any folder is
	// here within it, without it a change in an Inbox of at most minuteInbox messages.
	checkEvery = time.Minute
	// minuteInbox is the largest Inbox listed whole every checkEvery on a server without CONDSTORE: 5,000 messages are
	// about 165 kB a listing, 240 MB a day, under a tenth of Gmail's 2,500 MB a day. A larger one is listed every
	// scanEvery (#1324).
	minuteInbox = 5000
	// rescanEvery is how often a folder of a server with CONDSTORE is listed whole all the same, in case its
	// HIGHESTMODSEQ does not move for some change (#1324).
	rescanEvery = time.Hour
	// maxLookups is the most vanished messages asked for in one sync; the next one asks for the rest.
	maxLookups = 100
	// massRemoval is the number from which a removal of more than half of the mail is not carried out, either way.
	massRemoval = 100
)

// remoteMsg is a message of a folder at the other server: blob is what the pull stores it as.
type remoteMsg struct {
	blob  [16]byte
	uid   uint32
	flags store.Flag
}

// view is a folder of the other server as last listed.
type view struct {
	state imap.FolderState
	at    time.Time
	stale bool // changed from here since
	msgs  []remoteMsg
}

// place is where a message is at the other server.
type place struct {
	folder   string
	validity uint32
	uid      uint32
	flags    store.Flag
	own      bool // the copy the pull stored the message from
}

// local is a message here.
type local struct {
	folder string
	msg    store.Message
}

// syncer syncs one account over one connection.
type syncer struct {
	p      *Puller
	a      Account
	origin string
	src    *imap.Source
	h      *store.Handle
	st     *syncState
	views  map[string]*view
	// seen is the mailbox's state the last finished sync read; kinds, from the source's folders, what each is for
	seen  string
	kinds map[string]migrate.Kind
	// suspects are the messages here in no folder there, with the sync (pass) that first missed each
	suspects map[string]int
	pass     int
	// partial is a sync that does not see every folder of the other server (syncer.sync)
	partial bool
	// synced is when a sync last ended, for the syncs during a pull (Puller.SyncDuring)
	synced time.Time
	// folders is the other server's folders as last seen, read on first use (folders.go)
	folders *folderBook
}

func (p *Puller) newSyncer(a Account, src *imap.Source) (*syncer, error) {
	h, err := p.st.Open(a.Store)
	if err != nil {
		return nil, err
	}
	st, err := p.state(a)
	if err != nil {
		return nil, err
	}
	return &syncer{p: p, a: a, origin: Origin(a), src: src, h: h, st: st, views: map[string]*view{}, suspects: map[string]int{}}, nil
}

// changedHere reports whether something changed in the mailbox since the last sync read it.
func (s *syncer) changedHere() bool { return s.h.State() != s.seen }

// carryOut writes a plan to the other server, flags first, then the moves and the removals.
func (s *syncer) carryOut(ctx context.Context, pl plan, folders map[string]string) (changed, more bool, err error) {
	uids := func(list []change) []uint32 {
		out := make([]uint32, len(list))
		for i, c := range list {
			out[i] = c.at.uid
		}
		return out
	}
	mark := func(f string) {
		if v := s.views[f]; v != nil {
			v.stale = true
		}
	}
	failed := map[string]bool{} // flags not written: not agreed
	var flagged []change
	for g, list := range pl.flags {
		mark(g.folder)
		changed = true
		err := s.src.SetFlags(ctx, g.folder, list[0].at.validity, uids(list), g.flag, g.on)
		no, later := imap.Refused(err)
		switch {
		case err == nil:
			flagged = append(flagged, list...)
		case errors.Is(err, imap.ErrChanged) || no && later:
			more = true
			for _, c := range list {
				failed[c.blob] = true
			}
		case no:
			s.p.log.Warn("linked account: the other server refused a change of flags; it is undone here", "linked_account", s.a.ID, "error", err.Error())
			for _, c := range list {
				failed[c.blob] = true
				if err := s.setHere(c.here, c.here.msg.Flags&imap.Writable&^g.flag|c.at.flags&g.flag); err != nil {
					return changed, more, err
				}
			}
		default:
			return changed, more, err
		}
	}
	var done []syncRecord
	for _, c := range flagged {
		if !failed[c.blob] {
			done = append(done, c.rec)
		}
	}
	if err := s.st.put(done...); err != nil {
		return changed, more, err
	}

	for k, list := range pl.moves {
		mark(k[0])
		mark(k[1])
		changed = true
		if list = slices.DeleteFunc(list, func(c change) bool { return failed[c.blob] }); len(list) == 0 {
			more = true // its flags first
			continue
		}
		moved, err := s.src.Move(ctx, k[0], list[0].at.validity, uids(list), k[1])
		// what the server told of is moved, whatever came after
		var recs []syncRecord
		for _, c := range list {
			to, told := moved[c.at.uid]
			if c.rec.Archived && err == nil {
				recs = append(recs, c.rec)
				continue
			}
			if !told {
				continue // the pull finds it by its Message-ID
			}
			if err := s.p.engine.Alias(s.a.Store, s.origin, imap.MessageKey(k[1], to.Validity, to.UID), c.blob); err != nil {
				return changed, more, err
			}
			r := c.rec
			r.Remote, r.Validity, r.UID = k[1], to.Validity, to.UID
			recs = append(recs, r)
		}
		if err := s.st.put(recs...); err != nil {
			return changed, more, err
		}
		no, later := imap.Refused(err)
		switch {
		case err == nil:
			more = more || len(recs) < len(list)
		case errors.Is(err, imap.ErrChanged) || no && later:
			more = true
		case no:
			s.p.log.Warn("linked account: the other server refused a move; it is undone here", "linked_account", s.a.ID, "error", err.Error())
			for _, c := range list {
				if _, told := moved[c.at.uid]; told {
					continue
				}
				m, err := s.moveHere(c.here, folders[k[0]])
				if err != nil {
					return changed, more, err
				}
				more = more || m
			}
		default:
			return changed, more, err
		}
	}

	bin, binKnown := s.folderOf(migrate.KindTrash)
	for f, list := range pl.drops {
		if !binKnown { // the sync cannot tell where the Trash is: a removal is not done for good meanwhile
			more = true
			continue
		}
		if s.partial && (bin == "" || f == bin) {
			// it would be removed for good (from the Trash, or on a server without one): never in a partial sync; the
			// whole sync after the pull does it, and the agreed state stays until then
			more = true
			continue
		}
		mark(f)
		changed = true
		var err error
		if bin == "" || f == bin {
			err = s.src.Remove(ctx, f, list[0].at.validity, uids(list))
		} else {
			mark(bin)
			var moved map[uint32]imap.Moved
			moved, err = s.src.Move(ctx, f, list[0].at.validity, uids(list), bin)
			for _, c := range list {
				if to, told := moved[c.at.uid]; told {
					if err := s.p.engine.Alias(s.a.Store, s.origin, imap.MessageKey(bin, to.Validity, to.UID), c.blob); err != nil {
						return changed, more, err
					}
				}
			}
		}
		no, later := imap.Refused(err)
		switch {
		case err == nil:
		case errors.Is(err, imap.ErrChanged) || no && later:
			more = true
			for _, c := range list {
				failed[c.blob] = true
			}
			continue
		case no:
			s.p.log.Warn("linked account: the other server refused a removal; the message stays there", "linked_account", s.a.ID, "error", err.Error())
		default:
			return changed, more, err
		}
		var recs []syncRecord
		for _, c := range list {
			if !failed[c.blob] {
				recs = append(recs, c.rec)
			}
		}
		if err := s.st.put(recs...); err != nil {
			return changed, more, err
		}
	}
	return changed, more, nil
}

// vanished handles the messages here that are in no folder of the other server.
func (s *syncer) vanished(ctx context.Context, missing []local, held int, unknown []string, archive string) (changed, more bool, err error) {
	// Missed once is not gone: it may have been moved to a folder made since the pull listed them. The next pull lists
	// them anew, and what is missed again then is gone.
	suspects := map[string]int{}
	sure := missing[:0]
	for _, l := range missing {
		first, seen := s.suspects[l.msg.Blob]
		if !seen {
			first = s.pass
		}
		suspects[l.msg.Blob] = first
		if first < s.pass {
			sure = append(sure, l)
		}
	}
	s.suspects, more = suspects, len(sure) < len(missing)
	if missing = sure; len(missing) == 0 {
		return false, more, nil
	}
	all, gmail := s.src.AllMail(), s.src.Gmail()
	if len(missing) >= massRemoval && len(missing)*2 > held && all == "" && !gmail {
		s.p.log.Warn("linked account: more than half of the mail is gone at the other server; the copies here stay", "linked_account", s.a.ID, "messages", len(missing))
		recs := make([]syncRecord, len(missing))
		for i, l := range missing {
			recs[i] = syncRecord{Blob: l.msg.Blob, Parted: true}
		}
		return false, false, s.st.put(recs...)
	}
	slices.SortFunc(missing, func(a, b local) int { return strings.Compare(a.msg.Blob, b.msg.Blob) })
	if len(missing) > maxLookups {
		missing, more = missing[:maxLookups], true
	}
	gone := map[string][]uint32{}
	var recs []syncRecord
	for _, l := range missing {
		id := s.messageID(l.msg)
		if id == "" { // it cannot be asked for: the copy here stays
			recs = append(recs, syncRecord{Blob: l.msg.Blob, Parted: true})
			continue
		}
		found := false
		for _, f := range unknown {
			validity, uids, err := s.src.Find(ctx, f, id)
			if err != nil {
				if no, _ := imap.Refused(err); no || errors.Is(err, imap.ErrChanged) {
					found, more = true, true // not known now: asked again
					break
				}
				return changed, more, err
			}
			if len(uids) == 0 {
				continue
			}
			if err := s.p.engine.Alias(s.a.Store, s.origin, imap.MessageKey(f, validity, uids[0]), l.msg.Blob); err != nil {
				return changed, more, err
			}
			found, changed = true, true // the next round has its place
			break
		}
		if found {
			continue
		}
		kept := gmail && all == "" // Gmail with All Mail hidden from IMAP: a message without a label is archived there
		if all != "" {
			_, uids, err := s.src.Find(ctx, all, id)
			if no, _ := imap.Refused(err); no || errors.Is(err, imap.ErrChanged) {
				more = true
				continue
			}
			if err != nil {
				return changed, more, err
			}
			kept = len(uids) > 0
		}
		if !kept {
			gone[l.folder] = append(gone[l.folder], l.msg.UID)
			recs = append(recs, syncRecord{Blob: l.msg.Blob, Parted: true})
			continue
		}
		if archive != "" && l.folder != archive {
			m, err := s.moveHere(l, archive)
			if err != nil {
				return changed, more, err
			}
			changed, more = true, more || m
		}
		recs = append(recs, syncRecord{Blob: l.msg.Blob, Archived: true, Flags: l.msg.Flags & imap.Writable})
	}
	if err := s.st.put(recs...); err != nil {
		return changed, more, err
	}
	for f, uids := range gone {
		if _, err := s.h.Expunge(f, uids); err != nil && !errors.Is(err, store.ErrNoFolder) {
			return changed, more, err
		}
		changed = true
	}
	return changed, more, nil
}

// placeSent sees to it that a message sent from here is in Sent at the other server: the provider has kept it, and the
// pull knows it from its next run; or it has not within the grace, and the message is put there.
func (s *syncer) placeSent(ctx context.Context, rec syncRecord, l local) (more bool, err error) {
	id := s.messageID(l.msg)
	sent, known := s.folderOf(migrate.KindSent)
	if id == "" {
		return false, s.st.put(syncRecord{Blob: rec.Blob, Parted: true})
	}
	if !known {
		return true, nil // not placed yet: one is not made meanwhile
	}
	if sent == "" {
		made, err := s.src.CreateFolder(ctx, "", []string{"Sent"})
		if no, later := imap.Refused(err); no && !later {
			s.p.log.Warn("linked account: the other server has no Sent folder and takes none", "linked_account", s.a.ID, "error", err.Error())
			return false, s.st.put(syncRecord{Blob: rec.Blob, Parted: true})
		}
		if err != nil {
			return false, err
		}
		sent = made
	}
	_, uids, err := s.src.Find(ctx, sent, id)
	if no, _ := imap.Refused(err); no || errors.Is(err, imap.ErrChanged) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if len(uids) > 0 {
		return true, nil // the next pull knows it
	}
	grace := s.p.SentGrace
	if s.src.Gmail() {
		grace = max(grace, gmailGrace)
	}
	if s.p.Now().Sub(time.Unix(rec.Sent, 0)) < grace {
		return true, nil
	}
	data, err := s.read(l.msg)
	if err != nil {
		return false, err
	}
	err = s.src.Append(ctx, sent, data, l.msg.InternalDate, true)
	if no, later := imap.Refused(err); no && !later {
		s.p.log.Warn("linked account: the other server did not take a sent message into its Sent folder; it is in the one here", "linked_account", s.a.ID, "error", err.Error())
		return false, s.st.put(syncRecord{Blob: rec.Blob, Parted: true})
	} else if no {
		return true, nil
	}
	return true, err
}

// folderOf is the other server's folder of a kind (Trash, Sent) among those listed. A partial sync that has not listed
// one yet takes it from the kinds of every folder the source has, placed or not: a message moved or put there is in
// the pull's ledger (Alias) or found by its Message-ID, so the pull does not store it again when it gets there. known
// is false when the sync cannot tell, and "" is then not "there is none".
func (s *syncer) folderOf(kind migrate.Kind) (f string, known bool) {
	for id := range s.views {
		if s.kinds[id] == kind {
			return id, true
		}
	}
	if !s.partial {
		return "", true
	}
	for id, k := range s.kinds {
		if k == kind {
			return id, true
		}
	}
	return "", len(s.kinds) > 0
}

func (s *syncer) read(m store.Message) ([]byte, error) {
	r, err := s.h.OpenMessage(m)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, store.MaxImportedMessage+1))
}

// messageID is a message's Message-ID, "" for none or a file that cannot be read.
func (s *syncer) messageID(m store.Message) string {
	r, err := s.h.OpenMessage(m)
	if err != nil {
		return ""
	}
	defer r.Close()
	head, err := io.ReadAll(io.LimitReader(r, 64<<10))
	if err != nil {
		return ""
	}
	return migrate.MessageID(head)
}
