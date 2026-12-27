// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"cmp"
	"errors"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The todos (docs/TODOS.md, slice T1, work item #1080): a mailbox's to-dos (the VTODO objects of tasks.go) read as
// todos, with tags, subtasks, the views in a person's time zone and the comments beside them. There is no second
// copy: what CalDAV clients and extensions write is what is read here. This file reads; todowrite.go writes and
// todocomments.go keeps the comments.
//
// A call reads the calendars' indexes, then each to-do's file. What a file says is cached by its blob id: a blob is
// never rewritten, so a cached reading is never stale.

// The priorities of a todo.
const (
	PriorityHigh   = "high"
	PriorityMedium = "medium"
	PriorityLow    = "low"
	PriorityNone   = "none"
)

// todoPriorities are the priorities in their order, high first.
var todoPriorities = []string{PriorityHigh, PriorityMedium, PriorityLow, PriorityNone}

// TodoView is a filter computed in the person's time zone.
type TodoView string

// The views (docs/TODOS.md, "The views").
const (
	ViewOpen       TodoView = "open"
	ViewToday      TodoView = "today"
	ViewOverdue    TodoView = "overdue"
	ViewTomorrow   TodoView = "tomorrow"
	ViewComing     TodoView = "coming"
	ViewNoDeadline TodoView = "no_deadline"
	ViewDone       TodoView = "done"
)

// TodoViews are the views, in the order of the contract.
var TodoViews = []TodoView{ViewOpen, ViewToday, ViewOverdue, ViewTomorrow, ViewComing, ViewNoDeadline, ViewDone}

// Limits of the reads.
const (
	// MaxTodosPage is the most todos or comments one list returns.
	MaxTodosPage = 1000
	// MaxTodoQuery is the longest text searched for, in characters.
	MaxTodoQuery = 200
	// maxTodoCache is the most bytes of read to-dos kept in memory, all mailboxes together.
	maxTodoCache = 64 << 20
)

var (
	// ErrBadTimeZone is a time zone that is missing or not an IANA name.
	ErrBadTimeZone = errors.New("caldav: not an IANA time zone")
	// errBadTodoQuery is a filter or a page outside its limits; callers check them first.
	errBadTodoQuery = errors.New("caldav: the todo filter, offset or count is not valid")
	errBadAccount   = errors.New("caldav: the account's ids are not valid")
	// errTodoMoved is a to-do whose file was replaced between the index and its reading.
	errTodoMoved = errors.New("caldav: a to-do was replaced while it was read")
)

// Todo is one to-do as the todo module shows it.
type Todo struct {
	ID          string
	UID         string
	Title       string
	Description string
	Priority    string
	// Due is the deadline: "2026-12-14", "2026-12-14T14:00:00Z", "2026-12-14T14:00:00" (a floating wall time), or
	// "" for none.
	Due  string
	Tags []string
	// Parent is the id of the todo this one is a subtask of, or "".
	Parent    string
	Done      bool
	Completed time.Time // zero when it is not known
	Created   time.Time // zero when it is not known
	Updated   time.Time
	Recurring bool
	// Reminders are the moments it rings at, the earliest first (todoreminders.go).
	Reminders []time.Time

	Subtasks, OpenSubtasks int
	Comments               int
	LastComment            time.Time // zero for none

	// Version changes when the to-do does (its ETag); a comment does not change it.
	Version string

	due       todoDue
	parentUID string
	entry     TaskEntry
}

// todoDue is a read deadline (or start).
type todoDue struct {
	kind dueKind
	// day is the civil day (days since 1970-01-01) of a date; unix the instant of a moment, or the wall clock of a
	// floating time read as UTC.
	day, unix int64
}

type dueKind uint8

const (
	dueNone dueKind = iota
	dueDate
	dueMoment
	dueWall
)

const secondsADay = 24 * 60 * 60

// String is the deadline in the form of the contract.
func (d todoDue) String() string {
	switch d.kind {
	case dueDate:
		return time.Unix(d.day*secondsADay, 0).UTC().Format("2006-01-02")
	case dueMoment:
		return time.Unix(d.unix, 0).UTC().Format("2006-01-02T15:04:05Z")
	case dueWall:
		return time.Unix(d.unix, 0).UTC().Format("2006-01-02T15:04:05")
	}
	return ""
}

// civilDay is the day of a wall clock read as UTC.
func civilDay(wall int64) int64 {
	d := wall / secondsADay
	if wall%secondsADay < 0 {
		d--
	}
	return d
}

// dayIn is the calendar date of an instant in a zone.
func dayIn(loc *time.Location, unix int64) int64 {
	_, off := time.Unix(unix, 0).In(loc).Zone()
	return civilDay(unix + int64(off))
}

// TodoClock is one moment in a person's zone: what "today" is for one call, and so what the views hold.
type TodoClock struct {
	loc   *time.Location
	now   int64
	today int64
}

func newTodoClock(now time.Time, loc *time.Location) TodoClock {
	return TodoClock{loc: loc, now: now.Unix(), today: dayIn(loc, now.Unix())}
}

// TodoClock is the clock of now in a person's zone (TodoZone).
func (s *Server) TodoClock(loc *time.Location) TodoClock { return newTodoClock(s.now(), loc) }

// TodoZone is the zone a call names; only an IANA name is one.
func TodoZone(name string) (*time.Location, error) {
	loc := ical.IANALocation(name)
	if loc == nil || loc.String() != name {
		return nil, ErrBadTimeZone
	}
	return loc, nil
}

// dueDay is the day of a deadline in the clock's zone.
func (c TodoClock) dueDay(d todoDue) int64 {
	switch d.kind {
	case dueMoment:
		return dayIn(c.loc, d.unix)
	case dueWall:
		return civilDay(d.unix)
	}
	return d.day
}

// instant is when a moment or a wall time is, in the clock's zone.
func (c TodoClock) instant(d todoDue) int64 {
	if d.kind == dueWall {
		return ical.LocalToUTC(c.loc, d.unix)
	}
	return d.unix
}

// overdue: an open todo with a date before today, or a moment or wall time that has passed.
func (c TodoClock) overdue(t *Todo) bool {
	switch {
	case t.Done || t.due.kind == dueNone:
		return false
	case t.due.kind == dueDate:
		return t.due.day < c.today
	}
	return c.instant(t.due) < c.now
}

// in tells whether a todo is in a view.
func (c TodoClock) in(v TodoView, t *Todo) bool {
	switch v {
	case ViewDone:
		return t.Done && t.Parent == ""
	case ViewOpen:
		return !t.Done && t.Parent == ""
	case ViewNoDeadline:
		return !t.Done && t.Parent == "" && t.due.kind == dueNone
	case ViewOverdue:
		return c.overdue(t)
	}
	if t.Done || t.due.kind == dueNone {
		return false
	}
	switch d := c.dueDay(t.due); v {
	case ViewToday:
		return d <= c.today
	case ViewTomorrow:
		return d == c.today+1
	case ViewComing:
		return d > c.today+1
	}
	return false
}

// trueLast orders false before true.
func trueLast(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// compare is the order of the views: by deadline (a date as the end of its day, none last), then priority, then
// creation (unknown last), then id.
func (c TodoClock) compare(a, b *Todo) int {
	return cmp.Or(
		c.compareDue(a.due, b.due),
		cmp.Compare(slices.Index(todoPriorities, a.Priority), slices.Index(todoPriorities, b.Priority)),
		trueLast(a.Created.IsZero(), b.Created.IsZero()),
		a.Created.Compare(b.Created),
		strings.Compare(a.ID, b.ID),
	)
}

func (c TodoClock) compareDue(a, b todoDue) int {
	if a.kind == dueNone || b.kind == dueNone {
		return trueLast(a.kind == dueNone, b.kind == dueNone)
	}
	if x := cmp.Or(cmp.Compare(c.dueDay(a), c.dueDay(b)), trueLast(a.kind == dueDate, b.kind == dueDate)); x != 0 || a.kind == dueDate {
		return x
	}
	return cmp.Compare(c.instant(a), c.instant(b))
}

// Compare is the order of a view's todos.
func (c TodoClock) Compare(v TodoView, a, b *Todo) int {
	if v == ViewDone {
		return compareDone(a, b)
	}
	return c.compare(a, b)
}

// TodoSorts are the properties CompareBy orders by.
var TodoSorts = []string{"due", "priority", "created", "updated", "completed", "title"}

// CompareBy orders two todos by one of TodoSorts: priority with high first, the title ignoring case. Descending turns
// the order round, but a todo without the deadline or the time comes last either way.
func (c TodoClock) CompareBy(sort string, descending bool, a, b *Todo) int {
	var none, x int
	times := func(a, b time.Time) (int, int) { return trueLast(a.IsZero(), b.IsZero()), a.Compare(b) }
	switch sort {
	case "due":
		none, x = trueLast(a.due.kind == dueNone, b.due.kind == dueNone), c.compareDue(a.due, b.due)
	case "priority":
		x = cmp.Compare(slices.Index(todoPriorities, a.Priority), slices.Index(todoPriorities, b.Priority))
	case "created":
		none, x = times(a.Created, b.Created)
	case "updated":
		none, x = times(a.Updated, b.Updated)
	case "completed":
		none, x = times(a.Completed, b.Completed)
	case "title":
		x = strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	}
	if none != 0 {
		return none
	}
	if descending {
		return -x
	}
	return x
}

// compareDone is the order of the view "done": the latest completion first, an unknown one last, then id.
func compareDone(a, b *Todo) int {
	return cmp.Or(b.Completed.Compare(a.Completed), strings.Compare(a.ID, b.ID))
}

// TodoFilter says which todos a list holds; all conditions given must match.
type TodoFilter struct {
	View TodoView // "" for any
	Tag  *string
	// Parent is the id whose subtasks are listed; "" for the todos that are not subtasks.
	Parent   *string
	Done     *bool
	Priority string // "" for any
	Text     string // contained in the title, the description or a tag, ignoring case
}

// Valid tells whether the view, the priority and the text are ones a list takes.
func (f TodoFilter) Valid() bool {
	return (f.View == "" || slices.Contains(TodoViews, f.View)) && (f.Priority == "" || slices.Contains(todoPriorities, f.Priority)) &&
		utf8.ValidString(f.Text) && utf8.RuneCountInString(f.Text) <= MaxTodoQuery
}

// Matches tells whether a todo is one the filter lists.
func (c TodoClock) Matches(f TodoFilter, t *Todo) bool {
	switch {
	case f.View != "" && !c.in(f.View, t),
		f.Tag != nil && !slices.Contains(t.Tags, *f.Tag),
		f.Parent != nil && t.Parent != *f.Parent,
		f.Done != nil && t.Done != *f.Done,
		f.Priority != "" && t.Priority != f.Priority,
		f.Text != "" && !t.contains(strings.ToLower(f.Text)):
		return false
	}
	return true
}

// TodoItem is a todo of a list.
type TodoItem struct {
	Todo
	Overdue bool
}

// TodoList is a page of todos.
type TodoList struct {
	Todos []TodoItem
	// Total is how many match; Next the offset of the next page, -1 when there is none.
	Total, Next int
}

// page is the bounds of a page of count items, and the offset of the next one or -1.
func page(count, offset, limit int) (from, to, next int) {
	from = min(offset, count)
	to = from + min(limit, count-from)
	if to < count {
		return from, to, to
	}
	return from, to, -1
}

// Todos lists the todos the filter matches in the order of the views (by completion for the view "done"), from
// offset, at most limit. loc is the person's time zone (TodoZone).
func (s *Server) Todos(acc Account, loc *time.Location, f TodoFilter, offset, limit int) (TodoList, error) {
	if loc == nil {
		return TodoList{}, ErrBadTimeZone
	}
	if !f.Valid() || offset < 0 || limit < 1 || limit > MaxTodosPage {
		return TodoList{}, errBadTodoQuery
	}
	set, err := s.loadTodos(acc)
	if err != nil {
		return TodoList{}, err
	}
	c := s.TodoClock(loc)
	var all []*Todo
	for _, t := range set.todos {
		if c.Matches(f, t) {
			all = append(all, t)
		}
	}
	slices.SortFunc(all, func(a, b *Todo) int { return c.Compare(f.View, a, b) })
	from, to, next := page(len(all), offset, limit)
	out := TodoList{Todos: []TodoItem{}, Total: len(all), Next: next}
	for _, t := range all[from:to] {
		out.Todos = append(out.Todos, TodoItem{Todo: *t, Overdue: c.overdue(t)})
	}
	return out, nil
}

// contains tells whether the title, the description or a tag has the text, given in lower case.
func (t *Todo) contains(lower string) bool {
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), lower) }
	return has(t.Title) || has(t.Description) || slices.ContainsFunc(t.Tags, has)
}

// Todo reads one todo.
func (s *Server) Todo(acc Account, id string) (Todo, error) {
	set, err := s.loadTodos(acc)
	if err != nil {
		return Todo{}, err
	}
	if t := set.byID[id]; t != nil {
		return *t, nil
	}
	return Todo{}, ErrNotFound
}

// TodoCounts is how many todos each view holds.
type TodoCounts struct {
	Open       int `json:"open"`
	Today      int `json:"today"`
	Overdue    int `json:"overdue"`
	Tomorrow   int `json:"tomorrow"`
	Coming     int `json:"coming"`
	NoDeadline int `json:"no_deadline"`
	Done       int `json:"done"`
}

// Of is the count of a view.
func (n *TodoCounts) Of(v TodoView) *int {
	switch v {
	case ViewOpen:
		return &n.Open
	case ViewToday:
		return &n.Today
	case ViewOverdue:
		return &n.Overdue
	case ViewTomorrow:
		return &n.Tomorrow
	case ViewComing:
		return &n.Coming
	case ViewNoDeadline:
		return &n.NoDeadline
	}
	return &n.Done
}

// TodoTag is one tag with its counts.
type TodoTag struct {
	Tag string `json:"tag"`
	TodoCounts
}

// TodoTags is the answer of Server.TodoTags.
type TodoTags struct {
	All  TodoCounts `json:"all"`
	Tags []TodoTag  `json:"tags"`
}

// TodoTags counts the todos of each view, over all and for each tag; every count is the Total that Todos gives for
// it. The tags are in order of name, ignoring case.
func (s *Server) TodoTags(acc Account, loc *time.Location) (TodoTags, error) {
	if loc == nil {
		return TodoTags{}, ErrBadTimeZone
	}
	set, err := s.loadTodos(acc)
	if err != nil {
		return TodoTags{}, err
	}
	return set.tags(s.TodoClock(loc)), nil
}

func (set *todoSet) tags(c TodoClock) TodoTags {
	out := TodoTags{Tags: []TodoTag{}}
	at := map[string]int{}
	for _, t := range set.todos {
		for _, tag := range t.Tags {
			if _, ok := at[tag]; !ok {
				at[tag] = len(out.Tags)
				out.Tags = append(out.Tags, TodoTag{Tag: tag})
			}
		}
		for _, v := range TodoViews {
			if !c.in(v, t) {
				continue
			}
			*out.All.Of(v)++
			for _, tag := range t.Tags {
				*out.Tags[at[tag]].Of(v)++
			}
		}
	}
	slices.SortFunc(out.Tags, func(a, b TodoTag) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Tag), strings.ToLower(b.Tag)), strings.Compare(a.Tag, b.Tag))
	})
	return out
}

// todoSet is every todo of an account at one moment.
type todoSet struct {
	todos []*Todo
	byID  map[string]*Todo
}

// children are the direct subtasks of a todo.
func (set *todoSet) children(id string) []*Todo {
	var out []*Todo
	for _, t := range set.todos {
		if t.Parent == id {
			out = append(out, t)
		}
	}
	return out
}

// descendants are the subtasks of a todo at every depth, the deepest last.
func (set *todoSet) descendants(id string) []*Todo {
	out := set.children(id)
	for i := 0; i < len(out); i++ {
		out = append(out, set.children(out[i].ID)...)
	}
	return out
}

// loadTodos reads the account's todos. A to-do replaced while they are read makes it read them again.
func (s *Server) loadTodos(acc Account) (*todoSet, error) {
	if !acc.Mailbox.Valid() {
		return nil, errBadAccount
	}
	for try := 0; try < 5; try++ {
		set, err := s.tryLoadTodos(acc)
		if !errors.Is(err, errTodoMoved) {
			return set, err
		}
	}
	return nil, ErrBusy
}

// taskSnapshot reads the indexes: the to-dos, their objects by id, and what is known of their comments. Comments of
// a to-do that is gone (a crash between the two writes) are removed here.
func (s *Server) taskSnapshot(mb store.Mailbox) ([]TaskEntry, map[string]*Object, map[string]*commentThread, error) {
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return nil, nil, nil, err
	}
	snap := &Snapshot{}
	objects := map[string]*Object{}
	for _, c := range cals.Calendars {
		idx, err := s.st.index(mb, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			if !isTask(c.ID, o) {
				continue
			}
			if id := EventObjectID(c.ID, name, o); objects[id] == nil {
				snap.addTask(c.ID, name, o)
				objects[id] = o
			}
		}
	}
	comments, err := s.st.commentIndex(mb)
	if err != nil {
		return nil, nil, nil, err
	}
	var gone []string
	for id := range comments.Todos {
		if objects[id] == nil {
			gone = append(gone, id)
		}
	}
	s.st.dropComments(mb, gone)
	for _, id := range gone {
		delete(comments.Todos, id)
	}
	return snap.Tasks, objects, comments.Todos, nil
}

func (s *Server) tryLoadTodos(acc Account) (*todoSet, error) {
	mb := acc.Mailbox
	entries, objects, threads, err := s.taskSnapshot(mb)
	if err != nil {
		return nil, err
	}
	cached := s.todoCache.get(mb)
	fresh := make(map[string]*Todo, len(entries))
	set := &todoSet{byID: make(map[string]*Todo, len(entries))}
	for _, e := range entries {
		o := objects[e.ID]
		read := cached[o.Blob]
		if read == nil {
			read, err = s.readTodo(mb, e.Calendar, o)
			if errors.Is(err, errTodoMoved) {
				return nil, err
			}
			if err != nil {
				s.log.Warn("caldav: a stored to-do could not be read for the todos", "tenant", mb.Tenant, "mailbox", mb.ID, "err", err)
				continue
			}
		}
		fresh[o.Blob] = read
		t := *read // what depends on other to-dos and on the comments is set on a copy
		t.ID, t.Updated, t.Version, t.entry = e.ID, time.Unix(e.Modified, 0).UTC(), e.ETag, e
		if th := threads[e.ID]; th != nil {
			t.Comments, t.LastComment = len(th.IDs), msTime(th.LastCreated)
		}
		set.todos = append(set.todos, &t)
		set.byID[t.ID] = &t
	}
	s.todoCache.put(mb, fresh)
	set.link()
	return set, nil
}

// link sets each todo's parent and counts the subtasks. The parent is the to-do with the UID a subtask names: the
// one in its own calendar when there is one, else the first in another. A parent that is not there, and one that
// would make a todo its own ancestor, is none.
func (set *todoSet) link() {
	type key struct{ cal, uid string }
	here, anywhere := map[key]*Todo{}, map[string]*Todo{}
	for _, t := range set.todos {
		if k := (key{t.entry.Calendar, t.UID}); here[k] == nil {
			here[k] = t
		}
		if anywhere[t.UID] == nil {
			anywhere[t.UID] = t
		}
	}
	parent := map[*Todo]*Todo{}
	for _, t := range set.todos {
		if t.parentUID == "" {
			continue
		}
		p := here[key{t.entry.Calendar, t.parentUID}]
		if p == nil {
			p = anywhere[t.parentUID]
		}
		if p != nil {
			parent[t] = p
		}
	}
	// Each todo has one parent at most, so the walk up from it ends, meets an earlier walk, or enters a loop.
	const onWalk, walked = 1, 2
	state := map[*Todo]int{}
	looped := map[*Todo]bool{}
	for _, t := range set.todos {
		var walk []*Todo
		at := t
		for at != nil && state[at] == 0 {
			state[at] = onWalk
			walk = append(walk, at)
			at = parent[at]
		}
		if at != nil && state[at] == onWalk {
			for _, w := range walk[slices.Index(walk, at):] {
				looped[w] = true
			}
		}
		for _, w := range walk {
			state[w] = walked
		}
	}
	for t, p := range parent {
		if looped[t] {
			continue
		}
		t.Parent = p.ID
		p.Subtasks++
		if !t.Done {
			p.OpenSubtasks++
		}
	}
}

// readTodo reads what a to-do's file says.
func (s *Server) readTodo(mb store.Mailbox, calID string, o *Object) (*Todo, error) {
	cal, err := s.readTodoObject(mb, calID, o)
	if err != nil {
		return nil, err
	}
	m := todoMain(cal)
	if m == nil {
		return nil, errBadStorage
	}
	t := todoOf(cal, m)
	return &t, nil
}

// readTodoObject reads and parses a to-do's file; one replaced since its index was read is errTodoMoved.
func (s *Server) readTodoObject(mb store.Mailbox, calID string, o *Object) (*ical.Component, error) {
	unlock := s.st.lock(mb)
	raw, err := s.st.readObject(mb, calID, o, int64(Ceilings.MaxResourceSize))
	unlock()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errTodoMoved
	}
	if err != nil {
		return nil, err
	}
	return ical.Parse(raw)
}

// todoMain is the object's main VTODO: the one without RECURRENCE-ID, or the first.
func todoMain(cal *ical.Component) *ical.Component {
	all := cal.ChildrenNamed("VTODO")
	for _, c := range all {
		if c.Prop("RECURRENCE-ID") == nil {
			return c
		}
	}
	if len(all) > 0 {
		return all[0]
	}
	return nil
}

// todoOf reads the fields of m, the main VTODO of cal.
func todoOf(cal, m *ical.Component) Todo {
	t := Todo{
		Title:       strings.ReplaceAll(todoText(m, "SUMMARY"), "\n", " "),
		Description: todoText(m, "DESCRIPTION"),
		Priority:    readPriority(m),
		Tags:        readTags(m),
		Created:     utcValue(m, "CREATED"),
		Completed:   utcValue(m, "COMPLETED"),
		Recurring:   m.Prop("RRULE") != nil || m.Prop("RDATE") != nil || m.Prop("RECURRENCE-ID") != nil || len(cal.ChildrenNamed("VTODO")) > 1,
		due:         readDue(cal, m, "DUE"),
		Reminders:   readReminders(cal, m),
	}
	if p := m.Prop("UID"); p != nil {
		t.UID = ical.UnescapeText(p.Value)
	}
	if i := slices.IndexFunc(m.Props, isParentRel); i >= 0 {
		t.parentUID = ical.UnescapeText(m.Props[i].Value)
	}
	t.Due = t.due.String()
	p := m.Prop("STATUS")
	t.Done = !t.Completed.IsZero() || p != nil && strings.EqualFold(p.Value, "COMPLETED")
	return t
}

// todoText is a text property as plain text with \n line breaks.
func todoText(c *ical.Component, name string) string {
	p := c.Prop(name)
	if p == nil {
		return ""
	}
	return cleanText(strings.ReplaceAll(ical.UnescapeText(p.Value), "\r\n", "\n"))
}

func readPriority(c *ical.Component) string {
	p := c.Prop("PRIORITY")
	if p == nil {
		return PriorityNone
	}
	switch n, err := strconv.Atoi(strings.TrimSpace(p.Value)); {
	case err != nil || n < 1 || n > 9:
		return PriorityNone
	case n < 5:
		return PriorityHigh
	case n == 5:
		return PriorityMedium
	}
	return PriorityLow
}

func readTags(c *ical.Component) []string {
	var all []string
	for _, p := range c.PropsNamed("CATEGORIES") {
		for _, t := range ical.SplitText(p.Value) {
			all = append(all, strings.ReplaceAll(cleanText(t), "\n", " "))
		}
	}
	return normalTags(all)
}

// normalTags trims the tags and drops the empty ones and the repeats; never nil.
func normalTags(tags []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, t := range tags {
		if t = strings.TrimSpace(t); t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// utcValue is a UTC date-time property, zero when it is not there or not one.
func utcValue(c *ical.Component, name string) time.Time {
	p := c.Prop(name)
	if p == nil {
		return time.Time{}
	}
	dt, err := p.DateTime()
	if err != nil || !dt.UTC {
		return time.Time{}
	}
	return time.Unix(wallOf(dt), 0).UTC()
}

// wallOf is a date or date-time's wall clock read as UTC.
func wallOf(dt ical.DateTime) int64 {
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, min(dt.Second, 59), 0, time.UTC).Unix()
}

// readDue reads DUE (or DTSTART). A time in a zone that cannot be resolved is a wall time.
func readDue(cal, c *ical.Component, name string) todoDue {
	p := c.Prop(name)
	if p == nil {
		return todoDue{}
	}
	dt, err := p.DateTime()
	if err != nil {
		return todoDue{}
	}
	wall := wallOf(dt)
	switch {
	case dt.DateOnly:
		return todoDue{kind: dueDate, day: civilDay(wall)}
	case dt.UTC:
		return todoDue{kind: dueMoment, unix: wall}
	case dt.TZID != "":
		if t, exact := ical.NewZones(cal, nil).Instant(dt); exact {
			if y := time.Unix(t, 0).UTC().Year(); y >= 1 && y <= 9999 {
				return todoDue{kind: dueMoment, unix: t}
			}
		}
	}
	return todoDue{kind: dueWall, unix: wall}
}

// isParentRel: a RELATED-TO that names a parent (PARENT is the default RELTYPE).
func isParentRel(p ical.Property) bool {
	v, ok := p.Param("RELTYPE")
	return p.Name == "RELATED-TO" && p.Value != "" && (!ok || strings.EqualFold(v, "PARENT"))
}

// todoCache keeps the read to-dos of the mailboxes used last, by blob id, within maxTodoCache bytes.
type todoCache struct {
	mu    sync.Mutex
	accs  map[store.Mailbox]*todoCacheEntry
	bytes int64
	tick  uint64
}

type todoCacheEntry struct {
	todos map[string]*Todo // never changed once it is here
	bytes int64
	used  uint64
}

func (c *todoCache) get(mb store.Mailbox) map[string]*Todo {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.accs[mb]
	if e == nil {
		return nil
	}
	c.tick++
	e.used = c.tick
	return e.todos
}

// put replaces what is kept of a mailbox, then forgets the mailboxes used longest ago until the cache fits.
func (c *todoCache) put(mb store.Mailbox, todos map[string]*Todo) {
	e := &todoCacheEntry{todos: todos}
	for _, t := range todos {
		e.bytes += 512 + int64(len(t.UID)+len(t.Title)+len(t.Description)+len(t.parentUID)+24*len(t.Reminders))
		for _, tag := range t.Tags {
			e.bytes += 16 + int64(len(tag))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accs == nil {
		c.accs = map[store.Mailbox]*todoCacheEntry{}
	}
	if old := c.accs[mb]; old != nil {
		c.bytes -= old.bytes
		delete(c.accs, mb)
	}
	if len(todos) == 0 || e.bytes > maxTodoCache {
		return
	}
	for c.bytes+e.bytes > maxTodoCache {
		var oldest store.Mailbox
		least := uint64(0)
		for k, x := range c.accs {
			if least == 0 || x.used < least {
				oldest, least = k, x.used
			}
		}
		c.bytes -= c.accs[oldest].bytes
		delete(c.accs, oldest)
	}
	c.tick++
	e.used = c.tick
	c.accs[mb] = e
	c.bytes += e.bytes
}
