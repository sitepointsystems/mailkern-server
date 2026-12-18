// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"net/http"
	"slices"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The to-dos of the calendars, for an extension's tasks (work item #781): the VTODO objects
// a CalDAV client such as the iPhone's Reminders keeps, read and written here on the same storage CalDAV serves, so a
// task changed on a phone through an extension is the to-do CalDAV clients see, and the other way round.
//
//   - A to-do is a VTODO object of a calendar (not of the scheduling inbox). Its id is drawn when the object is made
//     and kept when it is replaced, as an event's is (Object.ID, EventObjectID).
//   - A write is the same PUT a CalDAV client makes (putObject), with the same checks, limits and UID rule, and sends
//     nothing: a to-do with attendees is not scheduled from here. A destroy is the DELETE, the same way.
//   - A task list made through an extension is a calendar that takes VTODO only.

// ErrNoTasks is a calendar that does not take to-dos (VTODO).
var ErrNoTasks = errors.New("caldav: the calendar does not take to-dos")

// TaskEntry is one to-do of a Snapshot.
type TaskEntry struct {
	ID       string // stable id
	Calendar string // the calendar's store id
	Name     string // the resource name
	UID      string
	ETag     string
	Size     int64
	Modified int64
}

// isTask tells whether an object of a calendar is a to-do: a VTODO outside the scheduling inbox.
func isTask(calID string, o *Object) bool { return o != nil && calID != inboxID && o.Comp == "VTODO" }

// addTask adds a to-do to the snapshot, unless one of its id is there (a move cut short by a crash).
func (snap *Snapshot) addTask(calID, name string, o *Object) {
	id := EventObjectID(calID, name, o)
	if snap.taskByID == nil {
		snap.taskByID = map[string]int{}
	}
	if _, dup := snap.taskByID[id]; dup {
		return
	}
	snap.taskByID[id] = len(snap.Tasks)
	snap.Tasks = append(snap.Tasks, TaskEntry{ID: id, Calendar: calID, Name: name, UID: o.UID, ETag: o.ETag, Size: o.Size, Modified: o.Modified})
}

// Task finds a to-do by its id.
func (snap *Snapshot) Task(id string) *TaskEntry {
	if i, ok := snap.taskByID[id]; ok {
		return &snap.Tasks[i]
	}
	return nil
}

// ReadTask reads a to-do's iCalendar object as stored. A file gone since the snapshot is ErrNotFound.
func (s *Server) ReadTask(acc Account, e *TaskEntry) ([]byte, error) {
	defer s.st.lock(acc.Mailbox)()
	idx, err := s.st.index(acc.Mailbox, e.Calendar, s.cfg.MaxObjects)
	if err != nil {
		return nil, err
	}
	o := idx.Objects[e.Name]
	if !isTask(e.Calendar, o) || EventObjectID(e.Calendar, e.Name, o) != e.ID {
		return nil, ErrNotFound
	}
	return s.st.readObject(acc.Mailbox, e.Calendar, o, int64(Ceilings.MaxResourceSize))
}

// onlyTodos refuses, before anything is written, data that holds an event or a journal entry, or no to-do: the PUT
// would store it, and the to-do would become something else. Data that cannot be read is left to the PUT to refuse.
func onlyTodos(data []byte) error {
	obj, err := ical.Parse(data)
	if err != nil {
		return nil
	}
	if len(obj.ChildrenNamed("VTODO")) == 0 || len(obj.ChildrenNamed("VEVENT")) > 0 || len(obj.ChildrenNamed("VJOURNAL")) > 0 {
		return &Rejected{Condition: "supported-calendar-component"}
	}
	return nil
}

func taskEntry(cal *Calendar, name string, o *Object) TaskEntry {
	return TaskEntry{ID: o.ID, Calendar: cal.ID, Name: name, UID: o.UID, ETag: o.ETag, Size: o.Size, Modified: o.Modified}
}

// CreateTask stores a new to-do in the calendar calID (a store id), which must take to-dos. Its UID must not be
// another object's in the account (*UIDConflict).
func (s *Server) CreateTask(acc Account, calID string, data []byte) (TaskEntry, error) {
	if !s.take(acc.Mailbox) {
		return TaskEntry{}, ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, err := s.taskCalendar(acc, calID)
	if err != nil {
		return TaskEntry{}, err
	}
	if err := onlyTodos(data); err != nil {
		return TaskEntry{}, err
	}
	if err := s.uidFreeComp(acc, data, "", "VTODO"); err != nil {
		return TaskEntry{}, err
	}
	name := newBlobID() + ".ics"
	o, err := s.putObject(acc, cal, name, data, "", PutOptions{}, "VTODO")
	if err != nil {
		return TaskEntry{}, err
	}
	return taskEntry(cal, name, o), nil
}

// UpdateTask replaces the to-do id with data. ifMatch, when not empty, is the ETag it must still have (ErrChanged).
func (s *Server) UpdateTask(acc Account, id string, data []byte, ifMatch string) (TaskEntry, error) {
	if !s.take(acc.Mailbox) {
		return TaskEntry{}, ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, name, o, err := s.findTask(acc, id)
	if err != nil {
		return TaskEntry{}, err
	}
	if ifMatch != "" && ifMatch != o.ETag {
		return TaskEntry{}, ErrChanged
	}
	if err := onlyTodos(data); err != nil {
		return TaskEntry{}, err
	}
	if err := s.uidFreeComp(acc, data, id, "VTODO"); err != nil {
		return TaskEntry{}, err
	}
	no, err := s.putObject(acc, cal, name, data, o.ETag, PutOptions{IfMatch: o.ETag}, "VTODO")
	if err != nil {
		return TaskEntry{}, err
	}
	return taskEntry(cal, name, no), nil
}

// DestroyTask removes the to-do id.
func (s *Server) DestroyTask(acc Account, id string) error {
	if !s.take(acc.Mailbox) {
		return ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, name, o, err := s.findTask(acc, id)
	if err != nil {
		return err
	}
	return s.deleteTask(acc, cal, name, o.ETag)
}

// deleteTask is the DELETE of the to-do name of cal, which must have the ETag etag.
func (s *Server) deleteTask(acc Account, cal *Calendar, name, etag string) error {
	req, err := s.directRequest(http.MethodDelete, objectHref(acc, cal.Name, name), nil, PutOptions{})
	if err != nil {
		return err
	}
	req.Header.Set("If-Match", `"`+etag+`"`)
	rec := &recorder{header: http.Header{}}
	s.deleteObject(rec, req, acc, target{kind: kindObject, account: acc.Mailbox.ID, cal: cal.Name, obj: name})
	return statusError(rec)
}

// CreateTaskList makes a calendar for to-dos only, with the properties p.
func (s *Server) CreateTaskList(acc Account, p CalendarProps) (CalendarEntry, error) {
	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return CalendarEntry{}, err
	}
	if len(cals.Calendars) >= s.cfg.MaxCalendars {
		return CalendarEntry{}, ErrTooManyCalendars
	}
	id := newStoreID()
	cal := &Calendar{ID: id, Name: id, Components: []string{"VTODO"}, Created: s.now().Unix()}
	if err := p.apply(cal); err != nil {
		return CalendarEntry{}, err
	}
	cals.Calendars = append(cals.Calendars, cal)
	if err := s.st.writeCalendars(mb, cals); err != nil {
		return CalendarEntry{}, err
	}
	s.st.changed(mb, change{calsCreated: []string{id}})
	return entryOf(cal, defaultCalendar(cals) == cal, 0), nil
}

// taskCalendar is the account's calendar calID, which must take to-dos.
func (s *Server) taskCalendar(acc Account, calID string) (*Calendar, error) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, err
	}
	for _, c := range cals.Calendars {
		if c.ID == calID {
			if !slices.Contains(c.Components, "VTODO") {
				return nil, ErrNoTasks
			}
			return c, nil
		}
	}
	return nil, ErrNotFound
}

// findTask finds the to-do id in the account's calendars.
func (s *Server) findTask(acc Account, id string) (*Calendar, string, *Object, error) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, "", nil, err
	}
	for _, c := range cals.Calendars {
		idx, err := s.st.index(acc.Mailbox, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, "", nil, err
		}
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			if isTask(c.ID, o) && EventObjectID(c.ID, name, o) == id {
				return c, name, o, nil
			}
		}
	}
	return nil, "", nil, ErrNotFound
}
