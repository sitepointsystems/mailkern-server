// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// setClock sets the clock of the server and its storage.
func (ts *testServer) setClock(rfc3339 string) {
	ts.t.Helper()
	at, err := time.Parse(time.RFC3339Nano, rfc3339)
	if err != nil {
		ts.t.Fatal(err)
	}
	ts.srv.now = func() time.Time { return at }
	ts.st.now = ts.srv.now
}

func zone(t testing.TB, name string) *time.Location {
	t.Helper()
	loc, err := TodoZone(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func mustCreate(t testing.TB, ts *testServer, p TodoPatch) Todo {
	t.Helper()
	td, err := ts.srv.CreateTodo(accA, "", p)
	if err != nil {
		t.Fatal(err)
	}
	return td
}

// titles are the titles of a view's todos, in order.
func titles(t testing.TB, ts *testServer, loc *time.Location, f TodoFilter) []string {
	t.Helper()
	l, err := ts.srv.Todos(accA, loc, f, 0, MaxTodosPage)
	if err != nil {
		t.Fatal(err)
	}
	if l.Total != len(l.Todos) || l.Next != -1 {
		t.Fatalf("total %d, next %d, %d todos", l.Total, l.Next, len(l.Todos))
	}
	out := []string{}
	for _, x := range l.Todos {
		out = append(out, x.Title)
	}
	return out
}

func wantTitles(t testing.TB, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: %q, want %q", what, got, want)
	}
}

// vtodo is a VTODO object with the lines given.
func vtodo(uid string, lines ...string) string {
	return crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nBEGIN:VTODO\nUID:" + uid + "\nDTSTAMP:20261201T000000Z\n" +
		strings.Join(lines, "\n") + "\nEND:VTODO\nEND:VCALENDAR\n")
}

// objectOf reads a todo's object as a CalDAV client does, through the URL of its calendar.
func (ts *testServer) objectOf(td Todo) string {
	ts.t.Helper()
	snap := snapshot(ts.t, ts, accA)
	e := snap.Task(td.ID)
	if e == nil {
		ts.t.Fatal("the todo is not in the calendars")
	}
	return expect(ts.t, ts.do(http.MethodGet, home+snap.Calendar(e.Calendar).Name+"/"+e.Name, ""), http.StatusOK)
}

// A todo made here is a VTODO with every field in a task list of its own, as a CalDAV client reads it.
func TestTodoShowsToACalDAVClient(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.setClock("2026-12-14T09:30:00Z")
	parent := mustCreate(t, ts, TodoPatch{Title: ptr("Trip")})
	td := mustCreate(t, ts, TodoPatch{
		Title: ptr("Buy; tickets, two"), Description: ptr("Line one\nLine\ttwo \\ end"), Priority: ptr("high"),
		Due: ptr("2026-12-14T14:00:00Z"), Tags: &[]string{" Work ", "Home, away", "Work", ""}, Parent: &parent.ID,
	})
	if td.Title != "Buy; tickets, two" || td.Description != "Line one\nLine\ttwo \\ end" || td.Priority != "high" || td.Due != "2026-12-14T14:00:00Z" ||
		!slices.Equal(td.Tags, []string{"Work", "Home, away"}) || td.Parent != parent.ID || td.Done || td.Recurring ||
		td.Created.Format(time.RFC3339) != "2026-12-14T09:30:00Z" || !td.Updated.Equal(td.Created) || td.UID == "" || td.Version == "" {
		t.Fatalf("%+v", td)
	}
	raw := unfold(ts.objectOf(td))
	mustContain(t, raw, "\r\nUID:"+td.UID+"\r\n", `SUMMARY:Buy\; tickets\, two`, `DESCRIPTION:Line one\nLine`, "PRIORITY:1\r\n", "DUE:20261214T140000Z\r\n",
		`CATEGORIES:Work,Home\, away`, "RELATED-TO:"+parent.UID+"\r\n", "STATUS:NEEDS-ACTION\r\n", "CREATED:20261214T093000Z\r\n")
	snap := snapshot(t, ts, accA)
	if len(snap.Calendars) != 2 || snap.Calendars[1].DisplayName != "Tasks" || snap.Calendars[1].Events || !snap.Calendars[1].Todos {
		t.Fatalf("one task list is made: %+v", snap.Calendars)
	}
	// a client finds it by a calendar-query for to-dos
	body := expect(t, ts.do("REPORT", home+snap.Calendars[1].Name+"/", query(`<C:comp-filter name="VTODO"/>`), "Depth: 1"), http.StatusMultiStatus)
	if n := strings.Count(body, ".ics</D:href>"); n != 2 {
		t.Fatalf("the query finds %d to-dos:\n%s", n, body)
	}
	parent, err := ts.srv.Todo(accA, parent.ID)
	if err != nil || parent.Subtasks != 1 || parent.OpenSubtasks != 1 {
		t.Fatalf("%+v %v", parent, err)
	}
}

// A VTODO another program put in any calendar is a todo, with each form its fields may have.
func TestTodoFromACalDAVClient(t *testing.T) {
	ts := newTestServer(t, nil)
	snapshot(t, ts, accA)
	vtz := "BEGIN:VTIMEZONE\nTZID:Custom\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0200\nTZOFFSETTO:+0200\nEND:STANDARD\nEND:VTIMEZONE\nBEGIN:VTODO"
	for i, c := range []struct {
		lines []string
		mod   func(string) string
		want  Todo
	}{
		{lines: nil, want: Todo{}},
		{lines: []string{"SUMMARY:One", "PRIORITY:3", "DUE;VALUE=DATE:20261224", "CATEGORIES:A,B", "CATEGORIES:B,C\\,D"}, want: Todo{Title: "One", Priority: "high", Due: "2026-12-24", Tags: []string{"A", "B", "C,D"}}},
		{lines: []string{"PRIORITY:5", "DUE;TZID=Europe/Copenhagen:20260701T120000"}, want: Todo{Priority: "medium", Due: "2026-07-01T10:00:00Z"}},
		{lines: []string{"PRIORITY:6", "DUE;TZID=Custom:20260701T120000"}, mod: func(s string) string { return strings.Replace(s, "BEGIN:VTODO", crlf(vtz), 1) }, want: Todo{Priority: "low", Due: "2026-07-01T10:00:00Z"}},
		{lines: []string{"PRIORITY:0", "DUE;TZID=Nowhere/Known:20260701T120000"}, want: Todo{Due: "2026-07-01T12:00:00"}},
		{lines: []string{"DUE:20260701T120000"}, want: Todo{Due: "2026-07-01T12:00:00"}},
		{lines: []string{"DTSTART:20260701T120000Z", "DURATION:PT1H"}, want: Todo{}},
		{lines: []string{"STATUS:COMPLETED"}, want: Todo{Done: true}},
		{lines: []string{"COMPLETED:20261201T101112Z"}, want: Todo{Done: true, Completed: time.Date(2026, 12, 1, 10, 11, 12, 0, time.UTC)}},
		{lines: []string{"STATUS:CANCELLED"}, want: Todo{}},
		{lines: []string{"DTSTART;VALUE=DATE:20261201", "RRULE:FREQ=DAILY"}, want: Todo{Recurring: true}},
		{lines: []string{"DTSTART;VALUE=DATE:20261201", "RDATE;VALUE=DATE:20261203"}, want: Todo{Recurring: true}},
		{lines: []string{"RELATED-TO:not-there"}, want: Todo{}},
	} {
		uid := fmt.Sprintf("c-%d", i)
		body := vtodo(uid, append([]string{"X-N:1"}, c.lines...)...)
		if c.mod != nil {
			body = c.mod(body)
		}
		expect(t, ts.put(defCal+uid+".ics", body), http.StatusCreated)
		l, err := ts.srv.Todos(accA, time.UTC, TodoFilter{}, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(l.Todos, func(x TodoItem) bool { return x.UID == uid })
		if at < 0 {
			t.Fatalf("%d is not listed", i)
		}
		got, want := l.Todos[at].Todo, c.want
		if want.Priority == "" {
			want.Priority = "none"
		}
		if got.Title != want.Title || got.Priority != want.Priority || got.Due != want.Due || !slices.Equal(got.Tags, want.Tags) || got.Done != want.Done ||
			!got.Completed.Equal(want.Completed) || got.Recurring != want.Recurring || got.Parent != "" || !got.Created.IsZero() {
			t.Fatalf("%d: %+v", i, got)
		}
	}
	// an event is no todo, and its id is none
	expect(t, ts.put(defCal+"e.ics", event("e", "20270105T090000Z", "20270105T100000Z")), http.StatusCreated)
	if _, err := ts.srv.Todo(accA, snapshot(t, ts, accA).Events[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// A change writes the fields given and leaves everything else in the to-do as it was.
func TestTodoUpdateIsAMerge(t *testing.T) {
	ts := newTestServer(t, nil)
	snapshot(t, ts, accA)
	in := vtodo("m", "SUMMARY;LANGUAGE=en:Old", `DESCRIPTION;ALTREP="data:text/html,%3Cb%3EOld%3C/b%3E":Old`, "DTSTART;TZID=Europe/Copenhagen:20261214T100000", "DUE;TZID=Europe/Copenhagen:20261214T120000",
		"RELATED-TO;RELTYPE=SIBLING:other", "X-KEEP;X-P=1:yes", "ATTACH:https://example.com/a", "BEGIN:VALARM", "ACTION:DISPLAY", "DESCRIPTION:Ring", "TRIGGER:-PT5M", "END:VALARM")
	expect(t, ts.put(defCal+"m.ics", in), http.StatusCreated)
	l, _ := ts.srv.Todos(accA, time.UTC, TodoFilter{}, 0, 10)
	td := l.Todos[0].Todo

	// the values as they were read change nothing
	same, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Title: ptr("Old"), Description: ptr("Old"), Due: ptr("2026-12-14T11:00:00Z"), Priority: ptr("none"), Tags: &[]string{}, Parent: ptr(""), Done: ptr(false)}, td.Version)
	if err != nil || same.Version != td.Version || ts.objectOf(td) != in {
		t.Fatalf("%+v %v", same, err)
	}
	up, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Title: ptr("New"), Description: ptr("New")}, td.Version)
	if err != nil || up.ID != td.ID || up.Version == td.Version || up.Title != "New" {
		t.Fatalf("%+v %v", up, err)
	}
	out := unfold(ts.objectOf(td))
	mustContain(t, out, "SUMMARY:New\r\n", "DESCRIPTION:New\r\n", "DUE;TZID=Europe/Copenhagen:20261214T120000", "RELATED-TO;RELTYPE=SIBLING:other", "X-KEEP;X-P=1:yes", "ATTACH:https://example.com/a", "TRIGGER:-PT5M", "DESCRIPTION:Ring")
	mustNotContain(t, out, "ALTREP")
	if _, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Title: ptr("Late")}, td.Version); !errors.Is(err, ErrChanged) {
		t.Fatalf("an old version: %v", err)
	}
	if _, err := ts.srv.UpdateTodo(accA, "ev00000000000000000000000000000000", TodoPatch{}, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such todo: %v", err)
	}
	// clearing
	up, err = ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Description: ptr(""), Due: ptr("")}, "")
	if err != nil || up.Description != "" || up.Due != "" {
		t.Fatalf("%+v %v", up, err)
	}
	mustContain(t, unfold(ts.objectOf(td)), "DTSTART;TZID=Europe/Copenhagen:20261214T100000", "DESCRIPTION:Ring")
}

// The start follows the deadline: one type, and never after it.
func TestTodoDueAndStart(t *testing.T) {
	for i, c := range []struct{ start, due, set, wantStart, wantDue string }{
		{"", "", "2026-12-14", "", "DUE;VALUE=DATE:20261214"},
		{"DTSTART;VALUE=DATE:20261210", "", "2026-12-14", "DTSTART;VALUE=DATE:20261210", "DUE;VALUE=DATE:20261214"},
		{"DTSTART;VALUE=DATE:20261220", "", "2026-12-14", "DTSTART;VALUE=DATE:20261214", "DUE;VALUE=DATE:20261214"},
		{"DTSTART;VALUE=DATE:20261210", "", "2026-12-14T10:00:00Z", "DTSTART:20261210T000000Z", "DUE:20261214T100000Z"},
		{"DTSTART;VALUE=DATE:20261220", "", "2026-12-14T10:00:00Z", "DTSTART:20261214T100000Z", "DUE:20261214T100000Z"},
		{"DTSTART;TZID=Europe/Copenhagen:20261214T003000", "DUE;TZID=Europe/Copenhagen:20261215T003000", "2026-12-15", "DTSTART;VALUE=DATE:20261214", "DUE;VALUE=DATE:20261215"},
		{"DTSTART;TZID=Europe/Copenhagen:20261214T100000", "", "2026-12-14T09:30:00Z", "DTSTART;TZID=Europe/Copenhagen:20261214T100000", "DUE:20261214T093000Z"},
		{"DTSTART;TZID=Europe/Copenhagen:20261214T100000", "", "2026-12-14T08:30:00Z", "DTSTART:20261214T083000Z", "DUE:20261214T083000Z"},
		{"DTSTART:20261214T100000Z", "DURATION:PT2H", "2026-12-14T11:00:00Z", "DTSTART:20261214T100000Z", "DUE:20261214T110000Z"},
		{"DTSTART;VALUE=DATE:20261214", "DUE;VALUE=DATE:20261214", "", "", ""},
		{"DTSTART;VALUE=DATE:20261213", "DUE;VALUE=DATE:20261214", "", "DTSTART;VALUE=DATE:20261213", ""},
		{"", "DUE:20261214T140000", "2026-12-14T14:00:00Z", "", "DUE:20261214T140000Z"},
	} {
		ts := newTestServer(t, nil)
		snapshot(t, ts, accA)
		lines := slices.DeleteFunc([]string{"SUMMARY:x", c.start, c.due}, func(s string) bool { return s == "" })
		expect(t, ts.put(defCal+"d.ics", vtodo("d", lines...)), http.StatusCreated)
		l, _ := ts.srv.Todos(accA, time.UTC, TodoFilter{}, 0, 10)
		up, err := ts.srv.UpdateTodo(accA, l.Todos[0].ID, TodoPatch{Due: &c.set}, "")
		if err != nil || up.Due != c.set {
			t.Fatalf("%d: %+v %v", i, up, err)
		}
		var start, due string
		for _, line := range strings.Split(unfold(ts.objectOf(up)), "\r\n") {
			if strings.HasPrefix(line, "DTSTART") {
				start = line
			}
			if strings.HasPrefix(line, "DUE") || strings.HasPrefix(line, "DURATION") {
				due = line
			}
		}
		if start != c.wantStart || due != c.wantDue {
			t.Fatalf("%d: %q %q", i, start, due)
		}
	}
}

// The views at midnight, and across both clock changes, in the person's zone.
func TestTodoViewsAtMidnightAndClockChanges(t *testing.T) {
	ts := newTestServer(t, nil)
	cph, nyc := zone(t, "Europe/Copenhagen"), zone(t, "America/New_York")
	for _, due := range []string{"2026-12-13", "2026-12-14", "2026-12-15", "2026-12-16", "2026-12-13T22:59:59Z", "2026-12-13T23:00:00Z", "2026-12-14T22:59:59Z", "2026-12-14T23:00:00Z", "2026-12-15T23:00:00Z", ""} {
		mustCreate(t, ts, TodoPatch{Title: ptr("[" + due + "]"), Due: &due})
	}
	views := func(loc *time.Location) (out [4][]string) {
		for i, v := range []TodoView{ViewToday, ViewOverdue, ViewTomorrow, ViewComing} {
			out[i] = titles(t, ts, loc, TodoFilter{View: v})
		}
		return out
	}
	// one second before midnight in Copenhagen (UTC+1) it is still the 13th
	ts.setClock("2026-12-13T22:59:59Z")
	v := views(cph)
	wantTitles(t, "today, before midnight", v[0], "[2026-12-13T22:59:59Z]", "[2026-12-13]")
	wantTitles(t, "overdue, before midnight", v[1])
	wantTitles(t, "tomorrow, before midnight", v[2], "[2026-12-13T23:00:00Z]", "[2026-12-14T22:59:59Z]", "[2026-12-14]")
	wantTitles(t, "coming, before midnight", v[3], "[2026-12-14T23:00:00Z]", "[2026-12-15]", "[2026-12-15T23:00:00Z]", "[2026-12-16]")
	// at midnight it is the 14th, and what was due on the 13th is overdue at the top of today
	ts.setClock("2026-12-13T23:00:00Z")
	v = views(cph)
	wantTitles(t, "today, at midnight", v[0], "[2026-12-13T22:59:59Z]", "[2026-12-13]", "[2026-12-13T23:00:00Z]", "[2026-12-14T22:59:59Z]", "[2026-12-14]")
	wantTitles(t, "overdue, at midnight", v[1], "[2026-12-13T22:59:59Z]", "[2026-12-13]")
	wantTitles(t, "tomorrow, at midnight", v[2], "[2026-12-14T23:00:00Z]", "[2026-12-15]")
	// at that moment it is 18:00 on the 13th in New York
	v = views(nyc)
	wantTitles(t, "today in New York", v[0], "[2026-12-13T22:59:59Z]", "[2026-12-13T23:00:00Z]", "[2026-12-13]")
	wantTitles(t, "overdue in New York", v[1], "[2026-12-13T22:59:59Z]")

	// The clocks go forward on 29 March 2026 (23 hours) and back on 25 October 2026 (25 hours).
	ts = newTestServer(t, nil)
	snapshot(t, ts, accA)
	for _, due := range []string{"2026-03-28T22:59:59Z", "2026-03-28T23:00:00Z", "2026-03-29T21:59:59Z", "2026-03-29T22:00:00Z", "2026-03-30T21:59:59Z", "2026-03-30T22:00:00Z",
		"2026-10-24T22:00:00Z", "2026-10-25T22:59:59Z", "2026-10-25T23:00:00Z"} {
		mustCreate(t, ts, TodoPatch{Title: &due, Due: &due})
	}
	ts.setClock("2026-03-28T12:00:00Z")
	wantTitles(t, "the day before the 23 hours", titles(t, ts, cph, TodoFilter{View: ViewTomorrow}), "2026-03-28T23:00:00Z", "2026-03-29T21:59:59Z")
	ts.setClock("2026-03-29T21:59:59Z")
	wantTitles(t, "the day after the 23 hours", titles(t, ts, cph, TodoFilter{View: ViewTomorrow}), "2026-03-29T22:00:00Z", "2026-03-30T21:59:59Z")
	ts.setClock("2026-10-24T12:00:00Z")
	wantTitles(t, "the 25 hours", titles(t, ts, cph, TodoFilter{View: ViewTomorrow}), "2026-10-24T22:00:00Z", "2026-10-25T22:59:59Z")
	wantTitles(t, "after the 25 hours", titles(t, ts, cph, TodoFilter{View: ViewComing}), "2026-10-25T23:00:00Z")
	// a wall time is in the zone of who asks: 10:00 has passed in Copenhagen and not in New York
	ts = newTestServer(t, nil)
	snapshot(t, ts, accA)
	expect(t, ts.put(defCal+"w.ics", vtodo("w", "SUMMARY:Wall", "DUE:20261214T100000")), http.StatusCreated)
	ts.setClock("2026-12-14T09:30:00Z")
	wantTitles(t, "wall time, Copenhagen", titles(t, ts, cph, TodoFilter{View: ViewOverdue}), "Wall")
	wantTitles(t, "wall time, New York", titles(t, ts, nyc, TodoFilter{View: ViewOverdue}))
}

func TestTodoZone(t *testing.T) {
	for _, bad := range []string{"", "Local", "Nowhere/Known", "/mozilla.org/20050126_1/Europe/Copenhagen", "W. Europe Standard Time", "../etc/passwd", "+02:00"} {
		if _, err := TodoZone(bad); !errors.Is(err, ErrBadTimeZone) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, good := range []string{"UTC", "Europe/Copenhagen", "America/Argentina/Buenos_Aires"} {
		zone(t, good)
	}
}

// The order, the filters, the pages, and the counts, which are the totals of the lists.
func TestTodoListsAndCounts(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.setClock("2026-12-14T12:00:00Z")
	low := mustCreate(t, ts, TodoPatch{Title: ptr("low"), Priority: ptr("low"), Due: ptr("2026-12-14"), Tags: &[]string{"work"}})
	mustCreate(t, ts, TodoPatch{Title: ptr("high"), Priority: ptr("high"), Due: ptr("2026-12-14"), Tags: &[]string{"Work"}})
	mustCreate(t, ts, TodoPatch{Title: ptr("none"), Tags: &[]string{"Anna", "Work"}})
	mustCreate(t, ts, TodoPatch{Title: ptr("timed"), Priority: ptr("low"), Due: ptr("2026-12-14T23:00:00Z")})
	mustCreate(t, ts, TodoPatch{Title: ptr("late"), Due: ptr("2026-12-14T11:00:00Z"), Description: ptr("Find ÆBLE here")})
	mustCreate(t, ts, TodoPatch{Title: ptr("sub"), Parent: &low.ID, Tags: &[]string{"Sub"}})
	mustCreate(t, ts, TodoPatch{Title: ptr("sub tomorrow"), Parent: &low.ID, Due: ptr("2026-12-15")})
	mustCreate(t, ts, TodoPatch{Title: ptr("done 1"), Done: ptr(true), Tags: &[]string{"Work"}})
	ts.setClock("2026-12-14T12:00:01Z")
	mustCreate(t, ts, TodoPatch{Title: ptr("done 2"), Done: ptr(true)})

	wantTitles(t, "open", titles(t, ts, time.UTC, TodoFilter{View: ViewOpen}), "late", "timed", "high", "low", "none")
	wantTitles(t, "today", titles(t, ts, time.UTC, TodoFilter{View: ViewToday}), "late", "timed", "high", "low")
	wantTitles(t, "overdue", titles(t, ts, time.UTC, TodoFilter{View: ViewOverdue}), "late")
	wantTitles(t, "tomorrow has the subtask", titles(t, ts, time.UTC, TodoFilter{View: ViewTomorrow}), "sub tomorrow")
	wantTitles(t, "no deadline", titles(t, ts, time.UTC, TodoFilter{View: ViewNoDeadline}), "none")
	wantTitles(t, "done", titles(t, ts, time.UTC, TodoFilter{View: ViewDone}), "done 2", "done 1")
	wantTitles(t, "subtasks", titles(t, ts, time.UTC, TodoFilter{Parent: &low.ID}), "sub tomorrow", "sub")
	wantTitles(t, "a tag, exactly", titles(t, ts, time.UTC, TodoFilter{Tag: ptr("Work"), Done: ptr(false)}), "high", "none")
	wantTitles(t, "a priority", titles(t, ts, time.UTC, TodoFilter{Priority: "low"}), "timed", "low")
	wantTitles(t, "text", titles(t, ts, time.UTC, TodoFilter{Text: "æble"}), "late")
	wantTitles(t, "text in a tag", titles(t, ts, time.UTC, TodoFilter{Text: "ANN"}), "none")

	// pages
	var paged []string
	for at := 0; at >= 0; {
		l, err := ts.srv.Todos(accA, time.UTC, TodoFilter{View: ViewOpen}, at, 2)
		if err != nil || l.Total != 5 {
			t.Fatal(l, err)
		}
		for _, x := range l.Todos {
			paged = append(paged, x.Title)
		}
		at = l.Next
	}
	wantTitles(t, "paged", paged, "late", "timed", "high", "low", "none")
	if l, err := ts.srv.Todos(accA, time.UTC, TodoFilter{}, 1<<62, 1000); err != nil || len(l.Todos) != 0 || l.Next != -1 {
		t.Fatal(l, err)
	}

	tags, err := ts.srv.TodoTags(accA, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tag := range tags.Tags {
		names = append(names, tag.Tag)
		for _, v := range TodoViews {
			if n := len(titles(t, ts, time.UTC, TodoFilter{View: v, Tag: &tag.Tag})); n != *tag.Of(v) {
				t.Errorf("%s, %s: counted %d, listed %d", tag.Tag, v, *tag.Of(v), n)
			}
		}
	}
	wantTitles(t, "tags", names, "Anna", "Sub", "Work", "work")
	for _, v := range TodoViews {
		if n := len(titles(t, ts, time.UTC, TodoFilter{View: v})); n != *tags.All.Of(v) {
			t.Errorf("%s: counted %d, listed %d", v, *tags.All.Of(v), n)
		}
	}
}

// Subtasks: one level is written, deeper ones and loops are read, and a parent is completed and deleted only when the
// caller says what becomes of them.
func TestTodoSubtasks(t *testing.T) {
	ts := newTestServer(t, nil)
	a := mustCreate(t, ts, TodoPatch{Title: ptr("a")})
	b := mustCreate(t, ts, TodoPatch{Title: ptr("b"), Parent: &a.ID})
	c := mustCreate(t, ts, TodoPatch{Title: ptr("c")})
	badParent := func(what string, err error) {
		t.Helper()
		var inv *InvalidTodo
		if !errors.As(err, &inv) || inv.Property != "parent" {
			t.Fatalf("%s: %v", what, err)
		}
	}
	_, err := ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr("x"), Parent: &b.ID})
	badParent("under a subtask", err)
	_, err = ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr("x"), Parent: ptr("nope")})
	badParent("no such parent", err)
	_, err = ts.srv.UpdateTodo(accA, a.ID, TodoPatch{Parent: &c.ID}, "")
	badParent("a parent made a subtask", err)
	_, err = ts.srv.UpdateTodo(accA, c.ID, TodoPatch{Parent: &c.ID}, "")
	badParent("its own parent", err)
	if up, err := ts.srv.UpdateTodo(accA, c.ID, TodoPatch{Parent: &a.ID}, ""); err != nil || up.Parent != a.ID {
		t.Fatal(up, err)
	}

	if _, err := ts.srv.CompleteTodo(accA, a.ID, ""); !errors.Is(err, ErrOpenSubtasks) {
		t.Fatal(err)
	}
	if up, err := ts.srv.CompleteTodo(accA, a.ID, SubtasksLeave); err != nil || !up.Done || up.OpenSubtasks != 2 {
		t.Fatal(up, err)
	}
	if up, err := ts.srv.CompleteTodo(accA, a.ID, ""); err != nil || !up.Done {
		t.Fatal("done already:", up, err)
	}
	if up, err := ts.srv.ReopenTodo(accA, a.ID); err != nil || up.Done || !up.Completed.IsZero() {
		t.Fatal(up, err)
	}
	up, err := ts.srv.CompleteTodo(accA, a.ID, SubtasksComplete)
	if err != nil || !up.Done || up.OpenSubtasks != 0 || up.Subtasks != 2 {
		t.Fatal(up, err)
	}
	mustContain(t, ts.objectOf(b), "STATUS:COMPLETED", "PERCENT-COMPLETE:100", "COMPLETED:")
	if up, err := ts.srv.ReopenTodo(accA, b.ID); err != nil || up.Done {
		t.Fatal(up, err)
	}
	if up, _ := ts.srv.Todo(accA, a.ID); !up.Done || up.OpenSubtasks != 1 {
		t.Fatalf("reopening a subtask changed its parent: %+v", up)
	}

	if err := ts.srv.DeleteTodo(accA, a.ID, ""); !errors.Is(err, ErrHasSubtasks) {
		t.Fatal(err)
	}
	if err := ts.srv.DeleteTodo(accA, a.ID, SubtasksLeave); err != nil {
		t.Fatal(err)
	}
	if up, err := ts.srv.Todo(accA, b.ID); err != nil || up.Parent != "" {
		t.Fatal(up, err)
	}
	mustNotContain(t, ts.objectOf(b), "RELATED-TO")
	if up, err := ts.srv.UpdateTodo(accA, c.ID, TodoPatch{Parent: &b.ID}, ""); err != nil || up.Parent != b.ID {
		t.Fatal(up, err)
	}
	if err := ts.srv.DeleteTodo(accA, b.ID, SubtasksDestroy); err != nil {
		t.Fatal(err)
	}
	if l := titles(t, ts, time.UTC, TodoFilter{}); len(l) != 0 {
		t.Fatal(l)
	}

	// Another program's: three levels, a loop of two with one below it, one that is its own parent, and a parent in
	// another calendar.
	for uid, parent := range map[string]string{"l1": "", "l2": "l1", "l3": "l2", "o1": "o2", "o2": "o1", "o3": "o1", "self": "self"} {
		lines := []string{"SUMMARY:" + uid}
		if parent != "" {
			lines = append(lines, "RELATED-TO;RELTYPE=PARENT:"+parent)
		}
		expect(t, ts.put(defCal+uid+".ics", vtodo(uid, lines...)), http.StatusCreated)
	}
	l, _ := ts.srv.Todos(accA, time.UTC, TodoFilter{}, 0, 100)
	by := map[string]Todo{}
	for _, x := range l.Todos {
		by[x.UID] = x.Todo
	}
	if by["l3"].Parent != by["l2"].ID || by["l2"].Parent != by["l1"].ID || by["o1"].Parent != "" || by["o2"].Parent != "" || by["o3"].Parent != by["o1"].ID || by["self"].Parent != "" {
		t.Fatalf("%+v", by)
	}
	other := mustCreate(t, ts, TodoPatch{Title: ptr("in the task list")})
	if up, err := ts.srv.UpdateTodo(accA, other.ID, TodoPatch{Parent: ptr(by["self"].ID)}, ""); err != nil || up.Parent != by["self"].ID {
		t.Fatal(up, err)
	}
	// completing and deleting reach every level
	if _, err := ts.srv.CompleteTodo(accA, by["l1"].ID, SubtasksComplete); err != nil {
		t.Fatal(err)
	}
	if x, _ := ts.srv.Todo(accA, by["l3"].ID); !x.Done {
		t.Fatal("the third level is open")
	}
	if err := ts.srv.DeleteTodo(accA, by["l1"].ID, SubtasksDestroy); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.srv.Todo(accA, by["l3"].ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// A recurring todo is shown, commented on and deleted, and not changed, nor completed with its parent.
func TestTodoRecurring(t *testing.T) {
	ts := newTestServer(t, nil)
	p := mustCreate(t, ts, TodoPatch{Title: ptr("parent")})
	in := vtodo("r", "SUMMARY:Daily", "DTSTART;VALUE=DATE:20261201", "DUE;VALUE=DATE:20261201", "RRULE:FREQ=DAILY", "RELATED-TO:"+p.UID)
	expect(t, ts.put(defCal+"r.ics", in), http.StatusCreated)
	l, _ := ts.srv.Todos(accA, time.UTC, TodoFilter{Text: "daily"}, 0, 10)
	r := l.Todos[0].Todo
	if !r.Recurring || r.Parent != p.ID {
		t.Fatalf("%+v", r)
	}
	if _, err := ts.srv.UpdateTodo(accA, r.ID, TodoPatch{Title: ptr("x")}, ""); !errors.Is(err, ErrTodoRecurring) {
		t.Fatal(err)
	}
	if _, err := ts.srv.CompleteTodo(accA, r.ID, ""); !errors.Is(err, ErrTodoRecurring) {
		t.Fatal(err)
	}
	if _, err := ts.srv.CompleteTodo(accA, p.ID, SubtasksComplete); !errors.Is(err, ErrTodoRecurring) {
		t.Fatal(err)
	}
	if x, _ := ts.srv.Todo(accA, p.ID); x.Done || ts.objectOf(r) != in {
		t.Fatal("something was written")
	}
	if _, err := ts.srv.AddComment(accA, r.ID, nexus, "noted"); err != nil {
		t.Fatal(err)
	}
	if err := ts.srv.DeleteTodo(accA, r.ID, ""); err != nil {
		t.Fatal(err)
	}
}

// The limits of the fields: a value at its limit is kept whole, one over it is refused and never cut.
func TestTodoLimits(t *testing.T) {
	ts := newTestServer(t, nil)
	at := strings.Repeat(";", MaxDescriptionBytes) // each byte is escaped to two
	tags := make([]string, MaxTags)
	for i := range tags {
		tags[i] = fmt.Sprintf("%03d", i) + strings.Repeat(",", MaxTagBytes-3)
	}
	full := TodoPatch{Title: ptr(strings.Repeat("\\", MaxTitleBytes)), Description: &at, Tags: &tags}
	td, err := ts.srv.CreateTodo(accA, strings.Repeat("u", MaxTodoUIDBytes), full)
	if err != nil || td.Description != at || td.Title != *full.Title || !slices.Equal(td.Tags, tags) {
		t.Fatal(len(td.Description), len(td.Title), len(td.Tags), err)
	}
	var conflict *UIDConflict
	if _, err := ts.srv.CreateTodo(accA, td.UID, TodoPatch{Title: ptr("x")}); !errors.As(err, &conflict) || conflict.Other != td.ID {
		t.Fatal(err)
	}
	for _, c := range []struct {
		prop string
		long bool
		p    TodoPatch
	}{
		{"title", true, TodoPatch{Title: ptr(strings.Repeat("a", MaxTitleBytes+1))}},
		{"title", false, TodoPatch{Title: ptr(" ")}},
		{"title", false, TodoPatch{Title: ptr("a\nb")}},
		{"title", false, TodoPatch{Title: ptr("a\xff")}},
		{"description", true, TodoPatch{Description: ptr(at + "a")}},
		{"description", false, TodoPatch{Description: ptr("a\rb")}},
		{"description", false, TodoPatch{Description: ptr("a\u0085b")}},
		{"priority", false, TodoPatch{Priority: ptr("urgent")}},
		{"tags", true, TodoPatch{Tags: ptr(append(slices.Clone(tags), "one more"))}},
		{"tags", true, TodoPatch{Tags: &[]string{strings.Repeat("a", MaxTagBytes+1)}}},
		{"tags", false, TodoPatch{Tags: &[]string{"a\x00"}}},
		{"due", false, TodoPatch{Due: ptr("2026-02-29")}},
		{"due", false, TodoPatch{Due: ptr("0000-01-01")}},
		{"due", false, TodoPatch{Due: ptr("2026-12-14T14:00:00")}},
		{"due", false, TodoPatch{Due: ptr("2026-12-14T14:00:00.5Z")}},
		{"due", false, TodoPatch{Due: ptr("2026-12-14T14:00:00+01:00")}},
		{"due", false, TodoPatch{Due: ptr("tomorrow")}},
	} {
		_, err := ts.srv.UpdateTodo(accA, td.ID, c.p, "")
		var inv *InvalidTodo
		if !errors.As(err, &inv) || inv.Property != c.prop || inv.TooLong != c.long {
			t.Errorf("%s: %v %+v", c.prop, err, inv)
		}
		if c.p.Title == nil {
			c.p.Title = ptr("x")
		}
		if _, err := ts.srv.CreateTodo(accA, "", c.p); !errors.As(err, &inv) {
			t.Errorf("%s on a create: %v", c.prop, err)
		}
	}
	for _, d := range []string{"0001-01-01", "9999-12-31", "0001-01-01T00:00:00Z", "9999-12-31T23:59:59Z"} {
		if up, err := ts.srv.UpdateTodo(accA, td.ID, TodoPatch{Due: &d}, ""); err != nil || up.Due != d {
			t.Errorf("%s: %+v %v", d, up.Due, err)
		}
		titles(t, ts, zone(t, "Pacific/Kiritimati"), TodoFilter{})
		titles(t, ts, zone(t, "Pacific/Pago_Pago"), TodoFilter{})
	}
	if _, err := ts.srv.CreateTodo(accA, "", TodoPatch{}); err == nil {
		t.Error("a todo without a title")
	}

	// another program's longer title is shown whole and stays until it is changed
	long := strings.Repeat("t", MaxTitleBytes+10)
	expect(t, ts.put(defCal+"long.ics", vtodo("long", "SUMMARY:"+long)), http.StatusCreated)
	l, _ := ts.srv.Todos(accA, time.UTC, TodoFilter{Text: "tttt"}, 0, 10)
	if up, err := ts.srv.UpdateTodo(accA, l.Todos[0].ID, TodoPatch{Title: &long, Priority: ptr("high")}, ""); err != nil || up.Title != long {
		t.Fatal(err)
	}

	// the subtasks of a todo, and a full task list
	ts = newTestServer(t, func(c *Config) { c.MaxObjects = MaxSubtasks + 2 })
	p := mustCreate(t, ts, TodoPatch{Title: ptr("p")})
	for i := range MaxSubtasks {
		mustCreate(t, ts, TodoPatch{Title: ptr(fmt.Sprint(i)), Parent: &p.ID})
	}
	if _, err := ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr("x"), Parent: &p.ID}); !errors.Is(err, ErrTooManySubtasks) {
		t.Fatal(err)
	}
	mustCreate(t, ts, TodoPatch{Title: ptr("last")})
	if _, err := ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr("x")}); !errors.Is(err, ErrOverQuota) {
		t.Fatal(err)
	}
}

// No call reaches a todo or a comment of another mailbox, of the same tenant or another.
func TestTodosOfAnotherMailboxAreNeverReached(t *testing.T) {
	ts := newTestServer(t, nil)
	td := mustCreate(t, ts, TodoPatch{Title: ptr("mine"), Tags: &[]string{"T"}})
	c, err := ts.srv.AddComment(accA, td.ID, nexus, "mine")
	if err != nil {
		t.Fatal(err)
	}
	before := ts.objectOf(td)
	mixed := Account{Address: accA.Address, Mailbox: accA.Mailbox}
	mixed.Mailbox.Tenant = accC.Mailbox.Tenant // the mailbox under another tenant's id
	for _, acc := range []Account{accB, accC, mixed} {
		x, err := ts.srv.CreateTodo(acc, "", TodoPatch{Title: ptr("theirs")})
		if err != nil {
			t.Fatal(err)
		}
		_, e1 := ts.srv.Todo(acc, td.ID)
		_, e2 := ts.srv.UpdateTodo(acc, td.ID, TodoPatch{Title: ptr("x")}, "")
		_, e3 := ts.srv.CompleteTodo(acc, td.ID, "")
		_, e4 := ts.srv.ReopenTodo(acc, td.ID)
		e5 := ts.srv.DeleteTodo(acc, td.ID, SubtasksDestroy)
		_, e6 := ts.srv.AddComment(acc, td.ID, nexus, "x")
		_, e7 := ts.srv.EditComment(acc, c.ID, nexus, "x")
		_, e8 := ts.srv.DeleteComment(acc, c.ID, nexus)
		_, e9 := ts.srv.Comments(acc, td.ID, time.Time{}, 0, 10)
		for i, err := range []error{e1, e2, e3, e4, e5, e6, e7, e8, e9} {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("call %d: %v", i+1, err)
			}
		}
		var inv *InvalidTodo
		if _, err := ts.srv.UpdateTodo(acc, x.ID, TodoPatch{Parent: &td.ID}, ""); !errors.As(err, &inv) {
			t.Errorf("a parent of another mailbox: %v", err)
		}
		l, err := ts.srv.Todos(acc, time.UTC, TodoFilter{}, 0, 100)
		if err != nil || l.Total != 1 || l.Todos[0].ID != x.ID {
			t.Errorf("%+v %v", l, err)
		}
		if tags, _ := ts.srv.TodoTags(acc, time.UTC); len(tags.Tags) != 0 || tags.All.Open != 1 {
			t.Errorf("%+v", tags)
		}
		if cl, _ := ts.srv.Comments(acc, "", time.Time{}, 0, 10); cl.Total != 0 {
			t.Errorf("%+v", cl)
		}
	}
	if ts.objectOf(td) != before {
		t.Fatal("the todo was changed")
	}
	if _, err := ts.srv.Todo(Account{Address: "a@example.com"}, td.ID); err == nil {
		t.Fatal("an account without ids")
	}
}

// Changes at once, by the todo module and a CalDAV client, lose nothing; the cache never shows an old to-do.
func TestTodoConcurrentChanges(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxConcurrentRequests = 32 })
	td := mustCreate(t, ts, TodoPatch{Title: ptr("t")})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range 5 {
				if _, err := ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr(fmt.Sprint(i, n)), Parent: &td.ID}); err != nil {
					t.Error(err)
				}
				var p TodoPatch
				if i%2 == 0 {
					p.Title = ptr(fmt.Sprint("title ", i, n))
				} else {
					p.Description = ptr(fmt.Sprint("text ", i, n))
				}
				if up, err := ts.srv.UpdateTodo(accA, td.ID, p, ""); err != nil || p.Title == nil && up.Description == "" {
					t.Error(up, err)
				}
			}
		}()
	}
	wg.Wait()
	got, err := ts.srv.Todo(accA, td.ID)
	if err != nil || got.Subtasks != 40 || !strings.HasPrefix(got.Title, "title ") || !strings.HasPrefix(got.Description, "text ") {
		t.Fatalf("%+v %v", got, err)
	}
	if snap := snapshot(t, ts, accA); len(snap.Calendars) != 2 {
		t.Fatalf("%d calendars", len(snap.Calendars))
	}
}

// --- comments ---

var (
	nexus  = CommentAuthor{Kind: AuthorKey, ID: "key_01", Name: "Nexus"}
	person = CommentAuthor{Kind: AuthorPerson, ID: "a1", Name: "a@example.com"}
)

func commentTexts(t testing.TB, ts *testServer, todo, since string) []string {
	t.Helper()
	var at time.Time
	if since != "" {
		var err error
		if at, err = time.Parse(time.RFC3339Nano, since); err != nil {
			t.Fatal(err)
		}
	}
	l, err := ts.srv.Comments(accA, todo, at, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, c := range l.Comments {
		out = append(out, c.Text)
	}
	return out
}

func commentFiles(t testing.TB, ts *testServer) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(accountDir(t, ts, accA), commentsDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// Comments are added, listed since a moment, and changed and deleted by their author only; the to-do's object does
// not know them.
func TestTodoComments(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.setClock("2026-12-14T10:00:00.100Z")
	a, b := mustCreate(t, ts, TodoPatch{Title: ptr("a")}), mustCreate(t, ts, TodoPatch{Title: ptr("b")})
	before := ts.objectOf(a)
	one, err := ts.srv.AddComment(accA, a.ID, nexus, "one <b>\nline")
	if err != nil || one.Author != nexus || one.Todo != a.ID || one.Created.Format(inMillisTest) != "2026-12-14T10:00:00.100Z" || !one.Edited.IsZero() {
		t.Fatalf("%+v %v", one, err)
	}
	ts.setClock("2026-12-14T10:00:05.000Z")
	if _, err := ts.srv.AddComment(accA, a.ID, person, "two"); err != nil {
		t.Fatal(err)
	}
	ts.setClock("2026-12-14T10:00:06.000Z")
	if _, err := ts.srv.AddComment(accA, b.ID, person, "three"); err != nil {
		t.Fatal(err)
	}
	wantTitles(t, "of a todo", commentTexts(t, ts, a.ID, ""), "one <b>\nline", "two")
	wantTitles(t, "of all", commentTexts(t, ts, "", ""), "one <b>\nline", "two", "three")
	wantTitles(t, "since a moment, itself included", commentTexts(t, ts, "", "2026-12-14T10:00:05Z"), "two", "three")
	wantTitles(t, "since after it", commentTexts(t, ts, "", "2026-12-14T10:00:05.001Z"), "three")

	got, _ := ts.srv.Todo(accA, a.ID)
	if got.Comments != 2 || got.LastComment.Format(inMillisTest) != "2026-12-14T10:00:05.000Z" || got.Version != a.Version || !got.Updated.Equal(a.Updated) || ts.objectOf(a) != before {
		t.Fatalf("%+v", got)
	}
	// only the author: not another key, not the person, not a person with the key's id
	for _, who := range []CommentAuthor{person, {Kind: AuthorKey, ID: "key_02", Name: "Nexus"}, {Kind: AuthorPerson, ID: nexus.ID, Name: "Nexus"}} {
		if _, err := ts.srv.EditComment(accA, one.ID, who, "x"); !errors.Is(err, ErrNotAuthor) {
			t.Fatal(who, err)
		}
		if _, err := ts.srv.DeleteComment(accA, one.ID, who); !errors.Is(err, ErrNotAuthor) {
			t.Fatal(who, err)
		}
	}
	// the author's key may have a new label; the same text is no edit
	renamed := CommentAuthor{Kind: AuthorKey, ID: nexus.ID, Name: "Other label"}
	ts.setClock("2026-12-14T10:00:10Z")
	if c, err := ts.srv.EditComment(accA, one.ID, renamed, one.Text); err != nil || !c.Edited.IsZero() {
		t.Fatal(c, err)
	}
	c, err := ts.srv.EditComment(accA, one.ID, renamed, "one, edited")
	if err != nil || c.Text != "one, edited" || c.Author != nexus || !c.Created.Equal(one.Created) || c.Edited.Format(inMillisTest) != "2026-12-14T10:00:10.000Z" {
		t.Fatalf("%+v %v", c, err)
	}
	wantTitles(t, "an edit is a change", commentTexts(t, ts, "", "2026-12-14T10:00:05.500Z"), "three", "one, edited")
	if got, _ := ts.srv.Todo(accA, a.ID); got.LastComment.Format(inMillisTest) != "2026-12-14T10:00:05.000Z" {
		t.Fatal("an edit moved last_comment_at")
	}
	// a clock a little behind puts the next change after the newest one
	ts.setClock("2026-12-14T10:00:09Z")
	if c, err = ts.srv.AddComment(accA, b.ID, nexus, "four"); err != nil || c.Created.Format(inMillisTest) != "2026-12-14T10:00:10.001Z" {
		t.Fatal(c, err)
	}
	if gone, err := ts.srv.DeleteComment(accA, one.ID, nexus); err != nil || gone.Todo != a.ID {
		t.Fatal(gone, err)
	}
	if _, err := ts.srv.DeleteComment(accA, one.ID, nexus); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	wantTitles(t, "after the delete", commentTexts(t, ts, a.ID, ""), "two")

	// bad ones
	for _, text := range []string{"", " \n", "a\x00", "a\xff", "a\r\nb", strings.Repeat("a", MaxCommentBytes+1)} {
		var inv *InvalidTodo
		if _, err := ts.srv.AddComment(accA, a.ID, nexus, text); !errors.As(err, &inv) || inv.TooLong != (len(text) > MaxCommentBytes) {
			t.Errorf("%.10q: %v", text, err)
		}
	}
	for _, who := range []CommentAuthor{{}, {Kind: "robot", ID: "x"}, {Kind: AuthorKey}, {Kind: AuthorKey, ID: "a\nb"}, {Kind: AuthorKey, ID: "x", Name: strings.Repeat("n", maxAuthorName+1)}} {
		if _, err := ts.srv.AddComment(accA, a.ID, who, "x"); err == nil {
			t.Errorf("%+v", who)
		}
	}
}

const inMillisTest = "2006-01-02T15:04:05.000Z07:00"

// The comments go with their todo, whichever protocol removes it, and stay when another program rewrites it.
func TestTodoCommentsGoWithTheTodo(t *testing.T) {
	add := func(ts *testServer) Todo {
		expect(t, ts.put(defCal+"x.ics", vtodo("x", "SUMMARY:x")), http.StatusCreated)
		l, _ := ts.srv.Todos(accA, time.UTC, TodoFilter{}, 0, 1)
		if _, err := ts.srv.AddComment(accA, l.Todos[0].ID, nexus, "hello"); err != nil {
			t.Fatal(err)
		}
		return l.Todos[0].Todo
	}
	for name, remove := range map[string]func(ts *testServer, td Todo) error{
		"the todo module": func(ts *testServer, td Todo) error { return ts.srv.DeleteTodo(accA, td.ID, "") },
		"an extension":    func(ts *testServer, td Todo) error { return ts.srv.DestroyTask(accA, td.ID) },
		"CalDAV": func(ts *testServer, _ Todo) error {
			expect(t, ts.do(http.MethodDelete, defCal+"x.ics", ""), http.StatusNoContent)
			return nil
		},
		"the calendar's DELETE": func(ts *testServer, _ Todo) error {
			expect(t, ts.do(http.MethodDelete, defCal, ""), http.StatusNoContent)
			return nil
		},
		"an event in its place": func(ts *testServer, _ Todo) error {
			expect(t, ts.put(defCal+"x.ics", event("x", "20270105T090000Z", "20270105T100000Z")), http.StatusNoContent)
			return nil
		},
		"an import over it": func(ts *testServer, _ Todo) error {
			_, res, err := ts.srv.Import(accA, "", [][]byte{[]byte(event("x", "20270105T090000Z", "20270105T100000Z"))}, true)
			if err == nil && res[0].Outcome != ImportReplaced {
				t.Fatalf("%+v", res)
			}
			return err
		},
	} {
		ts := newTestServer(t, nil)
		snapshot(t, ts, accA)
		td := add(ts)
		expect(t, ts.put(defCal+"x.ics", vtodo("x", "SUMMARY:rewritten")), http.StatusNoContent)
		if got, _ := ts.srv.Todo(accA, td.ID); got.Comments != 1 || got.Title != "rewritten" {
			t.Fatalf("%s: a rewrite lost the comments: %+v", name, got)
		}
		if err := remove(ts, td); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := commentFiles(t, ts); n != 1 { // the index only
			t.Errorf("%s: %d files left", name, n)
		}
		if l := commentTexts(t, ts, "", ""); len(l) != 0 {
			t.Errorf("%s: %q", name, l)
		}
	}
}

// A crash between the removal of a to-do and that of its comments is made good by the next read; so is an index
// written by nobody else. Damage in the comments does not stop the calendars.
func TestTodoCommentsAfterACrash(t *testing.T) {
	ts := newTestServer(t, nil)
	td := mustCreate(t, ts, TodoPatch{Title: ptr("a")})
	if _, err := ts.srv.AddComment(accA, td.ID, nexus, "left behind"); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(accountDir(t, ts, accA), commentsDir, "index.json")
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	threads, _ := filepath.Glob(filepath.Join(filepath.Dir(index), "*.json"))
	saved := map[string][]byte{}
	for _, f := range threads {
		saved[f], _ = os.ReadFile(f)
	}
	if err := ts.srv.DeleteTodo(accA, td.ID, ""); err != nil {
		t.Fatal(err)
	}
	for f, b := range saved { // as the crash left them
		if err := os.WriteFile(f, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if l := commentTexts(t, ts, "", ""); len(l) != 0 || commentFiles(t, ts) != 1 {
		t.Fatalf("%q, %d files", l, commentFiles(t, ts))
	}
	if err := os.WriteFile(index, data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.srv.Comments(accA, "", time.Time{}, 0, 10); err == nil {
		t.Fatal("a damaged index is told")
	}
	expect(t, ts.put(defCal+"e.ics", event("e", "20270105T090000Z", "20270105T100000Z")), http.StatusCreated)
}

// The comments' limits: 1000 a todo, and their bytes are part of the mailbox's calendar storage.
func TestTodoCommentLimits(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxAccountBytes = 64 << 10 })
	td := mustCreate(t, ts, TodoPatch{Title: ptr("a")})
	big := strings.Repeat("\n", MaxCommentBytes) + "" // blank
	if _, err := ts.srv.AddComment(accA, td.ID, nexus, big); err == nil {
		t.Fatal("a blank comment")
	}
	big = strings.Repeat("\"", MaxCommentBytes) // each byte is escaped to two
	c, err := ts.srv.AddComment(accA, td.ID, nexus, big)
	if err != nil || c.Text != big {
		t.Fatal(err)
	}
	if _, err := ts.srv.AddComment(accA, td.ID, nexus, big); !errors.Is(err, ErrOverQuota) {
		t.Fatal(err)
	}
	if w := ts.put(defCal+"e.ics", event("e", "20270105T090000Z", "20270105T100000Z", "DESCRIPTION:"+strings.Repeat("d", 40<<10))); w.Code != http.StatusInsufficientStorage {
		t.Fatal("the comments' bytes are not counted:", w.Code)
	}
	if _, err := ts.srv.DeleteComment(accA, c.ID, nexus); err != nil {
		t.Fatal("a full storage keeps a comment:", err)
	}

	ts = newTestServer(t, nil)
	td = mustCreate(t, ts, TodoPatch{Title: ptr("a")})
	if _, err := ts.srv.AddComment(accA, td.ID, nexus, "first"); err != nil {
		t.Fatal(err)
	}
	// fill the thread at once: a thousand fsynced writes are not the test
	unlock := ts.st.lock(accA.Mailbox)
	idx, err := ts.st.commentIndex(accA.Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := ts.st.readThread(accA.Mailbox, idx.Todos[td.ID])
	for len(list) < MaxCommentsPerTodo-1 {
		list = append(list, storedComment{ID: "tc" + newBlobID(), Author: nexus, Created: list[0].Created, Text: "x"})
	}
	data, _ := encodeThread(list)
	if err := ts.st.writeThread(accA.Mailbox, idx, td.ID, list, data); err != nil {
		t.Fatal(err)
	}
	unlock()
	if _, err := ts.srv.AddComment(accA, td.ID, nexus, "the thousandth"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.srv.AddComment(accA, td.ID, nexus, "one more"); !errors.Is(err, ErrTooManyComments) {
		t.Fatal(err)
	}
}

// FuzzTodo: whatever to-do a client puts is read as a todo without a panic, and a merge into it keeps it an object a
// calendar takes, with the values given.
func FuzzTodo(f *testing.F) {
	f.Add(vtodo("f", "SUMMARY:One", "DUE;VALUE=DATE:20261224", "DTSTART;VALUE=DATE:20261220"), "2026-12-14T10:00:00Z", "title", "tag, one")
	f.Add(vtodo("f", "DTSTART;TZID=Europe/Copenhagen:20261220T100000", "DURATION:PT1H", "RELATED-TO:f"), "2026-12-14", "a\\;b", "é")
	f.Add(vtodo("f", "DUE:00010101T000000", "CATEGORIES:a\\", "PRIORITY:7"), "", "x", "")
	f.Fuzz(func(t *testing.T, body, due, title, tag string) {
		cal, err := ical.Parse([]byte(body))
		if err != nil || ical.Validate(cal) != nil {
			return
		}
		if comp, _, err := checkResource(cal, supportedComps); err != nil || comp != "VTODO" {
			return
		}
		m := todoMain(cal)
		td := todoOf(cal, m)
		td.ID = "x"
		for _, loc := range []*time.Location{time.UTC, zone(t, "Europe/Copenhagen")} {
			c := newTodoClock(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), loc)
			for _, v := range TodoViews {
				c.in(v, &td)
			}
			if c.compare(&td, &td) != 0 {
				t.Fatal("a todo is not equal to itself")
			}
		}
		p := TodoPatch{Title: &title, Due: &due, Tags: &[]string{tag}, Description: &title, Priority: ptr("low"), Done: ptr(!td.Done)}
		if _, err := p.apply(cal, &td, time.Unix(0, 0)); err != nil {
			return
		}
		if td.Recurring {
			return // refused by UpdateTodo
		}
		out, err := cal.Encode()
		if err != nil {
			t.Fatal(err)
		}
		again, err := ical.Parse(out)
		if err == nil {
			err = ical.Validate(again)
		}
		if err != nil {
			t.Fatalf("a merge broke the to-do: %v\n%s", err, out)
		}
		got := todoOf(again, todoMain(again))
		if got.Title != title || got.Due != due || got.Description != title || got.Priority != "low" || got.Done == td.Done || !slices.Equal(got.Tags, normalTags([]string{tag})) {
			t.Fatalf("%+v\n%s", got, out)
		}
	})
}
