package ical

import (
	"reflect"
	"testing"
)

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:              "plain",
		`a\, b\; c\\ d`:      `a, b; c\ d`,
		`line\nnext\Nlast`:   "line\nnext\nlast",
		`a\:b`:               "a:b",
		`end\`:               `end\`,
		`ö \n ü`:             "ö \n ü",
		`\\n is not a break`: `\n is not a break`,
	} {
		if got := UnescapeText(in); got != want {
			t.Errorf("UnescapeText(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"a, b; c\\ d":             `a\, b\; c\\ d`,
		"one\r\ntwo\nthree\rfour": `one\ntwo\nthree\nfour`,
		"tab\tok\x00no\x7f":       "tab\tokno",
	} {
		if got := EscapeText(in); got != want {
			t.Errorf("EscapeText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := SplitText(`Work,Plan\,ning,,\\`); !reflect.DeepEqual(got, []string{"Work", "Plan,ning", "", `\`}) {
		t.Errorf("SplitText: %q", got)
	}
}

func TestDates(t *testing.T) {
	good := map[string]DateTime{
		"20261208":         {Year: 2026, Month: 12, Day: 8, DateOnly: true},
		"20240229":         {Year: 2024, Month: 2, Day: 29, DateOnly: true},
		"20000229":         {Year: 2000, Month: 2, Day: 29, DateOnly: true},
		"20261208T235960Z": {Year: 2026, Month: 12, Day: 8, Hour: 23, Minute: 59, Second: 60, UTC: true},
		"00010101T000000":  {Year: 1, Month: 1, Day: 1},
	}
	for in, want := range good {
		got, err := parseDateOrTime(in)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v", in, got, err)
		}
		if got.String() != in {
			t.Errorf("%s written as %s", in, got.String())
		}
	}
	for _, in := range []string{"", "2026128", "20261308", "20261232", "20230229", "19000229", "00000101", "2026-12-08",
		"20261208T240000", "20261208T236000", "20261208T235961", "20261208 120000", "20261208T120000z", "20261208T1200Z",
		"20261208T120000ZZ", "+2026120", "20261208T12000+"} {
		if _, err := parseDateOrTime(in); err == nil {
			t.Errorf("%q read as a date", in)
		}
	}
}

func TestPropertyDateTime(t *testing.T) {
	prop := func(value string, params ...Param) *Property {
		return &Property{Name: "DTSTART", Params: params, Value: value}
	}
	tz := Param{Name: "TZID", Values: []string{"Europe/Berlin"}}
	date := Param{Name: "VALUE", Values: []string{"date"}}
	if d, err := prop("20261210T100000", tz).DateTime(); err != nil || d.TZID != "Europe/Berlin" || d.UTC || d.DateOnly {
		t.Errorf("%+v %v", d, err)
	}
	if d, err := prop("20261210", date).DateTime(); err != nil || !d.DateOnly {
		t.Errorf("%+v %v", d, err)
	}
	for name, p := range map[string]*Property{
		"TZID with Z":        prop("20261210T100000Z", tz),
		"TZID on a date":     prop("20261210", date, tz),
		"date without VALUE": prop("20261210"),
		"VALUE=DATE, time":   prop("20261210T100000", date),
		"VALUE=TEXT":         prop("x", Param{Name: "VALUE", Values: []string{"TEXT"}}),
		"empty TZID":         prop("20261210T100000", Param{Name: "TZID", Values: []string{""}}),
	} {
		if _, err := p.DateTime(); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	list, err := (&Property{Name: "EXDATE", Params: []Param{tz}, Value: "20261224T100000,20261231T100000"}).DateTimes()
	if err != nil || len(list) != 2 || list[1].Day != 31 || list[1].TZID != "Europe/Berlin" {
		t.Errorf("%+v %v", list, err)
	}
	if _, err := (&Property{Name: "EXDATE", Value: "20261224T100000,"}).DateTimes(); err == nil {
		t.Error("an empty list item read")
	}
}

func TestCompare(t *testing.T) {
	a, _ := ParseDateTime("20261210T100000Z")
	b, _ := ParseDateTime("20261210T100001Z")
	if c, ok := a.Compare(b); !ok || c != -1 {
		t.Error(c, ok)
	}
	if c, ok := b.Compare(a); !ok || c != 1 {
		t.Error(c, ok)
	}
	if c, ok := a.Compare(a); !ok || c != 0 {
		t.Error(c, ok)
	}
	local, _ := ParseDateTime("20261210T100000")
	if _, ok := a.Compare(local); ok {
		t.Error("UTC and local compared")
	}
}

func TestDuration(t *testing.T) {
	good := map[string]Duration{
		"P1W":        {Weeks: 1},
		"-P2D":       {Negative: true, Days: 2},
		"+PT15M":     {Minutes: 15},
		"P1DT2H3M4S": {Days: 1, Hours: 2, Minutes: 3, Seconds: 4},
		"PT1H30S":    {Hours: 1, Seconds: 30},
		"PT0S":       {},
		"P9999999D":  {Days: 9999999},
	}
	for in, want := range good {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v", in, got, err)
			continue
		}
		if again, err := ParseDuration(got.String()); err != nil || again != got {
			t.Errorf("%s written as %s", in, got.String())
		}
	}
	for _, in := range []string{"", "P", "1D", "PT", "P1DT", "P1W2D", "P1WT1H", "P1H", "PT1D", "PT1M1H", "P1D1D", "P10000000D",
		"PT1.5S", "P-1D", "--P1D", "p1d", "P1DT1H1M1S1S", "PTT1H", "P1"} {
		if _, err := ParseDuration(in); err == nil {
			t.Errorf("%q read as a duration", in)
		}
	}
	if d, s := (Duration{Negative: true, Weeks: 1, Days: 1, Hours: 1, Seconds: 1}).Nominal(); d != -8 || s != -3601 {
		t.Error(d, s)
	}
	if got := (Duration{Weeks: 1, Hours: 1}).String(); got != "P7DT1H" {
		t.Error(got)
	}
}

func TestUTCOffset(t *testing.T) {
	for in, want := range map[string]int{"+0100": 3600, "-0530": -19800, "+000000": 0, "+0000": 0, "+235959": 86399} {
		if got, err := ParseUTCOffset(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0100", "+01", "+2400", "+0160", "+010060", "-0000", "-000000", "+01:00", "+01000"} {
		if _, err := ParseUTCOffset(in); err == nil {
			t.Errorf("%q read", in)
		}
	}
}

func TestPeriod(t *testing.T) {
	p, err := ParsePeriod("20261210T100000Z/20261210T110000Z")
	if err != nil || p.HasDuration || p.End.Hour != 11 || p.String() != "20261210T100000Z/20261210T110000Z" {
		t.Errorf("%+v %v", p, err)
	}
	p, err = ParsePeriod("20261210T100000Z/PT1H")
	if err != nil || !p.HasDuration || p.Duration.Hours != 1 || p.String() != "20261210T100000Z/PT1H" {
		t.Errorf("%+v %v", p, err)
	}
	for _, in := range []string{"", "20261210T100000Z", "20261210/20261211", "20261210T110000Z/20261210T100000Z",
		"20261210T100000Z/-PT1H", "20261210T100000Z/", "/PT1H"} {
		if _, err := ParsePeriod(in); err == nil {
			t.Errorf("%q read", in)
		}
	}
}

func TestInteger(t *testing.T) {
	for in, want := range map[string]int{"0": 0, "+7": 7, "-2147483648": -2147483648, "2147483647": 2147483647, "007": 7} {
		if got, err := ParseInteger(in); err != nil || got != want {
			t.Errorf("%s: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "+", "2147483648", "-2147483649", "1.0", "1e3", " 1", "99999999999"} {
		if _, err := ParseInteger(in); err == nil {
			t.Errorf("%q read", in)
		}
	}
}

func TestRecur(t *testing.T) {
	until := DateTime{Year: 2027, Month: 3, Day: 11, Hour: 9, UTC: true}
	good := map[string]Recur{
		"FREQ=WEEKLY;BYDAY=TH;UNTIL=20270311T090000Z":   {Freq: "WEEKLY", ByDay: []WeekdayNum{{Day: "TH"}}, Until: &until},
		"freq=yearly;bymonth=3;byday=-1su":              {Freq: "YEARLY", ByMonth: []int{3}, ByDay: []WeekdayNum{{N: -1, Day: "SU"}}},
		"FREQ=MONTHLY;BYDAY=MO,TU,WE,TH,FR;BYSETPOS=-1": {Freq: "MONTHLY", ByDay: []WeekdayNum{{Day: "MO"}, {Day: "TU"}, {Day: "WE"}, {Day: "TH"}, {Day: "FR"}}, BySetPos: []int{-1}},
		"INTERVAL=2;FREQ=DAILY;COUNT=10;WKST=SU":        {Freq: "DAILY", Interval: 2, Count: 10, WKST: "SU"},
		"FREQ=YEARLY;BYYEARDAY=1,-1,+100;BYWEEKNO=20":   {Freq: "YEARLY", ByYearDay: []int{1, -1, 100}, ByWeekNo: []int{20}},
		"FREQ=MINUTELY;BYSECOND=0,60;BYMINUTE=59;BYHOUR=0,23;BYMONTHDAY=-31,31": {Freq: "MINUTELY", BySecond: []int{0, 60},
			ByMinute: []int{59}, ByHour: []int{0, 23}, ByMonthDay: []int{-31, 31}},
		"FREQ=YEARLY;BYDAY=+20MO;UNTIL=20301231": {Freq: "YEARLY", ByDay: []WeekdayNum{{N: 20, Day: "MO"}},
			Until: &DateTime{Year: 2030, Month: 12, Day: 31, DateOnly: true}},
	}
	for in, want := range good {
		got, err := ParseRecur(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", in, got, err)
			continue
		}
		if again, err := ParseRecur(got.String()); err != nil || !reflect.DeepEqual(again, got) {
			t.Errorf("%s written as %s", in, got.String())
		}
	}
	bad := map[string]string{
		"":                                                "empty",
		"BYDAY=MO":                                        "no FREQ",
		"FREQ=FORTNIGHTLY":                                "unknown FREQ",
		"FREQ=DAILY;FREQ=WEEKLY":                          "twice",
		"FREQ=DAILY;COUNT=3;UNTIL=20270101":               "UNTIL and COUNT",
		"FREQ=DAILY;COUNT=0":                              "COUNT 0",
		"FREQ=DAILY;COUNT=1000001":                        "COUNT too large",
		"FREQ=DAILY;INTERVAL=-1":                          "negative INTERVAL",
		"FREQ=DAILY;BYHOUR=24":                            "hour 24",
		"FREQ=DAILY;BYMINUTE=-1":                          "unsigned list with sign",
		"FREQ=MONTHLY;BYMONTHDAY=0":                       "month day 0",
		"FREQ=MONTHLY;BYMONTHDAY=32":                      "month day 32",
		"FREQ=YEARLY;BYMONTH=13":                          "month 13",
		"FREQ=YEARLY;BYWEEKNO=54":                         "week 54",
		"FREQ=YEARLY;BYYEARDAY=367":                       "year day 367",
		"FREQ=WEEKLY;BYDAY=1MO":                           "numbered BYDAY in WEEKLY",
		"FREQ=YEARLY;BYWEEKNO=1;BYDAY=1MO":                "numbered BYDAY with BYWEEKNO",
		"FREQ=MONTHLY;BYDAY=54MO":                         "BYDAY 54",
		"FREQ=MONTHLY;BYDAY=0MO":                          "BYDAY 0",
		"FREQ=MONTHLY;BYDAY=XX":                           "weekday XX",
		"FREQ=MONTHLY;BYDAY=":                             "empty list",
		"FREQ=MONTHLY;BYDAY=MO,":                          "empty item",
		"FREQ=WEEKLY;BYMONTHDAY=1":                        "BYMONTHDAY in WEEKLY",
		"FREQ=MONTHLY;BYYEARDAY=1":                        "BYYEARDAY in MONTHLY",
		"FREQ=MONTHLY;BYWEEKNO=1":                         "BYWEEKNO in MONTHLY",
		"FREQ=MONTHLY;BYSETPOS=1":                         "BYSETPOS alone",
		"FREQ=DAILY;WKST=XX":                              "WKST",
		"FREQ=DAILY;UNTIL=2027":                           "UNTIL",
		"FREQ=DAILY;X-NAME=1":                             "unknown part",
		"RSCALE=GREGORIAN;FREQ=YEARLY":                    "RFC 7529",
		"FREQ=DAILY;":                                     "trailing ;",
		"FREQ=DAILY;BYHOUR=0001":                          "four digits",
		"FREQ=MONTHLY;BYMONTHDAY=" + list(MaxRecurList+1): "a long list",
	}
	for in, why := range bad {
		if _, err := ParseRecur(in); err == nil {
			t.Errorf("%s (%s): read", in, why)
		}
	}
	if _, err := ParseRecur("FREQ=MONTHLY;BYMONTHDAY=" + list(MaxRecurList)); err != nil {
		t.Errorf("a list at the limit: %v", err)
	}
}

func list(n int) string {
	s := "1"
	for i := 1; i < n; i++ {
		s += ",1"
	}
	return s
}
