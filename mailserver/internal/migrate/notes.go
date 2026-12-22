// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The notes of an import (#1697 S2b): a source that holds notes as well as mail (Microsoft 365) lists them whole, and
// the engine writes each, after the mail, the contacts and the calendars, as a note message (package applenote) into
// the mailbox's Notes folder, where the webmail, JMAP and the phone's Notes app read it. A note keeps an identifier
// of its own made from the source's id, so a note the source changed replaces the message made before, in the folder
// it is in now; one it did not change is not written again, whatever a person did with it here; and nothing the source
// deleted is deleted here.
//
// While notes are brought, a top folder of the source called Notes is left out of the mail (skipNotesFolder), so no
// note comes a second time as a plain message that the notes views do not show. The report counts it.

// SourceNote is one note at the source, converted.
type SourceNote struct {
	// ID is the source's id of the note, which must not change while the note lives there.
	ID string
	// Version tells one version of the note from another; "" when the source cannot tell.
	Version string
	// Reason, when set, is why the source could not convert the note, in one word of the source's; it is then left out.
	Reason string
	// Title is one line; HTML the body; both within applenote's limits, as the Categories are.
	Title, HTML string
	Categories  []string
	// Created and Updated are the source's times; a zero one is taken from the other, or is the time of import.
	Created, Updated time.Time
	// Lost counts what the note leaves out, by the source's names.
	Lost map[string]int
}

// NotePage is one part of the listing of the notes.
type NotePage struct {
	Notes []SourceNote
	// Next is where the listing goes on, "" on the last page. Every run lists the notes from the start.
	Next string
}

// NoteSource is a Source that holds notes too.
type NoteSource interface {
	// Notes lists the notes from cursor on ("" from the start), without those deleted at the source.
	Notes(ctx context.Context, cursor string) (NotePage, error)
}

// Reasons of the engine's own a note is left out for, beside the source's.
const (
	NoteTooLarge = "too_large" // larger than a note may be
	NoteInvalid  = "invalid"   // not a note the notes store takes
	NoteFull     = "full"      // the Notes folder is full; every run tries it again
	// notesFolderSkipped names the source's mail folder called Notes, left out of the mail.
	notesFolderSkipped = "notes"
)

// NoteCounts are the counts of an import's notes, from its ledger.
type NoteCounts struct {
	// Imported notes are in the Notes folder; LeftOut are not, and Reasons says why by name.
	Imported, LeftOut int64
	Reasons           map[string]int64
	// Lost is what the imported notes lost, by name; Skipped the source's mail folders left out for the notes.
	Lost, Skipped map[string]int64
}

func noteCounts(l *calendarLedger) *NoteCounts {
	c := l.counts()
	return &NoteCounts{Imported: c.Imported, LeftOut: c.LeftOut, Reasons: c.Reasons, Lost: c.Lost, Skipped: c.Skipped}
}

// The notes' ledger is one of its own with the calendars' lines (calendars.go): "m" is a note, "i" the folder it was
// put in, "s" the mail folders left out. It has no "b" and no "c" lines.
func noteLedgerKey(mb store.Mailbox, origin string) string {
	return ledgerKey(mb, origin+"\x00notes")
}

func openNoteLedger(st *store.Store, mb store.Mailbox, origin string) (*calendarLedger, error) {
	return openItemLedger(st, mb, noteLedgerKey(mb, origin), "notes")
}

// skipNotesFolder leaves the mailbox's own top folder called Notes out of the mail and says how many that were. The
// folders below it and the Online Archive's stay: the notes' listing does not hold what is in them.
func skipNotesFolder(mapped []Mapped) (rest []Mapped, skipped int) {
	for _, m := range mapped {
		if m.Folder.Part == "" && m.Target.Role == "" && len(m.Target.Path) == 1 &&
			strings.EqualFold(strings.TrimSpace(m.Folder.Name), applenote.Folder) {
			skipped++
			continue
		}
		rest = append(rest, m)
	}
	return rest, skipped
}

// notes imports the source's notes, after everything else. A source that cannot be read stops the run, a full mailbox
// is store.ErrOverQuota as for the mail, and a note that cannot be written is counted and tried again by the next run.
func (r *run) notes(ctx context.Context) error {
	src, ok := r.job.Source.(NoteSource)
	if !ok {
		r.fail("the source holds no notes", nil)
		return nil
	}
	if r.nled == nil {
		led, err := openNoteLedger(r.e.store, r.job.Mailbox, r.job.Origin)
		if err != nil {
			return err
		}
		r.nled = led
	}
	if err := r.nled.skipped(notesFolderSkipped, r.notesLeft); err != nil {
		return err
	}
	heads := map[string]string{} // the identifiers of the note messages read in this run, by their blobs
	seen := map[string]bool{}
	for cursor := ""; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := src.Notes(ctx, cursor)
		if err != nil {
			return fmt.Errorf("migrate: the notes' listing: %w", err)
		}
		for _, n := range page.Notes {
			if n.ID == "" || len(n.ID) > MaxSourceID {
				r.fail("the source listed a note without a usable id", nil)
				continue
			}
			if err := r.note(ctx, n, heads); err != nil {
				return err
			}
		}
		if !r.report(ctx) {
			return errStop
		}
		if page.Next == "" {
			return nil
		}
		if seen[page.Next] {
			r.fail("the source's listing went wrong", errors.New("a listing that does not move on"))
			return nil
		}
		seen[page.Next] = true
		cursor = page.Next
	}
}

// note brings one note, when this version of it is not here or left out already.
func (r *run) note(ctx context.Context, n SourceNote, heads map[string]string) error {
	key := blobID(r.job.Mailbox, r.job.Origin, "note\x00"+n.ID)
	version := versionSum(n.Version)
	if r.nled.has(key, version) {
		return nil
	}
	was := r.nled.calendarOf(key) // the folder an earlier version was put in, "" when none was
	leave := func(reason, why, version string) error {
		r.p.LastError = why
		return r.nled.write([]calendarEntry{{X: key, W: reason, R: version, I: was}})
	}
	if n.Reason != "" {
		if !usableWord(n.Reason) {
			n.Reason = NoteInvalid
		}
		return leave(n.Reason, "a note could not be converted", version)
	}
	entry := calendarEntry{M: key, I: was, R: version, H: noteSum(n), L: usableLosses(n.Lost)}
	if was != "" && r.nled.sumOf(key) == entry.H {
		return r.nled.write([]calendarEntry{entry}) // a new version at the source, the same note: not written over
	}
	if n.Updated.IsZero() {
		n.Updated = n.Created
	}
	if n.Updated.IsZero() {
		n.Updated = time.Now().UTC()
	}
	if n.Created.IsZero() {
		n.Created = n.Updated
	}
	_, domain, _ := strings.Cut(r.job.Account, "@")
	uid := noteUID(key)
	data, err := applenote.Build(applenote.Note{UID: uid, Title: n.Title, HTML: n.HTML, Categories: n.Categories,
		Created: n.Created, Updated: n.Updated, From: r.job.Account, Domain: domain})
	switch {
	case err != nil && len(n.HTML) > applenote.MaxHTML:
		return leave(NoteTooLarge, "a note is larger than the notes take", version)
	case err != nil:
		return leave(NoteInvalid, "a note is not one the notes take", version)
	}
	blob := blobID(r.job.Mailbox, r.job.Origin, "note\x00"+n.ID+"\x00"+version+"\x00"+entry.H)
	entry.I, err = r.putNote(uid, blob, data, n.Updated, was != "", heads)
	switch {
	case err == nil:
		return r.nled.write([]calendarEntry{entry})
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, store.ErrOverQuota):
		return err
	case errors.Is(err, store.ErrFolderFull):
		return leave(NoteFull, "the Notes folder is full", "")
	}
	r.fail("a note could not be written", err)
	return nil
}

// putNote writes a note's message and answers the folder it is in. With replaces, it goes into the folder the note is
// in now, with its flags and keywords, and every older message of the note goes, after the new one is safe: a crash
// between the two leaves both, of which the notes views show one, and the next run ends the work.
func (r *run) putNote(uid, blob string, data []byte, updated time.Time, replaces bool, heads map[string]string) (string, error) {
	var old []noteCopy
	if replaces {
		var err error
		if old, err = r.noteCopies(uid, heads); err != nil {
			return "", err
		}
	}
	folder, flags, keywords := "", store.FlagSeen, []string(nil)
	var latest store.Message
	for _, c := range old {
		if folder == "" || c.msg.InternalDate.After(latest.InternalDate) {
			folder, latest = c.folder, c.msg
			flags, keywords = c.msg.Flags&^store.FlagDeleted|store.FlagSeen, c.msg.Keywords
		}
	}
	if folder == "" {
		id, err := resolve(r.h, Target{Path: []string{applenote.Folder}})
		if err != nil {
			return "", err
		}
		folder = id
	}
	m, repeated, err := r.e.store.ImportMessage(r.job.Mailbox, folder, blob, updated, flags, int64(len(data)), bytes.NewReader(data))
	if err == nil && repeated && m.Blob == "" { // written before a crash, and removed here before this run
		m, err = r.h.Append(folder, bytes.NewReader(data), updated, flags, keywords)
	}
	if err != nil {
		return "", err
	}
	if len(keywords) > 0 && !repeated {
		if _, err := r.h.SetFlags(folder, m.UID, flags, keywords); err != nil {
			return "", err
		}
	}
	gone := map[string][]uint32{}
	for _, c := range old {
		if c.msg.Blob != m.Blob {
			gone[c.folder] = append(gone[c.folder], c.msg.UID)
		}
	}
	for f, uids := range gone {
		if _, err := r.h.Expunge(f, uids); err != nil && !errors.Is(err, store.ErrNoFolder) {
			return "", err
		}
	}
	return folder, nil
}

type noteCopy struct {
	folder string
	msg    store.Message
}

// noteCopies are the messages of the note uid in the Notes folders. A message's identifier is read once a run.
func (r *run) noteCopies(uid string, heads map[string]string) ([]noteCopy, error) {
	var out []noteCopy
	for _, fi := range r.h.Folders() {
		if !applenote.InNotes(fi.Name) {
			continue
		}
		msgs, err := r.h.Messages(fi.ID)
		if errors.Is(err, store.ErrNoFolder) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			id, known := heads[m.Blob]
			if !known {
				if id, err = r.noteUIDOf(m); err != nil {
					continue // expunged meanwhile, or a file that cannot be read
				}
				heads[m.Blob] = id
			}
			if id == uid {
				out = append(out, noteCopy{folder: fi.ID, msg: m})
			}
		}
	}
	return out, nil
}

// maxNoteHead bounds the header read of a message in a Notes folder.
const maxNoteHead = 256 << 10

// noteUIDOf is the identifier of a note message, "" for a message that is not a note or has none.
func (r *run) noteUIDOf(m store.Message) (string, error) {
	rc, err := r.h.OpenMessage(m)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	// a header that does not parse to its end still gives the fields before the bad line
	head, _ := textproto.NewReader(bufio.NewReader(io.LimitReader(rc, maxNoteHead))).ReadMIMEHeader()
	if !applenote.IsNoteType(head.Get(applenote.TypeField)) {
		return "", nil
	}
	return strings.TrimSpace(head.Get(applenote.UIDField)), nil
}

// noteUID is a note's identifier in the mailbox, in the form Apple writes, from its key in the ledger: the same in every
// run, and the source's id cannot be read from it.
func noteUID(key string) string {
	k := strings.ToUpper(key)
	return k[:8] + "-" + k[8:12] + "-" + k[12:16] + "-" + k[16:20] + "-" + k[20:]
}

// noteSum tells whether a note says the same as before: its title, body, categories and creation, not its last change.
func noteSum(n SourceNote) string {
	return shortSum("note\x00", []byte(n.Title+"\x00"+n.HTML+"\x00"+strings.Join(n.Categories, "\x01")+"\x00"+n.Created.UTC().Format(time.RFC3339)))
}
