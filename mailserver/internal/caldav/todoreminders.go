// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The reminders of a todo (docs/TODOS.md, "Reminders", work item #2271): the VALARMs of its VTODO that ring at a time.
//
//   - One is written as an iPhone's Reminders writes its own: ACTION:DISPLAY with a TRIGGER that is a moment in UTC.
//     A phone rings for a to-do that has such an alarm; a deadline alone is silent.
//   - One that is given relative to the start or the deadline is read as the moment it stands for. Where that has no
//     moment (a date, a wall time) it is not among Todo.Reminders, and a change of the reminders leaves it.
//   - An alarm for a place (Apple's X-APPLE-PROXIMITY) and one that does nothing (ACTION:NONE) are no reminders here:
//     they are neither read nor changed.

// MaxReminders is the most reminders a change may give a todo.
const MaxReminders = 20

// isReminder tells whether an alarm rings at a time.
func isReminder(a *ical.Component) bool {
	action := a.Prop("ACTION")
	return a.Name == "VALARM" && a.Prop("TRIGGER") != nil && a.Prop("X-APPLE-PROXIMITY") == nil &&
		(action == nil || !strings.EqualFold(action.Value, "NONE"))
}

// alarmMoment is when an alarm of the to-do m rings; false when that is no moment.
func alarmMoment(cal, m, a *ical.Component) (int64, bool) {
	p := a.Prop("TRIGGER")
	var at int64
	if v, _ := p.Param("VALUE"); strings.EqualFold(v, "DATE-TIME") {
		dt, err := ical.ParseDateTime(p.Value)
		if err != nil || !dt.UTC {
			return 0, false
		}
		at = wallOf(dt)
	} else {
		d, err := ical.ParseDuration(p.Value)
		if err != nil {
			return 0, false
		}
		base := readDue(cal, m, "DTSTART")
		if rel, _ := p.Param("RELATED"); strings.EqualFold(rel, "END") || base.kind == dueNone {
			base = readDue(cal, m, "DUE")
		}
		if base.kind != dueMoment {
			return 0, false
		}
		days, seconds := d.Nominal()
		at = base.unix + days*secondsADay + seconds
	}
	y := time.Unix(at, 0).UTC().Year()
	return at, y >= 1 && y <= 9999
}

// remindersOf are the alarms of the to-do m that ring at a moment.
func remindersOf(cal, m *ical.Component) []*ical.Component {
	var out []*ical.Component
	for _, a := range m.Children {
		if isReminder(a) {
			if _, ok := alarmMoment(cal, m, a); ok {
				out = append(out, a)
			}
		}
	}
	return out
}

// readReminders are the moments the to-do m rings at, the earliest first, each once; never nil.
func readReminders(cal, m *ical.Component) []time.Time {
	var at []int64
	for _, a := range remindersOf(cal, m) {
		t, _ := alarmMoment(cal, m, a)
		at = append(at, t)
	}
	slices.Sort(at)
	out := []time.Time{}
	for _, t := range slices.Compact(at) {
		out = append(out, time.Unix(t, 0).UTC())
	}
	return out
}

// setReminders makes the to-do ring at these moments and no others, and tells whether that changed it. An alarm that
// rings at one of them already stays as it is, with its sound and what else a program keeps in it. before are its
// remindersOf from before a change of the deadline, which may have left some of them without a moment.
func setReminders(cal, m *ical.Component, before []*ical.Component, want []time.Time) bool {
	missing := map[int64]bool{}
	for _, t := range want {
		missing[t.Unix()] = true
	}
	var drop []*ical.Component
	for _, a := range m.Children {
		if !isReminder(a) {
			continue
		}
		switch t, ok := alarmMoment(cal, m, a); {
		case ok && missing[t]:
			delete(missing, t)
		case ok || slices.Contains(before, a):
			drop = append(drop, a)
		}
	}
	m.Children = slices.DeleteFunc(m.Children, func(a *ical.Component) bool { return slices.Contains(drop, a) })
	changed := len(drop) > 0
	for _, t := range want {
		if !missing[t.Unix()] {
			continue
		}
		delete(missing, t.Unix())
		changed = true
		m.Children = append(m.Children, &ical.Component{Name: "VALARM", Props: []ical.Property{
			{Name: "UID", Value: newStoreID()}, {Name: "ACTION", Value: "DISPLAY"}, {Name: "DESCRIPTION", Value: "Reminder"},
			{Name: "TRIGGER", Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE-TIME"}}}, Value: utcText(t)},
		}})
	}
	return changed
}

// checkReminders tells whether a change may give these moments.
func checkReminders(list []time.Time) error {
	for _, t := range list {
		if y := t.UTC().Year(); t.Nanosecond() != 0 || y < 1 || y > 9999 {
			return &InvalidTodo{Property: "reminders"}
		}
	}
	if len(list) > MaxReminders {
		return &InvalidTodo{Property: "reminders", TooLong: true}
	}
	return nil
}
