// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package ext

import (
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// The stores (API 1.1, #1427 S3): a mailbox's mail, its calendars with their to-dos, its address books, its
// out-of-office reply, the change notifications of all of them, and a key of the extension's own. They are the
// core's own stores, the ones IMAP, JMAP, CalDAV and CardDAV serve, so what an extension changes is what every
// other protocol shows, with the same checks and limits. They were designed against what a device sync extension
// uses; a later minor version may add to them.
//
// Each part answers ErrUnavailable when the core runs without it (the calendars and contacts need the CalDAV
// listener; every part needs the mail store). A store's refusal matches the errors below with errors.Is (or As, for
// a *UIDConflict); its text is the core's.

// Flag is a message's set of IMAP system flags (RFC 9051, 2.3.2).
type Flag uint8

// The system flags.
const (
	FlagSeen Flag = 1 << iota
	FlagAnswered
	FlagFlagged
	FlagDeleted
	FlagDraft
)

// Limits and the form of folder names in the mail store.
const (
	// FolderDelimiter separates the levels of a folder's full name.
	FolderDelimiter = "/"
	// MaxFolders is the most folders a mailbox holds; MaxMessagesPerFolder the most messages a folder holds.
	MaxFolders           = 1000
	MaxMessagesPerFolder = 1_000_000
	// MaxVacationText is the longest text or HTML body of an out-of-office reply, in bytes.
	MaxVacationText = 64 << 10
)

// Message is a message of a folder.
type Message struct {
	UID          uint32
	Blob         string // the message file's id in the mailbox, the same in every folder it is copied to
	Size         int64
	InternalDate time.Time
	// Added is when the message came into this folder; zero when that was not recorded. InFolderSince gives the time
	// to count from.
	Added    time.Time
	Flags    Flag
	Keywords []string
	ModSeq   uint64
	// Thread is the id of the message's thread: the blob id of the message that started it. It never changes.
	Thread string
}

// InFolderSince is when the message came into its folder, or, when that was not recorded, its internal date.
func (m Message) InFolderSince() time.Time {
	if !m.Added.IsZero() {
		return m.Added
	}
	return m.InternalDate
}

// FolderInfo is a folder of a mailbox.
type FolderInfo struct {
	ID   string // the store id, which stays when the folder is renamed
	Name string // the full name, levels separated by FolderDelimiter; "INBOX" for the inbox
	// Role is the folder's special use ("inbox", "sent", "drafts", "trash", "junk", "archive"), "" for none.
	Role        string
	UIDValidity uint32
	Subscribed  bool
}

// FolderStatus is a folder's counts and header values.
type FolderStatus struct {
	Messages, Unseen, Deleted int
	Size                      int64
	UIDNext, UIDValidity      uint32
	HighestModSeq             uint64
	Keywords                  []string // the keywords used in the folder, sorted
}

// Mail is one mailbox's mail store, opened by Host.Mail. Every call is safe for concurrent use.
type Mail interface {
	Mailbox() Mailbox
	// Folders are the mailbox's folders, by name; FolderByName finds one by its full name; Inbox is the inbox's id.
	Folders() []FolderInfo
	FolderByName(name string) (FolderInfo, bool)
	Inbox() string
	// CheckFolderName checks a full folder name against the store's rules and gives it as the store keeps it (any
	// case of "inbox" is INBOX). ErrFolderName: a name outside the rules.
	CheckFolderName(name string) (string, error)
	// CreateFolder, RenameFolder and DeleteFolder change the folders. ErrFolderExists, ErrFolderName, ErrNoFolder;
	// ErrNotAllowed: the inbox, or a folder with folders below it.
	CreateFolder(name string) (FolderInfo, error)
	RenameFolder(id, newName string) error
	DeleteFolder(id string) error
	// Status is a folder's counts; Messages are its messages, by UID. ErrNoFolder.
	Status(folder string) (FolderStatus, error)
	Messages(folder string) ([]Message, error)
	// Append stores a message in a folder, Move moves one to another folder (a new UID there), SetFlags replaces a
	// message's flags and keywords, and Expunge removes messages, returning the UIDs it removed. ErrNoFolder,
	// ErrNoMessage.
	Append(folder string, body io.Reader, date time.Time, flags Flag, keywords []string) (Message, error)
	Move(from string, uid uint32, to string) (Message, error)
	SetFlags(folder string, uid uint32, flags Flag, keywords []string) (Message, error)
	Expunge(folder string, uids []uint32) ([]uint32, error)
	// OpenMessage opens a message's file; the reader is an io.ReaderAt too.
	OpenMessage(m Message) (io.ReadCloser, error)
	// LiveBlobs are the blob ids of the mailbox's messages, newest first, each once; all is false when a folder could
	// not be read, and its messages are not among them.
	LiveBlobs() (blobs []string, all bool)
	// Find asks the mailbox's word index which of the messages (by blob id) meet each condition, as far as it can
	// tell. A message it does not hold has to be read (SearchReader). ErrSearchTooBroad: no answer.
	Find(conds []mailtext.Condition, blobs []string) (Found, error)
	// SearchReader opens a message for what the index leaves open; done lets go of the file.
	SearchReader(m Message) (r *mailtext.Reader, done func())
}

// Found is the word index's answer to Mail.Find.
type Found interface {
	// Held reports whether the index holds message i of those asked for; only then may Meets be asked.
	Held(i int) bool
	// Meets reports whether message i meets condition c.
	Meets(i, c int) bool
}

// PutOptions are the options of a change to an event.
type PutOptions struct {
	// Schedule sends the scheduling messages (iTIP) a calendar program's change would send.
	Schedule bool
	// IfMatch, when not empty, is the ETag the event must still have (ErrChanged).
	IfMatch string
}

// CalendarEntry is a calendar of a snapshot.
type CalendarEntry struct {
	ID          string // the store id
	Name        string // the CalDAV URL segment
	DisplayName string
	Description string
	Color       string
	SortOrder   uint32
	Default     bool
	Subscribed  bool
	Visible     bool
	// Availability is "all", "attending" or "none"; TimeZoneID an IANA name or "".
	Availability string
	TimeZoneID   string
	Events       bool // the calendar takes events (VEVENT)
	Todos        bool // the calendar takes to-dos (VTODO)
	// Objects counts the calendar's objects, events or not.
	Objects int
}

// EventEntry is an event of a snapshot.
type EventEntry struct {
	ID       string // the JMAP id
	Calendar string // the calendar's store id
	Name     string // the resource name
	UID      string
	ETag     string
	Size     int64
	Modified int64
	// Start and End bound the event's instances in Unix seconds; Never is an event with no instance.
	Start, End int64
	Never      bool
}

// TaskEntry is a to-do of a snapshot.
type TaskEntry struct {
	ID       string // a stable id
	Calendar string // the calendar's store id
	Name     string // the resource name
	UID      string
	ETag     string
	Size     int64
	Modified int64
}

// CalendarSnapshot is an account's calendars, events and to-dos at one moment, with the states they were read at.
type CalendarSnapshot struct {
	Calendars     []CalendarEntry
	Events        []EventEntry
	Tasks         []TaskEntry
	CalendarState string
	EventState    string

	once            sync.Once
	byEvent, byTask map[string]int
}

func (s *CalendarSnapshot) index() {
	s.once.Do(func() {
		s.byEvent, s.byTask = make(map[string]int, len(s.Events)), make(map[string]int, len(s.Tasks))
		for i := range s.Events {
			if _, dup := s.byEvent[s.Events[i].ID]; !dup {
				s.byEvent[s.Events[i].ID] = i
			}
		}
		for i := range s.Tasks {
			if _, dup := s.byTask[s.Tasks[i].ID]; !dup {
				s.byTask[s.Tasks[i].ID] = i
			}
		}
	})
}

// Calendar finds a calendar by its store id, or nil.
func (s *CalendarSnapshot) Calendar(id string) *CalendarEntry {
	for i := range s.Calendars {
		if s.Calendars[i].ID == id {
			return &s.Calendars[i]
		}
	}
	return nil
}

// Event finds an event by its JMAP id, or nil.
func (s *CalendarSnapshot) Event(id string) *EventEntry {
	s.index()
	if i, ok := s.byEvent[id]; ok {
		return &s.Events[i]
	}
	return nil
}

// Task finds a to-do by its id, or nil.
func (s *CalendarSnapshot) Task(id string) *TaskEntry {
	s.index()
	if i, ok := s.byTask[id]; ok {
		return &s.Tasks[i]
	}
	return nil
}

// CalendarProps are the properties a calendar is made or changed with; nil leaves one as it is.
type CalendarProps struct {
	DisplayName *string
	Description *string
	Color       *string // "" removes it
	SortOrder   *uint32
	Subscribed  *bool
	Visible     *bool
}

// Calendars are the mailboxes' calendars and to-do lists, the same CalDAV and JMAP serve, written through CalDAV's
// checks, limits and scheduling. The account's addresses decide what is its in an invitation. Errors: ErrNotFound,
// ErrInvalidObject, ErrTooLarge, ErrTooManyAttendees, ErrNoTasks (a calendar without to-dos), ErrChanged (IfMatch),
// *UIDConflict.
type Calendars interface {
	Snapshot(acc Account) (*CalendarSnapshot, error)
	// States are the calendars' and the events' states of a mailbox, which change with every change of them.
	States(mb Mailbox) (calendars, events string)

	ReadEvent(acc Account, e *EventEntry) ([]byte, error)
	// CreateEvent stores a new event (iCalendar) in the calendar calID.
	CreateEvent(acc Account, calID string, data []byte, opt PutOptions) (EventEntry, error)
	// UpdateEvent replaces an event; toCal, when not empty, moves it to that calendar.
	UpdateEvent(acc Account, id string, data []byte, toCal string, opt PutOptions) (EventEntry, error)
	DestroyEvent(acc Account, id string, opt PutOptions) error

	ReadTask(acc Account, t *TaskEntry) ([]byte, error)
	CreateTask(acc Account, calID string, data []byte) (TaskEntry, error)
	UpdateTask(acc Account, id string, data []byte, ifMatch string) (TaskEntry, error)
	DestroyTask(acc Account, id string) error

	// CreateCalendar makes a calendar for events, CreateTaskList one for to-dos only.
	CreateCalendar(acc Account, p CalendarProps) (CalendarEntry, error)
	CreateTaskList(acc Account, p CalendarProps) (CalendarEntry, error)
	UpdateCalendar(acc Account, id string, p CalendarProps) error
	// DestroyCalendar removes a calendar; with removeContents its events and to-dos go too, otherwise one that
	// holds some is not removed.
	DestroyCalendar(acc Account, id string, removeContents bool) error
}

// BookEntry is an address book of a snapshot.
type BookEntry struct {
	ID          string // the store id
	Name        string // the CardDAV URL segment
	DisplayName string
	Description string
	SortOrder   uint32
	Subscribed  bool
	Default     bool // where a new card goes when no other book is named
	Created     int64
}

// CardEntry is a card of a snapshot.
type CardEntry struct {
	ID       string // the JMAP id
	Book     string // the address book's store id
	Name     string // the CardDAV resource name
	ETag     string
	UID      string
	Version  string
	Size     int64
	Modified int64
	// Ref is the core's reference to the card's file, for Read; an extension passes it back as it was given.
	Ref string
}

// ContactSnapshot is a mailbox's address books and cards at one moment, with the states of that moment.
type ContactSnapshot struct {
	Books     []BookEntry
	Cards     []CardEntry // ordered by ID
	BookState string
	CardState string
}

// Book finds an address book by its store id, or nil.
func (s *ContactSnapshot) Book(id string) *BookEntry {
	for i := range s.Books {
		if s.Books[i].ID == id {
			return &s.Books[i]
		}
	}
	return nil
}

// Card finds a card by its JMAP id, or nil.
func (s *ContactSnapshot) Card(id string) *CardEntry {
	i, ok := slices.BinarySearchFunc(s.Cards, id, func(c CardEntry, id string) int { return strings.Compare(c.ID, id) })
	if !ok {
		return nil
	}
	return &s.Cards[i]
}

// BookProps are the properties an address book is made or changed with; nil leaves one as it is.
type BookProps struct {
	DisplayName *string
	Description *string
	SortOrder   *uint32
	Subscribed  *bool
}

// Contacts are the mailboxes' address books, the same CardDAV and JMAP serve, with CardDAV's checks and limits.
// Errors: ErrNotFound, ErrInvalidObject, ErrTooLarge, *UIDConflict.
type Contacts interface {
	Snapshot(mb Mailbox) (*ContactSnapshot, error)
	// States are the books' and the cards' states of a mailbox, which change with every change of them.
	States(mb Mailbox) (books, cards string)
	Read(mb Mailbox, c *CardEntry) ([]byte, error)
	// CreateCard stores a new card (vCard) in the address book book.
	CreateCard(mb Mailbox, book string, data []byte) (CardEntry, error)
	// UpdateCard changes a card: edit is given the card as it is and returns the new one and the address book it is
	// to be in ("" for the one it is in). An error from edit ends the change and is returned.
	UpdateCard(mb Mailbox, id string, edit func(old []byte, c *CardEntry) (data []byte, book string, err error)) (CardEntry, error)
	DestroyCard(mb Mailbox, id string) error
	CreateBook(mb Mailbox, p BookProps) (BookEntry, error)
	UpdateBook(mb Mailbox, id string, p BookProps) error
	// DestroyBook removes an address book; with removeContents its cards go too.
	DestroyBook(mb Mailbox, id string, removeContents bool) error
}

// VacationReply is a mailbox's out-of-office reply, the one JMAP's VacationResponse and the mail rules show.
type VacationReply struct {
	IsEnabled bool
	// FromDate and ToDate bound when it answers; nil is open.
	FromDate, ToDate *time.Time
	Subject          *string
	// TextBody and HTMLBody are at most MaxVacationText bytes each.
	TextBody, HTMLBody *string
}

// Vacation is one mailbox's out-of-office reply.
type Vacation interface {
	// Read reads the reply; a mailbox that never had one has it off.
	Read() (VacationReply, error)
	// Write replaces it.
	Write(r VacationReply) error
	// Text is the plain text the core's reply sends for an HTML body when no text body is given.
	Text(html string) string
}

// UIDConflict is an event or a card refused because another of the account (or address book) has its UID.
type UIDConflict struct {
	Other string // the other one's JMAP id
}

func (u *UIDConflict) Error() string { return "ext: another object has this UID" }

// The stores' refusals.
var (
	ErrNoFolder         = errors.New("ext: no such folder")
	ErrFolderExists     = errors.New("ext: the folder exists")
	ErrFolderName       = errors.New("ext: not a valid folder name")
	ErrNoMessage        = errors.New("ext: no such message")
	ErrNotAllowed       = errors.New("ext: the inbox, or a folder with folders below it, cannot be renamed or deleted")
	ErrSearchTooBroad   = errors.New("ext: the words of the search are the start of too many words")
	ErrNotFound         = errors.New("ext: no such calendar, event, to-do, address book or card")
	ErrInvalidObject    = errors.New("ext: not an object the store keeps")
	ErrTooLarge         = errors.New("ext: larger than the store keeps")
	ErrTooManyAttendees = errors.New("ext: the event has more attendees than it may")
	ErrNoTasks          = errors.New("ext: the calendar does not take to-dos")
	ErrChanged          = errors.New("ext: it changed meanwhile")
)
