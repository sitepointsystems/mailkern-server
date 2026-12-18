package caldav

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// FuzzParseXML: any body is read within the limits or refused, and never panics.
func FuzzParseXML(f *testing.F) {
	f.Add([]byte(propfindAll))
	f.Add([]byte(query(`<C:comp-filter name="VEVENT"><C:time-range start="20261210T000000Z"/></C:comp-filter>`)))
	f.Add([]byte(`<?xml version="1.0"?><!DOCTYPE a [<!ENTITY e "x">]><a>&e;</a>`))
	f.Add([]byte(`<x:a xmlns:x="u"><y:b xmlns:y="v"/></x:a>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		n, err := parseXML(data)
		if err != nil {
			return
		}
		elements := 0
		var walk func(*node, int)
		walk = func(n *node, depth int) {
			elements++
			if depth > MaxXMLDepth || len(n.Text) > MaxXMLText || len(n.Attrs) > MaxXMLAttrs {
				t.Fatalf("beyond a limit at depth %d", depth)
			}
			for _, c := range n.Children {
				walk(c, depth+1)
			}
		}
		walk(n, 1)
		if elements > MaxXMLElements {
			t.Fatalf("%d elements", elements)
		}
	})
}

// FuzzParseTarget: a path names one resource of a known kind with checked segments, or nothing.
func FuzzParseTarget(f *testing.F) {
	for _, p := range []string{"/dav/", "/dav/principals/" + accA.Mailbox.ID + "/", defCal, defCal + "a%20b.ics", defCal + "%2e%2e", "/dav/calendars/x/y/z"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		tg, ok := parseTarget(p)
		if !ok {
			return
		}
		switch tg.kind {
		case kindRoot:
		case kindObject:
			if checkObjectName(tg.obj) != nil {
				t.Fatalf("object name %q", tg.obj)
			}
			fallthrough
		case kindCalendar:
			if checkCalendarName(tg.cal) != nil {
				t.Fatalf("calendar name %q", tg.cal)
			}
			fallthrough
		case kindHome, kindPrincipal, kindOutbox:
			if len(tg.account) != 36 {
				t.Fatalf("account %q", tg.account)
			}
		default:
			t.Fatalf("kind %d", tg.kind)
		}
	})
}

// FuzzFilter: a calendar-query body either is refused or its filter runs over a sample object without panicking,
// and the answer from the index never leaves out an object the full evaluation matches.
func FuzzFilter(f *testing.F) {
	f.Add(query(`<C:comp-filter name="VEVENT"><C:time-range start="20261210T000000Z" end="20261211T000000Z"/></C:comp-filter>`))
	f.Add(query(`<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match negate-condition="yes">a</C:text-match></C:prop-filter></C:comp-filter>`))
	f.Add(query(`<C:comp-filter name="VEVENT"><C:prop-filter name="ATTENDEE"><C:param-filter name="PARTSTAT"><C:is-not-defined/></C:param-filter></C:prop-filter></C:comp-filter>`))
	f.Add(query(`<C:comp-filter name="VTODO"><C:time-range end="20270101T000000Z"/></C:comp-filter>`))
	f.Add(query(`<C:comp-filter name="VEVENT"><C:time-range start="20261224T000000Z" end="20261225T000000Z"/></C:comp-filter>`))
	f.Add(query(`<C:comp-filter name="VEVENT"><C:time-range start="20270101T120000Z" end="20270101T130000Z"/></C:comp-filter>`))
	objects := []string{
		event("e@example.com", "20261210T100000Z", "20261210T110000Z", "SUMMARY:Planning", "RRULE:FREQ=WEEKLY;UNTIL=20270110T100000Z", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:one@example.com"),
		strings.Replace(event("b@example.com", "X", "Y"), "DTSTART:X\r\nDTEND:Y", "DTSTART;TZID=Europe/Berlin:20261220T120000\r\nDURATION:P1D", 1),
		todo("t@example.com", "20261215T100000Z"),
		event("one@example.com", "20261224T100000Z", "20261224T110000Z"),
		strings.Replace(event("f@example.com", "X", "Y", "RRULE:FREQ=DAILY;COUNT=10"), "DTSTART:X\r\nDTEND:Y", "DTSTART:20261231T230000\r\nDTEND:20261231T233000", 1),
		recurringWithOverrides,
	}
	zones := []*time.Location{nil, time.UTC, time.FixedZone("", 14*3600), time.FixedZone("", -12*3600), time.FixedZone("", 20*3600)}
	cals := make([]*ical.Component, len(objects))
	comps := make([]string, len(objects))
	for i, o := range objects {
		c, err := ical.Parse([]byte(o))
		if err != nil {
			f.Fatal(err)
		}
		cals[i] = c
		comps[i], _, _ = checkResource(c, supportedComps)
	}
	f.Fuzz(func(t *testing.T, body string) {
		n, err := parseXML([]byte(body))
		if err != nil || !n.is(nsCalDAV, "calendar-query") {
			return
		}
		cf, err := parseFilter(n.child(nsCalDAV, "filter"))
		if err != nil {
			return
		}
		for i, c := range cals {
			sp, exact := objectSpan(c, comps[i])
			o := &Object{Comp: comps[i], Span: sp, Exact: exact}
			for _, z := range zones {
				full := matchVCalendar(cf, c, z)
				if !indexOnly(cf) {
					continue
				}
				idx := matchIndex(cf, o)
				if full && !idx {
					t.Fatalf("the index leaves out object %d (floating zone %v)", i, z)
				}
				if exact && idx != full {
					t.Fatalf("the exact index of object %d says %v, the evaluation %v", i, idx, full)
				}
			}
		}
	})
}

// FuzzPut: whatever a client puts is stored and given back byte for byte (or, when the answer has no ETag
// because scheduling changed it, as a valid object), or refused with a 4xx; never a 5xx.
func FuzzPut(f *testing.F) {
	f.Add(event("e@example.com", "20261210T100000Z", "20261210T110000Z"))
	f.Add(todo("t@example.com", "20261215T100000Z"))
	f.Add(strings.Replace(event("e@example.com", "20261210T100000Z", "20261210T110000Z"), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:REQUEST", 1))
	f.Add("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n")
	f.Add(meeting("m@example.com", "20261210T100000Z", "20261210T110000Z", "ATTENDEE:mailto:b@example.com"))
	ts := newTestServer(f, nil)
	f.Fuzz(func(t *testing.T, body string) {
		ts.t = t // the helpers report to the running input, not to f
		w := ts.put(defCal+"f.ics", body)
		switch {
		case w.Code == http.StatusCreated || w.Code == http.StatusNoContent:
			g := ts.do(http.MethodGet, defCal+"f.ics", "")
			if g.Code != http.StatusOK || w.Header().Get("ETag") != "" && g.Body.String() != body {
				t.Fatalf("GET after PUT: %d", g.Code)
			}
			if c, err := ical.Parse(g.Body.Bytes()); err != nil || ical.Validate(c) != nil {
				t.Fatalf("the stored object does not read back: %v", err)
			}
			if d := ts.do(http.MethodDelete, defCal+"f.ics", ""); d.Code != http.StatusNoContent {
				t.Fatalf("DELETE: %d", d.Code)
			}
		case w.Code >= 500:
			t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
		}
	})
}
