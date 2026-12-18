// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pim

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/pimimport"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The import of a calendar or a contacts file (M8.6, work item #471), two calls of their own:
//
//	/internal/v1/calendars/import   an iCalendar file into one of the mailbox's calendars, or a new one
//	/internal/v1/contacts/import    a vCard file into one of its address books, or a new one
//
// The control plane checks mailbox_imports:write and sends the file base64 encoded in "data", at most
// pimimport.MaxFileBytes. pimimport cuts it into objects and caldav or carddav stores them at once with a PUT's
// checks; nothing is sent to anyone. The answer counts what became of the objects and names the first
// maxProblems that were not imported, by their place in the file, never by their content.

// MaxImportBody is the most an import request may send: a file of pimimport.MaxFileBytes base64 encoded, and the
// rest of the request.
const MaxImportBody = (pimimport.MaxFileBytes+2)/3*4 + 4<<10

// maxProblems is the most objects an answer names among those not imported.
const maxProblems = 100

// maxNameBytes is the longest name given for a new calendar or address book.
const maxNameBytes = 200

// The time an import call may take to be read, and in all until its answer is written. The control plane waits
// 55 s for it.
const (
	importReadTime  = 30 * time.Second
	importWriteTime = 55 * time.Second
)

// CalendarImporter is what the calendar import needs: caldav.Server.
type CalendarImporter interface {
	Import(acc caldav.Account, calID string, objects [][]byte, replace bool) (string, []caldav.ImportResult, error)
	ImportCalendar(acc caldav.Account, name string) (caldav.CalendarEntry, error)
}

// ContactImporter is what the contacts import needs: carddav.Contacts.
type ContactImporter interface {
	Import(mb store.Mailbox, bookID string, cards [][]byte, replace bool) (string, []carddav.ImportResult, error)
	ImportBook(mb store.Mailbox, name string) (carddav.BookEntry, error)
}

// ImportRequest is one import call. Into names the calendar or address book by its store id ("" for the
// mailbox's default one); New makes a new one, named Name (or the file's own calendar name, or "Imported").
type ImportRequest struct {
	Tenant  string `json:"tenant"`
	Mailbox string `json:"mailbox"`
	Address string `json:"address,omitempty"`
	Into    string `json:"into,omitempty"`
	New     bool   `json:"new,omitempty"`
	Name    string `json:"name,omitempty"`
	Replace bool   `json:"replace,omitempty"`
	Data    []byte `json:"data"`
}

// DecodeImport reads one import request strictly, as Decode does, with its own size limit.
func DecodeImport(r io.Reader) (ImportRequest, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxImportBody+1))
	if err != nil {
		return ImportRequest{}, err
	}
	if len(body) > MaxImportBody {
		return ImportRequest{}, errors.New("pim: the request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req ImportRequest
	if err := dec.Decode(&req); err != nil {
		return ImportRequest{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ImportRequest{}, errors.New("pim: more than one value")
	}
	mb := store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}
	switch {
	case !mb.Valid():
		return ImportRequest{}, errors.New("pim: not valid store ids")
	case req.Address != "" && !validAddress(req.Address):
		return ImportRequest{}, errors.New("pim: not an address")
	case req.Into != "" && !store.ValidStoreID(req.Into), req.Into != "" && req.New:
		return ImportRequest{}, errors.New("pim: not a calendar or address book to import into")
	case !utf8.ValidString(req.Name) || len(req.Name) > maxNameBytes || req.Name != "" && !req.New || hasControl(req.Name):
		return ImportRequest{}, errors.New("pim: not a name")
	case len(req.Data) == 0 || len(req.Data) > pimimport.MaxFileBytes:
		return ImportRequest{}, errors.New("pim: no file, or one too large")
	}
	return req, nil
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0
}

// ImportProblem is one object not imported: its place in the file and why.
type ImportProblem struct {
	Position int    `json:"position"`
	Line     int    `json:"line"`
	Type     string `json:"type"`
	Reason   string `json:"reason"`
}

// ImportTarget is the calendar or address book an import went into.
type ImportTarget struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	Created     bool   `json:"created"`
}

// ImportAnswer is the answer of an import.
type ImportAnswer struct {
	Into ImportTarget `json:"into"`
	// Objects counts the objects of the file: events, to-dos and journal entries (one per UID), or cards.
	Objects int `json:"objects"`
	// Counts are the objects by what became of them: created, replaced, unchanged, existing, and each reason one
	// was not imported (caldav's and carddav's, and pimimport's).
	Counts map[string]int `json:"counts"`
	// Problems names the first maxProblems objects not imported (existing and unchanged ones are not problems).
	Problems  []ImportProblem `json:"problems"`
	Timezones int             `json:"timezones,omitempty"`
}

// fileProblem is the answer to a file refused as a whole.
type fileProblem struct {
	Error  string `json:"error"`
	Line   int    `json:"line,omitempty"`
	Reason string `json:"reason"`
}

func (h *handler) importGuard(next func(http.ResponseWriter, ImportRequest), k kind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(h.token) == 0 || subtle.ConstantTimeCompare([]byte(given), h.token) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			answer(w, http.StatusUnauthorized, problem{"unauthenticated"})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			answer(w, http.StatusMethodNotAllowed, problem{"method_not_allowed"})
			return
		}
		// A file at the limit takes longer than the internal port's 10 s to read and store; these calls only get
		// more, and only once the token is checked.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(importReadTime))
		_ = rc.SetWriteDeadline(time.Now().Add(importWriteTime))
		req, err := DecodeImport(http.MaxBytesReader(w, r.Body, MaxImportBody))
		if err != nil {
			answer(w, http.StatusBadRequest, problem{"invalid_request"})
			return
		}
		var calImp CalendarImporter
		var conImp ContactImporter
		if h.cal != nil {
			calImp, _ = h.cal.(CalendarImporter)
		}
		if h.con != nil {
			conImp, _ = h.con.(ContactImporter)
		}
		switch {
		case k == kindCalendars && calImp == nil:
			answer(w, http.StatusServiceUnavailable, problem{"calendars_unavailable"})
		case k == kindContacts && conImp == nil:
			answer(w, http.StatusServiceUnavailable, problem{"contacts_unavailable"})
		default:
			next(w, req)
		}
	}
}

func refusedFile(w http.ResponseWriter, err error) {
	var e *pimimport.Error
	if errors.As(err, &e) {
		answer(w, http.StatusUnprocessableEntity, fileProblem{Error: "invalid_file", Line: e.Line, Reason: e.Reason})
		return
	}
	answer(w, http.StatusUnprocessableEntity, fileProblem{Error: "invalid_file", Reason: "the file cannot be read"})
}

func (h *handler) importCalendar(w http.ResponseWriter, req ImportRequest) {
	if req.Address == "" {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	imp := h.cal.(CalendarImporter)
	acc := caldav.Account{Address: req.Address, Mailbox: store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}}
	file, err := pimimport.SplitCalendar(req.Data)
	if err != nil {
		refusedFile(w, err)
		return
	}
	out := ImportAnswer{Objects: len(file.Items), Counts: map[string]int{}, Problems: []ImportProblem{}, Timezones: file.Timezones}
	var objects [][]byte
	var at []int // the item of each object
	for i, it := range file.Items {
		if it.Problem != "" {
			out.add(it, it.Problem)
			continue
		}
		objects = append(objects, it.Data)
		at = append(at, i)
	}
	into := req.Into
	if req.New {
		name := req.Name
		if name == "" {
			name = file.Name
		}
		if len(objects) == 0 {
			// nothing to import: no calendar is made for it
			answer(w, http.StatusOK, out)
			return
		}
		cal, err := imp.ImportCalendar(acc, name)
		if err != nil {
			h.importFailed(w, req, "making a calendar for an import", err)
			return
		}
		into = cal.ID
		out.Into = ImportTarget{ID: cal.ID, DisplayName: cal.DisplayName, Created: true}
	}
	calID, res, err := imp.Import(acc, into, objects, req.Replace)
	if err != nil {
		h.importFailed(w, req, "importing a calendar file", err)
		return
	}
	out.Into.ID = calID
	for j, r := range res {
		it := file.Items[at[j]]
		switch r.Outcome {
		case caldav.ImportCreated, caldav.ImportReplaced, caldav.ImportUnchanged, caldav.ImportExisting:
			out.Counts[r.Outcome]++
		default:
			out.add(it, r.Outcome)
		}
	}
	h.log.Info("pim: calendar file imported", "tenant", req.Tenant, "mailbox", req.Mailbox, "calendar", calID,
		"objects", out.Objects, "created", out.Counts[caldav.ImportCreated], "replaced", out.Counts[caldav.ImportReplaced],
		"not_imported", out.notImported())
	answer(w, http.StatusOK, out)
}

func (h *handler) importContacts(w http.ResponseWriter, req ImportRequest) {
	imp := h.con.(ContactImporter)
	mb := store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}
	items, err := pimimport.SplitContacts(req.Data)
	if err != nil {
		refusedFile(w, err)
		return
	}
	out := ImportAnswer{Objects: len(items), Counts: map[string]int{}, Problems: []ImportProblem{}}
	var cards [][]byte
	var at []int
	for i, it := range items {
		if it.Problem != "" {
			out.add(it, it.Problem)
			continue
		}
		cards = append(cards, it.Data)
		at = append(at, i)
	}
	into := req.Into
	if req.New {
		if len(cards) == 0 {
			answer(w, http.StatusOK, out)
			return
		}
		b, err := imp.ImportBook(mb, req.Name)
		if err != nil {
			h.importFailed(w, req, "making an address book for an import", err)
			return
		}
		into = b.ID
		out.Into = ImportTarget{ID: b.ID, DisplayName: b.DisplayName, Created: true}
	}
	bookID, res, err := imp.Import(mb, into, cards, req.Replace)
	if err != nil {
		h.importFailed(w, req, "importing a contacts file", err)
		return
	}
	out.Into.ID = bookID
	for j, r := range res {
		switch r.Outcome {
		case carddav.ImportCreated, carddav.ImportReplaced, carddav.ImportUnchanged, carddav.ImportExisting:
			out.Counts[r.Outcome]++
		default:
			out.add(items[at[j]], r.Outcome)
		}
	}
	h.log.Info("pim: contacts file imported", "tenant", req.Tenant, "mailbox", req.Mailbox, "address_book", bookID,
		"cards", out.Objects, "created", out.Counts[carddav.ImportCreated], "replaced", out.Counts[carddav.ImportReplaced],
		"not_imported", out.notImported())
	answer(w, http.StatusOK, out)
}

// add counts an object not imported, and names it while there is room.
func (a *ImportAnswer) add(it pimimport.Item, reason string) {
	a.Counts[reason]++
	if len(a.Problems) < maxProblems {
		a.Problems = append(a.Problems, ImportProblem{Position: it.Position, Line: it.Line, Type: strings.ToLower(it.Comp), Reason: reason})
	}
}

func (a *ImportAnswer) notImported() int {
	n := a.Objects
	for _, k := range []string{caldav.ImportCreated, caldav.ImportReplaced, caldav.ImportUnchanged, caldav.ImportExisting} {
		n -= a.Counts[k]
	}
	return n
}

func (h *handler) importFailed(w http.ResponseWriter, req ImportRequest, what string, err error) {
	switch {
	case errors.Is(err, caldav.ErrNotFound), errors.Is(err, carddav.ErrNotFound):
		answer(w, http.StatusNotFound, problem{"not_found"})
	case errors.Is(err, caldav.ErrBusy):
		w.Header().Set("Retry-After", "5")
		answer(w, http.StatusTooManyRequests, problem{"busy"})
	case errors.Is(err, caldav.ErrTooManyCalendars):
		answer(w, http.StatusConflict, problem{"too_many_calendars"})
	case errors.Is(err, carddav.ErrTooManyBooks):
		answer(w, http.StatusConflict, problem{"too_many_address_books"})
	case errors.Is(err, caldav.ErrBadProperty), errors.Is(err, carddav.ErrBadProperty):
		answer(w, http.StatusBadRequest, problem{"invalid_name"})
	default:
		h.log.Error("pim: "+what+" failed", "tenant", req.Tenant, "mailbox", req.Mailbox, "error", err.Error())
		answer(w, http.StatusInternalServerError, problem{"store_error"})
	}
}
