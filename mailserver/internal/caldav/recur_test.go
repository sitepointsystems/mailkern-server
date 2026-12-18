package caldav

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// recurringWithOverrides is a weekly meeting on Thursdays at 10:00 in a zone only its VTIMEZONE defines (the
// rules of Central Europe), ten times from 3 December 2026: 24 December left out, 17 December moved to 15:00,
// and from 14 January on every meeting at 11:00 (RANGE=THISANDFUTURE).
var recurringWithOverrides = crlf(`BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Test//EN
BEGIN:VTIMEZONE
TZID:Example Standard Time
BEGIN:DAYLIGHT
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
DTSTART:19810329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
DTSTART:19961027T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:series@example.com
DTSTAMP:20261201T000000Z
DTSTART;TZID=Example Standard Time:20261203T100000
DTEND;TZID=Example Standard Time:20261203T110000
RRULE:FREQ=WEEKLY;COUNT=10
EXDATE;TZID=Example Standard Time:20261224T100000
SUMMARY:Series
END:VEVENT
BEGIN:VEVENT
UID:series@example.com
DTSTAMP:20261201T000000Z
RECURRENCE-ID;TZID=Example Standard Time:20261217T100000
DTSTART;TZID=Example Standard Time:20261217T150000
DTEND;TZID=Example Standard Time:20261217T160000
SUMMARY:Moved once
END:VEVENT
BEGIN:VEVENT
UID:series@example.com
DTSTAMP:20261201T000000Z
RECURRENCE-ID;RANGE=THISANDFUTURE;TZID=Example Standard Time:20270114T100000
DTSTART;TZID=Example Standard Time:20270114T110000
DTEND;TZID=Example Standard Time:20270114T120000
SUMMARY:Later
END:VEVENT
END:VCALENDAR
`)

func dataQuery(data, filter string) string {
	return `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data>` + data +
		`</C:calendar-data></D:prop><C:filter><C:comp-filter name="VCALENDAR">` + filter + `</C:comp-filter></C:filter></C:calendar-query>`
}

func inRange(start, end string) string {
	return `<C:comp-filter name="VEVENT"><C:time-range start="` + start + `" end="` + end + `"/></C:comp-filter>`
}

func TestRecurringQuery(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"series.ics", recurringWithOverrides), http.StatusCreated)
	expect(t, ts.put(defCal+"other.ics", event("other@example.com", "20261224T090000Z", "20261224T100000Z")), http.StatusCreated)
	for _, c := range []struct {
		name, start, end string
		want             []string
	}{
		{"the first", "20261203T090000Z", "20261203T093000Z", []string{"series.ics"}},
		{"left out on the 24th", "20261224T000000Z", "20261225T000000Z", []string{"other.ics"}},
		{"not at its old time", "20261217T090000Z", "20261217T100000Z", nil},
		{"at its new time", "20261217T140000Z", "20261217T143000Z", []string{"series.ics"}},
		{"moved for good: not at 10:00", "20270121T090000Z", "20270121T093000Z", nil},
		{"moved for good: at 11:00", "20270121T100000Z", "20270121T103000Z", []string{"series.ics"}},
		{"the tenth and last", "20270204T100000Z", "20270204T103000Z", []string{"series.ics"}},
		{"after the last", "20270211T000000Z", "20280101T000000Z", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := expect(t, ts.do("REPORT", defCal, query(inRange(c.start, c.end)), "Depth: 1"), http.StatusMultiStatus)
			if got := names(body); !slices.Equal(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
	// A prop-filter's time range reads the TZID through the object's VTIMEZONE.
	body := expect(t, ts.do("REPORT", defCal, query(`<C:comp-filter name="VEVENT"><C:prop-filter name="DTSTART"><C:time-range start="20261217T140000Z" end="20261217T140001Z"/></C:prop-filter></C:comp-filter>`), "Depth: 1"), http.StatusMultiStatus)
	if got := names(body); !slices.Equal(got, []string{"series.ics"}) {
		t.Fatalf("prop-filter: %v", got)
	}
}

func TestExpand(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defCal+"series.ics", recurringWithOverrides), http.StatusCreated)

	// December: the 3rd, 10th, the moved 17th and the 31st, in UTC, each with its RECURRENCE-ID.
	body := expect(t, ts.do("REPORT", defCal, dataQuery(`<C:expand start="20261201T000000Z" end="20270101T000000Z"/>`, ""), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body,
		"DTSTART:20261203T090000Z", "DTEND:20261203T100000Z", "RECURRENCE-ID:20261203T090000Z",
		"DTSTART:20261210T090000Z", "RECURRENCE-ID:20261210T090000Z",
		"RECURRENCE-ID:20261217T090000Z", "DTSTART:20261217T140000Z", "DTEND:20261217T150000Z", "SUMMARY:Moved once",
		"DTSTART:20261231T090000Z")
	mustNotContain(t, body, "RRULE", "EXDATE", "VTIMEZONE", "TZID", "20261224", "SUMMARY:Later")
	if n := strings.Count(body, "BEGIN:VEVENT"); n != 4 {
		t.Fatalf("%d instances in December, want 4:\n%s", n, body)
	}
	// In order of their start.
	if strings.Index(body, "DTSTART:20261210T") > strings.Index(body, "DTSTART:20261217T") {
		t.Fatal("the instances are not in order")
	}

	// From 14 January: at 11:00 (10:00 UTC), with the THISANDFUTURE override's summary, RECURRENCE-ID the old time.
	body = expect(t, ts.do("REPORT", defCal, dataQuery(`<C:expand start="20270120T000000Z" end="20270130T000000Z"/>`, ""), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "RECURRENCE-ID:20270121T090000Z", "DTSTART:20270121T100000Z", "DTEND:20270121T110000Z", "RECURRENCE-ID:20270128T090000Z", "SUMMARY:Later")
	mustNotContain(t, body, "RANGE=", "SUMMARY:Series")

	// limit-recurrence-set for January: the master and the THISANDFUTURE override; the December one is left out.
	body = expect(t, ts.do("REPORT", defCal, dataQuery(`<C:limit-recurrence-set start="20270101T000000Z" end="20270201T000000Z"/>`, ""), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "RRULE:FREQ=WEEKLY;COUNT=10", "RANGE=THISANDFUTURE", "BEGIN:VTIMEZONE")
	mustNotContain(t, body, "Moved once")
	// For December the once-moved one stays, the THISANDFUTURE one (from 14 January) goes.
	body = expect(t, ts.do("REPORT", defCal, dataQuery(`<C:limit-recurrence-set start="20261201T000000Z" end="20270101T000000Z"/>`, ""), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "Moved once")
	mustNotContain(t, body, "RANGE=THISANDFUTURE")
	// Over the whole series nothing is left out, and the object comes back as it was stored.
	body = expect(t, ts.do("REPORT", defCal, dataQuery(`<C:limit-recurrence-set start="20261201T000000Z" end="20270301T000000Z"/>`, ""), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "Moved once", "RANGE=THISANDFUTURE", "RECURRENCE-ID;RANGE=THISANDFUTURE;TZID=Example Standard Time:20270114T100000&#xD;")

	// A multiget expands too.
	mg := `<C:calendar-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><C:calendar-data><C:expand start="20261203T000000Z" end="20261204T000000Z"/></C:calendar-data></D:prop><D:href>` + defCal + `series.ics</D:href></C:calendar-multiget>`
	body = expect(t, ts.do("REPORT", defCal, mg), http.StatusMultiStatus)
	mustContain(t, body, "DTSTART:20261203T090000Z")
	if n := strings.Count(body, "BEGIN:VEVENT"); n != 1 {
		t.Fatalf("multiget: %d instances, want 1", n)
	}

	// An expansion of more instances than allowed is answered 507 for that object, not cut short.
	expect(t, ts.put(defCal+"often.ics", event("often@example.com", "20261201T000000Z", "20261201T000100Z", "RRULE:FREQ=MINUTELY;COUNT=20000")), http.StatusCreated)
	body = expect(t, ts.do("REPORT", defCal, dataQuery(`<C:expand start="20261201T000000Z" end="20261231T000000Z"/>`, inRange("20261201T000000Z", "20261231T000000Z")), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "often.ics</D:href><D:status>HTTP/1.1 507 Insufficient Storage</D:status><D:error><D:number-of-matches-within-limits/></D:error>", "series.ics")
}

func TestFloatingTimes(t *testing.T) {
	ts := newTestServer(t, nil)
	// 23:00 on New Year's Eve, floating: in New York that is 04:00 UTC on 1 January.
	expect(t, ts.put(defCal+"floating.ics", strings.Replace(event("floating@example.com", "X", "Y"), "DTSTART:X\r\nDTEND:Y", "DTSTART:20261231T230000\r\nDTEND:20261231T233000", 1)), http.StatusCreated)
	at := func(start, end string, extra ...string) []string {
		t.Helper()
		q := `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/></D:prop><C:filter><C:comp-filter name="VCALENDAR">` +
			inRange(start, end) + `</C:comp-filter></C:filter>` + strings.Join(extra, "") + `</C:calendar-query>`
		return names(expect(t, ts.do("REPORT", defCal, q, "Depth: 1"), http.StatusMultiStatus))
	}
	// Without a zone it may be any time within 14 hours of 23:00 UTC.
	if got := at("20261231T220000Z", "20261231T223000Z"); len(got) != 1 {
		t.Fatalf("without a zone: %v", got)
	}
	// With the calendar's zone it is exact.
	nyTZ := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VTIMEZONE\r\nTZID:America/New_York\r\nBEGIN:STANDARD\r\nDTSTART:19701101T020000\r\nTZOFFSETFROM:-0400\r\nTZOFFSETTO:-0500\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nEND:VCALENDAR\r\n"
	expect(t, ts.do("PROPPATCH", defCal, `<D:propertyupdate xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><C:calendar-timezone><![CDATA[`+nyTZ+`]]></C:calendar-timezone></D:prop></D:set></D:propertyupdate>`), http.StatusMultiStatus)
	if got := at("20261231T220000Z", "20261231T223000Z"); len(got) != 0 {
		t.Fatalf("in New York, 22:00 UTC: %v", got)
	}
	if got := at("20270101T040000Z", "20270101T041500Z"); len(got) != 1 {
		t.Fatalf("in New York, 04:00 UTC: %v", got)
	}
	// The query's CALDAV:timezone comes before the calendar's: in Tokyo 23:00 is 14:00 UTC.
	tokyo := `<C:timezone><![CDATA[` + strings.ReplaceAll(strings.ReplaceAll(nyTZ, "America/New_York", "Asia/Tokyo"), "-0500", "+0900") + `]]></C:timezone>`
	if got := at("20261231T140000Z", "20261231T141500Z", tokyo); len(got) != 1 {
		t.Fatalf("in Tokyo: %v", got)
	}
	if got := at("20270101T040000Z", "20270101T041500Z", tokyo); len(got) != 0 {
		t.Fatalf("in Tokyo, New York's time: %v", got)
	}
	// A CALDAV:timezone that is not one is refused.
	q := `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/></D:prop><C:filter><C:comp-filter name="VCALENDAR"/></C:filter><C:timezone>not a zone</C:timezone></C:calendar-query>`
	mustContain(t, expect(t, ts.do("REPORT", defCal, q, "Depth: 1"), http.StatusForbidden), "<C:valid-calendar-data/>")

	// Expanded with the calendar's zone, a floating time is written in UTC.
	body := expect(t, ts.do("REPORT", defCal, dataQuery(`<C:expand start="20261201T000000Z" end="20270201T000000Z"/>`, ""), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "DTSTART:20270101T040000Z", "DTEND:20270101T043000Z")
}
