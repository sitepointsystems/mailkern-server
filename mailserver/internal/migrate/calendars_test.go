// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// calSource is a mailbox with calendars. The default calendar is listed by a cursor (how many changes were read), any
// other whole each time, as Microsoft 365 is.
type calSource struct {
	*fakeSource
	cmu     sync.Mutex
	cals    []SourceCalendar
	shared  int
	log     map[string][]string // calendar: the ids changed, in order
	events  map[string]EventObject
	version map[string]string
	errs    map[string]error // what an event's fetch answers
	fetched []string
	flight  int
	most    int
	failCal bool
}

func newCalSource() *calSource {
	s := &calSource{fakeSource: newFake(), shared: 2, log: map[string][]string{}, events: map[string]EventObject{},
		version: map[string]string{}, errs: map[string]error{}}
	s.folder("AAMk-inbox", "", "Inbox", KindInbox)
	s.add("AAMk-inbox", Message{ID: "in-1"})
	s.cals = []SourceCalendar{{ID: "AAMk-main", Name: "Calendar", Default: true}, {ID: "AAMk-team", Name: "Team"}}
	s.set("AAMk-main", "e-1", "v1", "one")
	s.set("AAMk-main", "e-2", "v1", "two")
	s.set("AAMk-team", "e-3", "v1", "three")
	return s
}

// set makes or changes an event; its object is "<id>:<text>" to the calendars below.
func (s *calSource) set(cal, id, version, text string) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	s.log[cal] = append(s.log[cal], id)
	s.version[id] = version
	s.events[id] = EventObject{Data: []byte(id + ":" + text)}
}

func (s *calSource) Calendars(context.Context) (SourceCalendars, error) {
	if s.failCal {
		return SourceCalendars{}, errors.New("the source cannot be reached")
	}
	return SourceCalendars{Calendars: slices.Clone(s.cals), Shared: s.shared}, nil
}

func (s *calSource) Events(_ context.Context, cal SourceCalendar, cursor string) (EventPage, error) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	from, _ := strconv.Atoi(cursor)
	p := EventPage{Done: true}
	if cal.Default {
		p.Next = strconv.Itoa(len(s.log[cal.ID]))
	}
	seen := map[string]bool{}
	for _, id := range s.log[cal.ID][from:] {
		if !seen[id] {
			seen[id] = true
			p.Events = append(p.Events, CalendarEvent{ID: id, Version: s.version[id]})
		}
	}
	return p, nil
}

func (s *calSource) Event(_ context.Context, _ SourceCalendar, e CalendarEvent) (EventObject, error) {
	s.cmu.Lock()
	s.flight++
	s.most = max(s.most, s.flight)
	s.fetched = append(s.fetched, e.ID)
	obj, err := s.events[e.ID], s.errs[e.ID]
	s.cmu.Unlock()
	defer func() {
		s.cmu.Lock()
		s.flight--
		s.cmu.Unlock()
	}()
	return obj, err
}

// took is what was fetched since it was last asked, sorted.
func (s *calSource) took() []string {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	out := s.fetched
	s.fetched = nil
	slices.Sort(out)
	return out
}

// memCalendars are a mailbox's calendars in memory with caldav's rules: a UID (the text before ":") is in one
// calendar, and a calendar holds max objects.
type memCalendars struct {
	list    []Calendar
	objects map[string]map[string]string // calendar: UID: object
	max     int
	most    int // calendars
	puts    int
	fail    error
	address string
}

func newMemCalendars() *memCalendars {
	return &memCalendars{list: []Calendar{{ID: "own", Name: "My calendar", Default: true}}, objects: map[string]map[string]string{"own": {}}, max: 100, most: 50}
}

func (c *memCalendars) Calendars(store.Mailbox) ([]Calendar, error) { return slices.Clone(c.list), nil }

func (c *memCalendars) CreateCalendar(_ store.Mailbox, name string) (string, error) {
	if len(c.list) >= c.most {
		return "", ErrTooManyCalendars
	}
	id := fmt.Sprintf("made-%d", len(c.list))
	c.list = append(c.list, Calendar{ID: id, Name: name})
	c.objects[id] = map[string]string{}
	return id, nil
}

func (c *memCalendars) PutEvents(_ store.Mailbox, address, calendar string, objects [][]byte) ([]string, error) {
	if c.fail != nil {
		return nil, c.fail
	}
	c.address = address
	in := c.objects[calendar]
	if in == nil {
		return nil, ErrNoCalendar
	}
	out := make([]string, len(objects))
	for i, o := range objects {
		c.puts++
		uid, text, _ := strings.Cut(string(o), ":")
		_, here := in[uid]
		out[i] = EventStored
		for id, other := range c.objects {
			if _, there := other[uid]; there && id != calendar {
				out[i] = EventElsewhere
			}
		}
		if out[i] == EventStored && !here && len(in) >= c.max {
			out[i] = EventFull
		}
		if text == "crowded" {
			out[i] = EventTooManyAttendees
		}
		if out[i] == EventStored {
			in[uid] = text
		}
	}
	return out, nil
}

func (c *memCalendars) remove(id string) {
	c.list = slices.DeleteFunc(c.list, func(x Calendar) bool { return x.ID == id })
	delete(c.objects, id)
}

func calendarJob(src Source) Job {
	j := job(src)
	j.Calendar, j.CatchUp, j.Account = true, true, "person@source.example"
	return j
}

func wantCounts(t *testing.T, got *CalendarCounts, imported int64, reasons map[string]int64) {
	t.Helper()
	if got == nil {
		t.Fatal("no calendar counts")
	}
	left := int64(0)
	for _, n := range reasons {
		left += n
	}
	if got.Imported != imported || got.LeftOut != left || !maps.Equal(got.Reasons, reasons) {
		t.Fatalf("%+v, want %d imported and %v", *got, imported, reasons)
	}
}

// The default calendar goes into the account's own, whatever its name, another into the calendar of its name; a second
// run fetches and writes nothing; other people's calendars are counted.
func TestEventsIntoCalendars(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	cals := newMemCalendars()
	e.SetCalendars(cals)
	src := newCalSource()
	src.events["e-2"] = EventObject{Data: []byte("e-2:two"), Lost: map[string]int{"attachments": 3, "Not a word": 1, "none": 0}}
	p, err := e.Run(ctx, calendarJob(src))
	if err != nil || p.State != StateFinished || p.Messages != 1 {
		t.Fatalf("%v %+v", err, p)
	}
	wantCounts(t, p.Calendar, 3, map[string]int64{})
	if !maps.Equal(p.Calendar.Lost, map[string]int64{"attachments": 3}) || !maps.Equal(p.Calendar.Skipped, map[string]int64{"shared": 2}) {
		t.Errorf("%+v", *p.Calendar)
	}
	if len(cals.list) != 2 || cals.list[1].Name != "Team" || cals.address != "person@source.example" {
		t.Errorf("%+v %q", cals.list, cals.address)
	}
	if !maps.Equal(cals.objects["own"], map[string]string{"e-1": "one", "e-2": "two"}) || !maps.Equal(cals.objects["made-1"], map[string]string{"e-3": "three"}) {
		t.Fatalf("%v", cals.objects)
	}
	if rep.reports[0].Calendar == nil || rep.reports[0].Calendar.Imported != 0 {
		t.Error("the first report has no calendar counts of its own")
	}

	src.took()
	puts := cals.puts
	p, err = e.Run(ctx, calendarJob(src))
	if err != nil || cals.puts != puts || len(src.took()) != 0 {
		t.Fatalf("%v, %d put again", err, cals.puts-puts)
	}
	wantCounts(t, p.Calendar, 3, map[string]int64{})
}

// A changed event replaces its object, also when it moved to another calendar at the source; a new version with the
// same content is fetched but not written over what is here.
func TestEventChanged(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	cals := newMemCalendars()
	e.SetCalendars(cals)
	src := newCalSource()
	if _, err := e.Run(ctx, calendarJob(src)); err != nil {
		t.Fatal(err)
	}
	src.took()
	src.set("AAMk-main", "e-1", "v2", "one, later")
	src.set("AAMk-main", "e-2", "v2", "two")
	src.set("AAMk-main", "e-3", "v2", "three, moved")
	src.log["AAMk-team"] = nil
	cals.objects["own"]["e-2"] = "two, edited here"
	puts := cals.puts
	p, err := e.Run(ctx, calendarJob(src))
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, p.Calendar, 3, map[string]int64{})
	if got := src.took(); !slices.Equal(got, []string{"e-1", "e-2", "e-3"}) || cals.puts != puts+2 {
		t.Errorf("fetched %v, %d put", got, cals.puts-puts)
	}
	if !maps.Equal(cals.objects["own"], map[string]string{"e-1": "one, later", "e-2": "two, edited here"}) || !maps.Equal(cals.objects["made-1"], map[string]string{"e-3": "three, moved"}) {
		t.Fatalf("%v", cals.objects)
	}
}

// What is not stored is counted by its reason: a UID in another calendar, a full calendar, too many attendees, an
// event not converted. Only what may work later is tried again: the full calendar's, once there is room.
func TestEventsLeftOut(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	cals := newMemCalendars()
	e.SetCalendars(cals)
	src := newCalSource()
	cals.list = append(cals.list, Calendar{ID: "old", Name: "Old"})
	cals.objects["old"] = map[string]string{"e-3": "here already"}
	src.set("AAMk-main", "e-4", "v1", "crowded")
	src.set("AAMk-main", "e-5", "v1", "")
	src.events["e-5"] = EventObject{Reason: "malformed"}
	for i := range 220 {
		src.set("AAMk-main", fmt.Sprintf("f-%03d", i), "v1", "many")
	}
	p, err := e.Run(ctx, calendarJob(src))
	if err != nil || p.State != StateFinished {
		t.Fatalf("%v %+v", err, p)
	}
	wantCounts(t, p.Calendar, 100, map[string]int64{EventElsewhere: 1, EventTooManyAttendees: 1, "malformed": 1, EventFull: 122})
	if n := len(src.took()); n != 3*eventBatch+1 {
		t.Errorf("%d events fetched for a full calendar", n)
	}
	if src.most > eventFetches {
		t.Errorf("%d events fetched at once", src.most)
	}

	cals.max = 110
	p, err = e.Run(ctx, calendarJob(src))
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, p.Calendar, 110, map[string]int64{EventElsewhere: 1, EventTooManyAttendees: 1, "malformed": 1, EventFull: 112})
	if got := src.took(); slices.Contains(got, "e-3") || slices.Contains(got, "e-4") || slices.Contains(got, "e-5") || slices.Contains(got, "e-1") {
		t.Errorf("fetched again: %v", got)
	}
	cals.max = 1000
	src.set("AAMk-main", "e-5", "v2", "converted now")
	p, err = e.Run(ctx, calendarJob(src))
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, p.Calendar, 223, map[string]int64{EventElsewhere: 1, EventTooManyAttendees: 1})
}

// An event gone since the listing is passed over; one the source fails to give is counted and brought by a later run;
// a source that fails for many stops the run.
func TestEventsNotGiven(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	cals := newMemCalendars()
	e.SetCalendars(cals)
	src := newCalSource()
	src.errs["e-1"], src.errs["e-2"] = gone{}, refusedErr{}
	p, err := e.Run(ctx, calendarJob(src))
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, p.Calendar, 1, map[string]int64{eventNotGiven: 1})
	delete(src.errs, "e-2")
	if p, err = e.Run(ctx, calendarJob(src)); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, p.Calendar, 2, map[string]int64{})

	for i := range maxRefusedEvents + 1 {
		id := fmt.Sprintf("g-%d", i)
		src.set("AAMk-team", id, "v1", "x")
		src.errs[id] = refusedErr{}
	}
	if _, err = e.Run(ctx, calendarJob(src)); err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("a source that fails: %v", err)
	}
}

// A run that ends between the write and the ledger, or before the cursor, brings everything once; a calendar removed
// here is made again for what comes.
func TestEventsRestart(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	cals := newMemCalendars()
	e.SetCalendars(cals)
	src := newCalSource()
	src.errs["e-3"] = errors.New("the source cannot be reached")
	if _, err := e.Run(ctx, calendarJob(src)); err == nil {
		t.Fatal("no error")
	}
	delete(src.errs, "e-3")
	cals.objects["made-1"]["e-3"] = "three" // written, the ledger not told
	e, _ = newEngine(t, st)
	e.SetCalendars(cals)
	src.took()
	p, err := e.Run(ctx, calendarJob(src))
	if err != nil {
		t.Fatal(err)
	}
	wantCounts(t, p.Calendar, 3, map[string]int64{})
	if got := src.took(); !slices.Equal(got, []string{"e-3"}) {
		t.Errorf("fetched %v", got)
	}

	cals.remove("made-1")
	src.set("AAMk-team", "e-6", "v1", "six")
	if _, err = e.Run(ctx, calendarJob(src)); err != nil {
		t.Fatal(err)
	}
	if len(cals.list) != 2 || !maps.Equal(cals.objects[cals.list[1].ID], map[string]string{"e-6": "six"}) {
		t.Fatalf("%v %v", cals.list, cals.objects)
	}
}

// Calendars beyond what the mailbox takes are counted, the others brought.
func TestTooManyCalendars(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	cals := newMemCalendars()
	cals.most = 2
	e.SetCalendars(cals)
	src := newCalSource()
	for i := range MaxSourceCalendars {
		src.cals = append(src.cals, SourceCalendar{ID: fmt.Sprintf("AAMk-%d", i), Name: fmt.Sprintf("Number %d", i)})
	}
	p, err := e.Run(ctx, calendarJob(src))
	if err != nil || p.State != StateFinished || p.Calendar.Skipped["no_room"] != MaxSourceCalendars {
		t.Fatalf("%v %+v %+v", err, p, p.Calendar)
	}
	wantCounts(t, p.Calendar, 3, map[string]int64{})
}

// A job without Calendar reads none; one without calendars to write to, or whose calendars fail, leaves the events for
// a later run; a source that cannot list them stops the run; a damaged ledger ends the import.
func TestCalendarEdges(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newCalSource()
	p, err := e.Run(ctx, job(src))
	if err != nil || p.Calendar != nil || len(src.took()) != 0 {
		t.Fatalf("%v %+v", err, p)
	}
	if p, err = e.Run(ctx, calendarJob(src)); !errors.Is(err, ErrIncomplete) || p.LastError != "the calendars cannot be used now" {
		t.Fatalf("%v %q", err, p.LastError)
	}
	cals := newMemCalendars()
	e.SetCalendars(cals)
	if p, err = e.Run(ctx, calendarJob(newFake())); !errors.Is(err, ErrIncomplete) || p.LastError != "the source holds no calendars" {
		t.Fatalf("%v %q", err, p.LastError)
	}
	cals.fail = errors.New("the disk is full")
	if _, err = e.Run(ctx, calendarJob(src)); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("a write that fails: %v", err)
	}
	cals.fail = nil
	if p, err = e.Run(ctx, calendarJob(src)); err != nil || p.Calendar.Imported != 3 {
		t.Fatalf("%v %+v", err, p.Calendar)
	}
	src.failCal = true
	if _, err = e.Run(ctx, calendarJob(src)); err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("a listing that fails: %v", err)
	}
	src.failCal = false
	if err := st.AppendImportLog(mb, calendarLedgerKey(mb, origin), []byte("{\"q\":1}\n")); err != nil {
		t.Fatal(err)
	}
	if p, err = e.Run(ctx, calendarJob(src)); err != nil || p.State != StateFailed || p.Reason != ReasonLedgerDamaged {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestCalendarName(t *testing.T) {
	for in, want := range map[string]string{"Team": "Team", " a\r\n b\x00 ": "a b", "": "Calendar", "\t": "Calendar", strings.Repeat("ø", 300): strings.Repeat("ø", maxCalendarName)} {
		if got := calendarName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// The runner hands the queue's Calendar and account to the job, and counts from the ledger when the source cannot open.
func TestRunnerBringsCalendars(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	cals := newMemCalendars()
	e.SetCalendars(cals)
	src := newCalSource()
	queued := Queued{ID: "mim_TEST", Source: "microsoft_365", Mailbox: mb, Account: "person@source.example", Calendar: true}
	r, err := NewRunner(e, &fakeQueue{queued: []Queued{queued}}, func(context.Context, Queued) (Source, error) { return src, nil }, quiet())
	if err != nil {
		t.Fatal(err)
	}
	r.Tick(ctx)
	r.Wait()
	if p := rep.last(); p.State != StateFinished || p.Calendar == nil || p.Calendar.Imported != 3 || cals.address != "person@source.example" {
		t.Fatalf("%+v %+v", p, p.Calendar)
	}
	if p := e.counted(mb, Origin(queued), queued); p.Calendar == nil || p.Calendar.Imported != 3 || p.Contacts != nil {
		t.Fatalf("%+v", p)
	}
}

func FuzzCalendarLedger(f *testing.F) {
	k := strings.Repeat("ab", 16)
	f.Add([]byte(`{"b":"f","i":"cal"}` + "\n" + `{"c":"f","v":"next"}` + "\n" + `{"s":"shared","n":2}` + "\n" + `{"m":"` + k + `","i":"cal","r":"` + k + `","h":"` + k + `","l":{"attachments":2}}` + "\n" + `{"x":"` + k + `","w":"full"}` + "\n"))
	f.Add([]byte(`{"m":"` + k + `","x":"` + k + `","h":"` + k + `"}` + "\n" + `{"s":"shared","n":-1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		st := newStore(t)
		if err := st.AppendImportLog(mb, calendarLedgerKey(mb, origin), append(data, '\n')); err != nil {
			return
		}
		l, err := openCalendarLedger(st, mb, origin)
		if err != nil {
			if !errors.Is(err, ErrLedgerDamaged) {
				t.Fatal(err)
			}
			return
		}
		if c := l.counts(); c.Imported+c.LeftOut != int64(len(l.event)) {
			t.Fatalf("%+v", c)
		}
	})
}
