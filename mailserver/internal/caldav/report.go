package caldav

import (
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Limits of a calendar-query's filter, besides those of the XML.
const (
	maxFilterNodes = 256 // comp-, prop- and param-filters in one query
	maxFilterName  = 64
	maxTextMatch   = 4096
)

// compFilter, propFilter, paramFilter and textMatch are a calendar-query's filter (RFC 4791 section 9.7).
type compFilter struct {
	name         string
	isNotDefined bool
	timeRange    *timeRange
	props        []*propFilter
	comps        []*compFilter
}

type propFilter struct {
	name         string
	isNotDefined bool
	timeRange    *timeRange
	text         *textMatch
	params       []*paramFilter
}

type paramFilter struct {
	name         string
	isNotDefined bool
	text         *textMatch
}

type textMatch struct {
	value  string
	octet  bool // i;octet; otherwise i;ascii-casemap
	negate bool
}

type timeRange struct{ start, end int64 }

// errFilter is a filter we do not read (CALDAV:valid-filter); errCollation one with a collation we do not have
// (CALDAV:supported-collation).
var (
	errFilter    = errors.New("caldav: not a valid filter")
	errCollation = errors.New("caldav: the collation is not supported")
)

type filterParser struct{ nodes int }

func (fp *filterParser) count() error {
	fp.nodes++
	if fp.nodes > maxFilterNodes {
		return errFilter
	}
	return nil
}

func filterName(n *node) (string, error) {
	name, ok := n.attr("name")
	if !ok || name == "" || len(name) > maxFilterName {
		return "", errFilter
	}
	return strings.ToUpper(name), nil
}

func (fp *filterParser) comp(n *node) (*compFilter, error) {
	if err := fp.count(); err != nil {
		return nil, err
	}
	name, err := filterName(n)
	if err != nil {
		return nil, err
	}
	cf := &compFilter{name: name}
	for _, c := range n.Children {
		switch {
		case c.is(nsCalDAV, "is-not-defined"):
			cf.isNotDefined = true
		case c.is(nsCalDAV, "time-range"):
			if cf.timeRange != nil {
				return nil, errFilter
			}
			if cf.timeRange, err = parseTimeRange(c); err != nil {
				return nil, err
			}
		case c.is(nsCalDAV, "prop-filter"):
			pf, err := fp.prop(c)
			if err != nil {
				return nil, err
			}
			cf.props = append(cf.props, pf)
		case c.is(nsCalDAV, "comp-filter"):
			sub, err := fp.comp(c)
			if err != nil {
				return nil, err
			}
			cf.comps = append(cf.comps, sub)
		default:
			return nil, errFilter
		}
	}
	if cf.isNotDefined && (cf.timeRange != nil || len(cf.props) > 0 || len(cf.comps) > 0) {
		return nil, errFilter
	}
	return cf, nil
}

func (fp *filterParser) prop(n *node) (*propFilter, error) {
	if err := fp.count(); err != nil {
		return nil, err
	}
	name, err := filterName(n)
	if err != nil {
		return nil, err
	}
	pf := &propFilter{name: name}
	for _, c := range n.Children {
		switch {
		case c.is(nsCalDAV, "is-not-defined"):
			pf.isNotDefined = true
		case c.is(nsCalDAV, "time-range"):
			if pf.timeRange != nil || pf.text != nil {
				return nil, errFilter
			}
			if pf.timeRange, err = parseTimeRange(c); err != nil {
				return nil, err
			}
		case c.is(nsCalDAV, "text-match"):
			if pf.timeRange != nil || pf.text != nil {
				return nil, errFilter
			}
			if pf.text, err = parseTextMatch(c); err != nil {
				return nil, err
			}
		case c.is(nsCalDAV, "param-filter"):
			if err := fp.count(); err != nil {
				return nil, err
			}
			pname, err := filterName(c)
			if err != nil {
				return nil, err
			}
			pmf := &paramFilter{name: pname}
			for _, cc := range c.Children {
				switch {
				case cc.is(nsCalDAV, "is-not-defined"):
					pmf.isNotDefined = true
				case cc.is(nsCalDAV, "text-match") && pmf.text == nil:
					if pmf.text, err = parseTextMatch(cc); err != nil {
						return nil, err
					}
				default:
					return nil, errFilter
				}
			}
			if pmf.isNotDefined && pmf.text != nil {
				return nil, errFilter
			}
			pf.params = append(pf.params, pmf)
		default:
			return nil, errFilter
		}
	}
	if pf.isNotDefined && (pf.timeRange != nil || pf.text != nil || len(pf.params) > 0) {
		return nil, errFilter
	}
	return pf, nil
}

// parseTimeRange reads start and end, UTC date-times; one may be missing, not both (RFC 4791 section 9.9).
func parseTimeRange(n *node) (*timeRange, error) {
	tr := &timeRange{start: minTime, end: maxTime}
	s, hasStart := n.attr("start")
	e, hasEnd := n.attr("end")
	if !hasStart && !hasEnd {
		return nil, errFilter
	}
	read := func(v string) (int64, error) {
		dt, err := ical.ParseDateTime(v)
		if err != nil || !dt.UTC {
			return 0, errFilter
		}
		return utcUnix(dt), nil
	}
	var err error
	if hasStart {
		if tr.start, err = read(s); err != nil {
			return nil, err
		}
	}
	if hasEnd {
		if tr.end, err = read(e); err != nil {
			return nil, err
		}
	}
	if tr.end <= tr.start {
		return nil, errFilter
	}
	return tr, nil
}

func parseTextMatch(n *node) (*textMatch, error) {
	if len(n.Children) > 0 || len(n.Text) > maxTextMatch {
		return nil, errFilter
	}
	tm := &textMatch{value: n.Text}
	switch col, _ := n.attr("collation"); col {
	case "", "i;ascii-casemap":
	case "i;octet":
		tm.octet = true
	default:
		return nil, errCollation
	}
	switch neg, _ := n.attr("negate-condition"); neg {
	case "", "no":
	case "yes":
		tm.negate = true
	default:
		return nil, errFilter
	}
	return tm, nil
}

// parseFilter reads CALDAV:filter: one comp-filter for VCALENDAR.
func parseFilter(n *node) (*compFilter, error) {
	if n == nil || len(n.Children) != 1 || !n.Children[0].is(nsCalDAV, "comp-filter") {
		return nil, errFilter
	}
	fp := &filterParser{}
	cf, err := fp.comp(n.Children[0])
	if err != nil {
		return nil, err
	}
	if cf.name != "VCALENDAR" || cf.timeRange != nil {
		return nil, errFilter
	}
	return cf, nil
}

func (tm *textMatch) matches(s string) bool {
	var ok bool
	if tm.octet {
		ok = strings.Contains(s, tm.value)
	} else {
		ok = strings.Contains(asciiLower(s), asciiLower(tm.value))
	}
	return ok != tm.negate
}

// asciiLower folds A to Z only: the i;ascii-casemap collation (RFC 4790 section 9.2).
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// matchVCalendar applies the filter to the object (the VCALENDAR itself is the component the top filter names).
// floating is the zone of floating times and dates, or nil.
func matchVCalendar(cf *compFilter, cal *ical.Component, floating *time.Location) bool {
	if cf.isNotDefined {
		return false
	}
	ev := &evaluation{cal: cal, zones: ical.NewZones(cal, floating)}
	return ev.inside(cf, cal)
}

// evaluation is one object under a filter, with its zones.
type evaluation struct {
	cal   *ical.Component
	zones *ical.Zones
}

// comp: is-not-defined holds when parent has no component named cf.name; otherwise some such component
// matches the time range and every prop- and comp-filter. The time range of an event, a to-do or a journal is
// tested on each of its instances, the recurrences expanded; that of any other component (an alarm, free-busy)
// matches every range.
func (ev *evaluation) comp(cf *compFilter, parent *ical.Component) bool {
	kids := parent.ChildrenNamed(cf.name)
	if cf.isNotDefined {
		return len(kids) == 0
	}
	var inRange map[*ical.Component]bool
	if cf.timeRange != nil && parent == ev.cal && instanceComp(cf.name) && len(kids) > 0 {
		inRange = overlapping(ev.cal, cf.name, ev.zones, cf.timeRange.start, cf.timeRange.end)
	}
	for _, c := range kids {
		if inRange != nil && !inRange[c] {
			continue
		}
		if ev.inside(cf, c) {
			return true
		}
	}
	return false
}

func (ev *evaluation) inside(cf *compFilter, c *ical.Component) bool {
	for _, pf := range cf.props {
		if !ev.prop(pf, c) {
			return false
		}
	}
	for _, sub := range cf.comps {
		if !ev.comp(sub, c) {
			return false
		}
	}
	return true
}

func (ev *evaluation) prop(pf *propFilter, c *ical.Component) bool {
	props := c.PropsNamed(pf.name)
	if pf.isNotDefined {
		return len(props) == 0
	}
	for _, p := range props {
		if pf.timeRange != nil && !propSpan(p, ev.zones).overlaps(pf.timeRange.start, pf.timeRange.end) {
			continue
		}
		if pf.text != nil && !pf.text.matches(ical.UnescapeText(p.Value)) {
			continue
		}
		ok := true
		for _, pm := range pf.params {
			if !matchParam(pm, p) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func matchParam(pm *paramFilter, p *ical.Property) bool {
	var values []string
	found := false
	for _, prm := range p.Params {
		if prm.Name == pm.name {
			found = true
			values = append(values, prm.Values...)
		}
	}
	if pm.isNotDefined {
		return !found
	}
	if !found {
		return false
	}
	if pm.text == nil {
		return true
	}
	for _, v := range values {
		if pm.text.matches(v) {
			return true
		}
	}
	return false
}

// indexOnly reports whether the filter can be answered from the index: VCALENDAR with at most one comp-filter of
// a component type, which has at most a time range.
func indexOnly(cf *compFilter) bool {
	if len(cf.props) > 0 || len(cf.comps) > 1 {
		return false
	}
	if len(cf.comps) == 0 {
		return true
	}
	sub := cf.comps[0]
	return containsString(supportedComps, sub.name) && !sub.isNotDefined && len(sub.props) == 0 && len(sub.comps) == 0
}

// hasTimeRange reports whether a filter that indexOnly takes has a time range.
func hasTimeRange(cf *compFilter) bool { return len(cf.comps) == 1 && cf.comps[0].timeRange != nil }

func matchIndex(cf *compFilter, o *Object) bool {
	if len(cf.comps) == 0 {
		return true
	}
	sub := cf.comps[0]
	if sub.name != o.Comp {
		return false
	}
	return sub.timeRange == nil || o.Span.overlaps(sub.timeRange.start, sub.timeRange.end)
}

// dataReq is what a REPORT asks of CALDAV:calendar-data: whether it is wanted, and an expansion (CALDAV:expand)
// or a limited recurrence set (CALDAV:limit-recurrence-set) in a time range.
type dataReq struct {
	wanted   bool
	expand   *timeRange
	limitSet *timeRange
}

// calendarDataReq reads the CALDAV:calendar-data element of a REPORT's prop: only text/calendar 2.0; expand or
// limit-recurrence-set, each with start and end (RFC 4791 sections 9.6.5 and 9.6.6), not both; limit-freebusy-set
// is not supported. comp and prop children are allowed and the whole object is returned.
func calendarDataReq(prop *node) (dataReq, error) {
	cd := prop.child(nsCalDAV, "calendar-data")
	if cd == nil {
		return dataReq{}, nil
	}
	req := dataReq{wanted: true}
	if ct, ok := cd.attr("content-type"); ok && !strings.EqualFold(ct, "text/calendar") {
		return req, errUnsupportedData
	}
	if v, ok := cd.attr("version"); ok && v != "2.0" {
		return req, errUnsupportedData
	}
	for _, c := range cd.Children {
		switch {
		case c.is(nsCalDAV, "expand") || c.is(nsCalDAV, "limit-recurrence-set"):
			_, hasStart := c.attr("start")
			_, hasEnd := c.attr("end")
			tr, err := parseTimeRange(c)
			if err != nil || !hasStart || !hasEnd || req.expand != nil || req.limitSet != nil {
				return req, errBadData
			}
			if c.is(nsCalDAV, "expand") {
				req.expand = tr
			} else {
				req.limitSet = tr
			}
		case c.is(nsCalDAV, "limit-freebusy-set"):
			return req, errNotImplemented
		}
	}
	return req, nil
}

var (
	errUnsupportedData = errors.New("caldav: calendar data in another form")
	errBadData         = errors.New("caldav: an expand or limit-recurrence-set without a valid start and end")
	errNotImplemented  = errors.New("caldav: not implemented yet")
)

// utcUnix is the Unix second of a UTC date-time.
func utcUnix(dt ical.DateTime) int64 {
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, min(dt.Second, 59), 0, time.UTC).Unix()
}

// report answers the REPORTs calendar-query and calendar-multiget on a calendar or one of its objects.
func (s *Server) report(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	if body == nil {
		http.Error(w, "A REPORT needs a body.", http.StatusBadRequest)
		return
	}
	if body.is(nsCalDAV, "free-busy-query") && t.kind == kindCalendar && t.cal != inboxName {
		s.freeBusyReport(w, acc, t, body)
		return
	}
	isQuery := body.is(nsCalDAV, "calendar-query")
	if !isQuery && !body.is(nsCalDAV, "calendar-multiget") || t.kind != kindCalendar && t.kind != kindObject {
		davError(w, http.StatusForbidden, dav("supported-report"), "")
		return
	}
	req, ok := parsePropReq(body)
	if !ok {
		http.Error(w, "A property name is not one we read.", http.StatusBadRequest)
		return
	}
	var data dataReq
	if p := body.child(nsDAV, "prop"); p != nil {
		var err error
		data, err = calendarDataReq(p)
		switch {
		case errors.Is(err, errUnsupportedData):
			davError(w, http.StatusForbidden, caldav("supported-calendar-data"), "")
			return
		case errors.Is(err, errBadData):
			http.Error(w, "An expand or limit-recurrence-set needs a start and an end, UTC date-times, the end after the start.", http.StatusBadRequest)
			return
		case errors.Is(err, errNotImplemented):
			http.Error(w, "limit-freebusy-set is not supported.", http.StatusNotImplemented)
			return
		}
	}
	wantData := data.wanted
	var filter *compFilter
	var hrefs []string
	var queryZone *time.Location
	if isQuery {
		var err error
		filter, err = parseFilter(body.child(nsCalDAV, "filter"))
		switch {
		case errors.Is(err, errCollation):
			davError(w, http.StatusForbidden, caldav("supported-collation"), "")
			return
		case err != nil:
			davError(w, http.StatusForbidden, caldav("valid-filter"), "")
			return
		}
		// CALDAV:timezone (RFC 4791 section 9.8): the zone floating times and dates are read in.
		if tz := body.child(nsCalDAV, "timezone"); tz != nil {
			if !validTimezone(tz.Text) {
				davError(w, http.StatusForbidden, caldav("valid-calendar-data"), "")
				return
			}
			queryZone = timezoneLocation(tz.Text)
		}
		switch r.Header.Get("Depth") {
		case "", "0", "1", "infinity":
		default:
			http.Error(w, "The Depth header is not 0, 1 or infinity.", http.StatusBadRequest)
			return
		}
	} else {
		for _, c := range body.Children {
			if c.is(nsDAV, "href") {
				if len(hrefs) >= s.cfg.MaxMultigetHrefs {
					http.Error(w, "The multiget names too many resources.", http.StatusRequestEntityTooLarge)
					return
				}
				hrefs = append(hrefs, strings.TrimSpace(c.Text))
			}
		}
	}

	defer s.st.lock(acc.Mailbox)()
	cal, idx, ok := s.openCalendar(w, acc, t.cal)
	if !ok {
		return
	}
	if t.kind == kindObject && idx.Objects[t.obj] == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	// The zone of floating times: the query's, else the calendar's (RFC 4791 sections 5.2.2 and 9.8).
	floating := queryZone
	if floating == nil && cal.Timezone != "" {
		floating = timezoneLocation(cal.Timezone)
	}
	m := newMultistatus(w)
	// one writes the response for the object called name; content is the object when already read.
	one := func(name string, content []byte) bool {
		o := idx.Objects[name]
		href := objectHref(acc, cal.Name, name)
		if wantData && content == nil {
			var err error
			if content, err = s.st.readObject(acc.Mailbox, cal.ID, o, int64(Ceilings.MaxResourceSize)); err != nil {
				s.log.Error("caldav: reading an object", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
				m.status(href, http.StatusInternalServerError)
				return true
			}
		}
		if wantData && (data.expand != nil || data.limitSet != nil) {
			var err error
			if data.expand != nil {
				content, err = expandData(content, o.Comp, data.expand, floating)
			} else {
				content, err = limitRecurrenceSet(content, o.Comp, data.limitSet, floating)
			}
			if err != nil {
				// Too many instances or too large: the object is reported, its data is not (RFC 5323's 507 with
				// DAV:number-of-matches-within-limits is the closest WebDAV has).
				m.statusError(href, http.StatusInsufficientStorage, dav("number-of-matches-within-limits"))
				return true
			}
		}
		extra := func(x *xmlWriter, n xml.Name) bool {
			if n != caldav("calendar-data") || !wantData {
				return false
			}
			x.text(n, string(content))
			return true
		}
		s.response(m, acc, res{kind: kindObject, href: href, cal: cal, seq: idx.Seq, obj: o}, req, extra)
		return true
	}
	if isQuery {
		names := idx.sortedNames()
		if t.kind == kindObject {
			names = []string{t.obj}
		} else if r.Header.Get("Depth") == "0" {
			names = nil // depth 0 on a collection asks about the collection, which is not a calendar object
		}
		// A query of a component type and a time range is first tried on the index: an object whose span does
		// not overlap is out, one whose span is exact is in, and only the rest are read and expanded.
		fast := indexOnly(filter)
		for _, name := range names {
			o := idx.Objects[name]
			if fast {
				if !matchIndex(filter, o) {
					continue
				}
				if o.Exact || !hasTimeRange(filter) {
					one(name, nil)
					continue
				}
			}
			data, err := s.st.readObject(acc.Mailbox, cal.ID, o, int64(Ceilings.MaxResourceSize))
			if err != nil {
				s.log.Error("caldav: reading an object", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
				m.status(objectHref(acc, cal.Name, name), http.StatusInternalServerError)
				continue
			}
			obj, err := ical.Parse(data)
			if err != nil {
				continue // stored objects were parsed when they were put; one that no longer parses matches nothing
			}
			if matchVCalendar(filter, obj, floating) {
				one(name, data)
			}
		}
		m.finish()
		return
	}
	for _, h := range hrefs {
		name, ok := s.hrefObject(acc, cal, h)
		if !ok || idx.Objects[name] == nil || t.kind == kindObject && name != t.obj {
			m.status(h, http.StatusNotFound)
			continue
		}
		one(name, nil)
	}
	m.finish()
}

// hrefObject reads a multiget's href (a path or an absolute URL) and returns the object's name when it names an
// object of cal.
func (s *Server) hrefObject(acc Account, cal *Calendar, href string) (string, bool) {
	u, err := url.Parse(href)
	if err != nil || len(href) > 2048 {
		return "", false
	}
	t, ok := parseTarget(u.EscapedPath())
	if !ok || t.kind != kindObject || t.account != acc.Mailbox.ID || t.cal != cal.Name {
		return "", false
	}
	return t.obj, true
}
