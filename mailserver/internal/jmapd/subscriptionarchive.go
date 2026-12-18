// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Archive a sender's mail (work item #1306, slice S4 of the manage subscriptions plan; docs/MAILSERVER.md,
// "Subscriptions"): the follow-ups of an unsubscribe. Subscription/archive moves the mail the account has from a
// sender to its Archive, and undoes that; the mail still to come goes to Archive by a rule the webmail writes with the
// rules that exist (SieveScript/set, docs/JMAP-RULES.md), and the webmail undoes it by taking the rule out. So:
//
//   - From the sender: one of the addresses of the message's From field is the address, compared without case: the
//     rule's address :is "from", so old mail and new mail get the same answer (the test of Label/applyToSender).
//   - Which mail: every folder of the account but Archive, Sent, Drafts, Junk and Trash (by their roles). The account
//     is the mailbox's own or a linked one (subscriptionAccount); a linked account's move goes to its server as any
//     Email/set move does. An account without an Archive folder is noArchive.
//   - At most maxArchiveMoves messages a call; more says there are others, and the next call moves them.
//   - The undo: what a call moved is kept in the account's "subscriptions" setting, by sender (the message and the
//     folder it came from), at most maxArchiveUndo messages in all (the oldest sender's go first). undo moves back,
//     to the folder it came from (the Inbox when that is gone), each kept message that is still in Archive, and
//     forgets it; one moved or removed since is left where it is and counted in notRestored.
//   - The answer has archiveMailboxId, for the rule, and rulesApply: false for a linked account, whose new mail does
//     not go through the rules (the webmail offers no rule there).
//   - One log line a call (jmap subscription archive), with the signed-in mailbox, the account and the counts; never
//     the sender's address or the mail.

// maxArchiveMoves bounds the messages one Subscription/archive call moves, or moves back; tests lower it.
var maxArchiveMoves = 1000

// maxArchiveUndo bounds the moves kept for the undo, all senders together.
const maxArchiveUndo = 10000

// archivedMail is what the archive of one sender moved, for its undo.
type archivedMail struct {
	At    time.Time      `json:"at"`
	Moves []archivedMove `json:"moves"`
}

// archivedMove is one message moved to Archive, and the folder it came from.
type archivedMove struct {
	Blob   string `json:"blob"`
	Folder string `json:"folder"`
}

// archiveFolders are the folders a sender's mail is taken from, and the Archive; "" when the account has none.
func archiveFolders(m *mailAcct) (map[string]bool, string) {
	from, archive := map[string]bool{}, ""
	for _, f := range m.h.Folders() {
		switch f.Role {
		case "archive":
			archive = f.ID
		case "sent", "drafts", "junk", "trash":
		default:
			from[f.ID] = true
		}
	}
	return from, archive
}

func subscriptionArchive(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
		Sender    *string `json:"sender"`
		OnlyCount bool    `json:"onlyCount"`
		Undo      bool    `json:"undo"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.Sender == nil {
		return nil, invalidArguments("sender is required: an address, as Subscription/query lists it.")
	}
	sd, e := parseSender(a.Sender, nil)
	if e != nil {
		return nil, invalidArguments("sender is one e-mail address, such as name@example.com.")
	}
	if a.OnlyCount && a.Undo {
		return nil, invalidArguments("onlyCount and undo are not given together.")
	}
	m, e := c.subscriptionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	from, archive := archiveFolders(m)
	if archive == "" {
		return nil, &methodError{Type: "noArchive", Description: "The account has no Archive folder."}
	}
	mb := m.h.Mailbox()
	answer := map[string]any{"accountId": m.id, "sender": sd.from, "archiveMailboxId": mailboxID(archive), "rulesApply": m.linked == ""}
	audit := func(outcome string, counts ...any) {
		c.srv.log.Info("jmap subscription archive", append([]any{"account", accountID(c.account.Mailbox), "subscription_account", m.id, "outcome", outcome}, counts...)...)
	}
	if a.Undo {
		restored, notRestored, more, err := c.srv.unarchiveSender(m, sd.from, archive)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		undoable, err := c.srv.undoable(mb, sd.from)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		audit("undone", "restored", restored, "not_restored", notRestored)
		answer["restored"], answer["notRestored"], answer["more"], answer["undoable"] = restored, notRestored, more, undoable
		return answer, nil
	}

	msgs, err := findSenderIn(m, from, sd, "")
	if err != nil {
		c.srv.log.Error("jmap subscriptions: part of the word index could not be read; those messages were read", "account", accountID(c.account.Mailbox), "error", err.Error())
	}
	if a.OnlyCount {
		undoable, err := c.srv.undoable(mb, sd.from)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		answer["found"], answer["undoable"] = len(msgs), undoable
		return answer, nil
	}
	more := len(msgs) > maxArchiveMoves
	if more {
		msgs = msgs[:maxArchiveMoves]
	}
	var moved []archivedMove
	failed := 0
	for _, x := range msgs {
		_, err := m.h.Move(x.folder, x.uid, archive)
		switch {
		case errors.Is(err, store.ErrNoMessage):
			// moved or removed since it was found: not counted
		case err != nil: // a full Archive, a keyword limit
			failed++
		default:
			moved = append(moved, archivedMove{Blob: x.blob, Folder: x.folder})
		}
	}
	if len(moved) > 0 {
		if err := c.srv.keepArchived(mb, sd.from, moved, c.srv.now()); err != nil {
			c.srv.log.Error("jmap subscription archive: the undo not kept", "account", accountID(c.account.Mailbox), "error", err.Error())
		}
	}
	undoable, err := c.srv.undoable(mb, sd.from)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	audit("archived", "archived", len(moved), "failed", failed, "more", more)
	answer["archived"], answer["failed"], answer["more"], answer["undoable"] = len(moved), failed, more, undoable
	return answer, nil
}

// undoable is how many messages of the sender an undo would look for.
func (s *Server) undoable(mb store.Mailbox, sender string) (int, error) {
	s.unsub.mu.Lock()
	defer s.unsub.mu.Unlock()
	f, err := s.readSenderStates(mb)
	if err != nil {
		return 0, err
	}
	return len(f.Archived[sender].Moves), nil
}

// keepArchived adds moves to the sender's undo; the oldest senders' go when the moves kept are over maxArchiveUndo.
func (s *Server) keepArchived(mb store.Mailbox, sender string, moves []archivedMove, at time.Time) error {
	s.unsub.mu.Lock()
	defer s.unsub.mu.Unlock()
	f, err := s.readSenderStates(mb)
	if err != nil {
		return err
	}
	if f.Archived == nil {
		f.Archived = map[string]archivedMail{}
	}
	rec := f.Archived[sender]
	have := map[string]bool{}
	for _, mv := range moves {
		have[mv.Blob] = true
	}
	rec.Moves = slices.DeleteFunc(rec.Moves, func(mv archivedMove) bool { return have[mv.Blob] })
	rec.Moves, rec.At = append(rec.Moves, moves...), at
	if len(rec.Moves) > maxArchiveUndo {
		rec.Moves = rec.Moves[len(rec.Moves)-maxArchiveUndo:]
	}
	f.Archived[sender] = rec
	for {
		total, oldest := 0, ""
		for k, v := range f.Archived {
			total += len(v.Moves)
			if k != sender && (oldest == "" || v.At.Before(f.Archived[oldest].At)) {
				oldest = k
			}
		}
		if total <= maxArchiveUndo || oldest == "" {
			break
		}
		delete(f.Archived, oldest)
	}
	return s.writeSenderStates(mb, f)
}

// unarchiveSender moves back what the sender's archive moved and is still in Archive, at most maxArchiveMoves, and
// forgets what it looked at: restored, those moved or removed since, and whether some are left for the next call.
func (s *Server) unarchiveSender(m *mailAcct, sender, archive string) (restored, notRestored int, more bool, err error) {
	mb := m.h.Mailbox()
	s.unsub.mu.Lock()
	f, err := s.readSenderStates(mb)
	s.unsub.mu.Unlock()
	if err != nil {
		return 0, 0, false, err
	}
	todo := f.Archived[sender].Moves
	if more = len(todo) > maxArchiveMoves; more {
		todo = todo[len(todo)-maxArchiveMoves:] // the newest first, so a second archive is undone before the first
	}
	if len(todo) == 0 {
		return 0, 0, false, nil
	}
	msgs, err := m.h.Messages(archive)
	if err != nil {
		return 0, 0, false, err
	}
	inArchive := make(map[string]uint32, len(msgs))
	for _, msg := range msgs {
		inArchive[msg.Blob] = msg.UID
	}
	exists := map[string]bool{}
	for _, fi := range m.h.Folders() {
		exists[fi.ID] = true
	}
	done := map[string]bool{} // forgotten: moved back, or no longer in Archive; a move that failed is kept for a retry
	for _, mv := range todo {
		uid, ok := inArchive[mv.Blob]
		if !ok {
			notRestored++
			done[mv.Blob] = true
			continue
		}
		to := mv.Folder
		if !exists[to] || to == archive {
			to = m.h.Inbox()
		}
		switch _, err := m.h.Move(archive, uid, to); {
		case errors.Is(err, store.ErrNoMessage):
			notRestored++
			done[mv.Blob] = true
		case err != nil: // a full folder, a keyword limit
			notRestored++
		default:
			restored++
			done[mv.Blob] = true
		}
	}
	s.unsub.mu.Lock()
	defer s.unsub.mu.Unlock()
	if f, err = s.readSenderStates(mb); err != nil {
		return restored, notRestored, more, err
	}
	rec, ok := f.Archived[sender]
	if !ok {
		return restored, notRestored, more, nil
	}
	rec.Moves = slices.DeleteFunc(rec.Moves, func(mv archivedMove) bool { return done[mv.Blob] })
	if len(rec.Moves) == 0 {
		delete(f.Archived, sender)
	} else {
		f.Archived[sender] = rec
	}
	return restored, notRestored, more, s.writeSenderStates(mb, f)
}
