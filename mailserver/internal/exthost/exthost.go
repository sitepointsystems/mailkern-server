// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package exthost is what the core lends an extension over its own packages (the extension API, package ext, #1427):
// the mail store, the calendars, the address books, the out-of-office reply, the change notifications, the settings
// namespace and the extension's key. The daemon's Host (package server) and the Host for an extension's tests over
// the real stores (package ext/hosttest) are both made of it, so the two keep the same rules.
package exthost

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/vacation"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// What extensions took over from the core (ext.Legacy, API 1.2): for an extension and a settings key, the mailbox
// setting the core kept it under before the extension existed; and the extensions whose key is the core's secret
// itself, as the core keyed what it handed out for them. The core knows no extension by name: each claims its own
// at start (UseLegacy), so a device set up before keeps its state and what it was handed.
var (
	legacyMu       sync.RWMutex
	settingAliases = map[[2]string]string{}
	keyAliases     = map[string]bool{}
)

// UseLegacy records an extension's claims: settings maps keys of its namespace to the core settings they were kept
// under, and key makes its Host.Key the core's secret. A key or a name not of its form, a name that is one of the
// core's own settings, and a name or a key another extension claimed are refused, and nothing of the claim is
// recorded. The store is told the names (store.AllowLegacySetting), so they are read, written and backed up.
func UseLegacy(extension string, settings map[string]string, key bool) error {
	if !ext.ValidName(extension) {
		return fmt.Errorf("%w: the extension name %q", ext.ErrInvalid, extension)
	}
	legacyMu.Lock()
	defer legacyMu.Unlock()
	claimed := map[string]bool{}
	for k, name := range settingAliases {
		if k[0] != extension {
			claimed[name] = true
		}
	}
	for k, name := range settings {
		switch {
		case !ext.ValidKey(k) || !ext.ValidLegacySetting(name) || store.CoreSetting(name):
			return fmt.Errorf("%w: the legacy setting %q for the key %q", ext.ErrInvalid, name, k)
		case claimed[name]:
			return fmt.Errorf("%w: the legacy setting %q is another extension's", ext.ErrDuplicate, name)
		}
		claimed[name] = true
	}
	for k, name := range settings {
		settingAliases[[2]string{extension, k}] = name
		store.AllowLegacySetting(name)
	}
	if key {
		keyAliases[extension] = true
	}
	return nil
}

// Mailbox is the store's mailbox of an extension's, or false when it is not of the right form.
func Mailbox(mb ext.Mailbox) (store.Mailbox, bool) {
	smb := store.Mailbox{Tenant: mb.Tenant, ID: mb.ID}
	return smb, smb.Valid()
}

// Settings is one document of an extension's namespace in the mailbox store: settings/ext-<name>-<key>.json, or the
// core setting an alias names.
func Settings(st *store.Store, extension string, mb ext.Mailbox, key string) (ext.Setting, error) {
	smb, ok := Mailbox(mb)
	if !ok || !ext.ValidKey(key) {
		return nil, ext.ErrInvalid
	}
	legacyMu.RLock()
	name, ok := settingAliases[[2]string{extension, key}]
	legacyMu.RUnlock()
	if !ok {
		if name, ok = store.ExtSettingName(extension, key); !ok {
			return nil, ext.ErrInvalid
		}
	}
	if st == nil {
		return nil, fmt.Errorf("%w: the mail store cannot be used", ext.ErrUnavailable)
	}
	return setting{st: st, mb: smb, name: name}, nil
}

type setting struct {
	st   *store.Store
	mb   store.Mailbox
	name string
}

func (s setting) Read() ([]byte, error) {
	data, err := s.st.ReadSetting(s.mb, s.name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ext.ErrNoSetting
	}
	return data, err
}

func (s setting) Write(data []byte) error {
	if len(data) > ext.MaxSetting {
		return fmt.Errorf("%w: a setting over its limit", ext.ErrInvalid)
	}
	return s.st.WriteSetting(s.mb, s.name, data)
}

// Key is an extension's key from the core's secret: HMAC-SHA-256 of its name under the secret, or, for an extension
// in keyAliases, the secret itself. Without a secret of at least 16 bytes there is none.
func Key(secret, extension string) ([]byte, error) {
	if len(secret) < 16 {
		return nil, fmt.Errorf("%w: there is no secret to key the extension with", ext.ErrUnavailable)
	}
	legacyMu.RLock()
	same := keyAliases[extension]
	legacyMu.RUnlock()
	if same {
		return []byte(secret), nil
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("mailkern extension key\x00" + extension))
	return m.Sum(nil), nil
}

// OnChange calls f with the mailbox of every change of the stores that are there (each may be nil).
func OnChange(st *store.Store, cal *caldav.Server, cards *carddav.Direct, f func(ext.Mailbox)) {
	g := func(mb store.Mailbox) { f(ext.Mailbox{Tenant: mb.Tenant, ID: mb.ID}) }
	if st != nil {
		st.OnChange(g)
	}
	if cal != nil {
		cal.Storage().OnChange(g)
	}
	if cards != nil {
		cards.Storage().OnChange(g)
	}
}

// The core's refusals, matched to the API's: the text stays the core's, errors.Is finds the API's error.
type mapped struct {
	err error
	as  error
}

func (m *mapped) Error() string        { return m.err.Error() }
func (m *mapped) Unwrap() error        { return m.err }
func (m *mapped) Is(target error) bool { return target == m.as }

var errorMap = []struct{ core, api error }{
	{store.ErrNoFolder, ext.ErrNoFolder},
	{store.ErrFolderExists, ext.ErrFolderExists},
	{store.ErrFolderName, ext.ErrFolderName},
	{store.ErrNoMessage, ext.ErrNoMessage},
	{store.ErrNotAllowed, ext.ErrNotAllowed},
	{store.ErrSearchTooBroad, ext.ErrSearchTooBroad},
	{caldav.ErrNotFound, ext.ErrNotFound},
	{carddav.ErrNotFound, ext.ErrNotFound},
	{caldav.ErrInvalid, ext.ErrInvalidObject},
	{carddav.ErrInvalidCard, ext.ErrInvalidObject},
	{caldav.ErrTooLarge, ext.ErrTooLarge},
	{carddav.ErrTooLarge, ext.ErrTooLarge},
	{caldav.ErrTooManyAttendees, ext.ErrTooManyAttendees},
	{caldav.ErrNoTasks, ext.ErrNoTasks},
	{caldav.ErrChanged, ext.ErrChanged},
}

// apiError gives a store's error the API's meaning; an error of the extension's own (from UpdateCard's edit) and
// one without a meaning stay as they are.
func apiError(err error) error {
	if err == nil {
		return nil
	}
	var cc *carddav.UIDConflict
	var ec *caldav.UIDConflict
	switch {
	case errors.As(err, &cc):
		return &ext.UIDConflict{Other: cc.Other}
	case errors.As(err, &ec):
		return &ext.UIDConflict{Other: ec.Other}
	}
	for _, m := range errorMap {
		if errors.Is(err, m.core) {
			return &mapped{err: err, as: m.api}
		}
	}
	return err
}

// Mail opens a mailbox's mail store.
func Mail(st *store.Store, mb ext.Mailbox) (ext.Mail, error) {
	smb, ok := Mailbox(mb)
	if !ok {
		return nil, ext.ErrInvalid
	}
	if st == nil {
		return nil, fmt.Errorf("%w: the mail store cannot be used", ext.ErrUnavailable)
	}
	h, err := st.Open(smb)
	if err != nil {
		return nil, apiError(err)
	}
	return mail{h: h}, nil
}

type mail struct{ h *store.Handle }

func message(m store.Message) ext.Message {
	return ext.Message{UID: m.UID, Blob: m.Blob, Size: m.Size, InternalDate: m.InternalDate, Added: m.Added,
		Flags: ext.Flag(m.Flags), Keywords: m.Keywords, ModSeq: m.ModSeq, Thread: m.Thread}
}

// storeMessage is what the store needs of a message to open it: its blob.
func storeMessage(m ext.Message) store.Message {
	return store.Message{UID: m.UID, Blob: m.Blob, Size: m.Size, InternalDate: m.InternalDate, Added: m.Added,
		Flags: store.Flag(m.Flags), Keywords: m.Keywords, ModSeq: m.ModSeq, Thread: m.Thread}
}

func folder(f store.FolderInfo) ext.FolderInfo {
	return ext.FolderInfo{ID: f.ID, Name: f.Name, Role: f.Role, UIDValidity: f.UIDValidity, Subscribed: f.Subscribed}
}

func (m mail) Mailbox() ext.Mailbox {
	mb := m.h.Mailbox()
	return ext.Mailbox{Tenant: mb.Tenant, ID: mb.ID}
}

func (m mail) Folders() []ext.FolderInfo {
	list := m.h.Folders()
	out := make([]ext.FolderInfo, len(list))
	for i, f := range list {
		out[i] = folder(f)
	}
	return out
}

func (m mail) FolderByName(name string) (ext.FolderInfo, bool) {
	f, ok := m.h.FolderByName(name)
	return folder(f), ok
}

func (m mail) Inbox() string { return m.h.Inbox() }

func (m mail) CheckFolderName(name string) (string, error) {
	n, err := store.CheckFolderName(name)
	return n, apiError(err)
}

func (m mail) CreateFolder(name string) (ext.FolderInfo, error) {
	f, err := m.h.CreateFolder(name)
	return folder(f), apiError(err)
}

func (m mail) RenameFolder(id, newName string) error { return apiError(m.h.RenameFolder(id, newName)) }
func (m mail) DeleteFolder(id string) error          { return apiError(m.h.DeleteFolder(id)) }

func (m mail) Status(id string) (ext.FolderStatus, error) {
	s, err := m.h.Status(id)
	return ext.FolderStatus{Messages: s.Messages, Unseen: s.Unseen, Deleted: s.Deleted, Size: s.Size, UIDNext: s.UIDNext,
		UIDValidity: s.UIDValidity, HighestModSeq: s.HighestModSeq, Keywords: s.Keywords}, apiError(err)
}

func (m mail) Messages(id string) ([]ext.Message, error) {
	list, err := m.h.Messages(id)
	if err != nil {
		return nil, apiError(err)
	}
	out := make([]ext.Message, len(list))
	for i, msg := range list {
		out[i] = message(msg)
	}
	return out, nil
}

func (m mail) Append(id string, body io.Reader, date time.Time, flags ext.Flag, keywords []string) (ext.Message, error) {
	msg, err := m.h.Append(id, body, date, store.Flag(flags), keywords)
	return message(msg), apiError(err)
}

func (m mail) Move(from string, uid uint32, to string) (ext.Message, error) {
	msg, err := m.h.Move(from, uid, to)
	return message(msg), apiError(err)
}

func (m mail) SetFlags(id string, uid uint32, flags ext.Flag, keywords []string) (ext.Message, error) {
	msg, err := m.h.SetFlags(id, uid, store.Flag(flags), keywords)
	return message(msg), apiError(err)
}

func (m mail) Expunge(id string, uids []uint32) ([]uint32, error) {
	gone, err := m.h.Expunge(id, uids)
	return gone, apiError(err)
}

func (m mail) OpenMessage(msg ext.Message) (io.ReadCloser, error) {
	rc, err := m.h.OpenMessage(storeMessage(msg))
	return rc, apiError(err)
}

func (m mail) LiveBlobs() ([]string, bool) { return m.h.LiveBlobs() }

func (m mail) Find(conds []mailtext.Condition, blobs []string) (ext.Found, error) {
	f, err := m.h.Find(conds, blobs)
	if f == nil {
		return nil, apiError(err)
	}
	return f, apiError(err)
}

func (m mail) SearchReader(msg ext.Message) (*mailtext.Reader, func()) {
	return m.h.SearchReader(storeMessage(msg))
}

// Calendars are the calendars of the CalDAV server.
func Calendars(s *caldav.Server) (ext.Calendars, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: there are no calendars without the CalDAV listener", ext.ErrUnavailable)
	}
	return calendars{s: s}, nil
}

type calendars struct{ s *caldav.Server }

func calAccount(acc ext.Account) caldav.Account {
	return caldav.Account{Address: acc.Address, Aliases: acc.Aliases, Mailbox: store.Mailbox{Tenant: acc.Mailbox.Tenant, ID: acc.Mailbox.ID}}
}

func calEntry(c caldav.CalendarEntry) ext.CalendarEntry {
	return ext.CalendarEntry{ID: c.ID, Name: c.Name, DisplayName: c.DisplayName, Description: c.Description, Color: c.Color,
		SortOrder: c.SortOrder, Default: c.Default, Subscribed: c.Subscribed, Visible: c.Visible, Availability: c.Availability,
		TimeZoneID: c.TimeZoneID, Events: c.Events, Todos: c.Todos, Objects: c.Objects}
}

func eventEntry(e caldav.EventEntry) ext.EventEntry {
	return ext.EventEntry{ID: e.ID, Calendar: e.Calendar, Name: e.Name, UID: e.UID, ETag: e.ETag, Size: e.Size,
		Modified: e.Modified, Start: e.Start, End: e.End, Never: e.Never}
}

func taskEntry(t caldav.TaskEntry) ext.TaskEntry {
	return ext.TaskEntry{ID: t.ID, Calendar: t.Calendar, Name: t.Name, UID: t.UID, ETag: t.ETag, Size: t.Size, Modified: t.Modified}
}

func calProps(p ext.CalendarProps) caldav.CalendarProps {
	return caldav.CalendarProps{DisplayName: p.DisplayName, Description: p.Description, Color: p.Color, SortOrder: p.SortOrder,
		Subscribed: p.Subscribed, Visible: p.Visible}
}

func putOptions(o ext.PutOptions) caldav.PutOptions {
	return caldav.PutOptions{Schedule: o.Schedule, IfMatch: o.IfMatch}
}

func (c calendars) Snapshot(acc ext.Account) (*ext.CalendarSnapshot, error) {
	snap, err := c.s.Snapshot(calAccount(acc))
	if err != nil {
		return nil, apiError(err)
	}
	out := &ext.CalendarSnapshot{Calendars: make([]ext.CalendarEntry, len(snap.Calendars)), Events: make([]ext.EventEntry, len(snap.Events)),
		Tasks: make([]ext.TaskEntry, len(snap.Tasks)), CalendarState: snap.CalendarState, EventState: snap.EventState}
	for i, cal := range snap.Calendars {
		out.Calendars[i] = calEntry(cal)
	}
	for i, e := range snap.Events {
		out.Events[i] = eventEntry(e)
	}
	for i, t := range snap.Tasks {
		out.Tasks[i] = taskEntry(t)
	}
	return out, nil
}

func (c calendars) States(mb ext.Mailbox) (string, string) {
	return c.s.Storage().States(store.Mailbox{Tenant: mb.Tenant, ID: mb.ID})
}

func (c calendars) ReadEvent(acc ext.Account, e *ext.EventEntry) ([]byte, error) {
	ce := caldav.EventEntry{ID: e.ID, Calendar: e.Calendar, Name: e.Name, UID: e.UID, ETag: e.ETag, Size: e.Size, Modified: e.Modified,
		Start: e.Start, End: e.End, Never: e.Never}
	data, err := c.s.ReadEvent(calAccount(acc), &ce)
	return data, apiError(err)
}

func (c calendars) CreateEvent(acc ext.Account, calID string, data []byte, opt ext.PutOptions) (ext.EventEntry, error) {
	e, err := c.s.CreateEvent(calAccount(acc), calID, data, putOptions(opt))
	return eventEntry(e), apiError(err)
}

func (c calendars) UpdateEvent(acc ext.Account, id string, data []byte, toCal string, opt ext.PutOptions) (ext.EventEntry, error) {
	e, err := c.s.UpdateEvent(calAccount(acc), id, data, toCal, putOptions(opt))
	return eventEntry(e), apiError(err)
}

func (c calendars) DestroyEvent(acc ext.Account, id string, opt ext.PutOptions) error {
	return apiError(c.s.DestroyEvent(calAccount(acc), id, putOptions(opt)))
}

func (c calendars) ReadTask(acc ext.Account, t *ext.TaskEntry) ([]byte, error) {
	ct := caldav.TaskEntry{ID: t.ID, Calendar: t.Calendar, Name: t.Name, UID: t.UID, ETag: t.ETag, Size: t.Size, Modified: t.Modified}
	data, err := c.s.ReadTask(calAccount(acc), &ct)
	return data, apiError(err)
}

func (c calendars) CreateTask(acc ext.Account, calID string, data []byte) (ext.TaskEntry, error) {
	t, err := c.s.CreateTask(calAccount(acc), calID, data)
	return taskEntry(t), apiError(err)
}

func (c calendars) UpdateTask(acc ext.Account, id string, data []byte, ifMatch string) (ext.TaskEntry, error) {
	t, err := c.s.UpdateTask(calAccount(acc), id, data, ifMatch)
	return taskEntry(t), apiError(err)
}

func (c calendars) DestroyTask(acc ext.Account, id string) error {
	return apiError(c.s.DestroyTask(calAccount(acc), id))
}

func (c calendars) CreateCalendar(acc ext.Account, p ext.CalendarProps) (ext.CalendarEntry, error) {
	e, err := c.s.CreateCalendar(calAccount(acc), calProps(p))
	return calEntry(e), apiError(err)
}

func (c calendars) CreateTaskList(acc ext.Account, p ext.CalendarProps) (ext.CalendarEntry, error) {
	e, err := c.s.CreateTaskList(calAccount(acc), calProps(p))
	return calEntry(e), apiError(err)
}

func (c calendars) UpdateCalendar(acc ext.Account, id string, p ext.CalendarProps) error {
	return apiError(c.s.UpdateCalendar(calAccount(acc), id, calProps(p)))
}

func (c calendars) DestroyCalendar(acc ext.Account, id string, removeContents bool) error {
	return apiError(c.s.DestroyCalendar(calAccount(acc), id, removeContents))
}

// Contacts are the address books over CardDAV's storage, with its limits.
func Contacts(d *carddav.Direct) (ext.Contacts, error) {
	if d == nil {
		return nil, fmt.Errorf("%w: there are no address books without the CalDAV listener", ext.ErrUnavailable)
	}
	return contacts{d: d}, nil
}

type contacts struct{ d *carddav.Direct }

func smb(mb ext.Mailbox) store.Mailbox { return store.Mailbox{Tenant: mb.Tenant, ID: mb.ID} }

func bookEntry(b carddav.BookEntry) ext.BookEntry {
	return ext.BookEntry{ID: b.ID, Name: b.Name, DisplayName: b.DisplayName, Description: b.Description, SortOrder: b.SortOrder,
		Subscribed: b.Subscribed, Default: b.Default, Created: b.Created}
}

func cardEntry(c carddav.CardEntry) ext.CardEntry {
	return ext.CardEntry{ID: c.ID, Book: c.Book, Name: c.Name, ETag: c.ETag, UID: c.UID, Version: c.Version, Size: c.Size,
		Modified: c.Modified, Ref: c.BlobRef()}
}

func coreCard(c ext.CardEntry) carddav.CardEntry {
	return carddav.CardEntry{ID: c.ID, Book: c.Book, Name: c.Name, ETag: c.ETag, UID: c.UID, Version: c.Version, Size: c.Size,
		Modified: c.Modified}.WithBlobRef(c.Ref)
}

func bookProps(p ext.BookProps) carddav.BookProps {
	return carddav.BookProps{DisplayName: p.DisplayName, Description: p.Description, SortOrder: p.SortOrder, Subscribed: p.Subscribed}
}

func (c contacts) Snapshot(mb ext.Mailbox) (*ext.ContactSnapshot, error) {
	snap, err := c.d.Snapshot(smb(mb))
	if err != nil {
		return nil, apiError(err)
	}
	out := &ext.ContactSnapshot{Books: make([]ext.BookEntry, len(snap.Books)), Cards: make([]ext.CardEntry, len(snap.Cards)),
		BookState: snap.BookState, CardState: snap.CardState}
	for i, b := range snap.Books {
		out.Books[i] = bookEntry(b)
	}
	for i, card := range snap.Cards {
		out.Cards[i] = cardEntry(card)
	}
	return out, nil
}

func (c contacts) States(mb ext.Mailbox) (string, string) { return c.d.Storage().States(smb(mb)) }

func (c contacts) Read(mb ext.Mailbox, e *ext.CardEntry) ([]byte, error) {
	ce := coreCard(*e)
	data, err := c.d.Read(smb(mb), &ce)
	return data, apiError(err)
}

func (c contacts) CreateCard(mb ext.Mailbox, book string, data []byte) (ext.CardEntry, error) {
	e, err := c.d.CreateCard(smb(mb), book, data)
	return cardEntry(e), apiError(err)
}

func (c contacts) UpdateCard(mb ext.Mailbox, id string, edit func(old []byte, e *ext.CardEntry) ([]byte, string, error)) (ext.CardEntry, error) {
	e, err := c.d.UpdateCard(smb(mb), id, func(old []byte, ce *carddav.CardEntry) ([]byte, string, error) {
		entry := cardEntry(*ce)
		data, book, err := edit(old, &entry)
		if book == "" {
			book = ce.Book
		}
		return data, book, err
	})
	return cardEntry(e), apiError(err)
}

func (c contacts) DestroyCard(mb ext.Mailbox, id string) error { return apiError(c.d.DestroyCard(smb(mb), id)) }

func (c contacts) CreateBook(mb ext.Mailbox, p ext.BookProps) (ext.BookEntry, error) {
	b, err := c.d.CreateBook(smb(mb), bookProps(p))
	return bookEntry(b), apiError(err)
}

func (c contacts) UpdateBook(mb ext.Mailbox, id string, p ext.BookProps) error {
	return apiError(c.d.UpdateBook(smb(mb), id, bookProps(p)))
}

func (c contacts) DestroyBook(mb ext.Mailbox, id string, removeContents bool) error {
	return apiError(c.d.DestroyBook(smb(mb), id, removeContents))
}

// Vacation is a mailbox's out-of-office reply in the mail store, the one JMAP and the delivery use.
func Vacation(st *store.Store, mb ext.Mailbox) (ext.Vacation, error) {
	m, ok := Mailbox(mb)
	if !ok {
		return nil, ext.ErrInvalid
	}
	if st == nil {
		return nil, fmt.Errorf("%w: the mail store cannot be used", ext.ErrUnavailable)
	}
	return vacationOf{st: st, mb: m}, nil
}

type vacationOf struct {
	st *store.Store
	mb store.Mailbox
}

func (v vacationOf) Read() (ext.VacationReply, error) {
	r, err := vacation.Load(v.st, v.mb)
	if err != nil {
		return ext.VacationReply{}, err
	}
	return ext.VacationReply{IsEnabled: r.IsEnabled, FromDate: r.FromDate, ToDate: r.ToDate, Subject: r.Subject, TextBody: r.TextBody, HTMLBody: r.HTMLBody}, nil
}

// Write keeps the reply's sequence number, which the delivery's record of whom it answered goes by, as JMAP's
// VacationResponse/set does: a reply changed is a new one.
func (v vacationOf) Write(r ext.VacationReply) error {
	for _, b := range []*string{r.TextBody, r.HTMLBody} {
		if b != nil && len(*b) > ext.MaxVacationText {
			return fmt.Errorf("%w: a body over its limit", ext.ErrInvalid)
		}
	}
	old, err := vacation.Load(v.st, v.mb)
	if err != nil {
		return err
	}
	return vacation.Save(v.st, v.mb, vacation.Response{Version: 1, Seq: old.Seq + 1, IsEnabled: r.IsEnabled, FromDate: r.FromDate, ToDate: r.ToDate,
		Subject: r.Subject, TextBody: r.TextBody, HTMLBody: r.HTMLBody})
}

func (v vacationOf) Text(html string) string { return vacation.HTMLText(html) }
