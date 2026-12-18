// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

// The to-dos for an extension's tasks (work item #781): a VTODO put over CalDAV is a task of the snapshot with a stable id, read
// as stored; a direct create, update and destroy go through the CalDAV path with its checks; a task list takes
// to-dos only, and a calendar without VTODO takes none.
func TestDirectTasks(t *testing.T) {
	ts := newTestServer(t, nil)
	snapshot(t, ts, accA) // makes the first calendar
	expect(t, ts.put(defCal+"task.ics", todo("task-1", "20270106T090000Z")), http.StatusCreated)
	expect(t, ts.put(defCal+"one.ics", event("one", "20270105T090000Z", "20270105T100000Z")), http.StatusCreated)
	snap := snapshot(t, ts, accA)
	if len(snap.Tasks) != 1 || len(snap.Events) != 1 || snap.Tasks[0].UID != "task-1" || !snap.Calendars[0].Todos || !validEventID(snap.Tasks[0].ID) {
		t.Fatalf("%+v %+v", snap.Tasks, snap.Calendars)
	}
	te := snap.Tasks[0]
	if snap.Task(te.ID) == nil || snap.Task(snap.Events[0].ID) != nil {
		t.Fatal("Task finds by id, and only to-dos")
	}
	raw, err := ts.srv.ReadTask(accA, &te)
	if err != nil || string(raw) != todo("task-1", "20270106T090000Z") {
		t.Fatalf("%q %v", raw, err)
	}
	// Update: the id stays; a stale ETag is refused; the event's id is no task.
	changed := strings.Replace(todo("task-1", "20270107T090000Z"), "SUMMARY:Task", "SUMMARY:Changed", 1)
	if _, err := ts.srv.UpdateTask(accA, te.ID, []byte(changed), "nope"); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale: %v", err)
	}
	if _, err := ts.srv.UpdateTask(accA, snap.Events[0].ID, []byte(changed), ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an event: %v", err)
	}
	up, err := ts.srv.UpdateTask(accA, te.ID, []byte(changed), te.ETag)
	if err != nil || up.ID != te.ID || up.ETag == te.ETag {
		t.Fatalf("%+v %v", up, err)
	}
	if body := expect(t, ts.do(http.MethodGet, defCal+"task.ics", ""), http.StatusOK); body != changed {
		t.Fatalf("CalDAV reads %q", body)
	}
	// An update that is an event is refused.
	if _, err := ts.srv.UpdateTask(accA, te.ID, []byte(event("task-1", "20270105T090000Z", "20270105T100000Z")), ""); err == nil {
		t.Fatal("an event written as a task")
	}
	// Create: a UID taken is a conflict; a task list takes to-dos; a calendar for events only does not.
	if _, err := ts.srv.CreateTask(accA, te.Calendar, []byte(todo("one", "20270106T090000Z"))); err == nil {
		t.Fatal("the event's UID")
	}
	list, err := ts.srv.CreateTaskList(accA, CalendarProps{DisplayName: ptr("Errands")})
	if err != nil || list.Events || !list.Todos || list.DisplayName != "Errands" {
		t.Fatalf("%+v %v", list, err)
	}
	nt, err := ts.srv.CreateTask(accA, list.ID, []byte(todo("task-2", "20270108T090000Z")))
	if err != nil || nt.Calendar != list.ID {
		t.Fatalf("%+v %v", nt, err)
	}
	if _, err := ts.srv.CreateTask(accA, list.ID, []byte(event("ev-2", "20270105T090000Z", "20270105T100000Z"))); err == nil {
		t.Fatal("an event in a task list")
	}
	if _, err := ts.srv.CreateTask(accA, "nope", []byte(todo("task-3", "20270108T090000Z"))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := ts.srv.CreateEvent(accA, list.ID, []byte(event("ev-3", "20270105T090000Z", "20270105T100000Z")), PutOptions{}); !errors.Is(err, ErrNoEvents) {
		t.Fatalf("an event in a task list: %v", err)
	}
	// Destroy.
	if err := ts.srv.DestroyTask(accA, te.ID); err != nil {
		t.Fatal(err)
	}
	if err := ts.srv.DestroyTask(accA, te.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("again: %v", err)
	}
	snap = snapshot(t, ts, accA)
	if len(snap.Tasks) != 1 || snap.Tasks[0].ID != nt.ID || len(snap.Events) != 1 {
		t.Fatalf("%+v", snap.Tasks)
	}
}
