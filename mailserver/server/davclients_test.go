// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The client interoperability checks for calendars and contacts (M7.10, #465): the request sequences the common
// calendar and contacts programs send, replayed against the daemon behind a proxy that routes one origin as
// production does (/.well-known/carddav and /dav/addressbooks/ to CardDAV, the rest of /dav to CalDAV). Each
// profile writes its own bodies and objects, in the shape that program writes them: its discovery (well-known
// redirect, principal, home with every property it asks for, most of which we do not have), its sync without
// RFC 6578 (CTag, then the ETags of a depth-1 PROPFIND or a calendar-query, then a multiget), and its writes
// (If-None-Match on a create, If-Match on an update and a delete) with the vendor properties it adds. The real
// programs are checked by hand (docs/MAILSERVER.md section 8, the M7 rows); these keep what they need from
// breaking.

// davOrigin starts a daemon with CalDAV and CardDAV and a proxy in front, as the production route serves them on one
// host name, and returns the proxy's base URL.
func davOrigin(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0", envCardDAVAddr: "127.0.0.1:0",
	})
	cal := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addrs.CalDAV})
	card := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: addrs.CardDAV})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Forwarded-Proto", "https") // the proxy ends TLS
		p := r.URL.Path
		if p == "/.well-known/carddav" || strings.HasPrefix(p, "/dav/addressbooks/") {
			card.ServeHTTP(w, r)
			return
		}
		cal.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail next to the calendars\r\n\r\nHello.\r\n", 1)
	return proxy.URL
}

// davStep is one request of a client and what it needs from the answer.
type davStep struct {
	name    string
	method  string
	path    string // may hold {cal}, {home}, {abhome}, {principal}, {etag}, {loc}
	headers []string
	body    string
	status  int
	has     []string // the body must contain each
	hasNot  []string
	header  map[string]string // a response header must contain the value ("" only: must be absent)
	anon    bool              // sent without credentials, as a client's first request is
}

// davSession replays steps and remembers what a client remembers: the last ETag and Location.
type davSession struct {
	c    davClient
	vars map[string]string
}

func newDavSession(t *testing.T, base, user string) *davSession {
	c := davClient{t: t, base: base, user: user, mb: mbOne}
	return &davSession{c: c, vars: map[string]string{
		"{cal}": c.calendar(), "{home}": "/dav/calendars/" + mbOne.ID + "/", "{abhome}": c.home(),
		"{principal}": "/dav/principals/" + mbOne.ID + "/",
	}}
}

func (s *davSession) expand(v string) string {
	for k, x := range s.vars {
		v = strings.ReplaceAll(v, k, x)
	}
	return v
}

var (
	etagInMultistatus = regexp.MustCompile(`<D:getetag>([^<]+)</D:getetag>`)
	xmlText           = strings.NewReplacer("&#34;", `"`, "&quot;", `"`, "&amp;", "&", "&lt;", "<", "&gt;", ">")
)

func (s *davSession) run(client string, steps []davStep) {
	t := s.c.t
	t.Helper()
	for _, st := range steps {
		hdr := make([]string, len(st.headers))
		for i, h := range st.headers {
			hdr[i] = s.expand(h)
		}
		c := s.c
		if st.anon {
			c.user = ""
		}
		status, h, body := c.do(st.method, s.expand(st.path), s.expand(st.body), hdr...)
		where := client + ": " + st.name
		if status != st.status {
			t.Fatalf("%s: %s %s: status %d, want %d; body:\n%s", where, st.method, s.expand(st.path), status, st.status, body)
		}
		for _, p := range st.has {
			if !strings.Contains(body, s.expand(p)) {
				t.Fatalf("%s: missing %q in:\n%s", where, s.expand(p), body)
			}
		}
		for _, p := range st.hasNot {
			if strings.Contains(body, s.expand(p)) {
				t.Fatalf("%s: unexpected %q in:\n%s", where, s.expand(p), body)
			}
		}
		for k, v := range st.header {
			if got := h.Get(k); (v == "" && got != "") || !strings.Contains(got, v) {
				t.Fatalf("%s: header %s is %q, want %q", where, k, got, v)
			}
		}
		if status == http.StatusMultiStatus && strings.Contains(body, "<?xml") {
			var probe struct{}
			if err := xml.Unmarshal([]byte(body), &probe); err != nil {
				t.Fatalf("%s: the multistatus is not well-formed XML: %v\n%s", where, err, body)
			}
		}
		if e := h.Get("ETag"); e != "" {
			s.vars["{etag}"] = e
		} else if m := etagInMultistatus.FindStringSubmatch(body); m != nil && st.method == "REPORT" {
			s.vars["{etag}"] = xmlText.Replace(m[1])
		}
		if l := h.Get("Location"); l != "" {
			s.vars["{loc}"] = l
		}
	}
}

const (
	xmlCT  = "Content-Type: text/xml; charset=utf-8"
	icalCT = "Content-Type: text/calendar; charset=utf-8"
	vcfCT  = "Content-Type: text/vcard; charset=utf-8"
)

// crlfLines joins lines with CRLF and ends with one, as every client writes its objects.
func crlfLines(lines ...string) string { return strings.Join(lines, "\r\n") + "\r\n" }

// The calendar app of macOS and iOS: discovery through the well-known URL, the principal with Apple's and
// CalendarServer's properties, the home at depth 1 with some forty properties, a calendar made with Apple's
// MKCALENDAR (a colour with alpha and a symbolic-color attribute), sync by CTag and ETags, and an event with the
// vendor properties it always writes: a VALARM with ACTION:NONE (RFC 9074) as the default alarm, a structured
// location with quoted parameters, the travel advisory and the alarm UID; then an edit with If-Match and a delete.
func TestAppleCalendarClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	propfindPrincipal := `<?xml version="1.0" encoding="UTF-8"?>
<A:propfind xmlns:A="DAV:">
  <A:prop>
    <B:calendar-home-set xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <B:calendar-user-address-set xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <A:current-user-principal/>
    <A:displayname/>
    <C:dropbox-home-URL xmlns:C="http://calendarserver.org/ns/"/>
    <C:email-address-set xmlns:C="http://calendarserver.org/ns/"/>
    <C:notification-URL xmlns:C="http://calendarserver.org/ns/"/>
    <A:principal-collection-set/>
    <A:principal-URL/>
    <A:resource-id/>
    <B:schedule-inbox-URL xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <B:schedule-outbox-URL xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <A:supported-report-set/>
  </A:prop>
</A:propfind>`
	propfindHome := `<?xml version="1.0" encoding="UTF-8"?>
<A:propfind xmlns:A="DAV:">
  <A:prop>
    <A:add-member/>
    <C:allowed-sharing-modes xmlns:C="http://calendarserver.org/ns/"/>
    <D:autoprovisioned xmlns:D="http://apple.com/ns/ical/"/>
    <E:bulk-requests xmlns:E="http://me.com/_namespace/"/>
    <B:calendar-alarm xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <D:calendar-color xmlns:D="http://apple.com/ns/ical/"/>
    <B:calendar-description xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <B:calendar-free-busy-set xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <D:calendar-order xmlns:D="http://apple.com/ns/ical/"/>
    <B:calendar-timezone xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <A:current-user-privilege-set/>
    <B:default-alarm-vevent-date xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <B:default-alarm-vevent-datetime xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <A:displayname/>
    <C:getctag xmlns:C="http://calendarserver.org/ns/"/>
    <C:invite xmlns:C="http://calendarserver.org/ns/"/>
    <D:language-code xmlns:D="http://apple.com/ns/ical/"/>
    <D:location-code xmlns:D="http://apple.com/ns/ical/"/>
    <A:owner/>
    <C:pre-publish-url xmlns:C="http://calendarserver.org/ns/"/>
    <C:publish-url xmlns:C="http://calendarserver.org/ns/"/>
    <C:push-transports xmlns:C="http://calendarserver.org/ns/"/>
    <C:pushkey xmlns:C="http://calendarserver.org/ns/"/>
    <A:quota-available-bytes/>
    <A:quota-used-bytes/>
    <D:refreshrate xmlns:D="http://apple.com/ns/ical/"/>
    <A:resource-id/>
    <A:resourcetype/>
    <B:schedule-calendar-transp xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <B:schedule-default-calendar-URL xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <C:source xmlns:C="http://calendarserver.org/ns/"/>
    <C:subscribed-strip-alarms xmlns:C="http://calendarserver.org/ns/"/>
    <C:subscribed-strip-attachments xmlns:C="http://calendarserver.org/ns/"/>
    <C:subscribed-strip-todos xmlns:C="http://calendarserver.org/ns/"/>
    <B:supported-calendar-component-set xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <B:supported-calendar-component-sets xmlns:B="urn:ietf:params:xml:ns:caldav"/>
    <A:supported-report-set/>
    <A:sync-token/>
  </A:prop>
</A:propfind>`
	tz := strings.Join([]string{"BEGIN:VTIMEZONE", "TZID:Europe/Copenhagen", "BEGIN:DAYLIGHT", "TZOFFSETFROM:+0100", "RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU",
		"DTSTART:19810329T020000", "TZNAME:CEST", "TZOFFSETTO:+0200", "END:DAYLIGHT", "BEGIN:STANDARD", "TZOFFSETFROM:+0200",
		"RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU", "DTSTART:19961027T030000", "TZNAME:CET", "TZOFFSETTO:+0100", "END:STANDARD", "END:VTIMEZONE"}, "\r\n")
	appleEvent := func(summary string, seq string) string {
		return crlfLines("BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Apple Inc.//macOS 15.1//EN", "CALSCALE:GREGORIAN", tz,
			"BEGIN:VEVENT", "TRANSP:OPAQUE", "DTEND;TZID=Europe/Copenhagen:20261215T110000", "UID:8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10",
			"DTSTAMP:20261210T090000Z", "LOCATION:Example Street 1\\n1000 Example City", "X-APPLE-TRAVEL-ADVISORY-BEHAVIOR:AUTOMATIC",
			`X-APPLE-STRUCTURED-LOCATION;VALUE=URI;X-ADDRESS="Example Street 1\\n1000 Example City";X-APPLE-RADIUS=70.5;X-TITLE="Example Street 1":geo:55.676100,12.568300`,
			"SEQUENCE:"+seq, "SUMMARY:"+summary, "LAST-MODIFIED:20261210T090000Z", "CREATED:20261210T085900Z",
			"DTSTART;TZID=Europe/Copenhagen:20261215T100000", "X-APPLE-CREATOR-IDENTITY:com.apple.calendar",
			"BEGIN:VALARM", "X-WR-ALARMUID:0C9F7A57-2D88-4A6B-9C0B-6F2B1D8E3A11", "UID:0C9F7A57-2D88-4A6B-9C0B-6F2B1D8E3A11",
			"TRIGGER:-PT15M", "ATTACH;VALUE=URI:Chord", "ACTION:AUDIO", "X-APPLE-DEFAULT-ALARM:TRUE", "END:VALARM",
			"BEGIN:VALARM", "X-WR-ALARMUID:5E3A9D1B-7C2F-4B8E-A0D4-9F6E2C1B3A22", "UID:5E3A9D1B-7C2F-4B8E-A0D4-9F6E2C1B3A22",
			"TRIGGER;VALUE=DATE-TIME:19760401T005545Z", "ACTION:NONE", "END:VALARM",
			"END:VEVENT", "END:VCALENDAR")
	}
	mkcal := `<?xml version="1.0" encoding="UTF-8"?>
<B:mkcalendar xmlns:B="urn:ietf:params:xml:ns:caldav">
  <A:set xmlns:A="DAV:">
    <A:prop>
      <B:calendar-timezone><![CDATA[BEGIN:VCALENDAR` + "\r\nVERSION:2.0\r\nPRODID:-//Apple Inc.//macOS 15.1//EN\r\nCALSCALE:GREGORIAN\r\n" + tz + "\r\nEND:VCALENDAR\r\n" + `]]></B:calendar-timezone>
      <D:calendar-order xmlns:D="http://apple.com/ns/ical/">2</D:calendar-order>
      <B:supported-calendar-component-set>
        <B:comp name="VEVENT"/>
      </B:supported-calendar-component-set>
      <D:calendar-color xmlns:D="http://apple.com/ns/ical/" symbolic-color="custom">#882F00FF</D:calendar-color>
      <A:displayname>Work</A:displayname>
      <B:schedule-calendar-transp><B:opaque/></B:schedule-calendar-transp>
    </A:prop>
  </A:set>
</B:mkcalendar>`
	s.run("Apple Calendar", []davStep{
		{name: "well-known", method: "PROPFIND", path: "/.well-known/caldav", headers: []string{"Depth: 0", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:current-user-principal/><A:principal-URL/><A:resourcetype/></A:prop></A:propfind>`,
			status: 301, header: map[string]string{"Location": "/dav/"}},
		{name: "the first try has no credentials", method: "PROPFIND", path: "/dav/", headers: []string{"Depth: 0", xmlCT}, anon: true,
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:current-user-principal/></A:prop></A:propfind>`,
			status: 401, header: map[string]string{"WWW-Authenticate": `Basic realm="Mailkern CalDAV"`}},
		{name: "the root", method: "PROPFIND", path: "/dav/", headers: []string{"Depth: 0", xmlCT, "Brief: t", "Prefer: return=minimal"},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:current-user-principal/><A:principal-URL/><A:resourcetype/></A:prop></A:propfind>`,
			status: 207, has: []string{"<D:href>{principal}</D:href>"}},
		{name: "OPTIONS on the principal", method: "OPTIONS", path: "{principal}", status: 200,
			header: map[string]string{"DAV": "calendar-access"}},
		{name: "the principal", method: "PROPFIND", path: "{principal}", headers: []string{"Depth: 0", xmlCT}, body: propfindPrincipal,
			status: 207, has: []string{"{home}", "mailto:one@example.com", "inbox/", "outbox/", "HTTP/1.1 404"}},
		{name: "the home", method: "PROPFIND", path: "{home}", headers: []string{"Depth: 1", xmlCT}, body: propfindHome,
			status: 207, has: []string{"{cal}", "getctag", `<C:comp name="VEVENT"/>`, "schedule-inbox"}},
		{name: "principal search is not offered", method: "REPORT", path: "{principal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<A:expand-property xmlns:A="DAV:"><A:property name="calendar-proxy-write-for" namespace="http://calendarserver.org/ns/"><A:property name="displayname"/></A:property></A:expand-property>`,
			status: 403, has: []string{"supported-report"}},
		{name: "MKCALENDAR as Apple writes it", method: "MKCALENDAR", path: "{home}work-6A1F/", headers: []string{xmlCT}, body: mkcal, status: 201},
		{name: "the new calendar's colour and order", method: "PROPFIND", path: "{home}work-6A1F/", headers: []string{"Depth: 0", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><D:calendar-color xmlns:D="http://apple.com/ns/ical/"/><D:calendar-order xmlns:D="http://apple.com/ns/ical/"/><A:displayname/></A:prop></A:propfind>`,
			status: 207, has: []string{"#882F00FF", ">2<", ">Work<"}},
		{name: "the calendar's CTag", method: "PROPFIND", path: "{cal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><C:getctag xmlns:C="http://calendarserver.org/ns/"/><A:sync-token/></A:prop></A:propfind>`,
			status: 207, has: []string{"getctag"}},
		{name: "create an event", method: "PUT", path: "{cal}8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics",
			headers: []string{"Content-Type: text/calendar", "If-None-Match: *"}, body: appleEvent("Planning", "0"), status: 201},
		{name: "the ETags", method: "PROPFIND", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:getcontenttype/><A:getetag/></A:prop></A:propfind>`,
			status: 207, has: []string{"8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics", "component=vevent"}},
		{name: "multiget", method: "REPORT", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<B:calendar-multiget xmlns:B="urn:ietf:params:xml:ns:caldav"><A:prop xmlns:A="DAV:"><A:getetag/><B:calendar-data/><B:schedule-tag/></A:prop><A:href xmlns:A="DAV:">{cal}8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics</A:href></B:calendar-multiget>`,
			status: 207, has: []string{"ACTION:NONE", "X-APPLE-STRUCTURED-LOCATION", "X-TITLE=", "SUMMARY:Planning"}},
		{name: "edit with If-Match", method: "PUT", path: "{cal}8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics",
			headers: []string{"Content-Type: text/calendar", "If-Match: {etag}"}, body: appleEvent("Planning, moved", "1"), status: 204},
		{name: "a stale edit", method: "PUT", path: "{cal}8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics",
			headers: []string{"Content-Type: text/calendar", `If-Match: "stale"`}, body: appleEvent("Planning, lost", "2"), status: 412},
		{name: "read it back", method: "GET", path: "{cal}8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics", status: 200, has: []string{"SUMMARY:Planning, moved"}},
		{name: "delete with If-Match", method: "DELETE", path: "{cal}8F3C3E2A-5B7D-4C4E-9A61-2D0C9B1E4F10.ics", headers: []string{"If-Match: {etag}"}, status: 204},
		{name: "delete the calendar", method: "DELETE", path: "{home}work-6A1F/", status: 204},
	})
}

// Thunderbird's calendar: OPTIONS on the calendar URL, its depth-0 PROPFIND of the calendar and the principal, the
// ETags of a depth-1 PROPFIND, a multiget, and an event and a task as it writes them (X-MOZ properties, a DISPLAY
// alarm with Mozilla's description, a VTIMEZONE with X-LIC-LOCATION), then an update and a delete.
func TestThunderbirdCalendarClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	tz := strings.Join([]string{"BEGIN:VTIMEZONE", "TZID:Europe/Berlin", "X-LIC-LOCATION:Europe/Berlin", "BEGIN:DAYLIGHT", "TZOFFSETFROM:+0100",
		"TZOFFSETTO:+0200", "TZNAME:CEST", "DTSTART:19700329T020000", "RRULE:FREQ=YEARLY;BYDAY=-1SU;BYMONTH=3", "END:DAYLIGHT",
		"BEGIN:STANDARD", "TZOFFSETFROM:+0200", "TZOFFSETTO:+0100", "TZNAME:CET", "DTSTART:19701025T030000",
		"RRULE:FREQ=YEARLY;BYDAY=-1SU;BYMONTH=10", "END:STANDARD", "END:VTIMEZONE"}, "\r\n")
	event := func(summary, gen string) string {
		return crlfLines("BEGIN:VCALENDAR", "PRODID:-//Mozilla.org/NONSGML Mozilla Calendar V1.1//EN", "VERSION:2.0", tz,
			"BEGIN:VEVENT", "CREATED:20261210T100000Z", "LAST-MODIFIED:20261210T100500Z", "DTSTAMP:20261210T100500Z",
			"UID:3b0e2f4c-6a1d-4f8e-9b7a-5c2d1e0f9a8b", "SUMMARY:"+summary, "RRULE:FREQ=WEEKLY;BYDAY=TH",
			"DTSTART;TZID=Europe/Berlin:20261217T090000", "DTEND;TZID=Europe/Berlin:20261217T093000", "TRANSP:OPAQUE",
			"X-MOZ-GENERATION:"+gen, "X-MOZ-LASTACK:20261210T100500Z", "SEQUENCE:0",
			"BEGIN:VALARM", "ACTION:DISPLAY", "TRIGGER;VALUE=DURATION:-PT15M", "DESCRIPTION:Default Mozilla Description", "END:VALARM",
			"END:VEVENT", "END:VCALENDAR")
	}
	task := crlfLines("BEGIN:VCALENDAR", "PRODID:-//Mozilla.org/NONSGML Mozilla Calendar V1.1//EN", "VERSION:2.0", tz,
		"BEGIN:VTODO", "CREATED:20261210T101000Z", "LAST-MODIFIED:20261210T101000Z", "DTSTAMP:20261210T101000Z",
		"UID:9d4c1b2a-0e3f-4a5b-8c7d-6e5f4a3b2c1d", "SUMMARY:Send the minutes", "DUE;TZID=Europe/Berlin:20261218T120000",
		"STATUS:NEEDS-ACTION", "PERCENT-COMPLETE:0", "X-MOZ-GENERATION:1", "END:VTODO", "END:VCALENDAR")
	s.run("Thunderbird calendar", []davStep{
		{name: "OPTIONS on the calendar", method: "OPTIONS", path: "{cal}", status: 200,
			header: map[string]string{"DAV": "calendar-auto-schedule", "Allow": "REPORT"}},
		{name: "the calendar", method: "PROPFIND", path: "{cal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<D:propfind xmlns:D="DAV:" xmlns:CS="http://calendarserver.org/ns/" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:resourcetype/><D:owner/><D:current-user-principal/><D:current-user-privilege-set/><D:supported-report-set/><C:supported-calendar-component-set/><CS:getctag/></D:prop></D:propfind>`,
			status: 207, has: []string{"<C:calendar/>", "{principal}", "calendar-multiget", `<C:comp name="VTODO"/>`, "<D:write/>"}},
		{name: "the principal", method: "PROPFIND", path: "{principal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:calendar-home-set/><C:calendar-user-address-set/><C:schedule-inbox-URL/><C:schedule-outbox-URL/></D:prop></D:propfind>`,
			status: 207, has: []string{"mailto:one@example.com", "outbox/"}},
		{name: "create an event", method: "PUT", path: "{cal}3b0e2f4c-6a1d-4f8e-9b7a-5c2d1e0f9a8b.ics",
			headers: []string{icalCT, "If-None-Match: *"}, body: event("Stand-up", "1"), status: 201},
		{name: "create a task", method: "PUT", path: "{cal}9d4c1b2a-0e3f-4a5b-8c7d-6e5f4a3b2c1d.ics",
			headers: []string{icalCT, "If-None-Match: *"}, body: task, status: 201},
		{name: "the ETags", method: "PROPFIND", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<D:propfind xmlns:D="DAV:"><D:prop><D:getcontenttype/><D:resourcetype/><D:getetag/></D:prop></D:propfind>`,
			status: 207, has: []string{"3b0e2f4c-6a1d-4f8e-9b7a-5c2d1e0f9a8b.ics", "9d4c1b2a-0e3f-4a5b-8c7d-6e5f4a3b2c1d.ics", "component=vtodo"}},
		{name: "multiget", method: "REPORT", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<C:calendar-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data/></D:prop><D:href>{cal}3b0e2f4c-6a1d-4f8e-9b7a-5c2d1e0f9a8b.ics</D:href></C:calendar-multiget>`,
			status: 207, has: []string{"X-MOZ-GENERATION:1", "X-LIC-LOCATION:Europe/Berlin"}},
		{name: "update", method: "PUT", path: "{cal}3b0e2f4c-6a1d-4f8e-9b7a-5c2d1e0f9a8b.ics",
			headers: []string{icalCT, "If-Match: {etag}"}, body: event("Stand-up, shorter", "2"), status: 204},
		{name: "the tasks by a calendar-query", method: "REPORT", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VTODO"/></C:comp-filter></C:filter></C:calendar-query>`,
			status: 207, has: []string{"9d4c1b2a-0e3f-4a5b-8c7d-6e5f4a3b2c1d.ics"}, hasNot: []string{"3b0e2f4c"}},
		{name: "delete the task", method: "DELETE", path: "{cal}9d4c1b2a-0e3f-4a5b-8c7d-6e5f4a3b2c1d.ics", status: 204},
	})
}

// DAVx5 (Android) for calendars: discovery from the well-known URL, the principal and home with its properties,
// the calendar's supported-report-set (no sync-collection, so it syncs by calendar-query), the ETags by a
// calendar-query with a time range, multiget, and an event as ical4j writes it (a VTIMEZONE with TZURL, an
// all-day event), then the same in a calendar of tasks it makes with MKCALENDAR.
func TestDAVx5CalendarClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	ev := crlfLines("BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//bitfire web engineering//DAVx5 4.4 (ical4j 3.2.19)",
		"BEGIN:VEVENT", "DTSTAMP:20261210T110000Z", "UID:5a0b9c7e-2f1d-43e8-a6b5-0c9d8e7f6a5b", "SUMMARY:Holiday",
		"DTSTART;VALUE=DATE:20261224", "DTEND;VALUE=DATE:20261227", "STATUS:CONFIRMED", "CLASS:PUBLIC",
		"X-ANDROID-CUSTOM-PROPERTY:value", "END:VEVENT", "END:VCALENDAR")
	s.run("DAVx5 calendars", []davStep{
		{name: "well-known", method: "PROPFIND", path: "/.well-known/caldav", headers: []string{"Depth: 0", xmlCT},
			body: `<propfind xmlns="DAV:"><prop><current-user-principal/></prop></propfind>`, status: 301},
		{name: "the root", method: "PROPFIND", path: "/dav/", headers: []string{"Depth: 0", xmlCT},
			body: `<propfind xmlns="DAV:"><prop><current-user-principal/></prop></propfind>`, status: 207, has: []string{"{principal}"}},
		{name: "the principal", method: "PROPFIND", path: "{principal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:CAL="urn:ietf:params:xml:ns:caldav" xmlns:CARD="urn:ietf:params:xml:ns:carddav"><prop><CAL:calendar-home-set/><CARD:addressbook-home-set/><displayname/><CAL:calendar-user-address-set/><group-membership/></prop></propfind>`,
			status: 207, has: []string{"{home}", "{abhome}"}},
		{name: "the home", method: "PROPFIND", path: "{home}", headers: []string{"Depth: 1", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:CAL="urn:ietf:params:xml:ns:caldav" xmlns:CS="http://calendarserver.org/ns/" xmlns:ICAL="http://apple.com/ns/ical/"><prop><resourcetype/><displayname/><current-user-privilege-set/><owner/><CAL:calendar-description/><ICAL:calendar-color/><CAL:supported-calendar-component-set/><CS:source/><CAL:calendar-timezone/></prop></propfind>`,
			status: 207, has: []string{"{cal}"}},
		{name: "what the calendar supports", method: "PROPFIND", path: "{cal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:CS="http://calendarserver.org/ns/"><prop><CS:getctag/><sync-token/><supported-report-set/></prop></propfind>`,
			status: 207, has: []string{"calendar-query"}, hasNot: []string{"sync-collection"}},
		{name: "create an all-day event", method: "PUT", path: "{cal}5a0b9c7e-2f1d-43e8-a6b5-0c9d8e7f6a5b.ics",
			headers: []string{"Content-Type: text/calendar; charset=utf-8", "If-None-Match: *"}, body: ev, status: 201},
		{name: "a second create of the same name is a conflict", method: "PUT", path: "{cal}5a0b9c7e-2f1d-43e8-a6b5-0c9d8e7f6a5b.ics",
			headers: []string{icalCT, "If-None-Match: *"}, body: ev, status: 412},
		{name: "the same UID under another name names the first", method: "PUT", path: "{cal}copy.ics",
			headers: []string{icalCT, "If-None-Match: *"}, body: ev, status: 403,
			has: []string{"no-uid-conflict", "{cal}5a0b9c7e-2f1d-43e8-a6b5-0c9d8e7f6a5b.ics"}},
		{name: "the ETags in a time range", method: "REPORT", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<CAL:calendar-query xmlns="DAV:" xmlns:CAL="urn:ietf:params:xml:ns:caldav"><prop><getetag/></prop><CAL:filter><CAL:comp-filter name="VCALENDAR"><CAL:comp-filter name="VEVENT"><CAL:time-range start="20261101T000000Z"/></CAL:comp-filter></CAL:comp-filter></CAL:filter></CAL:calendar-query>`,
			status: 207, has: []string{"5a0b9c7e-2f1d-43e8-a6b5-0c9d8e7f6a5b.ics"}},
		{name: "multiget", method: "REPORT", path: "{cal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<CAL:calendar-multiget xmlns="DAV:" xmlns:CAL="urn:ietf:params:xml:ns:caldav"><prop><getcontenttype/><getetag/><CAL:schedule-tag/><CAL:calendar-data/></prop><href>{cal}5a0b9c7e-2f1d-43e8-a6b5-0c9d8e7f6a5b.ics</href><href>{cal}missing.ics</href></CAL:calendar-multiget>`,
			status: 207, has: []string{"DTSTART;VALUE=DATE:20261224", "HTTP/1.1 404"}},
		{name: "a calendar for tasks", method: "MKCALENDAR", path: "{home}tasks-9e1c/", headers: []string{xmlCT},
			body:   `<CAL:mkcalendar xmlns="DAV:" xmlns:CAL="urn:ietf:params:xml:ns:caldav" xmlns:ICAL="http://apple.com/ns/ical/"><set><prop><displayname>Tasks</displayname><ICAL:calendar-color>#FF0000FF</ICAL:calendar-color><CAL:supported-calendar-component-set><CAL:comp name="VTODO"/></CAL:supported-calendar-component-set></prop></set></CAL:mkcalendar>`,
			status: 201},
		{name: "an event is refused there", method: "PUT", path: "{home}tasks-9e1c/x.ics", headers: []string{icalCT, "If-None-Match: *"}, body: ev,
			status: 403, has: []string{"supported-calendar-component"}},
	})
}

// GNOME Evolution: a calendar-query for the events of a time range with their data, the calendar's CTag, and an
// event with Evolution's own alarm and properties.
func TestEvolutionCalendarClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	ev := crlfLines("BEGIN:VCALENDAR", "CALSCALE:GREGORIAN", "PRODID:-//Ximian//NONSGML Evolution Calendar//EN", "VERSION:2.0",
		"BEGIN:VEVENT", "UID:20261210T120000Z-1234-1000-1-1@example.com", "DTSTAMP:20261210T120000Z",
		"DTSTART;TZID=/freeassociation.sourceforge.net/Europe/Copenhagen:20261216T140000",
		"DTEND;TZID=/freeassociation.sourceforge.net/Europe/Copenhagen:20261216T150000",
		"SEQUENCE:1", "SUMMARY:Review", "CLASS:PUBLIC", "TRANSP:OPAQUE", "CREATED:20261210T120000Z", "LAST-MODIFIED:20261210T120000Z",
		"BEGIN:VALARM", "X-EVOLUTION-ALARM-UID:20261210T120000Z-1234-1000-1-2@example.com", "ACTION:DISPLAY",
		"TRIGGER;VALUE=DURATION;RELATED=START:-PT15M", "DESCRIPTION:Review", "END:VALARM", "END:VEVENT", "END:VCALENDAR")
	s.run("Evolution", []davStep{
		{name: "the calendar", method: "PROPFIND", path: "{cal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<D:propfind xmlns:D="DAV:" xmlns:CS="http://calendarserver.org/ns/" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:displayname/><D:resourcetype/><CS:getctag/><C:supported-calendar-component-set/><C:calendar-timezone/><D:current-user-privilege-set/></D:prop></D:propfind>`,
			status: 207, has: []string{"getctag"}},
		{name: "create", method: "PUT", path: "{cal}20261210T120000Z-1234-1000-1-1@example.com.ics",
			headers: []string{icalCT, "If-None-Match: *"}, body: ev, status: 201},
		{name: "the events of a range", method: "REPORT", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"><C:time-range start="20261201T000000Z" end="20270101T000000Z"/></C:comp-filter></C:comp-filter></C:filter></C:calendar-query>`,
			status: 207, has: []string{"X-EVOLUTION-ALARM-UID", "SUMMARY:Review"}},
		{name: "outside the range", method: "REPORT", path: "{cal}", headers: []string{"Depth: 1", xmlCT},
			body:   `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"><C:time-range start="20270101T000000Z" end="20270201T000000Z"/></C:comp-filter></C:comp-filter></C:filter></C:calendar-query>`,
			status: 207, hasNot: []string{"1234-1000-1-1"}},
	})
}

// The contacts app of macOS and iOS: discovery through /.well-known/carddav, the principal with me-card, the home
// at depth 1 with its properties, sync by CTag, ETags and multiget, and the cards it writes: vCard 3.0 with
// grouped labels (item1.X-ABLabel), an inline photo (ENCODING=b), X-ABShowAs, a birthday without a year as Apple
// marks it, and a group as X-ADDRESSBOOKSERVER-KIND with its members.
func TestAppleContactsClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	photo := strings.Repeat("/9j/4AAQSkZJRgABAQAAAQABAAD", 4)
	person := func(note string) string {
		return crlfLines("BEGIN:VCARD", "VERSION:3.0", "PRODID:-//Apple Inc.//macOS 15.1//EN", "N:Example;Ann;;;", "FN:Ann Example",
			"ORG:Example Ltd;", "TITLE:Engineer", "item1.EMAIL;type=INTERNET;type=pref:ann@example.org", "item1.X-ABLabel:_$!<Other>!$_",
			"TEL;type=CELL;type=VOICE;type=pref:+45 12 34 56 78", "item2.ADR;type=HOME;type=pref:;;Example Street 1;Example City;;1000;Denmark",
			"item2.X-ABADR:dk", "BDAY;X-APPLE-OMIT-YEAR=1604:1604-03-15", "NOTE:"+note,
			"PHOTO;ENCODING=b;TYPE=JPEG:"+photo, "X-ABShowAs:PERSON", "UID:1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D",
			"REV:2026-12-10T12:00:00Z", "END:VCARD")
	}
	group := crlfLines("BEGIN:VCARD", "VERSION:3.0", "PRODID:-//Apple Inc.//macOS 15.1//EN", "N:Team", "FN:Team",
		"X-ADDRESSBOOKSERVER-KIND:group", "X-ADDRESSBOOKSERVER-MEMBER:urn:uuid:1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D",
		"REV:2026-12-10T12:01:00Z", "UID:7F8E9D0C-1B2A-4C3D-9E8F-7A6B5C4D3E2F", "END:VCARD")
	s.run("Apple Contacts", []davStep{
		{name: "well-known", method: "PROPFIND", path: "/.well-known/carddav", headers: []string{"Depth: 0", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:current-user-principal/><A:principal-URL/><A:resourcetype/></A:prop></A:propfind>`,
			status: 301, header: map[string]string{"Location": "/dav/"}},
		{name: "the root", method: "PROPFIND", path: "/dav/", headers: []string{"Depth: 0", xmlCT},
			body: `<A:propfind xmlns:A="DAV:"><A:prop><A:current-user-principal/></A:prop></A:propfind>`, status: 207, has: []string{"{principal}"}},
		{name: "the home without credentials", method: "PROPFIND", path: "{abhome}", headers: []string{"Depth: 0", xmlCT}, anon: true,
			body: `<A:propfind xmlns:A="DAV:"><A:prop><A:resourcetype/></A:prop></A:propfind>`, status: 401,
			header: map[string]string{"WWW-Authenticate": `Basic realm="Mailkern CardDAV"`}},
		{name: "the principal", method: "PROPFIND", path: "{principal}", headers: []string{"Depth: 0", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><B:addressbook-home-set xmlns:B="urn:ietf:params:xml:ns:carddav"/><B:directory-gateway xmlns:B="urn:ietf:params:xml:ns:carddav"/><A:displayname/><C:email-address-set xmlns:C="http://calendarserver.org/ns/"/><C:me-card xmlns:C="http://calendarserver.org/ns/"/><A:principal-collection-set/><A:principal-URL/><A:resource-id/><A:supported-report-set/></A:prop></A:propfind>`,
			status: 207, has: []string{"{abhome}"}},
		{name: "the home", method: "PROPFIND", path: "{abhome}", headers: []string{"Depth: 1", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:add-member/><E:bulk-requests xmlns:E="http://me.com/_namespace/"/><A:current-user-privilege-set/><A:displayname/><C:getctag xmlns:C="http://calendarserver.org/ns/"/><B:max-image-size xmlns:B="urn:ietf:params:xml:ns:carddav"/><B:max-resource-size xmlns:B="urn:ietf:params:xml:ns:carddav"/><C:me-card xmlns:C="http://calendarserver.org/ns/"/><A:owner/><C:push-transports xmlns:C="http://calendarserver.org/ns/"/><C:pushkey xmlns:C="http://calendarserver.org/ns/"/><A:quota-available-bytes/><A:quota-used-bytes/><A:resource-id/><A:resourcetype/><A:supported-report-set/><A:sync-token/></A:prop></A:propfind>`,
			status: 207, has: []string{"{abhome}contacts/", "addressbook", "getctag"}},
		{name: "create a person", method: "PUT", path: "{abhome}contacts/1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D.vcf",
			headers: []string{"Content-Type: text/vcard", "If-None-Match: *"}, body: person("First."), status: 201},
		{name: "create a group", method: "PUT", path: "{abhome}contacts/7F8E9D0C-1B2A-4C3D-9E8F-7A6B5C4D3E2F.vcf",
			headers: []string{"Content-Type: text/vcard", "If-None-Match: *"}, body: group, status: 201},
		{name: "the ETags", method: "PROPFIND", path: "{abhome}contacts/", headers: []string{"Depth: 1", xmlCT},
			body:   `<A:propfind xmlns:A="DAV:"><A:prop><A:getetag/><A:resourcetype/></A:prop></A:propfind>`,
			status: 207, has: []string{"1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D.vcf", "7F8E9D0C-1B2A-4C3D-9E8F-7A6B5C4D3E2F.vcf"}},
		{name: "multiget", method: "REPORT", path: "{abhome}contacts/", headers: []string{"Depth: 1", xmlCT},
			body:   `<B:addressbook-multiget xmlns:B="urn:ietf:params:xml:ns:carddav"><A:prop xmlns:A="DAV:"><A:getetag/><B:address-data/></A:prop><A:href xmlns:A="DAV:">{abhome}contacts/1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D.vcf</A:href><A:href xmlns:A="DAV:">{abhome}contacts/7F8E9D0C-1B2A-4C3D-9E8F-7A6B5C4D3E2F.vcf</A:href></B:addressbook-multiget>`,
			status: 207, has: []string{"item1.X-ABLabel:_$!&lt;Other&gt;!$_", "X-APPLE-OMIT-YEAR=1604", "PHOTO;ENCODING=b;TYPE=JPEG:", "X-ADDRESSBOOKSERVER-KIND:group"}},
		{name: "edit with If-Match", method: "PUT", path: "{abhome}contacts/1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D.vcf",
			headers: []string{"Content-Type: text/vcard", "If-Match: {etag}"}, body: person("Second."), status: 204},
		{name: "read it back", method: "GET", path: "{abhome}contacts/1A2B3C4D-5E6F-4A7B-8C9D-0E1F2A3B4C5D.vcf", status: 200,
			has: []string{"NOTE:Second.", "VERSION:3.0"}},
		{name: "delete the group", method: "DELETE", path: "{abhome}contacts/7F8E9D0C-1B2A-4C3D-9E8F-7A6B5C4D3E2F.vcf", status: 204},
	})
}

// Thunderbird's address book: discovery from the well-known URL, the home's address books, the ETags and data of
// a depth-1 PROPFIND and a multiget (its sync without a sync-token), and the vCard 4.0 cards it writes.
func TestThunderbirdContactsClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	card := func(fn string) string {
		return crlfLines("BEGIN:VCARD", "VERSION:4.0", "EMAIL;PREF=1:bo@example.net", "FN:"+fn, "N:Sample;Bo;;;",
			"TEL;TYPE=work;VALUE=TEXT:+45 87 65 43 21", "NOTE:From the address book", "UID:c9b8a7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d", "END:VCARD")
	}
	s.run("Thunderbird contacts", []davStep{
		{name: "well-known", method: "PROPFIND", path: "/.well-known/carddav", headers: []string{"Depth: 0", xmlCT},
			body: `<propfind xmlns="DAV:"><prop><current-user-principal/></prop></propfind>`, status: 301},
		{name: "the principal", method: "PROPFIND", path: "{principal}", headers: []string{"Depth: 0", xmlCT},
			body: `<propfind xmlns="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><prop><card:addressbook-home-set/></prop></propfind>`, status: 207, has: []string{"{abhome}"}},
		{name: "the address books", method: "PROPFIND", path: "{abhome}", headers: []string{"Depth: 1", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:cs="http://calendarserver.org/ns/"><prop><resourcetype/><displayname/><current-user-privilege-set/></prop></propfind>`,
			status: 207, has: []string{"{abhome}contacts/", "addressbook"}},
		{name: "create", method: "PUT", path: "{abhome}contacts/c9b8a7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d.vcf",
			headers: []string{vcfCT, "If-None-Match: *"}, body: card("Bo Sample"), status: 201},
		{name: "the ETags and the sync token", method: "PROPFIND", path: "{abhome}contacts/", headers: []string{"Depth: 1", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:cs="http://calendarserver.org/ns/"><prop><resourcetype/><getetag/><cs:getctag/><sync-token/></prop></propfind>`,
			status: 207, has: []string{"c9b8a7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d.vcf"}},
		{name: "multiget", method: "REPORT", path: "{abhome}contacts/", headers: []string{"Depth: 1", xmlCT},
			body:   `<card:addressbook-multiget xmlns="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav"><prop><getetag/><card:address-data/></prop><href>{abhome}contacts/c9b8a7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d.vcf</href></card:addressbook-multiget>`,
			status: 207, has: []string{"FN:Bo Sample", "VERSION:4.0"}},
		{name: "update", method: "PUT", path: "{abhome}contacts/c9b8a7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d.vcf",
			headers: []string{vcfCT, "If-Match: {etag}"}, body: card("Bo B. Sample"), status: 204},
		{name: "delete", method: "DELETE", path: "{abhome}contacts/c9b8a7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d.vcf", headers: []string{"If-Match: {etag}"}, status: 204},
	})
}

// DAVx5 for contacts: supported-address-data (which tells it 4.0 is welcome), the ETags of a depth-1 PROPFIND,
// multiget, a card and a group as ez-vcard writes them (KIND:group with MEMBER, in a 4.0 address book), and a 3.0
// card with DAVx5's group form.
func TestDAVx5ContactsClient(t *testing.T) {
	s := newDavSession(t, davOrigin(t), "one@example.com")
	c4 := crlfLines("BEGIN:VCARD", "VERSION:4.0", "PRODID:ez-vcard 0.12.1", "UID:2c7f1d0e-9b8a-4f6e-8d5c-4b3a2f1e0d9c",
		"FN:Cy Example", "N:Example;Cy;;;", "TEL;TYPE=cell:+45 11 22 33 44", "EMAIL;TYPE=home:cy@example.org",
		"ANNIVERSARY:20100612", "BDAY:--0512", "REV:20261210T130000Z", "END:VCARD")
	g4 := crlfLines("BEGIN:VCARD", "VERSION:4.0", "PRODID:ez-vcard 0.12.1", "UID:6e5d4c3b-2a1f-4e0d-9c8b-7a6f5e4d3c2b",
		"KIND:group", "FN:Friends", "MEMBER:urn:uuid:2c7f1d0e-9b8a-4f6e-8d5c-4b3a2f1e0d9c", "REV:20261210T130100Z", "END:VCARD")
	c3 := crlfLines("BEGIN:VCARD", "VERSION:3.0", "PRODID:ez-vcard 0.12.1", "UID:0d9c8b7a-6f5e-4d3c-8b2a-1f0e9d8c7b6a",
		"FN:Dee Example", "N:Example;Dee;;;", "CATEGORIES:Friends", "X-PHONETIC-FIRST-NAME:Dee", "REV:20261210T130200Z", "END:VCARD")
	s.run("DAVx5 contacts", []davStep{
		{name: "the address books", method: "PROPFIND", path: "{abhome}", headers: []string{"Depth: 1", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:CARD="urn:ietf:params:xml:ns:carddav"><prop><resourcetype/><displayname/><current-user-privilege-set/><owner/><CARD:addressbook-description/><CARD:supported-address-data/></prop></propfind>`,
			status: 207, has: []string{"{abhome}contacts/", `version="4.0"`, `version="3.0"`}},
		{name: "what the book supports", method: "PROPFIND", path: "{abhome}contacts/", headers: []string{"Depth: 0", xmlCT},
			body:   `<propfind xmlns="DAV:" xmlns:CS="http://calendarserver.org/ns/"><prop><CS:getctag/><sync-token/><supported-report-set/></prop></propfind>`,
			status: 207, has: []string{"addressbook-multiget"}, hasNot: []string{"sync-collection"}},
		{name: "a 4.0 card", method: "PUT", path: "{abhome}contacts/2c7f1d0e-9b8a-4f6e-8d5c-4b3a2f1e0d9c.vcf",
			headers: []string{"Content-Type: text/vcard; version=4.0; charset=utf-8", "If-None-Match: *"}, body: c4, status: 201},
		{name: "a 4.0 group", method: "PUT", path: "{abhome}contacts/6e5d4c3b-2a1f-4e0d-9c8b-7a6f5e4d3c2b.vcf",
			headers: []string{"Content-Type: text/vcard; version=4.0; charset=utf-8", "If-None-Match: *"}, body: g4, status: 201},
		{name: "a 3.0 card", method: "PUT", path: "{abhome}contacts/0d9c8b7a-6f5e-4d3c-8b2a-1f0e9d8c7b6a.vcf",
			headers: []string{vcfCT, "If-None-Match: *"}, body: c3, status: 201},
		{name: "the ETags", method: "PROPFIND", path: "{abhome}contacts/", headers: []string{"Depth: 1", xmlCT},
			body:   `<propfind xmlns="DAV:"><prop><resourcetype/><getetag/></prop></propfind>`,
			status: 207, has: []string{"2c7f1d0e", "6e5d4c3b", "0d9c8b7a"}},
		{name: "multiget, asking for 4.0", method: "REPORT", path: "{abhome}contacts/", headers: []string{"Depth: 0", xmlCT},
			body:   `<CARD:addressbook-multiget xmlns="DAV:" xmlns:CARD="urn:ietf:params:xml:ns:carddav"><prop><getcontenttype/><getetag/><CARD:address-data content-type="text/vcard" version="4.0"/></prop><href>{abhome}contacts/2c7f1d0e-9b8a-4f6e-8d5c-4b3a2f1e0d9c.vcf</href><href>{abhome}contacts/6e5d4c3b-2a1f-4e0d-9c8b-7a6f5e4d3c2b.vcf</href></CARD:addressbook-multiget>`,
			status: 207, has: []string{"BDAY:--0512", "KIND:group", "MEMBER:urn:uuid:2c7f1d0e"}},
		{name: "a GET asking for 4.0", method: "GET", path: "{abhome}contacts/2c7f1d0e-9b8a-4f6e-8d5c-4b3a2f1e0d9c.vcf",
			headers: []string{"Accept: text/vcard;q=0.8, text/vcard;version=4.0"}, status: 200, has: []string{"FN:Cy Example"}},
	})
}
