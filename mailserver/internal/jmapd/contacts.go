package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
)

// JMAP for contacts, RFC 9610 (M7.8 of docs/MAILSERVER.md section 7, work item #463): the account's address books
// as AddressBook objects (this file) and its cards as ContactCard objects (contactcard.go), on the CardDAV
// server's storage (carddav.Direct), so a card made in a contacts program over CardDAV is one a JMAP client reads
// and changes, and the other way round.
//
//   - The capability is offered only when the daemon gives the server the address books (SetContacts: CalDAV on,
//     and its contacts storage opened); a request that names it otherwise is unknownCapability. The logins are
//     JMAP's (protocol "jmap").
//   - An AddressBook id is "b" and the address book's store id without hyphens. name is the CardDAV display name
//     (or the URL segment when there is none); description, sortOrder and isSubscribed are kept with it. isDefault
//     is the first address book of the account: onSuccessSetIsDefault moves one there. shareWith is always null
//     (no sharing yet), and myRights says the account may read, write and delete, not share.
//   - A card is in one address book (maxAddressBooksPerCard 1); changing addressBookIds moves it.
//   - The states are those of the storage's change log (carddav/changes.go): /changes tells what was created,
//     updated and destroyed since a state of the running server, by CardDAV or JMAP, and cannotCalculateChanges
//     for one from before a restart. ContactCard/queryChanges always answers cannotCalculateChanges (allowed by
//     RFC 8620, 5.6), so a client queries again.

// CapContacts is the JMAP contacts capability (RFC 9610).
const CapContacts = "urn:ietf:params:jmap:contacts"

// SetContacts gives the server the account's address books, and with them the contacts capability. Call it
// before serving.
func (s *Server) SetContacts(d *carddav.Direct) {
	s.contacts = d
	if d != nil {
		d.Storage().OnChange(s.hub.signal)
	}
}

// contactsCapability is the account's contacts capability (RFC 9610, 1.3).
func (s *Server) contactsCapability() map[string]any {
	return map[string]any{"maxAddressBooksPerCard": 1, "mayCreateAddressBook": true}
}

var addressBookProperties = []string{"id", "name", "description", "sortOrder", "isDefault", "isSubscribed", "shareWith", "myRights"}

func addressBookID(storeID string) string { return "b" + strings.ReplaceAll(storeID, "-", "") }

// contacts checks the accountId and gives the address books.
func (c *call) contacts(acct *string) (*carddav.Direct, *methodError) {
	switch {
	case acct == nil:
		return nil, invalidArguments("accountId is required.")
	case *acct != accountID(c.account.Mailbox):
		return nil, &methodError{Type: "accountNotFound"}
	case c.srv.contacts == nil:
		return nil, &methodError{Type: "serverFail", Description: "The address books are not available."}
	}
	return c.srv.contacts, nil
}

func (c *call) snapshot(d *carddav.Direct) (*carddav.Snapshot, *methodError) {
	snap, err := d.Snapshot(c.account.Mailbox)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	return snap, nil
}

// bookByID finds a snapshot's address book by its AddressBook id (or a creation reference).
func (c *call) bookByID(snap *carddav.Snapshot, id string) *carddav.BookEntry {
	real, ok := c.resolveID(id)
	if !ok {
		return nil
	}
	for i := range snap.Books {
		if addressBookID(snap.Books[i].ID) == real {
			return &snap.Books[i]
		}
	}
	return nil
}

func addressBookObject(b *carddav.BookEntry) map[string]any {
	name := b.DisplayName
	if name == "" {
		name = b.Name
	}
	var desc any
	if b.Description != "" {
		desc = b.Description
	}
	return map[string]any{
		"id": addressBookID(b.ID), "name": name, "description": desc, "sortOrder": b.SortOrder, "isDefault": b.Default,
		"isSubscribed": b.Subscribed, "shareWith": nil,
		"myRights": map[string]bool{"mayRead": true, "mayWrite": true, "mayShare": false, "mayDelete": true},
	}
}

// --- AddressBook/get (RFC 9610, 2.1) ---

func addressBookGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	d, e := c.contacts(a.AccountID)
	if e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, addressBookProperties, "AddressBook")
	if e != nil {
		return nil, e
	}
	snap, e := c.snapshot(d)
	if e != nil {
		return nil, e
	}
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		for _, b := range snap.Books {
			ids = append(ids, addressBookID(b.ID))
		}
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet address books."}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		b := c.bookByID(snap, id)
		if b == nil {
			notFound = append(notFound, id)
			continue
		}
		obj, out := addressBookObject(b), map[string]any{}
		for _, p := range props {
			out[p] = obj[p]
		}
		list = append(list, out)
	}
	return map[string]any{"accountId": *a.AccountID, "state": snap.BookState, "list": list, "notFound": notFound}, nil
}

// --- AddressBook/changes (RFC 9610, 2.2) ---

func addressBookChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return contactChanges(c, args, false)
}

// contactChanges answers AddressBook/changes and ContactCard/changes from the storage's change log.
func contactChanges(c *call, args map[string]json.RawMessage, cards bool) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	d, e := c.contacts(a.AccountID)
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
	get := d.Storage().BookChanges
	if cards {
		get = d.Storage().CardChanges
	}
	ch, err := get(c.account.Mailbox, *a.SinceState, limit)
	if errors.Is(err, carddav.ErrStateUnknown) {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	} else if err != nil {
		return nil, c.storeFailed(err)
	}
	ids := func(list []string) []string {
		if cards {
			return list
		}
		out := make([]string, len(list))
		for i, id := range list {
			out[i] = addressBookID(id)
		}
		return out
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": ch.NewState, "hasMoreChanges": ch.HasMore,
		"created": ids(ch.Created), "updated": ids(ch.Updated), "destroyed": ids(ch.Destroyed),
	}, nil
}

// --- AddressBook/set (RFC 9610, 2.3) ---

// bookProps reads an AddressBook's writable properties from a create or an update; creating requires a name.
func bookProps(obj map[string]json.RawMessage, creating bool) (carddav.BookProps, *setError) {
	var p carddav.BookProps
	for key, raw := range obj {
		switch key {
		case "name":
			var s string
			if json.Unmarshal(raw, &s) != nil || s == "" {
				return p, badProps("name is a string that is not empty.", "name")
			}
			p.DisplayName = &s
		case "description":
			var s *string
			if json.Unmarshal(raw, &s) != nil {
				return p, badProps("description is a string or null.", "description")
			}
			empty := ""
			if s == nil {
				s = &empty
			}
			p.Description = s
		case "sortOrder":
			var n uint32
			if json.Unmarshal(raw, &n) != nil {
				return p, badProps("sortOrder is an unsigned integer.", "sortOrder")
			}
			p.SortOrder = &n
		case "isSubscribed":
			var b bool
			if json.Unmarshal(raw, &b) != nil {
				return p, badProps("isSubscribed is a boolean.", "isSubscribed")
			}
			p.Subscribed = &b
		case "shareWith":
			if string(raw) != "null" && string(raw) != "{}" {
				return p, &setError{Type: "forbidden", Description: "Address books are not shared yet.", Properties: []string{"shareWith"}}
			}
		case "id", "isDefault", "myRights":
			return p, badProps(key+" is set by the server.", key)
		default:
			return p, badProps("AddressBook has no property "+printable(key, 100)+".", printable(key, 100))
		}
	}
	if creating && p.DisplayName == nil {
		return p, badProps("name is required.", "name")
	}
	return p, nil
}

func bookSetError(c *call, err error, props ...string) *setError {
	switch {
	case errors.Is(err, carddav.ErrNotFound):
		return &setError{Type: "notFound"}
	case errors.Is(err, carddav.ErrTooManyBooks):
		return &setError{Type: "overQuota", Description: "The account has as many address books as it may."}
	case errors.Is(err, carddav.ErrBadProperty):
		return badProps("The name or description is too long or holds a control character.", props...)
	case errors.Is(err, carddav.ErrBookHasContents):
		return &setError{Type: "addressBookHasContents", Description: "The address book holds cards; destroy them, or set onDestroyRemoveContents."}
	}
	c.storeFailed(err)
	return &setError{Type: "serverFail"}
}

func addressBookSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID               *string                               `json:"accountId"`
		IfInState               *string                               `json:"ifInState"`
		Create                  map[string]map[string]json.RawMessage `json:"create"`
		Update                  map[string]map[string]json.RawMessage `json:"update"`
		Destroy                 []string                              `json:"destroy"`
		OnDestroyRemoveContents bool                                  `json:"onDestroyRemoveContents"`
		OnSuccessSetIsDefault   *string                               `json:"onSuccessSetIsDefault"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	d, e := c.contacts(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	mb := c.account.Mailbox
	oldState, _ := d.Storage().States(mb)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}
	for _, cid := range sortedKeys(a.Create) {
		if !validID(cid) {
			notCreated[cid] = badProps("The creation id is not an Id.")
			continue
		}
		p, se := bookProps(a.Create[cid], true)
		if se != nil {
			notCreated[cid] = se
			continue
		}
		b, err := d.CreateBook(mb, p)
		if err != nil {
			notCreated[cid] = bookSetError(c, err, "name", "description")
			continue
		}
		id := addressBookID(b.ID)
		c.created[cid] = id
		obj := addressBookObject(&b)
		out := map[string]any{"id": id, "isDefault": obj["isDefault"], "myRights": obj["myRights"], "shareWith": nil}
		for _, k := range []string{"description", "sortOrder", "isSubscribed"} {
			if _, given := a.Create[cid][k]; !given {
				out[k] = obj[k]
			}
		}
		created[cid] = out
	}
	snap, e := c.snapshot(d)
	if e != nil {
		return nil, e
	}
	for _, id := range sortedKeys(a.Update) {
		b := c.bookByID(snap, id)
		if b == nil {
			notUpdated[id] = &setError{Type: "notFound"}
			continue
		}
		p, se := bookProps(a.Update[id], false)
		if se != nil {
			notUpdated[id] = se
			continue
		}
		if err := d.UpdateBook(mb, b.ID, p); err != nil {
			notUpdated[id] = bookSetError(c, err, "name", "description")
			continue
		}
		updated[id] = nil
	}
	for _, id := range a.Destroy {
		b := c.bookByID(snap, id)
		if b == nil {
			notDestroyed[id] = &setError{Type: "notFound"}
			continue
		}
		if err := d.DestroyBook(mb, b.ID, a.OnDestroyRemoveContents); err != nil {
			notDestroyed[id] = bookSetError(c, err)
			continue
		}
		destroyed = append(destroyed, id)
	}
	if a.OnSuccessSetIsDefault != nil && len(notCreated)+len(notUpdated)+len(notDestroyed) == 0 {
		snap, e := c.snapshot(d)
		if e != nil {
			return nil, e
		}
		if b := c.bookByID(snap, *a.OnSuccessSetIsDefault); b != nil {
			if err := d.SetDefaultBook(mb, b.ID); err != nil {
				return nil, c.storeFailed(err)
			}
		}
	}
	newState, _ := d.Storage().States(mb)
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orEmpty(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
