// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

// Todos over JMAP (docs/TODOS.md, slice T3, work item #1082): the to-dos of the mailbox's calendars as Todo objects,
// and the comments on them as TodoComment objects (todocomments.go), on the store caldav keeps (todos.go there).
//
// There is no JMAP standard for tasks (checked 2026-12-13), so they are a Mailkern capability, CapTodos, with the
// standard methods of RFC 8620 and Todo/tags, the counts of the views.
//
//   - The capability is offered with the calendars (SetCalendars), and for the session's own account only: a shared
//     mailbox and a linked account have no todos, and a method on one is accountNotSupportedByMethod.
//   - The views depend on the person's day, so Todo/query and Todo/tags name a time zone. A query's state is a digest
//     of the ids it found, as they can change with the clock alone; the changes of a query are never told.
//   - Todo/set works on one todo at a time in an order that makes the rules about subtasks hold for the call as a
//     whole: parents are made before their subtasks, and subtasks are changed and destroyed before their parents.
//   - The states are those of caldav (todostate.go): a change by any protocol is one, and so is a new or deleted
//     comment or subtask, for the todo that counts it.

// CapTodos is the todos capability.
const CapTodos = "https://mailkern.com/jmap/todos"

// maxTodoGetBytes is the most text one Todo/get answers with. Only to-dos another program wrote come near it.
const maxTodoGetBytes = 64 << 20

// todoViews are the views by their names over JMAP.
var todoViews = []struct {
	name string
	view caldav.TodoView
}{
	{"open", caldav.ViewOpen}, {"today", caldav.ViewToday}, {"overdue", caldav.ViewOverdue}, {"tomorrow", caldav.ViewTomorrow},
	{"coming", caldav.ViewComing}, {"noDeadline", caldav.ViewNoDeadline}, {"done", caldav.ViewDone},
}

// todosCapability is the account's todos capability: the limits, the views and the sorts.
func todosCapability() map[string]any {
	views := make([]string, len(todoViews))
	for i, v := range todoViews {
		views[i] = v.name
	}
	return map[string]any{
		"maxTitleBytes": caldav.MaxTitleBytes, "maxDescriptionBytes": caldav.MaxDescriptionBytes, "maxTags": caldav.MaxTags,
		"maxTagBytes": caldav.MaxTagBytes, "maxSubtasks": caldav.MaxSubtasks, "maxCommentBytes": caldav.MaxCommentBytes,
		"maxCommentsPerTodo": caldav.MaxCommentsPerTodo, "maxReminders": caldav.MaxReminders, "views": views, "todoQuerySortOptions": caldav.TodoSorts,
	}
}

var (
	todoProperties = []string{
		"id", "uid", "title", "description", "priority", "due", "tags", "parentId", "done", "completed", "created",
		"updated", "isRecurring", "subtaskCount", "openSubtaskCount", "commentCount", "lastCommentAt", "reminders",
	}
	// todoClientSet are the properties an update may change; a create may give uid too.
	todoClientSet = []string{"title", "description", "priority", "due", "tags", "parentId", "done", "reminders"}
)

// todosOf checks the accountId and gives the store of the todos.
func (c *call) todosOf(acct *string) (*caldav.Server, *methodError) {
	if acct != nil && *acct != accountID(c.account.Mailbox) && c.srv.sharedAccount(c.account, *acct) != nil {
		return nil, &methodError{Type: "accountNotSupportedByMethod", Description: "Todos are the signed-in mailbox's own: use its own account."}
	}
	return c.calendarsOf(acct)
}

// utcText is a UTCDate, whose fraction is left out when it is zero (RFC 8620, 1.4); null for no time.
func utcText(t time.Time) any {
	switch {
	case t.IsZero():
		return nil
	case t.Nanosecond() == 0:
		return t.UTC().Format("2006-01-02T15:04:05Z")
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func todoObject(t *caldav.Todo) map[string]any {
	reminders := make([]any, len(t.Reminders))
	for i, at := range t.Reminders {
		reminders[i] = utcText(at)
	}
	return map[string]any{
		"id": t.ID, "uid": t.UID, "title": t.Title, "description": t.Description, "priority": t.Priority,
		"due": nilIf(t.Due == "", t.Due), "tags": orEmpty(t.Tags), "parentId": nilIf(t.Parent == "", t.Parent), "done": t.Done,
		"completed": utcText(t.Completed), "created": utcText(t.Created), "updated": utcText(t.Updated), "isRecurring": t.Recurring,
		"subtaskCount": t.Subtasks, "openSubtaskCount": t.OpenSubtasks, "commentCount": t.Comments, "lastCommentAt": utcText(t.LastComment),
		"reminders": reminders,
	}
}

// --- Todo/get ---

func todoGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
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
	props, e := pickProperties(a.Properties, todoProperties, "Todo")
	if e != nil {
		return nil, e
	}
	tooMany := &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet todos."}
	if a.IDs != nil && len(*a.IDs) > c.srv.cfg.MaxObjectsInGet {
		return nil, tooMany
	}
	book, err := cal.TodoBook(c.calAccount())
	if err != nil {
		return nil, c.storeFailed(err)
	}
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		if len(book.Todos()) > c.srv.cfg.MaxObjectsInGet {
			return nil, tooMany
		}
		for _, t := range book.Todos() {
			ids = append(ids, t.ID)
		}
	}
	list, notFound, seen, size := []map[string]any{}, []string{}, map[string]bool{}, 0
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, _ := c.resolveID(id)
		t := book.Todo(real)
		if t == nil {
			notFound = append(notFound, id)
			continue
		}
		if slices.Contains(props, "description") {
			size += len(t.Description)
		}
		if size > maxTodoGetBytes {
			return nil, &methodError{Type: "requestTooLarge", Description: "The descriptions are too long for one answer; ask for fewer todos."}
		}
		list = append(list, only(todoObject(t), props))
	}
	return map[string]any{"accountId": *a.AccountID, "state": book.State, "list": list, "notFound": notFound}, nil
}

// --- Todo/changes and TodoComment/changes ---

func todoChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return c.todoTypeChanges(args, func(cal *caldav.Server, since string, limit int) (caldav.Changes, error) {
		return cal.TodoChanges(c.calAccount(), since, limit)
	})
}

func (c *call) todoTypeChanges(args map[string]json.RawMessage, get func(cal *caldav.Server, since string, limit int) (caldav.Changes, error)) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.SinceState == nil {
		return nil, invalidArguments("sinceState is required.")
	}
	limit := c.srv.cfg.MaxObjectsInGet
	if a.MaxChanges != nil {
		if *a.MaxChanges < 1 {
			return nil, invalidArguments("maxChanges must be above 0.")
		}
		limit = int(min(*a.MaxChanges, int64(limit)))
	}
	ch, err := get(cal, *a.SinceState, limit)
	if errors.Is(err, caldav.ErrStateUnknown) {
		return nil, &methodError{Type: "cannotCalculateChanges", Description: "The changes since that state are not known; get the objects again."}
	} else if err != nil {
		return nil, c.storeFailed(err)
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": ch.NewState, "hasMoreChanges": ch.HasMore,
		"created": orEmpty(ch.Created), "updated": orEmpty(ch.Updated), "destroyed": orEmpty(ch.Destroyed),
	}, nil
}

// --- Todo/query, Todo/queryChanges and Todo/tags ---

// todoFilter is a filter: a condition, or an operator over others.
type todoFilter struct {
	op    string // "" for a condition, else AND, OR or NOT
	conds []*todoFilter
	cond  caldav.TodoFilter
	never bool // a condition nothing matches: a parent that is not an id
}

func unsupportedFilter(desc string) *methodError {
	return &methodError{Type: "unsupportedFilter", Description: desc}
}

func parseTodoFilter(c *call, raw json.RawMessage, budget *int) (*todoFilter, *methodError) {
	if *budget--; *budget < 0 {
		return nil, unsupportedFilter("The filter has too many conditions.")
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, invalidArguments("A filter is an object.")
	}
	f := &todoFilter{}
	if opRaw, ok := obj["operator"]; ok {
		var conds []json.RawMessage
		if json.Unmarshal(opRaw, &f.op) != nil || f.op != "AND" && f.op != "OR" && f.op != "NOT" || len(obj) != 2 ||
			json.Unmarshal(obj["conditions"], &conds) != nil {
			return nil, unsupportedFilter("A FilterOperator is an operator AND, OR or NOT with a list of conditions.")
		}
		for _, cr := range conds {
			sub, e := parseTodoFilter(c, cr, budget)
			if e != nil {
				return nil, e
			}
			f.conds = append(f.conds, sub)
		}
		return f, nil
	}
	for _, k := range sortedKeys(obj) {
		v := obj[k]
		null := string(v) == "null"
		var s string
		isString := !null && json.Unmarshal(v, &s) == nil
		switch k {
		case "view":
			i := slices.IndexFunc(todoViews, func(w struct {
				name string
				view caldav.TodoView
			}) bool {
				return isString && w.name == s
			})
			if i < 0 {
				return nil, unsupportedFilter("view is one of the views the capability names.")
			}
			f.cond.View = todoViews[i].view
		case "tag":
			if !isString {
				return nil, unsupportedFilter("tag is a string.")
			}
			f.cond.Tag = &s
		case "parentId":
			if !isString && !null {
				return nil, unsupportedFilter("parentId is an Id or null.")
			}
			if !null {
				s, _ = c.resolveID(s)
				f.never = s == ""
			}
			f.cond.Parent = &s
		case "done":
			var b bool
			if null || json.Unmarshal(v, &b) != nil {
				return nil, unsupportedFilter("done is a boolean.")
			}
			f.cond.Done = &b
		case "priority":
			if f.cond.Priority = s; !isString || s == "" || !f.cond.Valid() {
				return nil, unsupportedFilter("priority is high, medium, low or none.")
			}
		case "text":
			if !isString || utf8.RuneCountInString(s) > caldav.MaxTodoQuery {
				return nil, unsupportedFilter("text is a string of at most " + strconv.Itoa(caldav.MaxTodoQuery) + " characters.")
			}
			f.cond.Text = s
		default:
			return nil, unsupportedFilter("Todo filters by view, tag, parentId, done, priority and text.")
		}
	}
	return f, nil
}

func (f *todoFilter) match(clock caldav.TodoClock, t *caldav.Todo) bool {
	matches := func(s *todoFilter) bool { return s.match(clock, t) }
	switch f.op {
	case "AND":
		return !slices.ContainsFunc(f.conds, func(s *todoFilter) bool { return !matches(s) })
	case "OR":
		return slices.ContainsFunc(f.conds, matches)
	case "NOT":
		return !slices.ContainsFunc(f.conds, matches)
	}
	return !f.never && clock.Matches(f.cond, t)
}

type todoComparator struct {
	Property    string  `json:"property"`
	IsAscending *bool   `json:"isAscending"`
	Collation   *string `json:"collation"`
}

// todoZone reads the timeZone argument, which has no default.
func todoZone(name *string) (*time.Location, *methodError) {
	if name != nil {
		if loc, err := caldav.TodoZone(*name); err == nil {
			return loc, nil
		}
	}
	return nil, invalidArguments("timeZone is required: an IANA time zone such as Europe/Copenhagen.")
}

// queryStateOf is the state of a query: a digest of every id it found, in their order.
func queryStateOf(ids []string) string {
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return "q" + hex.EncodeToString(sum[:10])
}

// queryPage are the arguments every query pages with (RFC 8620, 5.5).
type queryPage struct {
	Position       int64   `json:"position"`
	Anchor         *string `json:"anchor"`
	AnchorOffset   int64   `json:"anchorOffset"`
	Limit          *int64  `json:"limit"`
	CalculateTotal bool    `json:"calculateTotal"`
}

// answer is the response of a query that found ids.
func (p queryPage) answer(c *call, acct string, ids []string) (any, *methodError) {
	if p.Limit != nil && *p.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	total := int64(len(ids))
	start := p.Position
	if p.Anchor != nil {
		real, _ := c.resolveID(*p.Anchor)
		i := slices.Index(ids, real)
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		// an offset beyond the list is its start or its end
		start = int64(i) + min(max(p.AnchorOffset, -total), total)
	} else if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	limit, clamped := int64(maxQueryLimit), true
	if p.Limit != nil && *p.Limit <= maxQueryLimit {
		limit, clamped = *p.Limit, false
	}
	out := map[string]any{
		"accountId": acct, "queryState": queryStateOf(ids), "canCalculateChanges": false, "position": start,
		"ids": orEmpty(ids[start:min(total, start+limit)]),
	}
	if clamped {
		out["limit"] = limit
	}
	if p.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

func todoQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string          `json:"accountId"`
		TimeZone  *string          `json:"timeZone"`
		Filter    *json.RawMessage `json:"filter"`
		Sort      []todoComparator `json:"sort"`
		queryPage
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	loc, e := todoZone(a.TimeZone)
	if e != nil {
		return nil, e
	}
	filter := &todoFilter{}
	if a.Filter != nil && string(*a.Filter) != "null" {
		budget := maxFilterConditions
		if filter, e = parseTodoFilter(c, *a.Filter, &budget); e != nil {
			return nil, e
		}
	}
	for _, s := range a.Sort {
		if !slices.Contains(caldav.TodoSorts, s.Property) || s.Collation != nil {
			return nil, &methodError{Type: "unsupportedSort", Description: "Todo sorts by " + strings.Join(caldav.TodoSorts, ", ") + ", without a collation."}
		}
	}
	book, err := cal.TodoBook(c.calAccount())
	if err != nil {
		return nil, c.storeFailed(err)
	}
	clock := cal.TodoClock(loc)
	var found []*caldav.Todo
	for _, t := range book.Todos() {
		if filter.match(clock, t) {
			found = append(found, t)
		}
	}
	slices.SortFunc(found, func(x, y *caldav.Todo) int {
		if len(a.Sort) == 0 {
			return clock.Compare(filter.cond.View, x, y)
		}
		for _, s := range a.Sort {
			if r := clock.CompareBy(s.Property, s.IsAscending != nil && !*s.IsAscending, x, y); r != 0 {
				return r
			}
		}
		return cmp.Compare(x.ID, y.ID)
	})
	ids := make([]string, len(found))
	for i, t := range found {
		ids[i] = t.ID
	}
	return a.answer(c, *a.AccountID, ids)
}

// todoQueryChanges and todoCommentQueryChanges never tell: a view changes with the clock, without any todo changing.
func todoQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string          `json:"accountId"`
		TimeZone        *string          `json:"timeZone"`
		Filter          *json.RawMessage `json:"filter"`
		Sort            *json.RawMessage `json:"sort"`
		SinceQueryState *string          `json:"sinceQueryState"`
		MaxChanges      *int64           `json:"maxChanges"`
		UpToID          *string          `json:"upToId"`
		CalculateTotal  bool             `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.todosOf(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query again."}
}

func todoTags(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
		TimeZone  *string `json:"timeZone"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	loc, e := todoZone(a.TimeZone)
	if e != nil {
		return nil, e
	}
	book, err := cal.TodoBook(c.calAccount())
	if err != nil {
		return nil, c.storeFailed(err)
	}
	counts := func(n caldav.TodoCounts) map[string]any {
		out := map[string]any{}
		for _, v := range todoViews {
			out[v.name] = *n.Of(v.view)
		}
		return out
	}
	tags := book.Tags(cal.TodoClock(loc))
	list := make([]map[string]any, len(tags.Tags))
	for i, t := range tags.Tags {
		list[i] = counts(t.TodoCounts)
		list[i]["tag"] = t.Tag
	}
	return map[string]any{"accountId": *a.AccountID, "state": book.State, "all": counts(tags.All), "tags": list}, nil
}

// --- Todo/set ---

// todoPropertyOf is the JMAP name of the property a caldav.InvalidTodo names, with what it must be.
func todoPropertyOf(e *caldav.InvalidTodo) (name, rule string) {
	switch e.Property {
	case "title":
		return "title", "title is one line that is not blank, of at most " + strconv.Itoa(caldav.MaxTitleBytes) + " bytes."
	case "description":
		return "description", "description is plain text of at most " + strconv.Itoa(caldav.MaxDescriptionBytes) + " bytes."
	case "priority":
		return "priority", "priority is high, medium, low or none."
	case "due":
		return "due", "due is a date such as 2026-12-14, a UTCDate with whole seconds, or null."
	case "tags":
		return "tags", "tags are at most " + strconv.Itoa(caldav.MaxTags) + ", each one line of at most " + strconv.Itoa(caldav.MaxTagBytes) + " bytes."
	case "reminders":
		return "reminders", "reminders are at most " + strconv.Itoa(caldav.MaxReminders) + " UTCDates with whole seconds."
	case "parent":
		return "parentId", "parentId is a todo that is not a subtask itself, and a todo with subtasks has none."
	}
	return "uid", "uid is 1 to " + strconv.Itoa(caldav.MaxTodoUIDBytes) + " bytes without control characters."
}

// todoSetError is the SetError of a change the store refused.
func (c *call) todoSetError(cal *caldav.Server, err error) *setError {
	var invalid *caldav.InvalidTodo
	var taken *caldav.UIDConflict
	var rejected *caldav.Rejected
	switch {
	case errors.As(err, &invalid):
		name, rule := todoPropertyOf(invalid)
		return badProps(rule, name)
	case errors.Is(err, caldav.ErrNotFound):
		return &setError{Type: "notFound"}
	case errors.As(err, &taken):
		if taken.Other != "" {
			if _, err := cal.Todo(c.calAccount(), taken.Other); err == nil {
				return &setError{Type: "alreadyExists", Description: "Another todo has this uid.", Properties: []string{"uid"}, ExistingID: taken.Other}
			}
		}
		return badProps("An event of the mailbox's calendars has this uid.", "uid")
	case errors.Is(err, caldav.ErrTodoRecurring):
		return forbidden("A recurring todo is changed in the program that made it.")
	case errors.Is(err, caldav.ErrOpenSubtasks):
		return &setError{Type: "hasOpenSubtasks", Description: "The todo has open subtasks: say with onCompleteSubtasks what becomes of them."}
	case errors.Is(err, caldav.ErrHasSubtasks):
		return &setError{Type: "hasSubtasks", Description: "The todo has subtasks: say with onDestroySubtasks what becomes of them."}
	case errors.Is(err, caldav.ErrTooManySubtasks):
		return &setError{Type: "overQuota", Description: "The parent has as many subtasks as it may."}
	case errors.Is(err, caldav.ErrTooLarge):
		return &setError{Type: "tooLarge", Description: "The todo is larger than a calendar keeps."}
	case errors.Is(err, caldav.ErrOverQuota), errors.Is(err, caldav.ErrTooManyCalendars):
		return &setError{Type: "overQuota", Description: "The task list or the mailbox's calendar storage is full."}
	case errors.Is(err, caldav.ErrBusy):
		return &setError{Type: "serverFail", Description: "The calendars are busy; try again."}
	case errors.As(err, &rejected), errors.Is(err, caldav.ErrNoTasks), errors.Is(err, caldav.ErrTooManyAttendees):
		return forbidden("The calendar does not take the to-do as another program left it.")
	}
	c.storeFailed(err)
	return &setError{Type: "serverFail"}
}

// todoPatch reads the client's properties of a create or an update. In an update null is a property's default, as a
// PatchObject has it (RFC 8620, 5.3); in both it is no deadline and no parent.
func (c *call) todoPatch(obj map[string]json.RawMessage, update bool) (caldav.TodoPatch, *setError) {
	var p caldav.TodoPatch
	for _, k := range sortedKeys(obj) {
		raw := obj[k]
		null := string(raw) == "null"
		if null && !update && k != "due" && k != "parentId" {
			return p, badProps(k+" is not null.", k)
		}
		var s string
		var err error
		switch k {
		case "title", "description", "priority", "due", "parentId":
			err = json.Unmarshal(raw, &s)
		}
		switch k {
		case "title":
			p.Title = &s // null is a blank title, which is refused
		case "description":
			p.Description = &s
		case "priority":
			if null {
				s = caldav.PriorityNone
			}
			p.Priority = &s
		case "due":
			if err == nil && s == "" && !null {
				return p, badProps("due is null for no deadline.", k)
			}
			p.Due = &s
		case "tags":
			tags := []string{}
			err = json.Unmarshal(raw, &tags)
			p.Tags = &tags
		case "reminders":
			var given []string
			err = json.Unmarshal(raw, &given)
			list := []time.Time{}
			for _, v := range given {
				at, ok := utcDate(v)
				if !ok {
					_, rule := todoPropertyOf(&caldav.InvalidTodo{Property: k})
					return p, badProps(rule, k)
				}
				list = append(list, at)
			}
			p.Reminders = &list
		case "parentId":
			if err == nil && !null {
				if s, _ = c.resolveID(s); s == "" {
					return p, badProps("parentId names no todo.", k)
				}
			}
			p.Parent = &s
		case "done":
			var b bool
			err = json.Unmarshal(raw, &b)
			p.Done = &b
		}
		if err != nil {
			return p, badProps(k+" has the wrong type.", k)
		}
	}
	return p, nil
}

// changedProps are the properties of now a client does not know from what it gave: the server set or changed them.
// before are those it knew, nil for a new object.
func changedProps(now, before map[string]any, given map[string]json.RawMessage) map[string]any {
	out := map[string]any{}
	for k, v := range now {
		raw, isGiven := given[k]
		was, known := before[k]
		if isGiven && sameJSON(raw, v) || !isGiven && known && sameJSON(mustJSON(was), v) {
			continue
		}
		out[k] = v
	}
	return out
}

// mustJSON encodes a value of an object this package made.
func mustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// givenProps takes the properties of a create or an update a client may give. One that is unknown or set by the
// server is refused, but an update may hold a server-set one with the value it has (RFC 8620, 5.3); it is left out.
func givenProps(typ string, obj map[string]json.RawMessage, all, allowed []string, before map[string]any) (map[string]json.RawMessage, *setError) {
	out := map[string]json.RawMessage{}
	var bad []string
	serverSet := false
	for _, k := range sortedKeys(obj) {
		switch {
		case slices.Contains(allowed, k):
			out[k] = obj[k]
		case before != nil && strings.Contains(k, "/"):
			return nil, &setError{Type: "invalidPatch", Description: "A property is changed whole: no property of " + typ + " holds others to change by path."}
		case !slices.Contains(all, k):
			bad = append(bad, printable(k, 100))
		case before == nil || !sameJSON(obj[k], before[k]):
			bad = append(bad, k)
			serverSet = true
		}
	}
	if len(bad) == 0 {
		return out, nil
	}
	if serverSet {
		return nil, badProps("A property is set by the server.", bad...)
	}
	return nil, badProps(typ+" has no such property.", bad...)
}

// subtaskMode reads onCompleteSubtasks or onDestroySubtasks.
func subtaskMode(name string, v *string, with caldav.SubtaskMode) (caldav.SubtaskMode, *methodError) {
	switch {
	case v == nil:
		return "", nil
	case *v == string(with) || *v == string(caldav.SubtasksLeave):
		return caldav.SubtaskMode(*v), nil
	}
	return "", invalidArguments(name + " is " + string(with) + " or " + string(caldav.SubtasksLeave) + ".")
}

// todoDepth is how far a todo is below its topmost parent.
func todoDepth(book *caldav.TodoBook, id string) int {
	n := 0
	for t := book.Todo(id); t != nil && t.Parent != ""; t = book.Todo(t.Parent) {
		n++
	}
	return n
}

// subtasksFirst sorts the ids a client gave so that a subtask comes before its parent; real are the todos they name.
func subtasksFirst(book *caldav.TodoBook, ids []string, real func(string) string) {
	slices.SortStableFunc(ids, func(a, b string) int { return cmp.Compare(todoDepth(book, real(b)), todoDepth(book, real(a))) })
}

func todoSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID          *string                               `json:"accountId"`
		IfInState          *string                               `json:"ifInState"`
		Create             map[string]map[string]json.RawMessage `json:"create"`
		Update             map[string]map[string]json.RawMessage `json:"update"`
		Destroy            []string                              `json:"destroy"`
		OnCompleteSubtasks *string                               `json:"onCompleteSubtasks"`
		OnDestroySubtasks  *string                               `json:"onDestroySubtasks"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.todosOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	onComplete, e := subtaskMode("onCompleteSubtasks", a.OnCompleteSubtasks, caldav.SubtasksComplete)
	if e != nil {
		return nil, e
	}
	onDestroy, e := subtaskMode("onDestroySubtasks", a.OnDestroySubtasks, caldav.SubtasksDestroy)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	acc := c.calAccount()
	oldState, err := cal.TodoState(acc)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}

	for _, cid := range c.createOrder(a.Create) {
		obj, se := c.createTodo(cal, acc, cid, a.Create)
		if se != nil {
			delete(c.created, cid) // an earlier request's todo of this creation id is not the one meant from here on
			notCreated[cid] = se
			continue
		}
		created[cid] = obj
	}
	if len(a.Update)+len(a.Destroy) > 0 {
		book, err := cal.TodoBook(acc)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		real := func(id string) string { r, _ := c.resolveID(id); return r }
		goes := map[string]bool{}
		for _, id := range a.Destroy {
			goes[real(id)] = true
		}
		ids := sortedKeys(a.Update)
		subtasksFirst(book, ids, real)
		for _, id := range ids {
			t := book.Todo(real(id))
			switch {
			case t == nil:
				notUpdated[id] = &setError{Type: "notFound"}
			case goes[t.ID]:
				notUpdated[id] = &setError{Type: "willDestroy", Description: "The todo is destroyed in the same call."}
			default:
				obj, se := c.updateTodo(cal, acc, t, a.Update[id], onComplete)
				if se != nil {
					notUpdated[id] = se
					continue
				}
				updated[id] = orNil(obj)
			}
		}
		// the updates may have moved a subtask
		if len(updated) > 0 && len(a.Destroy) > 0 {
			if book, err = cal.TodoBook(acc); err != nil {
				return nil, c.storeFailed(err)
			}
		}
		ids = slices.Clone(a.Destroy)
		subtasksFirst(book, ids, real)
		done := map[string]bool{}
		for _, id := range ids {
			if done[id] {
				continue
			}
			done[id] = true
			if book.Todo(real(id)) == nil {
				notDestroyed[id] = &setError{Type: "notFound"}
				continue
			}
			if err := cal.DeleteTodo(acc, real(id), onDestroy); err != nil {
				notDestroyed[id] = c.todoSetError(cal, err)
				continue
			}
			destroyed = append(destroyed, id)
		}
	}
	newState, err := cal.TodoState(acc)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": destroyed,
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

// parentRef is the creation id of the same call a new todo names as its parent, or "".
func parentRef(all map[string]map[string]json.RawMessage, cid string) string {
	var s string
	if json.Unmarshal(all[cid]["parentId"], &s) == nil {
		if ref, ok := strings.CutPrefix(s, "#"); ok && all[ref] != nil {
			return ref
		}
	}
	return ""
}

// createOrder is the creation ids by name, those whose parent is made in the same call after the others.
func (c *call) createOrder(all map[string]map[string]json.RawMessage) []string {
	ids := sortedKeys(all)
	slices.SortStableFunc(ids, func(a, b string) int {
		return cmp.Compare(min(len(parentRef(all, a)), 1), min(len(parentRef(all, b)), 1))
	})
	return ids
}

// createTodo makes the todo cid and answers what the client does not know of it.
func (c *call) createTodo(cal *caldav.Server, acc caldav.Account, cid string, all map[string]map[string]json.RawMessage) (map[string]any, *setError) {
	if !validID(cid) {
		return nil, badProps("The creation id is not an Id.")
	}
	given, se := givenProps("Todo", all[cid], todoProperties, append([]string{"uid"}, todoClientSet...), nil)
	if se != nil {
		return nil, se
	}
	uid := ""
	if raw, ok := given["uid"]; ok {
		if json.Unmarshal(raw, &uid) != nil || uid == "" {
			_, rule := todoPropertyOf(&caldav.InvalidTodo{Property: "uid"})
			return nil, badProps(rule, "uid")
		}
	}
	p, se := c.todoPatch(given, false)
	if se != nil {
		return nil, se
	}
	t, err := cal.CreateTodo(acc, uid, p)
	if err != nil {
		return nil, c.todoSetError(cal, err)
	}
	c.created[cid] = t.ID
	return changedProps(todoObject(&t), nil, given), nil
}

// updateTodo changes the todo t, which is as the client may know it, and answers what else changed of it.
func (c *call) updateTodo(cal *caldav.Server, acc caldav.Account, t *caldav.Todo, patch map[string]json.RawMessage, onComplete caldav.SubtaskMode) (map[string]any, *setError) {
	before := todoObject(t)
	given, se := givenProps("Todo", patch, todoProperties, todoClientSet, before)
	if se != nil {
		return nil, se
	}
	p, se := c.todoPatch(given, true)
	if se != nil {
		return nil, se
	}
	p.Subtasks = onComplete
	now, err := cal.UpdateTodo(acc, t.ID, p, "")
	if err != nil {
		return nil, c.todoSetError(cal, err)
	}
	return changedProps(todoObject(&now), before, given), nil
}
