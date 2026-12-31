// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// A to-do of the calendar store as the Tasks class shows it ([MS-ASTASK], work item #781). The task is the VTODO
// object CalDAV clients keep (the iPhone's Reminders over CalDAV among them); this file reads its master VTODO into
// the fields ActiveSync has, and writes a device's change back into the object. As with events (calendar.go), a
// change is a merge: a field is written only when it differs from the field as the device was shown it, so a task
// sent back unchanged is not written, and what ActiveSync cannot say (X- properties, alarms after the first,
// attachments, relations, a recurrence rule it has no form for) stays.
//
//	SUMMARY, DESCRIPTION           Subject, the body
//	DTSTART, DUE                   StartDate and UtcStartDate, DueDate and UtcDueDate: the instant in UTC, and its wall
//	                               clock in the time's own zone written as if it were UTC (the Exchange form). A date
//	                               (VALUE=DATE) is its midnight in both. A device's date at midnight is written back as
//	                               a date, another time as UTC.
//	STATUS, COMPLETED              Complete (STATUS:COMPLETED or a COMPLETED time), DateCompleted
//	PRIORITY                       Importance: 1 to 4 high (2), 5 or none normal (1), 6 to 9 low (0); written back as
//	                               1, none and 9, as the iPhone's Reminders writes high, none and low
//	CLASS                          Sensitivity: PUBLIC 0, PRIVATE 2, CONFIDENTIAL 3
//	CATEGORIES                     Categories
//	the first VALARM               ReminderSet and ReminderTime: its moment, from an absolute TRIGGER or one relative
//	                               to DTSTART (RELATED=START, the default; to DUE when there is no DTSTART) or DUE
//	                               (RELATED=END); written back as an absolute TRIGGER in UTC
//	RRULE                          Recurrence, when ActiveSync has a form for it (as for events), from DTSTART or, with
//	                               none, DUE; Regenerate and DeadOccur are always 0
//
// A recurring task the device marks complete is not completed as a whole, as on Exchange: the occurrence is kept as
// a completed task of its own (a copy without the rule), and the task moves on to its next occurrence. With none
// left, the task itself is completed.

// taskDate is a start or due date: the instant, and its wall clock written as UTC; zero for none.
type taskDate struct {
	UTC, Local time.Time
	DateOnly   bool
	loc        *time.Location // the zone of a DATE-TIME with a TZID that resolves
}

func (d taskDate) none() bool { return d.UTC.IsZero() }

type taskItem struct {
	Subject, Body string
	Categories    []string
	Complete      bool
	Completed     time.Time
	Start, Due    taskDate
	Importance    int
	Sensitivity   int
	Reminder      time.Time // zero: no reminder
	Recur         *easRecur
	RecurStart    time.Time // the wall clock of the recurrence's first occurrence
	// sent is what a device's ApplicationData held, by element name
	sent map[string]bool
}

// todoMaster is the to-do's main VTODO: the one without RECURRENCE-ID, or the first.
func todoMaster(cal *ical.Component) *ical.Component {
	var first *ical.Component
	for _, c := range cal.ChildrenNamed("VTODO") {
		if first == nil {
			first = c
		}
		if c.Prop("RECURRENCE-ID") == nil {
			return c
		}
	}
	return first
}

// readTaskDate reads DTSTART or DUE.
func readTaskDate(c *ical.Component, name string, z *ical.Zones) taskDate {
	p := c.Prop(name)
	if p == nil {
		return taskDate{}
	}
	dt, err := p.DateTime()
	if err != nil || dt.Year < 1 || dt.Year > 9999 {
		return taskDate{}
	}
	wall := time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, min(dt.Second, 59), 0, time.UTC)
	d := taskDate{Local: wall, UTC: wall, DateOnly: dt.DateOnly}
	if dt.DateOnly || dt.UTC || dt.TZID == "" {
		return d
	}
	if t, exact := z.Instant(dt); exact {
		d.UTC = time.Unix(t, 0).UTC()
		d.loc = z.Location(dt.TZID)
	}
	return d
}

// taskReminder is the moment of the first alarm, zero for none.
func taskReminder(c *ical.Component, start, due taskDate) (time.Time, *ical.Component) {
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
			if t := utcTime(dt); inRange(t) {
				return t, a
			}
			continue
		}
		d, err := ical.ParseDuration(p.Value)
		if err != nil {
			continue
		}
		base := start
		if rel, _ := p.Param("RELATED"); strings.EqualFold(rel, "END") || base.none() {
			base = due
		}
		if base.none() {
			continue
		}
		days, secs := d.Nominal()
		if days > 3e6 || days < -3e6 || secs > 9e9 || secs < -9e9 {
			continue
		}
		if t := base.UTC.AddDate(0, 0, int(days)).Add(time.Duration(secs) * time.Second); inRange(t) {
			return t, a
		}
	}
	return time.Time{}, nil
}

func compImportance(c *ical.Component) int {
	n, err := strconv.Atoi(strings.TrimSpace(textProp(c, "PRIORITY")))
	switch {
	case err != nil || n == 0 || n == 5:
		return 1
	case n >= 1 && n <= 4:
		return 2
	case n >= 6 && n <= 9:
		return 0
	}
	return 1
}

// taskOf reads a to-do object.
func taskOf(cal *ical.Component) taskItem {
	it := taskItem{Importance: 1}
	m := todoMaster(cal)
	if m == nil {
		return it
	}
	z := ical.NewZones(cal, nil)
	it.Subject, it.Body = textProp(m, "SUMMARY"), textProp(m, "DESCRIPTION")
	it.Start, it.Due = readTaskDate(m, "DTSTART", z), readTaskDate(m, "DUE", z)
	if p := m.Prop("COMPLETED"); p != nil {
		if dt, err := ical.ParseDateTime(p.Value); err == nil && dt.UTC {
			it.Complete, it.Completed = true, utcTime(dt)
		}
	}
	if strings.EqualFold(textProp(m, "STATUS"), "COMPLETED") {
		it.Complete = true
	}
	it.Importance, it.Sensitivity = compImportance(m), compSensitivity(m)
	it.Categories = compCategories(m)
	it.Reminder, _ = taskReminder(m, it.Start, it.Due)
	base := it.Start
	if base.none() {
		base = it.Due
	}
	if p := m.Prop("RRULE"); p != nil && m.Prop("RECURRENCE-ID") == nil && !base.none() {
		if r, err := ical.ParseRecur(p.Value); err == nil {
			// a rule a device could not send back is not shown, so it stays as it is (mergeTask)
			if e := toEASRecur(r, span{start: base.UTC, end: base.UTC, allDay: base.DateOnly, loc: base.loc, ok: true}); validTaskRecur(e) {
				it.Recur, it.RecurStart = e, base.Local
			}
		}
	}
	return it
}

// inRange: a time ActiveSync's date form can carry (years 1 to 9999).
func inRange(t time.Time) bool { return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999 }

// validTaskRecur tells whether a Recurrence is one deviceTaskRecur reads.
func validTaskRecur(r *easRecur) bool {
	return r != nil && r.Type >= 0 && r.Type <= 6 && r.Type != 4 && r.Interval >= 0 && r.Interval <= 999 && r.Occurrences >= 0 && r.Occurrences <= 999 &&
		r.DayOfMonth >= 0 && r.DayOfMonth <= 31 && r.WeekOfMonth >= 0 && r.WeekOfMonth <= 5 && r.MonthOfYear >= 0 && r.MonthOfYear <= 12 &&
		!((r.Type == 1 || r.Type == 3 || r.Type == 6) && r.DayOfWeek&127 == 0) && !((r.Type == 3 || r.Type == 6) && r.WeekOfMonth == 0) &&
		(r.Until.IsZero() || inRange(r.Until)) && (!r.hasFirstDay || r.FirstDayOfWeek >= 0 && r.FirstDayOfWeek <= 6)
}

// taskNodes are the ApplicationData of a task.
func taskNodes(it taskItem, opts syncOptions) *Node {
	d := E("AirSync:ApplicationData")
	add := func(name, v string) { d.Children = append(d.Children, T(name, v)) }
	if b := textBody(it.Body, opts); b != nil {
		d.Children = append(d.Children, b)
	}
	if it.Complete {
		add("Tasks:Complete", "1")
		add("Tasks:DateCompleted", easTime(orNow(it.Completed)))
	} else {
		add("Tasks:Complete", "0")
	}
	if !it.Due.none() {
		add("Tasks:DueDate", easTime(it.Due.Local))
		add("Tasks:UtcDueDate", easTime(it.Due.UTC))
	}
	add("Tasks:Importance", strconv.Itoa(it.Importance))
	if r := it.Recur; r != nil {
		n := E("Tasks:Recurrence", T("Tasks:Recurrence_Type", strconv.Itoa(r.Type)), T("Tasks:Recurrence_Start", easTime(it.RecurStart)))
		num := func(name string, v int) {
			if v > 0 {
				n.Children = append(n.Children, T(name, strconv.Itoa(v)))
			}
		}
		if !r.Until.IsZero() {
			n.Children = append(n.Children, T("Tasks:Recurrence_Until", easTime(r.Until)))
		}
		num("Tasks:Recurrence_Occurrences", r.Occurrences)
		num("Tasks:Recurrence_Interval", max(r.Interval, 1))
		num("Tasks:Recurrence_DayOfMonth", r.DayOfMonth)
		num("Tasks:Recurrence_DayOfWeek", r.DayOfWeek)
		num("Tasks:Recurrence_WeekOfMonth", r.WeekOfMonth)
		num("Tasks:Recurrence_MonthOfYear", r.MonthOfYear)
		n.Children = append(n.Children, T("Tasks:Recurrence_Regenerate", "0"), T("Tasks:Recurrence_DeadOccur", "0"))
		if r.hasFirstDay {
			n.Children = append(n.Children, T("Tasks:FirstDayOfWeek", strconv.Itoa(r.FirstDayOfWeek)))
		}
		d.Children = append(d.Children, n)
	}
	if it.Reminder.IsZero() {
		add("Tasks:ReminderSet", "0")
	} else {
		add("Tasks:ReminderSet", "1")
		add("Tasks:ReminderTime", easTime(it.Reminder))
	}
	add("Tasks:Sensitivity", strconv.Itoa(it.Sensitivity))
	if !it.Start.none() {
		add("Tasks:StartDate", easTime(it.Start.Local))
		add("Tasks:UtcStartDate", easTime(it.Start.UTC))
	}
	add("Tasks:Subject", it.Subject)
	if len(it.Categories) > 0 {
		cats := E("Tasks:Categories")
		for _, c := range it.Categories {
			cats.Children = append(cats.Children, T("Tasks:Category", c))
		}
		d.Children = append(d.Children, cats)
	}
	return d
}

// deviceTask reads a device's ApplicationData of a task.
func deviceTask(app *Node) taskItem {
	it := taskItem{Importance: 1, sent: map[string]bool{}}
	var dueLocal, dueUTC, startLocal, startUTC time.Time
	for _, c := range app.childrenOrNil() {
		it.sent[c.Name] = true
		v := strings.TrimSpace(c.Text)
		switch c.Name {
		case "Tasks:Subject":
			it.Subject = v
		case "AirSyncBase:Body":
			it.Body = bodyText(c)
		case "Tasks:Body": // before 12.0; not served, read all the same
			it.Body = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
			it.sent["AirSyncBase:Body"] = true
		case "Tasks:Complete":
			it.Complete = v == "1"
		case "Tasks:DateCompleted":
			it.Completed, _ = parseEASTime(v)
		case "Tasks:DueDate":
			dueLocal, _ = parseEASTime(v)
		case "Tasks:UtcDueDate":
			dueUTC, _ = parseEASTime(v)
			it.sent["Tasks:DueDate"] = true
		case "Tasks:StartDate":
			startLocal, _ = parseEASTime(v)
		case "Tasks:UtcStartDate":
			startUTC, _ = parseEASTime(v)
			it.sent["Tasks:StartDate"] = true
		case "Tasks:Importance":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 2 {
				it.Importance = n
			}
		case "Tasks:Sensitivity":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 3 {
				it.Sensitivity = n
			}
		case "Tasks:ReminderSet":
			it.sent["Tasks:ReminderTime"] = true
		case "Tasks:ReminderTime":
			it.Reminder, _ = parseEASTime(v)
		case "Tasks:Categories":
			for _, cat := range c.Children {
				if s := strings.TrimSpace(cat.Text); s != "" && !slices.Contains(it.Categories, s) {
					it.Categories = append(it.Categories, s)
				}
			}
		case "Tasks:Recurrence":
			it.Recur, it.RecurStart = deviceTaskRecur(c)
		}
	}
	if app.ChildText("Tasks:ReminderSet") != "1" {
		it.Reminder = time.Time{}
	}
	it.Due, it.Start = deviceDatePair(dueLocal, dueUTC), deviceDatePair(startLocal, startUTC)
	if !it.Complete {
		it.Completed = time.Time{}
	}
	return it
}

// deviceDatePair is a date a device sent: its local and UTC forms (either may be missing). A local midnight is a
// date.
func deviceDatePair(local, utc time.Time) taskDate {
	switch {
	case local.IsZero() && utc.IsZero():
		return taskDate{}
	case local.IsZero():
		local = utc
	case utc.IsZero():
		utc = local
	}
	d := taskDate{Local: local, UTC: utc}
	if local.Hour() == 0 && local.Minute() == 0 && local.Second() == 0 {
		d.DateOnly = true
	}
	return d
}

func deviceTaskRecur(c *Node) (*easRecur, time.Time) {
	num := func(name string) int {
		n, _ := strconv.Atoi(c.ChildText(name))
		return n
	}
	t, err := strconv.Atoi(c.ChildText("Tasks:Recurrence_Type"))
	if err != nil || t < 0 || t > 6 || t == 4 {
		return nil, time.Time{}
	}
	r := &easRecur{Type: t, Interval: num("Tasks:Recurrence_Interval"), Occurrences: num("Tasks:Recurrence_Occurrences"),
		DayOfWeek: num("Tasks:Recurrence_DayOfWeek") & 127, DayOfMonth: num("Tasks:Recurrence_DayOfMonth"),
		WeekOfMonth: num("Tasks:Recurrence_WeekOfMonth"), MonthOfYear: num("Tasks:Recurrence_MonthOfYear")}
	if c.ChildText("Tasks:FirstDayOfWeek") != "" {
		r.FirstDayOfWeek, r.hasFirstDay = num("Tasks:FirstDayOfWeek"), true
	}
	if u := c.ChildText("Tasks:Recurrence_Until"); u != "" {
		r.Until, _ = parseEASTime(u)
	}
	start, _ := parseEASTime(c.ChildText("Tasks:Recurrence_Start"))
	if !validTaskRecur(r) {
		return nil, time.Time{}
	}
	return r, start
}

// --- writing ---

// sameTaskDate compares a device's date with the date as the device was shown it.
func sameTaskDate(dev, cur taskDate) bool {
	if dev.none() || cur.none() {
		return dev.none() && cur.none()
	}
	if cur.DateOnly {
		return dev.Local.Equal(cur.Local)
	}
	return dev.UTC.Equal(cur.UTC)
}

// setTaskDate writes DTSTART or DUE: a date for a date, else the UTC instant; nothing for none.
func setTaskDate(c *ical.Component, name string, d taskDate) {
	removeProps(c, name)
	switch {
	case d.none():
	case d.DateOnly:
		c.Props = append(c.Props, ical.Property{Name: name, Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE"}}}, Value: d.Local.Format("20060102")})
	default:
		c.Props = append(c.Props, ical.Property{Name: name, Value: calTime(d.UTC)})
	}
}

// setTaskReminder sets the first alarm to ring at t (zero removes it).
func setTaskReminder(c *ical.Component, t time.Time, start, due taskDate) {
	_, alarm := taskReminder(c, start, due)
	if t.IsZero() {
		if alarm != nil {
			c.Children = slices.DeleteFunc(c.Children, func(x *ical.Component) bool { return x == alarm })
		}
		return
	}
	trig := ical.Property{Name: "TRIGGER", Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE-TIME"}}}, Value: calTime(t)}
	if alarm != nil {
		removeProps(alarm, "TRIGGER")
		alarm.Props = append(alarm.Props, trig)
		return
	}
	c.Children = append(c.Children, &ical.Component{Name: "VALARM", Props: []ical.Property{
		{Name: "ACTION", Value: "DISPLAY"}, {Name: "DESCRIPTION", Value: "Reminder"}, trig}})
}

func setImportance(c *ical.Component, n int) {
	removeProps(c, "PRIORITY")
	switch n {
	case 2:
		c.Props = append(c.Props, ical.Property{Name: "PRIORITY", Value: "1"})
	case 0:
		c.Props = append(c.Props, ical.Property{Name: "PRIORITY", Value: "9"})
	}
}

func setComplete(c *ical.Component, done bool, at time.Time) {
	removeProps(c, "COMPLETED", "PERCENT-COMPLETE", "STATUS")
	if done {
		c.Props = append(c.Props, ical.Property{Name: "STATUS", Value: "COMPLETED"}, ical.Property{Name: "COMPLETED", Value: calTime(at)},
			ical.Property{Name: "PERCENT-COMPLETE", Value: "100"})
	} else {
		c.Props = append(c.Props, ical.Property{Name: "STATUS", Value: "NEEDS-ACTION"})
	}
}

// mergeTask applies a device's task to the object. supported, when not nil, is the elements the device said it
// supports; one it does not and left out is kept. It reports whether the object changed, and the completed copy of
// the occurrence when the device completed a recurring task that has another occurrence (the task itself then
// moved on to it).
func mergeTask(cal *ical.Component, dev taskItem, supported map[string]bool, now time.Time) (changed bool, done *ical.Component) {
	m := todoMaster(cal)
	if m == nil {
		return false, nil
	}
	cur := taskOf(cal)
	keep := func(name string) bool { return !dev.sent[name] && supported != nil && !supported[name] }
	if !keep("Tasks:Subject") && dev.Subject != cur.Subject {
		setText(m, "SUMMARY", dev.Subject)
		changed = true
	}
	// a body left out is unchanged (devices leave out a text they did not edit, or got truncated); empty clears it
	if dev.sent["AirSyncBase:Body"] && dev.Body != cur.Body {
		setText(m, "DESCRIPTION", dev.Body)
		changed = true
	}
	start, due := cur.Start, cur.Due
	newStart := !keep("Tasks:StartDate") && !sameTaskDate(dev.Start, cur.Start)
	newDue := !keep("Tasks:DueDate") && !sameTaskDate(dev.Due, cur.Due)
	if newStart {
		start = dev.Start
	}
	if newDue {
		due = dev.Due
	}
	if (newStart || newDue) && !start.none() && !due.none() && start.DateOnly != due.DateOnly {
		// RFC 5545 has DTSTART and DUE both dates or both times: the date becomes the instant it stands for
		start.DateOnly, due.DateOnly, newStart, newDue = false, false, true, true
	}
	if newStart {
		setTaskDate(m, "DTSTART", start)
		changed = true
	}
	if newDue {
		setTaskDate(m, "DUE", due)
		changed = true
	}
	if dev.sent["Tasks:Importance"] && dev.Importance != cur.Importance {
		setImportance(m, dev.Importance)
		changed = true
	}
	if dev.sent["Tasks:Sensitivity"] && dev.Sensitivity != cur.Sensitivity {
		setSensitivity(m, dev.Sensitivity)
		changed = true
	}
	if !keep("Tasks:Categories") && !slices.Equal(dev.Categories, cur.Categories) {
		setCategories(m, dev.Categories)
		changed = true
	}
	if !keep("Tasks:ReminderTime") && !dev.Reminder.Equal(cur.Reminder) {
		z := ical.NewZones(cal, nil)
		setTaskReminder(m, dev.Reminder, readTaskDate(m, "DTSTART", z), readTaskDate(m, "DUE", z))
		changed = true
	}
	// a recurrence ActiveSync cannot say is not shown, so a device that leaves it out leaves it as it is
	unshown := cur.Recur == nil && m.Prop("RRULE") != nil
	if !keep("Tasks:Recurrence") && !sameRecur(dev.Recur, cur.Recur) && !(unshown && dev.Recur == nil) {
		removeProps(m, "RRULE")
		if dev.Recur != nil {
			if m.Prop("DTSTART") == nil {
				// RFC 5545 asks a recurring to-do for DTSTART: the recurrence's start, or the due date
				base := dev.Due
				if !dev.RecurStart.IsZero() {
					base = deviceDatePair(dev.RecurStart, time.Time{})
				}
				if !base.none() {
					setTaskDate(m, "DTSTART", base)
				}
			}
			dateOnly := readTaskDate(m, "DTSTART", ical.NewZones(cal, nil)).DateOnly
			m.Props = append(m.Props, ical.Property{Name: "RRULE", Value: dev.Recur.rrule(dateOnly)})
		} else {
			removeProps(m, "EXDATE", "RDATE")
		}
		changed = true
	}
	if dev.sent["Tasks:Complete"] && dev.Complete != cur.Complete {
		at := dev.Completed
		if at.IsZero() {
			at = now
		}
		if dev.Complete && m.Prop("RRULE") != nil {
			if copyCal, ok := nextOccurrence(cal, m, at); ok {
				done = copyCal
			} else {
				setComplete(m, true, at)
			}
		} else {
			setComplete(m, dev.Complete, at)
		}
		changed = true
	}
	if changed {
		setProp(m, ical.Property{Name: "DTSTAMP", Value: calTime(now)})
		setProp(m, ical.Property{Name: "LAST-MODIFIED", Value: calTime(now)})
	}
	return changed, done
}

// nextOccurrence completes the current occurrence of a recurring to-do: it returns a completed copy of it (a to-do
// of its own, without the recurrence) and moves the master's DTSTART and DUE on to the next occurrence. False when
// there is no next occurrence.
func nextOccurrence(cal, m *ical.Component, at time.Time) (*ical.Component, bool) {
	z := ical.NewZones(cal, nil)
	start := readTaskDate(m, "DTSTART", z)
	if start.none() {
		return nil, false
	}
	var next ical.DateTime
	found := false
	_ = ical.Expand(cal, "VTODO", ical.ExpandOptions{Zones: z, From: ical.AllFrom, To: ical.AllTo}, func(in ical.Instance) bool {
		if in.Override || !in.HasStart {
			return true
		}
		if in.From > start.UTC.Unix() {
			next, found = in.Start, true
			return false
		}
		return true
	})
	if !found {
		return nil, false
	}
	// the completed copy: the occurrence as it is, on its own
	done := cloneComp(m)
	removeProps(done, "RRULE", "RDATE", "EXDATE", "UID")
	done.Props = append([]ical.Property{{Name: "UID", Value: newUUID()}}, done.Props...)
	setComplete(done, true, at)
	copyCal := &ical.Component{Name: "VCALENDAR", Props: slices.Clone(cal.Props), Children: []*ical.Component{done}}
	for _, c := range cal.Children {
		if c.Name == "VTIMEZONE" {
			copyCal.Children = append([]*ical.Component{cloneComp(c)}, copyCal.Children...)
		}
	}
	// the task moves on: DTSTART to the next occurrence, DUE by as much
	due := readTaskDate(m, "DUE", z)
	p := m.Prop("DTSTART")
	shift := int64(0)
	if dt, err := p.DateTime(); err == nil {
		// next is in the form of DTSTART (ical.Instance.Start), so its parameters stay
		shift = wallSeconds(next) - wallSeconds(dt)
		setProp(m, ical.Property{Name: "DTSTART", Params: slices.Clone(p.Params), Value: next.String()})
	}
	if !due.none() {
		if dp := m.Prop("DUE"); dp != nil {
			if dt, err := dp.DateTime(); err == nil {
				setProp(m, ical.Property{Name: "DUE", Params: slices.Clone(dp.Params), Value: dt.Shift(shift).String()})
			}
		}
	}
	// a COUNT counts the occurrences left from DTSTART on
	if rp := m.Prop("RRULE"); rp != nil {
		if r, err := ical.ParseRecur(rp.Value); err == nil && r.Count > 1 {
			r.Count--
			setProp(m, ical.Property{Name: "RRULE", Value: r.String()})
		}
	}
	removeProps(m, "COMPLETED", "PERCENT-COMPLETE")
	setProp(m, ical.Property{Name: "STATUS", Value: "NEEDS-ACTION"})
	return copyCal, true
}

// wallSeconds is a date or date-time's wall clock in seconds.
func wallSeconds(dt ical.DateTime) int64 {
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, dt.Second, 0, time.UTC).Unix()
}

// changeTask merges a device's change into the stored to-do of it. It returns the new ETag,
// and resend when the server changed the task further (a recurring task moved on to its next occurrence: its
// completed occurrence is a new task in the same list). Unchanged is errUnchanged. list is the task list's store id.
func (h *Handler) changeTask(acc ext.Account, list string, it *pimItem, dev taskItem, supported map[string]bool) (string, bool, error) {
	raw, err := h.cals.ReadTask(acc, it.task)
	if err != nil {
		return "", false, err
	}
	cal, err := ical.Parse(raw)
	if err != nil {
		return "", false, err
	}
	changed, done := mergeTask(cal, dev, supported, h.now())
	if !changed {
		return "", false, errUnchanged
	}
	if done != nil {
		data, err := done.Encode()
		if err != nil {
			return "", false, err
		}
		if _, err := h.cals.CreateTask(acc, list, data); err != nil {
			return "", false, err
		}
	}
	data, err := cal.Encode()
	if err != nil {
		return "", false, err
	}
	e, err := h.cals.UpdateTask(acc, it.id, data, it.etag)
	return e.ETag, done != nil, err
}

// newTask makes the object of a task a device added.
func newTask(dev taskItem, now time.Time) *ical.Component {
	m := &ical.Component{Name: "VTODO", Props: []ical.Property{{Name: "UID", Value: newUUID()}, {Name: "DTSTAMP", Value: calTime(now)},
		{Name: "CREATED", Value: calTime(now)}}}
	cal := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: "-//Mailkern//ActiveSync//EN"}},
		Children: []*ical.Component{m}}
	setComplete(m, false, now)
	done := dev.Complete
	dev.Complete = false // a new task is not moved on to a next occurrence: it is completed as it is, below
	mergeTask(cal, dev, nil, now)
	if done {
		at := dev.Completed
		if at.IsZero() {
			at = now
		}
		setComplete(m, true, at)
	}
	return cal
}
