package caldav

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// res is one resource a response describes.
type res struct {
	kind kind
	href string
	cal  *Calendar
	seq  uint64 // the calendar's change counter
	obj  *Object
}

// propReq is what a PROPFIND or REPORT asks for: every live property (allprop, with include), the names only
// (propname), or the listed properties.
type propReq struct {
	all, names bool
	props      []xml.Name
}

// parsePropReq reads the propfind (or REPORT) element's choice. A body without one is allprop.
func parsePropReq(root *node) (propReq, bool) {
	var req propReq
	found := false
	for _, c := range root.Children {
		switch {
		case c.is(nsDAV, "allprop"):
			req.all, found = true, true
		case c.is(nsDAV, "propname"):
			req.names, found = true, true
		case c.is(nsDAV, "prop"):
			found = true
			for _, p := range c.Children {
				if !validXMLName(p.Name) {
					return propReq{}, false
				}
				req.props = append(req.props, p.Name)
			}
		case c.is(nsDAV, "include"):
			for _, p := range c.Children {
				if !validXMLName(p.Name) {
					return propReq{}, false
				}
				req.props = append(req.props, p.Name)
			}
		}
	}
	if !found {
		req.all = true
	}
	return req, true
}

// allprops are the live properties allprop answers (RFC 4918 section 9.1: the DAV: ones; RFC 4791 keeps its own
// out of allprop).
var allprops = []xml.Name{dav("resourcetype"), dav("displayname"), dav("getetag"), dav("getcontenttype"), dav("getcontentlength"), dav("getlastmodified")}

// knownProps are the names propname lists, those that writeProp may answer.
var knownProps = []xml.Name{
	dav("resourcetype"), dav("displayname"), dav("getetag"), dav("getcontenttype"), dav("getcontentlength"),
	dav("getlastmodified"), dav("current-user-principal"), dav("principal-URL"), dav("owner"),
	dav("supported-report-set"), dav("current-user-privilege-set"),
	caldav("calendar-home-set"), caldav("calendar-user-address-set"), caldav("supported-calendar-component-set"),
	caldav("supported-calendar-data"), caldav("max-resource-size"), caldav("calendar-description"),
	caldav("calendar-timezone"), {Space: nsCS, Local: "getctag"}, {Space: nsApple, Local: "calendar-color"},
	{Space: nsApple, Local: "calendar-order"},
	caldav("schedule-inbox-URL"), caldav("schedule-outbox-URL"), caldav("calendar-user-type"),
	caldav("schedule-default-calendar-URL"), caldav("schedule-calendar-transp"), caldav("schedule-tag"),
	caldav("max-attendees-per-instance"), addressbookHomeSet,
}

// addressbookHomeSet is the principal's CARDDAV:addressbook-home-set, given when CardDAV is served.
var addressbookHomeSet = xml.Name{Space: "urn:ietf:params:xml:ns:carddav", Local: "addressbook-home-set"}

var (
	privsOwned  = []xml.Name{dav("read"), dav("write"), dav("write-properties"), dav("write-content"), dav("bind"), dav("unbind"), dav("read-current-user-privilege-set")}
	privsRead   = []xml.Name{dav("read"), dav("read-current-user-privilege-set")}
	privsInbox  = []xml.Name{dav("read"), dav("unbind"), dav("write-properties"), dav("read-current-user-privilege-set"), caldav("schedule-deliver")}
	privsOutbox = []xml.Name{dav("read"), dav("read-current-user-privilege-set"), caldav("schedule-send")}
)

// writeProp writes the property name of r, or reports false when r does not have it.
func (s *Server) writeProp(x *xmlWriter, acc Account, r res, name xml.Name) bool {
	isInbox := r.kind == kindCalendar && r.cal.special == inboxName
	isCal := r.kind == kindCalendar
	isObj := r.kind == kindObject
	switch name {
	case dav("resourcetype"):
		x.open(name, false)
		switch {
		case r.kind == kindRoot || r.kind == kindHome:
			x.empty(dav("collection"))
		case r.kind == kindPrincipal:
			x.empty(dav("principal"))
		case isInbox:
			x.empty(dav("collection"))
			x.empty(caldav("schedule-inbox"))
		case r.kind == kindOutbox:
			x.empty(dav("collection"))
			x.empty(caldav("schedule-outbox"))
		case isCal:
			x.empty(dav("collection"))
			x.empty(caldav("calendar"))
		}
		x.close(name)
	case caldav("schedule-inbox-URL"), caldav("schedule-outbox-URL"):
		if r.kind != kindPrincipal {
			return false
		}
		x.open(name, false)
		if name.Local == "schedule-inbox-URL" {
			x.text(dav("href"), inboxHref(acc))
		} else {
			x.text(dav("href"), outboxHref(acc))
		}
		x.close(name)
	case addressbookHomeSet:
		if r.kind != kindPrincipal || s.abHome == nil {
			return false
		}
		x.open(name, false)
		x.text(dav("href"), s.abHome(acc.Mailbox.ID))
		x.close(name)
	case caldav("calendar-user-type"):
		if r.kind != kindPrincipal {
			return false
		}
		x.text(name, "INDIVIDUAL")
	case caldav("schedule-default-calendar-URL"):
		if !isInbox {
			return false
		}
		cals, err := s.st.calendars(acc.Mailbox)
		if err != nil {
			return false
		}
		for _, c := range cals.Calendars {
			if containsString(c.Components, "VEVENT") {
				x.open(name, false)
				x.text(dav("href"), calendarHref(acc, c.Name))
				x.close(name)
				return true
			}
		}
		return false
	case caldav("schedule-calendar-transp"):
		if !isCal || isInbox {
			return false
		}
		x.open(name, false)
		if r.cal.Transp == "transparent" {
			x.empty(caldav("transparent"))
		} else {
			x.empty(caldav("opaque"))
		}
		x.close(name)
	case caldav("max-attendees-per-instance"):
		if !isCal || isInbox {
			return false
		}
		x.text(name, strconv.Itoa(s.cfg.MaxAttendees))
	case caldav("schedule-tag"):
		if !isObj || r.obj.ScheduleTag == "" {
			return false
		}
		x.text(name, `"`+r.obj.ScheduleTag+`"`)
	case dav("displayname"):
		switch r.kind {
		case kindRoot:
			x.text(name, "Mailkern")
		case kindPrincipal:
			x.text(name, acc.Address)
		case kindHome:
			x.text(name, "Calendars")
		case kindOutbox:
			x.text(name, "Outbox")
		case kindCalendar:
			dn := r.cal.DisplayName
			if dn == "" {
				dn = r.cal.Name
			}
			x.text(name, dn)
		default:
			return false
		}
	case dav("getetag"):
		if !isObj {
			return false
		}
		x.text(name, `"`+r.obj.ETag+`"`)
	case dav("getcontenttype"):
		if !isObj {
			return false
		}
		x.text(name, contentType(r.obj.Comp))
	case dav("getcontentlength"):
		if !isObj {
			return false
		}
		x.text(name, strconv.FormatInt(r.obj.Size, 10))
	case dav("getlastmodified"):
		if !isObj {
			return false
		}
		x.text(name, time.Unix(r.obj.Modified, 0).UTC().Format(http.TimeFormat))
	case dav("current-user-principal"):
		x.open(name, false)
		x.text(dav("href"), principalHref(acc))
		x.close(name)
	case dav("principal-URL"):
		if r.kind != kindPrincipal {
			return false
		}
		x.open(name, false)
		x.text(dav("href"), principalHref(acc))
		x.close(name)
	case dav("owner"):
		if r.kind != kindHome && r.kind != kindOutbox && !isCal && !isObj {
			return false
		}
		x.open(name, false)
		x.text(dav("href"), principalHref(acc))
		x.close(name)
	case dav("supported-report-set"):
		if r.kind != kindHome && r.kind != kindOutbox && !isCal && !isObj {
			return false
		}
		reports := []string{"calendar-query", "calendar-multiget"}
		switch {
		case r.kind == kindOutbox:
			reports = nil
		case isCal && !isInbox:
			reports = append(reports, "free-busy-query")
		}
		x.open(name, false)
		for _, rep := range reports {
			x.open(dav("supported-report"), false)
			x.open(dav("report"), false)
			x.empty(caldav(rep))
			x.close(dav("report"))
			x.close(dav("supported-report"))
		}
		x.close(name)
	case dav("current-user-privilege-set"):
		privs := privsOwned
		switch {
		case r.kind == kindRoot || r.kind == kindPrincipal:
			privs = privsRead
		case isInbox:
			privs = privsInbox
		case r.kind == kindOutbox:
			privs = privsOutbox
		}
		x.open(name, false)
		for _, p := range privs {
			x.open(dav("privilege"), false)
			x.empty(p)
			x.close(dav("privilege"))
		}
		x.close(name)
	case caldav("calendar-home-set"):
		if r.kind != kindPrincipal {
			return false
		}
		x.open(name, false)
		x.text(dav("href"), homeHref(acc))
		x.close(name)
	case caldav("calendar-user-address-set"):
		if r.kind != kindPrincipal {
			return false
		}
		x.open(name, false)
		x.text(dav("href"), "mailto:"+acc.Address)
		x.close(name)
	case caldav("supported-calendar-component-set"):
		if !isCal {
			return false
		}
		x.open(name, false)
		for _, c := range r.cal.Components {
			x.b.WriteString(`<C:comp name="`)
			x.escape(c)
			x.b.WriteString(`"/>`)
		}
		x.close(name)
	case caldav("supported-calendar-data"):
		if !isCal {
			return false
		}
		x.open(name, false)
		x.b.WriteString(`<C:calendar-data content-type="text/calendar" version="2.0"/>`)
		x.close(name)
	case caldav("max-resource-size"):
		if !isCal {
			return false
		}
		x.text(name, strconv.Itoa(s.cfg.MaxResourceSize))
	case caldav("calendar-description"):
		if !isCal || r.cal.Description == "" {
			return false
		}
		x.text(name, r.cal.Description)
	case caldav("calendar-timezone"):
		if !isCal || r.cal.Timezone == "" {
			return false
		}
		x.text(name, r.cal.Timezone)
	case xml.Name{Space: nsCS, Local: "getctag"}:
		if !isCal {
			return false
		}
		x.text(name, ctag(r))
	case xml.Name{Space: nsApple, Local: "calendar-color"}:
		if !isCal || r.cal.Color == "" {
			return false
		}
		x.text(name, r.cal.Color)
	case xml.Name{Space: nsApple, Local: "calendar-order"}:
		if !isCal || r.cal.Order == "" {
			return false
		}
		x.text(name, r.cal.Order)
	default:
		return false
	}
	return true
}

// ctag is the calendar's CTag: its id and change counter, so a calendar made again under the same name differs.
func ctag(r res) string { return fmt.Sprintf(`"%s-%d"`, r.cal.ID, r.seq) }

func contentType(comp string) string {
	if comp == "" {
		return "text/calendar; charset=utf-8"
	}
	return "text/calendar; charset=utf-8; component=" + strings.ToLower(comp)
}

// multistatus streams a 207 body: responses are written as they are made and flushed in chunks, so a depth-1
// listing of a large calendar never sits whole in memory.
type multistatus struct {
	w       http.ResponseWriter
	x       *xmlWriter
	started bool
}

func newMultistatus(w http.ResponseWriter) *multistatus { return &multistatus{w: w, x: newXMLWriter()} }

func (m *multistatus) start() {
	if m.started {
		return
	}
	m.started = true
	m.w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	m.w.WriteHeader(http.StatusMultiStatus)
	m.x.open(dav("multistatus"), true)
}

func (m *multistatus) flush(force bool) {
	if force || m.x.b.Len() >= 64<<10 {
		_, _ = m.w.Write(m.x.b.Bytes())
		m.x.b.Reset()
	}
}

func (m *multistatus) finish() {
	m.start()
	m.x.close(dav("multistatus"))
	m.flush(true)
}

// status writes a response that carries only a status, such as 404 for an href of a multiget.
func (m *multistatus) status(href string, code int) {
	m.start()
	m.x.open(dav("response"), false)
	m.x.text(dav("href"), href)
	m.x.text(dav("status"), statusLine(code))
	m.x.close(dav("response"))
	m.flush(false)
}

// statusError writes a response with a status and a DAV:error naming the condition.
func (m *multistatus) statusError(href string, code int, cond xml.Name) {
	m.start()
	m.x.open(dav("response"), false)
	m.x.text(dav("href"), href)
	m.x.text(dav("status"), statusLine(code))
	m.x.open(dav("error"), false)
	m.x.empty(cond)
	m.x.close(dav("error"))
	m.x.close(dav("response"))
	m.flush(false)
}

func statusLine(code int) string { return fmt.Sprintf("HTTP/1.1 %d %s", code, http.StatusText(code)) }

// response writes the response for r: the properties found in a 200 propstat and the others in a 404 one.
// extra answers properties only a REPORT has (calendar-data); it reports false for any other name.
func (s *Server) response(m *multistatus, acc Account, r res, req propReq, extra func(*xmlWriter, xml.Name) bool) {
	m.start()
	x := m.x
	x.open(dav("response"), false)
	x.text(dav("href"), r.href)
	if req.names {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		probe := &xmlWriter{}
		for _, n := range knownProps {
			probe.b.Reset()
			if s.writeProp(probe, acc, r, n) {
				x.empty(n)
			}
		}
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(http.StatusOK))
		x.close(dav("propstat"))
		x.close(dav("response"))
		m.flush(false)
		return
	}
	names := req.props
	if req.all {
		names = append(append([]xml.Name{}, allprops...), req.props...)
	}
	var found bytes.Buffer
	var missing []xml.Name
	seen := map[xml.Name]bool{}
	one := &xmlWriter{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		one.b.Reset()
		if (extra != nil && extra(one, n)) || s.writeProp(one, acc, r, n) {
			found.Write(one.b.Bytes())
		} else if !req.all || containsName(req.props, n) {
			missing = append(missing, n)
		}
	}
	if found.Len() > 0 || len(missing) == 0 {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		x.b.Write(found.Bytes())
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(http.StatusOK))
		x.close(dav("propstat"))
	}
	if len(missing) > 0 {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		for _, n := range missing {
			x.empty(n)
		}
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(http.StatusNotFound))
		x.close(dav("propstat"))
	}
	x.close(dav("response"))
	m.flush(false)
}

func containsName(list []xml.Name, n xml.Name) bool {
	for _, l := range list {
		if l == n {
			return true
		}
	}
	return false
}

// propfind answers PROPFIND with depth 0 or 1; infinity is refused (RFC 4918 section 9.1, propfind-finite-depth).
func (s *Server) propfind(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	depth := r.Header.Get("Depth")
	switch depth {
	case "0", "1":
	case "", "infinity":
		davError(w, http.StatusForbidden, dav("propfind-finite-depth"), "")
		return
	default:
		http.Error(w, "The Depth header is not 0, 1 or infinity.", http.StatusBadRequest)
		return
	}
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	req := propReq{all: true}
	if body != nil {
		if !body.is(nsDAV, "propfind") {
			http.Error(w, "The body is not a DAV:propfind.", http.StatusBadRequest)
			return
		}
		if req, ok = parsePropReq(body); !ok {
			http.Error(w, "A property name is not one we read.", http.StatusBadRequest)
			return
		}
	}
	defer s.st.lock(acc.Mailbox)()
	var list []res
	switch t.kind {
	case kindRoot:
		list = []res{{kind: kindRoot, href: rootHref()}}
	case kindPrincipal:
		list = []res{{kind: kindPrincipal, href: principalHref(acc)}}
	case kindOutbox:
		list = []res{{kind: kindOutbox, href: outboxHref(acc)}}
	case kindHome:
		list = []res{{kind: kindHome, href: homeHref(acc)}}
		if depth == "1" {
			cals, err := s.st.calendars(acc.Mailbox)
			if err != nil {
				s.internalError(w, acc, "reading the calendars", err)
				return
			}
			for _, c := range cals.Calendars {
				idx, err := s.st.index(acc.Mailbox, c.ID, s.cfg.MaxObjects)
				if err != nil {
					s.internalError(w, acc, "reading a calendar's index", err)
					return
				}
				list = append(list, res{kind: kindCalendar, href: calendarHref(acc, c.Name), cal: c, seq: idx.Seq})
			}
			in, err := s.st.index(acc.Mailbox, inboxID, s.cfg.MaxInboxItems)
			if err != nil {
				s.internalError(w, acc, "reading the scheduling inbox", err)
				return
			}
			list = append(list, res{kind: kindCalendar, href: inboxHref(acc), cal: inboxCalendar(), seq: in.Seq}, res{kind: kindOutbox, href: outboxHref(acc)})
		}
	case kindCalendar, kindObject:
		cal, idx, ok := s.openCalendar(w, acc, t.cal)
		if !ok {
			return
		}
		if t.kind == kindObject {
			o := idx.Objects[t.obj]
			if o == nil {
				http.Error(w, "Not found.", http.StatusNotFound)
				return
			}
			list = []res{{kind: kindObject, href: objectHref(acc, cal.Name, t.obj), cal: cal, seq: idx.Seq, obj: o}}
			break
		}
		m := newMultistatus(w)
		s.response(m, acc, res{kind: kindCalendar, href: calendarHref(acc, cal.Name), cal: cal, seq: idx.Seq}, req, nil)
		if depth == "1" {
			for _, name := range idx.sortedNames() {
				s.response(m, acc, res{kind: kindObject, href: objectHref(acc, cal.Name, name), cal: cal, seq: idx.Seq, obj: idx.Objects[name]}, req, nil)
			}
		}
		m.finish()
		return
	}
	m := newMultistatus(w)
	for _, rr := range list {
		s.response(m, acc, rr, req, nil)
	}
	m.finish()
}

// openCalendar reads the calendar called name and its index; it answers 404 or 500 itself. The caller holds the
// account's lock.
func (s *Server) openCalendar(w http.ResponseWriter, acc Account, name string) (*Calendar, *objectIndex, bool) {
	if name == inboxName {
		idx, err := s.st.index(acc.Mailbox, inboxID, s.cfg.MaxInboxItems)
		if err != nil {
			s.internalError(w, acc, "reading the scheduling inbox", err)
			return nil, nil, false
		}
		return inboxCalendar(), idx, true
	}
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the calendars", err)
		return nil, nil, false
	}
	cal := cals.byName(name)
	if cal == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return nil, nil, false
	}
	idx, err := s.st.index(acc.Mailbox, cal.ID, s.cfg.MaxObjects)
	if err != nil {
		s.internalError(w, acc, "reading a calendar's index", err)
		return nil, nil, false
	}
	return cal, idx, true
}

// propUpdate is one property of a PROPPATCH, MKCALENDAR or extended MKCOL: set to the element n, or removed.
type propUpdate struct {
	set  bool
	name xml.Name
	n    *node
}

// parseUpdates reads the set and remove elements under root, in order. Remove is refused when creating.
func parseUpdates(root *node, creating bool) ([]propUpdate, bool) {
	var out []propUpdate
	for _, op := range root.Children {
		set := op.is(nsDAV, "set")
		if !set && !op.is(nsDAV, "remove") {
			continue
		}
		if !set && creating {
			return nil, false
		}
		for _, p := range op.Children {
			if !p.is(nsDAV, "prop") {
				continue
			}
			for _, v := range p.Children {
				if !validXMLName(v.Name) || len(out) >= 64 {
					return nil, false
				}
				out = append(out, propUpdate{set: set, name: v.Name, n: v})
			}
		}
	}
	return out, true
}

// The limits of the properties a client sets.
const (
	maxDisplayName = 1024
	maxDescription = 8 << 10
	maxTimezone    = 64 << 10
)

// applyUpdate applies one update to cal. It returns the status of the update: 200, 403 (protected or not a
// property we keep) or 409 (a value we refuse).
func applyUpdate(cal *Calendar, u propUpdate, creating bool) int {
	text := ""
	if u.n != nil {
		text = u.n.Text
	}
	switch u.name {
	case dav("displayname"):
		if !u.set {
			cal.DisplayName = ""
			return http.StatusOK
		}
		if len(text) > maxDisplayName || hasControl(text) || len(u.n.Children) > 0 {
			return http.StatusConflict
		}
		cal.DisplayName = text
	case caldav("calendar-description"):
		if !u.set {
			cal.Description = ""
			return http.StatusOK
		}
		if len(text) > maxDescription || hasControl(strings.NewReplacer("\n", "", "\t", "", "\r", "").Replace(text)) || len(u.n.Children) > 0 {
			return http.StatusConflict
		}
		cal.Description = text
	case xml.Name{Space: nsApple, Local: "calendar-color"}:
		if !u.set {
			cal.Color = ""
			return http.StatusOK
		}
		c := strings.TrimSpace(text)
		if !validColor(c) {
			return http.StatusConflict
		}
		cal.Color = c
	case xml.Name{Space: nsApple, Local: "calendar-order"}:
		if !u.set {
			cal.Order = ""
			return http.StatusOK
		}
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 32)
		if err != nil {
			return http.StatusConflict
		}
		cal.Order = strconv.FormatInt(n, 10)
	case caldav("calendar-timezone"):
		if !u.set {
			cal.Timezone = ""
			return http.StatusOK
		}
		if !validTimezone(text) {
			return http.StatusConflict
		}
		cal.Timezone = text
	case caldav("schedule-calendar-transp"):
		if !u.set {
			cal.Transp = ""
			return http.StatusOK
		}
		switch {
		case len(u.n.Children) == 1 && u.n.Children[0].is(nsCalDAV, "opaque"):
			cal.Transp = ""
		case len(u.n.Children) == 1 && u.n.Children[0].is(nsCalDAV, "transparent"):
			cal.Transp = "transparent"
		default:
			return http.StatusConflict
		}
	case caldav("supported-calendar-component-set"):
		if !creating || !u.set {
			return http.StatusForbidden
		}
		comps, ok := parseComponentSet(u.n)
		if !ok {
			return http.StatusConflict
		}
		cal.Components = comps
	case dav("resourcetype"):
		if !creating || !u.set || u.n.child(nsDAV, "collection") == nil || u.n.child(nsCalDAV, "calendar") == nil {
			return http.StatusForbidden
		}
	default:
		if !u.set && !containsName(knownProps, u.name) {
			return http.StatusOK // removing a property that does not exist is not an error (RFC 4918 section 14.23)
		}
		return http.StatusForbidden
	}
	return http.StatusOK
}

func validColor(c string) bool {
	if (len(c) != 7 && len(c) != 9) || c[0] != '#' {
		return false
	}
	for i := 1; i < len(c); i++ {
		if !(c[i] >= '0' && c[i] <= '9' || c[i] >= 'a' && c[i] <= 'f' || c[i] >= 'A' && c[i] <= 'F') {
			return false
		}
	}
	return true
}

// validTimezone: CALDAV:calendar-timezone is an iCalendar object holding VTIMEZONE components only (RFC 4791
// section 5.2.2).
func validTimezone(text string) bool {
	if len(text) > maxTimezone || !utf8.ValidString(text) {
		return false
	}
	cal, err := ical.Parse([]byte(text))
	if err != nil || ical.Validate(cal) != nil || len(cal.Children) == 0 {
		return false
	}
	for _, c := range cal.Children {
		if c.Name != "VTIMEZONE" {
			return false
		}
	}
	return true
}

// supportedComps are the components a calendar may hold.
var supportedComps = []string{"VEVENT", "VTODO", "VJOURNAL"}

func parseComponentSet(n *node) ([]string, bool) {
	var out []string
	for _, c := range n.Children {
		if !c.is(nsCalDAV, "comp") {
			return nil, false
		}
		name, _ := c.attr("name")
		name = strings.ToUpper(name)
		if !containsString(supportedComps, name) {
			return nil, false
		}
		if !containsString(out, name) {
			out = append(out, name)
		}
	}
	return out, len(out) > 0
}

func containsString(list []string, s string) bool {
	for _, l := range list {
		if l == s {
			return true
		}
	}
	return false
}

// propstatResult writes the outcome of updates: each name with its status, and 424 for the others when one
// failed.
func propstatResult(x *xmlWriter, updates []propUpdate, codes []int) {
	failed := false
	for _, c := range codes {
		if c != http.StatusOK {
			failed = true
		}
	}
	byCode := map[int][]xml.Name{}
	var order []int
	for i, u := range updates {
		code := codes[i]
		if failed && code == http.StatusOK {
			code = http.StatusFailedDependency
		}
		if _, ok := byCode[code]; !ok {
			order = append(order, code)
		}
		byCode[code] = append(byCode[code], u.name)
	}
	for _, code := range order {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		for _, n := range byCode[code] {
			x.empty(n)
		}
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(code))
		if code == http.StatusForbidden {
			x.open(dav("error"), false)
			x.empty(dav("cannot-modify-protected-property"))
			x.close(dav("error"))
		}
		x.close(dav("propstat"))
	}
}

// proppatch sets a calendar's properties, all or none (RFC 4918 section 9.2). Other resources keep no
// properties a client may set, so every update there is refused with 403.
func (s *Server) proppatch(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	if body == nil || !body.is(nsDAV, "propertyupdate") {
		http.Error(w, "The body is not a DAV:propertyupdate.", http.StatusBadRequest)
		return
	}
	updates, ok := parseUpdates(body, false)
	if !ok {
		http.Error(w, "The body has a property name we do not read, or too many.", http.StatusBadRequest)
		return
	}
	defer s.st.lock(acc.Mailbox)()
	codes := make([]int, len(updates))
	href := ""
	var cals *calendarList
	var cal *Calendar
	kind := t.kind
	if t.cal == inboxName {
		// The inbox and its messages keep no property a client sets.
		kind, href = kindRoot, calendarHref(acc, inboxName)
		if t.kind == kindObject {
			href = objectHref(acc, inboxName, t.obj)
		}
	}
	switch kind {
	case kindCalendar:
		var err error
		if cals, err = s.st.calendars(acc.Mailbox); err != nil {
			s.internalError(w, acc, "reading the calendars", err)
			return
		}
		if cal = cals.byName(t.cal); cal == nil {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		href = calendarHref(acc, cal.Name)
		next := *cal
		changed := false
		for i, u := range updates {
			codes[i] = applyUpdate(&next, u, false)
			changed = changed || codes[i] == http.StatusOK
		}
		allOK := true
		for _, c := range codes {
			allOK = allOK && c == http.StatusOK
		}
		if allOK && changed {
			*cal = next
			if err := s.st.writeCalendars(acc.Mailbox, cals); err != nil {
				s.internalError(w, acc, "writing the calendars", err)
				return
			}
			s.st.changed(acc.Mailbox, change{calsUpdated: []string{cal.ID}})
		}
	case kindObject:
		_, idx, ok := s.openCalendar(w, acc, t.cal)
		if !ok {
			return
		}
		if idx.Objects[t.obj] == nil {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		href = objectHref(acc, t.cal, t.obj)
		fallthrough
	default:
		if href == "" {
			switch t.kind {
			case kindRoot:
				href = rootHref()
			case kindPrincipal:
				href = principalHref(acc)
			case kindHome:
				href = homeHref(acc)
			case kindOutbox:
				href = outboxHref(acc)
			}
		}
		for i := range codes {
			codes[i] = http.StatusForbidden
		}
	}
	m := newMultistatus(w)
	m.start()
	m.x.open(dav("response"), false)
	m.x.text(dav("href"), href)
	propstatResult(m.x, updates, codes)
	m.x.close(dav("response"))
	m.finish()
}

// mkcalendar makes a calendar collection: MKCALENDAR (RFC 4791 section 5.3.1) or extended MKCOL (RFC 5689) with a
// resourcetype of collection and calendar. The properties of the body are set with it, all or none.
func (s *Server) mkcalendar(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	isMkcol := r.Method == "MKCOL"
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	var updates []propUpdate
	switch {
	case body == nil && isMkcol:
		// A plain collection cannot be made in a calendar home.
		davError(w, http.StatusForbidden, caldav("calendar-collection-location-ok"), "")
		return
	case body == nil:
	case isMkcol && body.is(nsDAV, "mkcol"), !isMkcol && body.is(nsCalDAV, "mkcalendar"):
		if updates, ok = parseUpdates(body, true); !ok {
			http.Error(w, "The body has a remove, a property name we do not read, or too many.", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "The body is not a CALDAV:mkcalendar or DAV:mkcol.", http.StatusBadRequest)
		return
	}
	if isMkcol {
		typed := false
		for _, u := range updates {
			typed = typed || u.name == dav("resourcetype")
		}
		if !typed {
			davError(w, http.StatusForbidden, caldav("calendar-collection-location-ok"), "")
			return
		}
	}
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the calendars", err)
		return
	}
	if cals.byName(t.cal) != nil {
		if isMkcol {
			w.Header().Set("Allow", allowCollection)
			http.Error(w, "A calendar exists at this URL.", http.StatusMethodNotAllowed)
			return
		}
		davError(w, http.StatusForbidden, dav("resource-must-be-null"), "")
		return
	}
	if len(cals.Calendars) >= s.cfg.MaxCalendars {
		http.Error(w, "The account has as many calendars as it may.", http.StatusInsufficientStorage)
		return
	}
	cal := &Calendar{ID: newStoreID(), Name: t.cal, Components: []string{"VEVENT", "VTODO"}, Created: s.now().Unix()}
	codes := make([]int, len(updates))
	allOK := true
	for i, u := range updates {
		codes[i] = applyUpdate(cal, u, true)
		allOK = allOK && codes[i] == http.StatusOK
	}
	if !allOK {
		root := caldav("mkcalendar-response")
		if isMkcol {
			root = dav("mkcol-response")
		}
		x := newXMLWriter()
		x.open(root, true)
		propstatResult(x, updates, codes)
		x.close(root)
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(x.b.Bytes())
		return
	}
	cals.Calendars = append(cals.Calendars, cal)
	if err := s.st.writeCalendars(acc.Mailbox, cals); err != nil {
		s.internalError(w, acc, "writing the calendars", err)
		return
	}
	s.st.changed(acc.Mailbox, change{calsCreated: []string{cal.ID}})
	w.Header().Set("Location", calendarHref(acc, cal.Name))
	w.WriteHeader(http.StatusCreated)
}

// deleteCalendar removes a calendar and its objects: first from the list, then its directory.
func (s *Server) deleteCalendar(w http.ResponseWriter, _ *http.Request, acc Account, t target) {
	defer s.st.lock(acc.Mailbox)()
	cals, err := s.st.calendars(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the calendars", err)
		return
	}
	cal := cals.byName(t.cal)
	if cal == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	if err := s.dropCalendar(acc.Mailbox, cals, cal); err != nil {
		s.internalError(w, acc, "writing the calendars", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dropCalendar removes a calendar with its objects: from the list first, then its directory. The caller holds the
// account's lock. Each event and the calendar are logged as destroyed.
func (s *Server) dropCalendar(mb store.Mailbox, cals *calendarList, cal *Calendar) error {
	// An index that cannot be read does not keep the calendar: its events cannot be told one by one then, so the
	// account's log is forgotten and every JMAP client reads the events again.
	// The comments of its to-dos go with them; those of an index not read, at the next read of the todos.
	var ids, tasks []string
	idx, ierr := s.st.index(mb, cal.ID, s.cfg.MaxObjects)
	if ierr == nil {
		ids = eventIDs(cal.ID, idx)
		for name, o := range idx.Objects {
			if isTask(cal.ID, o) {
				tasks = append(tasks, EventObjectID(cal.ID, name, o))
			}
		}
	}
	kept := make([]*Calendar, 0, len(cals.Calendars))
	for _, c := range cals.Calendars {
		if c != cal {
			kept = append(kept, c)
		}
	}
	old := cals.Calendars
	cals.Calendars = kept
	if err := s.st.writeCalendars(mb, cals); err != nil {
		cals.Calendars = old
		return err
	}
	if ierr != nil {
		s.log.Warn("caldav: a removed calendar's index could not be read; the account's changes start again", "tenant", mb.Tenant, "mailbox", mb.ID, "err", ierr)
		s.st.forget(mb)
	}
	s.st.changed(mb, change{eventsDestroyed: ids, calsDestroyed: []string{cal.ID}})
	s.st.dropComments(mb, tasks)
	if err := s.st.removeCalendar(mb, cal.ID); err != nil {
		s.log.Warn("caldav: a removed calendar's files are left", "tenant", mb.Tenant, "mailbox", mb.ID, "err", err)
	}
	return nil
}
