// Package pim is mk-mail's internal API for a mailbox's calendars, contacts and notes (M7.7, work item #462;
// docs/MAILSERVER.md sections 1 and 7): the control plane's calendar and contact screens, its /v1 API and its MCP
// tools read them here, and answer invitations here, with the service token it is called with in the other
// direction. Every call is POST with one JSON object naming the mailbox by its store ids:
//
//	/internal/v1/calendars/list         the mailbox's calendars
//	/internal/v1/calendars/events       the instances of one calendar's events in a time range
//	/internal/v1/calendars/event        one event
//	/internal/v1/calendars/invitations  the invitations that wait for the mailbox's answer
//	/internal/v1/calendars/answer       answer one: accepted, tentative or declined (the organizer gets the reply)
//	/internal/v1/calendars/copy-rules/run, .../remove  run a copy rule, or remove its copies (#1144 S2; copyrules.go)
//	/internal/v1/contacts/books         the mailbox's address books
//	/internal/v1/contacts/list          one address book's contacts, searched and paged
//	/internal/v1/contacts/get           one contact
//	/internal/v1/contacts/photo         the photo embedded in one contact (#2759)
//	/internal/v1/calendars/import       a calendar file (.ics) into a calendar (M8.6, work item #471; import.go)
//	/internal/v1/contacts/import        a contacts file (.vcf) into an address book
//	/internal/v1/notes/list            the mailbox's notes, searched and paged (work item #741)
//	/internal/v1/notes/get              one note, as text
//	/internal/v1/todos/...              the mailbox's todos (work item #1080; todos.go)
//	/internal/v1/todo-comments/...      the comments on them
//
// The control plane decides who may ask (calendars:read, calendars:write, contacts:read, notes:read and, for the
// imports, mailbox_imports:write, owners only); mk-mail trusts the token and checks every id. The port is for the container network only and is never published.
package pim

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// MaxBody is the most a request may send.
const MaxBody = 4 << 10

// Calendars is what the calendar calls read and change: caldav.Server.
type Calendars interface {
	Calendars(acc caldav.Account) ([]caldav.CalendarInfo, error)
	Events(acc caldav.Account, calID string, from, to int64, max int) (caldav.EventList, error)
	Event(acc caldav.Account, calID, eventID string) (caldav.Event, error)
	Invitations(acc caldav.Account, now int64) (caldav.InvitationList, error)
	Answer(acc caldav.Account, calID, eventID, answer, etag string) (caldav.Answered, error)
	Now() int64
}

// Contacts is what the contact calls read: carddav.Contacts.
type Contacts interface {
	AddressBooks(mb store.Mailbox) ([]carddav.BookInfo, error)
	List(mb store.Mailbox, bookID, query string, offset, max int) (carddav.ContactList, error)
	Contact(mb store.Mailbox, bookID, contactID string) (carddav.Contact, error)
	Photo(mb store.Mailbox, bookID, contactID string) (carddav.ContactPhoto, error)
}

// Notes is what the note calls read: jmapd.Notes, the notes of the mail store's Notes folders.
type Notes interface {
	List(mb store.Mailbox, query string, offset, max int) (jmapd.NoteList, error)
	Note(mb store.Mailbox, id string) (jmapd.NoteDetail, error)
}

// The kinds of call, for the guard's answer when what they read is not there.
type kind int

const (
	kindCalendars kind = iota
	kindContacts
	kindNotes
)

// Request is one call. Tenant and Mailbox are the store ids; the rest is what the call needs.
type Request struct {
	Tenant      string `json:"tenant"`
	Mailbox     string `json:"mailbox"`
	Address     string `json:"address,omitempty"`
	Calendar    string `json:"calendar,omitempty"`
	Event       string `json:"event,omitempty"`
	From        *int64 `json:"from,omitempty"`
	To          *int64 `json:"to,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	Answer      string `json:"answer,omitempty"`
	ETag        string `json:"etag,omitempty"`
	AddressBook string `json:"address_book,omitempty"`
	Contact     string `json:"contact,omitempty"`
	Query       string `json:"query,omitempty"`
	Offset      int    `json:"offset,omitempty"`
	Note        string `json:"note,omitempty"`
	// Rule is the rule of a copy rules call (copyrules.go).
	Rule *RuleArg `json:"rule,omitempty"`
}

func (r Request) mailbox() store.Mailbox { return store.Mailbox{Tenant: r.Tenant, ID: r.Mailbox} }

func (r Request) account() caldav.Account {
	return caldav.Account{Address: r.Address, Mailbox: r.mailbox()}
}

// Handler serves the API with the token. A nil Calendars (CalDAV is off, or its storage cannot be used) answers the
// calendar calls 503 calendars_unavailable, a nil Contacts the contact calls 503 contacts_unavailable, a nil Notes
// (the mail store cannot be used) the note calls 503 notes_unavailable.
func Handler(cal Calendars, con Contacts, notes Notes, token string, log *slog.Logger) http.Handler {
	h := &handler{cal: cal, con: con, notes: notes, token: []byte(token), log: log}
	mux := http.NewServeMux()
	for path, f := range map[string]func(http.ResponseWriter, Request){
		"/internal/v1/calendars/list":        h.calendars,
		"/internal/v1/calendars/events":      h.events,
		"/internal/v1/calendars/event":       h.event,
		"/internal/v1/calendars/invitations": h.invitations,
		"/internal/v1/calendars/answer":      h.answer,
		// the copy rules between two calendars (#1144 S2; copyrules.go)
		"/internal/v1/calendars/copy-rules/run":    h.copyRuleRun,
		"/internal/v1/calendars/copy-rules/remove": h.copyRuleRemove,
	} {
		mux.HandleFunc(path, h.guard(f, kindCalendars))
	}
	for path, f := range map[string]func(http.ResponseWriter, Request){
		"/internal/v1/contacts/books": h.books,
		"/internal/v1/contacts/list":  h.contacts,
		"/internal/v1/contacts/get":   h.contact,
		"/internal/v1/contacts/photo": h.photo,
	} {
		mux.HandleFunc(path, h.guard(f, kindContacts))
	}
	for path, f := range map[string]func(http.ResponseWriter, Request){
		"/internal/v1/notes/list": h.noteList,
		"/internal/v1/notes/get":  h.note,
	} {
		mux.HandleFunc(path, h.guard(f, kindNotes))
	}
	// the import of a calendar or contacts file (M8.6, import.go), with a body limit of its own
	mux.HandleFunc("/internal/v1/calendars/import", h.importGuard(h.importCalendar, kindCalendars))
	mux.HandleFunc("/internal/v1/contacts/import", h.importGuard(h.importContacts, kindContacts))
	h.mountTodos(mux)
	return mux
}

type handler struct {
	cal   Calendars
	con   Contacts
	notes Notes
	todos Todos // nil while the calendars are not served
	token []byte
	log   *slog.Logger
}

func (h *handler) guard(next func(http.ResponseWriter, Request), k kind) http.HandlerFunc {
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
		req, err := Decode(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			answer(w, http.StatusBadRequest, problem{"invalid_request"})
			return
		}
		switch {
		case k == kindCalendars && h.cal == nil:
			answer(w, http.StatusServiceUnavailable, problem{"calendars_unavailable"})
		case k == kindContacts && h.con == nil:
			answer(w, http.StatusServiceUnavailable, problem{"contacts_unavailable"})
		case k == kindNotes && h.notes == nil:
			answer(w, http.StatusServiceUnavailable, problem{"notes_unavailable"})
		default:
			next(w, req)
		}
	}
}

// Decode reads one request strictly: one JSON object of known fields, valid store ids, and an address (when given)
// that is one e-mail address in lower case.
func Decode(r io.Reader) (Request, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxBody+1))
	if err != nil {
		return Request{}, err
	}
	if len(body) > MaxBody {
		return Request{}, errors.New("pim: the request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req Request
	if err := dec.Decode(&req); err != nil {
		return Request{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Request{}, errors.New("pim: more than one value")
	}
	if !req.mailbox().Valid() {
		return Request{}, errors.New("pim: not valid store ids")
	}
	for _, s := range []string{req.Address, req.Calendar, req.Event, req.Answer, req.ETag, req.AddressBook, req.Contact, req.Query, req.Note} {
		if !utf8.ValidString(s) {
			return Request{}, errors.New("pim: a value is not UTF-8")
		}
	}
	if req.Address != "" && !validAddress(req.Address) {
		return Request{}, errors.New("pim: not an address")
	}
	return req, nil
}

func validAddress(a string) bool {
	local, domain, ok := strings.Cut(a, "@")
	return ok && local != "" && domain != "" && len(a) <= 254 && a == strings.ToLower(a) &&
		!strings.ContainsAny(a, " \t\r\n<>,;:\"\\()[]") && !strings.Contains(domain, "@")
}

func (h *handler) calendars(w http.ResponseWriter, req Request) {
	list, err := h.cal.Calendars(req.account())
	if err != nil {
		h.failed(w, req, "listing the calendars", err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"calendars": list})
}

func (h *handler) events(w http.ResponseWriter, req Request) {
	if req.Calendar == "" || req.From == nil || req.To == nil || *req.To <= *req.From || *req.To-*req.From > caldav.MaxRangeSeconds || req.Limit < 0 || req.Limit > caldav.MaxEventInstances {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	limit := req.Limit
	if limit == 0 {
		limit = 500
	}
	list, err := h.cal.Events(req.account(), req.Calendar, *req.From, *req.To, limit)
	if err != nil {
		h.failed(w, req, "listing the events", err)
		return
	}
	answer(w, http.StatusOK, list)
}

func (h *handler) event(w http.ResponseWriter, req Request) {
	if req.Calendar == "" || req.Event == "" || req.Address == "" {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	ev, err := h.cal.Event(req.account(), req.Calendar, req.Event)
	if err != nil {
		h.failed(w, req, "reading an event", err)
		return
	}
	answer(w, http.StatusOK, ev)
}

func (h *handler) invitations(w http.ResponseWriter, req Request) {
	if req.Address == "" {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	list, err := h.cal.Invitations(req.account(), h.cal.Now())
	if err != nil {
		h.failed(w, req, "listing the invitations", err)
		return
	}
	answer(w, http.StatusOK, list)
}

func (h *handler) answer(w http.ResponseWriter, req Request) {
	if req.Calendar == "" || req.Event == "" || req.Address == "" || req.Answer == "" || len(req.ETag) > 64 {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	out, err := h.cal.Answer(req.account(), req.Calendar, req.Event, req.Answer, req.ETag)
	if err != nil {
		h.failed(w, req, "answering an invitation", err)
		return
	}
	answer(w, http.StatusOK, out)
}

func (h *handler) books(w http.ResponseWriter, req Request) {
	list, err := h.con.AddressBooks(req.mailbox())
	if err != nil {
		h.failed(w, req, "listing the address books", err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"address_books": list})
}

func (h *handler) contacts(w http.ResponseWriter, req Request) {
	if req.AddressBook == "" || req.Offset < 0 || req.Limit < 0 || req.Limit > carddav.MaxContactsPage || len(req.Query) > carddav.MaxQueryBytes {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	limit := req.Limit
	if limit == 0 {
		limit = 50
	}
	list, err := h.con.List(req.mailbox(), req.AddressBook, req.Query, req.Offset, limit)
	if err != nil {
		h.failed(w, req, "listing the contacts", err)
		return
	}
	answer(w, http.StatusOK, list)
}

func (h *handler) contact(w http.ResponseWriter, req Request) {
	if req.AddressBook == "" || req.Contact == "" {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	c, err := h.con.Contact(req.mailbox(), req.AddressBook, req.Contact)
	if err != nil {
		h.failed(w, req, "reading a contact", err)
		return
	}
	answer(w, http.StatusOK, c)
}

func (h *handler) photo(w http.ResponseWriter, req Request) {
	if req.AddressBook == "" || req.Contact == "" {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	p, err := h.con.Photo(req.mailbox(), req.AddressBook, req.Contact)
	if err != nil {
		h.failed(w, req, "reading a photo", err)
		return
	}
	answer(w, http.StatusOK, p)
}

func (h *handler) noteList(w http.ResponseWriter, req Request) {
	if req.Offset < 0 || req.Limit < 0 || req.Limit > jmapd.MaxNotesPage || len(req.Query) > jmapd.MaxNoteQuery {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	limit := req.Limit
	if limit == 0 {
		limit = 50
	}
	list, err := h.notes.List(req.mailbox(), req.Query, req.Offset, limit)
	if err != nil {
		h.failed(w, req, "listing the notes", err)
		return
	}
	answer(w, http.StatusOK, list)
}

func (h *handler) note(w http.ResponseWriter, req Request) {
	if req.Note == "" || len(req.Note) > 64 {
		answer(w, http.StatusBadRequest, problem{"invalid_request"})
		return
	}
	n, err := h.notes.Note(req.mailbox(), req.Note)
	if err != nil {
		h.failed(w, req, "reading a note", err)
		return
	}
	answer(w, http.StatusOK, n)
}

// failed answers an error of the calendars, contacts or notes: what the control plane can tell the person by its
// code, the rest as a store error that is logged (without any content of the mailbox).
func (h *handler) failed(w http.ResponseWriter, req Request, what string, err error) {
	switch {
	case errors.Is(err, caldav.ErrNotFound), errors.Is(err, carddav.ErrNotFound), errors.Is(err, jmapd.ErrNoteNotFound):
		answer(w, http.StatusNotFound, problem{"not_found"})
	case errors.Is(err, caldav.ErrChanged):
		answer(w, http.StatusConflict, problem{"changed"})
	case errors.Is(err, caldav.ErrNotInvited):
		answer(w, http.StatusConflict, problem{"not_invited"})
	case errors.Is(err, caldav.ErrRefused):
		answer(w, http.StatusConflict, problem{"refused"})
	case errors.Is(err, caldav.ErrBadAnswer):
		answer(w, http.StatusBadRequest, problem{"invalid_answer"})
	case errors.Is(err, caldav.ErrBusy):
		w.Header().Set("Retry-After", "5")
		answer(w, http.StatusTooManyRequests, problem{"busy"})
	default:
		h.log.Error("pim: "+what+" failed", "tenant", req.Tenant, "mailbox", req.Mailbox, "error", err.Error())
		answer(w, http.StatusInternalServerError, problem{"store_error"})
	}
}

type problem struct {
	Error string `json:"error"`
}

func answer(w http.ResponseWriter, status int, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}
