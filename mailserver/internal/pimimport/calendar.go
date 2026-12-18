// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pimimport

import (
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Calendar is what SplitCalendar read: the objects to import and the calendar's name, when the file gives one.
type Calendar struct {
	// Name is the first VCALENDAR's X-WR-CALNAME (Google's and Apple's exports name the calendar so), cleaned and
	// cut; "" when there is none.
	Name  string
	Items []Item
	// Timezones counts the VTIMEZONE components read; they are put into the objects that use them.
	Timezones int
}

// The components a calendar keeps, one object per UID.
var storable = []string{"VEVENT", "VTODO", "VJOURNAL"}

// prodID is the PRODID of an object made from a file without one.
const prodID = "-//Mailkern//Calendar import//EN"

// wrapper is what a component is read inside: a VCALENDAR with the two properties RFC 5545 requires.
const (
	wrapHead = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:" + prodID + "\r\n"
	wrapTail = "END:VCALENDAR\r\n"
)

// SplitCalendar cuts a calendar file into calendar objects: one for each UID, with the components of that UID in
// the order the file gives them and the VTIMEZONE components they name. A component without a UID gets one made
// from its content. A component that is not valid, too large or of a type a calendar does not keep is an Item
// with its Problem; the rest are imported.
func SplitCalendar(data []byte) (*Calendar, error) {
	data, err := prepare(data)
	if err != nil {
		return nil, err
	}
	pieces, headers, err := calendarPieces(data)
	if err != nil {
		return nil, err
	}
	out := &Calendar{}
	// The calendar's own properties: the name and CALSCALE, from the first VCALENDAR that gives them.
	calscale, prodid := "", ""
	for _, h := range headers {
		c, err := ical.Parse(h)
		if err != nil {
			continue // a header that cannot be read loses its name; its components are read on their own
		}
		if p := c.Prop("X-WR-CALNAME"); p != nil && out.Name == "" {
			out.Name = clean(ical.UnescapeText(p.Value), maxNameBytes)
		}
		if p := c.Prop("CALSCALE"); p != nil && calscale == "" {
			calscale = p.Value
		}
		if p := c.Prop("PRODID"); p != nil && prodid == "" {
			prodid = p.Value
		}
	}

	type group struct {
		item  Item
		place int // its index in out.Items
		comps []*ical.Component
	}
	var groups []*group
	byUID := map[string]*group{}
	zones := map[string]*ical.Component{}
	for i, p := range pieces {
		pos := i + 1
		if len(p.data) > MaxPieceBytes {
			out.Items = append(out.Items, Item{Position: pos, Line: p.line, Comp: p.name, Problem: ProblemTooLarge})
			continue
		}
		if p.name != "VTIMEZONE" && !slices.Contains(storable, p.name) {
			out.Items = append(out.Items, Item{Position: pos, Line: p.line, Comp: p.name, Problem: ProblemUnsupported})
			continue
		}
		comp, err := readComponent(p.data)
		if err != nil {
			out.Items = append(out.Items, Item{Position: pos, Line: p.line, Comp: p.name, Problem: ProblemInvalid})
			continue
		}
		if p.name == "VTIMEZONE" {
			out.Timezones++
			if id := comp.Prop("TZID"); id != nil && zones[id.Value] == nil {
				zones[id.Value] = comp
			}
			continue
		}
		uid := ""
		if u := comp.Prop("UID"); u != nil {
			uid = u.Value
		}
		if uid == "" {
			// made from the component as written again, so line ends and folds do not change it
			enc, err := comp.Encode()
			if err != nil {
				out.Items = append(out.Items, Item{Position: pos, Line: p.line, Comp: p.name, Problem: ProblemInvalid})
				continue
			}
			uid = derivedUID(enc)
			comp.Props = slices.DeleteFunc(comp.Props, func(pr ical.Property) bool { return pr.Name == "UID" })
			comp.Props = append(comp.Props, ical.Property{Name: "UID", Value: uid})
		}
		g := byUID[uid]
		if g == nil {
			// its place in Items keeps the file's order of first components; it is filled below
			g = &group{item: Item{Position: pos, Line: p.line, UID: uid, Comp: p.name}, place: len(out.Items)}
			byUID[uid] = g
			groups = append(groups, g)
			out.Items = append(out.Items, Item{})
		}
		g.comps = append(g.comps, comp)
	}
	if prodid == "" {
		prodid = prodID
	}
	for _, g := range groups {
		cal := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: prodid}}}
		if calscale != "" {
			cal.Props = append(cal.Props, ical.Property{Name: "CALSCALE", Value: calscale})
		}
		for _, id := range tzidsOf(g.comps) {
			if z := zones[id]; z != nil {
				cal.Children = append(cal.Children, z)
			}
		}
		cal.Children = append(cal.Children, g.comps...)
		b, err := cal.Encode()
		switch {
		case err != nil, mixed(g.comps):
			// one UID is one calendar object, of one type of component (RFC 4791 section 4.1)
			g.item.Problem = ProblemInvalid
		case len(b) > MaxPieceBytes:
			g.item.Problem = ProblemTooLarge
		default:
			// read once more, so what is offered is within every limit of ical
			if _, err := ical.Parse(b); err != nil {
				g.item.Problem = ProblemInvalid
			} else {
				g.item.Data = b
			}
		}
		out.Items[g.place] = g.item
	}
	return out, nil
}

// mixed tells whether the components are not all of one type.
func mixed(comps []*ical.Component) bool {
	for _, c := range comps {
		if c.Name != comps[0].Name {
			return true
		}
	}
	return false
}

// readComponent reads one component of a VCALENDAR on its own, inside a wrapper.
func readComponent(data []byte) (*ical.Component, error) {
	b := make([]byte, 0, len(wrapHead)+len(data)+2+len(wrapTail))
	b = append(b, wrapHead...)
	b = append(b, data...)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		b = append(b, '\r', '\n')
	}
	b = append(b, wrapTail...)
	cal, err := ical.Parse(b)
	if err != nil {
		return nil, err
	}
	if len(cal.Children) != 1 {
		return nil, &Error{Reason: "not one component"}
	}
	return cal.Children[0], nil
}

// tzidsOf is every TZID the components and the components inside them name, in the order they first appear.
func tzidsOf(comps []*ical.Component) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(c *ical.Component)
	walk = func(c *ical.Component) {
		for i := range c.Props {
			if v, ok := c.Props[i].Param("TZID"); ok && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		for _, ch := range c.Children {
			walk(ch)
		}
	}
	for _, c := range comps {
		walk(c)
	}
	return out
}

// calendarPieces cuts a calendar file at its BEGIN and END lines: the components directly inside each VCALENDAR
// (depth 2) as pieces, and each VCALENDAR's own properties as a small object of their own (headers).
func calendarPieces(data []byte) ([]piece, [][]byte, error) {
	var pieces []piece
	var headers [][]byte
	var header []byte
	var stack []string
	var cur piece
	curStart := 0
	err := lines(data, func(l line) error {
		kind, name := marker(l.head)
		depth := len(stack)
		switch {
		case depth == 0:
			if kind != "BEGIN" || name != "VCALENDAR" {
				return &Error{Line: l.no, Reason: "text outside a VCALENDAR"}
			}
			stack = append(stack, name)
			header = append(header[:0], "BEGIN:VCALENDAR\r\n"...)
		case depth == 1 && kind == "END":
			if name != "VCALENDAR" {
				return &Error{Line: l.no, Reason: "an END that closes no BEGIN"}
			}
			stack = stack[:0]
			header = append(header, "END:VCALENDAR\r\n"...)
			headers = append(headers, header)
			header = nil
		case depth == 1 && kind == "BEGIN":
			if len(pieces) >= MaxItems {
				return &Error{Line: l.no, Reason: "more than the most components a file may hold"}
			}
			stack = append(stack, name)
			cur = piece{name: name, line: l.no}
			curStart = l.start
		case depth == 1:
			if len(header)+(l.end-l.start)+2 > maxHeaderBytes {
				return &Error{Line: l.no, Reason: "the calendar's own properties are too long"}
			}
			header = append(header, bytesTrimEOL(data[l.start:l.end])...)
			header = append(header, '\r', '\n')
		case kind == "BEGIN":
			if depth >= maxDepth {
				return &Error{Line: l.no, Reason: "components nested too deep"}
			}
			stack = append(stack, name)
		case kind == "END":
			if stack[depth-1] != name {
				return &Error{Line: l.no, Reason: "an END that closes no BEGIN"}
			}
			stack = stack[:depth-1]
			if depth == 2 {
				cur.data = data[curStart:l.end]
				pieces = append(pieces, cur)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(stack) > 0 {
		return nil, nil, &Error{Reason: "the file ends inside " + strings.ToLower(stack[len(stack)-1])}
	}
	tz := 0
	for _, p := range pieces {
		if p.name == "VTIMEZONE" {
			if tz++; tz > MaxTimezones {
				return nil, nil, &Error{Line: p.line, Reason: "more time zones than a file may hold"}
			}
		}
	}
	return pieces, headers, nil
}

// bytesTrimEOL is b without its last line end: a property line of a header, re-ended with CRLF.
func bytesTrimEOL(b []byte) []byte {
	if n := len(b); n > 0 && b[n-1] == '\n' {
		b = b[:n-1]
		if n := len(b); n > 0 && b[n-1] == '\r' {
			b = b[:n-1]
		}
	}
	return b
}
