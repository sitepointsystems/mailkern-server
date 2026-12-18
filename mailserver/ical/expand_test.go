package ical

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// rule expands an RRULE from a DTSTART in America/New_York (the zone of RFC 5545's examples) and gives the first
// n wall times, or all of them when there are fewer.
func rule(t *testing.T, dtstart, rrule string, n int) []string {
	t.Helper()
	r, err := ParseRecur(rrule)
	if err != nil {
		t.Fatal(err)
	}
	start, err := parseDateOrTime(dtstart)
	if err != nil {
		t.Fatal(err)
	}
	if !start.DateOnly && !start.UTC {
		start.TZID = "America/New_York"
	}
	z := NewZones(nil, nil)
	budget := MaxRecurSteps
	it := newRuleIter(r, start, z.Instant, &budget)
	var out []string
	for len(out) < n {
		w, ok, err := it.next()
		if err != nil {
			t.Fatalf("%s: %v", rrule, err)
		}
		if !ok {
			break
		}
		out = append(out, wallDateTime(w, start).String())
	}
	return out
}

func dates(s string) []string { return strings.Fields(s) }

func sameList(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
	}
}

// TestRFC5545Examples runs the examples of RFC 5545 section 3.8.5.3 (and a few more of the same kind).
func TestRFC5545Examples(t *testing.T) {
	cases := []struct {
		name, dtstart, rrule string
		n                    int
		want                 string
	}{
		{"daily 10", "19970902T090000", "FREQ=DAILY;COUNT=10", 99,
			"19970902T090000 19970903T090000 19970904T090000 19970905T090000 19970906T090000 19970907T090000 19970908T090000 19970909T090000 19970910T090000 19970911T090000"},
		{"every other day", "19970902T090000", "FREQ=DAILY;INTERVAL=2", 4, "19970902T090000 19970904T090000 19970906T090000 19970908T090000"},
		{"every 10 days, 5", "19970902T090000", "FREQ=DAILY;INTERVAL=10;COUNT=5", 99,
			"19970902T090000 19970912T090000 19970922T090000 19971002T090000 19971012T090000"},
		{"weekly 10", "19970902T090000", "FREQ=WEEKLY;COUNT=10", 99,
			"19970902T090000 19970909T090000 19970916T090000 19970923T090000 19970930T090000 19971007T090000 19971014T090000 19971021T090000 19971028T090000 19971104T090000"},
		{"tuesday and thursday", "19970902T090000", "FREQ=WEEKLY;COUNT=10;WKST=SU;BYDAY=TU,TH", 99,
			"19970902T090000 19970904T090000 19970909T090000 19970911T090000 19970916T090000 19970918T090000 19970923T090000 19970925T090000 19970930T090000 19971002T090000"},
		{"every other week MO WE FR", "19970901T090000", "FREQ=WEEKLY;INTERVAL=2;UNTIL=19971224T000000Z;WKST=SU;BYDAY=MO,WE,FR", 99,
			"19970901T090000 19970903T090000 19970905T090000 19970915T090000 19970917T090000 19970919T090000 19970929T090000 19971001T090000 19971003T090000 19971013T090000 19971015T090000 19971017T090000 19971027T090000 19971029T090000 19971031T090000 19971110T090000 19971112T090000 19971114T090000 19971124T090000 19971126T090000 19971128T090000 19971208T090000 19971210T090000 19971212T090000 19971222T090000"},
		{"first friday", "19970905T090000", "FREQ=MONTHLY;COUNT=10;BYDAY=1FR", 99,
			"19970905T090000 19971003T090000 19971107T090000 19971205T090000 19980102T090000 19980206T090000 19980306T090000 19980403T090000 19980501T090000 19980605T090000"},
		{"second to last monday", "19970922T090000", "FREQ=MONTHLY;COUNT=6;BYDAY=-2MO", 99,
			"19970922T090000 19971020T090000 19971117T090000 19971222T090000 19980119T090000 19980216T090000"},
		{"third to last day", "19970928T090000", "FREQ=MONTHLY;BYMONTHDAY=-3", 6,
			"19970928T090000 19971029T090000 19971128T090000 19971229T090000 19980129T090000 19980226T090000"},
		{"2nd and 15th", "19970902T090000", "FREQ=MONTHLY;COUNT=10;BYMONTHDAY=2,15", 99,
			"19970902T090000 19970915T090000 19971002T090000 19971015T090000 19971102T090000 19971115T090000 19971202T090000 19971215T090000 19980102T090000 19980115T090000"},
		{"tuesdays every other month", "19970902T090000", "FREQ=MONTHLY;INTERVAL=2;BYDAY=TU", 10,
			"19970902T090000 19970909T090000 19970916T090000 19970923T090000 19970930T090000 19971104T090000 19971111T090000 19971118T090000 19971125T090000 19980106T090000"},
		{"june and july", "19970610T090000", "FREQ=YEARLY;COUNT=10;BYMONTH=6,7", 99,
			"19970610T090000 19970710T090000 19980610T090000 19980710T090000 19990610T090000 19990710T090000 20000610T090000 20000710T090000 20010610T090000 20010710T090000"},
		{"days of the year every third year", "19970101T090000", "FREQ=YEARLY;INTERVAL=3;COUNT=10;BYYEARDAY=1,100,200", 99,
			"19970101T090000 19970410T090000 19970719T090000 20000101T090000 20000409T090000 20000718T090000 20030101T090000 20030410T090000 20030719T090000 20060101T090000"},
		{"20th monday", "19970519T090000", "FREQ=YEARLY;BYDAY=20MO", 3, "19970519T090000 19980518T090000 19990517T090000"},
		{"monday of week 20", "19970512T090000", "FREQ=YEARLY;BYWEEKNO=20;BYDAY=MO", 3, "19970512T090000 19980511T090000 19990517T090000"},
		{"thursdays in march", "19970313T090000", "FREQ=YEARLY;BYMONTH=3;BYDAY=TH", 11,
			"19970313T090000 19970320T090000 19970327T090000 19980305T090000 19980312T090000 19980319T090000 19980326T090000 19990304T090000 19990311T090000 19990318T090000 19990325T090000"},
		{"friday the 13th", "19970902T090000", "FREQ=MONTHLY;BYDAY=FR;BYMONTHDAY=13", 6,
			"19970902T090000 19980213T090000 19980313T090000 19981113T090000 19990813T090000 20001013T090000"},
		{"saturday after the first sunday", "19970913T090000", "FREQ=MONTHLY;BYDAY=SA;BYMONTHDAY=7,8,9,10,11,12,13", 7,
			"19970913T090000 19971011T090000 19971108T090000 19971213T090000 19980110T090000 19980207T090000 19980307T090000"},
		{"election day", "19961105T090000", "FREQ=YEARLY;INTERVAL=4;BYMONTH=11;BYDAY=TU;BYMONTHDAY=2,3,4,5,6,7,8", 3,
			"19961105T090000 20001107T090000 20041102T090000"},
		{"third of TU WE TH", "19970904T090000", "FREQ=MONTHLY;COUNT=3;BYDAY=TU,WE,TH;BYSETPOS=3", 99,
			"19970904T090000 19971007T090000 19971106T090000"},
		{"second to last weekday", "19970929T090000", "FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-2", 7,
			"19970929T090000 19971030T090000 19971127T090000 19971230T090000 19980129T090000 19980226T090000 19980330T090000"},
		{"every 15 minutes", "19970902T090000", "FREQ=MINUTELY;INTERVAL=15;COUNT=6", 99,
			"19970902T090000 19970902T091500 19970902T093000 19970902T094500 19970902T100000 19970902T101500"},
		{"every 90 minutes", "19970902T090000", "FREQ=MINUTELY;INTERVAL=90;COUNT=4", 99,
			"19970902T090000 19970902T103000 19970902T120000 19970902T133000"},
		{"every 20 minutes in office hours", "19970902T090000", "FREQ=DAILY;BYHOUR=9,10,11,12,13,14,15,16;BYMINUTE=0,20,40", 26,
			"19970902T090000 19970902T092000 19970902T094000 19970902T100000 19970902T102000 19970902T104000 19970902T110000 19970902T112000 19970902T114000 19970902T120000 19970902T122000 19970902T124000 19970902T130000 19970902T132000 19970902T134000 19970902T140000 19970902T142000 19970902T144000 19970902T150000 19970902T152000 19970902T154000 19970902T160000 19970902T162000 19970902T164000 19970903T090000 19970903T092000"},
		{"the same by minutes", "19970902T090000", "FREQ=MINUTELY;INTERVAL=20;BYHOUR=9,10,11,12,13,14,15,16", 4,
			"19970902T090000 19970902T092000 19970902T094000 19970902T100000"},
		{"WKST=MO", "19970805T090000", "FREQ=WEEKLY;INTERVAL=2;COUNT=4;BYDAY=TU,SU;WKST=MO", 99,
			"19970805T090000 19970810T090000 19970819T090000 19970824T090000"},
		{"WKST=SU", "19970805T090000", "FREQ=WEEKLY;INTERVAL=2;COUNT=4;BYDAY=TU,SU;WKST=SU", 99,
			"19970805T090000 19970817T090000 19970819T090000 19970831T090000"},
		{"an invalid date is no instance", "20070115T090000", "FREQ=MONTHLY;BYMONTHDAY=15,30;COUNT=5", 99,
			"20070115T090000 20070130T090000 20070215T090000 20070315T090000 20070330T090000"},
		{"the 29th of february", "20240229", "FREQ=YEARLY;COUNT=3", 99, "20240229 20280229 20320229"},
		{"the 31st", "20260131T100000", "FREQ=MONTHLY;COUNT=4", 99, "20260131T100000 20260331T100000 20260531T100000 20260731T100000"},
		{"until a date", "20261201", "FREQ=DAILY;UNTIL=20261203", 99, "20261201 20261202 20261203"},
		{"last day of the year", "20261231T080000", "FREQ=YEARLY;BYYEARDAY=-1;COUNT=2", 99, "20261231T080000 20271231T080000"},
		{"last week of the year", "20261228T080000", "FREQ=YEARLY;BYWEEKNO=-1;BYDAY=MO;COUNT=3", 99, "20261228T080000 20271227T080000 20281225T080000"},
		{"a DTSTART off the rule", "20261201T090000", "FREQ=WEEKLY;BYDAY=FR;COUNT=3", 99, "20261201T090000 20261204T090000 20261211T090000"},
		{"hourly with BYHOUR", "20261201T220000", "FREQ=HOURLY;BYHOUR=23,1;COUNT=3", 99, "20261201T220000 20261201T230000 20261202T010000"},
		{"secondly", "20261201T000058", "FREQ=SECONDLY;COUNT=4", 99, "20261201T000058 20261201T000059 20261201T000100 20261201T000101"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { sameList(t, c.rrule, rule(t, c.dtstart, c.rrule, c.n), dates(c.want)) })
	}
	// RFC 5545's "every day in January for 3 years", counted.
	if n := len(rule(t, "19980101T090000", "FREQ=YEARLY;UNTIL=20000131T140000Z;BYMONTH=1;BYDAY=SU,MO,TU,WE,TH,FR,SA", 1000)); n != 93 {
		t.Fatalf("January for 3 years: %d instances, want 93", n)
	}
	// And "daily until 24 December 1997": 2 September to 23 December.
	if n := len(rule(t, "19970902T090000", "FREQ=DAILY;UNTIL=19971224T000000Z", 1000)); n != 113 {
		t.Fatalf("daily until December 24: %d instances, want 113", n)
	}
}

func TestCivilDays(t *testing.T) {
	for _, d := range []string{"00010101", "15821015", "16000229", "19691231", "19700101", "20000229", "20261208", "99991231"} {
		dt, _ := ParseDate(d)
		want := time.Date(dt.Year, time.Month(dt.Month), dt.Day, 0, 0, 0, 0, time.UTC).Unix() / 86400
		got := civilDays(dt.Year, dt.Month, dt.Day)
		if got != want {
			t.Fatalf("%s: %d, want %d", d, got, want)
		}
		if y, m, dd := civil(got); y != dt.Year || m != dt.Month || dd != dt.Day {
			t.Fatalf("%s back: %d-%d-%d", d, y, m, dd)
		}
		if weekday(got) != (int(time.Unix(got*86400, 0).UTC().Weekday())+6)%7 {
			t.Fatalf("%s: weekday", d)
		}
	}
}

func TestWeekNo(t *testing.T) {
	// ISO weeks (WKST=MO) against Go's ISOWeek.
	for d := civilDays(2019, 12, 20); d < civilDays(2027, 1, 10); d++ {
		_, want := time.Unix(d*86400, 0).UTC().ISOWeek()
		if got, _ := weekNo(d, 0); got != want {
			y, m, dd := civil(d)
			t.Fatalf("%d-%02d-%02d: week %d, want %d", y, m, dd, got, want)
		}
	}
	if _, weeks := weekNo(civilDays(2026, 6, 1), 0); weeks != 53 {
		t.Fatalf("2026 has %d ISO weeks, want 53", weeks)
	}
}

func TestLocalToUTC(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	wall := func(s string) int64 { d, _ := ParseDateTime(s); return d.wall() }
	utc := func(s string) int64 { d, _ := ParseDateTime(s); return d.wall() }
	for _, c := range []struct{ local, want string }{
		{"20260115T120000", "20260115T110000Z"},
		{"20260715T120000", "20260715T100000Z"},
		{"20260329T023000", "20260329T013000Z"}, // in the gap: the offset before it (+01:00)
		{"20260329T030000", "20260329T010000Z"},
		{"20261025T023000", "20261025T003000Z"}, // twice: the first (+02:00)
		{"20261025T030000", "20261025T020000Z"},
	} {
		if got := LocalToUTC(berlin, wall(c.local)); got != utc(c.want) {
			t.Fatalf("%s: %s, want %s", c.local, FromUnix(got), c.want)
		}
	}
	if got := LocalToUTC(time.UTC, wall("20260101T000000")); got != utc("20260101T000000Z") {
		t.Fatal("UTC")
	}
}

const berlinRules = `BEGIN:DAYLIGHT
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
TZNAME:CEST
DTSTART:19810329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
TZNAME:CET
DTSTART:19961027T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
END:STANDARD
`

func vtimezone(tzid, body string) string {
	return crlf("BEGIN:VTIMEZONE\nTZID:" + tzid + "\n" + body + "END:VTIMEZONE\n")
}

func calendarWith(parts ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\n" + strings.Join(parts, "") + "END:VCALENDAR\r\n"
}

func TestZones(t *testing.T) {
	cal := mustParse(t, calendarWith(vtimezone("Example Standard Time", berlinRules)))
	z := NewZones(cal, nil)
	inst := func(prop string) (string, bool) {
		p := mustParse(t, calendarWith(crlf("BEGIN:X-T\n"+prop+"\nEND:X-T\n"))).Children[0].Props[0]
		dt, err := p.DateTime()
		if err != nil {
			t.Fatal(err)
		}
		u, exact := z.Instant(dt)
		return FromUnix(u).String(), exact
	}
	for _, c := range []struct {
		prop, want string
		exact      bool
	}{
		{"DTSTART:20261210T100000Z", "20261210T100000Z", true},
		{"DTSTART;TZID=Europe/Berlin:20261210T100000", "20261210T090000Z", true},
		{"DTSTART;TZID=/mozilla.org/20050126_1/Europe/Berlin:20260710T100000", "20260710T080000Z", true},
		{"DTSTART;TZID=/freeassociation.sourceforge.net/Tzfile/America/New_York:20260710T100000", "20260710T140000Z", true},
		// A name no database knows, made exact by the object's VTIMEZONE: winter, summer, the gap and the overlap.
		{"DTSTART;TZID=Example Standard Time:20261210T100000", "20261210T090000Z", true},
		{"DTSTART;TZID=Example Standard Time:20260710T100000", "20260710T080000Z", true},
		{"DTSTART;TZID=Example Standard Time:20260329T023000", "20260329T013000Z", true},
		{"DTSTART;TZID=Example Standard Time:20261025T023000", "20261025T003000Z", true},
		{"DTSTART;TZID=Example Standard Time:21500710T100000", "21500710T080000Z", true},
		// Unresolved: the wall time read as UTC.
		{"DTSTART;TZID=Nowhere/Unknown:20261210T100000", "20261210T100000Z", false},
		{"DTSTART;TZID=Local:20261210T100000", "20261210T100000Z", false},
		{"DTSTART:20261210T100000", "20261210T100000Z", false},
		{"DTSTART;VALUE=DATE:20261210", "20261210T000000Z", false},
	} {
		got, exact := inst(c.prop)
		if got != c.want || exact != c.exact {
			t.Fatalf("%s: %s exact %v, want %s exact %v", c.prop, got, exact, c.want, c.exact)
		}
	}
	// A floating zone makes floating times and dates exact.
	ny, _ := time.LoadLocation("America/New_York")
	z.Floating = ny
	if got, exact := inst("DTSTART:20261210T100000"); got != "20261210T150000Z" || !exact {
		t.Fatalf("floating in New York: %s %v", got, exact)
	}
	// One beyond 14 hours from UTC stays a window.
	z.Floating = time.FixedZone("", 20*3600)
	if _, exact := inst("DTSTART:20261210T100000"); exact {
		t.Fatal("a floating zone 20 hours from UTC was taken as exact")
	}
}

func TestTimezoneLocation(t *testing.T) {
	// An X-LIC-LOCATION names the IANA zone.
	vtz := mustParse(t, calendarWith(vtimezone("Some Zone", "X-LIC-LOCATION:Asia/Tokyo\n"+berlinRules))).Children[0]
	if loc := TimezoneLocation(vtz); loc == nil || loc.String() != "Asia/Tokyo" {
		t.Fatalf("X-LIC-LOCATION: %v", loc)
	}
	// An Outlook-style zone from 1601, with RDATEs: compiled, and the same as Europe/Berlin today.
	outlook := vtimezone("W. Europe Standard Time", `BEGIN:STANDARD
DTSTART:16011028T030000
RRULE:FREQ=YEARLY;BYDAY=-1SU;BYMONTH=10
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:16010325T020000
RRULE:FREQ=YEARLY;BYDAY=-1SU;BYMONTH=3
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
END:DAYLIGHT
`)
	loc := TimezoneLocation(mustParse(t, calendarWith(outlook)).Children[0])
	if loc == nil {
		t.Fatal("not compiled")
	}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	for d := civilDays(2020, 1, 1); d < civilDays(2031, 1, 1); d++ {
		for _, h := range []int64{1, 13} {
			u := time.Unix(d*day+h*3600, 0)
			_, a := u.In(loc).Zone()
			_, b := u.In(berlin).Zone()
			if a != b {
				t.Fatalf("%s: offset %d, Europe/Berlin %d", u.UTC(), a, b)
			}
		}
	}
	// Before the first onset: the first observance's TZOFFSETFROM.
	if _, off := time.Date(1500, 6, 1, 0, 0, 0, 0, time.UTC).In(loc).Zone(); off != 3600 {
		t.Fatalf("before the first onset: %d", off)
	}
	// RDATE observances, without RRULE.
	rd := vtimezone("Example Fixed Changes", `BEGIN:STANDARD
DTSTART:20000101T000000
TZOFFSETFROM:+0300
TZOFFSETTO:+0400
END:STANDARD
BEGIN:DAYLIGHT
DTSTART:20100601T000000
RDATE:20200601T000000
TZOFFSETFROM:+0400
TZOFFSETTO:+0500
END:DAYLIGHT
`)
	loc = TimezoneLocation(mustParse(t, calendarWith(rd)).Children[0])
	if loc == nil {
		t.Fatal("RDATE zone not compiled")
	}
	for _, c := range []struct {
		y   int
		off int
	}{{1999, 3 * 3600}, {2005, 4 * 3600}, {2015, 5 * 3600}, {2030, 5 * 3600}} {
		if _, off := time.Date(c.y, 7, 1, 0, 0, 0, 0, time.UTC).In(loc).Zone(); off != c.off {
			t.Fatalf("%d: offset %d, want %d", c.y, off, c.off)
		}
	}
	// A zone with more changes than MaxZoneTransitions is not compiled.
	daily := vtimezone("Example Daily", "BEGIN:STANDARD\nDTSTART:20000101T000000\nRRULE:FREQ=DAILY\nTZOFFSETFROM:+0100\nTZOFFSETTO:+0200\nEND:STANDARD\n")
	if loc := TimezoneLocation(mustParse(t, calendarWith(daily)).Children[0]); loc != nil {
		t.Fatal("a zone of a change every day was compiled")
	}
}

// expandAll is every instance of the object's VEVENTs as "start/end" in UTC (or the wall time with ~ when not
// exact), with an R for a RECURRENCE-ID that is not the start.
func expandAll(t *testing.T, obj string, from, to int64) ([]string, error) {
	t.Helper()
	cal := mustParse(t, obj)
	if err := Validate(cal); err != nil {
		t.Fatal(err)
	}
	var out []string
	err := Expand(cal, "VEVENT", ExpandOptions{Zones: NewZones(cal, nil), From: from, To: to}, func(in Instance) bool {
		if in.To > from && in.From < to || in.From == in.To && in.From >= from && in.From < to {
			s := FromUnix(in.From).String() + "/" + FromUnix(in.To).String()
			if !in.Exact {
				s = "~" + s
			}
			if in.Recurring && in.RecurrenceID.String() != in.Start.String() {
				s += " R" + in.RecurrenceID.String()
			}
			out = append(out, s)
		}
		return len(out) < 1000
	})
	return out, err
}

func vevent(lines ...string) string {
	return crlf("BEGIN:VEVENT\nUID:r@example.com\nDTSTAMP:20261201T000000Z\n" + strings.Join(lines, "\n") + "\nEND:VEVENT\n")
}

func TestExpand(t *testing.T) {
	all := func(obj string) []string {
		got, err := expandAll(t, obj, AllFrom, AllTo)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// A weekly meeting in Berlin keeps its wall time across the change to summer time; EXDATE takes one out.
	got := all(calendarWith(vevent("DTSTART;TZID=Europe/Berlin:20260319T100000", "DTEND;TZID=Europe/Berlin:20260319T110000",
		"RRULE:FREQ=WEEKLY;COUNT=4", "EXDATE;TZID=Europe/Berlin:20260402T100000")))
	sameList(t, "weekly in Berlin", got, dates("20260319T090000Z/20260319T100000Z 20260326T090000Z/20260326T100000Z 20260409T080000Z/20260409T090000Z"))

	// An override replaces its instance (yielded first, at its own time); THISANDFUTURE moves the later ones.
	obj := calendarWith(
		vevent("DTSTART:20261201T100000Z", "DURATION:PT1H", "RRULE:FREQ=DAILY;COUNT=5"),
		vevent("RECURRENCE-ID:20261202T100000Z", "DTSTART:20261202T150000Z", "DURATION:PT30M"),
		vevent("RECURRENCE-ID;RANGE=THISANDFUTURE:20261204T100000Z", "DTSTART:20261204T120000Z", "DURATION:PT2H"),
	)
	sameList(t, "overrides", all(obj), dates("20261202T150000Z/20261202T153000Z R20261202T100000Z 20261204T120000Z/20261204T140000Z R20261204T100000Z "+
		"20261201T100000Z/20261201T110000Z 20261203T100000Z/20261203T110000Z 20261205T120000Z/20261205T140000Z R20261205T100000Z"))

	// RDATE adds instances, a period with its own length; a duplicate of a rule instance counts once.
	got = all(calendarWith(vevent("DTSTART:20261201T100000Z", "DTEND:20261201T110000Z", "RRULE:FREQ=DAILY;COUNT=2",
		"RDATE:20261202T100000Z,20261210T100000Z", "RDATE;VALUE=PERIOD:20261220T080000Z/PT3H")))
	sameList(t, "RDATE", got, dates("20261201T100000Z/20261201T110000Z 20261202T100000Z/20261202T110000Z 20261210T100000Z/20261210T110000Z 20261220T080000Z/20261220T110000Z"))

	// DURATION is nominal (the same wall time a day later), DTEND an exact length: across the night of the change.
	got = all(calendarWith(vevent("DTSTART;TZID=Europe/Berlin:20260328T120000", "DURATION:P1D", "RRULE:FREQ=DAILY;COUNT=2")))
	sameList(t, "nominal day", got, dates("20260328T110000Z/20260329T100000Z 20260329T100000Z/20260330T100000Z"))
	got = all(calendarWith(vevent("DTSTART;TZID=Europe/Berlin:20260327T120000", "DTEND;TZID=Europe/Berlin:20260328T120000", "RRULE:FREQ=DAILY;COUNT=2")))
	sameList(t, "exact length", got, dates("20260327T110000Z/20260328T110000Z 20260328T110000Z/20260329T110000Z"))

	// All-day events last their days; a floating time without a zone is not exact.
	got = all(calendarWith(vevent("DTSTART;VALUE=DATE:20261224", "DTEND;VALUE=DATE:20261226", "RRULE:FREQ=YEARLY;COUNT=2")))
	sameList(t, "all-day", got, dates("~20261224T000000Z/20261226T000000Z ~20271224T000000Z/20271226T000000Z"))

	// UNTIL in UTC against a local DTSTART: the instance at UNTIL is the last.
	got = all(calendarWith(vevent("DTSTART;TZID=America/New_York:20261201T090000", "RRULE:FREQ=DAILY;UNTIL=20261203T140000Z")))
	sameList(t, "UNTIL", got, dates("20261201T140000Z/20261201T140000Z 20261202T140000Z/20261202T140000Z 20261203T140000Z/20261203T140000Z"))

	// A window: a rule without end is not made from its start, and stops after the window.
	got, err := expandAll(t, calendarWith(vevent("DTSTART:19700105T090000Z", "DURATION:PT1H", "RRULE:FREQ=WEEKLY")),
		mustUnix("20261207T000000Z"), mustUnix("20261221T000000Z"))
	if err != nil {
		t.Fatal(err)
	}
	sameList(t, "window", got, dates("20261207T090000Z/20261207T100000Z 20261214T090000Z/20261214T100000Z"))
}

func mustUnix(s string) int64 {
	d, err := ParseDateTime(s)
	if err != nil {
		panic(err)
	}
	return d.wall()
}

func TestExpandLimits(t *testing.T) {
	// A rule whose instances never come: the work runs out, Expand says so.
	_, err := expandAll(t, calendarWith(vevent("DTSTART:20260101T000000Z", "RRULE:FREQ=SECONDLY;COUNT=1000;BYMONTH=2;BYMONTHDAY=30")), AllFrom, AllTo)
	if !errors.Is(err, ErrRecurrenceLimit) {
		t.Fatalf("an endless search: %v", err)
	}
	// A period of more candidates than allowed.
	_, err = expandAll(t, calendarWith(vevent("DTSTART:20260101T000000Z", "RRULE:FREQ=YEARLY;COUNT=2;BYMONTH=1;BYDAY=MO,TU,WE,TH,FR,SA,SU;BYHOUR="+list24()+";BYMINUTE="+list60()+";BYSECOND=0,30")), AllFrom, AllTo)
	if !errors.Is(err, ErrRecurrenceLimit) {
		t.Fatalf("a huge period: %v", err)
	}
	// A rule up to year 9999 ends there.
	got, err := expandAll(t, calendarWith(vevent("DTSTART:99981231T000000Z", "RRULE:FREQ=YEARLY")), AllFrom, AllTo)
	if err != nil || len(got) != 2 {
		t.Fatalf("to 9999: %v %v", got, err)
	}
	// A rule of hours on a date is not expanded.
	if _, err := expandAll(t, calendarWith(vevent("DTSTART;VALUE=DATE:20260101", "RRULE:FREQ=HOURLY;COUNT=3")), AllFrom, AllTo); !errors.Is(err, ErrRecurrenceLimit) {
		t.Fatalf("hours on a date: %v", err)
	}
}

func list24() string {
	var s []string
	for i := 0; i < 24; i++ {
		s = append(s, itoa(i))
	}
	return strings.Join(s, ",")
}

func list60() string {
	var s []string
	for i := 0; i < 60; i++ {
		s = append(s, itoa(i))
	}
	return strings.Join(s, ",")
}

func itoa(i int) string { return strconv.Itoa(i) }

func TestUnbounded(t *testing.T) {
	for _, c := range []struct {
		rrule string
		want  bool
	}{{"FREQ=DAILY", true}, {"FREQ=DAILY;COUNT=3", false}, {"FREQ=DAILY;UNTIL=20270101T000000Z", false}} {
		cal := mustParse(t, calendarWith(vevent("DTSTART:20260101T000000Z", "RRULE:"+c.rrule)))
		if got := Unbounded(cal.Children[0]); got != c.want {
			t.Fatalf("%s: %v", c.rrule, got)
		}
	}
}
