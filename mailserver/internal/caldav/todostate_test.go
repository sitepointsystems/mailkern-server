// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// follower keeps the states a JMAP client has, and asks what changed since.
type follower struct {
	ts              *testServer
	todos, comments string
}

func follow(ts *testServer) *follower {
	ts.t.Helper()
	f := &follower{ts: ts, comments: ts.st.CommentState(accA.Mailbox)}
	var err error
	if f.todos, err = ts.srv.TodoState(accA); err != nil {
		ts.t.Fatal(err)
	}
	return f
}

// want checks what changed of the todos since the last call: created, updated and destroyed ids.
func (f *follower) want(what string, created, updated, destroyed []string) {
	f.ts.t.Helper()
	ch, err := f.ts.srv.TodoChanges(accA, f.todos, 100)
	if err != nil {
		f.ts.t.Fatalf("%s: %v", what, err)
	}
	sameIDs(f.ts.t, what+", created", ch.Created, created)
	sameIDs(f.ts.t, what+", updated", ch.Updated, updated)
	sameIDs(f.ts.t, what+", destroyed", ch.Destroyed, destroyed)
	if changed := len(created)+len(updated)+len(destroyed) > 0; changed != (ch.NewState != f.todos) {
		f.ts.t.Fatalf("%s: the state went from %s to %s", what, f.todos, ch.NewState)
	}
	if now, err := f.ts.srv.TodoState(accA); err != nil || now != ch.NewState {
		f.ts.t.Fatalf("%s: the state is %s, the changes end at %s: %v", what, now, ch.NewState, err)
	}
	f.todos = ch.NewState
}

func (f *follower) wantComments(what string, created, updated, destroyed []string) {
	f.ts.t.Helper()
	ch, err := f.ts.st.CommentChanges(accA.Mailbox, f.comments, 100)
	if err != nil {
		f.ts.t.Fatalf("%s: %v", what, err)
	}
	sameIDs(f.ts.t, what+", comments created", ch.Created, created)
	sameIDs(f.ts.t, what+", comments updated", ch.Updated, updated)
	sameIDs(f.ts.t, what+", comments destroyed", ch.Destroyed, destroyed)
	f.comments = ch.NewState
}

func sameIDs(t testing.TB, what string, got, want []string) {
	t.Helper()
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: %v, want %v", what, got, want)
	}
}

// Every change is told, whoever made it: here, a CalDAV client, an extension's calls, or the removal of a calendar. A
// todo whose counts or parent change with another's write is updated too, and what shows nothing new is not.
func TestTodoChangesByEveryProtocol(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.setClock("2026-12-14T10:00:00Z")
	f := follow(ts)
	f.want("nothing", nil, nil, nil)

	a := mustCreate(t, ts, TodoPatch{Title: ptr("a")})
	f.want("a todo made here", []string{a.ID}, nil, nil)
	sub := mustCreate(t, ts, TodoPatch{Title: ptr("sub"), Parent: &a.ID})
	f.want("a subtask", []string{sub.ID}, []string{a.ID}, nil)
	if _, err := ts.srv.CompleteTodo(accA, sub.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.want("a subtask completed", nil, []string{a.ID, sub.ID}, nil)
	if _, err := ts.srv.UpdateTodo(accA, a.ID, TodoPatch{Title: ptr("a")}, ""); err != nil {
		t.Fatal(err)
	}
	f.want("the same title", nil, nil, nil)

	expect(t, ts.put(home+"calendar/c.ics", vtodo("c", "SUMMARY:from a client")), http.StatusCreated)
	l, err := ts.srv.Todos(accA, time.UTC, TodoFilter{Text: "from a client"}, 0, 10)
	if err != nil || len(l.Todos) != 1 {
		t.Fatal(l, err)
	}
	c := l.Todos[0].ID
	f.want("a PUT", []string{c}, nil, nil)
	expect(t, ts.put(home+"calendar/c.ics", vtodo("c", "SUMMARY:from a client", "RELATED-TO:"+a.UID)), http.StatusNoContent)
	f.want("a PUT that makes it a subtask", nil, []string{a.ID, c}, nil)
	expect(t, ts.put(home+"calendar/e.ics", event("e", "20261220T100000Z", "20261220T110000Z")), http.StatusCreated)
	f.want("an event", nil, nil, nil)

	if _, err := ts.srv.UpdateTask(accA, c, []byte(vtodo("c", "SUMMARY:by a phone", "RELATED-TO:"+a.UID)), ""); err != nil {
		t.Fatal(err)
	}
	f.want("an extension", nil, []string{c}, nil)

	// the parent goes: its subtasks stay, without a parent
	if err := ts.srv.DestroyTask(accA, a.ID); err != nil {
		t.Fatal(err)
	}
	f.want("the parent deleted by another program", nil, []string{sub.ID, c}, []string{a.ID})

	if _, err := ts.srv.AddComment(accA, c, nexus, "one"); err != nil {
		t.Fatal(err)
	}
	f.want("a comment", nil, []string{c}, nil)
	expect(t, ts.do(http.MethodDelete, home+"calendar/", ""), http.StatusNoContent)
	f.want("its calendar deleted", nil, nil, []string{c})
}

// A comment is a change of its own type and, as its todo counts it, of the todo; an edit is none of the todo.
func TestTodoCommentChanges(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.setClock("2026-12-14T10:00:00Z")
	a, b := mustCreate(t, ts, TodoPatch{Title: ptr("a")}), mustCreate(t, ts, TodoPatch{Title: ptr("b")})
	f := follow(ts)
	f.wantComments("nothing", nil, nil, nil)

	c1, err1 := ts.srv.AddComment(accA, a.ID, person, "one")
	c2, err2 := ts.srv.AddComment(accA, a.ID, nexus, "two")
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	f.wantComments("two comments", []string{c1.ID, c2.ID}, nil, nil)
	f.want("two comments", nil, []string{a.ID}, nil)

	if _, err := ts.srv.EditComment(accA, c1.ID, person, "one, edited"); err != nil {
		t.Fatal(err)
	}
	f.wantComments("an edit", nil, []string{c1.ID}, nil)
	f.want("an edit", nil, nil, nil)
	if _, err := ts.srv.EditComment(accA, c1.ID, person, "one, edited"); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.srv.EditComment(accA, c1.ID, nexus, "not mine"); !errors.Is(err, ErrNotAuthor) {
		t.Fatal(err)
	}
	f.wantComments("the same text, and one refused", nil, nil, nil)

	if _, err := ts.srv.DeleteComment(accA, c1.ID, person); err != nil {
		t.Fatal(err)
	}
	f.wantComments("a delete", nil, nil, []string{c1.ID})
	f.want("a delete", nil, []string{a.ID}, nil)

	if err := ts.srv.DeleteTodo(accA, a.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.wantComments("the todo deleted", nil, nil, []string{c2.ID})
	f.want("the todo deleted", nil, nil, []string{a.ID})

	all, err := ts.srv.CommentsByID(accA, nil, 10)
	if err != nil || len(all) != 0 {
		t.Fatal(all, err)
	}
	for i := range 3 {
		if _, err := ts.srv.AddComment(accA, b.ID, person, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ts.srv.CommentsByID(accA, nil, 2); !errors.Is(err, ErrTooManyComments) {
		t.Fatal(err)
	}
	if all, err = ts.srv.CommentsByID(accA, nil, 3); err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
	if got, err := ts.srv.CommentsByID(accA, []string{c1.ID, "x"}, 10); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

// The states of one mailbox say nothing of another's, a state of before a restart is unknown, a short answer goes on
// where it ended, and asking for the state makes no calendar.
func TestTodoStates(t *testing.T) {
	ts := newTestServer(t, nil)
	f := follow(ts)
	if none, err := ts.st.noCalendars(accA.Mailbox); err != nil || !none {
		t.Fatalf("asking for the state made a calendar: %v", err)
	}
	var ids []string
	for i := range 5 {
		ids = append(ids, mustCreate(t, ts, TodoPatch{Title: ptr(fmt.Sprint(i))}).ID)
	}
	var got []string
	state, more := f.todos, true
	for n := 0; more; n++ {
		ch, err := ts.srv.TodoChanges(accA, state, 2)
		if err != nil || n > 3 || len(ch.Created) > 2 {
			t.Fatal(ch, n, err)
		}
		got, state, more = append(got, ch.Created...), ch.NewState, ch.HasMore
	}
	sameIDs(t, "in pieces", got, ids)

	for _, bad := range []string{"", "x", "0-0", state + "0"} {
		if _, err := ts.srv.TodoChanges(accA, bad, 10); !errors.Is(err, ErrStateUnknown) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := ts.srv.TodoChanges(accB, state, 10); !errors.Is(err, ErrStateUnknown) {
		t.Error("another mailbox's state is known:", err)
	}

	again, err := OpenStorage(ts.st.root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts.srv.st = again
	if _, err := ts.srv.TodoChanges(accA, state, 10); !errors.Is(err, ErrStateUnknown) {
		t.Error("a state of before the restart is known:", err)
	}
	if _, err := again.CommentChanges(accA.Mailbox, f.comments, 10); !errors.Is(err, ErrStateUnknown) {
		t.Error("a comment state of before the restart is known:", err)
	}
}

// Changes made while others ask are told once each, and what the follower puts together is what is there.
func TestTodoChangesWhileWriting(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxConcurrentRequests = 32 })
	f := follow(ts)
	var writers, readers sync.WaitGroup
	stop := make(chan struct{})
	for range 3 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if _, err := ts.srv.TodoBook(accA); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	for i := range 4 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for n := range 6 {
				td, err := ts.srv.CreateTodo(accA, "", TodoPatch{Title: ptr(fmt.Sprint(i, n))})
				if err == nil && n%2 == 0 {
					err = ts.srv.DeleteTodo(accA, td.ID, "")
				}
				if err != nil {
					t.Error(err)
				}
			}
		}()
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	book, err := ts.srv.TodoBook(accA)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, td := range book.Todos() {
		want = append(want, td.ID)
	}
	if len(want) != 12 {
		t.Fatalf("%d todos", len(want))
	}
	f.want("all", want, nil, nil)
}

// The todos remembered and the records are counted right when an account's log is forgotten.
func TestTodoLogBounds(t *testing.T) {
	ts := newTestServer(t, nil)
	f := follow(ts)
	a := mustCreate(t, ts, TodoPatch{Title: ptr("a")})
	if _, err := ts.srv.AddComment(accA, a.ID, person, "one"); err != nil {
		t.Fatal(err)
	}
	f.want("a todo", []string{a.ID}, nil, nil)
	l := ts.st.changes
	if l.marks != 1 || l.records == 0 {
		t.Fatalf("%d todos remembered, %d records", l.marks, l.records)
	}
	ts.st.forget(accA.Mailbox)
	if l.marks != 0 || l.records != 0 {
		t.Fatalf("after forgetting: %d todos remembered, %d records", l.marks, l.records)
	}
	if _, err := ts.srv.TodoChanges(accA, f.todos, 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatal(err)
	}

	// past the bound the account used longest ago is forgotten, never the one at hand
	other := store.Mailbox{Tenant: accA.Mailbox.Tenant, ID: "99999999-9999-4999-8999-999999999999"}
	l.mu.Lock()
	l.account(other)
	l.marks += maxTodoMarksAll + 1
	l.trim(accA.Mailbox, l.account(accA.Mailbox))
	_, kept := l.accounts[accA.Mailbox]
	_, gone := l.accounts[other]
	l.mu.Unlock()
	if !kept || gone {
		t.Fatalf("kept %v, the other one there %v", kept, gone)
	}
}

// The sorts: high priority first, the title without case, and what has no deadline or time last in both directions.
func TestTodoSorts(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.setClock("2026-12-14T10:00:00Z")
	mustCreate(t, ts, TodoPatch{Title: ptr("b"), Due: ptr("2026-12-20"), Priority: ptr("low")})
	ts.setClock("2026-12-14T11:00:00Z")
	mustCreate(t, ts, TodoPatch{Title: ptr("A"), Due: ptr("2026-12-18T09:00:00Z"), Priority: ptr("high"), Done: ptr(true)})
	ts.setClock("2026-12-14T12:00:00Z")
	mustCreate(t, ts, TodoPatch{Title: ptr("c")})
	book, err := ts.srv.TodoBook(accA)
	if err != nil {
		t.Fatal(err)
	}
	c := ts.srv.TodoClock(time.UTC)
	for _, x := range []struct {
		sort     string
		up, down []string
	}{
		{"due", []string{"A", "b", "c"}, []string{"b", "A", "c"}},
		{"priority", []string{"A", "b", "c"}, []string{"c", "b", "A"}},
		{"created", []string{"b", "A", "c"}, []string{"c", "A", "b"}},
		{"completed", []string{"A", "", ""}, []string{"A", "", ""}},
		{"title", []string{"A", "b", "c"}, []string{"c", "b", "A"}},
	} {
		for descending, want := range map[bool][]string{false: x.up, true: x.down} {
			list := slices.Clone(book.Todos())
			slices.SortStableFunc(list, func(a, b *Todo) int { return c.CompareBy(x.sort, descending, a, b) })
			for i, w := range want {
				if w != "" && list[i].Title != w {
					t.Errorf("%s, descending %v: place %d is %q, want %q", x.sort, descending, i, list[i].Title, w)
				}
			}
		}
	}
}
