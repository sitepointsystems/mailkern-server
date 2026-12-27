// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The changes of todos (docs/TODOS.md). A change is a merge: the fields given are written into the VTODO as it is
// stored and everything else in it stays (alarms, X- properties, other relations, attachments). It is written by the
// same PUT a calendar program makes, with its checks and limits, If-Match the version that was read; when another
// program wrote in between, the merge is made again on what is there now. Nothing is sent to anyone.
//
// The changes of one mailbox's todos made here are one at a time (todoLock), so the rules about subtasks hold
// between them. Completing or deleting a todo with its subtasks is several writes: the subtasks first, then the
// todo, so one cut short is made whole by doing it again.

// Limits of what a change may write.
const (
	MaxTitleBytes       = 1024
	MaxDescriptionBytes = 64 << 10
	MaxTags             = 50
	MaxTagBytes         = 255
	MaxTodoUIDBytes     = 255
	MaxSubtasks         = 200
)

// taskListName is the name of the task list made for the first todo.
const taskListName = "Tasks"

// SubtaskMode says what becomes of the subtasks of a todo that is completed or deleted; "" refuses when it has some.
type SubtaskMode string

const (
	SubtasksComplete SubtaskMode = "complete" // with a completed todo
	SubtasksDestroy  SubtaskMode = "destroy"  // with a deleted todo
	SubtasksLeave    SubtaskMode = "leave"
)

var (
	// ErrTodoRecurring is a change of a repeating todo, which is changed in the program that made it.
	ErrTodoRecurring = errors.New("caldav: a recurring todo is not changed here")
	// ErrOpenSubtasks is a todo completed while subtasks are open, without saying what becomes of them.
	ErrOpenSubtasks = errors.New("caldav: the todo has open subtasks")
	// ErrHasSubtasks is a todo deleted while it has subtasks, without saying what becomes of them.
	ErrHasSubtasks = errors.New("caldav: the todo has subtasks")
	// ErrTooManySubtasks is a parent with as many subtasks as it may have.
	ErrTooManySubtasks = errors.New("caldav: the todo has as many subtasks as it may")

	errBadSubtaskMode = errors.New("caldav: not what may become of subtasks")
	// errVersion is a change whose version is no longer the stored one: told as ErrChanged and not tried again.
	errVersion = errors.New("caldav: the todo changed since it was read")
)

// InvalidTodo is a value that breaks the contract's rules.
type InvalidTodo struct {
	// Property is title, description, priority, due, tags, parent, reminders, uid or text (a comment's).
	Property string
	// TooLong: the value is over its limit and would be right otherwise.
	TooLong bool
}

func (e *InvalidTodo) Error() string { return "caldav: the todo's " + e.Property + " is not valid" }

// TodoPatch is the fields of a change; nil leaves one as it is.
type TodoPatch struct {
	Title       *string
	Description *string // "" removes it
	Priority    *string
	Due         *string // "" removes it
	Tags        *[]string
	Parent      *string // a todo's id; "" makes it a todo without a parent
	Done        *bool
	Reminders   *[]time.Time // all of them; empty for none
	// Subtasks is what becomes of the open subtasks when Done is true: SubtasksComplete or SubtasksLeave.
	Subtasks SubtaskMode
}

// plainText: valid UTF-8 without control characters but the line break and the tab.
func plainText(s string) bool {
	return utf8.ValidString(s) && !hasControl(strings.NewReplacer("\n", "", "\t", "").Replace(s))
}

// keyedMutex is a lock per mailbox.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[store.Mailbox]*sync.Mutex
}

// lock takes the mailbox's lock; the caller calls the function it returns.
func (k *keyedMutex) lock(mb store.Mailbox) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[store.Mailbox]*sync.Mutex{}
	}
	l := k.locks[mb]
	if l == nil {
		l = &sync.Mutex{}
		k.locks[mb] = l
	}
	k.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// changeTodos runs one change of the mailbox's todos on what is stored now, again when another program wrote in
// between (ErrChanged). change returns the id of the todo to give back, "" for none.
func (s *Server) changeTodos(acc Account, change func(set *todoSet) (string, error)) (Todo, error) {
	if !s.take(acc.Mailbox) {
		return Todo{}, ErrBusy
	}
	defer s.release(acc.Mailbox)
	defer s.todoLock.lock(acc.Mailbox)()
	for try := 0; try < 5; try++ {
		set, err := s.loadTodos(acc)
		if err != nil {
			return Todo{}, err
		}
		id, err := change(set)
		switch {
		case errors.Is(err, errVersion):
			return Todo{}, ErrChanged
		case errors.Is(err, ErrChanged):
			continue
		case err != nil || id == "":
			return Todo{}, err
		}
		return s.Todo(acc, id)
	}
	return Todo{}, ErrBusy
}

// CreateTodo makes a todo of the fields p, which must have a title. uid is its UID, or "" to make one; one that
// another object of the account has is a *UIDConflict. It goes into its parent's calendar, or into the mailbox's task
// list: the first calendar for to-dos only, made when there is none.
func (s *Server) CreateTodo(acc Account, uid string, p TodoPatch) (Todo, error) {
	if p.Title == nil {
		return Todo{}, &InvalidTodo{Property: "title"}
	}
	if uid == "" {
		uid = newStoreID()
	} else if len(uid) > MaxTodoUIDBytes || !utf8.ValidString(uid) || hasControl(uid) || strings.TrimSpace(uid) == "" {
		return Todo{}, &InvalidTodo{Property: "uid", TooLong: len(uid) > MaxTodoUIDBytes}
	}
	return s.changeTodos(acc, func(set *todoSet) (string, error) {
		now := s.now()
		stamp := utcText(now)
		m := &ical.Component{Name: "VTODO", Props: []ical.Property{
			{Name: "UID", Value: ical.EscapeText(uid)}, {Name: "DTSTAMP", Value: stamp}, {Name: "CREATED", Value: stamp},
			{Name: "LAST-MODIFIED", Value: stamp}, {Name: "STATUS", Value: "NEEDS-ACTION"},
		}}
		cal := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: "-//Mailkern//Todos//EN"}},
			Children: []*ical.Component{m}}
		cur := todoOf(cal, m)
		if _, err := p.apply(cal, &cur, now); err != nil {
			return "", err
		}
		var parent *Todo
		if p.Parent != nil && *p.Parent != "" {
			var err error
			if parent, err = set.parentFor(nil, *p.Parent); err != nil {
				return "", err
			}
			setParent(m, parent.UID)
		}
		data, err := cal.Encode()
		if err != nil {
			return "", err
		}
		if len(data) > s.cfg.MaxResourceSize {
			return "", ErrTooLarge
		}
		if err := s.uidFreeComp(acc, data, "", "VTODO"); err != nil {
			return "", err
		}
		var to *Calendar
		if parent != nil {
			to, err = s.taskCalendar(acc, parent.entry.Calendar)
		} else {
			to, err = s.taskList(acc)
		}
		if err != nil {
			return "", err
		}
		o, err := s.putObject(acc, to, newBlobID()+".ics", data, "", PutOptions{}, "VTODO")
		if err != nil {
			return "", err
		}
		return o.ID, nil
	})
}

// UpdateTodo changes the fields p of a todo. version, when not empty, is the one it must still have (ErrChanged).
// Fields that have the value the todo was read with are not written, and without any other nothing is.
func (s *Server) UpdateTodo(acc Account, id string, p TodoPatch, version string) (Todo, error) {
	if p.Subtasks != "" && p.Subtasks != SubtasksComplete && p.Subtasks != SubtasksLeave {
		return Todo{}, errBadSubtaskMode
	}
	return s.changeTodos(acc, func(set *todoSet) (string, error) {
		t := set.byID[id]
		if t == nil {
			return "", ErrNotFound
		}
		if version != "" && version != t.Version {
			return "", errVersion
		}
		var parent *Todo
		newParent := p.Parent != nil && *p.Parent != t.Parent
		if newParent && *p.Parent != "" {
			var err error
			if parent, err = set.parentFor(t, *p.Parent); err != nil {
				return "", err
			}
		}
		now := s.now()
		data, err := s.editTodo(acc, t, now, func(cal, m *ical.Component) (bool, error) {
			changed, err := p.apply(cal, t, now)
			if newParent {
				uid := ""
				if parent != nil {
					uid = parent.UID
				}
				setParent(m, uid)
				changed = true
			}
			return changed, err
		})
		if err != nil {
			return "", err
		}
		if data == nil {
			return id, nil
		}
		if t.Recurring {
			return "", ErrTodoRecurring
		}
		if p.Done != nil && *p.Done && !t.Done && t.OpenSubtasks > 0 {
			if p.Subtasks == "" {
				return "", ErrOpenSubtasks
			}
			if p.Subtasks == SubtasksComplete {
				if err := s.completeAll(acc, set.descendants(id), now); err != nil {
					return "", err
				}
			}
		}
		return id, s.putTodo(acc, t, data)
	})
}

// CompleteTodo marks a todo done, its open subtasks as subtasks says. One that is done already stays as it is.
func (s *Server) CompleteTodo(acc Account, id string, subtasks SubtaskMode) (Todo, error) {
	done := true
	return s.UpdateTodo(acc, id, TodoPatch{Done: &done, Subtasks: subtasks}, "")
}

// ReopenTodo marks a todo not done. One that is open stays as it is, and so do its subtasks and its parent.
func (s *Server) ReopenTodo(acc Account, id string) (Todo, error) {
	done := false
	return s.UpdateTodo(acc, id, TodoPatch{Done: &done}, "")
}

// completeAll completes the open ones of todos, or none when one of them is recurring.
func (s *Server) completeAll(acc Account, todos []*Todo, now time.Time) error {
	open := slices.DeleteFunc(slices.Clone(todos), func(t *Todo) bool { return t.Done })
	if slices.ContainsFunc(open, func(t *Todo) bool { return t.Recurring }) {
		return ErrTodoRecurring
	}
	for _, t := range open {
		data, err := s.editTodo(acc, t, now, func(_, m *ical.Component) (bool, error) {
			setDone(m, true, now)
			return true, nil
		})
		if err == nil {
			err = s.putTodo(acc, t, data)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// DeleteTodo removes a todo with its comments, its subtasks as subtasks says: SubtasksDestroy removes them too, at
// every depth, and SubtasksLeave makes each a todo without a parent.
func (s *Server) DeleteTodo(acc Account, id string, subtasks SubtaskMode) error {
	if subtasks != "" && subtasks != SubtasksDestroy && subtasks != SubtasksLeave {
		return errBadSubtaskMode
	}
	_, err := s.changeTodos(acc, func(set *todoSet) (string, error) {
		t := set.byID[id]
		if t == nil {
			return "", ErrNotFound
		}
		if t.Subtasks > 0 && subtasks == "" {
			return "", ErrHasSubtasks
		}
		if subtasks == SubtasksDestroy {
			below := set.descendants(id)
			slices.Reverse(below)
			for _, sub := range below {
				if err := s.removeTodo(acc, sub); err != nil && !errors.Is(err, ErrNotFound) {
					return "", err
				}
			}
		}
		if err := s.removeTodo(acc, t); err != nil {
			return "", err
		}
		if subtasks == SubtasksLeave {
			s.detach(acc, set.children(id))
		}
		return "", nil
	})
	return err
}

// detach takes the parent out of the subtasks of a todo that was removed. Without it they would read the same, as
// their parent is not there, so one that cannot be written now is logged and left.
func (s *Server) detach(acc Account, subtasks []*Todo) {
	for _, t := range subtasks {
		data, err := s.editTodo(acc, t, s.now(), func(_, m *ical.Component) (bool, error) {
			setParent(m, "")
			return true, nil
		})
		if err == nil {
			err = s.putTodo(acc, t, data)
		}
		if err != nil {
			s.log.Info("caldav: a subtask still names its removed parent", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
		}
	}
}

// parentFor is the todo named as the parent of t (nil for a new one), when it may be that.
func (set *todoSet) parentFor(t *Todo, id string) (*Todo, error) {
	p := set.byID[id]
	if p == nil || p.Parent != "" || t != nil && (p == t || t.Subtasks > 0 || set.named(p.UID, t.entry.Calendar) != p) {
		return nil, &InvalidTodo{Property: "parent"}
	}
	if p.Subtasks >= MaxSubtasks {
		return nil, ErrTooManySubtasks
	}
	return p, nil
}

// named is the todo a subtask in the calendar calID means by a UID, by the rule of link.
func (set *todoSet) named(uid, calID string) *Todo {
	var first *Todo
	for _, t := range set.todos {
		if t.UID == uid {
			if t.entry.Calendar == calID {
				return t
			}
			if first == nil {
				first = t
			}
		}
	}
	return first
}

// taskList is the mailbox's task list: the first calendar for to-dos only, made when there is none.
func (s *Server) taskList(acc Account) (*Calendar, error) {
	find := func() (*Calendar, error) {
		defer s.st.lock(acc.Mailbox)()
		cals, err := s.st.calendars(acc.Mailbox)
		if err != nil {
			return nil, err
		}
		for _, c := range cals.Calendars {
			if len(c.Components) == 1 && c.Components[0] == "VTODO" {
				return c, nil
			}
		}
		return nil, nil
	}
	c, err := find()
	if c != nil || err != nil {
		return c, err
	}
	name := taskListName
	e, err := s.CreateTaskList(acc, CalendarProps{DisplayName: &name})
	if err != nil {
		return nil, err
	}
	return s.taskCalendar(acc, e.ID)
}

// editTodo reads a todo's object as it was when the todo was read, lets edit change it and returns it encoded, or nil
// when edit says nothing changed.
func (s *Server) editTodo(acc Account, t *Todo, now time.Time, edit func(cal, m *ical.Component) (bool, error)) ([]byte, error) {
	raw, err := s.ReadTask(acc, &t.entry)
	if errors.Is(err, ErrNotFound) || err == nil && etagOf(raw) != t.Version {
		return nil, ErrChanged // written or removed since the todos were read
	}
	if err != nil {
		return nil, err
	}
	cal, err := ical.Parse(raw)
	if err != nil {
		return nil, err
	}
	m := todoMain(cal)
	if m == nil {
		return nil, errBadStorage
	}
	if changed, err := edit(cal, m); err != nil || !changed {
		return nil, err
	}
	setProp(m, "DTSTAMP", utcText(now))
	setProp(m, "LAST-MODIFIED", utcText(now))
	return cal.Encode()
}

// putTodo stores data as the todo t, which must still be as it was read (ErrChanged).
func (s *Server) putTodo(acc Account, t *Todo, data []byte) error {
	if len(data) > s.cfg.MaxResourceSize {
		return ErrTooLarge
	}
	cal, err := s.taskCalendar(acc, t.entry.Calendar)
	if err != nil {
		return err
	}
	_, err = s.putObject(acc, cal, t.entry.Name, data, t.Version, PutOptions{}, "VTODO")
	return err
}

func (s *Server) removeTodo(acc Account, t *Todo) error {
	cal, err := s.taskCalendar(acc, t.entry.Calendar)
	if err != nil {
		return err
	}
	return s.deleteTask(acc, cal, t.entry.Name, t.Version)
}

// apply writes the fields of the patch that differ from t into its object, but the parent, and tells whether one did.
func (p TodoPatch) apply(cal *ical.Component, t *Todo, now time.Time) (bool, error) {
	m := todoMain(cal)
	changed := false
	if p.Title != nil && (*p.Title != t.Title || t.ID == "") { // a new todo has no id, and needs a title
		switch v := *p.Title; {
		case !utf8.ValidString(v) || hasControl(v) || strings.TrimSpace(v) == "":
			return false, &InvalidTodo{Property: "title"}
		case len(v) > MaxTitleBytes:
			return false, &InvalidTodo{Property: "title", TooLong: true}
		default:
			setProp(m, "SUMMARY", ical.EscapeText(v))
		}
		changed = true
	}
	if p.Description != nil && *p.Description != t.Description {
		switch v := *p.Description; {
		case !plainText(v):
			return false, &InvalidTodo{Property: "description"}
		case len(v) > MaxDescriptionBytes:
			return false, &InvalidTodo{Property: "description", TooLong: true}
		case v == "":
			dropProps(m, "DESCRIPTION")
		default:
			// setProp drops the parameters: an ALTREP would keep the text of before as HTML beside the new one
			setProp(m, "DESCRIPTION", ical.EscapeText(v))
		}
		changed = true
	}
	if p.Priority != nil && *p.Priority != t.Priority {
		n, ok := map[string]string{PriorityHigh: "1", PriorityMedium: "5", PriorityLow: "9", PriorityNone: "0"}[*p.Priority]
		if !ok {
			return false, &InvalidTodo{Property: "priority"}
		}
		setProp(m, "PRIORITY", n)
		changed = true
	}
	rang := remindersOf(cal, m)
	if p.Due != nil && *p.Due != t.Due {
		d, ok := parseDue(*p.Due)
		if !ok {
			return false, &InvalidTodo{Property: "due"}
		}
		setDue(cal, m, d)
		changed = true
	}
	if p.Tags != nil {
		for _, tag := range *p.Tags {
			if !utf8.ValidString(tag) {
				return false, &InvalidTodo{Property: "tags"}
			}
		}
		if tags := normalTags(*p.Tags); !slices.Equal(tags, t.Tags) {
			for _, tag := range tags {
				if hasControl(tag) {
					return false, &InvalidTodo{Property: "tags"}
				}
				if len(tag) > MaxTagBytes {
					return false, &InvalidTodo{Property: "tags", TooLong: true}
				}
			}
			if len(tags) > MaxTags {
				return false, &InvalidTodo{Property: "tags", TooLong: true}
			}
			setTags(m, tags)
			changed = true
		}
	}
	if p.Reminders != nil { // after the deadline, which moves the alarms that are relative to it
		if err := checkReminders(*p.Reminders); err != nil {
			return false, err
		}
		changed = setReminders(cal, m, rang, *p.Reminders) || changed
	}
	if p.Done != nil && *p.Done != t.Done {
		setDone(m, *p.Done, now)
		changed = true
	}
	return changed, nil
}

func utcText(t time.Time) string { return t.UTC().Format("20060102T150405Z") }

// dropProps removes every property of the names.
func dropProps(c *ical.Component, names ...string) {
	c.Props = slices.DeleteFunc(c.Props, func(p ical.Property) bool { return slices.Contains(names, p.Name) })
}

func setTags(m *ical.Component, tags []string) {
	dropProps(m, "CATEGORIES")
	if len(tags) == 0 {
		return
	}
	esc := make([]string, len(tags))
	for i, t := range tags {
		esc[i] = ical.EscapeText(t)
	}
	m.Props = append(m.Props, ical.Property{Name: "CATEGORIES", Value: strings.Join(esc, ",")})
}

func setDone(m *ical.Component, done bool, now time.Time) {
	if done {
		setProp(m, "STATUS", "COMPLETED")
		setProp(m, "COMPLETED", utcText(now))
		setProp(m, "PERCENT-COMPLETE", "100")
		return
	}
	dropProps(m, "COMPLETED", "PERCENT-COMPLETE")
	setProp(m, "STATUS", "NEEDS-ACTION")
}

// setParent makes uid the parent a to-do names, "" for none; its other relations stay.
func setParent(m *ical.Component, uid string) {
	m.Props = slices.DeleteFunc(m.Props, isParentRel)
	if uid != "" {
		m.Props = append(m.Props, ical.Property{Name: "RELATED-TO", Value: ical.EscapeText(uid)})
	}
}

// parseDue reads a deadline a client may write: a date, a moment in UTC with whole seconds, or "" for none.
func parseDue(v string) (todoDue, bool) {
	var d todoDue
	switch len(v) {
	case 0:
		return d, true
	case len("2026-12-14"):
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return d, false
		}
		d = todoDue{kind: dueDate, day: civilDay(t.Unix())}
	default:
		t, err := time.Parse("2006-01-02T15:04:05Z", v)
		if err != nil || t.Nanosecond() != 0 {
			return d, false
		}
		d = todoDue{kind: dueMoment, unix: t.Unix()}
	}
	return d, v[:4] != "0000" && d.String() == v // the one way to write it
}

// setDue writes a deadline. RFC 5545 wants DTSTART and DUE of one type and the start not after the deadline, so the
// start follows it: it gets the deadline's type, one that would be later becomes the deadline, and without a deadline
// one that was equal to it goes too.
func setDue(cal, m *ical.Component, d todoDue) {
	start, before := readDue(cal, m, "DTSTART"), readDue(cal, m, "DUE")
	if d.kind == dueNone {
		dropProps(m, "DUE")
		if start == before {
			dropProps(m, "DTSTART")
		}
		return
	}
	next := start
	switch {
	case start.kind == dueNone:
	case d.kind == dueDate:
		if start.kind != dueDate {
			// the date on the clock the start was written with
			dt, err := m.Prop("DTSTART").DateTime()
			if err == nil {
				next = todoDue{kind: dueDate, day: civilDay(wallOf(dt))}
			}
		}
		if next.day > d.day {
			next = d
		}
	default:
		if start.kind == dueDate {
			next = todoDue{kind: dueMoment, unix: start.day * secondsADay}
		}
		if next.unix > d.unix {
			next = d
		}
	}
	dropProps(m, "DUE", "DURATION")
	if next != start {
		dropProps(m, "DTSTART")
		m.Props = append(m.Props, next.property("DTSTART"))
	}
	m.Props = append(m.Props, d.property("DUE"))
}

// property writes a date or a moment.
func (d todoDue) property(name string) ical.Property {
	if d.kind == dueDate {
		return ical.Property{Name: name, Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE"}}}, Value: time.Unix(d.day*secondsADay, 0).UTC().Format("20060102")}
	}
	return ical.Property{Name: name, Value: utcText(time.Unix(d.unix, 0))}
}
