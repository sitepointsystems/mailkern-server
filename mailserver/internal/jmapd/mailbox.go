package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Mailbox methods (RFC 8621, 2): a mailbox's folders as JMAP Mailbox objects (M4.2).
//
//   - A Mailbox id is "f" and the folder's store id without hyphens; it means something only inside the account
//     of the accountId given, whose handle every method opens: the session's own, or a shared account's, where only
//     the folders the session may see are there (shared.go, M8.2c).
//   - The folder's full name is its path: the JMAP name is its last part, the parent is the folder named by the
//     rest, so a JMAP name cannot hold the delimiter "/".
//   - Each message is in one folder (maxMailboxesPerEmail 1). totalThreads counts the threads with a message in
//     the folder and unreadThreads those with an unseen one there (thread.go).
//   - Roles are the store's special-use roles, set when the mailbox is made; a client cannot set or change one.
//     sortOrder is 0 for every folder and cannot be changed yet.
//   - The state is the mailbox-wide one of the store (store/changes.go): /changes tells created, updated and
//     destroyed folders since a state of the running server, and cannotCalculateChanges for one from before a
//     restart. Mailbox/queryChanges always answers cannotCalculateChanges (allowed by RFC 8620, 5.6), so a client
//     queries again.
//   - shareWith and myRights.mayShare are the folder's sharing (sharing.go, M8.2); without sharing, shareWith is
//     null and mayShare is left out.

// CapMail is the JMAP mail capability (RFC 8621).
const CapMail = "urn:ietf:params:jmap:mail"

// The counts that change when only messages change (RFC 8621, 2.2).
var countProperties = []string{"totalEmails", "unreadEmails", "totalThreads", "unreadThreads"}

var (
	mailboxProperties = []string{"id", "name", "parentId", "role", "sortOrder", "totalEmails", "unreadEmails", "totalThreads", "unreadThreads", "myRights", "isSubscribed", "shareWith"}
	// what a client may give in a create or an update
	mailboxWritable = map[string]bool{"name": true, "parentId": true, "role": true, "sortOrder": true, "isSubscribed": true}
)

// mailCapability is the account's mail capability (RFC 8621, 1.3.1).
func (s *Server) mailCapability() map[string]any {
	return map[string]any{
		"maxMailboxesPerEmail":       1,
		"maxMailboxDepth":            store.MaxFolderDepth,
		"maxSizeMailboxName":         store.MaxNamePart,
		"maxSizeAttachmentsPerEmail": s.cfg.MaxSizeUpload,
		"emailQuerySortOptions":      emailSorts,
		"mayCreateTopLevelMailbox":   true,
	}
}

func mailboxID(folder string) string { return store.JMAPMailboxID(folder) }

// leaf is a folder's JMAP name: the last part of its full name.
func leaf(full string) string { return full[strings.LastIndex(full, store.FolderDelimiter)+1:] }

// mailboxView is the folder list of one moment, by Mailbox id.
type mailboxView struct {
	byID   map[string]store.FolderSummary
	byName map[string]string // full name to Mailbox id
	order  []string          // INBOX first, then by full name: every parent before the folders below it
	state  string
	// mayShare: sharing is on (sharing.go), so the owner may share each folder
	mayShare bool
	// rights: a shared account's view (shared.go), with the session's rights on each folder; nil for its own. Its
	// folders are only those the session may see, so a parent may be missing.
	rights map[string]acl.Rights
	// linked: a linked account's view (linkedmail.go), whose kept folders (linkedKept) may not be renamed or deleted
	linked bool
}

// linkedKept is a folder of a linked account that is never renamed or deleted from here (#1155, S3b): one with a role,
// and Gmail's own ([Gmail]/..., [GoogleMail]/...). The other server keeps them; changed here, they would not follow.
func linkedKept(f store.FolderInfo) bool {
	u := strings.ToUpper(f.Name)
	return f.Role != "" || strings.HasPrefix(u, "[GMAIL]") || strings.HasPrefix(u, "[GOOGLEMAIL]")
}

func newView(sums []store.FolderSummary, state string) mailboxView {
	v := mailboxView{byID: map[string]store.FolderSummary{}, byName: map[string]string{}, state: state}
	slices.SortFunc(sums, func(a, b store.FolderSummary) int {
		switch {
		case a.Role == "inbox":
			return -1
		case b.Role == "inbox":
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	for _, s := range sums {
		id := mailboxID(s.ID)
		v.byID[id], v.byName[s.Name] = s, id
		v.order = append(v.order, id)
	}
	return v
}

// summaries is the view with counts; names is a lighter one without (the counts read as 0).
func summaries(h *store.Handle) mailboxView { return newView(h.Summaries()) }

func names(h *store.Handle) mailboxView {
	folders := h.Folders()
	sums := make([]store.FolderSummary, len(folders))
	for i, f := range folders {
		sums[i] = store.FolderSummary{FolderInfo: f}
	}
	return newView(sums, h.State())
}

// parent returns the Mailbox id of a folder's parent, or "" at the top. In a shared account's view it is the
// nearest folder above it that the view holds.
func (v mailboxView) parent(s store.FolderSummary) string {
	name := s.Name
	for {
		i := strings.LastIndex(name, store.FolderDelimiter)
		if i < 0 {
			return ""
		}
		name = name[:i]
		if id, ok := v.byName[name]; ok || v.rights == nil {
			return id
		}
	}
}

// name is a folder's JMAP name: the last part of its full name, or in a shared account's view the path from the
// nearest folder above it that the view holds.
func (v mailboxView) name(s store.FolderSummary) string {
	if v.rights == nil {
		return leaf(s.Name)
	}
	if p := v.parent(s); p != "" {
		return s.Name[len(v.byID[p].Name)+len(store.FolderDelimiter):]
	}
	return s.Name
}

func (v mailboxView) hasChildren(s store.FolderSummary) bool {
	for name := range v.byName {
		if strings.HasPrefix(name, s.Name+store.FolderDelimiter) {
			return true
		}
	}
	return false
}

// rights are the account's own rights on its folder: everything but renaming and deleting INBOX. mayShare (RFC
// 9670) is there only with sharing on (sharing.go), where the owner may always share.
func rights(s store.FolderSummary, mayShare bool) map[string]bool {
	inbox := s.Role == "inbox"
	r := map[string]bool{
		"mayReadItems": true, "mayAddItems": true, "mayRemoveItems": true, "maySetSeen": true, "maySetKeywords": true,
		"mayCreateChild": true, "mayRename": !inbox, "mayDelete": !inbox, "maySubmit": true,
	}
	if mayShare {
		r["mayShare"] = true
	}
	return r
}

// object is a folder as a Mailbox object.
func (v mailboxView) object(id string) map[string]any {
	s := v.byID[id]
	var parent, role any
	if p := v.parent(s); p != "" {
		parent = p
	}
	if s.Role != "" {
		role = s.Role
	}
	obj := map[string]any{
		"id": id, "name": v.name(s), "parentId": parent, "role": role, "sortOrder": 0,
		"totalEmails": s.Messages, "unreadEmails": s.Unseen, "totalThreads": s.Threads, "unreadThreads": s.UnreadThreads,
		"myRights": rights(s, v.mayShare), "isSubscribed": s.Subscribed,
	}
	if v.linked && linkedKept(s.FolderInfo) {
		r := rights(s, v.mayShare)
		r["mayRename"], r["mayDelete"] = false, false
		obj["myRights"] = r
	}
	if v.rights != nil {
		r := v.rights[s.ID]
		obj["myRights"], obj["isSubscribed"] = sharedRights(s, r), true
		if !r.Has(readRights) {
			obj["totalEmails"], obj["unreadEmails"], obj["totalThreads"], obj["unreadThreads"] = 0, 0, 0, 0
		}
	}
	return obj
}

// --- Mailbox/get (RFC 8620, 5.1) ---

func mailboxGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	h := m.h
	props := mailboxProperties
	if a.Properties != nil {
		props = []string{"id"}
		for _, p := range *a.Properties {
			if !slices.Contains(mailboxProperties, p) {
				return nil, invalidArguments("Mailbox has no property " + printable(p, 100) + ".")
			}
			if !slices.Contains(props, p) {
				props = append(props, p)
			}
		}
	}
	v := m.summaries()
	v.mayShare = c.srv.sharing != nil
	ids := v.order
	if a.IDs != nil {
		ids = *a.IDs
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet mailboxes."}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, ok := c.resolveID(id)
		if _, there := v.byID[real]; !ok || !there {
			notFound = append(notFound, id)
			continue
		}
		obj, out := v.object(real), map[string]any{}
		for _, p := range props {
			out[p] = obj[p]
		}
		if slices.Contains(props, "shareWith") {
			// A shared account's folder tells its sharing only to whom may change it.
			if f := v.byID[real].ID; m.on(f).Has(acl.Admin) {
				out["shareWith"] = c.shareWith(h, f)
			} else {
				out["shareWith"] = nil
			}
		}
		list = append(list, out)
	}
	return map[string]any{"accountId": *a.AccountID, "state": v.state, "list": list, "notFound": notFound}, nil
}

// --- Mailbox/changes (RFC 8620, 5.2; RFC 8621, 2.2) ---

func mailboxChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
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
	since, ok := m.since(*a.SinceState)
	if !ok {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	ch, err := m.h.FolderChangesIn(since, limit, m.view())
	ch.NewState = m.wrap(ch.NewState)
	if errors.Is(err, store.ErrStateUnknown) {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	} else if err != nil {
		return nil, c.storeFailed(err)
	}
	ids := func(folders []string) []string {
		out := make([]string, len(folders))
		for i, f := range folders {
			out[i] = mailboxID(f)
		}
		return out
	}
	var updatedProps []string
	if ch.CountsOnly {
		updatedProps = countProperties
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": ch.NewState, "hasMoreChanges": ch.HasMore,
		"created": ids(ch.Created), "updated": ids(ch.Updated), "destroyed": ids(ch.Destroyed), "updatedProperties": updatedProps,
	}, nil
}

// --- Mailbox/query (RFC 8620, 5.5; RFC 8621, 2.3) ---

// mailboxFilter is a FilterOperator or a FilterCondition of Mailbox/query.
type mailboxFilter struct {
	operator   string // "" for a condition
	conditions []*mailboxFilter

	parentSet    bool
	parentID     string // "" for null: at the top
	name         *string
	roleSet      bool
	role         string // "" for null: no role
	hasAnyRole   *bool
	isSubscribed *bool
}

func (c *call) parseMailboxFilter(raw json.RawMessage) (*mailboxFilter, *methodError) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, invalidArguments("A filter is not an object.")
	}
	f := &mailboxFilter{}
	if op, ok := m["operator"]; ok {
		var conds []json.RawMessage
		if json.Unmarshal(op, &f.operator) != nil || (f.operator != "AND" && f.operator != "OR" && f.operator != "NOT") {
			return nil, &methodError{Type: "unsupportedFilter", Description: "The operator is not AND, OR or NOT."}
		}
		if len(m) != 2 || json.Unmarshal(m["conditions"], &conds) != nil || conds == nil {
			return nil, invalidArguments("A FilterOperator has an operator and its conditions.")
		}
		for _, cond := range conds {
			sub, e := c.parseMailboxFilter(cond)
			if e != nil {
				return nil, e
			}
			f.conditions = append(f.conditions, sub)
		}
		return f, nil
	}
	for k, v := range m {
		var err error
		switch k {
		case "parentId":
			var p *string
			if err = json.Unmarshal(v, &p); err == nil && p != nil {
				var ok bool
				if f.parentID, ok = c.resolveID(*p); !ok {
					f.parentID = "#" // matches nothing
				}
			}
			f.parentSet = true
		case "name":
			err = json.Unmarshal(v, &f.name)
			if err == nil && f.name == nil {
				err = errors.New("null")
			}
		case "role":
			var r *string
			if err = json.Unmarshal(v, &r); err == nil && r != nil {
				f.role = *r
			}
			f.roleSet = true
		case "hasAnyRole":
			err = json.Unmarshal(v, &f.hasAnyRole)
		case "isSubscribed":
			err = json.Unmarshal(v, &f.isSubscribed)
		default:
			return nil, &methodError{Type: "unsupportedFilter", Description: "Mailbox cannot be filtered by " + printable(k, 100) + "."}
		}
		if err != nil {
			return nil, invalidArguments("The filter's " + k + " is not of its type.")
		}
	}
	return f, nil
}

func (f *mailboxFilter) match(v mailboxView, s store.FolderSummary) bool {
	switch f.operator {
	case "AND":
		for _, c := range f.conditions {
			if !c.match(v, s) {
				return false
			}
		}
		return true
	case "OR":
		for _, c := range f.conditions {
			if c.match(v, s) {
				return true
			}
		}
		return false
	case "NOT":
		for _, c := range f.conditions {
			if c.match(v, s) {
				return false
			}
		}
		return true
	}
	switch {
	case f.parentSet && v.parent(s) != f.parentID:
		return false
	case f.name != nil && !strings.Contains(strings.ToLower(v.name(s)), strings.ToLower(*f.name)):
		return false
	case f.roleSet && s.Role != f.role:
		return false
	case f.hasAnyRole != nil && (s.Role != "") != *f.hasAnyRole:
		return false
	case f.isSubscribed != nil && s.Subscribed != *f.isSubscribed:
		return false
	}
	return true
}

type comparator struct {
	Property    string  `json:"property"`
	IsAscending *bool   `json:"isAscending"`
	Collation   *string `json:"collation"`
}

func compareNames(a, b string) int {
	if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

func mailboxQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string          `json:"accountId"`
		Filter         *json.RawMessage `json:"filter"`
		Sort           *[]comparator    `json:"sort"`
		Position       int64            `json:"position"`
		Anchor         *string          `json:"anchor"`
		AnchorOffset   int64            `json:"anchorOffset"`
		Limit          *int64           `json:"limit"`
		CalculateTotal bool             `json:"calculateTotal"`
		SortAsTree     bool             `json:"sortAsTree"`
		FilterAsTree   bool             `json:"filterAsTree"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	var filter *mailboxFilter
	if a.Filter != nil && string(*a.Filter) != "null" {
		if filter, e = c.parseMailboxFilter(*a.Filter); e != nil {
			return nil, e
		}
	}
	var sorts []comparator
	if a.Sort != nil {
		sorts = *a.Sort
	}
	for _, s := range sorts {
		if s.Property != "sortOrder" && s.Property != "name" || s.Collation != nil {
			return nil, &methodError{Type: "unsupportedSort", Description: "Mailbox sorts by sortOrder or name, without a collation."}
		}
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	v := m.names()
	// Which folders match: in v.order every parent comes before the folders below it.
	matched := map[string]bool{}
	for _, id := range v.order {
		s := v.byID[id]
		ok := filter == nil || filter.match(v, s)
		if a.FilterAsTree && ok {
			if p := v.parent(s); p != "" {
				ok = matched[p]
			}
		}
		matched[id] = ok
	}
	cmp := func(x, y string) int {
		sx, sy := v.byID[x], v.byID[y]
		for _, s := range sorts {
			r := 0
			if s.Property == "name" {
				r = compareNames(v.name(sx), v.name(sy))
			}
			if s.IsAscending != nil && !*s.IsAscending {
				r = -r
			}
			if r != 0 {
				return r
			}
		}
		if sorts == nil {
			return 0 // v.order is the server's order
		}
		return strings.Compare(x, y)
	}
	var result []string
	if a.SortAsTree {
		children := map[string][]string{}
		for _, id := range v.order {
			p := v.parent(v.byID[id])
			children[p] = append(children[p], id)
		}
		var walk func(string)
		walk = func(p string) {
			kids := children[p]
			slices.SortStableFunc(kids, cmp)
			for _, id := range kids {
				if matched[id] {
					result = append(result, id)
				}
				walk(id)
			}
		}
		walk("")
	} else {
		for _, id := range v.order {
			if matched[id] {
				result = append(result, id)
			}
		}
		slices.SortStableFunc(result, cmp)
	}
	total := int64(len(result))
	start := a.Position
	if a.Anchor != nil {
		real, _ := c.resolveID(*a.Anchor)
		i := slices.Index(result, real)
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		start = int64(i) + a.AnchorOffset
	} else if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	end := total
	if a.Limit != nil && *a.Limit < end-start {
		end = start + *a.Limit
	}
	out := map[string]any{
		"accountId": *a.AccountID, "queryState": v.state, "canCalculateChanges": false,
		"position": start, "ids": orEmpty(result[start:end]),
	}
	if a.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

// --- Mailbox/queryChanges (RFC 8620, 5.6) ---

func mailboxQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string          `json:"accountId"`
		Filter          *json.RawMessage `json:"filter"`
		Sort            *json.RawMessage `json:"sort"`
		SinceQueryState *string          `json:"sinceQueryState"`
		MaxChanges      *int64           `json:"maxChanges"`
		UpToID          *string          `json:"upToId"`
		CalculateTotal  bool             `json:"calculateTotal"`
		SortAsTree      bool             `json:"sortAsTree"`
		FilterAsTree    bool             `json:"filterAsTree"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.mailAccount(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query the mailboxes again."}
}

// --- Mailbox/set (RFC 8620, 5.3; RFC 8621, 2.5) ---

type mailboxSetResult struct {
	created                              map[string]any
	updated                              map[string]any
	destroyed                            []string
	notCreated, notUpdated, notDestroyed map[string]setError
}

func badProps(desc string, props ...string) *setError {
	return &setError{Type: "invalidProperties", Description: desc, Properties: props}
}

// newName checks a JMAP name: not empty, without the delimiter.
func newName(raw json.RawMessage) (string, *setError) {
	var n string
	if json.Unmarshal(raw, &n) != nil || n == "" || strings.Contains(n, store.FolderDelimiter) {
		return "", badProps("The name is a non-empty string without \"/\".", "name")
	}
	return n, nil
}

// parentOf reads a parentId: null for the top (""), or a Mailbox id or creation reference that exists.
func (c *call) parentOf(v mailboxView, raw json.RawMessage) (string, *setError) {
	var p *string
	if json.Unmarshal(raw, &p) != nil {
		return "", badProps("parentId is an id or null.", "parentId")
	}
	if p == nil {
		return "", nil
	}
	real, ok := c.resolveID(*p)
	if _, there := v.byID[real]; !ok || !there {
		return "", badProps("There is no such parent mailbox.", "parentId")
	}
	return real, nil
}

func fullName(v mailboxView, parent, name string) string {
	if parent == "" {
		return name
	}
	return v.byID[parent].Name + store.FolderDelimiter + name
}

// folderError maps a store error of a create or update to a SetError; nil error and nil SetError means the error
// is the store's own failure.
func folderError(err error) *setError {
	switch {
	case errors.Is(err, store.ErrFolderExists):
		return badProps("A mailbox of that name is there already.", "name")
	case errors.Is(err, store.ErrFolderName):
		return badProps("The name, or the path it makes, is not allowed (length, depth or characters).", "name")
	case errors.Is(err, store.ErrTooManyFolders):
		return &setError{Type: "overQuota", Description: "The account holds the most mailboxes it can."}
	case errors.Is(err, store.ErrNotAllowed):
		return &setError{Type: "forbidden"}
	case errors.Is(err, store.ErrNoFolder):
		return &setError{Type: "notFound"}
	}
	return nil
}

func (c *call) createMailbox(m *mailAcct, obj map[string]json.RawMessage) (map[string]any, *setError, error) {
	h := m.h
	var bad []string
	for k := range obj {
		if !mailboxWritable[k] {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return nil, badProps("Not a property a client may set.", bad...), nil
	}
	v := m.names()
	if _, ok := obj["name"]; !ok {
		return nil, badProps("name is required.", "name"), nil
	}
	name, se := newName(obj["name"])
	if se != nil {
		return nil, se, nil
	}
	var parent string
	if raw, ok := obj["parentId"]; ok {
		if parent, se = c.parentOf(v, raw); se != nil {
			return nil, se, nil
		}
	}
	if raw, ok := obj["role"]; ok && string(raw) != "null" {
		return nil, badProps("Roles are given by the server.", "role"), nil
	}
	if raw, ok := obj["sortOrder"]; ok && !sameJSON(raw, 0) {
		return nil, badProps("sortOrder is 0 here.", "sortOrder"), nil
	}
	subscribed := true
	if raw, ok := obj["isSubscribed"]; ok && json.Unmarshal(raw, &subscribed) != nil {
		return nil, badProps("isSubscribed is true or false.", "isSubscribed"), nil
	}
	if m.shared {
		switch {
		case parent == "":
			return nil, forbidden("Mailboxes are made in another account only below one that allows it."), nil
		case !m.on(v.byID[parent].ID).Has(acl.CreateSub):
			return nil, forbidden("The parent mailbox does not allow mailboxes below it."), nil
		case !subscribed:
			return nil, badProps("isSubscribed is the owner's to set.", "isSubscribed"), nil
		}
		if f, ok := h.FolderByName(fullName(v, parent, name)); ok && !m.visible(f.ID) {
			// a folder the session may not see is there: refused without saying what is in the way
			return nil, forbidden("That name cannot be used here."), nil
		}
	}
	fi, err := h.CreateFolder(fullName(v, parent, name))
	if err != nil {
		if se := folderError(err); se != nil {
			return nil, se, nil
		}
		return nil, nil, err
	}
	if !subscribed {
		if err := h.Subscribe(fi.ID, false); err != nil {
			return nil, nil, err
		}
	}
	out := map[string]any{
		"id": mailboxID(fi.ID), "totalEmails": 0, "unreadEmails": 0, "totalThreads": 0, "unreadThreads": 0,
		"myRights": rights(store.FolderSummary{FolderInfo: fi}, c.srv.sharing != nil),
	}
	if c.srv.sharing != nil {
		out["shareWith"] = map[string]any{}
	}
	if m.shared {
		// The new folder has its parent's grants (RFC 4314, 5.1.1), so whoever made it may see it.
		if err := c.srv.sharing.Inherit(m.owner.Mailbox, v.byID[parent].ID, fi.ID); err != nil && !errors.Is(err, acl.ErrTooMany) {
			return nil, nil, err
		}
		r := c.srv.sharing.Rights(c.account.Mailbox, m.owner.Mailbox, fi.ID)
		out["myRights"], out["shareWith"] = sharedRights(store.FolderSummary{FolderInfo: fi}, r), nil
		if r.Has(acl.Admin) {
			out["shareWith"] = c.shareWith(h, fi.ID)
		}
	}
	for k, def := range map[string]any{"parentId": nil, "role": nil, "sortOrder": 0, "isSubscribed": true} {
		if _, given := obj[k]; !given {
			out[k] = def
		}
	}
	return out, nil, nil
}

func (c *call) updateMailbox(m *mailAcct, id string, patch map[string]json.RawMessage) (*setError, error) {
	h := m.h
	v := m.names()
	s, ok := v.byID[id]
	if !ok {
		return &setError{Type: "notFound"}, nil
	}
	name, parent := v.name(s), v.parent(s)
	subscribed := s.Subscribed
	if m.shared {
		subscribed = true // as the shared account shows it; the owner's own is kept
	}
	share, sharing, se := c.shareWithPatch(h, s.ID, patch)
	if se != nil {
		return se, nil
	}
	if sharing && !m.on(s.ID).Has(acl.Admin) {
		return forbidden("This mailbox's sharing is not yours to change."), nil
	}
	var current map[string]any
	var bad []string
	for k, raw := range patch {
		var se *setError
		switch {
		case k == "shareWith" || strings.HasPrefix(k, "shareWith/"):
			// read above
		case strings.Contains(k, "/"):
			return &setError{Type: "invalidPatch", Description: "Mailbox properties are changed whole."}, nil
		case k == "name":
			name, se = newName(raw)
		case k == "parentId":
			parent, se = c.parentOf(v, raw)
		case k == "isSubscribed":
			if json.Unmarshal(raw, &subscribed) != nil {
				bad = append(bad, k)
			}
		case slices.Contains(mailboxProperties, k):
			// the others may be given only as they are
			if current == nil {
				cv := m.summaries()
				cv.mayShare = c.srv.sharing != nil
				current = cv.object(id)
			}
			if !sameJSON(raw, current[k]) {
				bad = append(bad, k)
			}
		default:
			bad = append(bad, k)
		}
		if se != nil {
			return se, nil
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return badProps("These properties cannot be changed.", bad...), nil
	}
	if m.shared && !subscribed {
		return badProps("isSubscribed is the owner's to set.", "isSubscribed"), nil
	}
	if full := fullName(v, parent, name); full != s.Name {
		switch {
		case s.Role == "inbox":
			return &setError{Type: "forbidden", Description: "INBOX cannot be renamed or moved."}, nil
		case m.linked != "" && linkedKept(s.FolderInfo):
			return forbidden(linkedKeptText), nil
		case parent != "" && (v.byID[parent].Name == s.Name || strings.HasPrefix(v.byID[parent].Name, s.Name+store.FolderDelimiter)):
			return badProps("A mailbox cannot move below itself.", "parentId"), nil
		case m.shared && (!m.on(s.ID).Has(acl.DeleteBox) || parent == "" || !m.on(v.byID[parent].ID).Has(acl.CreateSub)):
			return forbidden("Renaming needs mayRename here and mayCreateChild on the new parent."), nil
		}
		if f, ok := h.FolderByName(full); m.shared && ok && !m.visible(f.ID) {
			return forbidden("That name cannot be used here."), nil
		}
		if err := h.RenameFolder(s.ID, full); err != nil {
			if se := folderError(err); se != nil {
				return se, nil
			}
			return nil, err
		}
	}
	if !m.shared && subscribed != s.Subscribed {
		if err := h.Subscribe(s.ID, subscribed); err != nil {
			if se := folderError(err); se != nil {
				return se, nil
			}
			return nil, err
		}
	}
	if sharing && len(share) > 0 {
		return c.applyShare(h, s.ID, share)
	}
	return nil, nil
}

func (c *call) destroyMailbox(m *mailAcct, id string, removeEmails bool) (*setError, error) {
	h := m.h
	v := m.names()
	s, ok := v.byID[id]
	switch {
	case !ok:
		return &setError{Type: "notFound"}, nil
	case s.Role == "inbox":
		return &setError{Type: "forbidden", Description: "INBOX cannot be destroyed."}, nil
	case !m.on(s.ID).Has(acl.DeleteBox):
		return forbidden("This mailbox may not be destroyed."), nil
	case m.linked != "" && linkedKept(s.FolderInfo):
		return forbidden(linkedKeptText), nil
	case v.hasChildren(s):
		return &setError{Type: "mailboxHasChild"}, nil
	case m.linked != "" && removeEmails:
		return forbidden(linkedKeepsMailText), nil
	}
	if m.linked != "" {
		if se, err := toArchive(h, s.ID); se != nil || err != nil {
			return se, err
		}
	}
	var err error
	if removeEmails {
		err = h.DeleteFolder(s.ID)
	} else {
		err = h.DeleteEmptyFolder(s.ID)
	}
	switch {
	case err == nil:
		return nil, nil
	case errors.Is(err, store.ErrFolderNotEmpty):
		return &setError{Type: "mailboxHasEmail"}, nil
	case errors.Is(err, store.ErrNotAllowed):
		return &setError{Type: "mailboxHasChild"}, nil
	case errors.Is(err, store.ErrNoFolder):
		return &setError{Type: "notFound"}, nil
	}
	return nil, err
}

// The answers for a linked account's folders (#1155, S3b): the webmail shows them (docs/MAILSERVER.md).
const (
	linkedKeptText      = "A linked account's folders with a role, and Gmail's own, are not renamed, moved or destroyed here."
	linkedKeepsMailText = "A linked account's mailbox is destroyed keeping its mail: onDestroyRemoveEmails must be false."
)

// toArchive moves every message of a linked account's folder to its Archive, before the folder is destroyed: the
// folder's label is deleted at the other server, and nothing else (Gmail keeps the mail in All Mail).
func toArchive(h *store.Handle, folder string) (*setError, error) {
	archive := ""
	for _, f := range h.Folders() {
		if f.Role == "archive" {
			archive = f.ID
		}
	}
	msgs, err := h.Messages(folder)
	if err != nil {
		if se := folderError(err); se != nil {
			return se, nil
		}
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, nil
	}
	if archive == "" || archive == folder {
		return &setError{Type: "mailboxHasEmail", Description: "The mailbox's mail has no Archive to go to."}, nil
	}
	for _, msg := range msgs {
		if _, err := h.Move(folder, msg.UID, archive); err != nil && !errors.Is(err, store.ErrNoMessage) {
			return nil, err
		}
	}
	return nil, nil
}

func mailboxSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID             *string                               `json:"accountId"`
		IfInState             *string                               `json:"ifInState"`
		Create                map[string]map[string]json.RawMessage `json:"create"`
		Update                map[string]map[string]json.RawMessage `json:"update"`
		Destroy               []string                              `json:"destroy"`
		OnDestroyRemoveEmails bool                                  `json:"onDestroyRemoveEmails"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	m, e := c.mailAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	for cid, obj := range a.Create {
		if !validID(cid) || obj == nil {
			return nil, invalidArguments("A creation id is not an Id, or its object is null.")
		}
	}
	for _, patch := range a.Update {
		if patch == nil {
			return nil, invalidArguments("A patch is null.")
		}
	}
	old := m.state()
	if a.IfInState != nil && *a.IfInState != old {
		return nil, &methodError{Type: "stateMismatch"}
	}
	r := mailboxSetResult{created: map[string]any{}, updated: map[string]any{}, notCreated: map[string]setError{}, notUpdated: map[string]setError{}, notDestroyed: map[string]setError{}}

	// Creates, each after the one it names as its parent (RFC 8620, 5.3).
	pending := make([]string, 0, len(a.Create))
	for cid := range a.Create {
		pending = append(pending, cid)
	}
	slices.Sort(pending)
	waits := func(cid string) bool {
		var p string
		if json.Unmarshal(a.Create[cid]["parentId"], &p) != nil || !strings.HasPrefix(p, "#") {
			return false
		}
		ref := p[1:]
		_, made := r.created[ref]
		_, failed := r.notCreated[ref]
		_, inCall := a.Create[ref]
		return inCall && !made && !failed
	}
	for progress := true; progress && len(pending) > 0; {
		progress = false
		var next []string
		for _, cid := range pending {
			if waits(cid) {
				next = append(next, cid)
				continue
			}
			progress = true
			obj, se, err := c.createMailbox(m, a.Create[cid])
			switch {
			case err != nil:
				return nil, c.storeFailed(err)
			case se != nil:
				r.notCreated[cid] = *se
			default:
				r.created[cid] = obj
				c.created[cid] = obj["id"].(string)
			}
		}
		pending = next
	}
	for _, cid := range pending {
		r.notCreated[cid] = *badProps("The parents name each other.", "parentId")
	}

	updates := make([]string, 0, len(a.Update))
	for id := range a.Update {
		updates = append(updates, id)
	}
	slices.Sort(updates)
	for _, given := range updates {
		id, ok := c.resolveID(given)
		if !ok {
			r.notUpdated[given] = setError{Type: "notFound"}
			continue
		}
		se, err := c.updateMailbox(m, id, a.Update[given])
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			r.notUpdated[given] = *se
		default:
			r.updated[id] = nil
		}
	}

	for _, given := range a.Destroy {
		id, ok := c.resolveID(given)
		if !ok {
			r.notDestroyed[given] = setError{Type: "notFound"}
			continue
		}
		se, err := c.destroyMailbox(m, id, a.OnDestroyRemoveEmails)
		switch {
		case err != nil:
			return nil, c.storeFailed(err)
		case se != nil:
			r.notDestroyed[given] = *se
		default:
			r.destroyed = append(r.destroyed, id)
		}
	}
	var destroyed any
	if len(r.destroyed) > 0 {
		destroyed = r.destroyed
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": old, "newState": m.state(),
		"created": orNil(r.created), "updated": orNil(r.updated), "destroyed": destroyed,
		"notCreated": orNil(r.notCreated), "notUpdated": orNil(r.notUpdated), "notDestroyed": orNil(r.notDestroyed),
	}, nil
}
