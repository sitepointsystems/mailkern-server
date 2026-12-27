// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func moments(t *testing.T, list ...string) []time.Time {
	t.Helper()
	out := []time.Time{}
	for _, s := range list {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, at)
	}
	return out
}

func wantReminders(t *testing.T, what string, td Todo, list ...string) {
	t.Helper()
	got := []string{}
	for _, at := range td.Reminders {
		got = append(got, at.Format(time.RFC3339))
	}
	if strings.Join(got, " ") != strings.Join(list, " ") {
		t.Errorf("%s: rings at %q, want %q", what, got, list)
	}
}

func valarm(lines ...string) string {
	return "BEGIN:VALARM\n" + strings.Join(lines, "\n") + "\nEND:VALARM"
}

// A to-do made with a reminder has the alarm a phone rings for: what an iPhone's Reminders writes itself.
func TestTodoReminderIsAnAlarm(t *testing.T) {
	ts := newTestServer(t, nil)
	at := moments(t, "2026-12-14T09:00:00Z", "2026-12-13T09:00:00Z", "2026-12-14T09:00:00Z")
	td, err := ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr("Call"), Due: ptr("2026-12-14T09:00:00Z"), Reminders: &at})
	if err != nil {
		t.Fatal(err)
	}
	wantReminders(t, "made", td, "2026-12-13T09:00:00Z", "2026-12-14T09:00:00Z")
	raw := unfold(ts.objectOf(td))
	mustContain(t, raw, "DUE:20261214T090000Z", "BEGIN:VALARM", "ACTION:DISPLAY", "DESCRIPTION:Reminder", "TRIGGER;VALUE=DATE-TIME:20261214T090000Z", "TRIGGER;VALUE=DATE-TIME:20261213T090000Z")
	if n := strings.Count(raw, "BEGIN:VALARM"); n != 2 {
		t.Errorf("%d alarms in %s", n, raw)
	}
	// the same ones again write nothing
	same, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Reminders: &at}, "")
	if err != nil || same.Version != td.Version {
		t.Errorf("%v %+v", err, same)
	}
	none, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Reminders: &[]time.Time{}}, "")
	if err != nil {
		t.Fatal(err)
	}
	wantReminders(t, "none", none)
	mustNotContain(t, unfold(ts.objectOf(td)), "VALARM")

	var invalid *InvalidTodo
	half, many := []time.Time{time.Unix(1, 1)}, make([]time.Time, MaxReminders+1)
	for i := range many {
		many[i] = time.Unix(int64(i), 0)
	}
	for _, list := range [][]time.Time{half, many, {time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}} {
		if _, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Reminders: &list}, ""); !errors.As(err, &invalid) || invalid.Property != "reminders" {
			t.Errorf("%d reminders: %v", len(list), err)
		}
	}
}

// Alarms of other programs are read as moments. A change of the reminders keeps those that ring at a time still
// wanted as they are, and never touches one for a place, one that does nothing or one without a moment.
func TestTodoRemindersOfOtherPrograms(t *testing.T) {
	ts := newTestServer(t, nil)
	snapshot(t, ts, accA)
	place := valarm("ACTION:DISPLAY", "DESCRIPTION:Reminder", "TRIGGER;VALUE=DATE-TIME:19760401T005545Z", "X-APPLE-PROXIMITY:ARRIVE")
	nothing := valarm("ACTION:NONE", "TRIGGER;VALUE=DATE-TIME:19760401T005545Z")
	expect(t, ts.put(defCal+"a.ics", vtodo("a", "SUMMARY:A", "DTSTART;TZID=Europe/Copenhagen:20261214T080000", "DUE;TZID=Europe/Copenhagen:20261214T100000",
		valarm("ACTION:AUDIO", "TRIGGER:-PT15M", "X-SOUND:bell"), valarm("ACTION:DISPLAY", "DESCRIPTION:x", "TRIGGER;RELATED=END:PT0S"), place, nothing)), http.StatusCreated)
	expect(t, ts.put(defCal+"b.ics", vtodo("b", "SUMMARY:B", "DUE;VALUE=DATE:20261214", valarm("ACTION:DISPLAY", "DESCRIPTION:midnight", "TRIGGER:PT0S"))), http.StatusCreated)
	find := func(title string) Todo {
		t.Helper()
		l, err := ts.srv.Todos(accA, time.UTC, TodoFilter{Text: title}, 0, 10)
		if err != nil || len(l.Todos) != 1 {
			t.Fatalf("%v %v", l, err)
		}
		return l.Todos[0].Todo
	}
	a, b := find("A"), find("B")
	wantReminders(t, "a", a, "2026-12-14T06:45:00Z", "2026-12-14T09:00:00Z")
	wantReminders(t, "b", b)

	// a new deadline takes the alarm that is relative to it along
	up, err := ts.srv.UpdateTodo(accA, a.ID, TodoPatch{Due: ptr("2026-12-14T12:00:00Z")}, "")
	if err != nil {
		t.Fatal(err)
	}
	wantReminders(t, "moved", up, "2026-12-14T06:45:00Z", "2026-12-14T12:00:00Z")

	keep := moments(t, "2026-12-14T06:45:00Z", "2026-12-14T11:00:00Z")
	if up, err = ts.srv.UpdateTodo(accA, a.ID, TodoPatch{Reminders: &keep}, ""); err != nil {
		t.Fatal(err)
	}
	wantReminders(t, "set", up, "2026-12-14T06:45:00Z", "2026-12-14T11:00:00Z")
	raw := unfold(ts.objectOf(a))
	mustContain(t, raw, "X-SOUND:bell", "TRIGGER:-PT15M", "X-APPLE-PROXIMITY:ARRIVE", "ACTION:NONE", "TRIGGER;VALUE=DATE-TIME:20261214T110000Z")
	mustNotContain(t, raw, "RELATED=END")

	// with the deadline made a day, the alarm relative to the start has no moment left: the ones given replace it too
	nine := moments(t, "2026-12-15T08:00:00Z")
	if up, err = ts.srv.UpdateTodo(accA, a.ID, TodoPatch{Due: ptr("2026-12-15"), Reminders: &nine}, ""); err != nil {
		t.Fatal(err)
	}
	wantReminders(t, "a day", up, "2026-12-15T08:00:00Z")
	raw = unfold(ts.objectOf(a))
	mustNotContain(t, raw, "X-SOUND:bell", "20261214T110000Z")
	mustContain(t, raw, "X-APPLE-PROXIMITY:ARRIVE", "ACTION:NONE")

	// the whole object sent back as it was read loses no alarm it does not name
	if up, err = ts.srv.UpdateTodo(accA, b.ID, TodoPatch{Title: ptr("B2"), Reminders: &[]time.Time{}}, ""); err != nil {
		t.Fatal(err)
	}
	mustContain(t, unfold(ts.objectOf(up)), "DESCRIPTION:midnight")
}
