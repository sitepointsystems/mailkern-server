package store

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// The mailbox-wide state (docs/MAILSERVER.md, section 2: "a mailbox-wide counter ... gives the JMAP state
// strings"). Every change of a mailbox goes through its Handle, so the Handle counts them: a folder's records
// (its messages and flags) and the folder list (names, roles, subscriptions, folders made and removed) each
// raise one counter, and the Handle remembers for every folder when it last changed.
//
// The log is kept in memory only. A state names the Handle's epoch, a random value drawn when the mailbox is
// opened, so a state from before a restart is never mistaken for one of now: the changes since it cannot be
// told, and a JMAP client is told so and fetches the folder list again (RFC 8620, 5.2, cannotCalculateChanges).

// ErrStateUnknown is a state whose changes cannot be told: from before a restart, from another mailbox, too old,
// or not a state at all.
var ErrStateUnknown = errors.New("store: the changes since this state cannot be told")

// maxTombstones is how many removed folders the log remembers; a state older than the oldest dropped one is
// unknown.
const maxTombstones = MaxFolders

type tombstone struct {
	id          string
	at, created uint64
}

type changeLog struct {
	epoch string
	seq   uint64
	// for each listed folder, when it was listed in this epoch (0 if before), and when its list entry and its
	// records last changed
	created, props, counts map[string]uint64
	destroyed              []tombstone
	floor                  uint64
	// the messages and the threads that changed, each change under its own counter (M4.5)
	emails, threads objLog
	// last: for each folder, listed or removed and still remembered, the counter of the last change about it of
	// any kind (its list entry, its records, a message or a thread change in it), for ViewState
	last map[string]uint64
	// notify is told of every change (Store.OnChange, M4.6); it must not block
	notify func()
}

// bump raises the counter and tells the watchers.
func (c *changeLog) bump() {
	c.seq++
	if c.notify != nil {
		c.notify()
	}
}

func newChangeLog() changeLog {
	var b [8]byte
	rand.Read(b[:])
	return changeLog{epoch: hex.EncodeToString(b[:]), created: map[string]uint64{}, props: map[string]uint64{}, counts: map[string]uint64{}, last: map[string]uint64{}}
}

// touch notes that the change under the current counter was about these folders ("" is skipped).
func (c *changeLog) touch(folders ...string) {
	for _, f := range folders {
		if f != "" {
			c.last[f] = c.seq
		}
	}
}

// View is the folders an account may see of a mailbox that is not its own (M8.2c, JMAP shared accounts): it
// reports whether a folder id is one of them. The view's states and changes leave out every change of the other
// folders, so neither tells when something happened there.
type View func(folder string) bool

// viewState is the state of a view: the counter of the last change about one of its folders, listed or removed,
// and at least the oldest state the logs can still bring forward. It never goes beyond c.state().
func (c *changeLog) viewState(view View) string {
	n := max(c.floor, c.emails.floor, c.threads.floor)
	for f, at := range c.last {
		if at > n && view(f) {
			n = at
		}
	}
	return c.epoch + "-" + strconv.FormatUint(n, 10)
}

// ViewState returns the state of the mailbox as an account that sees only the folders of view sees it: it changes
// only when one of those folders, or a message or thread in one, does.
func (h *Handle) ViewState(view View) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changes.viewState(view)
}

func (c *changeLog) state() string { return c.epoch + "-" + strconv.FormatUint(c.seq, 10) }

// parse returns the counter of one of this epoch's states.
func (c *changeLog) parse(state string) (uint64, bool) {
	epoch, n, ok := strings.Cut(state, "-")
	if !ok || epoch != c.epoch || n == "" || len(n) > 20 || n[0] == '+' {
		return 0, false
	}
	v, err := strconv.ParseUint(n, 10, 64)
	if err != nil || v > c.seq || v < c.floor || strconv.FormatUint(v, 10) != n {
		return 0, false
	}
	return v, true
}

// records notes a change of a folder's records.
func (c *changeLog) records(id string) {
	c.bump()
	c.counts[id] = c.seq
	c.touch(id)
}

// list notes a new folder list against the one before.
func (c *changeLog) list(before, after []FolderInfo) {
	old := make(map[string]FolderInfo, len(before))
	for _, f := range before {
		old[f.ID] = f
	}
	c.bump()
	for _, f := range after {
		was, ok := old[f.ID]
		switch {
		case !ok:
			c.created[f.ID], c.props[f.ID] = c.seq, c.seq
			c.touch(f.ID)
		case was != f:
			c.props[f.ID] = c.seq
			c.touch(f.ID)
		}
		delete(old, f.ID)
	}
	for id := range old {
		c.destroyed = append(c.destroyed, tombstone{id: id, at: c.seq, created: c.created[id]})
		delete(c.created, id)
		delete(c.props, id)
		delete(c.counts, id)
		c.touch(id)
	}
	if over := len(c.destroyed) - maxTombstones; over > 0 {
		c.floor = c.destroyed[over-1].at
		for _, t := range c.destroyed[:over] {
			if !slices.ContainsFunc(after, func(f FolderInfo) bool { return f.ID == t.id }) {
				delete(c.last, t.id)
			}
		}
		c.destroyed = slices.Delete(c.destroyed, 0, over)
	}
}

// FolderChanges are the folders changed since a state (RFC 8620, 5.2; RFC 8621, 2.2).
type FolderChanges struct {
	Created, Updated, Destroyed []string
	// CountsOnly: of the updated folders only the messages changed, not their names, roles or subscriptions.
	CountsOnly bool
	// NewState is the state these changes lead to; HasMore says there are more after it.
	NewState string
	HasMore  bool
}

type change struct {
	id   string
	at   uint64
	kind int // 0 created, 1 updated, 2 destroyed
}

// FolderChanges returns at most limit changes since a state, oldest first.
func (h *Handle) FolderChanges(since string, limit int) (FolderChanges, error) {
	return h.FolderChangesIn(since, limit, nil)
}

// FolderChangesIn is FolderChanges for an account that sees only the folders of view (M8.2c); nil is every
// folder. Its states are the view's (ViewState).
func (h *Handle) FolderChangesIn(since string, limit int, view View) (FolderChanges, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := &h.changes
	from, ok := c.parse(since)
	if !ok || limit < 1 {
		return FolderChanges{}, ErrStateUnknown
	}
	var all []change
	for _, f := range h.list.Folders {
		at := max(c.created[f.ID], c.props[f.ID], c.counts[f.ID])
		switch {
		case view != nil && !view(f.ID):
		case at <= from:
		case c.created[f.ID] > from:
			all = append(all, change{f.ID, at, 0})
		default:
			all = append(all, change{f.ID, at, 1})
		}
	}
	for _, t := range c.destroyed {
		if t.at > from && t.created <= from && (view == nil || view(t.id)) {
			all = append(all, change{t.id, t.at, 2})
		}
	}
	slices.SortFunc(all, func(a, b change) int {
		if a.at != b.at {
			if a.at < b.at {
				return -1
			}
			return 1
		}
		return strings.Compare(a.id, b.id)
	})
	out := FolderChanges{NewState: c.state(), CountsOnly: true}
	if view != nil {
		out.NewState = c.viewState(view)
	}
	if len(all) > limit {
		// Cut between two counters, so the new state covers exactly the changes given; a single change of
		// more folders than limit (a rename of a folder with many below it) cannot be cut.
		cut := limit
		for cut > 0 && all[cut-1].at == all[cut].at {
			cut--
		}
		if cut == 0 {
			return FolderChanges{}, ErrStateUnknown
		}
		out.NewState, out.HasMore = c.epoch+"-"+strconv.FormatUint(all[cut-1].at, 10), true
		all = all[:cut]
	}
	for _, ch := range all {
		switch ch.kind {
		case 0:
			out.Created = append(out.Created, ch.id)
		case 1:
			out.Updated = append(out.Updated, ch.id)
			if c.props[ch.id] > from {
				out.CountsOnly = false
			}
		default:
			out.Destroyed = append(out.Destroyed, ch.id)
		}
	}
	if len(out.Updated) == 0 {
		out.CountsOnly = false
	}
	return out, nil
}

// State returns the mailbox's current state.
func (h *Handle) State() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.changes.state()
}

// FolderSummary is a folder with its message counts.
type FolderSummary struct {
	FolderInfo
	Messages, Unseen int
	// Threads counts the threads with a message in the folder, UnreadThreads those with an unseen one there.
	Threads, UnreadThreads int
	// UIDNext is the folder's next UID, and NewestUnseen the highest UID of an unseen message there (0 for none), so
	// a reader that kept UIDNext can tell whether unseen mail has come since.
	UIDNext, NewestUnseen uint32
}

// Summaries returns every folder with its counts, and the state they are of, in one look. A folder whose index is
// damaged (logged and stopped by the store) counts no messages.
func (h *Handle) Summaries() ([]FolderSummary, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]FolderSummary, 0, len(h.list.Folders))
	for _, fi := range h.list.Folders {
		s := FolderSummary{FolderInfo: fi}
		if f, err := h.folder(fi.ID); err == nil {
			s.Messages, s.UIDNext = len(f.msgs), f.uidNext
			threads := map[string]bool{} // a thread: whether it has an unseen message here
			for _, m := range f.msgs {
				unseen := m.Flags&FlagSeen == 0
				if unseen {
					s.Unseen++
					s.NewestUnseen = max(s.NewestUnseen, m.UID)
				}
				threads[m.Thread] = threads[m.Thread] || unseen
			}
			s.Threads = len(threads)
			for _, u := range threads {
				if u {
					s.UnreadThreads++
				}
			}
		}
		out = append(out, s)
	}
	return out, h.changes.state()
}
