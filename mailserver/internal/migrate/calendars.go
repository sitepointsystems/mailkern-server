// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The calendars of an import (#1697 S3b): a source that holds calendars as well as mail (Microsoft 365) lists each
// calendar's events, and hands an event over as one iCalendar object (a whole series is one event). The engine puts
// them, after the mail and the contacts, into the mailbox's calendars: the source's default calendar into the
// account's own, any other into the calendar of its name, made when there is none. It is read only at the source,
// restart-safe and caught up like the contacts: an event the source changed replaces the object it made before, one
// it did not change is neither fetched nor written again, and nothing the source deleted is deleted here. Nothing is
// sent to an organizer or attendee (caldav.Server.Import).
//
// What is not stored, or not whole, is counted by a name the report shows: the events left out by their reason, what
// the stored ones lost, and the source's calendars that were not read.

// CalendarEvent is one event of a calendar's listing: a single event or a whole series.
type CalendarEvent struct {
	// ID is the source's id of the event, which must not change while the event lives there.
	ID string
	// Version tells one version of the event from another, so one that did not change is not fetched again; "" when
	// the source cannot tell, and the event is then fetched each time it is listed.
	Version string
}

// EventObject is one event as the source converted it.
type EventObject struct {
	// Data is the iCalendar object, the same bytes for the same event; nil when the source could not convert it,
	// and Reason then says why, in one word of the source's.
	Data   []byte
	Reason string
	// Lost counts what the object leaves out or does not keep exactly, by the source's names.
	Lost map[string]int
}

// EventPage is one part of a calendar's listing.
type EventPage struct {
	Events []CalendarEvent
	// Next and Done are a Page's, but Next may be "" on the last page: the calendar is then listed from the start by
	// every run.
	Next string
	Done bool
}

// SourceCalendar is one calendar at the source.
type SourceCalendar struct {
	// ID is the source's id of the calendar; Name the name of the calendar it goes into.
	ID, Name string
	// Default is the source account's default calendar, which goes into the mailbox's.
	Default bool
}

// SourceCalendars are the calendars of a source.
type SourceCalendars struct {
	Calendars []SourceCalendar
	// Shared is how many more there are that belong to other people: they are not brought, only counted.
	Shared int
}

// CalendarSource is a Source that holds calendars too.
type CalendarSource interface {
	// Calendars lists the calendars of the source account's own, the default one first.
	Calendars(ctx context.Context) (SourceCalendars, error)
	// Events lists a calendar's events from cursor on ("" from the start), then what changed since.
	Events(ctx context.Context, cal SourceCalendar, cursor string) (EventPage, error)
	// Event hands over one listed event. It is called from several goroutines at once. A Permanent error is an event
	// that is gone; a Refused one an event the source fails to give.
	Event(ctx context.Context, cal SourceCalendar, e CalendarEvent) (EventObject, error)
}

const (
	// MaxSourceCalendars is the most calendars an import reads; a mailbox holds at most this many.
	MaxSourceCalendars = 50
	// eventBatch is how many events are fetched, stored and put in the ledger at a time.
	eventBatch = 50
	// eventFetches is how many events are fetched at once.
	eventFetches = 4
	// maxRefusedEvents is how many events the source may fail to give in one run before it is the source that fails.
	maxRefusedEvents = 5
	// maxCalendarName bounds a calendar's name, in characters.
	maxCalendarName = 200
	// maxReason bounds a reason or a loss, a word of the source's.
	maxReason = 64
	// maxLosses bounds the kinds of loss kept for one event.
	maxLosses = 32
)

// Calendar is one calendar of a mailbox that takes events.
type Calendar struct {
	ID, Name string
	// Default is the account's own calendar.
	Default bool
}

// The outcomes of one object a Calendars stores. Any but EventStored leaves the event out and is counted by its name.
const (
	EventStored           = "stored"             // made, replaced, or the same as it was
	EventInvalid          = "invalid"            // not an object a calendar keeps
	EventTooLarge         = "too_large"          // larger than an object may be
	EventTooManyAttendees = "too_many_attendees" // more attendees than a meeting may have
	EventElsewhere        = "elsewhere"          // its UID is in another calendar of the account
	EventFull             = "full"               // the calendar or the account is full
)

// Reasons of the engine's own.
const (
	// eventNotGiven is an event the source failed to give; every run tries it again.
	eventNotGiven = "not_given"
	// calendarsShared and calendarsNoRoom name the source's calendars that are not brought: other people's, and
	// those beyond what a mailbox holds.
	calendarsShared = "shared"
	calendarsNoRoom = "no_room"
)

// Errors of a Calendars.
var (
	// ErrNoCalendar is a calendar that is not there (any more).
	ErrNoCalendar = errors.New("migrate: no such calendar")
	// ErrTooManyCalendars is a mailbox with as many calendars as it may have.
	ErrTooManyCalendars = errors.New("migrate: the mailbox has as many calendars as it may")
)

// Calendars are the mailbox's calendars, where an import puts the events (package calendars, over caldav.Server).
type Calendars interface {
	Calendars(mb store.Mailbox) ([]Calendar, error)
	CreateCalendar(mb store.Mailbox, name string) (string, error)
	// PutEvents stores objects in a calendar, each replacing the object of its UID there, and sends nothing: one
	// outcome an object, in order. address is the mailbox's address, which tells the meetings it organizes from those
	// it attends; "" when not known. A calendar that is not there is ErrNoCalendar.
	PutEvents(mb store.Mailbox, address, calendar string, objects [][]byte) ([]string, error)
}

// CalendarCounts are the counts of an import's calendars, from its ledger.
type CalendarCounts struct {
	// Imported events are in the calendars, a series as one; LeftOut are not, and Reasons says why by name.
	Imported, LeftOut int64
	Reasons           map[string]int64
	// Lost is what the imported events lost, by name; Skipped the source's calendars not brought, by reason.
	Lost, Skipped map[string]int64
}

// SetCalendars gives the engine the calendars a job with Calendar puts its events in. It is set before the first run;
// without it such a job counts an error and leaves the events for a later run.
func (e *Engine) SetCalendars(c Calendars) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cals = c
}

func (e *Engine) calendars() Calendars {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cals
}

// SetCalendars is the engine's.
func (r *Runner) SetCalendars(c Calendars) { r.engine.SetCalendars(c) }

// calendarRun is what one run knows while it reads the calendars.
type calendarRun struct {
	src     CalendarSource
	store   Calendars
	led     *calendarLedger
	live    map[string]bool // the mailbox's calendars
	full    map[string]bool // those that took no more in this run
	refused int             // events the source failed to give
}

// calendars imports the source's calendars, after the mail and the contacts. A source that cannot be read stops the
// run; a calendar that cannot be written is counted and tried again by the next run.
func (r *run) calendars(ctx context.Context) error {
	src, ok := r.job.Source.(CalendarSource)
	if !ok {
		r.fail("the source holds no calendars", nil)
		return nil
	}
	cals := r.e.calendars()
	if cals == nil {
		r.fail("the calendars cannot be used now", nil)
		return nil
	}
	if r.eled == nil {
		led, err := openCalendarLedger(r.e.store, r.job.Mailbox, r.job.Origin)
		if err != nil {
			return err
		}
		r.eled = led
	}
	c := &calendarRun{src: src, store: cals, led: r.eled, live: map[string]bool{}, full: map[string]bool{}}
	list, err := src.Calendars(ctx)
	if err != nil {
		return fmt.Errorf("migrate: the calendars: %w", err)
	}
	noRoom := 0
	if n := len(list.Calendars) - MaxSourceCalendars; n > 0 {
		noRoom, list.Calendars = n, list.Calendars[:MaxSourceCalendars]
	}
	for _, sc := range list.Calendars {
		if sc.ID == "" || len(sc.ID) > MaxSourceID {
			r.fail("the source listed a calendar without a usable id", nil)
			continue
		}
		err := r.calendar(ctx, c, sc)
		if errors.Is(err, ErrTooManyCalendars) {
			noRoom++
			continue
		}
		if err != nil {
			return err
		}
		if !r.report(ctx) {
			return errStop
		}
	}
	if noRoom > 0 {
		r.p.LastError = "the source has more calendars than the mailbox takes"
	}
	if err := c.led.skipped(calendarsNoRoom, noRoom); err != nil {
		return err
	}
	return c.led.skipped(calendarsShared, list.Shared)
}

// calendar reads one calendar's listing from its cursor into the mailbox's calendar. The cursor stays where it is
// while an event of the page is left for a later run, which then lists it again.
func (r *run) calendar(ctx context.Context, c *calendarRun, sc SourceCalendar) error {
	target, err := r.placeCalendar(c, sc)
	if errors.Is(err, ErrTooManyCalendars) {
		return err
	}
	if err != nil {
		r.fail("a calendar could not be made", err)
		return nil
	}
	cursor := c.led.cursorOf(sc.ID)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := c.src.Events(ctx, sc, cursor)
		if err != nil {
			return fmt.Errorf("migrate: a calendar's listing: %w", err)
		}
		if len(page.Next) > MaxCursor {
			r.fail("the source's listing went wrong", errors.New("a cursor longer than allowed"))
			return nil
		}
		var todo []CalendarEvent
		for _, e := range page.Events {
			if e.ID == "" || len(e.ID) > MaxSourceID {
				r.fail("the source listed an event without a usable id", nil)
				continue
			}
			if !c.led.has(r.eventKey(e.ID), versionSum(e.Version)) {
				todo = append(todo, e)
			}
		}
		clean := true
		for batch := range slices.Chunk(todo, eventBatch) {
			took, err := r.events(ctx, c, sc, target, batch)
			if err != nil {
				return err
			}
			clean = clean && took
			if !r.report(ctx) {
				return errStop
			}
		}
		if !clean {
			return nil
		}
		if page.Next != "" {
			if err := c.led.readTo(sc.ID, page.Next); err != nil {
				return err
			}
		}
		if page.Done {
			return nil
		}
		if page.Next == "" || page.Next == cursor {
			r.fail("the source's listing went wrong", errors.New("a listing that does not move on"))
			return nil
		}
		cursor = page.Next
	}
}

// eventItem is one event of a batch on its way into a calendar.
type eventItem struct {
	event CalendarEvent
	entry calendarEntry // its line in the ledger
	dest  string        // the calendar it goes into
	obj   EventObject
	err   error
}

// leave makes the item's line one of an event left out. again has the next run try it again, whatever its version.
func (it *eventItem) leave(reason string, again bool) calendarEntry {
	e := calendarEntry{X: it.entry.M, W: reason, R: it.entry.R, I: it.entry.I}
	if again {
		e.R = ""
	}
	return e
}

// events fetches a batch of events and stores them. An event brought before goes where it was put then, though the
// source has it in another calendar now: one UID is one event in the whole account. took is false when an event is
// left for a later run.
func (r *run) events(ctx context.Context, c *calendarRun, sc SourceCalendar, target string, batch []CalendarEvent) (took bool, err error) {
	took = true
	var lines []calendarEntry
	var items []*eventItem
	for _, e := range batch {
		it := &eventItem{event: e, entry: calendarEntry{M: r.eventKey(e.ID), R: versionSum(e.Version)}, dest: target}
		if was := c.led.calendarOf(it.entry.M); was != "" && c.live[was] {
			it.dest, it.entry.I = was, was
		}
		if c.full[it.dest] && it.entry.I == "" { // a new one: not fetched for nothing
			lines = append(lines, it.leave(EventFull, true))
			took = false
			continue
		}
		items = append(items, it)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, eventFetches)
	for _, it := range items {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			it.obj, it.err = c.src.Event(ctx, sc, it.event)
		}()
	}
	wg.Wait()

	put := map[string][]*eventItem{}
	var order []string
	for _, it := range items {
		var gone Permanent
		switch {
		case it.err == nil:
		case ctx.Err() != nil:
			return false, ctx.Err()
		case fatalReason(it.err) != "":
			return false, it.err
		case errors.As(it.err, &gone) && gone.Permanent():
			continue // deleted at the source since it was listed: what is here stays
		case isRefused(it.err):
			if c.refused++; c.refused > maxRefusedEvents {
				return false, fmt.Errorf("migrate: events: %w", it.err)
			}
			r.p.LastError = "the source could not give an event"
			lines = append(lines, it.leave(eventNotGiven, true))
			took = false
			continue
		default:
			return false, fmt.Errorf("migrate: an event: %w", it.err)
		}
		if it.obj.Data == nil {
			r.p.LastError = "an event could not be converted"
			reason := it.obj.Reason
			if !usableWord(reason) {
				reason = EventInvalid
			}
			lines = append(lines, it.leave(reason, false))
			continue
		}
		it.entry.H, it.entry.L = shortSum("event\x00", it.obj.Data), usableLosses(it.obj.Lost)
		if it.entry.I != "" && c.led.sumOf(it.entry.M) == it.entry.H {
			lines = append(lines, it.entry) // a new version at the source, the same event here: not written over
			continue
		}
		if put[it.dest] == nil {
			order = append(order, it.dest)
		}
		put[it.dest] = append(put[it.dest], it)
	}
	for _, dest := range order {
		its := put[dest]
		objects := make([][]byte, len(its))
		for i, it := range its {
			objects[i] = it.obj.Data
		}
		outcomes, err := c.store.PutEvents(r.job.Mailbox, r.job.Account, dest, objects)
		if err != nil || len(outcomes) != len(its) {
			r.fail("events could not be written", err)
			took = false
			continue
		}
		for i, it := range its {
			switch o := outcomes[i]; o {
			case EventStored:
				it.entry.I = dest
				lines = append(lines, it.entry)
			case EventFull:
				r.p.LastError = "a calendar is full"
				c.full[dest] = true
				lines = append(lines, it.leave(o, true))
				took = false
			case EventElsewhere:
				r.p.LastError = "an event is in another calendar of the mailbox already"
				lines = append(lines, it.leave(o, false))
			default:
				r.p.LastError = "an event is not one a calendar keeps"
				if !usableWord(o) {
					o = EventInvalid
				}
				lines = append(lines, it.leave(o, false))
			}
		}
	}
	return took, c.led.write(lines)
}

// placeCalendar is the calendar a source calendar goes into: the one an earlier run put it in, while it is there; else
// the account's own for the source's default one, and the calendar of its name for any other, made when the mailbox has
// none.
func (r *run) placeCalendar(c *calendarRun, sc SourceCalendar) (string, error) {
	mb := r.job.Mailbox
	list, err := c.store.Calendars(mb)
	if err != nil {
		return "", err
	}
	clear(c.live)
	for _, t := range list {
		c.live[t.ID] = true
	}
	if id := c.led.placeOf(sc.ID); id != "" && c.live[id] {
		return id, nil
	}
	name := calendarName(sc.Name)
	id := ""
	for _, t := range list {
		if sc.Default && t.Default || !sc.Default && strings.EqualFold(strings.TrimSpace(t.Name), name) {
			id = t.ID
			break
		}
	}
	if id == "" {
		if id, err = c.store.CreateCalendar(mb, name); err != nil {
			return "", err
		}
		c.live[id] = true
	}
	return id, c.led.place(sc.ID, id)
}

// calendarName is a source calendar's name as a calendar takes it: one line, not empty, not too long.
func calendarName(s string) string {
	s = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, strings.ToValidUTF8(s, "\uFFFD"))
	s = strings.Join(strings.Fields(s), " ")
	if c := []rune(s); len(c) > maxCalendarName {
		s = strings.TrimSpace(string(c[:maxCalendarName]))
	}
	if s == "" {
		return "Calendar"
	}
	return s
}

// eventKey is an event's key in the ledger: the source's id does not go in it.
func (r *run) eventKey(id string) string {
	return blobID(r.job.Mailbox, r.job.Origin, "event\x00"+id)
}

func shortSum(kind string, data []byte) string {
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// versionSum is a version as the ledger keeps it, "" for none.
func versionSum(v string) string {
	if v == "" {
		return ""
	}
	return shortSum("version\x00", []byte(v))
}

// usableWord tells whether s can be a reason: lower case letters, digits and "_".
func usableWord(s string) bool {
	if s == "" || len(s) > maxReason {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// maxLossCount bounds one loss of one event.
const maxLossCount = 1 << 30

// usableLosses are the losses the ledger keeps: named by a word, above 0.
func usableLosses(lost map[string]int) map[string]int {
	var out map[string]int
	for _, k := range slices.Sorted(maps.Keys(lost)) {
		if n := lost[k]; usableWord(k) && n > 0 && len(out) < maxLosses {
			if out == nil {
				out = map[string]int{}
			}
			out[k] = min(n, maxLossCount)
		}
	}
	return out
}

// The calendars' ledger: one per mailbox and origin, beside the mail's and the contacts', in its own lines. The notes
// have a ledger of their own with the same lines (notes.go).
//
//	{"b":"<source calendar>","i":"<calendar>"}   a source calendar goes into this calendar
//	{"c":"<source calendar>","v":"<cursor>"}     a source calendar's listing is read up to the cursor
//	{"s":"<reason>","n":<count>}                 so many of the source's calendars are not brought, for this reason
//	{"m":"<event>","i":"<calendar>","r":"<version>","h":"<sum>","l":{"<loss>":<count>}}
//	                                             an event is in the calendar, as this version of the source's and with
//	                                             these bytes; l is what it lost, if anything
//	{"x":"<event>","w":"<reason>","r":"<version>","i":"<calendar>"}
//	                                             this version of an event is left out; i is where an earlier one is
//
// An event is eventKey, a version versionSum, a sum shortSum. Without r the event is fetched again whenever it is
// listed. The last line of an event is the one that counts.
type calendarEntry struct {
	B string         `json:"b,omitempty"`
	C string         `json:"c,omitempty"`
	V string         `json:"v,omitempty"`
	S string         `json:"s,omitempty"`
	N int            `json:"n,omitempty"`
	M string         `json:"m,omitempty"`
	X string         `json:"x,omitempty"`
	I string         `json:"i,omitempty"`
	R string         `json:"r,omitempty"`
	H string         `json:"h,omitempty"`
	W string         `json:"w,omitempty"`
	L map[string]int `json:"l,omitempty"`
}

func (e calendarEntry) equal(o calendarEntry) bool {
	return e.B == o.B && e.C == o.C && e.V == o.V && e.S == o.S && e.N == o.N && e.M == o.M && e.X == o.X &&
		e.I == o.I && e.R == o.R && e.H == o.H && e.W == o.W && maps.Equal(e.L, o.L)
}

type calendarLedger struct {
	st  *store.Store
	mb  store.Mailbox
	key string

	mu     sync.Mutex
	placed map[string]string // source calendar: calendar
	cursor map[string]string
	skip   map[string]int
	event  map[string]calendarEntry // by eventKey: its last line
}

func calendarLedgerKey(mb store.Mailbox, origin string) string {
	return ledgerKey(mb, origin+"\x00calendars")
}

func openCalendarLedger(st *store.Store, mb store.Mailbox, origin string) (*calendarLedger, error) {
	return openItemLedger(st, mb, calendarLedgerKey(mb, origin), "calendars")
}

// openItemLedger opens a ledger of these lines; what names it in an error.
func openItemLedger(st *store.Store, mb store.Mailbox, key, what string) (*calendarLedger, error) {
	l := &calendarLedger{st: st, mb: mb, key: key,
		placed: map[string]string{}, cursor: map[string]string{}, skip: map[string]int{}, event: map[string]calendarEntry{}}
	data, err := st.ReadImportLog(mb, l.key)
	if err != nil {
		return nil, err
	}
	for n := 1; len(data) > 0; n++ {
		line, rest, whole := bytes.Cut(data, []byte("\n"))
		data = rest
		if !whole {
			break // torn by a crash
		}
		var e calendarEntry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil || dec.More() || !l.apply(e) {
			return nil, fmt.Errorf("%w: the %s' line %d", ErrLedgerDamaged, what, n)
		}
	}
	return l, nil
}

func ledgerSum(s string) bool { return len(s) == 32 && store.ValidBlobID(s) }

// apply takes a line in, or answers false for one that is not one.
func (l *calendarLedger) apply(e calendarEntry) bool {
	if len(e.I) > MaxSourceID || e.R != "" && !ledgerSum(e.R) {
		return false
	}
	switch {
	case e.B != "":
		if len(e.B) > MaxSourceID || e.I == "" || !e.equal(calendarEntry{B: e.B, I: e.I}) {
			return false
		}
		l.placed[e.B] = e.I
	case e.C != "":
		if len(e.C) > MaxSourceID || len(e.V) > MaxCursor || !e.equal(calendarEntry{C: e.C, V: e.V}) {
			return false
		}
		l.cursor[e.C] = e.V
	case e.S != "":
		if !usableWord(e.S) || e.N < 0 || !e.equal(calendarEntry{S: e.S, N: e.N}) {
			return false
		}
		l.skip[e.S] = e.N
	case e.M != "":
		if !store.ValidBlobID(e.M) || e.I == "" || !ledgerSum(e.H) || len(e.L) > maxLosses ||
			!e.equal(calendarEntry{M: e.M, I: e.I, R: e.R, H: e.H, L: e.L}) {
			return false
		}
		for k, n := range e.L {
			if !usableWord(k) || n < 1 || n > maxLossCount {
				return false
			}
		}
		l.event[e.M] = e
	case e.X != "":
		if !store.ValidBlobID(e.X) || !usableWord(e.W) || !e.equal(calendarEntry{X: e.X, W: e.W, R: e.R, I: e.I}) {
			return false
		}
		l.event[e.X] = e
	default:
		return false
	}
	return true
}

// write adds the lines that say something new, in one durable write.
func (l *calendarLedger) write(lines []calendarEntry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	var data []byte
	var news []calendarEntry
	for _, e := range lines {
		if was, ok := l.event[e.M+e.X]; ok && was.equal(e) {
			continue
		}
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		data, news = append(append(data, line...), '\n'), append(news, e)
	}
	if len(news) == 0 {
		return nil
	}
	if err := l.st.AppendImportLog(l.mb, l.key, data); err != nil {
		return err
	}
	for _, e := range news {
		l.apply(e)
	}
	return nil
}

func (l *calendarLedger) place(cal, id string) error {
	if l.placeOf(cal) == id {
		return nil
	}
	return l.write([]calendarEntry{{B: cal, I: id}})
}

func (l *calendarLedger) readTo(cal, cursor string) error {
	if l.cursorOf(cal) == cursor {
		return nil
	}
	return l.write([]calendarEntry{{C: cal, V: cursor}})
}

func (l *calendarLedger) skipped(reason string, n int) error {
	l.mu.Lock()
	was := l.skip[reason]
	l.mu.Unlock()
	if was == n || n < 0 {
		return nil
	}
	return l.write([]calendarEntry{{S: reason, N: n}})
}

// has tells whether this version of an event is in its calendar or left out already.
func (l *calendarLedger) has(key, version string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return version != "" && l.event[key].R == version
}

// sumOf is the sum of an event that is in a calendar, "" for any other.
func (l *calendarLedger) sumOf(key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.event[key].H
}

// calendarOf is the calendar an event was put in, "" when it never was.
func (l *calendarLedger) calendarOf(key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.event[key].I
}

func (l *calendarLedger) placeOf(cal string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.placed[cal]
}

func (l *calendarLedger) cursorOf(cal string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cursor[cal]
}

// counts are the ledger's counts, the caller's own to keep.
func (l *calendarLedger) counts() *CalendarCounts {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := &CalendarCounts{Reasons: map[string]int64{}, Lost: map[string]int64{}, Skipped: map[string]int64{}}
	for _, e := range l.event {
		if e.X != "" {
			c.LeftOut++
			c.Reasons[e.W]++
			continue
		}
		c.Imported++
		for k, n := range e.L {
			c.Lost[k] += int64(n)
		}
	}
	for k, n := range l.skip {
		if n > 0 {
			c.Skipped[k] = int64(n)
		}
	}
	return c
}
