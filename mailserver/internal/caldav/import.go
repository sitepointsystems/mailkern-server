// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"os"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Importing a calendar file (M8.6, work item #471): the calendar objects package pimimport cut from it, stored in
// one calendar at once. Each object gets the checks a calendar program's PUT gets (ical.Parse and ical.Validate,
// RFC 4791 section 4.1, the size, attendee, object and account limits), but they are written under one lock with
// one write of the calendar's index, so a file of thousands of events takes seconds, not the minutes a PUT for
// each would. Nothing is sent: an imported invitation or meeting is a copy of what another calendar holds, so no
// organizer or attendee hears of it, and no reply is made.
//
//   - One UID is one event in the whole account (the rule of JMAP for calendars and of RFC 6638 for scheduling
//     objects), so an object whose UID another calendar of the account has is left out (ImportElsewhere).
//   - An object whose UID the calendar has already is left as it is (ImportExisting), or with replace written over
//     (ImportReplaced; ImportUnchanged when it is the same bytes). A second import of the same file therefore adds
//     nothing.
//   - Everything is written or nothing is: a write that fails removes the files it wrote and leaves the index as it
//     was.

// The outcomes of one imported object.
const (
	ImportCreated     = "created"
	ImportReplaced    = "replaced"
	ImportUnchanged   = "unchanged"
	ImportExisting    = "existing"     // its UID is in the calendar already, and replace was not asked for
	ImportElsewhere   = "elsewhere"    // its UID is in another calendar of the account
	ImportInvalid     = "invalid"      // not an object a calendar keeps
	ImportUnsupported = "unsupported"  // a type of component the calendar does not take
	ImportTooLarge    = "too_large"    // larger than CALDAV:max-resource-size
	ImportAttendees   = "too_many_attendees"
	ImportFull        = "full" // the calendar has as many objects as it may, or the account is full
)

// ImportResult is the outcome of one object: one of the Import outcomes, and the event's JMAP id when it was
// stored ("" for a to-do or a journal entry, which are no JMAP events).
type ImportResult struct {
	Outcome string
	Event   string
}

// MaxImportObjects is the most objects one Import takes.
const MaxImportObjects = 20_000

// ErrImportTooLarge is an import of more than MaxImportObjects objects.
var ErrImportTooLarge = errors.New("caldav: more objects than one import takes")

// Import stores objects (one calendar object resource each, as pimimport.SplitCalendar gives them) in the
// calendar calID, "" for the account's default calendar. It returns one result per object, in their order, and
// the store id of the calendar. A storage error stores nothing.
func (s *Server) Import(acc Account, calID string, objects [][]byte, replace bool) (string, []ImportResult, error) {
	if !acc.Mailbox.Valid() {
		return "", nil, errors.New("caldav: the account's ids are not valid")
	}
	if len(objects) > MaxImportObjects {
		return "", nil, ErrImportTooLarge
	}
	if !s.take(acc.Mailbox) {
		return "", nil, ErrBusy
	}
	defer s.release(acc.Mailbox)

	// Reading and checking each object needs no lock: it is most of the work.
	type parsed struct {
		obj  *ical.Component
		info schedInfo
	}
	results := make([]ImportResult, len(objects))
	prep := make([]*parsed, len(objects))
	for i, data := range objects {
		if len(data) > s.cfg.MaxResourceSize {
			results[i].Outcome = ImportTooLarge
			continue
		}
		obj, err := ical.Parse(data)
		if err == nil {
			err = ical.Validate(obj)
		}
		if err != nil {
			results[i].Outcome = ImportInvalid
			continue
		}
		info, err := scheduling(obj, acc)
		if err != nil {
			results[i].Outcome = ImportInvalid
			continue
		}
		if info.role != roleNone && attendeeCount(obj) > s.cfg.MaxAttendees {
			results[i].Outcome = ImportAttendees
			continue
		}
		prep[i] = &parsed{obj: obj, info: info}
	}

	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return "", nil, err
	}
	var cal *Calendar
	if calID == "" {
		cal = defaultCalendar(cals)
	} else {
		for _, c := range cals.Calendars {
			if c.ID == calID {
				cal = c
			}
		}
	}
	if cal == nil {
		return "", nil, ErrNotFound
	}
	idx, err := s.st.index(mb, cal.ID, s.cfg.MaxObjects)
	if err != nil {
		return "", nil, err
	}
	here := map[string]string{} // UID: the object's name in the calendar
	for name, o := range idx.Objects {
		here[o.UID] = name
	}
	elsewhere := map[string]bool{}
	for _, c := range cals.Calendars {
		if c == cal {
			continue
		}
		other, err := s.st.index(mb, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return "", nil, err
		}
		for _, o := range other.Objects {
			elsewhere[o.UID] = true
		}
	}
	used, err := s.usage(mb, cals)
	if err != nil {
		return "", nil, err
	}

	type stored struct {
		name     string
		old, obj *Object
		path     string
		data     []byte
	}
	var written []stored
	undo := func() {
		for _, w := range written {
			_ = os.Remove(w.path)
		}
	}
	now := s.now().Unix()
	for i, data := range objects {
		p := prep[i]
		if p == nil {
			continue
		}
		comp, uid, err := checkResource(p.obj, cal.Components)
		if err != nil {
			var rp *resourceProblem
			if errors.As(err, &rp) && rp.cond == "supported-calendar-component" {
				results[i].Outcome = ImportUnsupported
			} else {
				results[i].Outcome = ImportInvalid
			}
			continue
		}
		if elsewhere[uid] {
			results[i].Outcome = ImportElsewhere
			continue
		}
		name, exists := here[uid]
		var old *Object
		if exists {
			old = idx.Objects[name]
			switch {
			case !replace:
				results[i].Outcome = ImportExisting
				continue
			case old.ETag == etagOf(data):
				results[i].Outcome = ImportUnchanged
				results[i].Event = importedEventID(cal.ID, name, old)
				continue
			}
		} else {
			if len(idx.Objects) >= s.cfg.MaxObjects {
				results[i].Outcome = ImportFull
				continue
			}
			for name == "" || idx.Objects[name] != nil {
				name = newBlobID() + ".ics"
			}
		}
		grow := int64(len(data))
		if old != nil {
			grow -= old.Size
		}
		if used+grow > s.cfg.MaxAccountBytes {
			results[i].Outcome = ImportFull
			continue
		}
		id := ""
		switch {
		case old != nil:
			id = EventObjectID(cal.ID, name, old)
		default:
			id = newEventID()
		}
		stag := ""
		if p.info.role != roleNone {
			stag = newBlobID()
		}
		sp, exact := objectSpan(p.obj, comp)
		o := &Object{Blob: newBlobID(), ETag: etagOf(data), UID: uid, Comp: comp, Size: int64(len(data)), Modified: now, Span: sp, Exact: exact, ScheduleTag: stag, ID: id}
		path, err := s.st.blobPath(mb, cal.ID, o.Blob)
		if err != nil {
			return "", nil, err
		}
		written = append(written, stored{name: name, old: old, obj: o, path: path, data: data})
		idx.Objects[name] = o
		here[uid] = name
		used += grow
		results[i].Outcome = ImportCreated
		if old != nil {
			results[i].Outcome = ImportReplaced
		}
		if isEvent(cal.ID, o) {
			results[i].Event = o.ID
		}
	}
	if len(written) == 0 {
		return cal.ID, results, nil
	}
	// The files are written by several writers at once: each is fsynced, and the waits overlap.
	err = writeAll(len(written), func(i int) error { return s.st.writeFile(written[i].path, written[i].data, false) })
	var dir string
	if err == nil {
		dir, err = s.st.calendarDir(mb, cal.ID)
	}
	if err == nil {
		err = syncDir(dir)
	}
	if err == nil && importIndexFault != nil {
		err = importIndexFault()
	}
	if err == nil {
		idx.Seq++
		err = s.st.writeIndex(mb, cal.ID, idx)
	}
	if err != nil {
		undo()
		return "", nil, err
	}
	// The files replaced go only now that the index names the new ones; the change log is told once.
	var ch change
	tasks := false
	for _, w := range written {
		if w.old != nil {
			if op, err := s.st.blobPath(mb, cal.ID, w.old.Blob); err == nil {
				_ = os.Remove(op)
			}
			s.st.dropTaskComments(mb, cal.ID, w.name, w.old, w.obj)
		}
		switch was, is := isEvent(cal.ID, w.old), isEvent(cal.ID, w.obj); {
		case is && was:
			ch.eventsUpdated = append(ch.eventsUpdated, w.obj.ID)
		case is:
			ch.eventsCreated = append(ch.eventsCreated, w.obj.ID)
		case was: // an event replaced by a to-do of its UID
			ch.eventsDestroyed = append(ch.eventsDestroyed, EventObjectID(cal.ID, w.name, w.old))
		default:
			tasks = true
		}
	}
	if ch.empty() && tasks {
		s.st.touched(mb)
	}
	s.st.changed(mb, ch)
	return cal.ID, results, nil
}

// importWriters is how many files an import writes at once.
const importWriters = 16

// writeAll calls write for 0 to n-1 from importWriters goroutines and returns the first error; after one, the
// rest are not started.
func writeAll(n int, write func(int) error) error {
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
	)
	next := make(chan int)
	for range min(importWriters, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := write(i); err != nil {
					mu.Lock()
					if first == nil {
						first = err
					}
					mu.Unlock()
				}
			}
		}()
	}
	for i := range n {
		mu.Lock()
		failed := first != nil
		mu.Unlock()
		if failed {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return first
}

// importIndexFault, set by a test only, fails the write of the index after the files are written.
var importIndexFault func() error

// importedEventID is the JMAP id of an object left as it was, "" when it is no event.
func importedEventID(calID, name string, o *Object) string {
	if !isEvent(calID, o) {
		return ""
	}
	return EventObjectID(calID, name, o)
}

// ImportCalendar makes the calendar an import goes into, named name ("Imported" when empty): like CreateCalendar,
// for events and to-dos.
func (s *Server) ImportCalendar(acc Account, name string) (CalendarEntry, error) {
	if name == "" {
		name = "Imported"
	}
	return s.CreateCalendar(acc, CalendarProps{DisplayName: &name})
}
