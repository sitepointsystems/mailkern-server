package ical

import (
	"reflect"
	"strings"
	"testing"
)

// countTree checks a parsed tree against the limits Parse promises.
func countTree(t *testing.T, c *Component, depth int, comps, props, values *int) {
	if depth > MaxDepth {
		t.Fatalf("depth %d", depth)
	}
	*comps++
	if len(c.Props) > MaxComponentProperties || !validName(c.Name) || c.Name != strings.ToUpper(c.Name) {
		t.Fatalf("component %q with %d properties", c.Name, len(c.Props))
	}
	for _, p := range c.Props {
		*props++
		if len(p.Params) > MaxParams || len(p.Name) > MaxNameBytes || len(p.Value) > MaxLineBytes {
			t.Fatalf("property %q", p.Name)
		}
		for _, prm := range p.Params {
			*values += len(prm.Values)
			if len(prm.Values) == 0 || len(prm.Values) > MaxParamValues {
				t.Fatalf("parameter %q with %d values", prm.Name, len(prm.Values))
			}
		}
	}
	for _, ch := range c.Children {
		countTree(t, ch, depth+1, comps, props, values)
	}
}

// FuzzParse: whatever Parse reads stays within the limits, is written by Encode and read back the same, and
// Validate never fails other than with a Problem.
func FuzzParse(f *testing.F) {
	f.Add([]byte(sample()))
	f.Add([]byte(sampleLF))
	f.Add([]byte(strings.Replace(sample(), "2. Größe", "2. Gr\xc3\r\n \xb6\xc3\x9fe", 1)))
	f.Add([]byte(wrap("X;A=\"a,b\";B=^n^'^^:v\r\n BEGIN:x\r\n")))
	f.Add([]byte(wrap("BEGIN:X-A\r\nBEGIN:X-B\r\nEND:X-B\r\nEND:X-A\r\n")))
	f.Add([]byte("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VEVENT\nUID:a\nDTSTAMP:20261208T120000Z\nDTSTART;VALUE=DATE:20261210\nRRULE:FREQ=MONTHLY;BYDAY=-1FR;COUNT=3\nEND:VEVENT\nEND:VCALENDAR\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		cal, err := Parse(data)
		if err != nil {
			if _, ok := err.(*Error); !ok {
				t.Fatalf("not an *Error: %v", err)
			}
			return
		}
		var comps, props, values int
		countTree(t, cal, 1, &comps, &props, &values)
		if cal.Name != "VCALENDAR" || comps > MaxComponents || props > MaxProperties || values > MaxParamValuesTotal {
			t.Fatalf("%s: %d components, %d properties, %d parameter values", cal.Name, comps, props, values)
		}
		if err := Validate(cal); err != nil {
			if _, ok := err.(*Problem); !ok {
				t.Fatalf("not a *Problem: %v", err)
			}
		}
		out, err := cal.Encode()
		if err != nil {
			t.Fatalf("a parsed object not written: %v", err)
		}
		if len(out) > MaxBytes {
			return // line ends and folds may grow an object near the limit
		}
		again, err := Parse(out)
		if err != nil {
			t.Fatalf("written but not read back: %v\n%q", err, out)
		}
		if !reflect.DeepEqual(again, cal) {
			t.Fatalf("read back differently:\n%q", out)
		}
	})
}

// FuzzRecur: a rule ParseRecur reads is written by String and read back the same.
func FuzzRecur(f *testing.F) {
	for _, s := range []string{
		"FREQ=WEEKLY;BYDAY=TH;UNTIL=20270311T090000Z",
		"freq=yearly;bymonth=3;byday=-1su",
		"FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1;WKST=SU",
		"FREQ=YEARLY;BYYEARDAY=1,-1,+100;BYWEEKNO=20;INTERVAL=2;COUNT=5",
		"FREQ=MINUTELY;BYSECOND=0,60;BYMINUTE=59;BYHOUR=0,23;BYMONTHDAY=-31,31;UNTIL=20301231",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseRecur(s)
		if err != nil {
			return
		}
		if r.Count > MaxRecurNumber || r.Interval > MaxRecurNumber || len(r.ByDay) > MaxRecurList || len(r.ByMonthDay) > MaxRecurList {
			t.Fatalf("%+v", r)
		}
		again, err := ParseRecur(r.String())
		if err != nil || !reflect.DeepEqual(again, r) {
			t.Fatalf("%q written as %q: %v", s, r.String(), err)
		}
	})
}

// FuzzExpand: any rule ParseRecur reads, from any DTSTART, expands within the work budget into instances that
// begin with DTSTART, rise strictly, stay within COUNT, UNTIL and year 9999, and keep BYMONTH, BYHOUR and the
// weekdays of BYDAY.
func FuzzExpand(f *testing.F) {
	for _, s := range []string{
		"FREQ=WEEKLY;BYDAY=TH;UNTIL=20270311T090000Z",
		"FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU",
		"FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-2",
		"FREQ=YEARLY;BYWEEKNO=1,-1;BYDAY=MO;COUNT=5",
		"FREQ=MINUTELY;INTERVAL=90;COUNT=4",
		"FREQ=DAILY;BYHOUR=9,10;BYMINUTE=0,30;BYMONTHDAY=-1",
		"FREQ=YEARLY;BYYEARDAY=-1,1,60;INTERVAL=3",
	} {
		f.Add(s, "20261208T093000")
		f.Add(s, "20240229")
	}
	f.Fuzz(func(t *testing.T, s, dtstart string) {
		r, err := ParseRecur(s)
		if err != nil {
			return
		}
		start, err := parseDateOrTime(dtstart)
		if err != nil {
			return
		}
		z := NewZones(nil, nil)
		budget := MaxRecurSteps
		it := newRuleIter(r, start, z.Instant, &budget)
		prev := int64(0)
		for n := 0; n < 2000; n++ {
			w, ok, err := it.next()
			if err != nil || !ok {
				return
			}
			d := wallDateTime(w, start)
			switch {
			case n == 0 && w != start.wall():
				t.Fatalf("the first instance %s is not DTSTART", d)
			case n > 0 && w <= prev:
				t.Fatalf("%s after %s", d, wallDateTime(prev, start))
			case r.Count != 0 && n >= r.Count:
				t.Fatalf("instance %d of COUNT=%d", n+1, r.Count)
			case d.Year > MaxYear:
				t.Fatalf("year %d", d.Year)
			}
			if n > 0 {
				if r.Until != nil && r.Until.DateOnly == start.DateOnly && !r.Until.UTC && w > r.Until.wall() {
					t.Fatalf("%s after UNTIL", d)
				}
				if r.ByMonth != nil && !inList(r.ByMonth, d.Month) {
					t.Fatalf("%s not in BYMONTH", d)
				}
				if r.ByHour != nil && !start.DateOnly && !inList(r.ByHour, d.Hour) {
					t.Fatalf("%s not in BYHOUR", d)
				}
				if r.ByDay != nil {
					wd := weekdayName(weekday(floorDiv(w, day)))
					found := false
					for _, bd := range r.ByDay {
						found = found || bd.Day == wd
					}
					if !found {
						t.Fatalf("%s on a weekday not in BYDAY", d)
					}
				}
			}
			prev = w
		}
	})
}

// FuzzZone: a VTIMEZONE of any offsets, start and rule compiles into a zone or is refused, never panics, and a
// compiled zone turns a wall time into an instant within a day of it.
func FuzzZone(f *testing.F) {
	f.Add("+0100", "+0200", "19810329T020000", "FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU")
	f.Add("+0000", "-0130", "16010101T000000", "FREQ=MONTHLY;BYMONTHDAY=1,15")
	f.Add("+2359", "-2359", "20000101T000000", "FREQ=YEARLY;COUNT=3")
	f.Fuzz(func(t *testing.T, from, to, dtstart, rrule string) {
		for _, v := range []string{from, to, dtstart, rrule} {
			if strings.ContainsAny(v, "\r\n") {
				return
			}
		}
		obj := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Fuzz//EN\r\nBEGIN:VTIMEZONE\r\nTZID:Example Zone\r\nBEGIN:STANDARD\r\n" +
			"TZOFFSETFROM:" + from + "\r\nTZOFFSETTO:" + to + "\r\nDTSTART:" + dtstart + "\r\nRRULE:" + rrule + "\r\n" +
			"END:STANDARD\r\nEND:VTIMEZONE\r\nEND:VCALENDAR\r\n"
		cal, err := Parse([]byte(obj))
		if err != nil || Validate(cal) != nil {
			return
		}
		loc := TimezoneLocation(cal.Children[0])
		if loc == nil {
			return
		}
		for _, wall := range []int64{-62135596800, 0, 1796000000, 7258118400} {
			u := LocalToUTC(loc, wall)
			if d := u - wall; d > day || d < -day {
				t.Fatalf("wall %d is instant %d", wall, u)
			}
		}
	})
}

// FuzzValue: the readers of dates, durations, offsets, periods and integers never panic, and what they read
// is written back to a value they read the same.
func FuzzValue(f *testing.F) {
	for _, s := range []string{"20261208", "20261208T120000Z", "20240229T235960", "-P1DT2H3M4S", "P1W", "PT0S", "+0130", "-053045",
		"20261210T100000Z/PT1H", "20261210T100000Z/20261210T110000Z", "-2147483648", "+7"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if d, err := parseDateOrTime(s); err == nil {
			if again, err := parseDateOrTime(d.String()); err != nil || again != d {
				t.Fatalf("date %q written as %q", s, d.String())
			}
		}
		if d, err := ParseDuration(s); err == nil {
			if again, err := ParseDuration(d.String()); err != nil || again != d {
				t.Fatalf("duration %q written as %q", s, d.String())
			}
			d.Nominal()
		}
		if n, err := ParseUTCOffset(s); err == nil && (n <= -86400 || n >= 86400) {
			t.Fatalf("offset %q is %d", s, n)
		}
		if p, err := ParsePeriod(s); err == nil {
			if again, err := ParsePeriod(p.String()); err != nil || again != p {
				t.Fatalf("period %q written as %q", s, p.String())
			}
		}
		if n, err := ParseInteger(s); err == nil && (n < -1<<31 || n > 1<<31-1) {
			t.Fatalf("integer %q is %d", s, n)
		}
	})
}

// FuzzText: a text without control characters but line breaks and tabs is escaped and read back the same,
// and an escaped text holds no line end.
func FuzzText(f *testing.F) {
	f.Add("a, b; c\\ d\nnext")
	f.Add("\\n\\,\\")
	f.Add("ö\r\nü\r")
	f.Fuzz(func(t *testing.T, s string) {
		e := EscapeText(s)
		if strings.ContainsAny(e, "\r\n") {
			t.Fatalf("%q escaped as %q", s, e)
		}
		for i := 0; i < len(e); i++ {
			if isCtl(e[i]) {
				t.Fatalf("%q escaped as %q", s, e)
			}
		}
		var clean []byte
		for _, b := range []byte(strings.ReplaceAll(s, "\r\n", "\n")) {
			switch {
			case b == '\r':
				clean = append(clean, '\n')
			case b == '\n' || !isCtl(b):
				clean = append(clean, b)
			}
		}
		if got := UnescapeText(e); got != string(clean) {
			t.Fatalf("%q came back as %q", s, got)
		}
		_ = SplitText(s)
	})
}
