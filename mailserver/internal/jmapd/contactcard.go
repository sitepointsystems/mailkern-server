package jmapd

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jscontact"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// ContactCard methods (RFC 9610, 3): the account's cards as JSContact Card objects (RFC 9553), converted from and
// to the stored vCards by package jscontact (RFC 9555).
//
//   - A ContactCard id is the card's id in the storage: drawn when the card is made (over JMAP or CardDAV) and kept
//     when it is replaced or moved, so it never changes while the card exists.
//   - A card a JMAP client makes is stored as vCard 4.0; one it changes stays in the version it was stored in, so
//     a contacts program that wrote 3.0 still reads it. A card with no uid gets "urn:uuid:" and a UUID; uid cannot
//     be changed, and two cards of one address book cannot have the same.
//   - created is set when a card is made and updated whenever it is changed over JMAP, unless the client gives them.
//   - What vCard cannot hold is left out (package jscontact), and /set's created and updated tell the client each
//     property that the server set or changed from what it gave (RFC 8620, 5.3).
//   - Media are data: or other URIs; blobId is not taken yet.
//   - ContactCard/query filters by every condition of RFC 9610 section 3.3 and sorts by created, updated,
//     name/given, name/surname and name/surname2. A query that needs the cards' contents reads them, at most
//     maxQueryBytes in all.

// Limits of the ContactCard methods.
const (
	// maxGetBytes is the most bytes of cards one ContactCard/get reads; more is requestTooLarge.
	maxGetBytes = 64 << 20
	// maxQueryBytes is the most bytes of cards one ContactCard/query reads to filter or sort by their contents.
	maxQueryBytes = 256 << 20
	// maxFilterDepth and maxCardConditions bound a query's filter.
	maxFilterDepth    = 10
	maxCardConditions = 256
	// maxQueryText is the longest text a condition looks for.
	maxQueryText = 1024
	// maxCachedFields is how many cards' query fields are kept between queries.
	maxCachedFields = 50_000
)

var contactSorts = []string{"created", "updated", "name/given", "name/surname", "name/surname2"}

// readCard reads a card of a snapshot as a ContactCard object.
func (c *call) readCard(d *carddav.Direct, e *carddav.CardEntry) (map[string]any, error) {
	raw, err := d.Read(c.account.Mailbox, e)
	if err != nil {
		return nil, err
	}
	vc, err := vcard.Parse(raw)
	if err != nil {
		return nil, err
	}
	obj := jscontact.FromVCard(vc)
	obj["id"] = e.ID
	obj["addressBookIds"] = map[string]any{addressBookID(e.Book): true}
	return obj, nil
}

// --- ContactCard/get (RFC 9610, 3.1) ---

func contactCardGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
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
	if a.Properties != nil {
		for _, p := range *a.Properties {
			if p == "" || len(p) > maxIDLen {
				return nil, invalidArguments("A property name is empty or too long.")
			}
		}
	}
	snap, e := c.snapshot(d)
	if e != nil {
		return nil, e
	}
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		for _, card := range snap.Cards {
			ids = append(ids, card.ID)
		}
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet cards; ask for them by id, in parts."}
	}
	var size int64
	for _, id := range ids {
		if real, ok := c.resolveID(id); ok {
			if card := snap.Card(real); card != nil {
				size += card.Size
			}
		}
	}
	if size > maxGetBytes {
		return nil, &methodError{Type: "requestTooLarge", Description: "The cards asked for are too large together; ask for fewer at once."}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, ok := c.resolveID(id)
		card := snap.Card(real)
		if !ok || card == nil {
			notFound = append(notFound, id)
			continue
		}
		obj, err := c.readCard(d, card)
		if errors.Is(err, carddav.ErrNotFound) {
			notFound = append(notFound, id) // changed or removed since the snapshot
			continue
		} else if err != nil {
			return nil, c.storeFailed(err)
		}
		if a.Properties != nil {
			out := map[string]any{"id": obj["id"]}
			for _, p := range *a.Properties {
				if v, ok := obj[p]; ok {
					out[p] = v
				}
			}
			obj = out
		}
		list = append(list, obj)
	}
	return map[string]any{"accountId": *a.AccountID, "state": snap.CardState, "list": list, "notFound": notFound}, nil
}

// --- ContactCard/changes (RFC 9610, 3.2) ---

func contactCardChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return contactChanges(c, args, true)
}

// --- ContactCard/query (RFC 9610, 3.3) ---

// cardFields are what the filter conditions and sorts read of a card's contents, lower case for the text
// conditions.
type cardFields struct {
	kind                     string
	members                  []string
	created, updated         string // UTCDateTime, "" when the card has none
	given, surname, surname2 string // for sorting: the first of each, as written
	text                     map[string][]string
}

// fieldsCache keeps cards' fields by ETag between queries.
type fieldsCache struct {
	mu sync.Mutex
	m  map[string]*cardFields
}

func (f *fieldsCache) get(etag string) *cardFields {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m[etag]
}

func (f *fieldsCache) put(etag string, v *cardFields) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil || len(f.m) >= maxCachedFields {
		f.m = map[string]*cardFields{}
	}
	f.m[etag] = v
}

// fieldsOf reads what the conditions look at from a ContactCard object.
func fieldsOf(obj map[string]any) *cardFields {
	f := &cardFields{kind: "individual", text: map[string][]string{}}
	if k, ok := obj["kind"].(string); ok {
		f.kind = k
	}
	if m, ok := obj["members"].(map[string]any); ok {
		for k := range m {
			f.members = append(f.members, k)
		}
	}
	f.created, _ = obj["created"].(string)
	f.updated, _ = obj["updated"].(string)
	add := func(cond, s string) {
		if s != "" {
			f.text[cond] = append(f.text[cond], strings.ToLower(s))
		}
	}
	if n, ok := obj["name"].(map[string]any); ok {
		if s, ok := n["full"].(string); ok {
			add("name", s)
		}
		comps, _ := n["components"].([]any)
		for _, x := range comps {
			comp, _ := x.(map[string]any)
			kind, _ := comp["kind"].(string)
			value, _ := comp["value"].(string)
			add("name", value)
			switch kind {
			case "given", "surname", "surname2":
				add("name/"+kind, value)
				first := map[string]*string{"given": &f.given, "surname": &f.surname, "surname2": &f.surname2}[kind]
				if *first == "" {
					*first = value
				}
			}
		}
	}
	each := func(prop string, fn func(map[string]any)) {
		m, _ := obj[prop].(map[string]any)
		for _, x := range m {
			if e, ok := x.(map[string]any); ok {
				fn(e)
			}
		}
	}
	strOf := func(e map[string]any, k string) string { s, _ := e[k].(string); return s }
	each("nicknames", func(e map[string]any) { add("nickname", strOf(e, "name")) })
	each("organizations", func(e map[string]any) {
		add("organization", strOf(e, "name"))
		units, _ := e["units"].([]any)
		for _, u := range units {
			if um, ok := u.(map[string]any); ok {
				add("organization", strOf(um, "name"))
			}
		}
	})
	each("emails", func(e map[string]any) { add("email", strOf(e, "address")) })
	each("phones", func(e map[string]any) { add("phone", strOf(e, "number")) })
	each("onlineServices", func(e map[string]any) {
		for _, k := range []string{"service", "uri", "user"} {
			add("onlineService", strOf(e, k))
		}
	})
	each("addresses", func(e map[string]any) {
		for _, k := range []string{"full", "countryCode"} {
			add("address", strOf(e, k))
		}
		comps, _ := e["components"].([]any)
		for _, x := range comps {
			if cm, ok := x.(map[string]any); ok {
				add("address", strOf(cm, "value"))
			}
		}
	})
	each("notes", func(e map[string]any) { add("note", strOf(e, "note")) })
	each("titles", func(e map[string]any) { add("text", strOf(e, "name")) })
	if k, ok := obj["keywords"].(map[string]any); ok {
		for s := range k {
			add("text", s)
		}
	}
	for _, cond := range []string{"name", "nickname", "organization", "email", "phone", "onlineService", "address", "note"} {
		f.text["text"] = append(f.text["text"], f.text[cond]...)
	}
	return f
}

// cardFilter is a FilterOperator or a FilterCondition of ContactCard/query.
type cardFilter struct {
	operator   string
	conditions []*cardFilter

	inAddressBook               *string // a store id; "" names none
	uid, hasMember, kind        *string
	createdBefore, createdAfter *time.Time
	updatedBefore, updatedAfter *time.Time
	text                        map[string]string // condition name to the lower-case text
}

// textConditions are the conditions that look for text in the card.
var textConditions = []string{"text", "name", "name/given", "name/surname", "name/surname2", "nickname", "organization", "email", "phone", "onlineService", "address", "note"}

func (c *call) parseCardFilter(raw json.RawMessage, snap *carddav.Snapshot, depth int, count *int) (*cardFilter, *methodError) {
	if *count++; depth > maxFilterDepth || *count > maxCardConditions {
		return nil, &methodError{Type: "unsupportedFilter", Description: "The filter nests too deep or has too many conditions."}
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, invalidArguments("A filter is not an object.")
	}
	f := &cardFilter{}
	if op, ok := m["operator"]; ok {
		if json.Unmarshal(op, &f.operator) != nil || f.operator != "AND" && f.operator != "OR" && f.operator != "NOT" || len(m) != 2 {
			return nil, invalidArguments("A FilterOperator has an operator AND, OR or NOT and conditions.")
		}
		var conds []json.RawMessage
		if json.Unmarshal(m["conditions"], &conds) != nil {
			return nil, invalidArguments("conditions is a list of filters.")
		}
		for _, raw := range conds {
			sub, e := c.parseCardFilter(raw, snap, depth+1, count)
			if e != nil {
				return nil, e
			}
			f.conditions = append(f.conditions, sub)
		}
		return f, nil
	}
	f.text = map[string]string{}
	for key, v := range m {
		var s string
		if json.Unmarshal(v, &s) != nil {
			return nil, &methodError{Type: "unsupportedFilter", Description: "The condition " + printable(key, 100) + " is not a string or is not known."}
		}
		switch {
		case key == "inAddressBook":
			id := ""
			if b := c.bookByID(snap, s); b != nil {
				id = b.ID
			}
			f.inAddressBook = &id
		case key == "uid":
			f.uid = &s
		case key == "hasMember":
			f.hasMember = &s
		case key == "kind":
			f.kind = &s
		case key == "createdBefore" || key == "createdAfter" || key == "updatedBefore" || key == "updatedAfter":
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return nil, invalidArguments(key + " is not a UTCDate.")
			}
			*map[string]**time.Time{"createdBefore": &f.createdBefore, "createdAfter": &f.createdAfter, "updatedBefore": &f.updatedBefore, "updatedAfter": &f.updatedAfter}[key] = &t
		case slices.Contains(textConditions, key):
			if len(s) > maxQueryText {
				return nil, &methodError{Type: "unsupportedFilter", Description: "The text of " + key + " is too long."}
			}
			f.text[key] = strings.ToLower(s)
		default:
			return nil, &methodError{Type: "unsupportedFilter", Description: "The condition " + printable(key, 100) + " is not known."}
		}
	}
	return f, nil
}

// needsContents reports whether the filter reads the cards' contents (not only the index).
func (f *cardFilter) needsContents() bool {
	if f == nil {
		return false
	}
	if f.operator != "" {
		return slices.ContainsFunc(f.conditions, (*cardFilter).needsContents)
	}
	return f.hasMember != nil || f.kind != nil || f.createdBefore != nil || f.createdAfter != nil || f.updatedBefore != nil || f.updatedAfter != nil || len(f.text) > 0
}

func (f *cardFilter) match(e *carddav.CardEntry, fields *cardFields) bool {
	switch f.operator {
	case "AND":
		for _, s := range f.conditions {
			if !s.match(e, fields) {
				return false
			}
		}
		return true
	case "OR":
		for _, s := range f.conditions {
			if s.match(e, fields) {
				return true
			}
		}
		return false
	case "NOT":
		for _, s := range f.conditions {
			if s.match(e, fields) {
				return false
			}
		}
		return true
	}
	if f.inAddressBook != nil && e.Book != *f.inAddressBook || f.uid != nil && e.UID != *f.uid {
		return false
	}
	if fields == nil {
		return true
	}
	if f.hasMember != nil && !slices.Contains(fields.members, *f.hasMember) || f.kind != nil && fields.kind != *f.kind {
		return false
	}
	updated := fields.updated
	if updated == "" {
		updated = time.Unix(e.Modified, 0).UTC().Format(time.RFC3339)
	}
	for _, t := range []struct {
		at     *time.Time
		value  string
		before bool
	}{{f.createdBefore, fields.created, true}, {f.createdAfter, fields.created, false}, {f.updatedBefore, updated, true}, {f.updatedAfter, updated, false}} {
		if t.at == nil {
			continue
		}
		v, err := time.Parse(time.RFC3339, t.value)
		if err != nil || t.before && !v.Before(*t.at) || !t.before && v.Before(*t.at) {
			return false
		}
	}
	for cond, want := range f.text {
		if !slices.ContainsFunc(fields.text[cond], func(s string) bool { return strings.Contains(s, want) }) {
			return false
		}
	}
	return true
}

func contactCardQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string          `json:"accountId"`
		Filter         *json.RawMessage `json:"filter"`
		Sort           *[]comparator    `json:"sort"`
		Position       int64            `json:"position"`
		Anchor         *string          `json:"anchor"`
		AnchorOffset   int64            `json:"anchorOffset"`
		Limit          *int64           `json:"limit"`
		CalculateTotal bool             `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	d, e := c.contacts(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	var sorts []comparator
	if a.Sort != nil {
		sorts = *a.Sort
	}
	for _, s := range sorts {
		if !slices.Contains(contactSorts, s.Property) || s.Collation != nil && !slices.Contains([]string{"i;unicode-casemap", "i;ascii-casemap", "i;octet"}, *s.Collation) {
			return nil, &methodError{Type: "unsupportedSort", Description: "ContactCard sorts by created, updated, name/given, name/surname or name/surname2."}
		}
	}
	snap, e := c.snapshot(d)
	if e != nil {
		return nil, e
	}
	var filter *cardFilter
	if a.Filter != nil && string(*a.Filter) != "null" {
		n := 0
		if filter, e = c.parseCardFilter(*a.Filter, snap, 0, &n); e != nil {
			return nil, e
		}
	}
	contents := filter.needsContents() || len(sorts) > 0
	fields := map[string]*cardFields{}
	if contents {
		var size int64
		for _, card := range snap.Cards {
			size += card.Size
		}
		if size > maxQueryBytes {
			return nil, &methodError{Type: "unsupportedFilter", Description: "The account's cards are too many to filter or sort by their contents."}
		}
		for i := range snap.Cards {
			card := &snap.Cards[i]
			if filter != nil && !filter.match(card, nil) && !filter.needsContents() {
				continue
			}
			f := c.srv.fields.get(card.ETag)
			if f == nil {
				obj, err := c.readCard(d, card)
				if errors.Is(err, carddav.ErrNotFound) {
					continue
				} else if err != nil {
					return nil, c.storeFailed(err)
				}
				f = fieldsOf(obj)
				c.srv.fields.put(card.ETag, f)
			}
			fields[card.ID] = f
		}
	}
	var result []*carddav.CardEntry
	for i := range snap.Cards {
		card := &snap.Cards[i]
		f := fields[card.ID]
		if contents && f == nil {
			continue
		}
		if filter == nil || filter.match(card, f) {
			result = append(result, card)
		}
	}
	key := func(e *carddav.CardEntry, prop string) string {
		f := fields[e.ID]
		switch prop {
		case "created":
			return f.created
		case "updated":
			if f.updated == "" {
				return time.Unix(e.Modified, 0).UTC().Format(time.RFC3339)
			}
			return f.updated
		case "name/given":
			return f.given
		case "name/surname":
			return f.surname
		}
		return f.surname2
	}
	slices.SortStableFunc(result, func(x, y *carddav.CardEntry) int {
		for _, s := range sorts {
			kx, ky := key(x, s.Property), key(y, s.Property)
			if s.Collation == nil || *s.Collation != "i;octet" {
				kx, ky = strings.ToLower(kx), strings.ToLower(ky)
			}
			r := strings.Compare(kx, ky)
			if s.IsAscending != nil && !*s.IsAscending {
				r = -r
			}
			if r != 0 {
				return r
			}
		}
		return strings.Compare(x.ID, y.ID)
	})
	total := int64(len(result))
	start := a.Position
	if a.Anchor != nil {
		real, _ := c.resolveID(*a.Anchor)
		i := slices.IndexFunc(result, func(e *carddav.CardEntry) bool { return e.ID == real })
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
	ids := make([]string, 0, end-start)
	for _, e := range result[start:end] {
		ids = append(ids, e.ID)
	}
	out := map[string]any{
		"accountId": *a.AccountID, "queryState": snap.CardState, "canCalculateChanges": false,
		"position": start, "ids": ids,
	}
	if a.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

// --- ContactCard/queryChanges (RFC 9610, 3.4) ---

func contactCardQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string          `json:"accountId"`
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
	if _, e := c.contacts(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query the cards again."}
}

// --- ContactCard/set (RFC 9610, 3.5) ---

// decodeJSON reads a JSON object with its numbers as written.
func decodeJSON(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

// cardBook reads addressBookIds: exactly one address book of the account, by its id or a creation reference.
func (c *call) cardBook(snap *carddav.Snapshot, v any) (*carddav.BookEntry, *setError) {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, badProps("addressBookIds names the address book the card is in.", "addressBookIds")
	}
	if len(m) > 1 {
		return nil, badProps("A card is in one address book (maxAddressBooksPerCard 1).", "addressBookIds")
	}
	for id, t := range m {
		if b, ok := t.(bool); !ok || !b {
			return nil, badProps("addressBookIds holds true for each address book.", "addressBookIds")
		}
		if book := c.bookByID(snap, id); book != nil {
			return book, nil
		}
	}
	return nil, badProps("addressBookIds names an address book the account does not have.", "addressBookIds")
}

// cardData writes a ContactCard object (without id and addressBookIds) as a vCard of version.
func cardData(obj map[string]any, version string) ([]byte, *setError) {
	vc, err := jscontact.ToVCard(obj, version)
	var inv *jscontact.Invalid
	if errors.As(err, &inv) {
		return nil, badProps("The property "+inv.Path+" is not valid: "+inv.Reason+".", topProperty(inv.Path))
	} else if err != nil {
		return nil, badProps("The card cannot be written as a vCard.")
	}
	data, err := vc.Encode()
	if err != nil {
		return nil, badProps("The card holds a value a vCard cannot carry: a control character, or a name or group that is not a token.")
	}
	return data, nil
}

// topProperty is the first segment of a JSON pointer (without its leading slash), as SetError properties name it.
func topProperty(path string) string {
	if i := strings.IndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return path
}

func cardSetError(c *call, err error) *setError {
	var conflict *carddav.UIDConflict
	switch {
	case errors.Is(err, carddav.ErrNotFound):
		return &setError{Type: "notFound"}
	case errors.As(err, &conflict):
		return &setError{Type: "invalidProperties", Description: "Another card of the address book has this uid: " + conflict.Other + ".", Properties: []string{"uid"}}
	case errors.Is(err, carddav.ErrTooLarge):
		return &setError{Type: "tooLarge", Description: "The card is larger than an address book keeps."}
	case errors.Is(err, carddav.ErrTooManyCards), errors.Is(err, carddav.ErrOverQuota):
		return &setError{Type: "overQuota", Description: err.Error()[len("carddav: "):] + "."}
	case errors.Is(err, carddav.ErrInvalidCard):
		return badProps("The card is not one an address book keeps.")
	}
	c.storeFailed(err)
	return &setError{Type: "serverFail"}
}

// serverChanges are the top-level properties of stored that differ from what the client asked for, as /set's
// created and updated tell them (RFC 8620, 5.3). The @type of an object inside a property is not a difference:
// JSContact implies it where the client left it out.
func serverChanges(asked, stored map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range stored {
		if k == "id" {
			continue
		}
		if a, ok := asked[k]; !ok || canonJSON(withoutTypes(a)) != canonJSON(withoutTypes(v)) {
			out[k] = v
		}
	}
	for k := range asked {
		if _, ok := stored[k]; !ok && k != "id" && asked[k] != nil {
			out[k] = nil // left out: vCard cannot hold it
		}
	}
	return out
}

// withoutTypes is a JSON value without the @type members of its objects.
func withoutTypes(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if k != "@type" {
				out[k] = withoutTypes(e)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = withoutTypes(e)
		}
		return out
	}
	return v
}

// canonJSON is a value's JSON with object keys sorted and numbers as JSON writes them.
func canonJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var x any
	dec := json.NewDecoder(bytes.NewReader(b))
	if dec.Decode(&x) != nil {
		return ""
	}
	b, _ = json.Marshal(x)
	return string(b)
}

// stamp sets a UTCDateTime property to now unless the client gave it.
func (c *call) stamp(obj map[string]any, key string, given bool) {
	if !given {
		obj[key] = c.srv.now().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")
	}
}

func contactCardSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                    `json:"accountId"`
		IfInState *string                    `json:"ifInState"`
		Create    map[string]json.RawMessage `json:"create"`
		Update    map[string]json.RawMessage `json:"update"`
		Destroy   []string                   `json:"destroy"`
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
	_, oldState := d.Storage().States(mb)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	snap, e := c.snapshot(d)
	if e != nil {
		return nil, e
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}

	for _, cid := range sortedKeys(a.Create) {
		if !validID(cid) {
			notCreated[cid] = badProps("The creation id is not an Id.")
			continue
		}
		obj, ok := decodeJSON(a.Create[cid])
		if !ok {
			notCreated[cid] = badProps("The card is not an object.")
			continue
		}
		asked := maps(obj)
		if _, ok := obj["id"]; ok {
			notCreated[cid] = badProps("id is set by the server.", "id")
			continue
		}
		book, se := c.cardBook(snap, obj["addressBookIds"])
		if se != nil {
			notCreated[cid] = se
			continue
		}
		delete(obj, "addressBookIds")
		if uid, ok := obj["uid"]; !ok || uid == nil {
			obj["uid"] = "urn:uuid:" + newUUID()
		}
		_, givenCreated := obj["created"]
		_, givenUpdated := obj["updated"]
		c.stamp(obj, "created", givenCreated)
		c.stamp(obj, "updated", givenUpdated)
		data, se := cardData(obj, "4.0")
		if se != nil {
			notCreated[cid] = se
			continue
		}
		entry, err := d.CreateCard(mb, book.ID, data)
		if err != nil {
			notCreated[cid] = cardSetError(c, err)
			continue
		}
		c.created[cid] = entry.ID
		stored, err := c.readCard(d, &entry)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		out := serverChanges(asked, stored)
		out["id"] = entry.ID
		created[cid] = out
	}

	for _, id := range sortedKeys(a.Update) {
		real, ok := c.resolveID(id)
		if !ok || snap.Card(real) == nil {
			notUpdated[id] = &setError{Type: "notFound"}
			continue
		}
		patch, ok := decodeJSON(a.Update[id])
		if !ok {
			notUpdated[id] = badProps("The patch is not an object.")
			continue
		}
		var asked map[string]any
		var se *setError
		entry, err := d.UpdateCard(mb, real, func(old []byte, e *carddav.CardEntry) ([]byte, string, error) {
			vc, err := vcard.Parse(old)
			if err != nil {
				return nil, "", err
			}
			obj := jscontact.FromVCard(vc)
			obj["id"] = e.ID
			obj["addressBookIds"] = map[string]any{addressBookID(e.Book): true}
			uid := obj["uid"]
			if se = applyPatch(obj, patch); se != nil {
				return nil, "", errSetRefused
			}
			if obj["id"] != e.ID {
				se = badProps("id is set by the server.", "id")
				return nil, "", errSetRefused
			}
			if canonJSON(obj["uid"]) != canonJSON(uid) {
				se = badProps("uid cannot be changed.", "uid")
				return nil, "", errSetRefused
			}
			book, bse := c.cardBook(snap, obj["addressBookIds"])
			if bse != nil {
				se = bse
				return nil, "", errSetRefused
			}
			_, givenUpdated := patch["updated"]
			c.stamp(obj, "updated", givenUpdated)
			asked = maps(obj)
			delete(obj, "id")
			delete(obj, "addressBookIds")
			version := e.Version
			if version != "3.0" {
				version = "4.0"
			}
			data, dse := cardData(obj, version)
			if dse != nil {
				se = dse
				return nil, "", errSetRefused
			}
			return data, book.ID, nil
		})
		switch {
		case se != nil:
			notUpdated[id] = se
			continue
		case err != nil:
			notUpdated[id] = cardSetError(c, err)
			continue
		}
		stored, err := c.readCard(d, &entry)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		out := serverChanges(asked, stored)
		delete(out, "updated")
		if _, given := patch["updated"]; !given {
			out["updated"] = stored["updated"]
		}
		updated[id] = out
	}

	for _, id := range a.Destroy {
		real, ok := c.resolveID(id)
		if !ok {
			notDestroyed[id] = &setError{Type: "notFound"}
			continue
		}
		if err := d.DestroyCard(mb, real); err != nil {
			notDestroyed[id] = cardSetError(c, err)
			continue
		}
		destroyed = append(destroyed, id)
	}
	_, newState := d.Storage().States(mb)
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orEmpty(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

// errSetRefused stops an update whose SetError is already made.
var errSetRefused = errors.New("jmapd: the update is refused")

// maps is a deep copy of a JSON object, so what the client asked for stays as it was.
func maps(obj map[string]any) map[string]any {
	var out map[string]any
	b, _ := json.Marshal(obj)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	_ = dec.Decode(&out)
	return out
}

// --- ContactCard/copy (RFC 9610, 3.6) ---

func contactCardCopy(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		FromAccountID            *string                    `json:"fromAccountId"`
		IfFromInState            *string                    `json:"ifFromInState"`
		AccountID                *string                    `json:"accountId"`
		IfInState                *string                    `json:"ifInState"`
		Create                   map[string]json.RawMessage `json:"create"`
		OnSuccessDestroyOriginal bool                       `json:"onSuccessDestroyOriginal"`
		DestroyFromIfInState     *string                    `json:"destroyFromIfInState"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.contacts(a.AccountID); e != nil {
		return nil, e
	}
	switch {
	case a.FromAccountID == nil:
		return nil, invalidArguments("fromAccountId is required.")
	case *a.FromAccountID == *a.AccountID:
		return nil, invalidArguments("ContactCard/copy copies between two accounts; within one, use ContactCard/set.")
	}
	return nil, &methodError{Type: "fromAccountNotFound"}
}
