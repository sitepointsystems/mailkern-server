// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pim

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The calls of the todos (docs/TODOS.md, slice T1, work item #1080), for the control plane's /v1 API and MCP tools:
//
//	/internal/v1/todos/list             a page of todos: view, tag, parent, done, query
//	/internal/v1/todos/get              one todo
//	/internal/v1/todos/create           make one
//	/internal/v1/todos/update           change the fields given
//	/internal/v1/todos/complete         mark it done; subtasks says what becomes of open ones
//	/internal/v1/todos/reopen           mark it not done
//	/internal/v1/todos/delete           remove it and its comments; subtasks says what becomes of its subtasks
//	/internal/v1/todos/tags             the counts of the views, over all and for each tag
//	/internal/v1/todo-comments/list     the comments of one todo or all, since a moment
//	/internal/v1/todo-comments/create   add one, by author
//	/internal/v1/todo-comments/update   change the text of one; by its author only
//	/internal/v1/todo-comments/delete   remove one; by its author only
//
// The fields have the names of the API. The control plane decides who may ask (todos:read, todos:write) and says who
// the author is, from the login; mk-mail trusts both. No title, description, tag or comment is ever logged.

// MaxTodoBody is the most a todo request may send: a description and the tags at their limits with every byte
// written as a JSON escape.
const MaxTodoBody = 512 << 10

// Todos is what the todo calls read and change: caldav.Server.
type Todos interface {
	Todos(acc caldav.Account, loc *time.Location, f caldav.TodoFilter, offset, limit int) (caldav.TodoList, error)
	Todo(acc caldav.Account, id string) (caldav.Todo, error)
	TodoTags(acc caldav.Account, loc *time.Location) (caldav.TodoTags, error)
	CreateTodo(acc caldav.Account, uid string, p caldav.TodoPatch) (caldav.Todo, error)
	UpdateTodo(acc caldav.Account, id string, p caldav.TodoPatch, version string) (caldav.Todo, error)
	CompleteTodo(acc caldav.Account, id string, subtasks caldav.SubtaskMode) (caldav.Todo, error)
	ReopenTodo(acc caldav.Account, id string) (caldav.Todo, error)
	DeleteTodo(acc caldav.Account, id string, subtasks caldav.SubtaskMode) error
	Comments(acc caldav.Account, todo string, since time.Time, offset, limit int) (caldav.CommentList, error)
	AddComment(acc caldav.Account, todo string, author caldav.CommentAuthor, text string) (caldav.TodoComment, error)
	EditComment(acc caldav.Account, id string, author caldav.CommentAuthor, text string) (caldav.TodoComment, error)
	DeleteComment(acc caldav.Account, id string, author caldav.CommentAuthor) (caldav.TodoComment, error)
}

// nullable is a string field that may be null, which is not the same as leaving it out.
type nullable struct {
	Set   bool
	Value string // "" for null
}

// UnmarshalJSON reads null or a string that is not empty.
func (n *nullable) UnmarshalJSON(b []byte) error {
	n.Set, n.Value = true, ""
	if string(b) == "null" {
		return nil
	}
	if err := json.Unmarshal(b, &n.Value); err != nil {
		return err
	}
	if n.Value == "" {
		return errors.New("pim: an empty string where null is meant")
	}
	return nil
}

func (n nullable) pointer() *string {
	if !n.Set {
		return nil
	}
	return &n.Value
}

// TodoRequest is one todo call. Tenant and Mailbox are the store ids; the rest is what the call needs.
type TodoRequest struct {
	Tenant  string `json:"tenant"`
	Mailbox string `json:"mailbox"`
	// Address is the mailbox's address; a change of a todo needs it.
	Address string `json:"address"`

	Todo    string `json:"todo"`
	Comment string `json:"comment"`

	TimeZone string  `json:"time_zone"`
	View     string  `json:"view"`
	Tag      *string `json:"tag"`
	Done     *bool   `json:"done"`
	Query    string  `json:"q"`
	Offset   int     `json:"offset"`
	Limit    int     `json:"limit"`

	Title       *string   `json:"title"`
	Description *string   `json:"description"`
	Priority    *string   `json:"priority"`
	Due         nullable  `json:"due"`
	Tags        *[]string `json:"tags"`
	// Parent is a field of a todo, and in a list the todo whose subtasks are listed (null: todos that are none).
	Parent   nullable `json:"parent"`
	Version  string   `json:"version"`
	Subtasks string   `json:"subtasks"`

	// Author is who writes or changes a comment, and in a list the caller, for "mine".
	Author *caldav.CommentAuthor `json:"author"`
	Text   string                `json:"text"`
	Since  *time.Time            `json:"since"`
}

func (r TodoRequest) account() caldav.Account {
	return caldav.Account{Address: r.Address, Mailbox: store.Mailbox{Tenant: r.Tenant, ID: r.Mailbox}}
}

func (r TodoRequest) patch() caldav.TodoPatch {
	return caldav.TodoPatch{Title: r.Title, Description: r.Description, Priority: r.Priority, Due: r.Due.pointer(), Tags: r.Tags, Parent: r.Parent.pointer()}
}

// DecodeTodo reads one todo request strictly, as Decode does, with its own size limit.
func DecodeTodo(r io.Reader) (TodoRequest, error) {
	body, err := io.ReadAll(io.LimitReader(r, MaxTodoBody+1))
	if err != nil {
		return TodoRequest{}, err
	}
	if len(body) > MaxTodoBody {
		return TodoRequest{}, errors.New("pim: the request is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req TodoRequest
	if err := dec.Decode(&req); err != nil {
		return TodoRequest{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return TodoRequest{}, errors.New("pim: more than one value")
	}
	switch {
	case !req.account().Mailbox.Valid():
		return TodoRequest{}, errors.New("pim: not valid store ids")
	case req.Address != "" && !validAddress(req.Address):
		return TodoRequest{}, errors.New("pim: not an address")
	case len(req.Todo) > 64 || len(req.Comment) > 64 || len(req.Parent.Value) > 64 || len(req.Version) > 64:
		return TodoRequest{}, errors.New("pim: not an id or a version")
	case req.Author != nil && !req.Author.Valid():
		return TodoRequest{}, errors.New("pim: not an author")
	case req.Offset < 0 || req.Limit < 0 || req.Limit > caldav.MaxTodosPage:
		return TodoRequest{}, errors.New("pim: not a page")
	case req.Since != nil && (req.Since.Year() < 1970 || req.Since.Year() > 9999):
		return TodoRequest{}, errors.New("pim: not a time of a comment")
	}
	return req, nil
}

// mountTodos adds the calls to the internal API. They are served when the calendars are (cal is caldav.Server);
// without them they answer 503 todos_unavailable.
func (h *handler) mountTodos(mux *http.ServeMux) {
	h.todos, _ = h.cal.(Todos)
	for path, f := range map[string]func(http.ResponseWriter, TodoRequest){
		"/internal/v1/todos/list":           h.todoList,
		"/internal/v1/todos/get":            h.todo,
		"/internal/v1/todos/create":         h.createTodo,
		"/internal/v1/todos/update":         h.updateTodo,
		"/internal/v1/todos/complete":       h.completeTodo,
		"/internal/v1/todos/reopen":         h.reopenTodo,
		"/internal/v1/todos/delete":         h.deleteTodo,
		"/internal/v1/todos/tags":           h.todoTags,
		"/internal/v1/todo-comments/list":   h.comments,
		"/internal/v1/todo-comments/create": h.createComment,
		"/internal/v1/todo-comments/update": h.updateComment,
		"/internal/v1/todo-comments/delete": h.deleteComment,
	} {
		mux.HandleFunc(path, h.todoGuard(f))
	}
}

func (h *handler) todoGuard(next func(http.ResponseWriter, TodoRequest)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(h.token) == 0 || subtle.ConstantTimeCompare([]byte(given), h.token) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			answer(w, http.StatusUnauthorized, problem{"unauthenticated"})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			answer(w, http.StatusMethodNotAllowed, problem{"method_not_allowed"})
			return
		}
		req, err := DecodeTodo(http.MaxBytesReader(w, r.Body, MaxTodoBody+1))
		if err != nil {
			answer(w, http.StatusBadRequest, problem{"invalid_request"})
			return
		}
		if h.todos == nil {
			answer(w, http.StatusServiceUnavailable, problem{"todos_unavailable"})
			return
		}
		next(w, req)
	}
}

// todoAnswer is a todo as the API has it, without the mailbox's id. In a list the description is left out and
// has_description and overdue are there.
type todoAnswer struct {
	ID             string   `json:"id"`
	UID            string   `json:"uid"`
	Title          string   `json:"title"`
	Description    *string  `json:"description,omitempty"`
	HasDescription *bool    `json:"has_description,omitempty"`
	Priority       string   `json:"priority"`
	Due            *string  `json:"due"`
	Overdue        *bool    `json:"overdue,omitempty"`
	Tags           []string `json:"tags"`
	Parent         *string  `json:"parent"`
	Done           bool     `json:"done"`
	CompletedAt    *string  `json:"completed_at"`
	CreatedAt      *string  `json:"created_at"`
	UpdatedAt      *string  `json:"updated_at"`
	Recurring      bool     `json:"recurring"`
	Subtasks       int      `json:"subtask_count"`
	OpenSubtasks   int      `json:"open_subtask_count"`
	Comments       int      `json:"comment_count"`
	LastCommentAt  *string  `json:"last_comment_at"`
	Version        string   `json:"version"`
}

// orNull is nil for an empty string.
func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// timeOrNull writes a time in UTC, nil for zero; a comment's time has milliseconds.
func timeOrNull(t time.Time, layout string) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(layout)
	return &s
}

const (
	inSeconds = "2006-01-02T15:04:05Z"
	inMillis  = "2006-01-02T15:04:05.000Z"
)

func summaryOf(t caldav.Todo) todoAnswer {
	return todoAnswer{
		ID: t.ID, UID: t.UID, Title: t.Title, Priority: t.Priority, Due: orNull(t.Due), Tags: t.Tags, Parent: orNull(t.Parent),
		Done: t.Done, CompletedAt: timeOrNull(t.Completed, inSeconds), CreatedAt: timeOrNull(t.Created, inSeconds),
		UpdatedAt: timeOrNull(t.Updated, inSeconds), Recurring: t.Recurring, Subtasks: t.Subtasks, OpenSubtasks: t.OpenSubtasks,
		Comments: t.Comments, LastCommentAt: timeOrNull(t.LastComment, inMillis), Version: t.Version,
	}
}

func fullTodo(t caldav.Todo) todoAnswer {
	a := summaryOf(t)
	a.Description = &t.Description
	return a
}

// commentAnswer is a comment as the API has it.
type commentAnswer struct {
	ID        string               `json:"id"`
	Todo      string               `json:"todo"`
	Author    caldav.CommentAuthor `json:"author"`
	Mine      bool                 `json:"mine"`
	CreatedAt *string              `json:"created_at"`
	EditedAt  *string              `json:"edited_at"`
	Text      string               `json:"text"`
}

func commentOf(c caldav.TodoComment, caller *caldav.CommentAuthor) commentAnswer {
	return commentAnswer{ID: c.ID, Todo: c.Todo, Author: c.Author, Mine: caller != nil && c.Author.Is(*caller),
		CreatedAt: timeOrNull(c.Created, inMillis), EditedAt: timeOrNull(c.Edited, inMillis), Text: c.Text}
}

func pageSize(limit int) int {
	if limit == 0 {
		return 50
	}
	return limit
}

// badTodo answers a request that lacks what its call needs, or has it in no form the control plane sends.
func badTodo(w http.ResponseWriter) { answer(w, http.StatusBadRequest, problem{"invalid_request"}) }

func (h *handler) todoList(w http.ResponseWriter, req TodoRequest) {
	loc, err := caldav.TodoZone(req.TimeZone)
	if err != nil {
		h.todoFailed(w, req, "listing the todos", err)
		return
	}
	f := caldav.TodoFilter{View: caldav.TodoView(req.View), Tag: req.Tag, Parent: req.Parent.pointer(), Done: req.Done, Text: req.Query}
	if f.View == "" && f.Parent == nil && f.Done == nil {
		f.View = caldav.ViewOpen
	}
	if !f.Valid() {
		badTodo(w)
		return
	}
	list, err := h.todos.Todos(req.account(), loc, f, req.Offset, pageSize(req.Limit))
	if err != nil {
		h.todoFailed(w, req, "listing the todos", err)
		return
	}
	out := make([]todoAnswer, 0, len(list.Todos))
	for _, t := range list.Todos {
		a := summaryOf(t.Todo)
		has := t.Description != ""
		a.HasDescription, a.Overdue = &has, &t.Overdue
		out = append(out, a)
	}
	answer(w, http.StatusOK, map[string]any{"todos": out, "total": list.Total, "next": list.Next})
}

func (h *handler) todo(w http.ResponseWriter, req TodoRequest) {
	if req.Todo == "" {
		badTodo(w)
		return
	}
	t, err := h.todos.Todo(req.account(), req.Todo)
	h.todoAnswered(w, req, "reading a todo", t, err)
}

func (h *handler) todoTags(w http.ResponseWriter, req TodoRequest) {
	loc, err := caldav.TodoZone(req.TimeZone)
	if err != nil {
		h.todoFailed(w, req, "counting the todos", err)
		return
	}
	tags, err := h.todos.TodoTags(req.account(), loc)
	if err != nil {
		h.todoFailed(w, req, "counting the todos", err)
		return
	}
	answer(w, http.StatusOK, tags)
}

func (h *handler) createTodo(w http.ResponseWriter, req TodoRequest) {
	if req.Address == "" {
		badTodo(w)
		return
	}
	t, err := h.todos.CreateTodo(req.account(), "", req.patch())
	h.todoAnswered(w, req, "creating a todo", t, err)
}

func (h *handler) updateTodo(w http.ResponseWriter, req TodoRequest) {
	if req.Address == "" || req.Todo == "" {
		badTodo(w)
		return
	}
	t, err := h.todos.UpdateTodo(req.account(), req.Todo, req.patch(), req.Version)
	h.todoAnswered(w, req, "changing a todo", t, err)
}

func (h *handler) completeTodo(w http.ResponseWriter, req TodoRequest) {
	mode := caldav.SubtaskMode(req.Subtasks)
	if req.Address == "" || req.Todo == "" || !slices.Contains([]caldav.SubtaskMode{"", caldav.SubtasksComplete, caldav.SubtasksLeave}, mode) {
		badTodo(w)
		return
	}
	t, err := h.todos.CompleteTodo(req.account(), req.Todo, mode)
	h.todoAnswered(w, req, "completing a todo", t, err)
}

func (h *handler) reopenTodo(w http.ResponseWriter, req TodoRequest) {
	if req.Address == "" || req.Todo == "" {
		badTodo(w)
		return
	}
	t, err := h.todos.ReopenTodo(req.account(), req.Todo)
	h.todoAnswered(w, req, "reopening a todo", t, err)
}

func (h *handler) deleteTodo(w http.ResponseWriter, req TodoRequest) {
	mode := caldav.SubtaskMode(req.Subtasks)
	if req.Address == "" || req.Todo == "" || !slices.Contains([]caldav.SubtaskMode{"", caldav.SubtasksDestroy, caldav.SubtasksLeave}, mode) {
		badTodo(w)
		return
	}
	if err := h.todos.DeleteTodo(req.account(), req.Todo, mode); err != nil {
		h.todoFailed(w, req, "deleting a todo", err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"deleted": req.Todo})
}

func (h *handler) comments(w http.ResponseWriter, req TodoRequest) {
	var since time.Time
	if req.Since != nil {
		since = *req.Since
	}
	list, err := h.todos.Comments(req.account(), req.Todo, since, req.Offset, pageSize(req.Limit))
	if err != nil {
		h.todoFailed(w, req, "listing the comments", err)
		return
	}
	out := make([]commentAnswer, 0, len(list.Comments))
	for _, c := range list.Comments {
		out = append(out, commentOf(c, req.Author))
	}
	answer(w, http.StatusOK, map[string]any{"comments": out, "total": list.Total, "next": list.Next})
}

func (h *handler) createComment(w http.ResponseWriter, req TodoRequest) {
	if req.Todo == "" || req.Author == nil {
		badTodo(w)
		return
	}
	c, err := h.todos.AddComment(req.account(), req.Todo, *req.Author, req.Text)
	h.commentAnswered(w, req, "adding a comment", c, err)
}

func (h *handler) updateComment(w http.ResponseWriter, req TodoRequest) {
	if req.Comment == "" || req.Author == nil {
		badTodo(w)
		return
	}
	c, err := h.todos.EditComment(req.account(), req.Comment, *req.Author, req.Text)
	h.commentAnswered(w, req, "changing a comment", c, err)
}

// deleteComment answers the comment as it was: the audit needs the id of its todo.
func (h *handler) deleteComment(w http.ResponseWriter, req TodoRequest) {
	if req.Comment == "" || req.Author == nil {
		badTodo(w)
		return
	}
	c, err := h.todos.DeleteComment(req.account(), req.Comment, *req.Author)
	h.commentAnswered(w, req, "deleting a comment", c, err)
}

func (h *handler) todoAnswered(w http.ResponseWriter, req TodoRequest, what string, t caldav.Todo, err error) {
	if err != nil {
		h.todoFailed(w, req, what, err)
		return
	}
	answer(w, http.StatusOK, fullTodo(t))
}

func (h *handler) commentAnswered(w http.ResponseWriter, req TodoRequest, what string, c caldav.TodoComment, err error) {
	if err != nil {
		h.todoFailed(w, req, what, err)
		return
	}
	answer(w, http.StatusOK, commentOf(c, req.Author))
}

// invalidField answers 422 and names the field as the API does.
func invalidField(w http.ResponseWriter, field string, tooLong bool) {
	answer(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid_field", "field": field, "too_long": tooLong})
}

// todoFailed answers an error of the todos by its code; what only the store can have done is logged by failed.
func (h *handler) todoFailed(w http.ResponseWriter, req TodoRequest, what string, err error) {
	var invalid *caldav.InvalidTodo
	var taken *caldav.UIDConflict
	code := func(status int, code string) { answer(w, status, problem{code}) }
	switch {
	case errors.As(err, &invalid):
		invalidField(w, invalid.Property, invalid.TooLong)
	case errors.Is(err, caldav.ErrBadTimeZone):
		invalidField(w, "time_zone", false)
	case errors.Is(err, caldav.ErrTodoRecurring):
		code(http.StatusConflict, "recurring")
	case errors.Is(err, caldav.ErrOpenSubtasks):
		code(http.StatusConflict, "open_subtasks")
	case errors.Is(err, caldav.ErrHasSubtasks):
		code(http.StatusConflict, "has_subtasks")
	case errors.Is(err, caldav.ErrNotAuthor):
		code(http.StatusForbidden, "not_the_author")
	case errors.Is(err, caldav.ErrTooManySubtasks), errors.Is(err, caldav.ErrTooManyComments), errors.Is(err, caldav.ErrOverQuota),
		errors.Is(err, caldav.ErrTooManyCalendars), errors.Is(err, caldav.ErrTooLarge):
		code(http.StatusConflict, "limit_reached")
	case errors.Is(err, caldav.ErrInvalid), errors.Is(err, caldav.ErrTooManyAttendees), errors.Is(err, caldav.ErrNoTasks), errors.As(err, &taken):
		code(http.StatusConflict, "refused") // the calendar does not take the to-do as another program left it
	default:
		h.failed(w, Request{Tenant: req.Tenant, Mailbox: req.Mailbox}, what, err)
	}
}
