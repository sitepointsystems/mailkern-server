// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"errors"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Notes over ActiveSync ([MS-ASNOTE], work item #781), on the one notes store of a mailbox (package applenote, work
// item #730): the messages in Apple's format in the IMAP folder "Notes" and the folders below it, which the iPhone's
// Notes app reads over IMAP and JMAP clients read as Note objects. Nothing is copied: a note changed on the phone is
// a new version of the note message, as the Notes app and JMAP write one, and a note changed elsewhere is changed
// for the phone.
//
//   - Collections. Each Notes folder is a notes collection (the folder "Notes" the default one, type 10; the folders
//     below it user notes folders, type 17; folders.go). While the mailbox has no folder "Notes", the stand-in stays,
//     and the first note added to it makes the folder.
//   - Items. A note's ServerId is "<collection id>:<note id>", the note id being applenote.NoteID of its identifier,
//     the same id JMAP gives it, stable across edits. A note is in the collection of the folder its newest version
//     is in. The ETag kept in a device's state is the newest version's blob, so any edit, by anyone, is a change.
//   - Fields. Subject (the title), the body (the note's HTML, or its text when the device asks for plain text),
//     MessageClass IPM.StickyNote, LastModifiedDate (the Date field) and Categories (the Keywords field).
//   - Changes are merges: a device's subject, body and categories are compared with the note as the device was shown
//     it, and a note sent back unchanged is not written. A body left out stays; a body changed in plain text becomes
//     the note's HTML a line per div, as the Notes app writes plain text. The title follows the first line while it
//     did (as JMAP's Note/set). A note with attachments, or without an identifier, is not edited (status 6): an edit
//     would lose them.
//   - Delete removes every version of the note.

// The Notes class's message class ([MS-ASNOTE] 2.2.2.4).
const noteClass = "IPM.StickyNote"

// noteHead is what a note message's header says; note false for a message that is no note.
type noteHead struct {
	note             bool
	uid, title       string
	created, updated time.Time
	categories       []string
}

// noteCache keeps the heads of note messages, by mailbox and blob (a blob never changes).
type noteCache struct {
	mu sync.Mutex
	m  map[noteKey]noteHead
}

type noteKey struct {
	mb   ext.Mailbox
	blob string
}

const maxNoteHeads = 20000

func (c *noteCache) get(k noteKey) (noteHead, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.m[k]
	return h, ok
}

func (c *noteCache) put(k noteKey, h noteHead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxNoteHeads {
		c.m = map[noteKey]noteHead{} // start over: the next reads fill it again
	}
	c.m[k] = h
}

// readNoteHead reads a message's head.
func readNoteHead(mm *mailMsg) noteHead {
	if !applenote.IsNoteType(mm.header(applenote.TypeField)) {
		return noteHead{}
	}
	h := noteHead{note: true, created: mm.m.InternalDate, updated: mm.m.InternalDate, title: mm.subject()}
	if u := mm.header(applenote.UIDField); u != "" && len(u) <= 1024 {
		h.uid = u
	}
	if t, err := mail.ParseDate(mm.header("Date")); err == nil {
		h.updated, h.created = t, t
	}
	if t, err := mail.ParseDate(mm.header(applenote.CreatedField)); err == nil {
		h.created = t
	}
	h.categories = applenote.ParseCategories(mm.header(applenote.KeywordsField))
	return h
}

func (h *Handler) noteHeadOf(mh ext.Mail, m ext.Message) (noteHead, bool) {
	k := noteKey{mb: mh.Mailbox(), blob: m.Blob}
	if nh, ok := h.notes.get(k); ok {
		return nh, true
	}
	mm, err := openMail(mh, m)
	if err != nil {
		return noteHead{}, false
	}
	defer mm.close()
	nh := readNoteHead(mm)
	h.notes.put(k, nh)
	return nh, true
}

// noteCopy is one message of a note.
type noteCopy struct {
	folder string
	msg    ext.Message
}

// noteRec is a note: its newest version, and every message of it.
type noteRec struct {
	id     string
	head   noteHead
	folder string
	msg    ext.Message
	copies []noteCopy
}

// newerNote: whether a message is a later version of a note than the record's (as JMAP decides it).
func newerNote(h noteHead, m ext.Message, r *noteRec) bool {
	switch {
	case !h.updated.Equal(r.head.updated):
		return h.updated.After(r.head.updated)
	case !m.InternalDate.Equal(r.msg.InternalDate):
		return m.InternalDate.After(r.msg.InternalDate)
	case m.UID != r.msg.UID:
		return m.UID > r.msg.UID
	}
	return m.Blob > r.msg.Blob
}

// allNotes reads the notes of every Notes folder, by note id.
func (h *Handler) allNotes(mh ext.Mail) map[string]*noteRec {
	out := map[string]*noteRec{}
	for _, fi := range mh.Folders() {
		if !applenote.InNotes(fi.Name) {
			continue
		}
		msgs, err := mh.Messages(fi.ID)
		if err != nil {
			continue // a damaged folder is stopped and logged by the store
		}
		for _, m := range msgs {
			if m.Flags&ext.FlagDeleted != 0 {
				continue
			}
			nh, ok := h.noteHeadOf(mh, m)
			if !ok || !nh.note {
				continue
			}
			key := "uid:" + nh.uid
			if nh.uid == "" {
				key = "blob:" + m.Blob
			}
			id := applenote.NoteID(key)
			r := out[id]
			switch {
			case r == nil:
				r = &noteRec{id: id, head: nh, folder: fi.ID, msg: m}
				out[id] = r
			case newerNote(nh, m, r):
				r.head, r.folder, r.msg = nh, fi.ID, m
			}
			r.copies = append(r.copies, noteCopy{folder: fi.ID, msg: m})
		}
	}
	return out
}

// notesFolderOf is the IMAP folder a notes collection key names: the folder itself, or for the stand-in the folder
// "Notes" when there is one now ("" when not).
func notesFolderOf(mh ext.Mail, key string) string {
	if key != notesKey {
		return key
	}
	if fi, ok := mh.FolderByName(applenote.Folder); ok {
		return fi.ID
	}
	return ""
}

// noteBody is a note's HTML as stored (a text part made HTML), whether it has other parts, and whether it was read
// whole.
func noteBody(mm *mailMsg) (html string, parts, whole bool) {
	mm.walk()
	parts = len(mm.atts) > 0
	if mm.htmlIdx >= 0 {
		s, cut := mm.text(mm.htmlIdx, applenote.MaxHTML+1)
		return strings.TrimRight(s, "\r\n"), parts, !cut && len(s) <= applenote.MaxHTML
	}
	if mm.textIdx >= 0 {
		s, cut := mm.text(mm.textIdx, applenote.MaxHTML+1)
		return applenote.FromText(strings.TrimRight(s, "\r\n")), parts, !cut
	}
	return "", parts, mm.msg != nil
}

// noteBodyType is the body type a device gets for notes: HTML when it asks for HTML before plain text, else plain.
func noteBodyType(opts syncOptions) bodyPref {
	for _, bp := range opts.Body {
		if bp.Type == bodyPlain || bp.Type == bodyHTML {
			return bp
		}
	}
	return bodyPref{Type: bodyPlain}
}

// noteShown is the body as a device of these options is shown it: the HTML document, or its text.
func noteShown(html string, typ int) string {
	if typ == bodyHTML {
		return applenote.Document(html)
	}
	return applenote.Text(html)
}

// noteNodes are the ApplicationData of a note.
func noteNodes(r *noteRec, html string, opts syncOptions) *Node {
	d := E("AirSync:ApplicationData")
	p := noteBodyType(opts)
	data := noteShown(html, p.Type)
	full := len(data)
	b := E("AirSyncBase:Body", T("AirSyncBase:Type", itoa(p.Type)), T("AirSyncBase:EstimatedDataSize", itoa(full)))
	if p.Truncation > 0 && int64(full) > p.Truncation {
		b.Children = append(b.Children, T("AirSyncBase:Truncated", "1"))
		if p.AllOrNone {
			data = ""
		} else {
			data = truncateUTF8(data, int(p.Truncation))
		}
	}
	if data != "" {
		b.Children = append(b.Children, T("AirSyncBase:Data", data))
	}
	d.Children = append(d.Children, b, T("Notes:Subject", clean(r.head.title)), T("Notes:MessageClass", noteClass),
		T("Notes:LastModifiedDate", easTime(r.head.updated)))
	if len(r.head.categories) > 0 {
		cats := E("Notes:Categories")
		for _, c := range r.head.categories {
			cats.Children = append(cats.Children, T("Notes:Category", c))
		}
		d.Children = append(d.Children, cats)
	}
	return d
}

// deviceNote is what a device sent of a note.
type deviceNote struct {
	subject, body string
	bodyType      int
	categories    []string
	sent          map[string]bool
}

func readDeviceNote(app *Node) deviceNote {
	n := deviceNote{sent: map[string]bool{}, bodyType: bodyPlain}
	for _, c := range app.childrenOrNil() {
		n.sent[c.Name] = true
		switch c.Name {
		case "Notes:Subject":
			n.subject = strings.TrimSpace(c.Text)
		case "AirSyncBase:Body":
			n.body = strings.ReplaceAll(c.ChildText("AirSyncBase:Data"), "\r\n", "\n")
			if c.ChildText("AirSyncBase:Type") == "2" {
				n.bodyType = bodyHTML
			}
		case "Notes:Categories":
			for _, cat := range c.Children {
				if s := strings.TrimSpace(cat.Text); s != "" && !slices.Contains(n.categories, s) {
					n.categories = append(n.categories, s)
				}
			}
		}
	}
	return n
}

// html is the note HTML of what the device sent: its HTML as it is, or its plain text a div per line.
func (n deviceNote) html() string {
	if n.bodyType == bodyHTML {
		return n.body
	}
	return applenote.FromText(strings.TrimRight(n.body, "\n"))
}

// oneLine makes a subject a title: one line, at most applenote.MaxTitle bytes.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)), " ")
	return truncateUTF8(s, applenote.MaxTitle)
}

// errNoteKept is a note an edit would damage: it has attachments, no identifier, or a body too large to read whole.
var errNoteKept = errors.New("eas: this note is not edited over ActiveSync")

// writeNote builds a note message and appends it to folder.
func (h *Handler) writeNote(acc Account, mh ext.Mail, folder string, n applenote.Note, flags ext.Flag, kws []string) (ext.Message, error) {
	n.From = acc.Address
	if _, d, ok := strings.Cut(acc.Address, "@"); ok {
		n.Domain = d
	}
	msg, err := applenote.Build(n)
	if err != nil {
		return ext.Message{}, err
	}
	return mh.Append(folder, bytes.NewReader(msg), n.Updated, flags, kws)
}

// addNote makes a note a device added in the collection key; the folder "Notes" is made for the stand-in.
func (h *Handler) addNote(acc Account, mh ext.Mail, key string, dev deviceNote) (string, ext.Message, error) {
	folder := notesFolderOf(mh, key)
	if folder == "" {
		fi, err := mh.CreateFolder(applenote.Folder)
		if errors.Is(err, ext.ErrFolderExists) {
			fi, _ = mh.FolderByName(applenote.Folder)
		} else if err != nil {
			return "", ext.Message{}, err
		}
		folder = fi.ID
	}
	html := dev.html()
	title := oneLine(dev.subject)
	if title == "" {
		title = applenote.TitleOf(applenote.Text(html))
	}
	cats, ok := applenote.CleanCategories(dev.categories)
	if !ok {
		return "", ext.Message{}, applenote.ErrCategories
	}
	now := h.now().Truncate(time.Second)
	uid := strings.ToUpper(newUUID())
	m, err := h.writeNote(acc, mh, folder, applenote.Note{UID: uid, Title: title, HTML: html, Categories: cats, Created: now, Updated: now}, ext.FlagSeen, nil)
	return applenote.NoteID("uid:" + uid), m, err
}

// changeNote merges a device's change into the note r: unchanged is no write (zero message, nil error).
func (h *Handler) changeNote(acc Account, mh ext.Mail, r *noteRec, dev deviceNote, opts syncOptions, supported map[string]bool) (ext.Message, error) {
	mm, err := openMail(mh, r.msg)
	if err != nil {
		return ext.Message{}, err
	}
	html, parts, whole := noteBody(mm)
	mm.close()
	keep := func(name string) bool { return !dev.sent[name] && supported != nil && !supported[name] }
	title, newHTML, cats := r.head.title, html, r.head.categories
	changed := false
	if dev.sent["AirSyncBase:Body"] {
		shown := strings.ReplaceAll(noteShown(html, dev.bodyType), "\r\n", "\n")
		cut := shown
		if p := noteBodyType(opts); p.Type == dev.bodyType && p.Truncation > 0 && int64(len(shown)) > p.Truncation {
			cut = truncateUTF8(shown, int(p.Truncation)) // the device was given this much
		}
		if dev.body != shown && dev.body != cut {
			newHTML, changed = dev.html(), true
		}
	}
	if !keep("Notes:Subject") && oneLine(dev.subject) != oneLine(r.head.title) {
		title, changed = oneLine(dev.subject), true
	} else if newHTML != html && title == applenote.TitleOf(applenote.Text(html)) {
		title = applenote.TitleOf(applenote.Text(newHTML)) // the title followed the first line: it still does
	}
	if !keep("Notes:Categories") {
		c, ok := applenote.CleanCategories(dev.categories)
		if !ok {
			return ext.Message{}, applenote.ErrCategories
		}
		if !slices.Equal(c, cats) {
			cats, changed = c, true
		}
	}
	if !changed {
		return ext.Message{}, nil
	}
	if parts || !whole || r.head.uid == "" || !applenote.ValidUID(r.head.uid) {
		return ext.Message{}, errNoteKept
	}
	now := h.now().Truncate(time.Second)
	if !now.After(r.head.updated) {
		now = r.head.updated.Add(time.Second) // the new version must be the newer one
	}
	m, err := h.writeNote(acc, mh, r.folder, applenote.Note{UID: r.head.uid, Title: title, HTML: newHTML, Categories: cats, Created: r.head.created, Updated: now},
		r.msg.Flags&^ext.FlagDeleted, r.msg.Keywords)
	if err != nil {
		return ext.Message{}, err
	}
	return m, expungeNote(mh, r.copies, m.Blob)
}

// expungeNote removes the messages of a note, all but keep ("" for all).
func expungeNote(mh ext.Mail, copies []noteCopy, keep string) error {
	byFolder := map[string][]uint32{}
	var folders []string
	for _, c := range copies {
		if c.msg.Blob == keep {
			continue
		}
		if _, ok := byFolder[c.folder]; !ok {
			folders = append(folders, c.folder)
		}
		byFolder[c.folder] = append(byFolder[c.folder], c.msg.UID)
	}
	slices.Sort(folders)
	for _, f := range folders {
		if _, err := mh.Expunge(f, byFolder[f]); err != nil && !errors.Is(err, ext.ErrNoFolder) {
			return err
		}
	}
	return nil
}

// noteStatus is the Sync status of a refused note write.
func noteStatus(err error) string {
	switch {
	case errors.Is(err, errNoteKept) || errors.Is(err, applenote.ErrTitle) || errors.Is(err, applenote.ErrHTML) ||
		errors.Is(err, applenote.ErrCategories) || errors.Is(err, applenote.ErrUID):
		return syncConvert
	case errors.Is(err, ext.ErrNoFolder):
		return syncHierarchy
	}
	return syncServerError
}
