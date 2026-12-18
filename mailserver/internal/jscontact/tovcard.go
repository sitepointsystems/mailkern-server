package jscontact

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// ToVCard writes a JSContact Card object as a vCard of version "4.0" or "3.0". card holds JSON values as
// encoding/json decodes them (numbers as float64 or json.Number). A property of the wrong type, a value with a
// control character where none may be, or more than MaxEntries entries is refused with an *Invalid naming it.
//
// What JSContact says that vCard cannot is left out, never refused, so the caller compares the card read back
// with the one given (JMAP tells the client the properties that changed): a member of an entry this package does
// not map, the kinds of a name component or an address component that N and ADR do not have (surname2 goes to the
// surname, generation to the credential, the parts of a street to the street), an anniversary's place, a note's
// author. A top-level property without a vCard form is written as JSPROP and comes back as it was.
func ToVCard(card map[string]any, version string) (*vcard.Card, error) {
	if version != "4.0" && version != "3.0" {
		return nil, invalid("version", "a vCard version other than 4.0 or 3.0")
	}
	w := &writer{v4: version == "4.0", card: card, groups: map[string]bool{}}
	if err := w.write(); err != nil {
		return nil, err
	}
	return &vcard.Card{Props: w.props}, nil
}

type writer struct {
	v4     bool
	card   map[string]any
	props  []vcard.Property
	groups map[string]bool // the groups the card names, lower case, so a label's group is a new one
	nextG  int
}

func (w *writer) add(p vcard.Property) { w.props = append(w.props, p) }

// The top-level properties ToVCard maps, in the order it writes them; any other is written as JSPROP.
var mapsOrder = []string{
	"nicknames", "organizations", "titles", "emails", "phones", "addresses", "onlineServices", "links", "media",
	"anniversaries", "notes", "preferredLanguages", "calendars", "schedulingAddresses", "cryptoKeys", "directories",
	"personalInfo",
}

// Top-level properties that are JMAP's, not the card's: the caller removes them first.
var jmapOwn = map[string]bool{"id": true, "addressBookIds": true}

func (w *writer) write() error {
	c := w.card
	if t, ok := c["@type"]; ok && t != "Card" {
		return invalid("@type", "not Card")
	}
	if v, ok := c["version"]; ok {
		if s, isStr := v.(string); !isStr || s == "" || !controlFree(s, false) {
			return invalid("version", "not a version")
		}
	}
	w.collectGroups()
	w.add(vcard.Property{Name: "VERSION", Value: map[bool]string{true: "4.0", false: "3.0"}[w.v4]})
	uid, err := str(c, "uid", "uid", true)
	if err != nil {
		return err
	}
	if uid == "" {
		return invalid("uid", "required")
	}
	w.add(vcard.Property{Name: "UID", Value: uid})
	kind, err := str(c, "kind", "kind", true)
	if err != nil {
		return err
	}
	if kind != "" {
		if !token(kind) {
			return invalid("kind", "not a kind")
		}
		name := "KIND"
		if !w.v4 {
			name = "X-ADDRESSBOOKSERVER-KIND"
		}
		w.add(vcard.Property{Name: name, Value: lower(kind)})
	}
	if s, err := str(c, "prodId", "prodId", false); err != nil {
		return err
	} else if s != "" {
		w.add(vcard.Property{Name: "PRODID", Value: vcard.EscapeText(s)})
	}
	for key, name := range map[string]string{"updated": "REV", "created": "CREATED"} {
		if v, ok := c[key]; ok && v != nil {
			t, ok := utcDate(v)
			if !ok {
				return invalid(key, "not a UTCDateTime")
			}
			w.add(vcard.Property{Name: name, Value: w.timestamp(t)})
		}
	}
	if s, err := str(c, "language", "language", false); err != nil {
		return err
	} else if s != "" {
		if !token(strings.ReplaceAll(s, "-", "")) {
			return invalid("language", "not a language tag")
		}
		w.add(vcard.Property{Name: "LANGUAGE", Value: s})
	}
	if err := w.name(); err != nil {
		return err
	}
	for _, m := range mapsOrder {
		if err := w.entries(m); err != nil {
			return err
		}
	}
	if err := w.members(kind); err != nil {
		return err
	}
	if err := w.keywords(); err != nil {
		return err
	}
	if err := w.related(); err != nil {
		return err
	}
	if err := w.vCardProps(); err != nil {
		return err
	}
	return w.jsprops()
}

// collectGroups notes every group the card's entries name, so the groups made for labels are new.
func (w *writer) collectGroups() {
	for _, m := range mapsOrder {
		entries, _ := w.card[m].(map[string]any)
		for _, e := range entries {
			if obj, ok := e.(map[string]any); ok {
				if prm, ok := obj["vCardParams"].(map[string]any); ok {
					if g, ok := prm["group"].(string); ok {
						w.groups[lower(g)] = true
					}
				}
			}
		}
	}
	if props, ok := w.card["vCardProps"].([]any); ok {
		for _, p := range props {
			if a, ok := p.([]any); ok && len(a) > 1 {
				if prm, ok := a[1].(map[string]any); ok {
					if g, ok := prm["group"].(string); ok {
						w.groups[lower(g)] = true
					}
				}
			}
		}
	}
}

func (w *writer) newGroup() string {
	for {
		w.nextG++
		g := "item" + strconv.Itoa(w.nextG)
		if !w.groups[g] {
			w.groups[g] = true
			return g
		}
	}
}

// --- values ---

// str reads an optional string member; empty when it is absent or null. A text value may hold line breaks (it is
// escaped when written); a raw one, written as it is (a UID, a URI, a token), may not.
func str(obj map[string]any, key, path string, raw bool) (string, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", invalid(path, "not a string")
	}
	if !controlFree(strings.ReplaceAll(s, "\r\n", "\n"), !raw) {
		return "", invalid(path, "a control character")
	}
	return s, nil
}

// object reads an optional object member.
func object(obj map[string]any, key, path string) (map[string]any, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, invalid(path, "not an object")
	}
	if len(m) > MaxEntries {
		return nil, invalid(path, "more than %d entries", MaxEntries)
	}
	return m, nil
}

// set reads an optional String[Boolean] member: every value true.
func set(obj map[string]any, key, path string) ([]string, error) {
	m, err := object(obj, key, path)
	if err != nil {
		return nil, err
	}
	var out []string
	for k, v := range m {
		if b, ok := v.(bool); !ok || !b {
			return nil, invalid(path+"/"+escapePointer(k), "not true")
		}
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

// integer reads an optional unsigned integer member from min to max; 0 when it is absent.
func integer(obj map[string]any, key, path string, min, max int) (int, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return 0, nil
	}
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case json.Number:
		x, err := n.Float64()
		if err != nil {
			return 0, invalid(path, "not a number")
		}
		f = x
	case int:
		f = float64(n)
	default:
		return 0, invalid(path, "not a number")
	}
	if f != math.Trunc(f) || f < float64(min) || f > float64(max) {
		return 0, invalid(path, "not a whole number from %d to %d", min, max)
	}
	return int(f), nil
}

// token: letters, digits and '-', as names and TYPE values are.
func token(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func escapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// utcDate reads a UTCDateTime (RFC 8620, 1.4): RFC 3339 with "Z"; an offset is taken and made UTC.
func utcDate(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok || len(s) > 40 {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.UTC().Year() < 1 || t.UTC().Year() > 9999 {
		return time.Time{}, false
	}
	return t.UTC().Truncate(time.Second), true
}

func (w *writer) timestamp(t time.Time) string {
	if w.v4 {
		return t.Format("20060102T150405Z")
	}
	return t.Format(utcLayout)
}

// uriValue checks a URI written as it is: no control character, and not empty.
func uriValue(obj map[string]any, key, path string, required bool) (string, error) {
	s, err := str(obj, key, path, false)
	if err != nil {
		return "", err
	}
	if s == "" && required {
		return "", invalid(path, "required")
	}
	return s, nil
}

// --- the parameters every entry may have ---

// finish adds the parameters an entry's common members give, then the property and the label.
func (w *writer) finish(path string, obj map[string]any, id string, p vcard.Property, types []string, contextTypes map[string]bool) error {
	contexts, err := set(obj, "contexts", path+"/contexts")
	if err != nil {
		return err
	}
	for _, ctx := range contexts {
		switch {
		case ctx == "private":
			types = append(types, "home")
		case ctx == "work" || contextTypes[ctx]:
			types = append(types, ctx)
		case token(ctx):
			types = append(types, ctx)
		default:
			return invalid(path+"/contexts", "not a context")
		}
	}
	pref, err := integer(obj, "pref", path+"/pref", 1, 100)
	if err != nil {
		return err
	}
	label, err := str(obj, "label", path+"/label", false)
	if err != nil {
		return err
	}
	params, err := object(obj, "vCardParams", path+"/vCardParams")
	if err != nil {
		return err
	}
	for _, k := range sortedKeys(params) {
		v := params[k]
		pp := path + "/vCardParams/" + escapePointer(k)
		if k == "group" {
			g, ok := v.(string)
			if !ok || !token(g) {
				return invalid(pp, "not a group")
			}
			p.Group = g
			continue
		}
		vals, err := paramValues(v, pp)
		if err != nil {
			return err
		}
		name := strings.ToUpper(k)
		switch {
		case !token(k):
			return invalid(pp, "not a parameter name")
		case name == "TYPE":
			types = append(types, vals...)
		case name == "PREF" || name == "PROP-ID" || hasParam(p, name):
			// written from the entry's own members
		default:
			p.Params = append(p.Params, vcard.Param{Name: name, Values: vals})
		}
	}
	if pref > 0 {
		if w.v4 {
			p.Params = append(p.Params, vcard.Param{Name: "PREF", Values: []string{strconv.Itoa(pref)}})
		} else {
			types = append(types, "pref")
		}
	}
	if len(types) > 0 {
		p.Params = append([]vcard.Param{{Name: "TYPE", Values: dedupe(types)}}, p.Params...)
	}
	if id != "" {
		p.Params = append(p.Params, vcard.Param{Name: "PROP-ID", Values: []string{id}})
	}
	if label != "" && p.Group == "" {
		p.Group = w.newGroup()
	}
	w.add(p)
	if label != "" {
		w.add(vcard.Property{Group: p.Group, Name: "X-ABLabel", Value: vcard.EscapeText(label)})
	}
	return nil
}

func hasParam(p vcard.Property, name string) bool {
	return slices.ContainsFunc(p.Params, func(x vcard.Param) bool { return x.Name == name })
}

func dedupe(vals []string) []string {
	var out []string
	for _, v := range vals {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, v) }) {
			out = append(out, v)
		}
	}
	return out
}

// paramValues reads a vCardParams value: a string or an array of strings, each without a control character but
// the line break (RFC 6868 writes it).
func paramValues(v any, path string) ([]string, error) {
	var vals []string
	switch x := v.(type) {
	case string:
		vals = []string{x}
	case []any:
		if len(x) == 0 || len(x) > vcard.MaxParamValues {
			return nil, invalid(path, "not 1 to %d values", vcard.MaxParamValues)
		}
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, invalid(path, "not a string")
			}
			vals = append(vals, s)
		}
	default:
		return nil, invalid(path, "not a string or a list of strings")
	}
	for _, s := range vals {
		if !controlFree(s, true) {
			return nil, invalid(path, "a control character")
		}
	}
	return vals, nil
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// --- the name ---

func (w *writer) name() error {
	n, err := object(w.card, "name", "name")
	if err != nil {
		return err
	}
	full, err := str(n, "full", "name/full", false)
	if err != nil {
		return err
	}
	parts := make([][]string, len(nKinds))
	var display []string
	hasParts := false
	if raw, ok := n["components"]; ok && raw != nil {
		list, ok := raw.([]any)
		if !ok || len(list) > MaxEntries {
			return invalid("name/components", "not a list of at most %d components", MaxEntries)
		}
		for i, e := range list {
			path := "name/components/" + strconv.Itoa(i)
			comp, ok := e.(map[string]any)
			if !ok {
				return invalid(path, "not an object")
			}
			kind, err := str(comp, "kind", path+"/kind", false)
			if err != nil {
				return err
			}
			value, err := str(comp, "value", path+"/value", false)
			if err != nil {
				return err
			}
			at := map[string]int{"surname": 0, "surname2": 0, "given": 1, "given2": 2, "title": 3, "credential": 4, "generation": 4}
			idx, known := at[kind]
			switch {
			case kind == "separator":
				continue
			case !known:
				return invalid(path+"/kind", "not a kind of name component")
			case value == "":
				continue
			}
			parts[idx] = append(parts[idx], value)
			display = append(display, value)
			hasParts = true
		}
	}
	sa, err := object(n, "sortAs", "name/sortAs")
	if err != nil {
		return err
	}
	var sortVals []string
	for i, k := range nKinds {
		s, err := str(sa, k, "name/sortAs/"+k, false)
		if err != nil {
			return err
		}
		if s != "" {
			for len(sortVals) < i {
				sortVals = append(sortVals, "")
			}
			sortVals = append(sortVals, s)
		}
	}
	fn := vcard.Property{Name: "FN", Value: vcard.EscapeText(full)}
	if full == "" {
		fn.Value = vcard.EscapeText(w.derivedName(display))
		fn.Params = []vcard.Param{{Name: "DERIVED", Values: []string{"TRUE"}}}
	}
	w.add(fn)
	if !hasParts && !w.v4 && sortVals == nil {
		w.add(vcard.Property{Name: "N", Value: ";;;;"})
		return nil
	}
	if !hasParts && sortVals == nil {
		return nil
	}
	for i := range parts {
		if parts[i] == nil {
			parts[i] = []string{""}
		}
	}
	p := vcard.Property{Name: "N", Value: vcard.JoinStructured(parts)}
	if sortVals != nil {
		p.Params = append(p.Params, vcard.Param{Name: "SORT-AS", Values: []string{strings.Join(sortVals, ",")}})
	}
	params, err := object(n, "vCardParams", "name/vCardParams")
	if err != nil {
		return err
	}
	for _, k := range sortedKeys(params) {
		vals, err := paramValues(params[k], "name/vCardParams/"+escapePointer(k))
		if err != nil {
			return err
		}
		if k == "group" {
			if !token(vals[0]) {
				return invalid("name/vCardParams/group", "not a group")
			}
			p.Group = vals[0]
			continue
		}
		if !token(k) {
			return invalid("name/vCardParams/"+escapePointer(k), "not a parameter name")
		}
		if name := strings.ToUpper(k); name != "SORT-AS" {
			p.Params = append(p.Params, vcard.Param{Name: name, Values: vals})
		}
	}
	w.add(p)
	return nil
}

// derivedName is the FN a card without a full name gets (RFC 9555 section 2.3.2, DERIVED): its name's parts, or
// its first organization, e-mail address or telephone number, or nothing.
func (w *writer) derivedName(parts []string) string {
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	for _, m := range []struct{ name, key string }{{"organizations", "name"}, {"emails", "address"}, {"phones", "number"}} {
		entries, _ := w.card[m.name].(map[string]any)
		for _, k := range sortedKeys(entries) {
			if e, ok := entries[k].(map[string]any); ok {
				if s, ok := e[m.key].(string); ok && s != "" && controlFree(s, false) {
					return strings.TrimPrefix(s, "tel:")
				}
			}
		}
	}
	return ""
}

// --- the maps of entries ---

func (w *writer) entries(m string) error {
	entries, err := object(w.card, m, m)
	if err != nil {
		return err
	}
	for _, id := range sortedKeys(entries) {
		path := m + "/" + escapePointer(id)
		if !validID(id) {
			return invalid(path, "not an Id")
		}
		obj, ok := entries[id].(map[string]any)
		if !ok {
			return invalid(path, "not an object")
		}
		if err := w.entry(m, path, id, obj); err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) entry(m, path, id string, obj map[string]any) error {
	get := func(key string, raw bool) (string, error) { return str(obj, key, path+"/"+key, raw) }
	required := func(key string) (string, error) {
		s, err := get(key, false)
		if err == nil && s == "" {
			err = invalid(path+"/"+key, "required")
		}
		return s, err
	}
	switch m {
	case "nicknames":
		name, err := required("name")
		if err != nil {
			return err
		}
		return w.finish(path, obj, id, vcard.Property{Name: "NICKNAME", Value: vcard.EscapeText(name)}, nil, nil)
	case "organizations":
		return w.organization(path, id, obj)
	case "titles":
		name, err := required("name")
		if err != nil {
			return err
		}
		kind, err := get("kind", false)
		if err != nil {
			return err
		}
		prop := "TITLE"
		switch kind {
		case "", "title":
		case "role":
			prop = "ROLE"
		default:
			return invalid(path+"/kind", "not title or role")
		}
		return w.finish(path, obj, id, vcard.Property{Name: prop, Value: vcard.EscapeText(name)}, nil, nil)
	case "emails":
		addr, err := required("address")
		if err != nil {
			return err
		}
		return w.finish(path, obj, id, vcard.Property{Name: "EMAIL", Value: vcard.EscapeText(addr)}, nil, nil)
	case "phones":
		number, err := required("number")
		if err != nil {
			return err
		}
		features, err := set(obj, "features", path+"/features")
		if err != nil {
			return err
		}
		var types []string
		for _, f := range features {
			t, ok := featureTypes[f]
			if !ok {
				if !token(f) {
					return invalid(path+"/features", "not a feature")
				}
				t = f
			}
			types = append(types, t)
		}
		p := vcard.Property{Name: "TEL", Value: vcard.EscapeText(number)}
		if rest, ok := strings.CutPrefix(number, "tel:"); ok {
			if w.v4 {
				p.Value, p.Params = number, []vcard.Param{{Name: "VALUE", Values: []string{"uri"}}}
			} else {
				p.Value = vcard.EscapeText(rest)
			}
		}
		return w.finish(path, obj, id, p, types, nil)
	case "addresses":
		return w.address(path, id, obj)
	case "onlineServices":
		return w.online(path, id, obj)
	case "links", "calendars", "cryptoKeys", "directories", "schedulingAddresses":
		return w.resource(m, path, id, obj)
	case "media":
		return w.media(path, id, obj)
	case "anniversaries":
		return w.anniversary(path, id, obj)
	case "notes":
		note, err := get("note", false)
		if err != nil {
			return err
		}
		return w.finish(path, obj, id, vcard.Property{Name: "NOTE", Value: vcard.EscapeText(note)}, nil, nil)
	case "preferredLanguages":
		lang, err := required("language")
		if err != nil {
			return err
		}
		if !token(lang) {
			return invalid(path+"/language", "not a language tag")
		}
		return w.finish(path, obj, id, vcard.Property{Name: "LANG", Value: lang}, nil, nil)
	case "personalInfo":
		value, err := required("value")
		if err != nil {
			return err
		}
		kind, err := required("kind")
		if err != nil {
			return err
		}
		prop := map[string]string{"expertise": "EXPERTISE", "hobby": "HOBBY", "interest": "INTEREST"}[kind]
		if prop == "" {
			return invalid(path+"/kind", "not expertise, hobby or interest")
		}
		p := vcard.Property{Name: prop, Value: vcard.EscapeText(value)}
		level, err := get("level", false)
		if err != nil {
			return err
		}
		if level != "" {
			l, ok := map[string]string{"low": "low", "medium": "medium", "high": "high"}[level]
			if !ok {
				return invalid(path+"/level", "not low, medium or high")
			}
			if kind == "expertise" {
				l = map[string]string{"low": "beginner", "medium": "average", "high": "expert"}[l]
			}
			p.Params = append(p.Params, vcard.Param{Name: "LEVEL", Values: []string{l}})
		}
		return w.finish(path, obj, id, p, nil, nil)
	}
	return nil
}

func (w *writer) organization(path, id string, obj map[string]any) error {
	name, err := str(obj, "name", path+"/name", false)
	if err != nil {
		return err
	}
	sortAs, err := str(obj, "sortAs", path+"/sortAs", false)
	if err != nil {
		return err
	}
	comps := [][]string{{name}}
	sorts := []string{sortAs}
	anySort := sortAs != ""
	if raw, ok := obj["units"]; ok && raw != nil {
		units, ok := raw.([]any)
		if !ok || len(units) > MaxEntries {
			return invalid(path+"/units", "not a list of at most %d units", MaxEntries)
		}
		for i, u := range units {
			up := path + "/units/" + strconv.Itoa(i)
			unit, ok := u.(map[string]any)
			if !ok {
				return invalid(up, "not an object")
			}
			n, err := str(unit, "name", up+"/name", false)
			if err != nil {
				return err
			}
			s, err := str(unit, "sortAs", up+"/sortAs", false)
			if err != nil {
				return err
			}
			comps = append(comps, []string{n})
			sorts = append(sorts, s)
			anySort = anySort || s != ""
		}
	}
	if name == "" && len(comps) == 1 {
		return invalid(path+"/name", "required without units")
	}
	p := vcard.Property{Name: "ORG", Value: vcard.JoinStructured(comps)}
	if anySort {
		for len(sorts) > 1 && sorts[len(sorts)-1] == "" {
			sorts = sorts[:len(sorts)-1]
		}
		p.Params = []vcard.Param{{Name: "SORT-AS", Values: []string{strings.Join(sorts, ",")}}}
	}
	return w.finish(path, obj, id, p, nil, nil)
}

func (w *writer) address(path, id string, obj map[string]any) error {
	parts := make([][]string, len(adrKinds))
	// the kinds ADR has no component for go to the one closest to them
	near := map[string]int{"room": 1, "floor": 1, "building": 1, "apartment": 1, "number": 2, "direction": 2, "block": 2, "landmark": 2, "subdistrict": 3, "district": 3}
	if raw, ok := obj["components"]; ok && raw != nil {
		list, ok := raw.([]any)
		if !ok || len(list) > MaxEntries {
			return invalid(path+"/components", "not a list of at most %d components", MaxEntries)
		}
		for i, e := range list {
			cp := path + "/components/" + strconv.Itoa(i)
			comp, ok := e.(map[string]any)
			if !ok {
				return invalid(cp, "not an object")
			}
			kind, err := str(comp, "kind", cp+"/kind", false)
			if err != nil {
				return err
			}
			value, err := str(comp, "value", cp+"/value", false)
			if err != nil {
				return err
			}
			idx, ok := adrToIndex[kind]
			if !ok {
				if idx, ok = near[kind]; !ok {
					if kind == "separator" {
						continue
					}
					return invalid(cp+"/kind", "not a kind of address component")
				}
			}
			if value != "" {
				parts[idx] = append(parts[idx], value)
			}
		}
	}
	for i := range parts {
		if parts[i] == nil {
			parts[i] = []string{""}
		}
	}
	p := vcard.Property{Name: "ADR", Value: vcard.JoinStructured(parts)}
	for key, param := range map[string]string{"full": "LABEL", "countryCode": "CC", "coordinates": "GEO", "timeZone": "TZ"} {
		s, err := str(obj, key, path+"/"+key, false)
		if err != nil {
			return err
		}
		if s != "" {
			p.Params = append(p.Params, vcard.Param{Name: param, Values: []string{s}})
		}
	}
	slices.SortFunc(p.Params, func(a, b vcard.Param) int { return strings.Compare(a.Name, b.Name) })
	return w.finish(path, obj, id, p, nil, addressContexts)
}

func (w *writer) online(path, id string, obj map[string]any) error {
	uri, err := uriValue(obj, "uri", path+"/uri", false)
	if err != nil {
		return err
	}
	user, err := str(obj, "user", path+"/user", false)
	if err != nil {
		return err
	}
	service, err := str(obj, "service", path+"/service", false)
	if err != nil {
		return err
	}
	vname, err := str(obj, "vCardName", path+"/vCardName", false)
	if err != nil {
		return err
	}
	if uri == "" && user == "" {
		return invalid(path+"/uri", "a uri or a user is required")
	}
	var p vcard.Property
	switch {
	case strings.EqualFold(vname, "impp") && uri != "":
		p = vcard.Property{Name: "IMPP", Value: w.u(uri)}
	case w.v4:
		p = vcard.Property{Name: "SOCIALPROFILE", Value: w.u(uri)}
		if uri == "" {
			p.Value, p.Params = vcard.EscapeText(user), []vcard.Param{{Name: "VALUE", Values: []string{"text"}}}
		}
		if service != "" {
			p.Params = append(p.Params, vcard.Param{Name: "SERVICE-TYPE", Values: []string{service}})
		}
	default:
		p = vcard.Property{Name: "X-SOCIALPROFILE", Value: w.u(uri)}
		if uri == "" {
			p.Value, p.Params = vcard.EscapeText(user), []vcard.Param{{Name: "VALUE", Values: []string{"text"}}}
		} else if user != "" {
			p.Params = append(p.Params, vcard.Param{Name: "X-USER", Values: []string{user}})
		}
		if service != "" {
			if strings.Contains(service, ",") {
				return invalid(path+"/service", "not a service name a 3.0 card can hold")
			}
			return w.finish(path, obj, id, p, []string{service}, nil)
		}
	}
	return w.finish(path, obj, id, p, nil, nil)
}

// resource writes the entries that are a URI with an optional media type: links, calendars, crypto keys,
// directories and scheduling addresses.
func (w *writer) resource(m, path, id string, obj map[string]any) error {
	uri, err := uriValue(obj, "uri", path+"/uri", true)
	if err != nil {
		return err
	}
	kind, err := str(obj, "kind", path+"/kind", false)
	if err != nil {
		return err
	}
	names := map[string]map[string]string{
		"links":               {"": "URL", "contact": "CONTACT-URI"},
		"calendars":           {"": "CALURI", "calendar": "CALURI", "freeBusy": "FBURL"},
		"cryptoKeys":          {"": "KEY"},
		"directories":         {"": "SOURCE", "entry": "SOURCE", "directory": "ORG-DIRECTORY"},
		"schedulingAddresses": {"": "CALADRURI"},
	}[m]
	name, ok := names[kind]
	if !ok {
		return invalid(path+"/kind", "not a kind of %s", m)
	}
	p := vcard.Property{Name: name, Value: w.u(uri)}
	if !w.v4 && name == "KEY" {
		p.Params = append(p.Params, vcard.Param{Name: "VALUE", Values: []string{"uri"}})
	}
	if mt, err := str(obj, "mediaType", path+"/mediaType", false); err != nil {
		return err
	} else if mt != "" {
		p.Params = append(p.Params, vcard.Param{Name: "MEDIATYPE", Values: []string{mt}})
	}
	return w.finish(path, obj, id, p, nil, nil)
}

func (w *writer) media(path, id string, obj map[string]any) error {
	if b, ok := obj["blobId"]; ok && b != nil {
		return invalid(path+"/blobId", "not taken: give the data as a data: URI in uri")
	}
	uri, err := uriValue(obj, "uri", path+"/uri", true)
	if err != nil {
		return err
	}
	kind, err := str(obj, "kind", path+"/kind", false)
	if err != nil {
		return err
	}
	name := map[string]string{"photo": "PHOTO", "logo": "LOGO", "sound": "SOUND"}[kind]
	if name == "" {
		return invalid(path+"/kind", "not photo, logo or sound")
	}
	p := vcard.Property{Name: name, Value: w.u(uri)}
	mt, err := str(obj, "mediaType", path+"/mediaType", false)
	if err != nil {
		return err
	}
	if !w.v4 {
		// a 3.0 card holds inline data as ENCODING=b, which contacts programs of that version read
		if typ, data, ok := dataURI(uri); ok {
			enc := base64.StdEncoding // with or without its padding, as vcard.Validate takes it
			if !strings.HasSuffix(data, "=") && len(data)%4 != 0 {
				enc = base64.RawStdEncoding
			}
			if _, err := enc.DecodeString(data); err != nil {
				return invalid(path+"/uri", "a data: URI that is not base64")
			}
			p = vcard.Property{Name: name, Value: data, Params: []vcard.Param{{Name: "ENCODING", Values: []string{"b"}}}}
			if sub := typ[strings.IndexByte(typ, '/')+1:]; token(sub) {
				p.Params = append(p.Params, vcard.Param{Name: "TYPE", Values: []string{strings.ToUpper(sub)}})
			}
			return w.finish(path, obj, id, p, nil, nil)
		}
		p.Params = append(p.Params, vcard.Param{Name: "VALUE", Values: []string{"uri"}})
	}
	if mt != "" {
		p.Params = append(p.Params, vcard.Param{Name: "MEDIATYPE", Values: []string{mt}})
	}
	return w.finish(path, obj, id, p, nil, nil)
}

// dataURI splits "data:<type>;base64,<data>".
func dataURI(uri string) (typ, data string, ok bool) {
	rest, ok := strings.CutPrefix(uri, "data:")
	if !ok {
		return "", "", false
	}
	head, data, ok := strings.Cut(rest, ",")
	typ, b64 := strings.CutSuffix(head, ";base64")
	if !ok || !b64 || !strings.Contains(typ, "/") || strings.ContainsAny(typ, ";,") {
		return "", "", false
	}
	return typ, data, true
}

func (w *writer) anniversary(path, id string, obj map[string]any) error {
	kind, err := str(obj, "kind", path+"/kind", false)
	if err != nil {
		return err
	}
	name := map[string]string{"birth": "BDAY", "wedding": "ANNIVERSARY", "death": "DEATHDATE"}[kind]
	if name == "" {
		return invalid(path+"/kind", "not birth, wedding or death")
	}
	if name != "DEATHDATE" && slices.ContainsFunc(w.props, func(p vcard.Property) bool { return p.Name == name }) {
		return invalid(path+"/kind", "a second %s anniversary; a vCard holds one", kind)
	}
	date, err := object(obj, "date", path+"/date")
	if err != nil {
		return err
	}
	if date == nil {
		return invalid(path+"/date", "required")
	}
	p := vcard.Property{Name: name}
	if utc, ok := date["utc"]; ok || date["@type"] == "Timestamp" {
		t, ok := utcDate(utc)
		if !ok {
			return invalid(path+"/date/utc", "not a UTCDateTime")
		}
		p.Value = w.timestamp(t)
		return w.finish(path, obj, id, p, nil, nil)
	}
	if t, ok := date["@type"]; ok && t != "PartialDate" {
		return invalid(path+"/date/@type", "not PartialDate or Timestamp")
	}
	d := vcard.DateAndOrTime{Year: -1, Month: -1, Day: -1, Hour: -1, Minute: -1, Second: -1}
	var e error
	part := func(key string, min, max int, into *int) {
		if _, ok := date[key]; ok && e == nil {
			n, err := integer(date, key, path+"/date/"+key, min, max)
			if err != nil {
				e = err
				return
			}
			*into = n
		}
	}
	part("year", 0, 9999, &d.Year)
	part("month", 1, 12, &d.Month)
	part("day", 1, 31, &d.Day)
	if e != nil {
		return e
	}
	if !d.HasDate() || d.Year >= 0 && d.Month < 0 && d.Day >= 0 {
		return invalid(path+"/date", "not a date")
	}
	if d.Month >= 0 && d.Day > daysIn(d.Year, d.Month) {
		return invalid(path+"/date/day", "past the end of the month")
	}
	p.Value = d.String()
	if !w.v4 && d.Month >= 0 && d.Day >= 0 {
		if d.Year >= 0 {
			p.Value = time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		} else {
			// Apple's form of a date without a year, which 3.0 cannot write otherwise
			p.Value = time.Date(1604, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
			p.Params = append(p.Params, vcard.Param{Name: "X-APPLE-OMIT-YEAR", Values: []string{"1604"}})
		}
	}
	if cs, err := str(date, "calendarScale", path+"/date/calendarScale", false); err != nil {
		return err
	} else if cs != "" {
		if !token(cs) {
			return invalid(path+"/date/calendarScale", "not a calendar scale")
		}
		p.Params = append(p.Params, vcard.Param{Name: "CALSCALE", Values: []string{cs}})
	}
	return w.finish(path, obj, id, p, nil, nil)
}

func daysIn(year, month int) int {
	if year < 0 {
		year = 2000 // a leap year: 29 February is a birthday
	}
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// --- the sets and the rest ---

func (w *writer) members(kind string) error {
	members, err := set(w.card, "members", "members")
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return nil
	}
	if !strings.EqualFold(kind, "group") {
		return invalid("members", "only a card of kind group has members")
	}
	name := "MEMBER"
	if !w.v4 {
		name = "X-ADDRESSBOOKSERVER-MEMBER"
	}
	for _, m := range members {
		if m == "" || !controlFree(m, false) {
			return invalid("members/"+escapePointer(m), "not a member")
		}
		w.add(vcard.Property{Name: name, Value: w.u(m)})
	}
	return nil
}

func (w *writer) keywords() error {
	k, err := set(w.card, "keywords", "keywords")
	if err != nil || len(k) == 0 {
		return err
	}
	vals := make([]string, 0, len(k))
	for _, s := range k {
		if !controlFree(s, false) {
			return invalid("keywords/"+escapePointer(s), "a control character")
		}
		vals = append(vals, vcard.EscapeText(s))
	}
	w.add(vcard.Property{Name: "CATEGORIES", Value: strings.Join(vals, ",")})
	return nil
}

func (w *writer) related() error {
	rel, err := object(w.card, "relatedTo", "relatedTo")
	if err != nil {
		return err
	}
	for _, key := range sortedKeys(rel) {
		path := "relatedTo/" + escapePointer(key)
		obj, ok := rel[key].(map[string]any)
		if !ok {
			return invalid(path, "not an object")
		}
		if key == "" || !controlFree(key, false) {
			return invalid(path, "not a URI or text")
		}
		types, err := set(obj, "relation", path+"/relation")
		if err != nil {
			return err
		}
		for _, t := range types {
			if !token(t) {
				return invalid(path+"/relation", "not a relation type")
			}
		}
		p := vcard.Property{Name: "RELATED", Value: w.u(key)}
		if !isURI(key) {
			p.Value, p.Params = vcard.EscapeText(key), []vcard.Param{{Name: "VALUE", Values: []string{"text"}}}
		}
		// relatedTo has no contexts, pref or label; finish reads only the parameters
		if err := w.finish(path, map[string]any{"vCardParams": obj["vCardParams"]}, "", p, types, nil); err != nil {
			return err
		}
	}
	return nil
}

// isURI: a scheme (RFC 3986 section 3.1) and a colon.
func isURI(s string) bool {
	scheme, _, ok := strings.Cut(s, ":")
	if !ok || scheme == "" || !(scheme[0] >= 'a' && scheme[0] <= 'z' || scheme[0] >= 'A' && scheme[0] <= 'Z') {
		return false
	}
	for i := 0; i < len(scheme); i++ {
		c := scheme[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// vCardProps writes the vCard properties the card kept (RFC 9555 section 2.15.1): [name, parameters, value type,
// value…]. A value of type unknown is written as it is; one of type text is escaped; more than one value is a
// list (joined with ","), an array value a structured value (joined with ";").
func (w *writer) vCardProps() error {
	raw, ok := w.card["vCardProps"]
	if !ok || raw == nil {
		return nil
	}
	list, ok := raw.([]any)
	if !ok || len(list) > vcard.MaxCardProperties {
		return invalid("vCardProps", "not a list of at most %d properties", vcard.MaxCardProperties)
	}
	for i, e := range list {
		path := "vCardProps/" + strconv.Itoa(i)
		a, ok := e.([]any)
		if !ok || len(a) < 4 || len(a) > MaxEntries {
			return invalid(path, "not [name, parameters, type, value]")
		}
		name, ok1 := a[0].(string)
		params, ok2 := a[1].(map[string]any)
		typ, ok3 := a[2].(string)
		if !ok1 || !ok2 || !ok3 || !token(name) || len(params) > vcard.MaxParams {
			return invalid(path, "not [name, parameters, type, value]")
		}
		switch upper := strings.ToUpper(name); upper {
		case "VERSION", "BEGIN", "END":
			return invalid(path, "a property the card itself writes")
		}
		p := vcard.Property{Name: strings.ToUpper(name)}
		for _, k := range sortedKeys(params) {
			vals, err := paramValues(params[k], path+"/1/"+escapePointer(k))
			if err != nil {
				return err
			}
			if k == "group" {
				if !token(vals[0]) {
					return invalid(path+"/1/group", "not a group")
				}
				p.Group = vals[0]
				continue
			}
			if !token(k) {
				return invalid(path+"/1/"+escapePointer(k), "not a parameter name")
			}
			p.Params = append(p.Params, vcard.Param{Name: strings.ToUpper(k), Values: vals})
		}
		var vals []string
		for j, v := range a[3:] {
			s, err := propValue(v, typ, path+"/"+strconv.Itoa(j+3))
			if err != nil {
				return err
			}
			vals = append(vals, s)
		}
		p.Value = strings.Join(vals, ",")
		w.add(p)
	}
	return nil
}

func propValue(v any, typ, path string) (string, error) {
	switch x := v.(type) {
	case string:
		if !controlFree(x, typ == "text") {
			return "", invalid(path, "a control character")
		}
		if typ == "text" {
			return vcard.EscapeText(x), nil
		}
		return x, nil
	case []any:
		if len(x) > MaxEntries {
			return "", invalid(path, "too many components")
		}
		parts := make([]string, len(x))
		for i, c := range x {
			s, ok := c.(string)
			if !ok || !controlFree(s, true) {
				return "", invalid(path, "not a structured value of strings")
			}
			parts[i] = vcard.EscapeText(s)
		}
		return strings.Join(parts, ";"), nil
	case bool:
		return strconv.FormatBool(x), nil
	case float64, json.Number, int:
		return strings.TrimSpace(strings.Trim(jsonText(x), `"`)), nil
	}
	return "", invalid(path, "not a value")
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// jsprops writes every top-level property that has no vCard form as JSPROP (RFC 9555 section 2.15.2).
func (w *writer) jsprops() error {
	for _, key := range sortedKeys(w.card) {
		if reserved[key] || jmapOwn[key] || slices.Contains(mapsOrder, key) {
			continue
		}
		if !controlFree(key, false) {
			return invalid(escapePointer(key), "a control character in a property name")
		}
		v := w.card[key]
		if v == nil {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil || !shallow(b, MaxDepth) {
			return invalid(escapePointer(key), "not JSON nested at most %d deep", MaxDepth)
		}
		w.add(vcard.Property{Name: "JSPROP", Params: []vcard.Param{{Name: "JSPTR", Values: []string{escapePointer(key)}}}, Value: vcard.EscapeText(string(b))})
	}
	return nil
}

// u writes a URI value: as it is in 4.0; escaped as text in 3.0, whose readers unescape URIs (its writers escape
// ':'), so it reads back the same.
func (w *writer) u(s string) string {
	if w.v4 {
		return s
	}
	return vcard.EscapeText(s)
}
