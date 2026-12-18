package jscontact

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// FromVCard converts a card that vcard.Parse and vcard.Validate accepted into a JSContact Card object (RFC 9553)
// by RFC 9555. The object holds only JSON values (strings, numbers, booleans, maps and slices), ready for
// encoding/json. Entry ids are the properties' PROP-ID where it is an Id and unique in its map, else a letter
// for the map and a number, in the order of the card, so the same card always gives the same ids.
func FromVCard(c *vcard.Card) map[string]any {
	r := &reader{v4: c.Version() == "4.0", out: map[string]any{"@type": "Card", "version": "1.0"}, labels: map[string]string{}, labelled: map[string]bool{}, entries: map[string][]entry{}}
	for i := range c.Props {
		p := &c.Props[i]
		if p.Name == "X-ABLABEL" && p.Group != "" {
			if _, ok := r.labels[lower(p.Group)]; !ok {
				r.labels[lower(p.Group)] = vcard.UnescapeText(p.Value)
			}
		}
	}
	// A group's label goes to the first property of the group that maps; one whose group has none is kept.
	mapped := map[string]bool{}
	for i := range c.Props {
		p := &c.Props[i]
		if p.Name != "X-ABLABEL" && p.Group != "" && r.maps(p) {
			mapped[lower(p.Group)] = true
		}
	}
	var jsprops []*vcard.Property
	for i := range c.Props {
		p := &c.Props[i]
		switch {
		case p.Name == "VERSION":
		case p.Name == "X-ABLABEL" && p.Group != "" && mapped[lower(p.Group)]:
		case p.Name == "JSPROP":
			jsprops = append(jsprops, p)
		case !r.prop(p):
			r.keep(p)
		}
	}
	r.assignIDs()
	for _, p := range jsprops {
		r.jsprop(p)
	}
	if len(r.props) > 0 {
		r.out["vCardProps"] = r.props
	}
	return r.out
}

type entry struct {
	propID string
	obj    map[string]any
}

type reader struct {
	v4       bool
	out      map[string]any
	labels   map[string]string // X-ABLabel by group, lower case
	labelled map[string]bool   // groups whose label was given to a property
	entries  map[string][]entry
	props    []any // vCardProps
	fnSeen   bool
}

// maps reports whether prop would map to a JSContact property (without mapping it).
func (r *reader) maps(p *vcard.Property) bool {
	probe := &reader{v4: r.v4, out: map[string]any{}, labels: map[string]string{}, labelled: map[string]bool{}, entries: map[string][]entry{}, fnSeen: true}
	return probe.prop(p)
}

// The prefixes of the generated entry ids, by map.
var idPrefix = map[string]string{
	"nicknames": "k", "organizations": "o", "titles": "t", "emails": "e", "phones": "p", "addresses": "a",
	"onlineServices": "s", "links": "l", "media": "m", "anniversaries": "d", "notes": "n", "preferredLanguages": "g",
	"calendars": "c", "schedulingAddresses": "h", "cryptoKeys": "y", "directories": "r", "personalInfo": "i",
}

func (r *reader) add(mapName string, c common, obj map[string]any) {
	c.apply(obj)
	r.entries[mapName] = append(r.entries[mapName], entry{propID: c.propID, obj: obj})
}

// assignIDs gives every entry its id: its PROP-ID when that is an Id and not taken, else the map's letter and the
// first number free.
func (r *reader) assignIDs() {
	for name, list := range r.entries {
		m := map[string]any{}
		own := make([]bool, len(list))
		for i, e := range list {
			if e.propID != "" && m[e.propID] == nil {
				m[e.propID], own[i] = e.obj, true
			}
		}
		n := 0
		for i, e := range list {
			if own[i] {
				continue
			}
			var id string
			for id == "" || m[id] != nil {
				n++
				id = idPrefix[name] + strconv.Itoa(n)
			}
			m[id] = e.obj
		}
		r.out[name] = m
	}
}

// common is what the parameters every mapped property may have say.
type common struct {
	contexts map[string]any
	pref     int
	propID   string
	label    string
	params   map[string]any
}

func (c common) apply(obj map[string]any) {
	if len(c.contexts) > 0 {
		obj["contexts"] = c.contexts
	}
	if c.pref > 0 {
		obj["pref"] = c.pref
	}
	if c.label != "" {
		obj["label"] = c.label
	}
	if len(c.params) > 0 {
		obj["vCardParams"] = c.params
	}
}

// common reads p's parameters: TYPE (home and work as contexts, pref in 3.0, and what typeFn takes), PREF,
// PROP-ID and the group's label; those named in skip are taken by the caller; the rest go to vCardParams.
func (r *reader) common(p *vcard.Property, typeFn func(string) bool, skip ...string) common {
	c := common{contexts: map[string]any{}, params: map[string]any{}}
	var rest []string
	for _, prm := range p.Params {
		switch {
		case slices.Contains(skip, prm.Name):
		case prm.Name == "TYPE":
			for _, v := range prm.Values {
				for _, one := range strings.Split(v, ",") {
					t := lower(strings.TrimSpace(one))
					switch {
					case t == "":
					case t == "pref" && !r.v4:
						if c.pref == 0 {
							c.pref = 1
						}
					case t == "home":
						c.contexts["private"] = true
					case t == "work":
						c.contexts["work"] = true
					case typeFn != nil && typeFn(t):
					default:
						rest = append(rest, one)
					}
				}
			}
		case prm.Name == "PREF" && len(prm.Values) == 1:
			if n, err := strconv.Atoi(prm.Values[0]); err == nil && n >= 1 && n <= 100 {
				c.pref = n
			}
		case prm.Name == "PROP-ID" && len(prm.Values) == 1 && validID(prm.Values[0]):
			c.propID = prm.Values[0]
		default:
			c.params[lower(prm.Name)] = paramValue(prm.Values)
		}
	}
	if len(rest) > 0 {
		c.params["type"] = paramValue(rest)
	}
	if p.Group != "" {
		c.params["group"] = p.Group
		g := lower(p.Group)
		if l, ok := r.labels[g]; ok && !r.labelled[g] {
			c.label = l
			r.labelled[g] = true
		}
	}
	return c
}

func paramValue(vals []string) any {
	if len(vals) == 1 {
		return vals[0]
	}
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}

// keep puts a property that does not map into vCardProps: [name, parameters, "unknown", the value as written].
func (r *reader) keep(p *vcard.Property) {
	params := map[string]any{}
	for _, prm := range p.Params {
		params[lower(prm.Name)] = paramValue(prm.Values)
	}
	if p.Group != "" {
		params["group"] = p.Group
	}
	r.props = append(r.props, []any{lower(p.Name), params, "unknown", p.Value})
}

// text is a text value unescaped; uri a URI value, unescaped in a 3.0 card, whose writers escape ':'.
func text(p *vcard.Property) string { return vcard.UnescapeText(p.Value) }

func (r *reader) uri(p *vcard.Property) string {
	if r.v4 {
		return p.Value
	}
	return vcard.UnescapeText(p.Value)
}

func valueType(p *vcard.Property) string {
	v, _ := p.Param("VALUE")
	return lower(v)
}

// needValue are the properties whose JSContact form requires their value: one that is empty does not map.
var needValue = map[string]bool{
	"UID": true, "KIND": true, "X-ADDRESSBOOKSERVER-KIND": true, "LANGUAGE": true, "EMAIL": true, "TEL": true, "TITLE": true, "ROLE": true,
	"IMPP": true, "SOCIALPROFILE": true, "X-SOCIALPROFILE": true, "URL": true, "CONTACT-URI": true, "PHOTO": true, "LOGO": true,
	"SOUND": true, "LANG": true, "CALURI": true, "FBURL": true, "CALADRURI": true, "KEY": true, "SOURCE": true,
	"ORG-DIRECTORY": true, "EXPERTISE": true, "HOBBY": true, "INTEREST": true, "MEMBER": true, "X-ADDRESSBOOKSERVER-MEMBER": true,
}

// prop maps one property; false when it does not map (it is then kept).
func (r *reader) prop(p *vcard.Property) bool {
	if needValue[p.Name] && vcard.UnescapeText(p.Value) == "" {
		return false
	}
	switch p.Name {
	case "UID":
		r.out["uid"] = p.Value
	case "KIND", "X-ADDRESSBOOKSERVER-KIND":
		if p.Name == "X-ADDRESSBOOKSERVER-KIND" && r.v4 || r.out["kind"] != nil {
			return false
		}
		k := lower(text(p))
		if !slices.Contains(cardKinds, k) {
			return false
		}
		r.out["kind"] = k
	case "MEMBER", "X-ADDRESSBOOKSERVER-MEMBER":
		if p.Name == "X-ADDRESSBOOKSERVER-MEMBER" && r.v4 || p.Value == "" {
			return false
		}
		m, _ := r.out["members"].(map[string]any)
		if m == nil {
			m = map[string]any{}
			r.out["members"] = m
		}
		m[r.uri(p)] = true
	case "PRODID":
		r.out["prodId"] = text(p)
	case "REV", "CREATED":
		ts, ok := timestamp(p.Value)
		key := map[string]string{"REV": "updated", "CREATED": "created"}[p.Name]
		if !ok || r.out[key] != nil {
			return false
		}
		r.out[key] = ts
	case "LANGUAGE":
		if r.out["language"] != nil {
			return false
		}
		r.out["language"] = p.Value
	case "FN":
		if d, _ := p.Param("DERIVED"); strings.EqualFold(d, "true") {
			return true // made by a writer from the other properties: not a name of its own
		}
		if r.fnSeen {
			return false
		}
		r.fnSeen = true
		if t := text(p); t != "" {
			r.name()["full"] = t
		}
	case "N":
		return r.n(p)
	case "NICKNAME":
		list, err := vcard.SplitList(p.Value)
		if err != nil {
			return false
		}
		c := r.common(p, nil)
		for _, n := range list {
			if n = strings.TrimSpace(n); n != "" {
				r.add("nicknames", c, map[string]any{"@type": "Nickname", "name": n})
				c.propID, c.label = "", ""
			}
		}
	case "ORG":
		return r.org(p)
	case "TITLE", "ROLE":
		kind := map[string]string{"TITLE": "title", "ROLE": "role"}[p.Name]
		r.add("titles", r.common(p, nil), map[string]any{"@type": "Title", "kind": kind, "name": text(p)})
	case "EMAIL":
		r.add("emails", r.common(p, nil), map[string]any{"@type": "EmailAddress", "address": text(p)})
	case "TEL":
		features := map[string]any{}
		c := r.common(p, func(t string) bool {
			if f, ok := phoneFeatures[t]; ok {
				features[f] = true
				return true
			}
			return false
		}, "VALUE")
		number := text(p)
		if valueType(p) == "uri" {
			number = p.Value
		}
		obj := map[string]any{"@type": "Phone", "number": number}
		if len(features) > 0 {
			obj["features"] = features
		}
		r.add("phones", c, obj)
	case "ADR":
		return r.adr(p)
	case "IMPP":
		r.add("onlineServices", r.common(p, nil), map[string]any{"@type": "OnlineService", "uri": r.uri(p), "vCardName": "impp"})
	case "SOCIALPROFILE", "X-SOCIALPROFILE":
		obj := map[string]any{"@type": "OnlineService"}
		var c common
		if p.Name == "SOCIALPROFILE" {
			c = r.common(p, nil, "SERVICE-TYPE", "VALUE")
			if s, ok := p.Param("SERVICE-TYPE"); ok {
				obj["service"] = s
			}
		} else {
			service := ""
			c = r.common(p, func(t string) bool {
				if service == "" {
					service = t
					return true
				}
				return false
			}, "X-USER", "VALUE")
			if service != "" {
				obj["service"] = service
			}
			if u, ok := p.Param("X-USER"); ok {
				obj["user"] = u
			}
		}
		if valueType(p) == "text" {
			obj["user"] = text(p)
		} else {
			obj["uri"] = r.uri(p)
		}
		r.add("onlineServices", c, obj)
	case "URL", "CONTACT-URI":
		c := r.common(p, nil, "MEDIATYPE", "VALUE")
		obj := map[string]any{"@type": "Link", "uri": r.uri(p)}
		if p.Name == "CONTACT-URI" {
			obj["kind"] = "contact"
		}
		mediaType(p, obj)
		r.add("links", c, obj)
	case "PHOTO", "LOGO", "SOUND":
		return r.media(p)
	case "BDAY", "ANNIVERSARY", "DEATHDATE":
		if valueType(p) == "text" {
			return false
		}
		date, ok := dateOf(p)
		if !ok {
			return false
		}
		r.add("anniversaries", r.common(p, nil, "VALUE", "X-APPLE-OMIT-YEAR", "CALSCALE"), map[string]any{"@type": "Anniversary", "kind": anniversaryKind[p.Name], "date": date})
	case "CATEGORIES":
		list, err := vcard.SplitList(p.Value)
		if err != nil {
			return false
		}
		k, _ := r.out["keywords"].(map[string]any)
		if k == nil {
			k = map[string]any{}
		}
		for _, v := range list {
			if v = strings.TrimSpace(v); v != "" {
				k[v] = true
			}
		}
		if len(k) > 0 {
			r.out["keywords"] = k
		}
	case "NOTE":
		r.add("notes", r.common(p, nil), map[string]any{"@type": "Note", "note": text(p)})
	case "LANG":
		r.add("preferredLanguages", r.common(p, nil, "VALUE"), map[string]any{"@type": "LanguagePref", "language": p.Value})
	case "RELATED":
		key := p.Value
		if valueType(p) == "text" {
			key = text(p)
		} else if !r.v4 {
			key = r.uri(p)
		}
		relation := map[string]any{}
		c := r.common(p, func(t string) bool {
			relation[t] = true
			return true
		}, "VALUE")
		if t, ok := r.out["relatedTo"].(map[string]any); ok && t[key] != nil || key == "" {
			return false
		}
		obj := map[string]any{"@type": "Relation"}
		if len(relation) > 0 {
			obj["relation"] = relation
		}
		// relatedTo has no contexts, pref or label of its own; what TYPE said that is not a relation is gone
		if len(c.params) > 0 {
			obj["vCardParams"] = c.params
		}
		t, _ := r.out["relatedTo"].(map[string]any)
		if t == nil {
			t = map[string]any{}
			r.out["relatedTo"] = t
		}
		t[key] = obj
	case "CALURI", "FBURL":
		kind := map[string]string{"CALURI": "calendar", "FBURL": "freeBusy"}[p.Name]
		obj := map[string]any{"@type": "Calendar", "kind": kind, "uri": r.uri(p)}
		mediaType(p, obj)
		r.add("calendars", r.common(p, nil, "MEDIATYPE", "VALUE"), obj)
	case "CALADRURI":
		r.add("schedulingAddresses", r.common(p, nil, "VALUE"), map[string]any{"@type": "SchedulingAddress", "uri": r.uri(p)})
	case "KEY":
		if valueType(p) == "text" || !r.v4 && p.ParamValues("ENCODING") != nil {
			return false
		}
		obj := map[string]any{"@type": "CryptoKey", "uri": r.uri(p)}
		mediaType(p, obj)
		r.add("cryptoKeys", r.common(p, nil, "MEDIATYPE", "VALUE"), obj)
	case "SOURCE", "ORG-DIRECTORY":
		kind := map[string]string{"SOURCE": "entry", "ORG-DIRECTORY": "directory"}[p.Name]
		obj := map[string]any{"@type": "Directory", "kind": kind, "uri": r.uri(p)}
		mediaType(p, obj)
		r.add("directories", r.common(p, nil, "MEDIATYPE", "VALUE"), obj)
	case "EXPERTISE", "HOBBY", "INTEREST":
		obj := map[string]any{"@type": "PersonalInfo", "kind": personalKinds[p.Name], "value": text(p)}
		if l, ok := p.Param("LEVEL"); ok {
			if lv, ok := levelFrom[lower(l)]; ok {
				obj["level"] = lv
			}
		}
		r.add("personalInfo", r.common(p, nil, "LEVEL"), obj)
	default:
		return false
	}
	return true
}

// The levels of personal information: those of EXPERTISE, then those of HOBBY and INTEREST.
var levelFrom = map[string]string{"beginner": "low", "average": "medium", "expert": "high", "low": "low", "medium": "medium", "high": "high"}

func mediaType(p *vcard.Property, obj map[string]any) {
	if mt, ok := p.Param("MEDIATYPE"); ok && mt != "" {
		obj["mediaType"] = mt
	}
}

func (r *reader) name() map[string]any {
	n, _ := r.out["name"].(map[string]any)
	if n == nil {
		n = map[string]any{"@type": "Name"}
		r.out["name"] = n
	}
	return n
}

// sortAs reads SORT-AS: its values, which writers give as one quoted list or as several.
func sortAs(p *vcard.Property) []string {
	vals := p.ParamValues("SORT-AS")
	if vals == nil {
		return nil
	}
	return strings.Split(strings.Join(vals, ","), ",")
}

func (r *reader) n(p *vcard.Property) bool {
	comps, err := vcard.SplitStructured(p.Value)
	if err != nil || r.out["name"] != nil && r.name()["components"] != nil {
		return false
	}
	var list []any
	for _, i := range nameOrder {
		if i >= len(comps) {
			continue
		}
		for _, v := range comps[i] {
			if v = strings.TrimSpace(v); v != "" {
				list = append(list, map[string]any{"@type": "NameComponent", "kind": nKinds[i], "value": v})
			}
		}
	}
	c := r.common(p, nil, "SORT-AS")
	sort := map[string]any{}
	for i, v := range sortAs(p) {
		if i < len(nKinds) && strings.TrimSpace(v) != "" {
			sort[nKinds[i]] = strings.TrimSpace(v)
		}
	}
	if len(list) == 0 && len(sort) == 0 && len(c.params) == 0 {
		return true // an empty N, as 3.0 cards must have one: nothing to say
	}
	n := r.name()
	if len(list) > 0 {
		n["components"] = list
	}
	if len(sort) > 0 {
		n["sortAs"] = sort
	}
	if len(c.params) > 0 {
		n["vCardParams"] = c.params
	}
	return true
}

func (r *reader) org(p *vcard.Property) bool {
	comps, err := vcard.SplitStructured(p.Value)
	if err != nil {
		return false
	}
	obj := map[string]any{"@type": "Organization"}
	if name := strings.Join(comps[0], ","); name != "" {
		obj["name"] = name
	}
	sa := sortAs(p)
	if len(sa) > 0 && sa[0] != "" {
		obj["sortAs"] = sa[0]
	}
	var units []any
	for i, comp := range comps[1:] {
		u := map[string]any{"@type": "OrgUnit", "name": strings.Join(comp, ",")}
		if i+1 < len(sa) && sa[i+1] != "" {
			u["sortAs"] = sa[i+1]
		}
		units = append(units, u)
	}
	if len(units) > 0 {
		obj["units"] = units
	}
	if obj["name"] == nil && len(units) == 0 {
		return false
	}
	r.add("organizations", r.common(p, nil, "SORT-AS"), obj)
	return true
}

func (r *reader) adr(p *vcard.Property) bool {
	comps, err := vcard.SplitStructured(p.Value)
	if err != nil {
		return false
	}
	obj := map[string]any{"@type": "Address"}
	var list []any
	for i, comp := range comps {
		if i >= len(adrKinds) {
			break
		}
		for _, v := range comp {
			if v = strings.TrimSpace(v); v != "" {
				list = append(list, map[string]any{"@type": "AddressComponent", "kind": adrKinds[i], "value": v})
			}
		}
	}
	if len(list) > 0 {
		obj["components"] = list
	}
	for param, key := range map[string]string{"LABEL": "full", "CC": "countryCode", "GEO": "coordinates", "TZ": "timeZone"} {
		if v, ok := p.Param(param); ok && v != "" {
			if param == "LABEL" {
				v = vcard.UnescapeText(v) // RFC 6350's own example writes the line breaks of LABEL as \n
			}
			obj[key] = v
		}
	}
	c := r.common(p, func(t string) bool {
		if addressContexts[t] {
			return true
		}
		return false
	}, "LABEL", "CC", "GEO", "TZ")
	for _, t := range p.ParamValues("TYPE") {
		for _, one := range strings.Split(t, ",") {
			if t := lower(strings.TrimSpace(one)); addressContexts[t] {
				c.contexts[t] = true
			}
		}
	}
	r.add("addresses", c, obj)
	return true
}

func (r *reader) media(p *vcard.Property) bool {
	kind := mediaKinds[p.Name]
	obj := map[string]any{"@type": "Media", "kind": kind}
	skip := []string{"VALUE", "MEDIATYPE"}
	if enc, ok := p.Param("ENCODING"); ok {
		if r.v4 || !strings.EqualFold(enc, "b") {
			return false
		}
		// a 3.0 card's inline data (ENCODING=b;TYPE=JPEG) becomes a data: URI
		sub := "octet-stream"
		if t, ok := p.Param("TYPE"); ok && t != "" && !strings.ContainsAny(t, ",;/ ") {
			sub = lower(t)
		}
		top := "image"
		if kind == "sound" {
			top = "audio"
		}
		obj["uri"] = "data:" + top + "/" + sub + ";base64," + p.Value
		skip = append(skip, "ENCODING", "TYPE")
	} else {
		obj["uri"] = r.uri(p)
	}
	mediaType(p, obj)
	r.add("media", r.common(p, nil, skip...), obj)
	return true
}

// dateOf reads BDAY, ANNIVERSARY or DEATHDATE as a PartialDate (a date, any part of which may be missing) or a
// Timestamp (a complete date and time with a zone). A date with a time but no zone does not map. Apple's 3.0
// cards write a birthday without a year as 1604 with X-APPLE-OMIT-YEAR=1604.
func dateOf(p *vcard.Property) (map[string]any, bool) {
	d, err := vcard.ParseDateAndOrTime(p.Value)
	if err != nil || !d.HasDate() {
		return nil, false
	}
	if y, ok := p.Param("X-APPLE-OMIT-YEAR"); ok && y == strconv.Itoa(d.Year) && d.Month >= 0 && d.Day >= 0 {
		d.Year = -1
	}
	if !d.HasTime() {
		out := map[string]any{"@type": "PartialDate"}
		if d.Year >= 0 {
			out["year"] = d.Year
		}
		if d.Month >= 0 {
			out["month"] = d.Month
		}
		if d.Day >= 0 {
			out["day"] = d.Day
		}
		if cs, ok := p.Param("CALSCALE"); ok && cs != "" {
			out["calendarScale"] = lower(cs)
		}
		return out, true
	}
	if d.Year < 0 || d.Month < 0 || d.Day < 0 || d.Hour < 0 || d.Minute < 0 || d.Second < 0 || !d.UTC && !d.HasOffset {
		return nil, false
	}
	t := time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, 0, time.UTC).Add(-time.Duration(d.Offset) * time.Minute)
	return map[string]any{"@type": "Timestamp", "utc": t.Format(utcLayout)}, true
}

const utcLayout = "2006-01-02T15:04:05Z"

// timestamp reads a TIMESTAMP as a UTCDateTime; one without a zone is read as UTC.
func timestamp(s string) (string, bool) {
	d, err := vcard.ParseTimestamp(s)
	if err != nil {
		return "", false
	}
	t := time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, 0, time.UTC)
	if d.HasOffset {
		t = t.Add(-time.Duration(d.Offset) * time.Minute)
	}
	if t.Year() < 1 || t.Year() > 9999 {
		return "", false
	}
	return t.Format(utcLayout), true
}

// jsprop applies a JSPROP property (RFC 9555 section 2.15.2): a JSContact property with no vCard form, as JSON
// under the name its JSPTR gives. Only a top-level property that nothing else gave is taken; any other is kept as
// a vCard property.
func (r *reader) jsprop(p *vcard.Property) {
	ptr, ok := p.Param("JSPTR")
	name := unescapePointer(ptr)
	raw := text(p)
	var v any
	if !ok || name == "" || strings.Contains(ptr, "/") || reserved[name] || r.out[name] != nil || !json.Valid([]byte(raw)) || !shallow([]byte(raw), MaxDepth) || json.Unmarshal([]byte(raw), &v) != nil {
		r.keep(p)
		if len(r.props) > 0 {
			r.out["vCardProps"] = r.props
		}
		return
	}
	r.out[name] = v
}

// reserved are the properties JSPROP may not give: those that map to vCard properties, and JMAP's own.
var reserved = map[string]bool{
	"@type": true, "version": true, "uid": true, "kind": true, "members": true, "prodId": true, "updated": true, "created": true,
	"language": true, "name": true, "nicknames": true, "organizations": true, "titles": true, "emails": true, "phones": true,
	"addresses": true, "onlineServices": true, "links": true, "media": true, "anniversaries": true, "keywords": true, "notes": true,
	"preferredLanguages": true, "relatedTo": true, "calendars": true, "schedulingAddresses": true, "cryptoKeys": true,
	"directories": true, "personalInfo": true, "vCardProps": true, "vCardParams": true, "id": true, "addressBookIds": true,
}

// unescapePointer reads one reference token of a JSON pointer (RFC 6901): ~1 is "/", ~0 is "~".
func unescapePointer(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
}

// shallow reports whether JSON text nests at most max deep.
func shallow(b []byte, max int) bool {
	depth, inString, escaped := 0, false, false
	for _, c := range b {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			if depth++; depth > max {
				return false
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return true
}
