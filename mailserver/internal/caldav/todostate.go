// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The state of the todos, for JMAP's Todo/changes and push (docs/TODOS.md, slice T3, work item #1082).
//
// A todo shows more than its own object says: its parent, and the counts of its subtasks and comments. So a write of
// one to-do, by whatever protocol, can change others, and the writer does not know which. The change log therefore
// only counts the writes; who asks for the state reads the todos, and what differs from the todos of the last look is
// logged then. Without a write since, the state is the one of the last look and nothing is read.

// todoMark is a digest of everything a todo shows.
type todoMark [16]byte

func (t *Todo) mark() todoMark {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%s\x00%d\x00%d\x00%d\x00%d", t.Version, t.Updated.Unix(), t.Parent,
		t.Subtasks, t.OpenSubtasks, t.Comments, t.LastComment.UnixMilli()))
	return todoMark(sum[:16])
}

// TodoBook is every todo of an account at one moment, with the state they are in.
type TodoBook struct {
	State string
	set   *todoSet
}

// Todos are the todos, in no order a caller may count on. They are not to be changed.
func (b *TodoBook) Todos() []*Todo { return b.set.todos }

// Todo is the todo with the id, or nil.
func (b *TodoBook) Todo(id string) *Todo { return b.set.byID[id] }

// Tags counts the todos of each view, as Server.TodoTags.
func (b *TodoBook) Tags(c TodoClock) TodoTags { return b.set.tags(c) }

// TodoBook reads the account's todos and their state.
func (s *Server) TodoBook(acc Account) (*TodoBook, error) {
	defer s.todoSync.lock(acc.Mailbox)()
	return s.lookAtTodos(acc)
}

// lookAtTodos reads the todos and logs what changed since the last look. The caller holds todoSync, so looks follow
// one another and a later one never sees older todos. A write during the look is counted after it, so the next look
// reads them again.
func (s *Server) lookAtTodos(acc Account) (*TodoBook, error) {
	_, epoch, writes, _ := s.st.todoState(acc.Mailbox)
	set, err := s.loadTodos(acc)
	if err != nil {
		return nil, err
	}
	return &TodoBook{State: s.st.logTodos(acc.Mailbox, epoch, writes, set), set: set}, nil
}

// TodoState is the state of the account's todos. It makes no calendar for an account that has none yet.
func (s *Server) TodoState(acc Account) (string, error) {
	if state, _, _, known := s.st.todoState(acc.Mailbox); known {
		return state, nil
	}
	defer s.todoSync.lock(acc.Mailbox)()
	state, epoch, writes, known := s.st.todoState(acc.Mailbox)
	if known {
		return state, nil
	}
	if none, err := s.st.noCalendars(acc.Mailbox); err != nil {
		return "", err
	} else if none {
		return s.st.logTodos(acc.Mailbox, epoch, writes, &todoSet{}), nil
	}
	b, err := s.lookAtTodos(acc)
	if err != nil {
		return "", err
	}
	return b.State, nil
}

// TodoChanges tells which todos changed since a state, at most max ids (max at least 1).
func (s *Server) TodoChanges(acc Account, state string, max int) (Changes, error) {
	if _, err := s.TodoState(acc); err != nil {
		return Changes{}, err
	}
	return s.st.objChanges(acc.Mailbox, state, max, func(a *accountLog) *objLog { return &a.todos })
}

// noCalendars tells that the account's calendars were never used, so it has no todos.
func (s *Storage) noCalendars(mb store.Mailbox) (bool, error) {
	dir, err := s.accountDir(mb)
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(filepath.Join(dir, "calendars.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// todoState is the state of the last look at the todos, and whether it is still the one of now. epoch and writes
// say when that was asked, for logTodos.
func (s *Storage) todoState(mb store.Mailbox) (state, epoch string, writes uint64, known bool) {
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	return a.state(&a.todos), a.epoch, a.writes, a.marks != nil && a.marksAt == a.writes
}

// logTodos logs how the todos of set, read after epoch and writes were asked, differ from those of the last look,
// and returns their state.
func (s *Storage) logTodos(mb store.Mailbox, epoch string, writes uint64, set *todoSet) string {
	now := make(map[string]todoMark, len(set.todos))
	for _, t := range set.todos {
		now[t.ID] = t.mark()
	}
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	if a.marks != nil {
		var created, updated, destroyed []string
		for id, m := range now {
			if was, ok := a.marks[id]; !ok {
				created = append(created, id)
			} else if was != m {
				updated = append(updated, id)
			}
		}
		for id := range a.marks {
			if _, ok := now[id]; !ok {
				destroyed = append(destroyed, id)
			}
		}
		for _, ids := range [][]string{created, updated, destroyed} {
			slices.Sort(ids)
		}
		l.add(&a.todos, created, recCreated)
		l.add(&a.todos, updated, recUpdated)
		l.add(&a.todos, destroyed, recDestroyed)
	}
	l.marks += len(now) - len(a.marks)
	a.marks, a.marksAt = now, writes
	if epoch != a.epoch {
		a.marksAt = a.writes - 1 // the log began again during the look: look again the next time
	}
	l.trim(mb, a)
	return a.state(&a.todos)
}
