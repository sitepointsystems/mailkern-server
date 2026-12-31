// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// A contact of the address book store as the Contacts class shows it ([MS-ASCNTC], work item #780). The card is the
// vCard CardDAV and JMAP keep (3.0 or 4.0); this file reads it into the flat set of fields ActiveSync has, and writes
// a device's change back into it.
//
// A change is a merge, not a new card: each field the device sends is compared with the field as the card shows it
// now, and only a field that differs touches the card. Properties ActiveSync has no field for (a fourth e-mail
// address, a related person, X- properties, groups and parameters) are kept as they are. So a card read on the device
// and sent back unchanged is not written at all, and the bytes CardDAV serves stay the same.
//
// Which property is which field:
//
//	N                         LastName, FirstName, MiddleName, Title (the prefix), Suffix
//	FN                        FileAs, sent but not read back (the card's FN is made from the names when they change)
//	NICKNAME                  Contacts2:NickName
//	ORG                       CompanyName, Department
//	TITLE                     JobTitle
//	EMAIL (the first three)   Email1Address, Email2Address, Email3Address
//	TEL by its TYPE           MobilePhoneNumber (cell), BusinessPhoneNumber and Business2PhoneNumber (work),
//	                          HomePhoneNumber and Home2PhoneNumber (home or none), BusinessFaxNumber (work fax),
//	                          HomeFaxNumber (fax), PagerNumber, CarPhoneNumber, Contacts2:CompanyMainPhone (main)
//	ADR by its TYPE           Business… (work), Home… (home), Other… (any other): street, city, state, postal code,
//	                          country; the post office box and the extended address are kept as they are
//	BDAY, ANNIVERSARY         Birthday, Anniversary (X-ANNIVERSARY in 3.0)
//	URL (the first)           WebPage
//	NOTE                      the body (AirSyncBase:Body, plain text)
//	CATEGORIES                Categories
//	PHOTO                     Picture, when it is inline and at most maxPicture bytes
//	IMPP (the first three)    Contacts2:IMAddress, IMAddress2, IMAddress3
//	RELATED;TYPE=spouse       Spouse (X-SPOUSE in 3.0)
//	X-ASSISTANT, X-MANAGER    AssistantName, Contacts2:ManagerName
//	X-PHONETIC-FIRST-NAME, X-PHONETIC-LAST-NAME   YomiFirstName, YomiLastName

// maxPicture is the largest photo given to a device, decoded ([MS-ASCNTC] 2.2.2.56: 48 KB).
const maxPicture = 48 << 10

// fields is an item as ActiveSync flattens it: element name to value. A list (Categories) is its values joined with
// listSep; the body is under "Body".
type fields map[string]string

const listSep = "\x1f"

// contactOrder is the order the fields are written in.
var contactOrder = []string{
	"Contacts:Anniversary", "Contacts:AssistantName", "Contacts:Birthday", "Contacts:Business2PhoneNumber",
	"Contacts:BusinessAddressCity", "Contacts:BusinessAddressCountry", "Contacts:BusinessAddressPostalCode",
	"Contacts:BusinessAddressState", "Contacts:BusinessAddressStreet", "Contacts:BusinessFaxNumber",
	"Contacts:BusinessPhoneNumber", "Contacts:CarPhoneNumber", "Contacts:Categories", "Contacts:CompanyName",
	"Contacts:Department", "Contacts:Email1Address", "Contacts:Email2Address", "Contacts:Email3Address",
	"Contacts:FileAs", "Contacts:FirstName", "Contacts:Home2PhoneNumber", "Contacts:HomeAddressCity",
	"Contacts:HomeAddressCountry", "Contacts:HomeAddressPostalCode", "Contacts:HomeAddressState",
	"Contacts:HomeAddressStreet", "Contacts:HomeFaxNumber", "Contacts:HomePhoneNumber", "Contacts:JobTitle",
	"Contacts:LastName", "Contacts:MiddleName", "Contacts:MobilePhoneNumber", "Contacts:OtherAddressCity",
	"Contacts:OtherAddressCountry", "Contacts:OtherAddressPostalCode", "Contacts:OtherAddressState",
	"Contacts:OtherAddressStreet", "Contacts:PagerNumber", "Contacts:Spouse", "Contacts:Suffix", "Contacts:Title",
	"Contacts:WebPage", "Contacts:YomiFirstName", "Contacts:YomiLastName", "Contacts:Picture",
	"Contacts2:IMAddress", "Contacts2:IMAddress2", "Contacts2:IMAddress3", "Contacts2:ManagerName",
	"Contacts2:CompanyMainPhone", "Contacts2:NickName",
}

// contactFields are the fields a device may change; FileAs is not among them (see above).
var contactFields = func() map[string]bool {
	m := map[string]bool{"Body": true}
	for _, k := range contactOrder {
		if k != "Contacts:FileAs" {
			m[k] = true
		}
	}
	return m
}()

// slot is where a field lives in a card: a property, and for a structured one its component; -1 for a whole value.
type slot struct {
	prop, comp int
}

// The components of the structured properties.
var (
	nameComps = map[string]int{"Contacts:LastName": 0, "Contacts:FirstName": 1, "Contacts:MiddleName": 2, "Contacts:Title": 3, "Contacts:Suffix": 4}
	orgComps  = map[string]int{"Contacts:CompanyName": 0, "Contacts:Department": 1}
	adrComps  = map[string]int{"Street": 2, "City": 3, "State": 4, "PostalCode": 5, "Country": 6}
)

// The single-valued properties, by field.
var simpleProps = map[string]string{
	"Contacts:JobTitle": "TITLE", "Contacts:WebPage": "URL", "Body": "NOTE", "Contacts2:NickName": "NICKNAME",
	"Contacts:AssistantName": "X-ASSISTANT", "Contacts2:ManagerName": "X-MANAGER",
	"Contacts:YomiFirstName": "X-PHONETIC-FIRST-NAME", "Contacts:YomiLastName": "X-PHONETIC-LAST-NAME",
}

// phoneSlots are the fields a TEL fills, by its kind, in order.
var phoneSlots = map[string][]string{
	"cell":  {"Contacts:MobilePhoneNumber"},
	"wfax":  {"Contacts:BusinessFaxNumber"},
	"fax":   {"Contacts:HomeFaxNumber", "Contacts:BusinessFaxNumber"},
	"pager": {"Contacts:PagerNumber"},
	"car":   {"Contacts:CarPhoneNumber"},
	"main":  {"Contacts2:CompanyMainPhone"},
	"work":  {"Contacts:BusinessPhoneNumber", "Contacts:Business2PhoneNumber"},
	"home":  {"Contacts:HomePhoneNumber", "Contacts:Home2PhoneNumber"},
}

// phoneType is the TYPE a new TEL gets for a field, in 4.0 spelling.
var phoneType = map[string][]string{
	"Contacts:MobilePhoneNumber": {"cell"}, "Contacts:BusinessFaxNumber": {"work", "fax"},
	"Contacts:HomeFaxNumber": {"home", "fax"}, "Contacts:PagerNumber": {"pager"}, "Contacts:CarPhoneNumber": {"car"},
	"Contacts2:CompanyMainPhone": {"x-main"}, "Contacts:BusinessPhoneNumber": {"work", "voice"},
	"Contacts:Business2PhoneNumber": {"work", "voice"}, "Contacts:HomePhoneNumber": {"home", "voice"},
	"Contacts:Home2PhoneNumber": {"home", "voice"},
}

func lowerTypes(p *vcard.Property) map[string]bool {
	out := map[string]bool{}
	for _, v := range p.ParamValues("TYPE") {
		for _, t := range strings.Split(v, ",") {
			out[strings.ToLower(strings.TrimSpace(t))] = true
		}
	}
	return out
}

func phoneKind(p *vcard.Property) string {
	t := lowerTypes(p)
	switch {
	case t["cell"] || t["mobile"] || t["iphone"]:
		return "cell"
	case t["fax"] && t["work"]:
		return "wfax"
	case t["fax"]:
		return "fax"
	case t["pager"]:
		return "pager"
	case t["car"]:
		return "car"
	case t["main"] || t["x-main"] || t["main-number"]:
		return "main"
	case t["work"]:
		return "work"
	}
	return "home"
}

func adrKind(p *vcard.Property) string {
	t := lowerTypes(p)
	switch {
	case t["work"]:
		return "Business"
	case t["home"]:
		return "Home"
	}
	return "Other"
}

// cardSlots finds the property (and component) of every field in the card.
func cardSlots(c *vcard.Card) map[string]slot {
	s := map[string]slot{}
	put := func(k string, sl slot) {
		if _, ok := s[k]; !ok {
			s[k] = sl
		}
	}
	emails, ims := 0, 0
	for i := range c.Props {
		p := &c.Props[i]
		switch p.Name {
		case "N":
			for k, ci := range nameComps {
				put(k, slot{i, ci})
			}
		case "ORG":
			for k, ci := range orgComps {
				put(k, slot{i, ci})
			}
		case "ADR":
			kind := adrKind(p)
			if _, taken := s["Contacts:"+kind+"AddressCity"]; !taken {
				for part, ci := range adrComps {
					put("Contacts:"+kind+"Address"+part, slot{i, ci})
				}
			}
		case "EMAIL":
			if emails < 3 {
				emails++
				put("Contacts:Email"+string(rune('0'+emails))+"Address", slot{i, -1})
			}
		case "IMPP":
			if ims < 3 {
				ims++
				k := "Contacts2:IMAddress"
				if ims > 1 {
					k += string(rune('0' + ims))
				}
				put(k, slot{i, -1})
			}
		case "TEL":
			for _, k := range phoneSlots[phoneKind(p)] {
				if _, taken := s[k]; !taken {
					s[k] = slot{i, -1}
					break
				}
			}
		case "BDAY":
			put("Contacts:Birthday", slot{i, -1})
		case "ANNIVERSARY", "X-ANNIVERSARY":
			put("Contacts:Anniversary", slot{i, -1})
		case "CATEGORIES":
			put("Contacts:Categories", slot{i, -1})
		case "PHOTO":
			put("Contacts:Picture", slot{i, -1})
		case "X-SPOUSE":
			put("Contacts:Spouse", slot{i, -1})
		case "RELATED":
			if lowerTypes(p)["spouse"] {
				put("Contacts:Spouse", slot{i, -1})
			}
		case "FN":
			put("Contacts:FileAs", slot{i, -1})
		default:
			for k, name := range simpleProps {
				if p.Name == name {
					put(k, slot{i, -1})
				}
			}
		}
	}
	return s
}

// cardFields reads the card's fields.
func cardFields(c *vcard.Card) fields {
	f := fields{}
	set := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			f[k] = v
		}
	}
	for k, sl := range cardSlots(c) {
		p := &c.Props[sl.prop]
		if sl.comp >= 0 {
			comps, err := vcard.SplitStructured(p.Value)
			if err == nil && sl.comp < len(comps) {
				set(k, strings.Join(comps[sl.comp], " "))
			}
			continue
		}
		switch k {
		case "Contacts:Birthday", "Contacts:Anniversary":
			if d, ok := cardDate(p.Value); ok {
				f[k] = d.Format("2006-01-02") + "T12:00:00.000Z"
			}
		case "Contacts:Categories":
			var all []string
			for _, q := range c.PropsNamed("CATEGORIES") {
				vals, err := vcard.SplitList(q.Value)
				if err != nil {
					continue
				}
				for _, v := range vals {
					if v = strings.TrimSpace(v); v != "" && !slices.Contains(all, v) {
						all = append(all, v)
					}
				}
			}
			set(k, strings.Join(all, listSep))
		case "Contacts:Picture":
			if b, ok := cardPhoto(p); ok && len(b) <= maxPicture {
				f[k] = base64.StdEncoding.EncodeToString(b)
			}
		case "Contacts:Spouse":
			set(k, strings.TrimPrefix(vcard.UnescapeText(p.Value), "urn:uuid:"))
		case "Contacts2:NickName":
			if vals, err := vcard.SplitList(p.Value); err == nil {
				set(k, strings.Join(vals, ", "))
			}
		default:
			v := vcard.UnescapeText(p.Value)
			if p.Name == "TEL" {
				v = strings.TrimPrefix(v, "tel:")
			}
			if p.Name == "EMAIL" {
				v = strings.TrimPrefix(v, "mailto:")
			}
			set(k, v)
		}
	}
	return f
}

// cardDate reads a BDAY or ANNIVERSARY with a full date; a date without a year cannot be given to a device.
func cardDate(v string) (time.Time, bool) {
	d, err := vcard.ParseDateAndOrTime(strings.TrimSpace(v))
	if err != nil || d.Year < 1 || d.Month < 1 || d.Day < 1 {
		return time.Time{}, false
	}
	return time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC), true
}

// cardPhoto is an inline PHOTO's bytes: a data: URI (4.0) or base64 with ENCODING=b (3.0).
func cardPhoto(p *vcard.Property) ([]byte, bool) {
	v := strings.TrimSpace(p.Value)
	if rest, ok := strings.CutPrefix(v, "data:"); ok {
		meta, data, ok := strings.Cut(rest, ",")
		if !ok || !strings.HasSuffix(strings.ToLower(meta), ";base64") {
			return nil, false
		}
		v = data
	} else if enc, _ := p.Param("ENCODING"); !strings.EqualFold(enc, "b") && !strings.EqualFold(enc, "base64") {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, v))
	return b, err == nil && len(b) > 0
}

// deviceContact reads the fields of a device's ApplicationData.
func deviceContact(app *Node) fields {
	f := fields{}
	for _, c := range app.childrenOrNil() {
		switch {
		case c.Name == "AirSyncBase:Body":
			f["Body"] = bodyText(c) // "" clears the note; a Body left out leaves it (mergeContact)
		case c.Name == "Contacts:Categories":
			var vals []string
			for _, cat := range c.Children {
				if v := strings.TrimSpace(cat.Text); cat.Name == "Contacts:Category" && v != "" && !slices.Contains(vals, v) {
					vals = append(vals, v)
				}
			}
			if len(vals) > 0 {
				f["Contacts:Categories"] = strings.Join(vals, listSep)
			}
		case c.Name == "Contacts:Picture":
			if v := strings.TrimSpace(c.Text); v != "" {
				f[c.Name] = v
			}
		case strings.HasPrefix(c.Name, "Contacts:") || strings.HasPrefix(c.Name, "Contacts2:"):
			if v := strings.TrimSpace(c.Text); v != "" && len(c.Children) == 0 {
				f[c.Name] = v
			}
		}
	}
	return f
}

// bodyText is the text of an AirSyncBase:Body a device sent: plain text as it is, HTML made text.
func bodyText(b *Node) string {
	d := b.ChildText("AirSyncBase:Data")
	if b.ChildText("AirSyncBase:Type") == "2" {
		d = mailtext.HTMLToLines(d)
	}
	return strings.TrimSpace(strings.ReplaceAll(d, "\r\n", "\n"))
}

// sameField compares a field as a device sent it with the field as the card shows it.
func sameField(k, a, b string) bool {
	switch k {
	case "Contacts:Birthday", "Contacts:Anniversary":
		da, oka := deviceDate(a)
		db, okb := deviceDate(b)
		return oka == okb && da.Equal(db)
	case "Contacts:Picture":
		x, err1 := base64.StdEncoding.DecodeString(a)
		y, err2 := base64.StdEncoding.DecodeString(b)
		return err1 == nil && err2 == nil && string(x) == string(y)
	case "Contacts:Email1Address", "Contacts:Email2Address", "Contacts:Email3Address":
		return strings.EqualFold(bareAddress(a), bareAddress(b))
	}
	return strings.ReplaceAll(a, "\r\n", "\n") == strings.ReplaceAll(b, "\r\n", "\n")
}

// deviceDate reads a birthday or anniversary a device sent. Devices send the local midnight of the day in UTC, so a
// time of 13:00 or later is the next day.
func deviceDate(s string) (time.Time, bool) {
	t, ok := parseEASTime(s)
	if !ok {
		return time.Time{}, false
	}
	t = t.UTC()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	if t.Hour() >= 13 {
		d = d.AddDate(0, 0, 1)
	}
	return d, true
}

// parseEASTime reads the two forms of date and time ActiveSync uses: 2026-12-11T09:00:00.000Z and 20261211T090000Z.
func parseEASTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05Z", "20060102T150405Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// bareAddress is the address of "Name <a@b>" or of a bare a@b.
func bareAddress(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '<'); i >= 0 {
		if j := strings.IndexByte(s[i:], '>'); j > 0 {
			return strings.TrimSpace(s[i+1 : i+j])
		}
	}
	return strings.Trim(s, "\"' ")
}

// cardEditor changes a card field by field. Edits of existing properties happen in place, new properties are
// appended, and removals wait for done, so the slots stay right while it works.
type cardEditor struct {
	c       *vcard.Card
	v4      bool
	slots   map[string]slot
	groups  map[string]int // a structured property made by the editor, by "N", "ORG" or "ADR.<kind>"
	remove  map[int]bool
	changed bool
}

func newCardEditor(c *vcard.Card) *cardEditor {
	return &cardEditor{c: c, v4: c.Version() == "4.0", slots: cardSlots(c), groups: map[string]int{}, remove: map[int]bool{}}
}

func (e *cardEditor) add(p vcard.Property) int {
	e.c.Props = append(e.c.Props, p)
	e.changed = true
	return len(e.c.Props) - 1
}

func (e *cardEditor) typeParam(types ...string) []vcard.Param {
	if len(types) == 0 {
		return nil
	}
	vals := slices.Clone(types)
	if !e.v4 {
		for i := range vals {
			vals[i] = strings.ToUpper(vals[i])
		}
	}
	return []vcard.Param{{Name: "TYPE", Values: vals}}
}

// structured finds or makes the property of a structured field.
func (e *cardEditor) structured(k string) (int, int) {
	if sl, ok := e.slots[k]; ok {
		return sl.prop, sl.comp
	}
	if ci, ok := nameComps[k]; ok {
		if i, ok := e.groups["N"]; ok {
			return i, ci
		}
		i := e.add(vcard.Property{Name: "N", Value: ";;;;"})
		e.groups["N"] = i
		return i, ci
	}
	if ci, ok := orgComps[k]; ok {
		if i, ok := e.groups["ORG"]; ok {
			return i, ci
		}
		i := e.add(vcard.Property{Name: "ORG", Value: ";"})
		e.groups["ORG"] = i
		return i, ci
	}
	for _, kind := range []string{"Business", "Home", "Other"} {
		part, ok := strings.CutPrefix(k, "Contacts:"+kind+"Address")
		if !ok {
			continue
		}
		g := "ADR." + kind
		if i, ok := e.groups[g]; ok {
			return i, adrComps[part]
		}
		t := map[string]string{"Business": "work", "Home": "home", "Other": "x-other"}[kind]
		if kind == "Other" && e.v4 {
			t = ""
		}
		var params []vcard.Param
		if t != "" {
			params = e.typeParam(t)
		}
		i := e.add(vcard.Property{Name: "ADR", Params: params, Value: ";;;;;;"})
		e.groups[g] = i
		return i, adrComps[part]
	}
	return -1, -1
}

func isStructured(k string) bool {
	if _, ok := nameComps[k]; ok {
		return true
	}
	if _, ok := orgComps[k]; ok {
		return true
	}
	return strings.Contains(k, "Address") && !strings.Contains(k, "Email") && !strings.Contains(k, "IMAddress")
}

// set gives the field k the value v; "" removes it.
func (e *cardEditor) set(k, v string) {
	if isStructured(k) {
		i, ci := e.structured(k)
		if i < 0 {
			return
		}
		p := &e.c.Props[i]
		comps, err := vcard.SplitStructured(p.Value)
		if err != nil {
			return
		}
		for len(comps) <= ci {
			comps = append(comps, []string{""})
		}
		comps[ci] = []string{v}
		p.Value = vcard.JoinStructured(comps)
		e.changed = true
		return
	}
	sl, has := e.slots[k]
	if v == "" {
		if has {
			e.remove[sl.prop] = true
			e.changed = true
			if k == "Contacts:Categories" {
				for i := range e.c.Props {
					if e.c.Props[i].Name == "CATEGORIES" {
						e.remove[i] = true
					}
				}
			}
		}
		return
	}
	var p *vcard.Property
	if has {
		p = &e.c.Props[sl.prop]
	}
	switch {
	case k == "Contacts:Birthday" || k == "Contacts:Anniversary":
		d, ok := deviceDate(v)
		if !ok {
			return
		}
		val := d.Format("20060102")
		if !e.v4 {
			val = d.Format("2006-01-02")
		}
		if p != nil {
			p.Value, p.Params = val, withoutParam(p.Params, "VALUE")
		} else {
			name := "BDAY"
			if k == "Contacts:Anniversary" {
				name = "ANNIVERSARY"
				if !e.v4 {
					name = "X-ANNIVERSARY"
				}
			}
			e.add(vcard.Property{Name: name, Value: val})
		}
	case k == "Contacts:Categories":
		vals := strings.Split(v, listSep)
		esc := make([]string, len(vals))
		for i, x := range vals {
			esc[i] = vcard.EscapeText(x)
		}
		val := strings.Join(esc, ",")
		if p != nil {
			p.Value = val
			for i := range e.c.Props {
				if i != sl.prop && e.c.Props[i].Name == "CATEGORIES" {
					e.remove[i] = true
				}
			}
		} else {
			e.add(vcard.Property{Name: "CATEGORIES", Value: val})
		}
	case k == "Contacts:Picture":
		b, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(b) == 0 {
			return
		}
		np := vcard.Property{Name: "PHOTO", Params: []vcard.Param{{Name: "ENCODING", Values: []string{"b"}}, {Name: "TYPE", Values: []string{"JPEG"}}}, Value: base64.StdEncoding.EncodeToString(b)}
		if e.v4 {
			np = vcard.Property{Name: "PHOTO", Value: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(b)}
		}
		if p != nil {
			np.Group = p.Group
			*p = np
		} else {
			e.add(np)
		}
	case strings.HasPrefix(k, "Contacts:Email"):
		v = bareAddress(v)
		if p != nil {
			if strings.HasPrefix(p.Value, "mailto:") {
				v = "mailto:" + v
			}
			p.Value = vcard.EscapeText(v)
		} else {
			var params []vcard.Param
			if !e.v4 {
				params = e.typeParam("internet")
			}
			e.add(vcard.Property{Name: "EMAIL", Params: params, Value: vcard.EscapeText(v)})
		}
	case strings.HasPrefix(k, "Contacts2:IMAddress"):
		if p != nil {
			p.Value = v
		} else {
			e.add(vcard.Property{Name: "IMPP", Value: v})
		}
	case phoneType[k] != nil:
		if p != nil {
			if strings.HasPrefix(p.Value, "tel:") {
				v = "tel:" + v
			}
			p.Value = vcard.EscapeText(v)
		} else {
			e.add(vcard.Property{Name: "TEL", Params: e.typeParam(phoneType[k]...), Value: vcard.EscapeText(v)})
		}
	case k == "Contacts:Spouse":
		if p != nil {
			p.Value = vcard.EscapeText(v)
			if p.Name == "RELATED" {
				p.Params = append(withoutParam(p.Params, "VALUE"), vcard.Param{Name: "VALUE", Values: []string{"text"}})
			}
		} else if e.v4 {
			e.add(vcard.Property{Name: "RELATED", Params: []vcard.Param{{Name: "TYPE", Values: []string{"spouse"}}, {Name: "VALUE", Values: []string{"text"}}}, Value: vcard.EscapeText(v)})
		} else {
			e.add(vcard.Property{Name: "X-SPOUSE", Value: vcard.EscapeText(v)})
		}
	case k == "Contacts2:NickName":
		if p != nil {
			p.Value = vcard.EscapeText(v)
		} else {
			e.add(vcard.Property{Name: "NICKNAME", Value: vcard.EscapeText(v)})
		}
	default:
		name := simpleProps[k]
		if name == "" {
			return
		}
		val := vcard.EscapeText(v)
		if name == "URL" {
			val = v
		}
		if p != nil {
			p.Value = val
		} else {
			e.add(vcard.Property{Name: name, Value: val})
		}
	}
	e.changed = true
}

func withoutParam(ps []vcard.Param, name string) []vcard.Param {
	var out []vcard.Param
	for _, p := range ps {
		if p.Name != name {
			out = append(out, p)
		}
	}
	return out
}

// done drops the properties marked for removal and the structured ones left empty (N stays in a 3.0 card), and
// makes FN again when the names changed.
func (e *cardEditor) done(namesChanged bool) {
	if !e.changed {
		return
	}
	var idx []int
	for i := range e.c.Props {
		p := &e.c.Props[i]
		if (p.Name == "ORG" || p.Name == "ADR" || p.Name == "N" && e.v4) && strings.Trim(p.Value, ";, ") == "" {
			e.remove[i] = true
		}
	}
	for i := range e.remove {
		idx = append(idx, i)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(idx)))
	for _, i := range idx {
		e.c.Props = slices.Delete(e.c.Props, i, i+1)
	}
	fn := e.c.Prop("FN")
	if namesChanged || fn == nil || strings.TrimSpace(fn.Value) == "" {
		name := displayNameOf(e.c)
		if fn == nil {
			e.c.Props = append(e.c.Props, vcard.Property{Name: "FN", Value: vcard.EscapeText(name)})
		} else if name != "" {
			fn.Value = vcard.EscapeText(name)
		}
	}
}

// displayNameOf is the name a card shows: prefix, first, middle, last and suffix; else the company, the nickname or
// the first e-mail address.
func displayNameOf(c *vcard.Card) string {
	f := cardFields(c)
	var parts []string
	for _, k := range []string{"Contacts:Title", "Contacts:FirstName", "Contacts:MiddleName", "Contacts:LastName", "Contacts:Suffix"} {
		if v := f[k]; v != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	for _, k := range []string{"Contacts:CompanyName", "Contacts2:NickName", "Contacts:Email1Address", "Contacts:MobilePhoneNumber"} {
		if v := f[k]; v != "" {
			return v
		}
	}
	return "Contact"
}

// mergeContact applies a device's fields to the card: a field the device sent that differs from the card is set, a
// field the device left out is removed unless the device does not support it (ghosted, [MS-ASCMD] 2.2.3.168), or
// it is the note, which a device leaves out when it did not edit it.
// supported nil means every field is supported. It reports whether the card changed.
func mergeContact(c *vcard.Card, dev fields, supported map[string]bool) bool {
	cur := cardFields(c)
	keys := map[string]bool{}
	for k := range dev {
		keys[k] = true
	}
	for k := range cur {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		if contactFields[k] {
			sorted = append(sorted, k)
		}
	}
	sort.Strings(sorted)
	e := newCardEditor(c)
	namesChanged := false
	for _, k := range sorted {
		dv, sent := dev[k]
		if !sent && supported != nil && !supported[k] {
			continue
		}
		if k == "Body" && !sent {
			continue // devices leave out a note they did not edit, or got truncated
		}
		if k == "Contacts:Picture" && !sent {
			if _, shown := cur[k]; !shown {
				continue // a photo too large to give the device stays
			}
		}
		if sameField(k, dv, cur[k]) {
			continue
		}
		if _, ok := nameComps[k]; ok {
			namesChanged = true
		}
		e.set(k, dv)
	}
	e.done(namesChanged)
	return e.changed
}

// newCard makes the card of a contact a device added.
func newCard(dev fields) *vcard.Card {
	c := &vcard.Card{Props: []vcard.Property{{Name: "VERSION", Value: "3.0"}, {Name: "UID", Value: newUUID()}, {Name: "N", Value: ";;;;"}}}
	mergeContact(c, dev, nil)
	if c.Prop("FN") == nil {
		c.Props = append(c.Props, vcard.Property{Name: "FN", Value: vcard.EscapeText(displayNameOf(c))})
	}
	return c
}

// newUUID is a random UUID (version 4).
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// contactNodes are the ApplicationData of a contact, with the body as the device's preferences ask.
func contactNodes(f fields, opts syncOptions) *Node {
	d := E("AirSync:ApplicationData")
	for _, k := range contactOrder {
		v, ok := f[k]
		if !ok {
			continue
		}
		if k == "Contacts:Categories" {
			cats := E("Contacts:Categories")
			for _, x := range strings.Split(v, listSep) {
				cats.Children = append(cats.Children, T("Contacts:Category", x))
			}
			d.Children = append(d.Children, cats)
			continue
		}
		d.Children = append(d.Children, T(k, v))
	}
	if b := textBody(f["Body"], opts); b != nil {
		d.Children = append(d.Children, b)
	}
	return d
}

// textBody is an AirSyncBase:Body of a plain text (a contact's note, an event's description), in the type the
// device asks for, truncated as it asks; nil for no text.
func textBody(s string, opts syncOptions) *Node {
	if s == "" {
		return nil
	}
	p := bodyPref{Type: bodyPlain}
	for _, bp := range opts.Body {
		if bp.Type == bodyPlain || bp.Type == bodyHTML {
			p = bp
			break
		}
	}
	data := s
	if p.Type == bodyHTML {
		data = plainToHTML(s)
	}
	full := len(data)
	n := E("AirSyncBase:Body", T("AirSyncBase:Type", map[int]string{bodyPlain: "1", bodyHTML: "2"}[p.Type]), T("AirSyncBase:EstimatedDataSize", itoa(full)))
	if p.Truncation > 0 && int64(full) > p.Truncation {
		n.Children = append(n.Children, T("AirSyncBase:Truncated", "1"))
		if p.AllOrNone {
			data = ""
		} else {
			data = truncateUTF8(data, int(p.Truncation))
		}
	}
	if data != "" {
		n.Children = append(n.Children, T("AirSyncBase:Data", data))
	}
	return n
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
