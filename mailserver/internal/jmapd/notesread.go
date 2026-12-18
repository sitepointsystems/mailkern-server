// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"errors"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The control plane's view of a mailbox's notes (work item #741): what the notes screens, the /v1 API and the MCP
// tools show of a mailbox (its notes, one note), read only. They are the same notes, read the same way, as Note/get
// (notes.go): the messages of the Notes folders in Apple's format. mk-mail serves these on its internal port
// (package pim) whether or not the JMAP listener is on; the control plane checks notes:read before it asks.

// Limits of the control plane's reads.
const (
	// MaxNotesPage is the most notes one List call returns.
	MaxNotesPage = 200
	// MaxNoteQuery is the longest search text, in bytes.
	MaxNoteQuery = 200
	// MaxNoteText is the most bytes of a note's text one Note call gives; beyond it the answer says Truncated.
	MaxNoteText = 64 << 10
	// maxNoteAttachments is the most attachments a note's detail lists.
	maxNoteAttachments = 50
	// maxNoteHeadsRead is the most note heads the reader keeps in memory.
	maxNoteHeadsRead = 10_000
)

// ErrNoteNotFound is a note the mailbox does not have.
var ErrNoteNotFound = errors.New("jmapd: no such note")

// Notes reads the mailboxes' notes for the control plane.
type Notes struct {
	srv *Server
}

// NewNotes reads the notes of st. It keeps its own cache of note heads, apart from the JMAP server's.
func NewNotes(st *store.Store, log *slog.Logger) (*Notes, error) {
	if st == nil || log == nil {
		return nil, errors.New("jmapd: the store and a log are required")
	}
	return &Notes{srv: &Server{store: st, log: log, noteHeads: newNoteHeadCache(maxNoteHeadsRead)}}, nil
}

// NoteSummary is one note in a list.
type NoteSummary struct {
	Note     string `json:"note"`
	UID      string `json:"uid"`
	Folder   string `json:"folder"`
	Title    string `json:"title"`
	Created  int64  `json:"created"`
	Modified int64  `json:"modified"`
	Size     int64  `json:"size"`
}

// NoteList is the answer of List.
type NoteList struct {
	Notes []NoteSummary `json:"notes"`
	// Total is how many notes match; Next the offset of the next page, -1 when there is none.
	Total int `json:"total"`
	Next  int `json:"next"`
}

// NoteAttachment is one attachment of a note: named and sized only, never its content.
type NoteAttachment struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

// NoteDetail is one note, as the note's page shows it: its text, never its HTML.
type NoteDetail struct {
	NoteSummary
	Text        string           `json:"text"`
	Truncated   bool             `json:"truncated"`
	Attachments []NoteAttachment `json:"attachments"`
}

// validNoteID: an id applenote.NoteID makes, "n" and 24 lower-case hexadecimal digits.
func validNoteID(id string) bool {
	if len(id) != 25 || id[0] != 'n' {
		return false
	}
	for i := 1; i < len(id); i++ {
		if c := id[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (n *Notes) open(mb store.Mailbox) (*store.Handle, *notesView, error) {
	if !mb.Valid() {
		return nil, nil, errors.New("jmapd: the account's ids are not valid")
	}
	h, err := n.srv.store.Open(mb)
	if err != nil {
		return nil, nil, err
	}
	return h, n.srv.loadNotes(h), nil
}

func summaryOfNote(v *notesView, e *noteEntry) NoteSummary {
	return NoteSummary{
		Note: e.id, UID: cleanCut(e.head.uid, applenote.MaxUID*8), Folder: cleanCut(v.folders[e.folder], 1000),
		Title: cleanCut(strings.TrimSpace(e.head.title), applenote.MaxTitle), Created: e.head.created.Unix(),
		Modified: e.head.updated.Unix(), Size: e.msg.Size,
	}
}

// List lists the mailbox's notes, the last changed first, those whose title or folder contains query (without
// regard to case; empty matches all), from offset, at most max.
func (n *Notes) List(mb store.Mailbox, query string, offset, max int) (NoteList, error) {
	if offset < 0 || max < 1 || max > MaxNotesPage || len(query) > MaxNoteQuery || !utf8.ValidString(query) {
		return NoteList{}, errors.New("jmapd: the query, offset or count is not valid")
	}
	_, v, err := n.open(mb)
	if err != nil {
		return NoteList{}, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	all := []NoteSummary{}
	for _, id := range v.ids {
		s := summaryOfNote(v, v.byID[id])
		if q != "" && !strings.Contains(strings.ToLower(s.Title), q) && !strings.Contains(strings.ToLower(s.Folder), q) {
			continue
		}
		all = append(all, s)
	}
	slices.SortStableFunc(all, func(a, b NoteSummary) int {
		switch {
		case a.Modified != b.Modified:
			if a.Modified > b.Modified {
				return -1
			}
			return 1
		default:
			return strings.Compare(a.Note, b.Note)
		}
	})
	out := NoteList{Notes: []NoteSummary{}, Total: len(all), Next: -1}
	if offset < len(all) {
		end := min(len(all), offset+max)
		out.Notes = all[offset:end]
		if end < len(all) {
			out.Next = end
		}
	}
	return out, nil
}

// Note reads one note of the mailbox by its id (the JMAP Note id).
func (n *Notes) Note(mb store.Mailbox, id string) (NoteDetail, error) {
	if !validNoteID(id) {
		return NoteDetail{}, ErrNoteNotFound
	}
	h, v, err := n.open(mb)
	if err != nil {
		return NoteDetail{}, err
	}
	e := v.byID[id]
	if e == nil {
		return NoteDetail{}, ErrNoteNotFound
	}
	r := &noteReader{h: h, budget: applenote.MaxHTML}
	nb, err := r.body(e, applenote.MaxHTML)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return NoteDetail{}, ErrNoteNotFound // expunged between the list and the read
	case err != nil:
		return NoteDetail{}, err
	}
	text := cleanText(applenote.Text(nb.html))
	out := NoteDetail{NoteSummary: summaryOfNote(v, e), Text: cleanCut(text, MaxNoteText), Truncated: nb.truncated || len(text) > MaxNoteText, Attachments: []NoteAttachment{}}
	for _, a := range nb.attachments {
		if len(out.Attachments) >= maxNoteAttachments {
			break
		}
		att := NoteAttachment{}
		if s, ok := a["name"].(string); ok {
			att.Name = cleanCut(s, 255)
		}
		if s, ok := a["type"].(string); ok {
			att.Type = cleanCut(s, 100)
		}
		switch sz := a["size"].(type) {
		case int64:
			att.Size = sz
		case int:
			att.Size = int64(sz)
		}
		out.Attachments = append(out.Attachments, att)
	}
	return out, nil
}

// cleanText drops control characters other than the line break and the tab.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
}

// cleanCut is s cleaned and cut to at most max bytes at a UTF-8 boundary.
func cleanCut(s string, max int) string {
	s = cleanText(s)
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
