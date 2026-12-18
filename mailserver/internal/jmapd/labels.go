// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/labels"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The label list (work item #1197, slice S0 of the labels plan): Label/get and /set under
// urn:mailkern:params:jmap:labels. A Label is a name, a colour and an order the webmail shows; the mail carries its
// keyword, "label/<id>", set and removed with Email/set as any keyword (package labels).
//
//   - Properties: id and keyword (server-set, immutable), name (CheckName's rules, unique without case), color (one
//     of labels.Palette, default "gray") and sortOrder (an unsigned integer, default 0). /get lists the labels by
//     sortOrder, then name. The capability object names the palette and the limits.
//   - Kept in the mailbox's "labels" setting, so it is backed up and restored with it; no database change. The state
//     is the setting's change counter: one /set that changes anything moves it by one. ifInState is honoured. There
//     is no /changes: the list is small; get it again when the state moves. Push: "Label".
//   - Limits: labels.MaxLabels labels (overQuota), a name of labels.MaxName characters, and the document's
//     labels.MaxDocument bytes (tooLarge). A name another label has is alreadyExists, with its id.
//   - Destroying a label takes it off the list only: the keyword stays on the mail that has it until a client
//     removes it with Email/set.
//   - The accounts: the session's own, and a mailbox shared with it (shared.go), whose list is that mailbox's own.
//     A shared account's list may be read by every session that sees the account; changing it needs the right that
//     lets the session set a keyword ("w") on at least one of its folders, else each change is forbidden. A linked
//     account's mail (linkedmail.go) has no list of its own: accountNotFound.
//   - Each change is logged ("jmap labels updated", with the account, the owner, the tenant and how many labels were
//     made, changed and removed; never a name).

// CapLabels is the label list's capability.
const CapLabels = "urn:mailkern:params:jmap:labels"

var labelProperties = []string{"id", "keyword", "name", "color", "sortOrder"}

// labelsCapability is the account capability: the palette, the limits, the keywords' prefix, and whether the
// session may change the account's list.
func labelsCapability(mayChange bool) map[string]any {
	return map[string]any{"palette": labels.Palette, "maxLabels": labels.MaxLabels, "maxNameLength": labels.MaxName,
		"keywordPrefix": labels.KeywordPrefix, "mayChange": mayChange}
}

func labelState(l labels.List) string { return strconv.FormatUint(l.Seq, 10) }

func (s *Server) loadLabels(mb store.Mailbox) (labels.List, error) {
	if s.store == nil {
		return labels.List{Version: 1}, nil
	}
	return labels.Load(s.store, mb)
}

// labelStateOf is a mailbox's Label state now, for push; "" when the setting cannot be read.
func (s *Server) labelStateOf(mb store.Mailbox) string {
	l, err := s.loadLabels(mb)
	if err != nil {
		return ""
	}
	return labelState(l)
}

// labelAcct is the account a Label method works on.
type labelAcct struct {
	mb       store.Mailbox
	owner    string // the mailbox's address, for the log
	mayWrite bool
}

// labelAccount checks a Label method's accountId: the session's own mailbox, or one shared with it.
func (c *call) labelAccount(acct *string) (*labelAcct, *methodError) {
	if acct == nil {
		return nil, invalidArguments("accountId is required.")
	}
	if c.srv.store == nil {
		return nil, &methodError{Type: "serverFail", Description: "The mail store is not available."}
	}
	if *acct == accountID(c.account.Mailbox) {
		return &labelAcct{mb: c.account.Mailbox, owner: c.account.Address, mayWrite: true}, nil
	}
	m := c.srv.sharedAccount(c.account, *acct)
	if m == nil || m.linked != "" || !m.shared {
		return nil, &methodError{Type: "accountNotFound"}
	}
	return &labelAcct{mb: m.owner.Mailbox, owner: m.owner.Address, mayWrite: m.mayAny(acl.Write)}, nil
}

func labelObject(l labels.Label) map[string]any {
	return map[string]any{"id": l.ID, "keyword": l.Keyword(), "name": l.Name, "color": l.Color, "sortOrder": l.SortOrder}
}

func labelGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	la, e := c.labelAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, labelProperties, "Label")
	if e != nil {
		return nil, e
	}
	l, err := c.srv.loadLabels(la.mb)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	list, notFound := []map[string]any{}, []string{}
	if a.IDs == nil {
		for _, x := range l.Sorted() {
			list = append(list, only(labelObject(x), props))
		}
	} else {
		if len(*a.IDs) > c.srv.cfg.MaxObjectsInGet {
			return nil, &methodError{Type: "requestTooLarge"}
		}
		seen := map[string]bool{}
		for _, id := range *a.IDs {
			if seen[id] {
				continue
			}
			seen[id] = true
			real, _ := c.resolveID(id)
			if x, ok := l.ByID(real); ok {
				list = append(list, only(labelObject(x), props))
			} else {
				notFound = append(notFound, id)
			}
		}
	}
	return map[string]any{"accountId": *a.AccountID, "state": labelState(l), "list": list, "notFound": notFound}, nil
}

func labelSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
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
	la, e := c.labelAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	c.srv.labelsMu.Lock()
	defer c.srv.labelsMu.Unlock()
	l, err := c.srv.loadLabels(la.mb)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	oldState := labelState(l)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, updated, destroyed := map[string]any{}, map[string]any{}, []string{}
	notCreated, notUpdated, notDestroyed := map[string]setError{}, map[string]setError{}, map[string]setError{}
	noRight := forbidden("Changing the labels of this account needs the right to set keywords (\"w\") on one of its folders.")

	// fits is whether the list with one change is still under the size limit
	fits := func(next labels.List) bool {
		_, err := labels.Encode(next)
		return !errors.Is(err, labels.ErrTooLarge)
	}
	for _, cid := range sortedKeys(a.Create) {
		if !la.mayWrite {
			notCreated[cid] = *noRight
			continue
		}
		if len(l.Labels) >= labels.MaxLabels {
			notCreated[cid] = setError{Type: "overQuota", Description: "An account has at most " + strconv.Itoa(labels.MaxLabels) + " labels."}
			continue
		}
		x, se := patchLabel(l, labels.Label{Color: labels.DefaultColor}, a.Create[cid], true)
		if se != nil {
			notCreated[cid] = *se
			continue
		}
		id, err := l.NewID()
		if err != nil {
			return nil, c.storeFailed(err)
		}
		x.ID = id
		next := l
		next.Labels = append(append([]labels.Label{}, l.Labels...), x)
		if !fits(next) {
			notCreated[cid] = setError{Type: "tooLarge", Description: "The label list would be over " + strconv.Itoa(labels.MaxDocument) + " bytes."}
			continue
		}
		l = next
		c.created[cid] = id
		created[cid] = labelObject(x)
	}
	for _, id := range sortedKeys(a.Update) {
		real, ok := c.resolveID(id)
		cur, there := l.ByID(real)
		if !ok || !there {
			notUpdated[id] = setError{Type: "notFound"}
			continue
		}
		if !la.mayWrite {
			notUpdated[id] = *noRight
			continue
		}
		x, se := patchLabel(l, cur, a.Update[id], false)
		if se != nil {
			notUpdated[id] = *se
			continue
		}
		next := l
		next.Labels = append([]labels.Label{}, l.Labels...)
		for i := range next.Labels {
			if next.Labels[i].ID == real {
				next.Labels[i] = x
			}
		}
		if !fits(next) {
			notUpdated[id] = setError{Type: "tooLarge", Description: "The label list would be over " + strconv.Itoa(labels.MaxDocument) + " bytes."}
			continue
		}
		l = next
		updated[id] = nil
	}
	for _, id := range a.Destroy {
		real, ok := c.resolveID(id)
		if _, there := l.ByID(real); !ok || !there {
			notDestroyed[id] = setError{Type: "notFound"}
			continue
		}
		if !la.mayWrite {
			notDestroyed[id] = *noRight
			continue
		}
		next := l
		next.Labels = nil
		for _, x := range l.Labels {
			if x.ID != real {
				next.Labels = append(next.Labels, x)
			}
		}
		l = next
		destroyed = append(destroyed, id)
	}
	newState := oldState
	if len(created)+len(updated)+len(destroyed) > 0 {
		l.Seq++
		if err := labels.Save(c.srv.store, la.mb, l); err != nil {
			return nil, c.storeFailed(err)
		}
		newState = labelState(l)
		c.srv.log.Info("jmap labels updated", "account", c.account.Address, "owner", la.owner, "tenant", c.account.Tenant,
			"created", len(created), "updated", len(updated), "destroyed", len(destroyed))
		c.srv.hub.signal(la.mb)
	}
	return map[string]any{"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orNilSlice(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed)}, nil
}

func orNilSlice(s []string) any {
	if len(s) == 0 {
		return nil
	}
	return s
}

// patchLabel applies a create's properties or an update's patch to cur. One refused property refuses the whole
// change.
func patchLabel(l labels.List, cur labels.Label, patch map[string]json.RawMessage, create bool) (labels.Label, *setError) {
	next := cur
	var bad []string
	named := false
	for _, k := range sortedKeys(patch) {
		raw := patch[k]
		if strings.TrimSpace(string(raw)) == "null" && k != "id" && k != "keyword" {
			return cur, badProps(k+" is not null.", k)
		}
		switch k {
		case "id":
			if create || !sameJSON(raw, cur.ID) {
				bad = append(bad, k)
			}
		case "keyword":
			if create || !sameJSON(raw, cur.Keyword()) {
				bad = append(bad, k)
			}
		case "name":
			var v string
			if json.Unmarshal(raw, &v) != nil {
				return cur, badProps("name is a string.", k)
			}
			if why := labels.CheckName(v); why != "" {
				return cur, badProps(why, k)
			}
			next.Name, named = v, true
		case "color":
			var v string
			if json.Unmarshal(raw, &v) != nil || !labels.ValidColor(v) {
				return cur, badProps("color is one of "+strings.Join(labels.Palette, ", ")+".", k)
			}
			next.Color = v
		case "sortOrder":
			var v uint32
			if json.Unmarshal(raw, &v) != nil {
				return cur, badProps("sortOrder is an unsigned integer.", k)
			}
			next.SortOrder = v
		default:
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		return cur, badProps("A Label has name, color and sortOrder; id and keyword are the server's.", bad...)
	}
	if create && !named {
		return cur, badProps("A Label needs a name.", "name")
	}
	if named {
		if other := l.NameTaken(next.Name, cur.ID); other != "" {
			return cur, &setError{Type: "alreadyExists", Description: "Another label has this name.", Properties: []string{"name"}, ExistingID: other}
		}
	}
	return next, nil
}
