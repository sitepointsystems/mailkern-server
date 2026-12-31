// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// An event of the calendar store as the Calendar class shows it ([MS-ASCAL], work item #780). The event is the
// iCalendar object CalDAV and JMAP keep; this file reads its master VEVENT (and the overrides, as exceptions) into
// the fields ActiveSync has, and writes a device's change back into the object.
//
// As with contacts (contact.go), a change is a merge: each field is compared with the field as the object shows it,
// and only one that differs touches the object, so an event a device sends back unchanged is not written, and what
// ActiveSync cannot say (an RRULE it has no form for, attachments, X- properties, alarms after the first) stays.
//
//	SUMMARY, LOCATION, DESCRIPTION     Subject, Location, the body
//	DTSTART, DTEND or DURATION         StartTime, EndTime (UTC), AllDayEvent for a DATE, and TimeZone: the rules of
//	                                   the start's zone in its year (tzblob.go)
//	CLASS                              Sensitivity: PUBLIC 0, PRIVATE 2, CONFIDENTIAL 3
//	TRANSP, X-MICROSOFT-CDO-BUSYSTATUS BusyStatus: free 0, tentative 1, busy 2, out of office 3, elsewhere 4
//	the first VALARM before the start  Reminder, in minutes
//	CATEGORIES                         Categories
//	ORGANIZER, ATTENDEE                OrganizerEmail, OrganizerName, Attendees (Email, Name, AttendeeStatus from
//	                                   PARTSTAT, AttendeeType from ROLE and CUTYPE), MeetingStatus, ResponseType and
//	                                   ResponseRequested (the account's own PARTSTAT and RSVP)
//	RRULE                              Recurrence, when ActiveSync has a form for it (one of daily, weekly, monthly by
//	                                   day or by weekday, yearly by day or by weekday); another rule is not given
//	EXDATE, overrides (RECURRENCE-ID)  Exceptions: Deleted, or the instance's own start, end, subject, location,
//	                                   body, reminder, busy status and all-day flag
//	UID, DTSTAMP                       UID, DtStamp

// The calendar time form ([MS-ASCAL] 2.2.2.36: compact, UTC).
const calTimeLayout = "20060102T150405Z"

func calTime(t time.Time) string { return t.UTC().Format(calTimeLayout) }

type attendee struct {
	Email, Name  string
	Status, Type int
}

// easRecur is a Recurrence ([MS-ASCAL] 2.2.2.38).
type easRecur struct {
	Type, Interval, Occurrences        int
	DayOfWeek, DayOfMonth, WeekOfMonth int
	MonthOfYear, FirstDayOfWeek        int
	Until                              time.Time
	hasFirstDay                        bool
}

// calException is one exception; a nil field is the master's.
type calException struct {
	Instance          time.Time // the instance's original start
	Deleted           bool
	Subject, Location *string
	Body              *string
	Start, End        *time.Time
	AllDay            *bool
	Reminder, Busy    *int
}

type calItem struct {
	Subject, Location, Body string
	Start, End              time.Time
	AllDay                  bool
	TZ                      tzBlob
	DtStamp                 time.Time
	UID                     string
	Sensitivity, Busy       int
	Reminder                int // -1: none
	Categories              []string
	OrgEmail, OrgName       string
	MeetingStatus           int
	Attendees               []attendee
	ResponseType            int // -1: none
	ResponseRequested       bool
	Recur                   *easRecur
	Exceptions              []calException
	received                bool // of a device's event: somebody else's meeting
	// sent is what a device's ApplicationData held, by element name
	sent map[string]bool
}

// master is the event's main VEVENT: the one without RECURRENCE-ID, or the first.
func master(cal *ical.Component) *ical.Component {
	var first *ical.Component
	for _, c := range cal.ChildrenNamed("VEVENT") {
		if first == nil {
			first = c
		}
		if c.Prop("RECURRENCE-ID") == nil {
			return c
		}
	}
	return first
}

func overrides(cal *ical.Component, m *ical.Component) []*ical.Component {
	var out []*ical.Component
	for _, c := range cal.ChildrenNamed("VEVENT") {
		if c != m && c.Prop("RECURRENCE-ID") != nil {
			out = append(out, c)
		}
	}
	return out
}

func textProp(c *ical.Component, name string) string {
	if p := c.Prop(name); p != nil {
		return strings.TrimSpace(strings.ReplaceAll(ical.UnescapeText(p.Value), "\r\n", "\n"))
	}
	return ""
}

func calAddr(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 7 && strings.EqualFold(v[:7], "mailto:") {
		v = v[7:]
	}
	return strings.ToLower(v)
}

// span is a component's start and end: instants, whether it is all day, and the zone of its start (nil for UTC or
// floating).
type span struct {
	start, end time.Time
	allDay     bool
	loc        *time.Location
	tzid       string
	ok         bool
}

func compSpan(c *ical.Component, z *ical.Zones) span {
	var s span
	p := c.Prop("DTSTART")
	if p == nil {
		return s
	}
	dt, err := p.DateTime()
	if err != nil {
		return s
	}
	s.ok = true
	if dt.DateOnly {
		s.allDay = true
		s.start = time.Date(dt.Year, time.Month(dt.Month), dt.Day, 0, 0, 0, 0, time.UTC)
	} else {
		t, _ := z.Instant(dt)
		s.start = time.Unix(t, 0).UTC()
		if dt.TZID != "" {
			s.loc, s.tzid = z.Location(dt.TZID), dt.TZID
		}
	}
	s.end = s.start
	if e := c.Prop("DTEND"); e != nil {
		if edt, err := e.DateTime(); err == nil {
			if edt.DateOnly {
				s.end = time.Date(edt.Year, time.Month(edt.Month), edt.Day, 0, 0, 0, 0, time.UTC)
			} else {
				t, _ := z.Instant(edt)
				s.end = time.Unix(t, 0).UTC()
			}
		}
	} else if d := c.Prop("DURATION"); d != nil {
		if dur, err := ical.ParseDuration(d.Value); err == nil {
			days, secs := dur.Nominal()
			if s.loc != nil {
				s.end = s.start.In(s.loc).AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second).UTC()
			} else {
				s.end = s.start.AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second)
			}
		}
	} else if s.allDay {
		s.end = s.start.AddDate(0, 0, 1)
	}
	if s.end.Before(s.start) {
		s.end = s.start
	}
	return s
}

func compBusy(c *ical.Component) int {
	if v := textProp(c, "X-MICROSOFT-CDO-BUSYSTATUS"); v != "" {
		switch strings.ToUpper(v) {
		case "FREE":
			return 0
		case "TENTATIVE":
			return 1
		case "OOF":
			return 3
		case "WORKINGELSEWHERE":
			return 4
		}
		return 2
	}
	if strings.EqualFold(textProp(c, "TRANSP"), "TRANSPARENT") {
		return 0
	}
	if strings.EqualFold(textProp(c, "STATUS"), "TENTATIVE") {
		return 1
	}
	return 2
}

// reminderAlarm is the first VALARM that rings at or before the start, and its minutes before.
func reminderAlarm(c *ical.Component, start time.Time) (int, *ical.Component) {
	for _, a := range c.ChildrenNamed("VALARM") {
		p := a.Prop("TRIGGER")
		if p == nil {
			continue
		}
		if v, _ := p.Param("VALUE"); strings.EqualFold(v, "DATE-TIME") {
			dt, err := ical.ParseDateTime(p.Value)
			if err != nil || !dt.UTC {
				continue
			}
			t := utcTime(dt)
			if m := int(start.Sub(t) / time.Minute); m >= 0 && !start.IsZero() {
				return m, a
			}
			continue
		}
		if rel, _ := p.Param("RELATED"); strings.EqualFold(rel, "END") {
			continue
		}
		d, err := ical.ParseDuration(p.Value)
		if err != nil {
			continue
		}
		days, secs := d.Nominal()
		total := days*86400 + secs
		if total <= 0 {
			return int(-total / 60), a
		}
	}
	return -1, nil
}

func compSensitivity(c *ical.Component) int {
	switch strings.ToUpper(textProp(c, "CLASS")) {
	case "PRIVATE":
		return 2
	case "CONFIDENTIAL":
		return 3
	}
	return 0
}

func compCategories(c *ical.Component) []string {
	var out []string
	for _, p := range c.PropsNamed("CATEGORIES") {
		for _, v := range ical.SplitText(p.Value) {
			if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

var partstatStatus = map[string]int{"ACCEPTED": 3, "TENTATIVE": 2, "DECLINED": 4, "NEEDS-ACTION": 5}

func compAttendees(c *ical.Component) []attendee {
	var out []attendee
	for _, p := range c.PropsNamed("ATTENDEE") {
		a := attendee{Email: calAddr(p.Value), Type: 1}
		if a.Email == "" {
			continue
		}
		a.Name, _ = p.Param("CN")
		ps, _ := p.Param("PARTSTAT")
		a.Status = partstatStatus[strings.ToUpper(ps)]
		role, _ := p.Param("ROLE")
		cut, _ := p.Param("CUTYPE")
		switch {
		case strings.EqualFold(cut, "RESOURCE") || strings.EqualFold(cut, "ROOM"):
			a.Type = 3
		case strings.EqualFold(role, "OPT-PARTICIPANT") || strings.EqualFold(role, "NON-PARTICIPANT"):
			a.Type = 2
		}
		out = append(out, a)
	}
	return out
}

// eventItem reads an event for the account me (its address, lower case), with its aliases: the account's answer is
// read on the alias an invitation was sent to.
func eventItem(cal *ical.Component, me string, aliases ...string) calItem {
	it := calItem{Busy: 2, Reminder: -1, ResponseType: -1}
	m := master(cal)
	if m == nil {
		return it
	}
	z := ical.NewZones(cal, nil)
	sp := compSpan(m, z)
	it.Start, it.End, it.AllDay = sp.start, sp.end, sp.allDay
	if sp.loc != nil {
		it.TZ = blobFor(sp.loc, sp.start.In(sp.loc).Year())
	}
	it.Subject, it.Location, it.Body = textProp(m, "SUMMARY"), textProp(m, "LOCATION"), textProp(m, "DESCRIPTION")
	if p := m.Prop("DTSTAMP"); p != nil {
		if dt, err := ical.ParseDateTime(p.Value); err == nil && dt.UTC {
			it.DtStamp = utcTime(dt)
		}
	}
	if p := m.Prop("UID"); p != nil {
		it.UID = p.Value
	}
	it.Sensitivity, it.Busy = compSensitivity(m), compBusy(m)
	it.Reminder, _ = reminderAlarm(m, it.Start)
	it.Categories = compCategories(m)
	it.Attendees = compAttendees(m)
	if o := m.Prop("ORGANIZER"); o != nil {
		it.OrgEmail = calAddr(o.Value)
		it.OrgName, _ = o.Param("CN")
	}
	if len(it.Attendees) > 0 {
		if it.OrgEmail == "" || it.OrgEmail == me {
			it.MeetingStatus, it.ResponseType = 1, 1
		} else {
			it.MeetingStatus, it.ResponseType = 3, 0
			// the account's own answer: on its address, else on the alias it was invited by (#1229)
			self := me
			if !slices.ContainsFunc(m.PropsNamed("ATTENDEE"), func(p *ical.Property) bool { return calAddr(p.Value) == me }) {
				for _, p := range m.PropsNamed("ATTENDEE") {
					if a := calAddr(p.Value); slices.ContainsFunc(aliases, func(al string) bool { return strings.EqualFold(al, a) }) {
						self = a
						break
					}
				}
			}
			for _, p := range m.PropsNamed("ATTENDEE") {
				if calAddr(p.Value) != self {
					continue
				}
				ps, _ := p.Param("PARTSTAT")
				it.ResponseType = map[string]int{"TENTATIVE": 2, "ACCEPTED": 3, "DECLINED": 4}[strings.ToUpper(ps)]
				if it.ResponseType == 0 {
					it.ResponseType = 5
				}
				rsvp, _ := p.Param("RSVP")
				it.ResponseRequested = strings.EqualFold(rsvp, "TRUE")
			}
		}
		if strings.EqualFold(textProp(m, "STATUS"), "CANCELLED") {
			it.MeetingStatus += 4
		}
	}
	if p := m.Prop("RRULE"); p != nil && m.Prop("RECURRENCE-ID") == nil {
		if r, err := ical.ParseRecur(p.Value); err == nil {
			it.Recur = toEASRecur(r, sp)
		}
	}
	if it.Recur != nil {
		it.Exceptions = eventExceptions(cal, m, z, sp, it)
	}
	return it
}

// localOf is t on the clock of the event's start zone (UTC for an all-day or UTC event).
func localOf(t time.Time, sp span) time.Time {
	if sp.loc != nil {
		return t.In(sp.loc)
	}
	return t.UTC()
}

var weekdayBit = map[string]int{"SU": 1, "MO": 2, "TU": 4, "WE": 8, "TH": 16, "FR": 32, "SA": 64}
var dayNames = []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}

func dayMask(days []ical.WeekdayNum) int {
	m := 0
	for _, d := range days {
		m |= weekdayBit[d.Day]
	}
	return m
}

// toEASRecur is the Recurrence of an RRULE, or nil when ActiveSync has no form for it.
func toEASRecur(r ical.Recur, sp span) *easRecur {
	if r.BySecond != nil || r.ByMinute != nil || r.ByHour != nil || r.ByYearDay != nil || r.ByWeekNo != nil || len(r.BySetPos) > 1 || len(r.ByMonth) > 1 {
		return nil
	}
	start := localOf(sp.start, sp)
	e := &easRecur{Interval: max(r.Interval, 1), Occurrences: r.Count}
	if r.WKST != "" {
		e.FirstDayOfWeek, e.hasFirstDay = slices.Index(dayNames, r.WKST), true
	}
	ordinal := false
	for _, d := range r.ByDay {
		ordinal = ordinal || d.N != 0
	}
	setpos := 0
	if len(r.BySetPos) == 1 {
		setpos = r.BySetPos[0]
	}
	week := func(n int) (int, bool) {
		switch {
		case n == -1:
			return 5, true
		case n >= 1 && n <= 4:
			return n, true
		}
		return 0, false
	}
	switch r.Freq {
	case "DAILY":
		if r.ByMonthDay != nil || r.ByMonth != nil || ordinal || setpos != 0 {
			return nil
		}
		e.Type = 0
		e.DayOfWeek = dayMask(r.ByDay)
	case "WEEKLY":
		if r.ByMonthDay != nil || r.ByMonth != nil || ordinal || setpos != 0 {
			return nil
		}
		e.Type = 1
		e.DayOfWeek = dayMask(r.ByDay)
		if e.DayOfWeek == 0 {
			e.DayOfWeek = 1 << int(start.Weekday())
		}
	case "MONTHLY", "YEARLY":
		if r.Freq == "MONTHLY" && r.ByMonth != nil {
			return nil
		}
		yearly := r.Freq == "YEARLY"
		if yearly {
			e.MonthOfYear = int(start.Month())
			if len(r.ByMonth) == 1 {
				e.MonthOfYear = r.ByMonth[0]
			}
		}
		switch {
		case len(r.ByMonthDay) > 1 || len(r.ByMonthDay) == 1 && (r.ByMonthDay[0] < 1 || r.ByDay != nil):
			return nil
		case len(r.ByMonthDay) == 1:
			e.Type, e.DayOfMonth = 2, r.ByMonthDay[0]
		case len(r.ByDay) == 1 && ordinal && setpos == 0:
			w, ok := week(r.ByDay[0].N)
			if !ok {
				return nil
			}
			e.Type, e.WeekOfMonth, e.DayOfWeek = 3, w, dayMask(r.ByDay)
		case len(r.ByDay) >= 1 && !ordinal && setpos != 0:
			w, ok := week(setpos)
			if !ok {
				return nil
			}
			e.Type, e.WeekOfMonth, e.DayOfWeek = 3, w, dayMask(r.ByDay)
		case r.ByDay == nil && setpos == 0:
			e.Type, e.DayOfMonth = 2, start.Day()
		default:
			return nil
		}
		if yearly {
			e.Type += 3 // 2 becomes 5, 3 becomes 6
		}
	default:
		return nil
	}
	if r.Until != nil {
		u := *r.Until
		switch {
		case u.DateOnly:
			e.Until = time.Date(u.Year, time.Month(u.Month), u.Day, start.Hour(), start.Minute(), start.Second(), 0, start.Location()).UTC()
		case u.UTC:
			e.Until = time.Date(u.Year, time.Month(u.Month), u.Day, u.Hour, u.Minute, u.Second, 0, time.UTC)
		default:
			e.Until = time.Date(u.Year, time.Month(u.Month), u.Day, u.Hour, u.Minute, u.Second, 0, start.Location()).UTC()
		}
	}
	return e
}

// rrule writes a Recurrence as an RRULE for an event starting at start (local), all day or not.
func (e *easRecur) rrule(allDay bool) string {
	r := ical.Recur{}
	if e.Interval > 1 {
		r.Interval = e.Interval
	}
	if e.Occurrences > 0 {
		r.Count = e.Occurrences
	}
	days := func(mask, n int) []ical.WeekdayNum {
		var out []ical.WeekdayNum
		for _, d := range []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"} {
			if mask&weekdayBit[d] != 0 {
				out = append(out, ical.WeekdayNum{N: n, Day: d})
			}
		}
		return out
	}
	weekN := e.WeekOfMonth
	if weekN == 5 {
		weekN = -1
	}
	monthly := func() {
		switch e.Type % 3 {
		case 2: // 2 and 5: by day of the month
			if e.DayOfMonth > 0 {
				r.ByMonthDay = []int{e.DayOfMonth}
			}
		case 0: // 3 and 6: by weekday
			if d := days(e.DayOfWeek, 0); len(d) == 1 {
				r.ByDay = days(e.DayOfWeek, weekN)
			} else if len(d) > 1 {
				r.ByDay, r.BySetPos = d, []int{weekN}
			}
		}
	}
	switch e.Type {
	case 0:
		r.Freq = "DAILY"
		if e.DayOfWeek != 0 {
			r.ByDay = days(e.DayOfWeek, 0)
		}
	case 1:
		r.Freq = "WEEKLY"
		r.ByDay = days(e.DayOfWeek, 0)
	case 2, 3:
		r.Freq = "MONTHLY"
		monthly()
	default:
		r.Freq = "YEARLY"
		if e.MonthOfYear >= 1 && e.MonthOfYear <= 12 {
			r.ByMonth = []int{e.MonthOfYear}
		}
		monthly()
	}
	if e.hasFirstDay && e.FirstDayOfWeek >= 0 && e.FirstDayOfWeek <= 6 && e.Type == 1 {
		r.WKST = dayNames[e.FirstDayOfWeek]
	}
	if !e.Until.IsZero() && r.Count == 0 {
		var u ical.DateTime
		if allDay {
			l := e.Until.UTC()
			u = ical.DateTime{Year: l.Year(), Month: int(l.Month()), Day: l.Day(), DateOnly: true}
		} else {
			u = ical.FromUnix(e.Until.Unix())
		}
		r.Until = &u
	}
	return r.String()
}

// sameRecur compares two Recurrences as rules: the interval 1 the same as none, the end by its day.
func sameRecur(a, b *easRecur) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	day := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("20060102")
	}
	return a.Type == b.Type && max(a.Interval, 1) == max(b.Interval, 1) && a.Occurrences == b.Occurrences &&
		a.DayOfWeek == b.DayOfWeek && a.DayOfMonth == b.DayOfMonth && a.WeekOfMonth == b.WeekOfMonth &&
		(a.Type < 5 || a.MonthOfYear == b.MonthOfYear) && day(a.Until) == day(b.Until)
}

// eventExceptions are the deleted instances (EXDATE) and the overrides of a recurring event.
func eventExceptions(cal, m *ical.Component, z *ical.Zones, sp span, it calItem) []calException {
	var out []calException
	for _, p := range m.PropsNamed("EXDATE") {
		dts, err := p.DateTimes()
		if err != nil {
			continue
		}
		for _, dt := range dts {
			out = append(out, calException{Instance: instantOf(dt, z), Deleted: true})
		}
	}
	for _, o := range overrides(cal, m) {
		rid, err := o.Prop("RECURRENCE-ID").DateTime()
		if err != nil {
			continue
		}
		osp := compSpan(o, z)
		x := calException{Instance: instantOf(rid, z)}
		if osp.ok {
			s, e := osp.start, osp.end
			x.Start, x.End = &s, &e
			if osp.allDay != it.AllDay {
				ad := osp.allDay
				x.AllDay = &ad
			}
		}
		if v := textProp(o, "SUMMARY"); v != it.Subject {
			x.Subject = &v
		}
		if v := textProp(o, "LOCATION"); v != it.Location {
			x.Location = &v
		}
		if v := textProp(o, "DESCRIPTION"); v != it.Body {
			x.Body = &v
		}
		if v, _ := reminderAlarm(o, osp.start); v != it.Reminder {
			x.Reminder = &v
		}
		if v := compBusy(o); v != it.Busy {
			x.Busy = &v
		}
		out = append(out, x)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Instance.Before(out[j].Instance) })
	return out
}

func instantOf(dt ical.DateTime, z *ical.Zones) time.Time {
	if dt.DateOnly {
		return time.Date(dt.Year, time.Month(dt.Month), dt.Day, 0, 0, 0, 0, time.UTC)
	}
	t, _ := z.Instant(dt)
	return time.Unix(t, 0).UTC()
}

// maxEventUID is the longest UID a device is sent ([MS-ASCAL] 2.2.2.46).
const maxEventUID = 300

// eventNodes are the ApplicationData of an event for a device of the protocol version.
func eventNodes(it calItem, opts syncOptions, version string) *Node {
	d := E("AirSync:ApplicationData")
	add := func(name, v string) { d.Children = append(d.Children, T(name, v)) }
	tz := it.TZ
	if it.AllDay {
		tz = utcBlob
	}
	add("Calendar:TimeZone", tz.encode())
	add("Calendar:DtStamp", calTime(orNow(it.DtStamp)))
	add("Calendar:StartTime", calTime(it.Start))
	if it.Subject != "" {
		add("Calendar:Subject", it.Subject)
	}
	if it.UID != "" && len(it.UID) <= maxEventUID {
		add("Calendar:UID", it.UID)
	}
	if it.OrgEmail != "" && len(it.Attendees) > 0 {
		if it.OrgName != "" {
			add("Calendar:OrganizerName", it.OrgName)
		}
		add("Calendar:OrganizerEmail", it.OrgEmail)
	}
	if len(it.Attendees) > 0 {
		at := E("Calendar:Attendees")
		for _, a := range it.Attendees {
			n := E("Calendar:Attendee", T("Calendar:Email", a.Email))
			name := a.Name
			if name == "" {
				name = a.Email
			}
			n.Children = append(n.Children, T("Calendar:Name", name), T("Calendar:AttendeeStatus", strconv.Itoa(a.Status)), T("Calendar:AttendeeType", strconv.Itoa(a.Type)))
			at.Children = append(at.Children, n)
		}
		d.Children = append(d.Children, at)
	}
	if it.Location != "" {
		d.Children = append(d.Children, locationNode(it.Location, version))
	}
	add("Calendar:EndTime", calTime(it.End))
	if it.Recur != nil {
		d.Children = append(d.Children, recurNode(it.Recur))
	}
	if b := textBody(it.Body, opts); b != nil {
		d.Children = append(d.Children, b)
	}
	add("Calendar:Sensitivity", strconv.Itoa(it.Sensitivity))
	add("Calendar:BusyStatus", strconv.Itoa(it.Busy))
	if it.AllDay {
		add("Calendar:AllDayEvent", "1")
	} else {
		add("Calendar:AllDayEvent", "0")
	}
	if it.Reminder >= 0 {
		add("Calendar:Reminder", strconv.Itoa(it.Reminder))
	}
	if len(it.Exceptions) > 0 {
		ex := E("Calendar:Exceptions")
		for _, x := range it.Exceptions {
			ex.Children = append(ex.Children, exceptionNode(x, opts, version))
		}
		d.Children = append(d.Children, ex)
	}
	if len(it.Categories) > 0 {
		cats := E("Calendar:Categories")
		for _, c := range it.Categories {
			cats.Children = append(cats.Children, T("Calendar:Category", c))
		}
		d.Children = append(d.Children, cats)
	}
	add("Calendar:MeetingStatus", strconv.Itoa(it.MeetingStatus))
	if it.ResponseType >= 0 {
		add("Calendar:ResponseRequested", map[bool]string{true: "1", false: "0"}[it.ResponseRequested])
		add("Calendar:ResponseType", strconv.Itoa(it.ResponseType))
	}
	return d
}

// locationNode is the location: Calendar:Location before 16.0, AirSyncBase:Location from it ([MS-ASAIRS] 2.2.2.27).
func locationNode(v, version string) *Node {
	if isV16(version) {
		return E("AirSyncBase:Location", T("AirSyncBase:DisplayName", v))
	}
	return T("Calendar:Location", v)
}

func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now()
	}
	return t
}

func recurNode(r *easRecur) *Node {
	n := E("Calendar:Recurrence", T("Calendar:Type", strconv.Itoa(r.Type)))
	add := func(name string, v int) {
		if v > 0 {
			n.Children = append(n.Children, T(name, strconv.Itoa(v)))
		}
	}
	if !r.Until.IsZero() {
		n.Children = append(n.Children, T("Calendar:Until", calTime(r.Until)))
	}
	add("Calendar:Occurrences", r.Occurrences)
	add("Calendar:Interval", max(r.Interval, 1))
	add("Calendar:DayOfWeek", r.DayOfWeek)
	add("Calendar:DayOfMonth", r.DayOfMonth)
	add("Calendar:WeekOfMonth", r.WeekOfMonth)
	add("Calendar:MonthOfYear", r.MonthOfYear)
	if r.hasFirstDay {
		n.Children = append(n.Children, T("Calendar:FirstDayOfWeek", strconv.Itoa(r.FirstDayOfWeek)))
	}
	return n
}

func exceptionNode(x calException, opts syncOptions, version string) *Node {
	n := E("Calendar:Exception")
	if isV16(version) {
		n.Children = append(n.Children, T("AirSyncBase:InstanceId", easTime(x.Instance)))
	} else {
		n.Children = append(n.Children, T("Calendar:ExceptionStartTime", calTime(x.Instance)))
	}
	if x.Deleted {
		n.Children = append(n.Children, T("Calendar:Deleted", "1"))
		return n
	}
	if x.Subject != nil {
		n.Children = append(n.Children, T("Calendar:Subject", *x.Subject))
	}
	if x.Start != nil {
		n.Children = append(n.Children, T("Calendar:StartTime", calTime(*x.Start)))
	}
	if x.End != nil {
		n.Children = append(n.Children, T("Calendar:EndTime", calTime(*x.End)))
	}
	if x.Location != nil {
		n.Children = append(n.Children, locationNode(*x.Location, version))
	}
	if x.Body != nil {
		if b := textBody(*x.Body, opts); b != nil {
			n.Children = append(n.Children, b)
		}
	}
	if x.Busy != nil {
		n.Children = append(n.Children, T("Calendar:BusyStatus", strconv.Itoa(*x.Busy)))
	}
	if x.AllDay != nil {
		n.Children = append(n.Children, T("Calendar:AllDayEvent", map[bool]string{true: "1", false: "0"}[*x.AllDay]))
	}
	if x.Reminder != nil && *x.Reminder >= 0 {
		n.Children = append(n.Children, T("Calendar:Reminder", strconv.Itoa(*x.Reminder)))
	}
	return n
}

// deviceEvent reads a device's ApplicationData of an event.
func deviceEvent(app *Node) calItem {
	it := calItem{Busy: 2, Reminder: -1, ResponseType: -1, sent: map[string]bool{}}
	tzOK := false
	for _, c := range app.childrenOrNil() {
		it.sent[c.Name] = true
		v := strings.TrimSpace(c.Text)
		switch c.Name {
		case "Calendar:TimeZone":
			it.TZ, tzOK = decodeTZ(v)
		case "Calendar:StartTime":
			it.Start, _ = parseEASTime(v)
		case "Calendar:EndTime":
			it.End, _ = parseEASTime(v)
		case "Calendar:AllDayEvent":
			it.AllDay = v == "1"
		case "Calendar:Subject":
			it.Subject = v
		case "Calendar:Location":
			it.Location = v
		case "AirSyncBase:Location": // 16.x
			it.Location = strings.TrimSpace(c.ChildText("AirSyncBase:DisplayName"))
			it.sent["Calendar:Location"] = true
		case "AirSyncBase:Body":
			it.Body = bodyText(c)
		case "Calendar:Body":
			it.Body = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
			it.sent["AirSyncBase:Body"] = true
		case "Calendar:UID", "Calendar:ClientUid":
			if it.UID == "" {
				it.UID = v
			}
		case "Calendar:Sensitivity":
			it.Sensitivity, _ = strconv.Atoi(v)
		case "Calendar:BusyStatus":
			it.Busy, _ = strconv.Atoi(v)
		case "Calendar:Reminder":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < 1<<20 {
				it.Reminder = n
			}
		case "Calendar:MeetingStatus":
			it.MeetingStatus, _ = strconv.Atoi(v)
		case "Calendar:ResponseType":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 5 {
				it.ResponseType = n
			}
		case "Calendar:OrganizerEmail":
			it.OrgEmail = calAddr(v)
		case "Calendar:OrganizerName":
			it.OrgName = v
		case "Calendar:Categories":
			for _, cat := range c.Children {
				if s := strings.TrimSpace(cat.Text); s != "" && !slices.Contains(it.Categories, s) {
					it.Categories = append(it.Categories, s)
				}
			}
		case "Calendar:Attendees":
			for _, a := range c.Children {
				at := attendee{Email: calAddr(bareAddress(a.ChildText("Calendar:Email"))), Name: strings.TrimSpace(a.ChildText("Calendar:Name")), Type: 1}
				at.Status, _ = strconv.Atoi(a.ChildText("Calendar:AttendeeStatus"))
				if t, err := strconv.Atoi(a.ChildText("Calendar:AttendeeType")); err == nil && t >= 1 && t <= 3 {
					at.Type = t
				}
				if at.Email != "" && strings.Contains(at.Email, "@") {
					it.Attendees = append(it.Attendees, at)
				}
			}
		case "Calendar:Recurrence":
			it.Recur = deviceRecur(c)
		case "Calendar:Exceptions":
			for _, x := range c.Children {
				if ex, ok := deviceException(x); ok {
					it.Exceptions = append(it.Exceptions, ex)
				}
			}
		}
	}
	if !tzOK {
		it.TZ = utcBlob
	}
	if it.End.Before(it.Start) {
		it.End = it.Start
	}
	return it
}

func deviceRecur(c *Node) *easRecur {
	r := &easRecur{}
	num := func(name string) int {
		n, _ := strconv.Atoi(c.ChildText(name))
		return n
	}
	t, err := strconv.Atoi(c.ChildText("Calendar:Type"))
	if err != nil || t < 0 || t > 6 || t == 4 {
		return nil
	}
	r.Type, r.Interval, r.Occurrences = t, num("Calendar:Interval"), num("Calendar:Occurrences")
	r.DayOfWeek, r.DayOfMonth, r.WeekOfMonth, r.MonthOfYear = num("Calendar:DayOfWeek")&127, num("Calendar:DayOfMonth"), num("Calendar:WeekOfMonth"), num("Calendar:MonthOfYear")
	if s := c.ChildText("Calendar:FirstDayOfWeek"); s != "" {
		r.FirstDayOfWeek, r.hasFirstDay = num("Calendar:FirstDayOfWeek"), true
	}
	if u := c.ChildText("Calendar:Until"); u != "" {
		r.Until, _ = parseEASTime(u)
	}
	if r.Interval < 0 || r.Interval > 999 || r.Occurrences < 0 || r.Occurrences > 999 || r.DayOfMonth < 0 || r.DayOfMonth > 31 ||
		r.WeekOfMonth < 0 || r.WeekOfMonth > 5 || r.MonthOfYear < 0 || r.MonthOfYear > 12 {
		return nil
	}
	if (r.Type == 1 || r.Type == 3 || r.Type == 6) && r.DayOfWeek == 0 {
		return nil
	}
	if (r.Type == 3 || r.Type == 6) && r.WeekOfMonth == 0 {
		return nil
	}
	return r
}

func deviceException(x *Node) (calException, bool) {
	var ex calException
	inst := x.ChildText("Calendar:ExceptionStartTime")
	if inst == "" {
		inst = x.ChildText("AirSyncBase:InstanceId")
	}
	t, ok := parseEASTime(inst)
	if !ok {
		return ex, false
	}
	ex.Instance = t
	ex.Deleted = x.ChildText("Calendar:Deleted") == "1"
	for _, c := range x.Children {
		v := strings.TrimSpace(c.Text)
		switch c.Name {
		case "Calendar:Subject":
			ex.Subject = &v
		case "Calendar:Location":
			ex.Location = &v
		case "AirSyncBase:Location":
			l := strings.TrimSpace(c.ChildText("AirSyncBase:DisplayName"))
			ex.Location = &l
		case "AirSyncBase:Body":
			b := bodyText(c)
			ex.Body = &b
		case "Calendar:StartTime":
			if t, ok := parseEASTime(v); ok {
				ex.Start = &t
			}
		case "Calendar:EndTime":
			if t, ok := parseEASTime(v); ok {
				ex.End = &t
			}
		case "Calendar:AllDayEvent":
			b := v == "1"
			ex.AllDay = &b
		case "Calendar:Reminder":
			if n, err := strconv.Atoi(v); err == nil {
				ex.Reminder = &n
			}
		case "Calendar:BusyStatus":
			if n, err := strconv.Atoi(v); err == nil {
				ex.Busy = &n
			}
		}
	}
	return ex, true
}

// --- writing ---

// eventEditor changes an iCalendar object for a device's change.
type eventEditor struct {
	cal     *ical.Component
	m       *ical.Component
	z       *ical.Zones
	me      string
	changed bool
	// timesChanged and the like ask for a new SEQUENCE when the account organizes a meeting
	matters bool
}

func setText(c *ical.Component, name, v string) {
	var kept []ical.Property
	done := false
	for _, p := range c.Props {
		if p.Name != name {
			kept = append(kept, p)
			continue
		}
		if !done && v != "" {
			p.Value = ical.EscapeText(v)
			kept = append(kept, p)
			done = true
		}
	}
	if !done && v != "" {
		kept = append(kept, ical.Property{Name: name, Value: ical.EscapeText(v)})
	}
	c.Props = kept
}

func removeProps(c *ical.Component, names ...string) {
	var kept []ical.Property
	for _, p := range c.Props {
		if !slices.Contains(names, p.Name) {
			kept = append(kept, p)
		}
	}
	c.Props = kept
}

func setProp(c *ical.Component, p ical.Property) {
	for i := range c.Props {
		if c.Props[i].Name == p.Name {
			c.Props[i] = p
			return
		}
	}
	c.Props = append(c.Props, p)
}

// zoneFor picks how an event starting at start in the device's zone b is written: the TZID it has now when that
// zone has b's rules, an IANA zone with them, UTC for a zone that is UTC, or a VTIMEZONE of the blob's own.
func (e *eventEditor) zoneFor(b tzBlob, start time.Time) (tzid string, loc *time.Location) {
	year := b.wall(start).Year()
	if p := e.m.Prop("DTSTART"); p != nil {
		if dt, err := p.DateTime(); err == nil && dt.TZID != "" {
			if l := e.z.Location(dt.TZID); l != nil && sameRules(blobFor(l, year), b) {
				return dt.TZID, l
			}
		}
	}
	if !b.hasDST() && b.Bias == 0 && b.StdBias == 0 {
		return "", nil
	}
	if n := ianaFor(b, year); n != "" {
		if n == "UTC" {
			return "", nil
		}
		l := ical.IANALocation(n)
		e.ensureVTimezone(n, blobFor(l, year), year)
		return n, l
	}
	id := b.customTZID()
	e.ensureVTimezone(id, b, year)
	return id, nil
}

func (e *eventEditor) ensureVTimezone(tzid string, b tzBlob, year int) {
	for _, c := range e.cal.ChildrenNamed("VTIMEZONE") {
		if p := c.Prop("TZID"); p != nil && p.Value == tzid {
			return
		}
	}
	vtz := b.vtimezone(tzid, year)
	// VTIMEZONEs go before the events
	i := 0
	for i < len(e.cal.Children) && e.cal.Children[i].Name == "VTIMEZONE" {
		i++
	}
	e.cal.Children = slices.Insert(e.cal.Children, i, vtz)
	e.z = ical.NewZones(e.cal, nil)
}

// dateTimeProp writes the instant t as the property name: a DATE for all day, local time with TZID, or UTC.
func dateTimeProp(name string, t time.Time, allDay bool, tzid string, loc *time.Location, b tzBlob) ical.Property {
	if allDay {
		return ical.Property{Name: name, Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE"}}}, Value: t.Format("20060102")}
	}
	if tzid == "" {
		return ical.Property{Name: name, Value: calTime(t)}
	}
	var w time.Time
	if loc != nil {
		w = t.In(loc)
	} else {
		w = b.wall(t)
	}
	return ical.Property{Name: name, Params: []ical.Param{{Name: "TZID", Values: []string{tzid}}}, Value: w.Format("20060102T150405")}
}

// allDayDate is the date a device's all-day time means: its local midnight in the device's zone.
func allDayDate(t time.Time, b tzBlob) time.Time {
	w := b.wall(t).Add(12 * time.Hour)
	return time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, time.UTC)
}

// setTimes writes the start and end of a component.
func (e *eventEditor) setTimes(c *ical.Component, start, end time.Time, allDay bool, b tzBlob) {
	removeProps(c, "DURATION")
	if allDay {
		s, en := allDayDate(start, b), allDayDate(end, b)
		if !en.After(s) {
			en = s.AddDate(0, 0, 1)
		}
		setProp(c, dateTimeProp("DTSTART", s, true, "", nil, b))
		setProp(c, dateTimeProp("DTEND", en, true, "", nil, b))
		return
	}
	tzid, loc := e.zoneFor(b, start)
	setProp(c, dateTimeProp("DTSTART", start, false, tzid, loc, b))
	setProp(c, dateTimeProp("DTEND", end, false, tzid, loc, b))
}

// setReminder sets the first reminder of c to minutes before the start (-1 removes it).
func setReminder(c *ical.Component, minutes int, start time.Time) {
	_, alarm := reminderAlarm(c, start)
	if minutes < 0 {
		if alarm != nil {
			c.Children = slices.DeleteFunc(c.Children, func(x *ical.Component) bool { return x == alarm })
		}
		return
	}
	trig := ical.Duration{Negative: minutes > 0, Minutes: minutes % 60, Hours: minutes / 60 % 24, Days: minutes / 1440}
	if minutes == 0 {
		trig = ical.Duration{Seconds: 0}
	}
	tv := trig.String()
	if alarm != nil {
		removeProps(alarm, "TRIGGER")
		alarm.Props = append(alarm.Props, ical.Property{Name: "TRIGGER", Value: tv})
		return
	}
	c.Children = append(c.Children, &ical.Component{Name: "VALARM", Props: []ical.Property{
		{Name: "ACTION", Value: "DISPLAY"}, {Name: "DESCRIPTION", Value: "Reminder"}, {Name: "TRIGGER", Value: tv}}})
}

func setBusy(c *ical.Component, busy int) {
	removeProps(c, "X-MICROSOFT-CDO-BUSYSTATUS")
	switch busy {
	case 0:
		setProp(c, ical.Property{Name: "TRANSP", Value: "TRANSPARENT"})
	case 1, 3, 4:
		setProp(c, ical.Property{Name: "TRANSP", Value: "OPAQUE"})
		c.Props = append(c.Props, ical.Property{Name: "X-MICROSOFT-CDO-BUSYSTATUS", Value: map[int]string{1: "TENTATIVE", 3: "OOF", 4: "WORKINGELSEWHERE"}[busy]})
	default:
		setProp(c, ical.Property{Name: "TRANSP", Value: "OPAQUE"})
	}
}

func setSensitivity(c *ical.Component, s int) {
	switch s {
	case 2:
		setProp(c, ical.Property{Name: "CLASS", Value: "PRIVATE"})
	case 3:
		setProp(c, ical.Property{Name: "CLASS", Value: "CONFIDENTIAL"})
	default:
		if c.Prop("CLASS") != nil {
			setProp(c, ical.Property{Name: "CLASS", Value: "PUBLIC"})
		}
	}
}

func setCategories(c *ical.Component, cats []string) {
	removeProps(c, "CATEGORIES")
	if len(cats) == 0 {
		return
	}
	esc := make([]string, len(cats))
	for i, x := range cats {
		esc[i] = ical.EscapeText(x)
	}
	c.Props = append(c.Props, ical.Property{Name: "CATEGORIES", Value: strings.Join(esc, ",")})
}

func sameAttendees(a, b []attendee) bool {
	key := func(l []attendee) []string {
		var out []string
		for _, x := range l {
			out = append(out, x.Email+"|"+strconv.Itoa(x.Type))
		}
		sort.Strings(out)
		return out
	}
	return slices.Equal(key(a), key(b))
}

// setAttendees makes the ATTENDEE lines the device's list: kept where the address is still there (with its answer),
// added for a new one, removed for one taken off. A meeting without an ORGANIZER gets the account.
func (e *eventEditor) setAttendees(list []attendee) {
	byEmail := map[string]attendee{}
	for _, a := range list {
		byEmail[a.Email] = a
	}
	var kept []ical.Property
	seen := map[string]bool{}
	for _, p := range e.m.Props {
		if p.Name != "ATTENDEE" {
			kept = append(kept, p)
			continue
		}
		addr := calAddr(p.Value)
		a, ok := byEmail[addr]
		if !ok || seen[addr] {
			continue
		}
		seen[addr] = true
		if a.Name != "" && a.Name != a.Email {
			p.Params = append(withoutICalParam(p.Params, "CN"), ical.Param{Name: "CN", Values: []string{a.Name}})
		}
		kept = append(kept, p)
	}
	for _, a := range list {
		if seen[a.Email] {
			continue
		}
		seen[a.Email] = true
		role := "REQ-PARTICIPANT"
		params := []ical.Param{}
		switch a.Type {
		case 2:
			role = "OPT-PARTICIPANT"
		case 3:
			params = append(params, ical.Param{Name: "CUTYPE", Values: []string{"RESOURCE"}})
		}
		if a.Name != "" && a.Name != a.Email {
			params = append(params, ical.Param{Name: "CN", Values: []string{a.Name}})
		}
		params = append(params, ical.Param{Name: "ROLE", Values: []string{role}}, ical.Param{Name: "PARTSTAT", Values: []string{"NEEDS-ACTION"}}, ical.Param{Name: "RSVP", Values: []string{"TRUE"}})
		kept = append(kept, ical.Property{Name: "ATTENDEE", Params: params, Value: "mailto:" + a.Email})
	}
	e.m.Props = kept
	if len(list) > 0 && e.m.Prop("ORGANIZER") == nil {
		e.m.Props = append(e.m.Props, ical.Property{Name: "ORGANIZER", Value: "mailto:" + e.me})
	}
	if len(list) == 0 {
		removeProps(e.m, "ORGANIZER")
	}
}

func withoutICalParam(ps []ical.Param, name string) []ical.Param {
	var out []ical.Param
	for _, p := range ps {
		if p.Name != name {
			out = append(out, p)
		}
	}
	return out
}

// mergeEvent applies a device's event to the object for the account me. supported, when not nil, is the elements the
// device said it supports; one it does not and left out is kept. It reports whether the object changed.
func mergeEvent(cal *ical.Component, dev calItem, me string, supported map[string]bool) bool {
	m := master(cal)
	if m == nil {
		return false
	}
	cur := eventItem(cal, me)
	e := &eventEditor{cal: cal, m: m, z: ical.NewZones(cal, nil), me: me}
	keep := func(name string) bool { return !dev.sent[name] && supported != nil && !supported[name] }
	if !keep("Calendar:Subject") && dev.Subject != cur.Subject {
		setText(m, "SUMMARY", dev.Subject)
		e.changed, e.matters = true, true
	}
	if !keep("Calendar:Location") && dev.Location != cur.Location {
		setText(m, "LOCATION", dev.Location)
		e.changed, e.matters = true, true
	}
	// a body left out is unchanged: devices leave it out when they did not edit it (or got it truncated); an
	// empty one clears it. Filled in here, the exceptions (which inherit it) compare right too.
	if !dev.sent["AirSyncBase:Body"] {
		dev.Body = cur.Body
	}
	if dev.Body != cur.Body {
		setText(m, "DESCRIPTION", dev.Body)
		e.changed = true
	}
	timesSent := dev.sent["Calendar:StartTime"]
	sameTimes := dev.AllDay == cur.AllDay && dev.Start.Equal(cur.Start) && dev.End.Equal(cur.End)
	if dev.AllDay && cur.AllDay {
		sameTimes = allDayDate(dev.Start, dev.TZ).Equal(cur.Start) && allDayDate(dev.End, dev.TZ).Equal(cur.End)
	}
	if timesSent && !sameTimes && !dev.Start.IsZero() {
		e.setTimes(m, dev.Start, dev.End, dev.AllDay, dev.TZ)
		e.changed, e.matters = true, true
	}
	if dev.sent["Calendar:Sensitivity"] && dev.Sensitivity != cur.Sensitivity {
		setSensitivity(m, dev.Sensitivity)
		e.changed = true
	}
	if dev.sent["Calendar:BusyStatus"] && dev.Busy != cur.Busy && dev.Busy >= 0 && dev.Busy <= 4 {
		setBusy(m, dev.Busy)
		e.changed = true
	}
	if !keep("Calendar:Reminder") && dev.Reminder != cur.Reminder {
		start := cur.Start
		if e.changed {
			start = compSpan(m, e.z).start
		}
		setReminder(m, dev.Reminder, start)
		e.changed = true
	}
	if !keep("Calendar:Categories") && !slices.Equal(dev.Categories, cur.Categories) {
		setCategories(m, dev.Categories)
		e.changed = true
	}
	// a recurrence ActiveSync cannot say is not shown, so a device that leaves it out leaves it as it is
	unshown := cur.Recur == nil && m.Prop("RRULE") != nil
	if !keep("Calendar:Recurrence") && !sameRecur(dev.Recur, cur.Recur) && !(unshown && dev.Recur == nil) {
		removeProps(m, "RRULE")
		if dev.Recur != nil {
			m.Props = append(m.Props, ical.Property{Name: "RRULE", Value: dev.Recur.rrule(compSpan(m, e.z).allDay)})
		} else {
			removeProps(m, "EXDATE", "RDATE")
			cal.Children = slices.DeleteFunc(cal.Children, func(c *ical.Component) bool { return c.Name == "VEVENT" && c != m && c.Prop("RECURRENCE-ID") != nil })
		}
		e.changed, e.matters = true, true
	}
	if m.Prop("RRULE") != nil && !keep("Calendar:Exceptions") {
		cur = eventItem(cal, me)
		// compared as the device was shown them: an override without a description or an alarm reads as "none"
		// here, but on the wire it has no element, which a device reads as the master's
		if shown := deviceEvent(eventNodes(cur, syncOptions{}, "16.1")); !sameExceptions(dev, shown) {
			e.setExceptions(dev, cur)
			e.changed, e.matters = true, true
		}
	}
	if !keep("Calendar:Attendees") && !sameAttendees(dev.Attendees, cur.Attendees) && (cur.OrgEmail == "" || cur.OrgEmail == me) {
		e.setAttendees(dev.Attendees)
		e.changed, e.matters = true, true
	}
	if dev.sent["Calendar:MeetingStatus"] && (dev.MeetingStatus == 5 || dev.MeetingStatus == 7) && cur.MeetingStatus&4 == 0 {
		setProp(m, ical.Property{Name: "STATUS", Value: "CANCELLED"})
		e.changed, e.matters = true, true
	}
	if e.changed && e.matters && m.Prop("ATTENDEE") != nil && (cur.OrgEmail == "" || cur.OrgEmail == me) {
		seq := 0
		if p := m.Prop("SEQUENCE"); p != nil {
			seq, _ = strconv.Atoi(p.Value)
		}
		setProp(m, ical.Property{Name: "SEQUENCE", Value: strconv.Itoa(seq + 1)})
	}
	if e.changed {
		setProp(m, ical.Property{Name: "DTSTAMP", Value: calTime(time.Now())})
	}
	return e.changed
}

// effective is an exception's value of a field, or the master's.
func effective[T comparable](v *T, def T) T {
	if v != nil {
		return *v
	}
	return def
}

// sameExceptions compares the exceptions as the instances they make.
func sameExceptions(dev, cur calItem) bool {
	key := func(it calItem, base calItem) []string {
		var out []string
		dur := base.End.Sub(base.Start)
		for _, x := range it.Exceptions {
			if x.Deleted {
				out = append(out, x.Instance.UTC().Format(calTimeLayout)+"|deleted")
				continue
			}
			s := effective(x.Start, x.Instance)
			en := effective(x.End, s.Add(dur))
			out = append(out, strings.Join([]string{x.Instance.UTC().Format(calTimeLayout), calTime(s), calTime(en),
				effective(x.Subject, base.Subject), effective(x.Location, base.Location), effective(x.Body, base.Body),
				strconv.Itoa(effective(x.Reminder, base.Reminder)), strconv.Itoa(effective(x.Busy, base.Busy))}, "|"))
		}
		sort.Strings(out)
		return out
	}
	return slices.Equal(key(dev, dev), key(cur, cur))
}

// ridProp is the RECURRENCE-ID or EXDATE value of an instance, in the form of the master's DTSTART.
func (e *eventEditor) ridProp(name string, inst time.Time) ical.Property {
	p := e.m.Prop("DTSTART")
	dt, _ := p.DateTime()
	switch {
	case dt.DateOnly:
		return ical.Property{Name: name, Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE"}}}, Value: inst.UTC().Format("20060102")}
	case dt.TZID != "":
		if loc := e.z.Location(dt.TZID); loc != nil {
			return ical.Property{Name: name, Params: []ical.Param{{Name: "TZID", Values: []string{dt.TZID}}}, Value: inst.In(loc).Format("20060102T150405")}
		}
	}
	return ical.Property{Name: name, Value: calTime(inst)}
}

// setExceptions makes the deleted instances and the overrides the device's.
func (e *eventEditor) setExceptions(dev, cur calItem) {
	removeProps(e.m, "EXDATE")
	byInst := map[int64]*ical.Component{}
	for _, o := range overrides(e.cal, e.m) {
		if rid, err := o.Prop("RECURRENCE-ID").DateTime(); err == nil {
			byInst[instantOf(rid, e.z).Unix()] = o
		}
	}
	keep := map[*ical.Component]bool{}
	sp := compSpan(e.m, e.z)
	dur := sp.end.Sub(sp.start)
	for _, x := range dev.Exceptions {
		if x.Deleted {
			e.m.Props = append(e.m.Props, e.ridProp("EXDATE", x.Instance))
			continue
		}
		o := byInst[x.Instance.Unix()]
		if o == nil {
			o = &ical.Component{Name: "VEVENT"}
			for _, p := range e.m.Props {
				switch p.Name {
				case "RRULE", "RDATE", "EXDATE", "RECURRENCE-ID", "DTSTART", "DTEND", "DURATION":
				default:
					o.Props = append(o.Props, p)
				}
			}
			for _, a := range e.m.Children {
				o.Children = append(o.Children, cloneComp(a))
			}
			o.Props = append(o.Props, e.ridProp("RECURRENCE-ID", x.Instance))
			e.cal.Children = append(e.cal.Children, o)
			s := effective(x.Start, x.Instance)
			e.setTimes(o, s, effective(x.End, s.Add(dur)), effective(x.AllDay, sp.allDay), e.masterBlob(dev.TZ, sp))
		}
		keep[o] = true
		osp := compSpan(o, e.z)
		s := effective(x.Start, osp.start)
		en := effective(x.End, s.Add(osp.end.Sub(osp.start)))
		ad := effective(x.AllDay, osp.allDay)
		if !s.Equal(osp.start) || !en.Equal(osp.end) || ad != osp.allDay {
			e.setTimes(o, s, en, ad, e.masterBlob(dev.TZ, sp))
		}
		if x.Subject != nil && *x.Subject != textProp(o, "SUMMARY") {
			setText(o, "SUMMARY", *x.Subject)
		}
		if x.Location != nil && *x.Location != textProp(o, "LOCATION") {
			setText(o, "LOCATION", *x.Location)
		}
		if x.Body != nil && *x.Body != textProp(o, "DESCRIPTION") {
			setText(o, "DESCRIPTION", *x.Body)
		}
		if x.Busy != nil && *x.Busy != compBusy(o) {
			setBusy(o, *x.Busy)
		}
		if x.Reminder != nil {
			if r, _ := reminderAlarm(o, s); r != *x.Reminder {
				setReminder(o, *x.Reminder, s)
			}
		}
	}
	e.cal.Children = slices.DeleteFunc(e.cal.Children, func(c *ical.Component) bool {
		return c.Name == "VEVENT" && c != e.m && c.Prop("RECURRENCE-ID") != nil && !keep[c]
	})
}

func cloneComp(c *ical.Component) *ical.Component {
	out := &ical.Component{Name: c.Name, Props: slices.Clone(c.Props)}
	for _, ch := range c.Children {
		out.Children = append(out.Children, cloneComp(ch))
	}
	return out
}

// newEvent makes the object of an event a device added, for the account me. One of another organizer (received, meeting.go)
// stays that organizer's, with the answers the device knows: the account is its organizer only when it says so.
func newEvent(dev calItem, me string) *ical.Component {
	uid := dev.UID
	if uid == "" || len(uid) > 255 || strings.ContainsAny(uid, "\r\n") {
		uid = newUUID()
	}
	m := &ical.Component{Name: "VEVENT", Props: []ical.Property{{Name: "UID", Value: uid}, {Name: "DTSTAMP", Value: calTime(time.Now())}}}
	cal := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: "-//Mailkern//ActiveSync//EN"}}, Children: []*ical.Component{m}}
	if dev.Start.IsZero() {
		dev.Start = time.Now().UTC().Truncate(time.Hour)
		dev.End = dev.Start.Add(time.Hour)
		dev.sent["Calendar:StartTime"] = true
	}
	if !dev.sent["Calendar:StartTime"] {
		dev.sent["Calendar:StartTime"] = true
	}
	e := &eventEditor{cal: cal, m: m, z: ical.NewZones(cal, nil), me: me}
	e.setTimes(m, dev.Start, dev.End, dev.AllDay, dev.TZ)
	if dev.received && len(dev.Attendees) > 0 {
		e.setAttendees(dev.Attendees)
		removeProps(m, "ORGANIZER")
		if dev.OrgEmail != "" && !strings.ContainsAny(dev.OrgEmail, "\r\n") {
			o := ical.Property{Name: "ORGANIZER", Value: "mailto:" + dev.OrgEmail}
			if dev.OrgName != "" {
				o.Params = []ical.Param{{Name: "CN", Values: []string{dev.OrgName}}}
			}
			m.Props = append(m.Props, o)
		}
		for _, at := range dev.Attendees {
			for i := range m.Props {
				if p := &m.Props[i]; p.Name == "ATTENDEE" && calAddr(p.Value) == at.Email && statusPartstat[at.Status] != "" {
					p.Params = append(withoutICalParam(p.Params, "PARTSTAT"), ical.Param{Name: "PARTSTAT", Values: []string{statusPartstat[at.Status]}})
				}
			}
		}
	}
	mergeEvent(cal, dev, me, nil)
	removeProps(m, "SEQUENCE")
	return cal
}

// masterBlob is the zone an override is written in: the master's, so its times read in the same zone, else the
// device's.
func (e *eventEditor) masterBlob(dev tzBlob, sp span) tzBlob {
	if sp.loc != nil {
		return blobFor(sp.loc, sp.start.In(sp.loc).Year())
	}
	if sp.ok && !sp.allDay {
		return utcBlob
	}
	return dev
}

// utcTime is a UTC DATE-TIME as a time.
func utcTime(dt ical.DateTime) time.Time {
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, min(dt.Second, 59), 0, time.UTC)
}

func itoa(n int) string { return strconv.Itoa(n) }
