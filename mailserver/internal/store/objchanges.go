package store

import (
	"slices"
	"strconv"
)

// The changes of messages and threads (M4.5), for JMAP's Email/changes and Thread/changes (RFC 8620, 5.2).
//
// Each change of a message or a thread is one event under its own counter of the mailbox-wide change log
// (changes.go), so every counter is a state a client can be given, and a long run of changes can be paged at
// any point. The events are kept in memory, at most maxObjEvents of each kind: when there are more, the older
// half is dropped and a state from before them is unknown, and the client fetches again (cannotCalculateChanges),
// as after a restart.
//
// A message is created when it comes in, updated when its flags, keywords or folder change, and destroyed when
// it is expunged or its folder is removed. A move is an update: the message keeps its file and its id (move.go).
// A thread is created with its first message, updated when a message joins or leaves it, and destroyed with its
// last message.

var maxObjEvents = 20000 // a variable for the tests

const (
	evCreated = iota
	evUpdated
	evDestroyed
)

type objEvent struct {
	id   string
	at   uint64
	kind uint8
	// folders are the folders the change happened in: one, or the two of a move; "" when unused
	folders [2]string
}

type objLog struct {
	events []objEvent
	floor  uint64 // states below this are unknown
}

// note adds an event under a new counter, in the folders given (at most two).
func (c *changeLog) note(l *objLog, id string, kind uint8, folders ...string) {
	c.bump()
	e := objEvent{id: id, at: c.seq, kind: kind}
	copy(e.folders[:], folders)
	c.touch(e.folders[:]...)
	l.events = append(l.events, e)
	if n := len(l.events); n > maxObjEvents {
		half := n / 2
		l.floor = l.events[half-1].at
		l.events = slices.Clone(l.events[half:])
	}
}

// forget makes every state before now unknown for both logs: used when changes happened that could not be told
// one by one (a folder removed whose index could not be read).
func (c *changeLog) forget() {
	c.bump()
	c.emails = objLog{floor: c.seq}
	c.threads = objLog{floor: c.seq}
}

// Changes are the objects changed since a state (RFC 8620, 5.2), oldest first.
type Changes struct {
	Created, Updated, Destroyed []string
	// NewState is the state these changes lead to; HasMore says there are more after it.
	NewState string
	HasMore  bool
}

// changes returns at most limit objects changed since a state; with a view, only the changes in its folders.
func (c *changeLog) changes(l *objLog, since string, limit int, view View) (Changes, error) {
	from, ok := c.parse(since)
	if !ok || from < l.floor || limit < 1 {
		return Changes{}, ErrStateUnknown
	}
	evs := l.events[sortSearch(l.events, from):]
	first, last := map[string]uint8{}, map[string]uint8{}
	var order []string
	out := Changes{NewState: c.state()}
	if view != nil {
		out.NewState = c.viewState(view)
	}
	var prev uint64 // the counter of the last event taken
	for _, e := range evs {
		if view != nil && !e.in(view) {
			continue
		}
		if _, seen := first[e.id]; !seen {
			if len(order) == limit {
				out.NewState, out.HasMore = c.epoch+"-"+strconv.FormatUint(prev, 10), true
				break
			}
			first[e.id] = e.kind
			order = append(order, e.id)
		}
		last[e.id] = e.kind
		prev = e.at
	}
	for _, id := range order {
		switch made, gone := first[id] == evCreated, last[id] == evDestroyed; {
		case made && gone: // came and went between the two states
		case made:
			out.Created = append(out.Created, id)
		case gone:
			out.Destroyed = append(out.Destroyed, id)
		default:
			out.Updated = append(out.Updated, id)
		}
	}
	return out, nil
}

// in reports whether the event happened in a folder of the view.
func (e objEvent) in(view View) bool {
	for _, f := range e.folders {
		if f != "" && view(f) {
			return true
		}
	}
	return false
}

// sortSearch is the index of the first event after counter from.
func sortSearch(evs []objEvent, from uint64) int {
	i, _ := slices.BinarySearchFunc(evs, from+1, func(e objEvent, at uint64) int {
		switch {
		case e.at < at:
			return -1
		case e.at > at:
			return 1
		}
		return 0
	})
	return i
}

// EmailChanges returns at most limit messages (by blob id) changed since a state.
func (h *Handle) EmailChanges(since string, limit int) (Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changes.changes(&h.changes.emails, since, limit, nil)
}

// ThreadChanges returns at most limit threads changed since a state.
func (h *Handle) ThreadChanges(since string, limit int) (Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changes.changes(&h.changes.threads, since, limit, nil)
}

// EmailChangesIn is EmailChanges for an account that sees only the folders of view (M8.2c): only the changes of
// messages in those folders count, a move when either folder is one of them. Its states are the view's
// (ViewState).
func (h *Handle) EmailChangesIn(since string, limit int, view View) (Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changes.changes(&h.changes.emails, since, limit, view)
}

// ThreadChangesIn is ThreadChanges for an account that sees only the folders of view: a thread counts as changed
// when a message of it changed in one of those folders.
func (h *Handle) ThreadChangesIn(since string, limit int, view View) (Changes, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changes.changes(&h.changes.threads, since, limit, view)
}

// noteAdded counts a new message of a folder in its thread and notes the changes. Call it with h.mu held, after
// the message is applied; the thread index must have been taken (threadsLocked) before, so it does not hold the
// message yet.
func (h *Handle) noteAdded(m Message, folder string) {
	t := h.threads
	joined := t.count[m.Thread] > 0
	t.add(m)
	h.changes.note(&h.changes.emails, m.Blob, evCreated, folder)
	if joined {
		h.changes.note(&h.changes.threads, m.Thread, evUpdated, folder)
	} else {
		h.changes.note(&h.changes.threads, m.Thread, evCreated, folder)
	}
}

// noteRemoved uncounts messages expunged from a folder and notes the changes; stillThere names the files another
// folder still holds (move.go). Call it with h.mu held, after the records are applied; the thread index must have
// been taken (threadsLocked) before, so it still holds the messages.
func (h *Handle) noteRemoved(msgs []Message, folder string, stillThere map[string]bool) {
	t := h.threads
	for _, m := range msgs {
		if stillThere[m.Blob] {
			h.changes.note(&h.changes.emails, m.Blob, evUpdated, folder)
		} else {
			h.changes.note(&h.changes.emails, m.Blob, evDestroyed, folder)
		}
		if t.remove(m) {
			h.changes.note(&h.changes.threads, m.Thread, evDestroyed, folder)
		} else {
			h.changes.note(&h.changes.threads, m.Thread, evUpdated, folder)
		}
	}
}
