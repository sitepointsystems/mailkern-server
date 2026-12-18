package caldav

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fillCalendar puts the objects the query tests ask about into the default calendar.
func fillCalendar(t *testing.T, ts *testServer) {
	t.Helper()
	objs := map[string]string{
		"dec.ics":      event("dec@example.com", "20261210T100000Z", "20261210T110000Z", "SUMMARY:Planning meeting", "LOCATION;ALTREP=\"http://example.com/room\":Room 1", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:one@example.com"),
		"jan.ics":      event("jan@example.com", "20270115T090000Z", "20270115T093000Z", "SUMMARY:Review", "ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:two@example.com"),
		"weekly.ics":   event("weekly@example.com", "20261201T080000Z", "20261201T083000Z", "SUMMARY:Stand-up", "RRULE:FREQ=WEEKLY;UNTIL=20261222T080000Z"),
		"forever.ics":  event("forever@example.com", "20260105T080000Z", "20260105T083000Z", "SUMMARY:Daily", "RRULE:FREQ=DAILY"),
		"berlin.ics":   strings.Replace(event("berlin@example.com", "X", "Y", "SUMMARY:Lunch"), "DTSTART:X\r\nDTEND:Y", "DTSTART;TZID=Europe/Berlin:20261220T120000\r\nDTEND;TZID=Europe/Berlin:20261220T130000", 1),
		"floating.ics": strings.Replace(event("floating@example.com", "X", "Y", "SUMMARY:Floating"), "DTSTART:X\r\nDTEND:Y", "DTSTART:20261231T230000\r\nDTEND:20261231T235900", 1),
		"allday.ics":   strings.Replace(event("allday@example.com", "X", "Y", "SUMMARY:Holiday"), "DTSTART:X\r\nDTEND:Y", "DTSTART;VALUE=DATE:20261225\r\nDTEND;VALUE=DATE:20261226", 1),
		"todo.ics":     todo("todo@example.com", "20261215T100000Z"),
	}
	for name, obj := range objs {
		expect(t, ts.put(defCal+name, obj), http.StatusCreated)
	}
}

var hrefRE = regexp.MustCompile(`<D:href>[^<]*/calendar/([^<]*)</D:href>`)

// names are the objects a multistatus names, sorted.
func names(body string) []string {
	var out []string
	for _, m := range hrefRE.FindAllStringSubmatch(body, -1) {
		if m[1] != "" {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

func query(filter string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">
  <D:prop><D:getetag/></D:prop>
  <C:filter><C:comp-filter name="VCALENDAR">` + filter + `</C:comp-filter></C:filter>
</C:calendar-query>`
}

func TestCalendarQuery(t *testing.T) {
	ts := newTestServer(t, nil)
	fillCalendar(t, ts)
	cases := []struct {
		name, filter string
		want         []string
	}{
		{"everything", ``, []string{"allday.ics", "berlin.ics", "dec.ics", "floating.ics", "forever.ics", "jan.ics", "todo.ics", "weekly.ics"}},
		{"events", `<C:comp-filter name="VEVENT"/>`, []string{"allday.ics", "berlin.ics", "dec.ics", "floating.ics", "forever.ics", "jan.ics", "weekly.ics"}},
		{"to-dos", `<C:comp-filter name="vtodo"/>`, []string{"todo.ics"}},
		// The weekly stand-up is on Tuesdays (1, 8, 15, 22 December), so not on Thursday the 10th; the daily one is.
		{"10 December", `<C:comp-filter name="VEVENT"><C:time-range start="20261210T000000Z" end="20261211T000000Z"/></C:comp-filter>`, []string{"dec.ics", "forever.ics"}},
		{"a Tuesday", `<C:comp-filter name="VEVENT"><C:time-range start="20261215T000000Z" end="20261216T000000Z"/></C:comp-filter>`, []string{"forever.ics", "weekly.ics"}},
		{"the stand-up's half hour", `<C:comp-filter name="VEVENT"><C:time-range start="20261222T080000Z" end="20261222T083000Z"/></C:comp-filter>`, []string{"forever.ics", "weekly.ics"}},
		// The weekly rule ended on 22 December, so after it only the endless one and January remain.
		{"January", `<C:comp-filter name="VEVENT"><C:time-range start="20270101T000000Z" end="20270201T000000Z"/></C:comp-filter>`, []string{"floating.ics", "forever.ics", "jan.ics"}},
		// 12:00 in Berlin is 11:00 UTC; the daily one is at 08:00.
		{"Berlin lunch in UTC", `<C:comp-filter name="VEVENT"><C:time-range start="20261220T110000Z" end="20261220T113000Z"/></C:comp-filter>`, []string{"berlin.ics"}},
		{"Berlin before lunch", `<C:comp-filter name="VEVENT"><C:time-range start="20261220T090000Z" end="20261220T105959Z"/></C:comp-filter>`, nil},
		{"open start", `<C:comp-filter name="VEVENT"><C:time-range end="20260106T000000Z"/></C:comp-filter>`, []string{"forever.ics"}},
		{"open end", `<C:comp-filter name="VEVENT"><C:time-range start="20270115T093000Z"/></C:comp-filter>`, []string{"forever.ics"}},
		{"the all-day event", `<C:comp-filter name="VEVENT"><C:time-range start="20261225T120000Z" end="20261225T130000Z"/></C:comp-filter>`, []string{"allday.ics"}},
		{"due date", `<C:comp-filter name="VTODO"><C:time-range start="20261215T000000Z" end="20261216T000000Z"/></C:comp-filter>`, []string{"todo.ics"}},
		{"due date missed", `<C:comp-filter name="VTODO"><C:time-range start="20261216T000000Z" end="20261217T000000Z"/></C:comp-filter>`, nil},
		{"summary text", `<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match>MEETING</C:text-match></C:prop-filter></C:comp-filter>`, []string{"dec.ics"}},
		{"summary octet", `<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match collation="i;octet">MEETING</C:text-match></C:prop-filter></C:comp-filter>`, nil},
		{"summary negated", `<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match negate-condition="yes">a</C:text-match></C:prop-filter></C:comp-filter>`, []string{"berlin.ics", "jan.ics"}},
		{"no RRULE", `<C:comp-filter name="VEVENT"><C:prop-filter name="RRULE"><C:is-not-defined/></C:prop-filter></C:comp-filter>`, []string{"allday.ics", "berlin.ics", "dec.ics", "floating.ics", "jan.ics"}},
		{"no VTODO", `<C:comp-filter name="VTODO"><C:is-not-defined/></C:comp-filter>`, []string{"allday.ics", "berlin.ics", "dec.ics", "floating.ics", "forever.ics", "jan.ics", "weekly.ics"}},
		{"accepted", `<C:comp-filter name="VEVENT"><C:prop-filter name="ATTENDEE"><C:param-filter name="PARTSTAT"><C:text-match>accepted</C:text-match></C:param-filter></C:prop-filter></C:comp-filter>`, []string{"dec.ics"}},
		{"has ALTREP", `<C:comp-filter name="VEVENT"><C:prop-filter name="LOCATION"><C:param-filter name="ALTREP"/></C:prop-filter></C:comp-filter>`, []string{"dec.ics"}},
		{"no ALTREP", `<C:comp-filter name="VEVENT"><C:prop-filter name="ATTENDEE"><C:param-filter name="ALTREP"><C:is-not-defined/></C:param-filter></C:prop-filter></C:comp-filter>`, []string{"dec.ics", "jan.ics"}},
		{"DTSTAMP range", `<C:comp-filter name="VEVENT"><C:prop-filter name="DTSTAMP"><C:time-range start="20261201T000000Z" end="20261201T000001Z"/></C:prop-filter></C:comp-filter>`, []string{"allday.ics", "berlin.ics", "dec.ics", "floating.ics", "forever.ics", "jan.ics", "weekly.ics"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := expect(t, ts.do("REPORT", defCal, query(c.filter), "Depth: 1"), http.StatusMultiStatus)
			if got := names(body); !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}

	// Depth 0 on the collection asks about the collection; on an object, about the object.
	body := expect(t, ts.do("REPORT", defCal, query(""), "Depth: 0"), http.StatusMultiStatus)
	if got := names(body); len(got) != 0 {
		t.Fatalf("depth 0: %v", got)
	}
	body = expect(t, ts.do("REPORT", defCal+"dec.ics", query(`<C:comp-filter name="VEVENT"/>`), "Depth: 0"), http.StatusMultiStatus)
	if got := names(body); !slices.Equal(got, []string{"dec.ics"}) {
		t.Fatalf("on an object: %v", got)
	}

	// The calendar data comes back escaped, as it was stored.
	body = expect(t, ts.do("REPORT", defCal, `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"><C:prop-filter name="UID"><C:text-match collation="i;octet">dec@</C:text-match></C:prop-filter></C:comp-filter></C:comp-filter></C:filter></C:calendar-query>`, "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<C:calendar-data>BEGIN:VCALENDAR&#xD;\nVERSION:2.0", `LOCATION;ALTREP=&quot;http://example.com/room&quot;:Room 1`)
}

func TestCalendarQueryErrors(t *testing.T) {
	ts := newTestServer(t, nil)
	fillCalendar(t, ts)
	for name, c := range map[string]struct {
		body, cond string
	}{
		"no filter":          {`<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/></D:prop></C:calendar-query>`, "<C:valid-filter/>"},
		"not VCALENDAR":      {strings.Replace(query(""), `name="VCALENDAR"`, `name="VEVENT"`, 1), "<C:valid-filter/>"},
		"local time range":   {query(`<C:comp-filter name="VEVENT"><C:time-range start="20261210T000000"/></C:comp-filter>`), "<C:valid-filter/>"},
		"empty time range":   {query(`<C:comp-filter name="VEVENT"><C:time-range/></C:comp-filter>`), "<C:valid-filter/>"},
		"backwards range":    {query(`<C:comp-filter name="VEVENT"><C:time-range start="20261211T000000Z" end="20261210T000000Z"/></C:comp-filter>`), "<C:valid-filter/>"},
		"unknown element":    {query(`<C:comp-filter name="VEVENT"><C:something/></C:comp-filter>`), "<C:valid-filter/>"},
		"defined and not":    {query(`<C:comp-filter name="VEVENT"><C:is-not-defined/><C:comp-filter name="VALARM"/></C:comp-filter>`), "<C:valid-filter/>"},
		"collation":          {query(`<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match collation="i;unknown">x</C:text-match></C:prop-filter></C:comp-filter>`), "<C:supported-collation/>"},
		"other report":       {`<D:sync-collection xmlns:D="DAV:"><D:sync-token/></D:sync-collection>`, "<D:supported-report/>"},
		"other data":         {`<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:calendar-data content-type="application/calendar+json"/></D:prop><C:filter><C:comp-filter name="VCALENDAR"/></C:filter></C:calendar-query>`, "<C:supported-calendar-data/>"},
		"too many filters":   {query(strings.Repeat(`<C:comp-filter name="VEVENT"/>`, maxFilterNodes)), "<C:valid-filter/>"},
		"long name":          {query(`<C:comp-filter name="` + strings.Repeat("X", 65) + `"/>`), "<C:valid-filter/>"},
		"negate not yes/no":  {query(`<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match negate-condition="maybe">x</C:text-match></C:prop-filter></C:comp-filter>`), "<C:valid-filter/>"},
		"two text matches":   {query(`<C:comp-filter name="VEVENT"><C:prop-filter name="SUMMARY"><C:text-match>x</C:text-match><C:text-match>y</C:text-match></C:prop-filter></C:comp-filter>`), "<C:valid-filter/>"},
		"report on the home": {query(""), "<D:supported-report/>"},
	} {
		t.Run(name, func(t *testing.T) {
			path := defCal
			if name == "report on the home" {
				path = home
			}
			mustContain(t, expect(t, ts.do("REPORT", path, c.body, "Depth: 1"), http.StatusForbidden), c.cond)
		})
	}
	data := func(inner string) string {
		return `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:calendar-data>` + inner + `</C:calendar-data></D:prop><C:filter><C:comp-filter name="VCALENDAR"/></C:filter></C:calendar-query>`
	}
	for _, bad := range []string{`<C:expand start="20261201T000000Z"/>`, `<C:expand start="20261201T000000Z" end="20261101T000000Z"/>`,
		`<C:limit-recurrence-set start="20261201T000000" end="20270101T000000Z"/>`,
		`<C:expand start="20261201T000000Z" end="20270101T000000Z"/><C:limit-recurrence-set start="20261201T000000Z" end="20270101T000000Z"/>`} {
		expect(t, ts.do("REPORT", defCal, data(bad), "Depth: 1"), http.StatusBadRequest)
	}
	expect(t, ts.do("REPORT", defCal, data(`<C:limit-freebusy-set start="20261201T000000Z" end="20270101T000000Z"/>`), "Depth: 1"), http.StatusNotImplemented)
	expect(t, ts.do("REPORT", defCal, "", "Depth: 1"), http.StatusBadRequest)
}

func TestCalendarMultiget(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxMultigetHrefs = 4 })
	fillCalendar(t, ts)
	other := "/dav/calendars/" + accB.Mailbox.ID + "/calendar/dec.ics"
	mg := func(hrefs ...string) string {
		s := `<C:calendar-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data/></D:prop>`
		for _, h := range hrefs {
			s += "<D:href>" + h + "</D:href>"
		}
		return s + "</C:calendar-multiget>"
	}
	body := expect(t, ts.do("REPORT", defCal, mg(defCal+"dec.ics", "https://dav.example.com"+defCal+"jan.ics", defCal+"missing.ics", other), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "UID:dec@example.com", "UID:jan@example.com", "<D:href>"+defCal+"missing.ics</D:href><D:status>HTTP/1.1 404 Not Found</D:status>", "<D:href>"+other+"</D:href><D:status>HTTP/1.1 404 Not Found</D:status>")
	if n := strings.Count(body, "<D:response>"); n != 4 {
		t.Fatalf("%d responses, want 4", n)
	}
	// Order is kept: dec before jan.
	if strings.Index(body, "dec@example.com") > strings.Index(body, "jan@example.com") {
		t.Fatal("the responses are not in the order of the hrefs")
	}
	expect(t, ts.do("REPORT", defCal, mg("a", "b", "c", "d", "e"), "Depth: 1"), http.StatusRequestEntityTooLarge)

	// Without calendar-data asked, none is sent.
	body = expect(t, ts.do("REPORT", defCal, `<C:calendar-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/></D:prop><D:href>`+defCal+`dec.ics</D:href></C:calendar-multiget>`), http.StatusMultiStatus)
	mustNotContain(t, body, "calendar-data", "BEGIN:VCALENDAR")
	mustContain(t, body, "<D:getetag>&quot;")
}
