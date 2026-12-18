// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"container/list"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The change log of the calendars (M7.9, work item #464), for JMAP's Calendar/changes and CalendarEvent/changes
// (RFC 8620 section 5.2). Every write of the storage, by CalDAV, by iMIP, by the control plane or by JMAP, tells it
// which events and calendars were created, updated or destroyed: calendars by their store ids, events by their
// JMAP ids. Only VEVENT objects of the calendars are events; the scheduling inbox is not logged. The comments on
// todos are logged the same way. A write of a to-do is only counted here: what it changed of the todos, which show
// more than their own object says, is worked out by todostate.go, which keeps the todos' log.
//
// It is kept in memory only, like the address books' (carddav/changes.go) and the mail store's. A state names the
// account log's epoch, a random value drawn when the log of the account is first used in this process, so a state
// from before a restart is never mistaken for one of now: its changes cannot be told, and a JMAP client is told so
// (cannotCalculateChanges) and reads the events again.
//
// Bounds: maxLogRecords records an account and type (an older state is unknown once its records are dropped),
// maxLogRecordsAll in all, maxTodoMarksAll todos remembered in all and maxLogAccounts accounts; past any of them, the
// account whose log was used longest ago is forgotten, and its states become unknown.
const (
	maxLogRecords    = 4096
	maxLogRecordsAll = 1 << 18
	maxLogAccounts   = 1 << 16
	maxTodoMarksAll  = 1 << 20
)

// ErrStateUnknown is a state whose changes cannot be told: from before a restart, too old, of another account,
// or not a state at all.
var ErrStateUnknown = errors.New("caldav: the changes since this state cannot be told")

// The kinds of a change.
const (
	recCreated = iota + 1
	recUpdated
	recDestroyed
)

type logRecord struct {
	id   string
	seq  uint64
	kind uint8
}

// objLog is the changes of one type, such as events or calendars, in the order they happened.
type objLog struct {
	seq   uint64
	floor uint64 // a state below this is unknown: its records were dropped
	recs  []logRecord
}

type accountLog struct {
	epoch           string
	events, cals    objLog
	todos, comments objLog        // todos is kept by todostate.go
	at              *list.Element // in changeLog.used

	// writes counts every write told here, of a to-do too. marks are the todos of the last look at them, nil before
	// the first, and marksAt is the count of writes before that look (todostate.go).
	writes, marksAt uint64
	marks           map[string]todoMark
}

// logs are the account's logs, one for each type.
func (a *accountLog) logs() []*objLog { return []*objLog{&a.events, &a.cals, &a.todos, &a.comments} }

type changeLog struct {
	mu       sync.Mutex
	accounts map[store.Mailbox]*accountLog
	used     *list.List // the accounts, the one used last at the front
	records  int
	marks    int // the todos remembered, of all accounts
	notify   []func(store.Mailbox)
}

func newChangeLog() *changeLog {
	return &changeLog{accounts: map[store.Mailbox]*accountLog{}, used: list.New()}
}

// change is what one write did: events and comments by JMAP id, calendars by store id.
type change struct {
	eventsCreated, eventsUpdated, eventsDestroyed       []string
	calsCreated, calsUpdated, calsDestroyed             []string
	commentsCreated, commentsUpdated, commentsDestroyed []string
}

func (c change) empty() bool {
	return len(c.eventsCreated)+len(c.eventsUpdated)+len(c.eventsDestroyed)+len(c.calsCreated)+len(c.calsUpdated)+len(c.calsDestroyed)+
		len(c.commentsCreated)+len(c.commentsUpdated)+len(c.commentsDestroyed) == 0
}

// OnChange adds a function told of every change of an account's calendars and of the comments on its todos, after it
// is logged, and of every write of a to-do: JMAP's push and the extensions' change notifications each add one. It must not
// block. Call it before the storage is used.
func (s *Storage) OnChange(f func(store.Mailbox)) {
	s.changes.mu.Lock()
	s.changes.notify = append(s.changes.notify, f)
	s.changes.mu.Unlock()
}

// touched counts a write of a to-do and tells the watchers.
func (s *Storage) touched(mb store.Mailbox) {
	if s.changes == nil {
		return
	}
	s.changes.mu.Lock()
	s.changes.account(mb).writes++
	notify := s.changes.notify
	s.changes.mu.Unlock()
	for _, f := range notify {
		f(mb)
	}
}

// changed logs a write and tells the watcher.
func (s *Storage) changed(mb store.Mailbox, ch change) {
	if ch.empty() || s.changes == nil {
		return
	}
	l := s.changes
	l.mu.Lock()
	a := l.account(mb)
	a.writes++
	l.add(&a.events, ch.eventsCreated, recCreated)
	l.add(&a.events, ch.eventsUpdated, recUpdated)
	l.add(&a.events, ch.eventsDestroyed, recDestroyed)
	l.add(&a.cals, ch.calsCreated, recCreated)
	l.add(&a.cals, ch.calsUpdated, recUpdated)
	l.add(&a.cals, ch.calsDestroyed, recDestroyed)
	l.add(&a.comments, ch.commentsCreated, recCreated)
	l.add(&a.comments, ch.commentsUpdated, recUpdated)
	l.add(&a.comments, ch.commentsDestroyed, recDestroyed)
	l.trim(mb, a)
	notify := l.notify
	l.mu.Unlock()
	for _, f := range notify {
		f(mb)
	}
}

// add writes a record for each id. The caller holds l.mu, and calls trim after the last.
func (l *changeLog) add(o *objLog, ids []string, kind uint8) {
	for _, id := range ids {
		o.seq++
		o.recs = append(o.recs, logRecord{id: id, seq: o.seq, kind: kind})
		l.records++
	}
}

// trim keeps the account's logs, and those of all accounts together, within their bounds. The caller holds l.mu.
func (l *changeLog) trim(mb store.Mailbox, a *accountLog) {
	for _, o := range a.logs() {
		if n := len(o.recs) - maxLogRecords; n > 0 {
			o.floor = o.recs[n-1].seq
			o.recs = append([]logRecord(nil), o.recs[n:]...)
			l.records -= n
		}
	}
	for (l.records > maxLogRecordsAll || l.marks > maxTodoMarksAll) && len(l.accounts) > 1 {
		l.forgetOldest(mb)
	}
}

// forget drops the account's log, so every state of it is unknown from now on.
func (s *Storage) forget(mb store.Mailbox) {
	l := s.changes
	l.mu.Lock()
	l.drop(mb)
	l.mu.Unlock()
}

// drop forgets one account's log. The caller holds l.mu.
func (l *changeLog) drop(mb store.Mailbox) {
	if a, ok := l.accounts[mb]; ok {
		for _, o := range a.logs() {
			l.records -= len(o.recs)
		}
		l.marks -= len(a.marks)
		l.used.Remove(a.at)
		delete(l.accounts, mb)
	}
}

// account is the account's log, made when it has none. The caller holds l.mu.
func (l *changeLog) account(mb store.Mailbox) *accountLog {
	if a, ok := l.accounts[mb]; ok {
		l.used.MoveToFront(a.at)
		return a
	}
	for len(l.accounts) >= maxLogAccounts {
		l.forgetOldest(mb)
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	a := &accountLog{epoch: hex.EncodeToString(b[:])}
	a.at = l.used.PushFront(mb)
	l.accounts[mb] = a
	return a
}

// forgetOldest drops the log used longest ago, never keep's.
func (l *changeLog) forgetOldest(keep store.Mailbox) {
	e := l.used.Back()
	if e != nil && e.Value.(store.Mailbox) == keep {
		e = e.Prev()
	}
	if e != nil {
		l.drop(e.Value.(store.Mailbox))
	}
}

func (a *accountLog) state(o *objLog) string { return a.epoch + "-" + strconv.FormatUint(o.seq, 10) }

// parse reads one of this epoch's states of o.
func (a *accountLog) parse(o *objLog, state string) (uint64, bool) {
	epoch, n, ok := strings.Cut(state, "-")
	if !ok || epoch != a.epoch || n == "" || len(n) > 20 {
		return 0, false
	}
	v, err := strconv.ParseUint(n, 10, 64)
	if err != nil || strconv.FormatUint(v, 10) != n || v > o.seq || v < o.floor {
		return 0, false
	}
	return v, true
}

// Changes is what changed of one type since a state (RFC 8620 section 5.2).
type Changes struct {
	NewState                    string
	HasMore                     bool
	Created, Updated, Destroyed []string
}

// since collapses o's records after the state into created, updated and destroyed ids: an id made and removed
// since is left out, one removed and made again is updated. At most max ids are told; then NewState is the state
// after the last record told and HasMore is set.
func (a *accountLog) since(o *objLog, state string, max int) (Changes, error) {
	from, ok := a.parse(o, state)
	if !ok {
		return Changes{}, ErrStateUnknown
	}
	type seen struct{ first, last uint8 }
	ids := map[string]*seen{}
	var order []string
	out := Changes{Created: []string{}, Updated: []string{}, Destroyed: []string{}}
	upTo := from
	for _, r := range o.recs {
		if r.seq <= from {
			continue
		}
		if e, ok := ids[r.id]; ok {
			e.last = r.kind
		} else {
			if len(order) >= max {
				out.HasMore = true
				break
			}
			ids[r.id] = &seen{first: r.kind, last: r.kind}
			order = append(order, r.id)
		}
		upTo = r.seq
	}
	for _, id := range order {
		e := ids[id]
		switch {
		case e.first == recCreated && e.last == recDestroyed:
		case e.first == recCreated:
			out.Created = append(out.Created, id)
		case e.last == recDestroyed:
			out.Destroyed = append(out.Destroyed, id)
		default:
			out.Updated = append(out.Updated, id)
		}
	}
	out.NewState = a.epoch + "-" + strconv.FormatUint(upTo, 10)
	return out, nil
}

// States are the account's current states of its calendars and of its events.
func (s *Storage) States(mb store.Mailbox) (cals, events string) {
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	return a.state(&a.cals), a.state(&a.events)
}

// CommentState is the account's current state of the comments on its todos.
func (s *Storage) CommentState(mb store.Mailbox) string {
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	return a.state(&a.comments)
}

// CalendarChanges, EventChanges and CommentChanges tell what changed since a state, at most max ids (max at least 1).
func (s *Storage) CalendarChanges(mb store.Mailbox, state string, max int) (Changes, error) {
	return s.objChanges(mb, state, max, func(a *accountLog) *objLog { return &a.cals })
}

func (s *Storage) EventChanges(mb store.Mailbox, state string, max int) (Changes, error) {
	return s.objChanges(mb, state, max, func(a *accountLog) *objLog { return &a.events })
}

func (s *Storage) CommentChanges(mb store.Mailbox, state string, max int) (Changes, error) {
	return s.objChanges(mb, state, max, func(a *accountLog) *objLog { return &a.comments })
}

func (s *Storage) objChanges(mb store.Mailbox, state string, max int, of func(*accountLog) *objLog) (Changes, error) {
	if max < 1 {
		return Changes{}, errors.New("caldav: max must be at least 1")
	}
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	return a.since(of(a), state, max)
}

// newEventID draws an event's JMAP id: "ev" and 128 random bits in hex.
func newEventID() string { return "ev" + newBlobID() }

// validEventID is the form of an event id: "ev" and 32 lower-case hex digits.
func validEventID(id string) bool {
	return len(id) == 34 && strings.HasPrefix(id, "ev") && store.ValidBlobID(id[2:])
}

// EventObjectID is the JMAP id of an object of a calendar: the one kept in its index, or for an object from before
// M7.9 one made from the calendar's id and the object's name, so it stays the same until the object is removed.
func EventObjectID(cal, name string, o *Object) string {
	if o != nil && o.ID != "" {
		return o.ID
	}
	sum := sha256.Sum256([]byte("mailkern event id\x00" + cal + "\x00" + name))
	return "ev" + hex.EncodeToString(sum[:16])
}

// isEvent tells whether an object of a calendar is a JMAP CalendarEvent: a VEVENT outside the scheduling inbox.
func isEvent(calID string, o *Object) bool { return o != nil && calID != inboxID && o.Comp == "VEVENT" }

// logStored logs an object written over old (nil when it is new) under its id.
func (s *Storage) logStored(mb store.Mailbox, calID string, old, o *Object) {
	switch was, is := isEvent(calID, old), isEvent(calID, o); {
	case is && was:
		s.changed(mb, change{eventsUpdated: []string{o.ID}})
	case is:
		s.changed(mb, change{eventsCreated: []string{o.ID}})
	case was:
		s.changed(mb, change{eventsDestroyed: []string{old.ID}})
	case old != nil && old.Comp == "VTODO" || o != nil && o.Comp == "VTODO":
		s.touched(mb)
	}
}

// eventIDs are the ids of a calendar index's events.
func eventIDs(calID string, idx *objectIndex) []string {
	var ids []string
	for name, o := range idx.Objects {
		if isEvent(calID, o) {
			ids = append(ids, EventObjectID(calID, name, o))
		}
	}
	return ids
}
