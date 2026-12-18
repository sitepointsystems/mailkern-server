package caldav

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The control plane's view of an account's calendars (M7.7, work item #462): what the calendar screens, the /v1 API
// and the MCP tools show of a mailbox (its calendars, the events of a time range, one event, the invitations that
// wait for an answer) and the one change they make, the answer to an invitation. mk-mail serves these on its
// internal port (package pim); the control plane checks who may ask (calendars:read, calendars:write) before it
// asks.
//
// An answer goes through the same path as a calendar program's PUT of the attendee's copy with the new PARTSTAT:
// the same checks, the same If-Match, and the same reply to the organizer (inside the server, or by mail).

// Limits of the control plane's reads.
const (
	// MaxRangeSeconds is the longest time range of one Events call: a year and a day.
	MaxRangeSeconds = 367 * day
	// MaxEventInstances is the most instances one Events call returns.
	MaxEventInstances = 1000
	// MaxInvitations is the most invitations one Invitations call returns.
	MaxInvitations = 200
	// maxScanObjects is the most objects one call reads and parses; beyond it the answer says Truncated.
	maxScanObjects = 5000
	// maxAttendeesShown is the most attendees an event's detail lists; the rest are counted.
	maxAttendeesShown = 200
)

// The text cuts of what is shown, in bytes (cut at a UTF-8 boundary).
const (
	cutShort       = 500
	cutDescription = 8000
)

// The answers to an invitation the control plane may give.
var answerPartstats = []string{"ACCEPTED", "TENTATIVE", "DECLINED"}

var (
	// ErrNotFound is a calendar or an event the account does not have.
	ErrNotFound = errors.New("caldav: no such calendar or event")
	// ErrChanged is an answer whose version (ETag) is no longer the stored one.
	ErrChanged = errors.New("caldav: the event changed")
	// ErrNotInvited is an answer to an event the account is not an attendee of, or organizes.
	ErrNotInvited = errors.New("caldav: the account is not an attendee of the event")
	// ErrBadAnswer is a PARTSTAT that is not ACCEPTED, TENTATIVE or DECLINED.
	ErrBadAnswer = errors.New("caldav: the answer is not accepted, tentative or declined")
	// ErrRefused is an answer the calendar would not store (it is full, or the stored copy breaks a rule now).
	ErrRefused = errors.New("caldav: the calendar refused the change")
	// ErrBusy is an account with as many requests at once as it may have.
	ErrBusy = errors.New("caldav: too many requests at once for this account")
)

// EventID is the id the control plane uses for an event: its resource name, base64url without padding, so any name
// a calendar program chose travels in a URL path.
func EventID(name string) string { return base64.RawURLEncoding.EncodeToString([]byte(name)) }

// eventName reads an EventID back; ok is false for anything that is not one.
func eventName(id string) (string, bool) {
	if id == "" || len(id) > 400 {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || checkObjectName(string(b)) != nil {
		return "", false
	}
	return string(b), true
}

// CalendarInfo is one calendar of an account.
type CalendarInfo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Description string   `json:"description"`
	Color       string   `json:"color"`
	Components  []string `json:"components"`
	Objects     int      `json:"objects"`
	Created     int64    `json:"created"`
}

// Calendars lists the account's calendars in their order (the scheduling inbox is not one). An account that never
// had any gets its first calendar, as a calendar program would.
func (s *Server) Calendars(acc Account) ([]CalendarInfo, error) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, err
	}
	out := make([]CalendarInfo, 0, len(cals.Calendars))
	for _, c := range cals.Calendars {
		idx, err := s.st.index(acc.Mailbox, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return nil, err
		}
		name := c.DisplayName
		if name == "" {
			name = c.Name
		}
		out = append(out, CalendarInfo{
			ID: c.ID, Name: c.Name, DisplayName: cut(name, cutShort), Description: cut(c.Description, cutShort),
			Color: c.Color, Components: slices.Clone(c.Components), Objects: len(idx.Objects), Created: c.Created,
		})
	}
	return out, nil
}

// Person is an organizer or an attendee.
type Person struct {
	Address  string `json:"address"`
	Name     string `json:"name"`
	Partstat string `json:"partstat,omitempty"`
	Role     string `json:"role,omitempty"`
	Self     bool   `json:"self,omitempty"`
}

// Instance is one occurrence of an event in a time range.
type Instance struct {
	Event        string `json:"event"`
	UID          string `json:"uid"`
	Summary      string `json:"summary"`
	Location     string `json:"location"`
	Start        int64  `json:"start"`
	End          int64  `json:"end"`
	AllDay       bool   `json:"all_day"`
	Floating     bool   `json:"floating"`
	Recurring    bool   `json:"recurring"`
	RecurrenceID string `json:"recurrence_id,omitempty"`
	Status       string `json:"status"`
	Role         string `json:"role"`
	Partstat     string `json:"partstat,omitempty"`
}

// EventList is the answer of Events.
type EventList struct {
	Instances []Instance `json:"instances"`
	// Truncated is set when more instances lie in the range than were returned, or more objects than were read.
	Truncated bool `json:"truncated"`
}

// Events lists the instances of the calendar's events (VEVENT) that overlap [from, to), in Unix seconds, in order
// of start; at most max (1 to MaxEventInstances). A recurring event gives each of its instances in the range.
func (s *Server) Events(acc Account, calID string, from, to int64, max int) (EventList, error) {
	if to <= from || to-from > MaxRangeSeconds || max < 1 || max > MaxEventInstances {
		return EventList{}, errors.New("caldav: the time range or the count is not valid")
	}
	cal, idx, err := s.lockedCalendar(acc, calID)
	if err != nil {
		return EventList{}, err
	}
	loc := timezoneLocation(cal.Timezone)
	out := EventList{Instances: []Instance{}}
	scanned := 0
	for _, name := range idx.sortedNames() {
		o := idx.Objects[name]
		if o.Comp != "VEVENT" || !o.Span.overlaps(from, to) {
			continue
		}
		if scanned++; scanned > maxScanObjects {
			out.Truncated = true
			break
		}
		obj, err := s.readParsed(acc, cal.ID, o)
		if err != nil {
			s.log.Warn("caldav: a stored object could not be read for the control plane", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
			continue
		}
		info, _ := scheduling(obj, acc)
		self := selfIn(obj, acc)
		z := ical.NewZones(obj, loc)
		n := 0
		limitErr := ical.Expand(obj, "VEVENT", ical.ExpandOptions{Zones: z, From: from, To: to}, func(in ical.Instance) bool {
			if !instanceSpan(in).overlaps(from, to) {
				return true
			}
			if n++; n > MaxEventInstances {
				out.Truncated = true
				return false
			}
			out.Instances = append(out.Instances, instanceOf(name, in, info, self))
			return true
		})
		if errors.Is(limitErr, ical.ErrRecurrenceLimit) {
			out.Truncated = true
		}
	}
	slices.SortStableFunc(out.Instances, func(a, b Instance) int {
		switch {
		case a.Start != b.Start:
			return cmpInt(a.Start, b.Start)
		case a.End != b.End:
			return cmpInt(a.End, b.End)
		}
		return strings.Compare(a.Event, b.Event)
	})
	if len(out.Instances) > max {
		out.Instances, out.Truncated = out.Instances[:max], true
	}
	return out, nil
}

func cmpInt(a, b int64) int {
	if a < b {
		return -1
	}
	return 1
}

func instanceOf(name string, in ical.Instance, info schedInfo, self string) Instance {
	c := in.Comp
	inst := Instance{
		Event: EventID(name), UID: propText(c, "UID", cutShort), Summary: propText(c, "SUMMARY", cutShort),
		Location: propText(c, "LOCATION", cutShort), Start: in.From, End: in.To, AllDay: in.HasStart && in.Start.DateOnly,
		Floating: !in.Exact, Recurring: in.Recurring, Status: statusOf(c), Role: roleName(info.role),
	}
	if in.Recurring {
		inst.RecurrenceID = in.RecurrenceID.String()
	}
	if info.role == roleAttendee {
		if p := attendeeProp(c, self); p != nil {
			inst.Partstat = partstat(p)
		}
	}
	return inst
}

// Event is one event, as the event's page shows it: its master (or its first instance) with every attendee.
type Event struct {
	Calendar    string   `json:"calendar"`
	Event       string   `json:"event"`
	UID         string   `json:"uid"`
	ETag        string   `json:"etag"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Location    string   `json:"location"`
	Start       int64    `json:"start"`
	End         int64    `json:"end"`
	AllDay      bool     `json:"all_day"`
	Floating    bool     `json:"floating"`
	Timezone    string   `json:"timezone"`
	Recurrence  string   `json:"recurrence"`
	Overrides   int      `json:"overrides"`
	Status      string   `json:"status"`
	Role        string   `json:"role"`
	Partstat    string   `json:"partstat,omitempty"`
	Organizer   *Person  `json:"organizer"`
	Attendees   []Person `json:"attendees"`
	More        int      `json:"more_attendees"`
	Unverified  bool     `json:"unverified"`
	Modified    int64    `json:"modified"`
}

// Event reads one event of the calendar by its EventID.
func (s *Server) Event(acc Account, calID, eventID string) (Event, error) {
	name, ok := eventName(eventID)
	if !ok {
		return Event{}, ErrNotFound
	}
	cal, idx, err := s.lockedCalendar(acc, calID)
	if err != nil {
		return Event{}, err
	}
	o := idx.Objects[name]
	if o == nil || o.Comp != "VEVENT" {
		return Event{}, ErrNotFound
	}
	obj, err := s.readParsed(acc, cal.ID, o)
	if err != nil {
		return Event{}, err
	}
	return s.eventOf(acc, cal, name, o, obj), nil
}

func (s *Server) eventOf(acc Account, cal *Calendar, name string, o *Object, obj *ical.Component) Event {
	self := selfIn(obj, acc)
	info, _ := scheduling(obj, acc)
	comps := obj.ChildrenNamed("VEVENT")
	master := comps[0]
	overrides := 0
	for _, c := range comps {
		if c.Prop("RECURRENCE-ID") == nil {
			master = c
		} else {
			overrides++
		}
	}
	if master.Prop("RECURRENCE-ID") != nil {
		overrides--
	}
	ev := Event{
		Calendar: cal.ID, Event: EventID(name), UID: o.UID, ETag: o.ETag,
		Summary: propText(master, "SUMMARY", cutShort), Description: propText(master, "DESCRIPTION", cutDescription),
		Location: propText(master, "LOCATION", cutShort), Status: statusOf(master), Role: roleName(info.role),
		Overrides: overrides, Unverified: isUnverified(obj), Modified: o.Modified, Attendees: []Person{},
	}
	if p := master.Prop("RRULE"); p != nil {
		ev.Recurrence = cut(p.Value, cutShort)
	}
	if p := master.Prop("DTSTART"); p != nil {
		ev.Timezone, _ = p.Param("TZID")
		ev.Timezone = cut(ev.Timezone, cutShort)
	}
	// The first instance of the master gives its time, resolved as a calendar program would.
	z := ical.NewZones(obj, timezoneLocation(cal.Timezone))
	_ = ical.Expand(&ical.Component{Name: obj.Name, Props: obj.Props, Children: withoutOverrides(obj, master)}, "VEVENT", ical.ExpandOptions{Zones: z, From: ical.AllFrom, To: ical.AllTo}, func(in ical.Instance) bool {
		ev.Start, ev.End, ev.AllDay, ev.Floating = in.From, in.To, in.HasStart && in.Start.DateOnly, !in.Exact
		return false
	})
	if p := master.Prop("ORGANIZER"); p != nil {
		if addr, ok := calAddress(p.Value); ok {
			cn, _ := p.Param("CN")
			ev.Organizer = &Person{Address: addr, Name: cut(cn, cutShort), Self: addr == self}
		}
	}
	for _, p := range master.PropsNamed("ATTENDEE") {
		addr, ok := calAddress(p.Value)
		if !ok {
			continue
		}
		if addr == self && info.role == roleAttendee {
			ev.Partstat = partstat(p)
		}
		if len(ev.Attendees) >= maxAttendeesShown {
			ev.More++
			continue
		}
		cn, _ := p.Param("CN")
		role, _ := p.Param("ROLE")
		ev.Attendees = append(ev.Attendees, Person{Address: addr, Name: cut(cn, cutShort), Partstat: partstat(p), Role: cut(strings.ToUpper(role), 40), Self: addr == self})
	}
	if ev.Partstat == "" && info.role == roleAttendee {
		// invited to some instances only: the first that names the account
		for _, c := range comps {
			if p := attendeeProp(c, self); p != nil {
				ev.Partstat = partstat(p)
				break
			}
		}
	}
	return ev
}

// withoutOverrides is the object's children with master as its only event, so the first instance is the master's.
func withoutOverrides(obj, master *ical.Component) []*ical.Component {
	var out []*ical.Component
	for _, c := range obj.Children {
		if c.Name != "VEVENT" || c == master {
			out = append(out, c)
		}
	}
	return out
}

// Invitation is an event the account is invited to and has not answered, with where it is.
type Invitation struct {
	Event
	// Instances is how many of the event's components wait for the answer (the master, or single instances).
	Waiting int `json:"waiting"`
}

// InvitationList is the answer of Invitations.
type InvitationList struct {
	Invitations []Invitation `json:"invitations"`
	Truncated   bool         `json:"truncated"`
}

// Invitations lists the events of every calendar of the account that it is an attendee of, with PARTSTAT
// NEEDS-ACTION in at least one instance, not cancelled, and not over before now (Unix seconds); in order of start.
func (s *Server) Invitations(acc Account, now int64) (InvitationList, error) {
	unlock := s.st.lock(acc.Mailbox)
	cals, err := s.st.calendars(acc.Mailbox)
	unlock()
	if err != nil {
		return InvitationList{}, err
	}
	out := InvitationList{Invitations: []Invitation{}}
	scanned := 0
	for _, c := range cals.Calendars {
		cal, idx, err := s.lockedCalendar(acc, c.ID)
		if errors.Is(err, ErrNotFound) {
			continue // removed meanwhile
		}
		if err != nil {
			return InvitationList{}, err
		}
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			if o.Comp != "VEVENT" || !o.Span.overlaps(now, maxTime) {
				continue
			}
			if scanned++; scanned > maxScanObjects {
				out.Truncated = true
				break
			}
			obj, err := s.readParsed(acc, cal.ID, o)
			if err != nil {
				continue
			}
			info, _ := scheduling(obj, acc)
			if info.role != roleAttendee {
				continue
			}
			waiting := 0
			for _, c := range obj.ChildrenNamed("VEVENT") {
				if p := attendeeProp(c, info.self); p != nil && partstat(p) == "NEEDS-ACTION" && statusOf(c) != "CANCELLED" {
					waiting++
				}
			}
			if waiting == 0 {
				continue
			}
			out.Invitations = append(out.Invitations, Invitation{Event: s.eventOf(acc, cal, name, o, obj), Waiting: waiting})
		}
	}
	slices.SortStableFunc(out.Invitations, func(a, b Invitation) int {
		if a.Start != b.Start {
			return cmpInt(a.Start, b.Start)
		}
		return strings.Compare(a.Event.Event, b.Event.Event)
	})
	if len(out.Invitations) > MaxInvitations {
		out.Invitations, out.Truncated = out.Invitations[:MaxInvitations], true
	}
	return out, nil
}

// Answered is what Answer did.
type Answered struct {
	Event Event `json:"event"`
	// Organizer is the address the reply went to (inside the server, or by mail); empty when the organizer's copy
	// says the attendees' program schedules (SCHEDULE-AGENT=CLIENT), so no reply was sent.
	RepliedTo string `json:"replied_to"`
}

// Answer answers an invitation for the account: its PARTSTAT becomes partstat (ACCEPTED, TENTATIVE or DECLINED) in
// every instance that names it, and the change is stored as the account's own PUT of its copy would store it, so
// the organizer gets the reply. etag, when not empty, must be the event's current ETag (ErrChanged otherwise).
func (s *Server) Answer(acc Account, calID, eventID, answer, etag string) (Answered, error) {
	answer = strings.ToUpper(answer)
	if !slices.Contains(answerPartstats, answer) {
		return Answered{}, ErrBadAnswer
	}
	name, ok := eventName(eventID)
	if !ok {
		return Answered{}, ErrNotFound
	}
	if !acc.Mailbox.Valid() {
		return Answered{}, errors.New("caldav: the account's ids are not valid")
	}
	if !s.take(acc.Mailbox) {
		return Answered{}, ErrBusy
	}
	defer s.release(acc.Mailbox)
	cal, idx, err := s.lockedCalendar(acc, calID)
	if err != nil {
		return Answered{}, err
	}
	o := idx.Objects[name]
	if o == nil || o.Comp != "VEVENT" {
		return Answered{}, ErrNotFound
	}
	if etag != "" && etag != o.ETag {
		return Answered{}, ErrChanged
	}
	obj, err := s.readParsed(acc, cal.ID, o)
	if err != nil {
		return Answered{}, err
	}
	info, err := scheduling(obj, acc)
	if err != nil || info.role != roleAttendee {
		return Answered{}, ErrNotInvited
	}
	for _, c := range obj.ChildrenNamed("VEVENT") {
		if p := attendeeProp(c, info.self); p != nil {
			setParam(p, "PARTSTAT", answer)
		}
	}
	data, err := obj.Encode()
	if err != nil {
		return Answered{}, err
	}
	// The change goes through the PUT of a calendar program, If-Match the version that was read.
	req, err := http.NewRequest(http.MethodPut, objectHref(acc, cal.Name, name), bytes.NewReader(data))
	if err != nil {
		return Answered{}, err
	}
	req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
	req.Header.Set("If-Match", `"`+o.ETag+`"`)
	rec := &recorder{header: http.Header{}}
	s.put(rec, req, acc, target{kind: kindObject, account: acc.Mailbox.ID, cal: cal.Name, obj: name})
	switch rec.status {
	case http.StatusCreated, http.StatusNoContent, http.StatusOK:
	case http.StatusPreconditionFailed:
		return Answered{}, ErrChanged
	case http.StatusNotFound, http.StatusConflict:
		return Answered{}, ErrNotFound
	case http.StatusForbidden, http.StatusInsufficientStorage, http.StatusRequestEntityTooLarge:
		return Answered{}, ErrRefused
	default:
		return Answered{}, errors.New("caldav: the answer could not be stored")
	}
	ev, err := s.Event(acc, calID, eventID)
	if err != nil {
		return Answered{}, err
	}
	out := Answered{Event: ev}
	if info.agentServer {
		out.RepliedTo = info.organizer
	}
	s.log.Info("caldav: an invitation answered through the control plane", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "partstat", answer)
	return out, nil
}

// lockedCalendar reads a calendar (by its store id) and its index under the account's lock.
func (s *Server) lockedCalendar(acc Account, calID string) (*Calendar, *objectIndex, error) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		return nil, nil, err
	}
	var cal *Calendar
	for _, c := range cals.Calendars {
		if c.ID == calID {
			cal = c
		}
	}
	if cal == nil {
		return nil, nil, ErrNotFound
	}
	idx, err := s.st.index(acc.Mailbox, cal.ID, s.cfg.MaxObjects)
	if err != nil {
		return nil, nil, err
	}
	return cal, idx, nil
}

// readParsed reads and parses one stored object. A PUT that replaces it meanwhile removes the file after its index
// is written: a file gone is an event that changed, answered as not found.
func (s *Server) readParsed(acc Account, calID string, o *Object) (*ical.Component, error) {
	defer s.st.lock(acc.Mailbox)()
	raw, err := s.st.readObject(acc.Mailbox, calID, o, int64(Ceilings.MaxResourceSize))
	if err != nil {
		return nil, err
	}
	obj, err := ical.Parse(raw)
	if err != nil {
		return nil, err
	}
	if len(obj.ChildrenNamed("VEVENT")) == 0 && o.Comp == "VEVENT" {
		return nil, errBadStorage
	}
	return obj, nil
}

func roleName(r role) string {
	switch r {
	case roleOrganizer:
		return "organizer"
	case roleAttendee:
		return "attendee"
	}
	return ""
}

func statusOf(c *ical.Component) string {
	if p := c.Prop("STATUS"); p != nil {
		return cut(strings.ToUpper(p.Value), 40)
	}
	return ""
}

// propText is a text property's value, unescaped, without control characters but line breaks, and cut.
func propText(c *ical.Component, name string, max int) string {
	p := c.Prop(name)
	if p == nil {
		return ""
	}
	return cut(cleanText(ical.UnescapeText(p.Value)), max)
}

// cleanText drops control characters other than the line break and the tab.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}

// cut is s cut to at most max bytes at a UTF-8 boundary.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// recorder is the response of a PUT made for the control plane: only its status and headers are read.
type recorder struct {
	header http.Header
	status int
	// body keeps the start of the answer, where an error names its precondition (direct.go reads it).
	body bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if room := 4096 - r.body.Len(); room > 0 {
		r.body.Write(b[:min(len(b), room)])
	}
	return len(b), nil
}
func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
}

// Now is the server's clock in Unix seconds, for the callers of Invitations.
func (s *Server) Now() int64 { return s.now().Unix() }
