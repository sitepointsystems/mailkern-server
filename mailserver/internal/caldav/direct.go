// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The calendars as JMAP for calendars sees them (M7.9, work item #464; draft-ietf-jmap-calendars): package jmapd
// reads an account's calendars and events here and changes them, on the same storage CalDAV serves, so an event
// made in a calendar program is one a JMAP client reads and changes, and the other way round.
//
//   - An event is a VEVENT object of a calendar (not a to-do, not the scheduling inbox), with a stable JMAP id
//     (Object.ID, changes.go).
//   - An event is written by the same PUT a calendar program makes (put, putLocked), through a recorder: the same
//     checks, limits and UID rules, and the same scheduling messages, unless the JMAP client asked for none
//     (sendSchedulingMessages false). A destroy is the DELETE, the same way.
//   - Moving an event to another calendar is a storage move that keeps its file, its id and its Schedule-Tag and
//     sends nothing: the event did not change for anyone else.
//   - The calendars' JMAP-only properties (isSubscribed, isVisible, includeInAvailability, timeZone, the default
//     alerts and which calendar is the default) are kept in calendars.json with the CalDAV ones.

// Errors of the direct calls, besides ErrNotFound, ErrChanged and ErrBusy (admin.go).
var (
	// ErrInvalid is an event the calendar would not store: not valid iCalendar, or against a rule of RFC 4791 or
	// RFC 6638 (Reason tells which).
	ErrInvalid = errors.New("caldav: the event is not one a calendar keeps")
	// ErrTooLarge is an event larger than CALDAV:max-resource-size.
	ErrTooLarge = errors.New("caldav: the event is larger than a calendar keeps")
	// ErrOverQuota is an account or a calendar that is full.
	ErrOverQuota = errors.New("caldav: the calendar or the account is full")
	// ErrTooManyAttendees is an event with more attendees than an instance may have.
	ErrTooManyAttendees = errors.New("caldav: the event has more attendees than it may")
	// ErrTooManyCalendars is an account with as many calendars as it may have.
	ErrTooManyCalendars = errors.New("caldav: the account has as many calendars as it may")
	// ErrBadProperty is a calendar property value that is too long or holds a control character.
	ErrBadProperty = errors.New("caldav: a calendar property is not valid")
	// ErrCalendarHasEvents is a calendar that holds objects and is not to be emptied.
	ErrCalendarHasEvents = errors.New("caldav: the calendar holds events")
	// ErrNoEvents is a calendar that does not take events (VEVENT).
	ErrNoEvents = errors.New("caldav: the calendar does not take events")
)

// UIDConflict is an event whose UID another event of the account has.
type UIDConflict struct{ Other string } // the other event's JMAP id

func (u *UIDConflict) Error() string { return "caldav: another event of the account has this UID" }

// Rejected is an event the PUT refused by a CalDAV precondition: Condition is its name (such as
// "valid-calendar-object-resource"), and it wraps ErrInvalid.
type Rejected struct{ Condition string }

func (r *Rejected) Error() string { return "caldav: refused: " + r.Condition }
func (r *Rejected) Unwrap() error { return ErrInvalid }

// directOpts rides a PUT or DELETE that JMAP makes through the CalDAV path.
type directOpts struct {
	noSchedule bool
	stored     *Object // the object putLocked stored
}

type directKey struct{}

func optsOf(r *http.Request) *directOpts {
	o, _ := r.Context().Value(directKey{}).(*directOpts)
	return o
}

// scheduleOn tells whether a write sends its scheduling messages: always, but for a JMAP write that asks for none.
func scheduleOn(r *http.Request) bool {
	o := optsOf(r)
	return o == nil || !o.noSchedule
}

// CalendarEntry is one calendar of a Snapshot.
type CalendarEntry struct {
	ID          string // store id
	Name        string // URL segment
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
	Events       bool // the calendar takes VEVENT
	Todos        bool // the calendar takes VTODO
	AlertsTimed  json.RawMessage
	AlertsAllDay json.RawMessage
	// Objects counts the calendar's objects, events or not.
	Objects int
}

// EventEntry is one event of a Snapshot.
type EventEntry struct {
	ID       string // JMAP id
	Calendar string // the calendar's store id
	Name     string // the resource name
	UID      string
	ETag     string
	Size     int64
	Modified int64
	// Start and End bound the event's instances in Unix seconds (minTime and maxTime when unknown); Never is an
	// event with no instance.
	Start, End int64
	Never      bool
}

// Snapshot is an account's calendars and events at one moment, with the states they were read at.
type Snapshot struct {
	Calendars []CalendarEntry
	Events    []EventEntry
	// Tasks are the to-dos (VTODO objects) of the calendars, for an extension's tasks (tasks.go).
	Tasks         []TaskEntry
	CalendarState string
	EventState    string
	byID          map[string]int
	taskByID      map[string]int
}

// Calendar finds a calendar by its store id.
func (s *Snapshot) Calendar(id string) *CalendarEntry {
	for i := range s.Calendars {
		if s.Calendars[i].ID == id {
			return &s.Calendars[i]
		}
	}
	return nil
}

// Event finds an event by its JMAP id.
func (s *Snapshot) Event(id string) *EventEntry {
	if i, ok := s.byID[id]; ok {
		return &s.Events[i]
	}
	return nil
}

// Snapshot reads the account's calendars and their events.
func (s *Server) Snapshot(acc Account) (*Snapshot, error) {
	if !acc.Mailbox.Valid() {
		return nil, errors.New("caldav: the account's ids are not valid")
	}
	defer s.st.lock(acc.Mailbox)()
	// The states are read first: a change after them is told again by /changes, never lost.
	calState, evState := s.st.States(acc.Mailbox)
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{CalendarState: calState, EventState: evState, byID: map[string]int{}}
	def := defaultCalendar(cals)
	for _, c := range cals.Calendars {
		idx, err := s.st.index(acc.Mailbox, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, err
		}
		snap.Calendars = append(snap.Calendars, entryOf(c, c == def, len(idx.Objects)))
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			if isTask(c.ID, o) {
				snap.addTask(c.ID, name, o)
				continue
			}
			if !isEvent(c.ID, o) {
				continue
			}
			id := EventObjectID(c.ID, name, o)
			if _, dup := snap.byID[id]; dup {
				continue // a move cut short by a crash: the first copy is shown
			}
			snap.byID[id] = len(snap.Events)
			snap.Events = append(snap.Events, EventEntry{
				ID: id, Calendar: c.ID, Name: name, UID: o.UID, ETag: o.ETag, Size: o.Size, Modified: o.Modified,
				Start: o.Span.Start, End: o.Span.End, Never: o.Span.Never,
			})
		}
	}
	return snap, nil
}

func defaultCalendar(cals *calendarList) *Calendar {
	for _, c := range cals.Calendars {
		if c.ID == cals.Default {
			return c
		}
	}
	for _, c := range cals.Calendars {
		if slices.Contains(c.Components, "VEVENT") {
			return c
		}
	}
	if len(cals.Calendars) > 0 {
		return cals.Calendars[0]
	}
	return nil
}

func entryOf(c *Calendar, def bool, objects int) CalendarEntry {
	order, _ := strconv.ParseUint(c.Order, 10, 31)
	avail := c.Availability
	if avail == "" {
		avail = "all"
	}
	tz := c.TimeZoneID
	if tz == "" && c.Timezone != "" {
		tz = timezoneName(c.Timezone)
	}
	return CalendarEntry{
		ID: c.ID, Name: c.Name, DisplayName: c.DisplayName, Description: c.Description, Color: c.Color,
		SortOrder: uint32(order), Default: def, Subscribed: !c.Unsubscribed, Visible: !c.Hidden, Availability: avail,
		TimeZoneID: tz, Events: slices.Contains(c.Components, "VEVENT"), Todos: slices.Contains(c.Components, "VTODO"), AlertsTimed: c.AlertsTimed,
		AlertsAllDay: c.AlertsAllDay, Objects: objects,
	}
}

// timezoneName is the TZID of a CALDAV:calendar-timezone when it is an IANA name this server knows, else "".
func timezoneName(text string) string {
	cal, err := ical.Parse([]byte(text))
	if err != nil {
		return ""
	}
	for _, c := range cal.ChildrenNamed("VTIMEZONE") {
		if p := c.Prop("TZID"); p != nil && ical.IANALocation(p.Value) != nil {
			return ical.IANALocation(p.Value).String()
		}
	}
	return ""
}

// ReadEvent reads an event's iCalendar object as stored. A file gone since the snapshot is ErrNotFound.
func (s *Server) ReadEvent(acc Account, e *EventEntry) ([]byte, error) {
	defer s.st.lock(acc.Mailbox)()
	idx, err := s.st.index(acc.Mailbox, e.Calendar, s.cfg.MaxObjects)
	if err != nil {
		return nil, err
	}
	o := idx.Objects[e.Name]
	if o == nil || EventObjectID(e.Calendar, e.Name, o) != e.ID {
		return nil, ErrNotFound
	}
	return s.st.readObject(acc.Mailbox, e.Calendar, o, int64(Ceilings.MaxResourceSize))
}

// PutOptions are the choices of one JMAP write.
type PutOptions struct {
	// Schedule sends the scheduling messages a calendar program's PUT or DELETE would send.
	Schedule bool
	// IfMatch, when not empty, is the ETag the event must still have.
	IfMatch string
}

// CreateEvent stores a new event in the calendar calID (a store id). Its UID must not be another event's in the
// account (*UIDConflict).
func (s *Server) CreateEvent(acc Account, calID string, data []byte, opt PutOptions) (EventEntry, error) {
	if !s.take(acc.Mailbox) {
		return EventEntry{}, ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, err := s.eventCalendar(acc, calID)
	if err != nil {
		return EventEntry{}, err
	}
	if err := s.uidFree(acc, data, ""); err != nil {
		return EventEntry{}, err
	}
	return s.putEvent(acc, cal, newBlobID()+".ics", data, "", opt)
}

// UpdateEvent replaces the event id with data, in its calendar, then moves it to the calendar toCal when that is
// another one ("" leaves it where it is).
func (s *Server) UpdateEvent(acc Account, id string, data []byte, toCal string, opt PutOptions) (EventEntry, error) {
	if !s.take(acc.Mailbox) {
		return EventEntry{}, ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, name, o, err := s.findEvent(acc, id)
	if err != nil {
		return EventEntry{}, err
	}
	if toCal != "" && toCal != cal.ID {
		if _, err := s.eventCalendar(acc, toCal); err != nil {
			return EventEntry{}, err
		}
	}
	if err := s.uidFree(acc, data, id); err != nil {
		return EventEntry{}, err
	}
	etag := o.ETag
	if opt.IfMatch != "" && opt.IfMatch != etag {
		return EventEntry{}, ErrChanged
	}
	opt.IfMatch = etag
	e, err := s.putEvent(acc, cal, name, data, etag, opt)
	if err != nil || toCal == "" || toCal == cal.ID {
		return e, err
	}
	return s.moveEvent(acc, id, toCal)
}

// DestroyEvent removes the event id, with the messages a calendar program's DELETE would send when opt.Schedule.
func (s *Server) DestroyEvent(acc Account, id string, opt PutOptions) error {
	if !s.take(acc.Mailbox) {
		return ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, name, o, err := s.findEvent(acc, id)
	if err != nil {
		return err
	}
	if opt.IfMatch != "" && opt.IfMatch != o.ETag {
		return ErrChanged
	}
	req, err := s.directRequest(http.MethodDelete, objectHref(acc, cal.Name, name), nil, opt)
	if err != nil {
		return err
	}
	req.Header.Set("If-Match", `"`+o.ETag+`"`)
	rec := &recorder{header: http.Header{}}
	s.deleteObject(rec, req, acc, target{kind: kindObject, account: acc.Mailbox.ID, cal: cal.Name, obj: name})
	return statusError(rec)
}

func (s *Server) directRequest(method, href string, data []byte, opt PutOptions) (*http.Request, error) {
	ctx := context.WithValue(context.Background(), directKey{}, &directOpts{noSchedule: !opt.Schedule})
	req, err := http.NewRequestWithContext(ctx, method, href, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if data != nil {
		req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
		req.ContentLength = int64(len(data))
	}
	return req, nil
}

// putEvent PUTs data as the object name of cal: If-Match etag, or If-None-Match * when etag is "".
func (s *Server) putEvent(acc Account, cal *Calendar, name string, data []byte, etag string, opt PutOptions) (EventEntry, error) {
	o, err := s.putObject(acc, cal, name, data, etag, opt, "VEVENT")
	if err != nil {
		return EventEntry{}, err
	}
	return EventEntry{ID: o.ID, Calendar: cal.ID, Name: name, UID: o.UID, ETag: o.ETag, Size: o.Size, Modified: o.Modified, Start: o.Span.Start, End: o.Span.End, Never: o.Span.Never}, nil
}

// putObject PUTs data as the object name of cal (If-Match etag, or If-None-Match * when etag is ""); what was stored
// must be a comp (VEVENT for an event, VTODO for a to-do).
func (s *Server) putObject(acc Account, cal *Calendar, name string, data []byte, etag string, opt PutOptions, comp string) (*Object, error) {
	req, err := s.directRequest(http.MethodPut, objectHref(acc, cal.Name, name), data, opt)
	if err != nil {
		return nil, err
	}
	if etag != "" {
		req.Header.Set("If-Match", `"`+etag+`"`)
	} else {
		req.Header.Set("If-None-Match", "*")
	}
	rec := &recorder{header: http.Header{}}
	s.put(rec, req, acc, target{kind: kindObject, account: acc.Mailbox.ID, cal: cal.Name, obj: name})
	if err := statusError(rec); err != nil {
		return nil, err
	}
	o := optsOf(req).stored
	if o == nil {
		return nil, errors.New("caldav: the object was not stored")
	}
	if o.Comp != comp {
		// stored, but not what the caller makes: a JMAP write only makes events, an extension's task write to-dos
		return nil, &Rejected{Condition: "supported-calendar-component"}
	}
	return o, nil
}

// statusError reads the answer of a PUT or DELETE made through a recorder.
func statusError(rec *recorder) error {
	// The precondition is the first element inside DAV:error (davError).
	cond := ""
	body := rec.body.String()
	if i := strings.Index(body, "<D:error"); i >= 0 {
		rest := body[i:]
		if j := strings.IndexByte(rest, '>'); j >= 0 {
			rest = rest[j+1:]
			if k := strings.IndexByte(rest, '<'); k >= 0 {
				rest = rest[k+1:]
				if _, local, ok := strings.Cut(rest, ":"); ok {
					if e := strings.IndexAny(local, " />"); e >= 0 {
						cond = local[:e]
					}
				}
			}
		}
	}
	switch rec.status {
	case http.StatusCreated, http.StatusNoContent, http.StatusOK:
		return nil
	case http.StatusPreconditionFailed:
		return ErrChanged
	case http.StatusNotFound, http.StatusConflict:
		return ErrNotFound
	case http.StatusInsufficientStorage:
		return ErrOverQuota
	case http.StatusServiceUnavailable:
		return ErrBusy
	case http.StatusForbidden:
		switch cond {
		case "max-resource-size":
			return ErrTooLarge
		case "max-attendees-per-instance":
			return ErrTooManyAttendees
		case "no-uid-conflict", "unique-scheduling-object-resource":
			return &UIDConflict{}
		case "":
			return &Rejected{Condition: "valid-calendar-data"}
		}
		return &Rejected{Condition: cond}
	}
	return errors.New("caldav: the write failed with status " + strconv.Itoa(rec.status))
}

// eventCalendar is the account's calendar calID, which must take events.
func (s *Server) eventCalendar(acc Account, calID string) (*Calendar, error) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, err
	}
	for _, c := range cals.Calendars {
		if c.ID == calID {
			if !slices.Contains(c.Components, "VEVENT") {
				return nil, ErrNoEvents
			}
			return c, nil
		}
	}
	return nil, ErrNotFound
}

// findEvent finds the event id in the account's calendars.
func (s *Server) findEvent(acc Account, id string) (*Calendar, string, *Object, error) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, "", nil, err
	}
	cal, name, o, _, err := s.findLocked(acc.Mailbox, cals, id)
	return cal, name, o, err
}

// findLocked finds the event id; the caller holds the account's lock.
func (s *Server) findLocked(mb store.Mailbox, cals *calendarList, id string) (*Calendar, string, *Object, *objectIndex, error) {
	for _, c := range cals.Calendars {
		idx, err := s.st.index(mb, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, "", nil, nil, err
		}
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			if isEvent(c.ID, o) && EventObjectID(c.ID, name, o) == id {
				return c, name, o, idx, nil
			}
		}
	}
	return nil, "", nil, nil, ErrNotFound
}

// uidFree checks that no event of the account but self has the UID of data (JMAP calendars, 1.4.1: one event of a
// uid in the account). Data that cannot be read is left to the PUT to refuse.
func (s *Server) uidFree(acc Account, data []byte, self string) error {
	return s.uidFreeComp(acc, data, self, "VEVENT")
}

// uidFreeComp is uidFree for the UID of data's first component comp.
func (s *Server) uidFreeComp(acc Account, data []byte, self, comp string) error {
	obj, err := ical.Parse(data)
	if err != nil {
		return nil
	}
	uid := ""
	for _, c := range obj.ChildrenNamed(comp) {
		if p := c.Prop("UID"); p != nil {
			uid = p.Value
			break
		}
	}
	if uid == "" {
		return nil
	}
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return err
	}
	for _, c := range cals.Calendars {
		idx, err := s.st.index(acc.Mailbox, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return err
		}
		for name, o := range idx.Objects {
			if o.UID == uid {
				if id := EventObjectID(c.ID, name, o); id != self {
					return &UIDConflict{Other: id}
				}
			}
		}
	}
	return nil
}

// moveEvent moves the event id to the calendar toCal: written there under a new name with its id, its content and
// its Schedule-Tag, then removed from where it was. Nothing is sent. A crash between the two leaves two copies of
// one id; the snapshot shows the first.
func (s *Server) moveEvent(acc Account, id, toCal string) (EventEntry, error) {
	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return EventEntry{}, err
	}
	from, name, o, fromIdx, err := s.findLocked(mb, cals, id)
	if err != nil {
		return EventEntry{}, err
	}
	var to *Calendar
	for _, c := range cals.Calendars {
		if c.ID == toCal {
			to = c
		}
	}
	if to == nil {
		return EventEntry{}, ErrNotFound
	}
	if !slices.Contains(to.Components, o.Comp) {
		return EventEntry{}, ErrNoEvents
	}
	toIdx, err := s.st.index(mb, to.ID, s.cfg.MaxObjects)
	if err != nil {
		return EventEntry{}, err
	}
	if len(toIdx.Objects) >= s.cfg.MaxObjects {
		return EventEntry{}, ErrOverQuota
	}
	for _, other := range toIdx.Objects {
		if other.UID == o.UID {
			return EventEntry{}, &UIDConflict{}
		}
	}
	data, err := s.st.readObject(mb, from.ID, o, int64(Ceilings.MaxResourceSize))
	if err != nil {
		return EventEntry{}, err
	}
	obj, err := ical.Parse(data)
	if err != nil {
		return EventEntry{}, err
	}
	newName := newBlobID() + ".ics"
	// Both steps are quiet: the move is one update of the event, logged when the old copy is gone.
	stored, err := s.storeObjectID(mb, to.ID, toIdx, newName, obj, data, o.Comp, o.UID, o.ScheduleTag, id, true)
	if err != nil {
		return EventEntry{}, err
	}
	if err := s.unlinkObject(mb, from, fromIdx, name, true); err != nil {
		s.st.changed(mb, change{eventsUpdated: []string{id}})
		return EventEntry{}, err
	}
	s.st.changed(mb, change{eventsUpdated: []string{id}})
	return EventEntry{ID: id, Calendar: to.ID, Name: newName, UID: stored.UID, ETag: stored.ETag, Size: stored.Size, Modified: stored.Modified, Start: stored.Span.Start, End: stored.Span.End, Never: stored.Span.Never}, nil
}

// CalendarProps are the writable properties of a calendar; nil leaves one as it is.
type CalendarProps struct {
	DisplayName  *string
	Description  *string
	Color        *string // "" removes it
	SortOrder    *uint32
	Subscribed   *bool
	Visible      *bool
	Availability *string
	TimeZoneID   *string // "" removes it
	AlertsTimed  *json.RawMessage
	AlertsAllDay *json.RawMessage
}

// The longest values of the JMAP-only calendar properties.
const (
	maxAlertsJSON = 64 << 10
	maxTZIDLen    = 64
)

func (p CalendarProps) apply(c *Calendar) error {
	if p.DisplayName != nil {
		if *p.DisplayName == "" || len(*p.DisplayName) > maxDisplayName || hasControl(*p.DisplayName) {
			return ErrBadProperty
		}
		c.DisplayName = *p.DisplayName
	}
	if p.Description != nil {
		if len(*p.Description) > maxDescription || hasControl(strings.NewReplacer("\n", "", "\t", "", "\r", "").Replace(*p.Description)) {
			return ErrBadProperty
		}
		c.Description = *p.Description
	}
	if p.Color != nil {
		if *p.Color != "" && !validColor(*p.Color) {
			return ErrBadProperty
		}
		c.Color = *p.Color
	}
	if p.SortOrder != nil {
		if *p.SortOrder >= 1<<31 {
			return ErrBadProperty
		}
		c.Order = strconv.FormatUint(uint64(*p.SortOrder), 10)
	}
	if p.Subscribed != nil {
		c.Unsubscribed = !*p.Subscribed
	}
	if p.Visible != nil {
		c.Hidden = !*p.Visible
	}
	if p.Availability != nil {
		switch *p.Availability {
		case "all":
			c.Availability = ""
		case "attending", "none":
			c.Availability = *p.Availability
		default:
			return ErrBadProperty
		}
	}
	if p.TimeZoneID != nil {
		if *p.TimeZoneID != "" && (len(*p.TimeZoneID) > maxTZIDLen || ical.IANALocation(*p.TimeZoneID) == nil) {
			return ErrBadProperty
		}
		c.TimeZoneID = *p.TimeZoneID
	}
	for _, a := range []struct {
		v  *json.RawMessage
		to *json.RawMessage
	}{{p.AlertsTimed, &c.AlertsTimed}, {p.AlertsAllDay, &c.AlertsAllDay}} {
		if a.v == nil {
			continue
		}
		if len(*a.v) > maxAlertsJSON {
			return ErrBadProperty
		}
		if string(*a.v) == "null" {
			*a.to = nil
		} else {
			*a.to = append(json.RawMessage(nil), *a.v...)
		}
	}
	return nil
}

// CreateCalendar makes a calendar for events (and to-dos, as MKCALENDAR does) with the properties p.
func (s *Server) CreateCalendar(acc Account, p CalendarProps) (CalendarEntry, error) {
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
	cal := &Calendar{ID: id, Name: id, Components: []string{"VEVENT", "VTODO"}, Created: s.now().Unix()}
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

// UpdateCalendar changes the properties p of the calendar id.
func (s *Server) UpdateCalendar(acc Account, id string, p CalendarProps) error {
	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return err
	}
	for _, c := range cals.Calendars {
		if c.ID != id {
			continue
		}
		next := *c
		if err := p.apply(&next); err != nil {
			return err
		}
		was := *c
		*c = next
		if err := s.st.writeCalendars(mb, cals); err != nil {
			*c = was
			return err
		}
		s.st.changed(mb, change{calsUpdated: []string{id}})
		return nil
	}
	return ErrNotFound
}

// SetDefaultCalendar makes the calendar id the default one JMAP shows.
func (s *Server) SetDefaultCalendar(acc Account, id string) error {
	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return err
	}
	was := defaultCalendar(cals)
	if was != nil && was.ID == id {
		return nil
	}
	found := false
	for _, c := range cals.Calendars {
		found = found || c.ID == id
	}
	if !found {
		return ErrNotFound
	}
	cals.Default = id
	if err := s.st.writeCalendars(mb, cals); err != nil {
		return err
	}
	ids := []string{id}
	if was != nil {
		ids = append(ids, was.ID)
	}
	s.st.changed(mb, change{calsUpdated: ids})
	return nil
}

// DestroyCalendar removes the calendar id. A calendar that holds objects is ErrCalendarHasEvents unless
// removeContents; its objects then go with it, and nothing is sent to anyone (draft-ietf-jmap-calendars, 4.3).
func (s *Server) DestroyCalendar(acc Account, id string, removeContents bool) error {
	mb := acc.Mailbox
	defer s.st.lock(mb)()
	cals, err := s.st.calendars(mb)
	if err != nil {
		return err
	}
	var cal *Calendar
	for _, c := range cals.Calendars {
		if c.ID == id {
			cal = c
		}
	}
	if cal == nil {
		return ErrNotFound
	}
	if !removeContents {
		idx, err := s.st.index(mb, cal.ID, s.cfg.MaxObjects)
		if err != nil {
			return err
		}
		if len(idx.Objects) > 0 {
			return ErrCalendarHasEvents
		}
	}
	wasDefault := defaultCalendar(cals) == cal
	if err := s.dropCalendar(mb, cals, cal); err != nil {
		return err
	}
	if next := defaultCalendar(cals); wasDefault && next != nil {
		s.st.changed(mb, change{calsUpdated: []string{next.ID}}) // the next is the default now
	}
	return nil
}

// Limits are the server's settings, for the JMAP capability.
func (s *Server) Limits() Config { return s.cfg }

// Storage is the server's storage, for its change log.
func (s *Server) Storage() *Storage { return s.st }
