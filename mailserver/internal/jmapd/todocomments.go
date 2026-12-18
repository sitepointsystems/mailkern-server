// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

// The comments on todos over JMAP (docs/TODOS.md, "Comments" and "TodoComment methods"; todos.go has the rest).
//
// Who writes here is the mailbox's own person: the author is the account id, with the name of the mailbox's own
// Identity, or its address, at the time of writing. Comments made over the API by a key or from the console have
// other authors, and only its author may change or delete a comment.

var todoCommentProperties = []string{"id", "todoId", "author", "isMine", "created", "edited", "text"}

// commentAuthor is the session's person as the author of a comment.
func (c *call) commentAuthor() caldav.CommentAuthor {
	a := caldav.CommentAuthor{Kind: caldav.AuthorPerson, ID: accountID(c.account.Mailbox)}
	set, _ := c.srv.loadIdentities(c.account.Mailbox)
	if a.Name = strings.TrimSpace(set[identityID].Name); a.Name == "" || !a.Valid() {
		a.Name = c.account.Address
	}
	return a
}

func commentObject(m caldav.TodoComment, me caldav.CommentAuthor) map[string]any {
	return map[string]any{
		"id": m.ID, "todoId": m.Todo, "author": m.Author, "isMine": m.Author.Is(me),
		"created": utcText(m.Created), "edited": utcText(m.Edited), "text": m.Text,
	}
}

func todoCommentGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, todoCommentProperties, "TodoComment")
	if e != nil {
		return nil, e
	}
	most := c.srv.cfg.MaxObjectsInGet
	tooMany := &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet comments."}
	var real []string // nil for every one
	if a.IDs != nil {
		if len(*a.IDs) > most {
			return nil, tooMany
		}
		real = []string{}
		for _, id := range *a.IDs {
			if r, ok := c.resolveID(id); ok {
				real = append(real, r)
			}
		}
	}
	// asked before the comments are read: a change in between is told again, never missed
	state := cal.Storage().CommentState(c.account.Mailbox)
	found, err := cal.CommentsByID(c.calAccount(), real, most)
	if errors.Is(err, caldav.ErrTooManyComments) {
		return nil, tooMany
	} else if err != nil {
		return nil, c.storeFailed(err)
	}
	ids := sortedKeys(found)
	if a.IDs != nil {
		ids = *a.IDs
	}
	me := c.commentAuthor()
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		r, _ := c.resolveID(id)
		m, ok := found[r]
		if !ok {
			notFound = append(notFound, id)
			continue
		}
		list = append(list, only(commentObject(m, me), props))
	}
	return map[string]any{"accountId": *a.AccountID, "state": state, "list": list, "notFound": notFound}, nil
}

func todoCommentChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return c.todoTypeChanges(args, func(cal *caldav.Server, since string, limit int) (caldav.Changes, error) {
		return cal.Storage().CommentChanges(c.account.Mailbox, since, limit)
	})
}

func todoCommentQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                     `json:"accountId"`
		Filter    map[string]*json.RawMessage `json:"filter"`
		Sort      []json.RawMessage           `json:"sort"`
		queryPage
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Sort) > 0 {
		return nil, &methodError{Type: "unsupportedSort", Description: "Comments have one order: the oldest first."}
	}
	todo, none := "", false
	var since time.Time
	for _, k := range sortedKeys(a.Filter) {
		var s string
		ok := a.Filter[k] != nil && json.Unmarshal(*a.Filter[k], &s) == nil
		switch k {
		case "todoId":
			if !ok {
				return nil, unsupportedFilter("todoId is an Id.")
			}
			todo, _ = c.resolveID(s)
			none = todo == ""
		case "since":
			if ok {
				since, ok = utcDate(s)
			}
			if !ok {
				return nil, unsupportedFilter("since is a UTCDate.")
			}
			if since.Unix() < 0 {
				since = time.Unix(0, 1).UTC() // no comment is older; not zero, which is no limit and another order
			}
		default:
			return nil, unsupportedFilter("TodoComment filters by todoId and since.")
		}
	}
	ids := []string{}
	if !none {
		list, err := cal.AllComments(c.calAccount(), todo, since)
		if err != nil && !errors.Is(err, caldav.ErrNotFound) { // no such todo: no comments
			return nil, c.storeFailed(err)
		}
		for _, m := range list {
			ids = append(ids, m.ID)
		}
	}
	return a.answer(c, *a.AccountID, ids)
}

// commentSetError is the SetError of a change of a comment the store refused.
func (c *call) commentSetError(err error) *setError {
	var invalid *caldav.InvalidTodo
	switch {
	case errors.As(err, &invalid) && invalid.TooLong:
		return &setError{Type: "tooLarge", Description: "text is at most " + strconv.Itoa(caldav.MaxCommentBytes) + " bytes.", Properties: []string{"text"}}
	case errors.As(err, &invalid):
		return badProps("text is plain text that is not blank.", "text")
	case errors.Is(err, caldav.ErrNotFound):
		return &setError{Type: "notFound"}
	case errors.Is(err, caldav.ErrNotAuthor):
		return forbidden("Only its author may change or delete a comment.")
	case errors.Is(err, caldav.ErrTooManyComments):
		return &setError{Type: "overQuota", Description: "The todo has as many comments as it may."}
	case errors.Is(err, caldav.ErrOverQuota):
		return &setError{Type: "overQuota", Description: "The mailbox's calendar storage is full."}
	case errors.Is(err, caldav.ErrBusy):
		return &setError{Type: "serverFail", Description: "The calendars are busy; try again."}
	}
	c.storeFailed(err)
	return &setError{Type: "serverFail"}
}

// commentText reads the text of a create or an update.
func commentText(given map[string]json.RawMessage) (string, *setError) {
	var s *string
	if json.Unmarshal(given["text"], &s) != nil || s == nil {
		return "", badProps("text is a string.", "text")
	}
	return *s, nil
}

func todoCommentSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                               `json:"accountId"`
		IfInState *string                               `json:"ifInState"`
		Create    map[string]map[string]json.RawMessage `json:"create"`
		Update    map[string]map[string]json.RawMessage `json:"update"`
		Destroy   []string                              `json:"destroy"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	acc, me := c.calAccount(), c.commentAuthor()
	oldState := cal.Storage().CommentState(acc.Mailbox)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}

	for _, cid := range sortedKeys(a.Create) {
		obj, se := c.createComment(cal, acc, me, cid, a.Create[cid])
		if se != nil {
			delete(c.created, cid)
			notCreated[cid] = se
			continue
		}
		created[cid] = obj
	}
	real := func(id string) string { r, _ := c.resolveID(id); return r }
	var goes []string
	for _, id := range a.Destroy {
		goes = append(goes, real(id))
	}
	for _, id := range sortedKeys(a.Update) {
		if r := real(id); r != "" && slices.Contains(goes, r) {
			notUpdated[id] = &setError{Type: "willDestroy", Description: "The comment is destroyed in the same call."}
			continue
		}
		obj, se := c.updateComment(cal, acc, me, real(id), a.Update[id])
		if se != nil {
			notUpdated[id] = se
			continue
		}
		updated[id] = orNil(obj)
	}
	done := map[string]bool{}
	for _, id := range a.Destroy {
		if done[id] {
			continue
		}
		done[id] = true
		if _, err := cal.DeleteComment(acc, real(id), me); err != nil {
			notDestroyed[id] = c.commentSetError(err)
			continue
		}
		destroyed = append(destroyed, id)
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": cal.Storage().CommentState(acc.Mailbox),
		"created": orNil(created), "updated": orNil(updated), "destroyed": destroyed,
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

func (c *call) createComment(cal *caldav.Server, acc caldav.Account, me caldav.CommentAuthor, cid string, obj map[string]json.RawMessage) (map[string]any, *setError) {
	if !validID(cid) {
		return nil, badProps("The creation id is not an Id.")
	}
	given, se := givenProps("TodoComment", obj, todoCommentProperties, []string{"todoId", "text"}, nil)
	if se != nil {
		return nil, se
	}
	text, se := commentText(given)
	if se != nil {
		return nil, se
	}
	var todo string
	noTodo := badProps("todoId names no todo.", "todoId")
	if json.Unmarshal(given["todoId"], &todo) != nil {
		return nil, noTodo
	}
	if todo, _ = c.resolveID(todo); todo == "" {
		return nil, noTodo
	}
	m, err := cal.AddComment(acc, todo, me, text)
	if errors.Is(err, caldav.ErrNotFound) {
		return nil, noTodo
	} else if err != nil {
		return nil, c.commentSetError(err)
	}
	c.created[cid] = m.ID
	return changedProps(commentObject(m, me), nil, given), nil
}

func (c *call) updateComment(cal *caldav.Server, acc caldav.Account, me caldav.CommentAuthor, id string, patch map[string]json.RawMessage) (map[string]any, *setError) {
	found, err := cal.CommentsByID(acc, []string{id}, 1)
	if err != nil {
		return nil, c.commentSetError(err)
	}
	m, ok := found[id]
	if !ok {
		return nil, &setError{Type: "notFound"}
	}
	before := commentObject(m, me)
	given, se := givenProps("TodoComment", patch, todoCommentProperties, []string{"text"}, before)
	if se != nil {
		return nil, se
	}
	if _, ok := given["text"]; !ok {
		return nil, nil // nothing to change
	}
	text, se := commentText(given)
	if se != nil {
		return nil, se
	}
	now, err := cal.EditComment(acc, id, me, text)
	if err != nil {
		return nil, c.commentSetError(err)
	}
	return changedProps(commentObject(now, me), before, given), nil
}
