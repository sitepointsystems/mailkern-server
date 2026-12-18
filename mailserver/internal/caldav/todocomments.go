// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The comments on todos (docs/TODOS.md, "Comments"). They are kept beside the calendars, not in the VTODO, because
// calendar programs rewrite a VTODO and may drop what they do not know:
//
//	<root>/accounts/<tenant>/<mailbox>/comments/index.json   each todo with comments: its file, the ids and the times
//	<root>/accounts/<tenant>/<mailbox>/comments/<blob>.json  the comments of one todo, the oldest first
//
// They follow the calendars' pattern: a todo's comments are written to a new file, then the index names it, then the
// old file goes, so a crash leaves the old comments or the new ones. They go when their to-do goes, whichever
// protocol removes it (dropComments, called wherever an object leaves an index); a crash between the two is made
// good by the next read of the todos (taskSnapshot). Their bytes count in the account's storage.

const (
	// MaxCommentBytes is the longest comment.
	MaxCommentBytes = 16 << 10
	// MaxCommentsPerTodo is the most comments of one todo.
	MaxCommentsPerTodo = 1000

	commentsDir     = "comments"
	commentsVersion = 1
	// The largest files read. JSON escapes of a comment's text at most the quotes, backslashes, line breaks and
	// tabs, each to two bytes, and U+2028 and U+2029 to six for three.
	maxCommentIndex = 256 << 20
	maxThreadFile   = MaxCommentsPerTodo * (2*MaxCommentBytes + 4096)
	// commentClockSlack is how far (in ms) the clock may be behind the newest change and the next change still be
	// put after it, so a small step back of the clock hides nothing from who follows the comments by their times.
	commentClockSlack = 60_000
)

// The kinds of author.
const (
	AuthorPerson = "person"
	AuthorKey    = "key"
)

// The longest id and name of an author, in bytes.
const (
	maxAuthorID   = 255
	maxAuthorName = 320
)

var (
	// ErrNotAuthor is a change of a comment by someone who did not write it.
	ErrNotAuthor = errors.New("caldav: only its author may change a comment")
	// ErrTooManyComments is a todo with as many comments as it may have.
	ErrTooManyComments = errors.New("caldav: the todo has as many comments as it may")

	errBadAuthor = errors.New("caldav: not a comment's author")
)

// CommentAuthor is who wrote a comment, as the login said.
type CommentAuthor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Valid: a known kind, and an id and a name within their limits (the name may be empty).
func (a CommentAuthor) Valid() bool {
	return (a.Kind == AuthorPerson || a.Kind == AuthorKey) && a.ID != "" && len(a.ID) <= maxAuthorID && len(a.Name) <= maxAuthorName &&
		utf8.ValidString(a.ID) && utf8.ValidString(a.Name) && !hasControl(a.ID) && !hasControl(a.Name)
}

// Is tells whether two authors are the same one: by kind and id, as a name may change.
func (a CommentAuthor) Is(b CommentAuthor) bool { return a.Kind == b.Kind && a.ID == b.ID }

// TodoComment is one comment.
type TodoComment struct {
	ID      string
	Todo    string // the todo's id
	Author  CommentAuthor
	Created time.Time // with milliseconds
	Edited  time.Time // zero when never edited
	Text    string
}

// Changed is the last change of a comment: its edit, or else its creation.
func (c TodoComment) Changed() time.Time {
	if c.Edited.IsZero() {
		return c.Created
	}
	return c.Edited
}

// storedComment is a comment in its file; the times are Unix milliseconds.
type storedComment struct {
	ID      string        `json:"id"`
	Author  CommentAuthor `json:"author"`
	Created int64         `json:"created"`
	Edited  int64         `json:"edited,omitempty"`
	Text    string        `json:"text"`
}

func (c storedComment) changed() int64 { return max(c.Created, c.Edited) }

func (c storedComment) shown(todo string) TodoComment {
	return TodoComment{ID: c.ID, Todo: todo, Author: c.Author, Created: msTime(c.Created), Edited: msTime(c.Edited), Text: c.Text}
}

type threadFile struct {
	Version  int             `json:"version"`
	Comments []storedComment `json:"comments"`
}

// commentThread is one todo's entry in the index.
type commentThread struct {
	Blob string `json:"blob"`
	Size int64  `json:"size"`
	// IDs are the comments' ids, in the order of the file.
	IDs         []string `json:"ids"`
	LastCreated int64    `json:"lastCreated"`
	LastChanged int64    `json:"lastChanged"`
}

type commentIndexFile struct {
	Version int                       `json:"version"`
	Todos   map[string]*commentThread `json:"todos"`
}

func msTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func (s *Storage) commentPath(mb store.Mailbox, name string) (string, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return "", err
	}
	return filepath.Join(acc, commentsDir, name+".json"), nil
}

// commentIndex reads the index of the account's comments; without one there are none. The caller holds the
// account's lock, as for every function of Storage here.
func (s *Storage) commentIndex(mb store.Mailbox) (*commentIndexFile, error) {
	p, err := s.commentPath(mb, "index")
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(p, maxCommentIndex)
	if errors.Is(err, fs.ErrNotExist) {
		return &commentIndexFile{Version: commentsVersion, Todos: map[string]*commentThread{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var idx commentIndexFile
	if err := json.Unmarshal(data, &idx); err != nil || idx.Version != commentsVersion {
		return nil, errBadStorage
	}
	if idx.Todos == nil {
		idx.Todos = map[string]*commentThread{}
	}
	for id, t := range idx.Todos {
		if t == nil || !validEventID(id) || !store.ValidBlobID(t.Blob) || t.Size < 0 {
			return nil, errBadStorage
		}
	}
	return &idx, nil
}

func (s *Storage) writeCommentIndex(mb store.Mailbox, idx *commentIndexFile) error {
	p, err := s.commentPath(mb, "index")
	if err != nil {
		return err
	}
	return s.writeJSON(p, idx)
}

// readThread reads one todo's comments.
func (s *Storage) readThread(mb store.Mailbox, t *commentThread) ([]storedComment, error) {
	p, err := s.commentPath(mb, t.Blob)
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(p, maxThreadFile)
	if err != nil {
		return nil, fmt.Errorf("caldav: reading comments: %w", err)
	}
	var f threadFile
	if err := json.Unmarshal(data, &f); err != nil || f.Version != commentsVersion {
		return nil, errBadStorage
	}
	return f.Comments, nil
}

// encodeThread is the file of a todo's comments, without the escapes that only HTML needs.
func encodeThread(list []storedComment) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(threadFile{Version: commentsVersion, Comments: list}); err != nil {
		return nil, fmt.Errorf("caldav: %w", err)
	}
	return b.Bytes(), nil
}

// writeThread replaces a todo's comments with list, encoded as data. An empty list removes the todo from the index.
func (s *Storage) writeThread(mb store.Mailbox, idx *commentIndexFile, todo string, list []storedComment, data []byte) error {
	old := idx.Todos[todo]
	var t *commentThread
	if len(list) > 0 {
		t = &commentThread{Blob: newBlobID(), Size: int64(len(data))}
		for _, c := range list {
			t.IDs = append(t.IDs, c.ID)
			t.LastCreated, t.LastChanged = max(t.LastCreated, c.Created), max(t.LastChanged, c.changed())
		}
		p, err := s.commentPath(mb, t.Blob)
		if err != nil {
			return err
		}
		if err := s.writeAtomic(p, data); err != nil {
			return err
		}
		idx.Todos[todo] = t
	} else {
		delete(idx.Todos, todo)
	}
	if err := s.writeCommentIndex(mb, idx); err != nil {
		s.removeThreadFile(mb, t)
		return err
	}
	s.removeThreadFile(mb, old)
	return nil
}

func (s *Storage) removeThreadFile(mb store.Mailbox, t *commentThread) {
	if t == nil {
		return
	}
	if p, err := s.commentPath(mb, t.Blob); err == nil {
		_ = os.Remove(p)
	}
}

// dropComments removes the comments of to-dos that are gone. The to-dos are removed already, so a failure is logged
// and not told: the next read of the todos tries again.
func (s *Storage) dropComments(mb store.Mailbox, todos []string) {
	if len(todos) == 0 {
		return
	}
	idx, err := s.commentIndex(mb)
	if err == nil {
		var gone []*commentThread
		for _, id := range todos {
			if t := idx.Todos[id]; t != nil {
				gone = append(gone, t)
				delete(idx.Todos, id)
			}
		}
		if len(gone) == 0 {
			return
		}
		if err = s.writeCommentIndex(mb, idx); err == nil {
			var ids []string
			for _, t := range gone {
				s.removeThreadFile(mb, t)
				ids = append(ids, t.IDs...)
			}
			s.changed(mb, change{commentsDestroyed: ids})
			return
		}
	}
	s.log.Warn("caldav: the comments of a removed to-do are left", "tenant", mb.Tenant, "mailbox", mb.ID, "err", err)
}

// dropTaskComments removes the comments of the object name of a calendar when it was a to-do and what is there now
// (nil: nothing) is not one.
func (s *Storage) dropTaskComments(mb store.Mailbox, calID, name string, old, now *Object) {
	if isTask(calID, old) && !isTask(calID, now) {
		s.dropComments(mb, []string{EventObjectID(calID, name, old)})
	}
}

// commentBytes is the size of the account's comments.
func (s *Storage) commentBytes(mb store.Mailbox) (int64, error) {
	idx, err := s.commentIndex(mb)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, t := range idx.Todos {
		n += t.Size
	}
	return n, nil
}

// checkComment checks a comment's text.
func checkComment(text string) error {
	switch {
	case len(text) > MaxCommentBytes:
		return &InvalidTodo{Property: "text", TooLong: true}
	case !plainText(text) || strings.TrimSpace(text) == "":
		return &InvalidTodo{Property: "text"}
	}
	return nil
}

// hasTask tells whether the account has the to-do id. The caller holds the account's lock.
func (s *Server) hasTask(mb store.Mailbox, cals *calendarList, id string) (bool, error) {
	for _, c := range cals.Calendars {
		idx, err := s.st.index(mb, c.ID, s.cfg.MaxObjects)
		if err != nil {
			return false, err
		}
		for name, o := range idx.Objects {
			if isTask(c.ID, o) && EventObjectID(c.ID, name, o) == id {
				return true, nil
			}
		}
	}
	return false, nil
}

// commentNow is the time of a new change in Unix milliseconds: the clock's, or just after the newest change when
// the clock is not past it.
func (s *Server) commentNow(idx *commentIndexFile) int64 {
	now, last := s.now().UnixMilli(), int64(0)
	for _, t := range idx.Todos {
		last = max(last, t.LastChanged)
	}
	if last >= now && last-now <= commentClockSlack {
		return last + 1
	}
	return now
}

// storeThread checks the account's room and writes a todo's comments. The caller holds the account's lock.
func (s *Server) storeThread(mb store.Mailbox, cals *calendarList, idx *commentIndexFile, todo string, list []storedComment) error {
	data, err := encodeThread(list)
	if err != nil {
		return err
	}
	grow := int64(len(data))
	if old := idx.Todos[todo]; old != nil {
		grow -= old.Size
	}
	if len(list) > 0 && grow > 0 {
		used, err := s.usage(mb, cals)
		if err != nil {
			return err
		}
		if used+grow > s.cfg.MaxAccountBytes {
			return ErrOverQuota
		}
	}
	return s.st.writeThread(mb, idx, todo, list, data)
}

// commentState is what a change of the comments reads first; the caller holds the account's lock.
func (s *Server) commentState(mb store.Mailbox) (*calendarList, *commentIndexFile, error) {
	cals, err := s.st.calendars(mb)
	if err != nil {
		return nil, nil, err
	}
	idx, err := s.st.commentIndex(mb)
	return cals, idx, err
}

// AddComment adds a comment by author to the todo.
func (s *Server) AddComment(acc Account, todo string, author CommentAuthor, text string) (TodoComment, error) {
	if !author.Valid() {
		return TodoComment{}, errBadAuthor
	}
	if err := checkComment(text); err != nil {
		return TodoComment{}, err
	}
	mb := acc.Mailbox
	if !s.take(mb) {
		return TodoComment{}, ErrBusy
	}
	defer s.release(mb)
	defer s.st.lock(mb)()
	cals, idx, err := s.commentState(mb)
	if err != nil {
		return TodoComment{}, err
	}
	if ok, err := s.hasTask(mb, cals, todo); err != nil {
		return TodoComment{}, err
	} else if !ok {
		return TodoComment{}, ErrNotFound
	}
	var list []storedComment
	if t := idx.Todos[todo]; t != nil {
		if len(t.IDs) >= MaxCommentsPerTodo {
			return TodoComment{}, ErrTooManyComments
		}
		if list, err = s.st.readThread(mb, t); err != nil {
			return TodoComment{}, err
		}
	}
	c := storedComment{ID: "tc" + newBlobID(), Author: author, Created: s.commentNow(idx), Text: text}
	if err := s.storeThread(mb, cals, idx, todo, append(list, c)); err != nil {
		return TodoComment{}, err
	}
	s.st.changed(mb, change{commentsCreated: []string{c.ID}})
	return c.shown(todo), nil
}

// changeComment finds a comment, checks that author wrote it and stores the list edit makes of its todo's
// comments; a nil list changes nothing. It returns the comment as it is after, or as it was when it is removed.
func (s *Server) changeComment(acc Account, id string, author CommentAuthor, edit func(list []storedComment, at int, now int64) []storedComment) (TodoComment, error) {
	mb := acc.Mailbox
	if !s.take(mb) {
		return TodoComment{}, ErrBusy
	}
	defer s.release(mb)
	defer s.st.lock(mb)()
	cals, idx, err := s.commentState(mb)
	if err != nil {
		return TodoComment{}, err
	}
	todo := ""
	for k, t := range idx.Todos {
		if slices.Contains(t.IDs, id) {
			todo = k
			break
		}
	}
	if todo == "" {
		return TodoComment{}, ErrNotFound
	}
	if ok, err := s.hasTask(mb, cals, todo); err != nil {
		return TodoComment{}, err
	} else if !ok {
		return TodoComment{}, ErrNotFound // gone with its to-do
	}
	list, err := s.st.readThread(mb, idx.Todos[todo])
	if err != nil {
		return TodoComment{}, err
	}
	is := func(c storedComment) bool { return c.ID == id }
	at := slices.IndexFunc(list, is)
	if at < 0 {
		return TodoComment{}, errBadStorage
	}
	out := list[at]
	if !out.Author.Is(author) {
		return TodoComment{}, ErrNotAuthor
	}
	next := edit(list, at, s.commentNow(idx))
	if next == nil {
		return out.shown(todo), nil
	}
	if err := s.storeThread(mb, cals, idx, todo, next); err != nil {
		return TodoComment{}, err
	}
	if i := slices.IndexFunc(next, is); i >= 0 {
		out = next[i]
		s.st.changed(mb, change{commentsUpdated: []string{id}})
	} else {
		s.st.changed(mb, change{commentsDestroyed: []string{id}})
	}
	return out.shown(todo), nil
}

// EditComment replaces the text of a comment; only its author may. The same text changes nothing.
func (s *Server) EditComment(acc Account, id string, author CommentAuthor, text string) (TodoComment, error) {
	if err := checkComment(text); err != nil {
		return TodoComment{}, err
	}
	return s.changeComment(acc, id, author, func(list []storedComment, at int, now int64) []storedComment {
		if list[at].Text == text {
			return nil
		}
		list[at].Text, list[at].Edited = text, max(now, list[at].Created)
		return list
	})
}

// DeleteComment removes a comment and returns it as it was; only its author may.
func (s *Server) DeleteComment(acc Account, id string, author CommentAuthor) (TodoComment, error) {
	return s.changeComment(acc, id, author, func(list []storedComment, at int, _ int64) []storedComment {
		return append(append([]storedComment{}, list[:at]...), list[at+1:]...)
	})
}

// CommentList is a page of comments.
type CommentList struct {
	Comments []TodoComment
	// Total is how many match; Next the offset of the next page, -1 when there is none.
	Total, Next int
}

// Comments lists the comments of one todo, or of all when todo is "": by creation, the oldest first. With since
// (not zero) only those made or edited at or after it, by their last change, the oldest first.
func (s *Server) Comments(acc Account, todo string, since time.Time, offset, limit int) (CommentList, error) {
	if offset < 0 || limit < 1 || limit > MaxTodosPage {
		return CommentList{}, errBadTodoQuery
	}
	all, err := s.AllComments(acc, todo, since)
	if err != nil {
		return CommentList{}, err
	}
	first, last, next := page(len(all), offset, limit)
	return CommentList{Comments: append([]TodoComment{}, all[first:last]...), Total: len(all), Next: next}, nil
}

// AllComments is every comment that Comments pages through, in its order.
func (s *Server) AllComments(acc Account, todo string, since time.Time) ([]TodoComment, error) {
	mb := acc.Mailbox
	if !mb.Valid() {
		return nil, errBadAccount
	}
	_, tasks, threads, err := s.taskSnapshot(mb)
	if err != nil {
		return nil, err
	}
	if todo != "" && tasks[todo] == nil {
		return nil, ErrNotFound
	}
	from := int64(0) // comments are never from before 1970
	if !since.IsZero() {
		from = since.UnixMilli()
	}
	var all []TodoComment
	for id, t := range threads {
		if todo != "" && id != todo || t.LastChanged < from {
			continue
		}
		list, err := s.lockedThread(mb, id, t)
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if c.changed() >= from {
				all = append(all, c.shown(id))
			}
		}
	}
	slices.SortFunc(all, func(a, b TodoComment) int {
		if !since.IsZero() {
			return cmp.Or(a.Changed().Compare(b.Changed()), strings.Compare(a.ID, b.ID))
		}
		return cmp.Or(a.Created.Compare(b.Created), strings.Compare(a.ID, b.ID))
	})
	return all, nil
}

// CommentsByID reads the comments of the ids, or every one when ids is nil; one that is not there is left out. More
// than max of them is ErrTooManyComments.
func (s *Server) CommentsByID(acc Account, ids []string, max int) (map[string]TodoComment, error) {
	mb := acc.Mailbox
	if !mb.Valid() {
		return nil, errBadAccount
	}
	_, _, threads, err := s.taskSnapshot(mb)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	asked := func(id string) bool { return ids == nil || want[id] }
	count := 0
	for todo, t := range threads {
		n := 0
		for _, id := range t.IDs {
			if asked(id) {
				n++
			}
		}
		if count += n; n == 0 {
			delete(threads, todo)
		}
	}
	if count > max {
		return nil, ErrTooManyComments
	}
	out := make(map[string]TodoComment, count)
	for todo, t := range threads {
		list, err := s.lockedThread(mb, todo, t)
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if asked(c.ID) {
				out[c.ID] = c.shown(todo)
			}
		}
	}
	return out, nil
}

// lockedThread reads a todo's comments under the lock, the ones of now when they changed since t was read.
func (s *Server) lockedThread(mb store.Mailbox, todo string, t *commentThread) ([]storedComment, error) {
	defer s.st.lock(mb)()
	list, err := s.st.readThread(mb, t)
	if !errors.Is(err, fs.ErrNotExist) {
		return list, err
	}
	idx, err := s.st.commentIndex(mb)
	if err != nil {
		return nil, err
	}
	if t = idx.Todos[todo]; t == nil {
		return nil, nil
	}
	return s.st.readThread(mb, t)
}
