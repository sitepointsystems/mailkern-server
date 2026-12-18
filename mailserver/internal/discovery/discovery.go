// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package discovery is eDiscovery across a tenant (M8.4, work item #469; docs/MAILSERVER.md, section 7): searching
// the mail of many mailboxes of one tenant at once, their folders and what litigation holds kept of them
// (store/hold.go), and exporting what was found, byte for byte, with a manifest. Two calls on the internal port:
//
//	/internal/v1/discovery/search   the messages that meet the conditions, a page of summaries and where to go on
//	/internal/v1/discovery/export   the same messages as a ZIP file: each message's file and a manifest last
//
// The control plane decides who may ask and which mailboxes are in the case; mk-mail trusts the token, checks every
// id, and reads only the mailboxes it is given, of the one tenant it is given. Nothing here changes the store: a
// mailbox the store does not have is not made, and no flag is set.
//
// Every call is bounded: the messages it looks at, the messages it reads from disk, and its time. A call that comes
// to a bound stops after a whole message and answers a cursor, so the caller goes on with the next call where this
// one stopped. The order is fixed: the mailboxes by id, in each the folders by id and then the hold area, in a
// folder the messages by UID and in the hold area by blob id. So a cursor stays good when messages come and go: what
// came after it is found, what went is not.
package discovery

import (
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Limits of a request and of the work one call does.
const (
	// MaxMailboxes is the most mailboxes one call searches: a tenant's mailboxes, as the principals' answer allows.
	MaxMailboxes = 10_000
	// MaxText is the most bytes of each text condition.
	MaxText = 1000
	// MaxPage and DefaultPage bound the hits of one search call.
	MaxPage     = 500
	DefaultPage = 100
	// MaxExportMessages and DefaultExportMessages bound the messages of one export call.
	MaxExportMessages     = 1000
	DefaultExportMessages = 200
	// MaxCursor is the longest cursor: a mailbox id, a folder id and a blob id.
	MaxCursor = 120
	// maxShown is the most bytes of a From, To or Subject shown in a hit.
	maxShown = 1000
	// findBatch is how many messages of a folder are given to the word index at once.
	findBatch = 2000
)

// The bounds of one call; tests lower them.
var (
	maxExamined = 200_000 // the messages looked at, by their index record or hold note
	maxReads    = 5_000   // the messages read from disk to answer a condition
	// searchTime and exportTime are how long a call goes on to new messages. The answer's write deadline is
	// writeMargin later (the internal server's own is 10 s), and the control plane waits 30 s and 58 s.
	searchTime     = 18 * time.Second
	exportTime     = 40 * time.Second
	maxExportBytes = int64(512 << 20)
)

// writeMargin is the time an answer has to be written after its call stopped looking.
const writeMargin = 10 * time.Second

var errUnknownCursor = errors.New("discovery: not a cursor of this search")

// The areas of a mailbox, as a hit names them; heldArea is also the hold area's place in a cursor.
const (
	areaFolder = "folder"
	areaHeld   = "held"
	heldArea   = "held"
)

// Held says which areas of a mailbox are searched.
type Held string

// The areas searched.
const (
	HeldInclude Held = "include" // the folders and the hold area, the default
	HeldOnly    Held = "only"    // only what litigation holds kept
	HeldExclude Held = "exclude" // only the folders
)

// Query is what a search or an export looks for. Every condition given must be met; none given is every message.
type Query struct {
	Text    string // in any field: the body, the subject, the addresses
	From    string // in From
	To      string // in To, Cc or Bcc
	Subject string // in Subject
	// After and Before bound the internal date (when the message came to the mailbox): After inclusive, Before not.
	After, Before time.Time
	Held          Held
}

// conditions are the query's text conditions, parsed.
func (q Query) conditions() ([]mailtext.Condition, error) {
	var conds []mailtext.Condition
	for _, c := range []struct {
		text string
		in   []mailtext.In
	}{
		{q.Text, nil},
		{q.From, []mailtext.In{mailtext.InFrom}},
		{q.To, []mailtext.In{mailtext.InTo, mailtext.InCc, mailtext.InBcc}},
		{q.Subject, []mailtext.In{mailtext.InSubject}},
	} {
		if strings.TrimSpace(c.text) == "" {
			continue
		}
		cond, err := mailtext.ParseCondition(c.text, c.in...)
		if err != nil {
			return nil, err
		}
		conds = append(conds, cond)
	}
	return conds, nil
}

// position is where a call stopped: the last message it was done with.
type position struct {
	mailbox string
	area    string // a folder id, or heldArea
	key     string // a UID in decimal, or a blob id
}

func (p position) String() string { return p.mailbox + "." + p.area + "." + p.key }

// parseCursor reads a cursor this package answered, for a search of these mailboxes (sorted).
func parseCursor(c string, mailboxes []string) (position, error) {
	if len(c) > MaxCursor {
		return position{}, errUnknownCursor
	}
	parts := strings.Split(c, ".")
	if len(parts) != 3 {
		return position{}, errUnknownCursor
	}
	p := position{mailbox: parts[0], area: parts[1], key: parts[2]}
	if _, found := slices.BinarySearch(mailboxes, p.mailbox); !found {
		return position{}, errUnknownCursor
	}
	switch {
	case p.area == heldArea:
		if !store.ValidBlobID(p.key) {
			return position{}, errUnknownCursor
		}
	case store.ValidStoreID(p.area):
		if _, err := parseUID(p.key); err != nil {
			return position{}, errUnknownCursor
		}
	default:
		return position{}, errUnknownCursor
	}
	return p, nil
}

func parseUID(s string) (uint32, error) {
	if s == "" || len(s) > 10 || s[0] == '0' && s != "0" {
		return 0, errUnknownCursor
	}
	n, err := strconv.ParseUint(s, 10, 32)
	return uint32(n), err
}

// Found is one message found: in a folder (Area "folder", with its UID) or kept by a hold (Area "held", with when
// it was removed and the folder it was removed from).
type Found struct {
	Mailbox      string
	Area         string
	FolderID     string // the folder's id; empty in the hold area
	Folder       string // the folder's name; in the hold area, the folder it was removed from
	UID          uint32
	Blob         string
	InternalDate time.Time
	Removed      time.Time
	Size         int64

	key string // its place in the order
}

// open opens the found message's file.
func (f Found) open(st *store.Store, tenant string) (io.ReadCloser, error) {
	mb := store.Mailbox{Tenant: tenant, ID: f.Mailbox}
	if f.Area == areaHeld {
		return st.OpenHeldCopy(mb, f.Blob)
	}
	return st.OpenBlob(mb, f.Blob)
}

// walker goes through the mailboxes in their order, from a position on, and gives each message that meets the
// query to visit, until visit says stop, a bound is reached or there is nothing more.
type walker struct {
	st       *store.Store
	tenant   string
	q        Query
	conds    []mailtext.Condition
	deadline time.Time
	now      func() time.Time

	examined, reads, unreadable int
	stopped                     bool     // a bound or visit stopped the walk; next is where to go on
	next                        position // the last message the walk was done with
}

// visitFunc is told of each message found, in the order of the walk. It
// returns false to stop after this message.
type visitFunc func(f Found) bool

// within reports whether the walk may look at one more message, reading it when read is true. The first message of
// a call is always looked at, so every call moves on and its cursor names a message.
func (w *walker) within(read bool) bool {
	if w.examined == 0 {
		return true
	}
	if w.examined >= maxExamined || read && w.reads >= maxReads || !w.now().Before(w.deadline) {
		w.stopped = true
		return false
	}
	return true
}

// inRange reports whether an internal date is within the query's dates.
func (w *walker) inRange(t time.Time) bool {
	return (w.q.After.IsZero() || !t.Before(w.q.After)) && (w.q.Before.IsZero() || t.Before(w.q.Before))
}

// run walks mailboxes (sorted) from the position after (the zero position for the start).
func (w *walker) run(mailboxes []string, after position, visit visitFunc) error {
	inStore, err := w.st.MailboxIDs(w.tenant)
	if err != nil {
		return err
	}
	withHold, err := w.st.HeldMailboxes(w.tenant)
	if err != nil {
		return err
	}
	for _, id := range mailboxes {
		if after.mailbox != "" && id < after.mailbox {
			continue
		}
		from := position{}
		if id == after.mailbox {
			from = after
		}
		_, has := slices.BinarySearch(inStore, id)
		_, held := slices.BinarySearch(withHold, id)
		if has && w.q.Held != HeldOnly && from.area != heldArea {
			if err := w.folders(id, from, visit); err != nil || w.stopped {
				return err
			}
		}
		if held && w.q.Held != HeldExclude {
			if err := w.held(id, from, visit); err != nil || w.stopped {
				return err
			}
		}
	}
	return nil
}

// folders walks the folders of one mailbox.
func (w *walker) folders(id string, from position, visit visitFunc) error {
	h, err := w.st.Open(store.Mailbox{Tenant: w.tenant, ID: id})
	if errors.Is(err, store.ErrGone) {
		return nil
	}
	if err != nil {
		return err
	}
	folders := h.Folders()
	slices.SortFunc(folders, func(a, b store.FolderInfo) int { return strings.Compare(a.ID, b.ID) })
	for _, f := range folders {
		if from.area != "" && f.ID < from.area {
			continue
		}
		var afterUID uint32
		if f.ID == from.area {
			afterUID, _ = parseUID(from.key)
		}
		msgs, err := h.Messages(f.ID)
		if err != nil { // a folder whose index cannot be read: counted, the others are searched
			w.unreadable++
			continue
		}
		var cands []store.Message
		for _, m := range msgs {
			if m.UID > afterUID && w.inRange(m.InternalDate) {
				cands = append(cands, m)
			}
		}
		for len(cands) > 0 {
			batch := cands[:min(len(cands), findBatch)]
			cands = cands[len(batch):]
			if err := w.batch(h, id, f, batch, visit); err != nil || w.stopped {
				return err
			}
		}
	}
	return nil
}

// batch looks at some messages of one folder, in UID order.
func (w *walker) batch(h *store.Handle, mailbox string, f store.FolderInfo, msgs []store.Message, visit visitFunc) error {
	var index *store.Found
	if len(w.conds) > 0 {
		blobs := make([]string, len(msgs))
		for i, m := range msgs {
			blobs[i] = m.Blob
		}
		var err error
		index, err = h.Find(w.conds, blobs)
		if errors.Is(err, store.ErrSearchTooBroad) {
			return err
		}
		// with another error the messages of the part that could not be read count as not held: they are read
	}
	for i, m := range msgs {
		meets, read := true, false
		if index != nil {
			held := index.Held(i)
			if held {
				for c := range w.conds {
					meets = meets && index.Meets(i, c)
				}
			}
			read = meets && (!held || slices.ContainsFunc(w.conds, mailtext.Condition.HasPhrase))
			if !w.within(read) {
				return nil
			}
			if read {
				w.reads++
				r, done := h.SearchReader(m)
				meets = meetsAll(r, w.conds, held)
				done()
			}
		} else if !w.within(false) {
			return nil
		}
		w.examined++
		key := strconv.FormatUint(uint64(m.UID), 10)
		w.next = position{mailbox: mailbox, area: f.ID, key: key}
		if meets && !visit(Found{Mailbox: mailbox, Area: areaFolder, FolderID: f.ID, Folder: f.Name, UID: m.UID, Blob: m.Blob, InternalDate: m.InternalDate, Size: m.Size, key: key}) {
			w.stopped = true
			return nil
		}
	}
	return nil
}

// held walks the hold area of one mailbox. The word index does not hold what a hold kept, so with text
// conditions each message is read.
func (w *walker) held(id string, from position, visit visitFunc) error {
	copies, _, err := w.st.HeldCopies(store.Mailbox{Tenant: w.tenant, ID: id})
	if err != nil {
		return err
	}
	afterBlob := ""
	if from.area == heldArea {
		afterBlob = from.key
	}
	for _, c := range copies {
		if c.Blob <= afterBlob || !w.inRange(c.InternalDate) {
			continue
		}
		read := len(w.conds) > 0
		if !w.within(read) {
			return nil
		}
		meets := true
		if read {
			w.reads++
			meets = w.readMeets(Found{Mailbox: id, Area: areaHeld, Blob: c.Blob}, c.Size)
		}
		w.examined++
		w.next = position{mailbox: id, area: heldArea, key: c.Blob}
		f := Found{Mailbox: id, Area: areaHeld, Folder: c.Folder, Blob: c.Blob, InternalDate: c.InternalDate, Removed: c.Removed, Size: c.Size, key: c.Blob}
		if meets && !visit(f) {
			w.stopped = true
			return nil
		}
	}
	return nil
}

// readMeets reads a message to answer every condition; one that cannot be read meets none and is counted.
func (w *walker) readMeets(f Found, size int64) bool {
	rc, err := f.open(w.st, w.tenant)
	if err != nil {
		w.unreadable++
		return false
	}
	defer rc.Close()
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		w.unreadable++
		return false
	}
	msg, err := mailtext.Read(ra, size)
	if err != nil {
		w.unreadable++
		return false
	}
	return meetsAll(mailtext.NewReader(msg), w.conds, false)
}

// meetsAll reports whether a message meets every condition: all of each, or, for one the word index found (indexed),
// only the order of its phrases.
func meetsAll(r *mailtext.Reader, conds []mailtext.Condition, indexed bool) bool {
	for _, c := range conds {
		if indexed && !r.HasPhrases(c) || !indexed && !r.Meets(c) {
			return false
		}
	}
	return true
}

// Headline is what a hit shows of a message: its From, To and Subject as text, and its Date.
type Headline struct {
	From, To, Subject string
	Sent              time.Time
	HasAttachment     bool
}

// headline reads a found message's headline; a message that cannot be read has an empty one.
func headline(st *store.Store, tenant string, f Found) (Headline, bool) {
	rc, err := f.open(st, tenant)
	if err != nil {
		return Headline{}, false
	}
	defer rc.Close()
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		return Headline{}, false
	}
	msg, err := mailtext.Read(ra, f.Size)
	if err != nil {
		return Headline{}, false
	}
	var h Headline
	if raw, ok := mailtext.LastValue(msg.Fields, "From"); ok {
		h.From = shown(mailtext.AsText(raw))
	}
	if raw, ok := mailtext.LastValue(msg.Fields, "To"); ok {
		h.To = shown(mailtext.AsText(raw))
	}
	if raw, ok := mailtext.LastValue(msg.Fields, "Subject"); ok {
		h.Subject = shown(mailtext.AsText(raw))
	}
	s := msg.Summary()
	if s.HasSent {
		h.Sent = s.Sent
	}
	h.HasAttachment = s.HasAttachment
	return h, true
}

// shown is a header's text on one line, at most maxShown bytes, cut at a character, without control characters.
func shown(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return ' '
		}
		return r
	}, mailtext.Unfold(s))
	s = strings.TrimSpace(s)
	if len(s) <= maxShown {
		return s
	}
	cut := maxShown
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
