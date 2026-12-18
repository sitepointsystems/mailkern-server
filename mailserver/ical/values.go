package ical

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func valueErr(format string, a ...any) error {
	return errors.New("ical: invalid value: " + fmt.Sprintf(format, a...))
}

// UnescapeText reads a TEXT value (RFC 5545 section 3.3.11): \n and \N are line breaks, \\, \; and \, the
// character itself. A backslash before any other character is dropped, as common readers do; a lone one at
// the end stays.
func UnescapeText(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n', 'N':
			b.WriteByte('\n')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// EscapeText writes s as a TEXT value: \, ; and , escaped, a line break (LF, CRLF or a lone CR) as \n. Other
// control characters but HTAB, which no value may hold, are left out.
func EscapeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' || c == ';' || c == ',':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\r':
			b.WriteString(`\n`)
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
		case c == '\n':
			b.WriteString(`\n`)
		case isCtl(c):
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// SplitText reads a list of TEXT values (CATEGORIES, RESOURCES): split at the commas that are not escaped,
// each part unescaped.
func SplitText(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case ',':
			out = append(out, UnescapeText(s[start:i]))
			start = i + 1
		}
	}
	return append(out, UnescapeText(s[start:]))
}

// DateTime is a DATE or DATE-TIME value. A DATE-TIME is UTC (written with Z), in the time zone TZID names, or
// floating (neither). Time zones are not resolved here: TZID is the parameter as written.
type DateTime struct {
	Year, Month, Day     int
	Hour, Minute, Second int
	DateOnly             bool
	UTC                  bool
	TZID                 string
}

func digits(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

func daysIn(year, month int) int {
	switch month {
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

// ParseDate reads a DATE: YYYYMMDD, year 1 to 9999.
func ParseDate(s string) (DateTime, error) {
	if len(s) != 8 {
		return DateTime{}, valueErr("a date is YYYYMMDD")
	}
	y, ok1 := digits(s[:4])
	m, ok2 := digits(s[4:6])
	d, ok3 := digits(s[6:])
	if !ok1 || !ok2 || !ok3 || y < 1 || m < 1 || m > 12 || d < 1 || d > daysIn(y, m) {
		return DateTime{}, valueErr("not a date")
	}
	return DateTime{Year: y, Month: m, Day: d, DateOnly: true}, nil
}

// ParseDateTime reads a DATE-TIME: YYYYMMDDTHHMMSS, with Z for UTC. Second 60 (a leap second) is allowed.
func ParseDateTime(s string) (DateTime, error) {
	utc := strings.HasSuffix(s, "Z")
	if utc {
		s = s[:len(s)-1]
	}
	if len(s) != 15 || s[8] != 'T' {
		return DateTime{}, valueErr("a date-time is YYYYMMDDTHHMMSS[Z]")
	}
	dt, err := ParseDate(s[:8])
	if err != nil {
		return DateTime{}, err
	}
	h, ok1 := digits(s[9:11])
	mi, ok2 := digits(s[11:13])
	sec, ok3 := digits(s[13:])
	if !ok1 || !ok2 || !ok3 || h > 23 || mi > 59 || sec > 60 {
		return DateTime{}, valueErr("not a time")
	}
	dt.Hour, dt.Minute, dt.Second, dt.DateOnly, dt.UTC = h, mi, sec, false, utc
	return dt, nil
}

// parseDateOrTime reads a DATE when s has 8 characters, a DATE-TIME otherwise.
func parseDateOrTime(s string) (DateTime, error) {
	if len(s) == 8 {
		return ParseDate(s)
	}
	return ParseDateTime(s)
}

// String is the value as written in a property, without its TZID.
func (d DateTime) String() string {
	if d.DateOnly {
		return fmt.Sprintf("%04d%02d%02d", d.Year, d.Month, d.Day)
	}
	z := ""
	if d.UTC {
		z = "Z"
	}
	return fmt.Sprintf("%04d%02d%02dT%02d%02d%02d%s", d.Year, d.Month, d.Day, d.Hour, d.Minute, d.Second, z)
}

// Compare orders a and b: -1, 0 or 1. ok is false when they are not of one form (a date and a date-time, UTC
// and local, or two time zones), which needs the time zones to compare.
func (a DateTime) Compare(b DateTime) (int, bool) {
	if a.DateOnly != b.DateOnly || a.UTC != b.UTC || a.TZID != b.TZID {
		return 0, false
	}
	x := [6]int{a.Year, a.Month, a.Day, a.Hour, a.Minute, a.Second}
	y := [6]int{b.Year, b.Month, b.Day, b.Hour, b.Minute, b.Second}
	for i := range x {
		switch {
		case x[i] < y[i]:
			return -1, true
		case x[i] > y[i]:
			return 1, true
		}
	}
	return 0, true
}

// valueType is the property's VALUE parameter, upper case, or def.
func (p *Property) valueType(def string) string {
	if v, ok := p.Param("VALUE"); ok {
		return strings.ToUpper(v)
	}
	return def
}

func (p *Property) dateTime(s string) (DateTime, error) {
	tzid, hasTZ := p.Param("TZID")
	var dt DateTime
	var err error
	switch p.valueType("DATE-TIME") {
	case "DATE":
		dt, err = ParseDate(s)
	case "DATE-TIME":
		dt, err = ParseDateTime(s)
	default:
		return DateTime{}, valueErr("%s is not a date or date-time", p.Name)
	}
	if err != nil {
		return DateTime{}, err
	}
	if hasTZ {
		if dt.DateOnly || dt.UTC {
			return DateTime{}, valueErr("%s has a TZID on a date or a UTC time", p.Name)
		}
		if tzid == "" {
			return DateTime{}, valueErr("%s has an empty TZID", p.Name)
		}
		dt.TZID = tzid
	}
	return dt, nil
}

// DateTime reads a DATE or DATE-TIME property (DTSTART, DTEND, DUE, RECURRENCE-ID, ...): VALUE=DATE or
// DATE-TIME (the default) and the TZID parameter, which a date or a UTC time may not have.
func (p *Property) DateTime() (DateTime, error) { return p.dateTime(p.Value) }

// DateTimes reads a list of dates or date-times (EXDATE, RDATE without VALUE=PERIOD).
func (p *Property) DateTimes() ([]DateTime, error) {
	parts := strings.Split(p.Value, ",")
	out := make([]DateTime, 0, len(parts))
	for _, s := range parts {
		dt, err := p.dateTime(s)
		if err != nil {
			return nil, err
		}
		out = append(out, dt)
	}
	return out, nil
}

// Duration is a DURATION value (RFC 5545 section 3.3.6). Weeks and days are nominal, the rest exact.
type Duration struct {
	Negative                             bool
	Weeks, Days, Hours, Minutes, Seconds int
}

// ParseDuration reads [+|-]P followed by nW alone, or nD, then T with nH, nM and nS in that order (any of
// them, at least one). Each number has at most 7 digits.
func ParseDuration(s string) (Duration, error) {
	var d Duration
	if s != "" && (s[0] == '+' || s[0] == '-') {
		d.Negative = s[0] == '-'
		s = s[1:]
	}
	if s == "" || s[0] != 'P' {
		return Duration{}, valueErr("a duration begins with P")
	}
	s = s[1:]
	if s == "" {
		return Duration{}, valueErr("an empty duration")
	}
	inTime := false
	last := -1 // the last unit read: W 0, D 1, H 2, M 3, S 4
	for s != "" {
		if s[0] == 'T' {
			if inTime || last == 0 {
				return Duration{}, valueErr("a misplaced T in a duration")
			}
			inTime = true
			s = s[1:]
			if s == "" {
				return Duration{}, valueErr("a duration's T without a time")
			}
			continue
		}
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i > maxDurationDigits || i == len(s) {
			return Duration{}, valueErr("a duration's number")
		}
		n, _ := digits(s[:i])
		unit := -1
		switch s[i] {
		case 'W':
			if !inTime {
				unit = 0
			}
		case 'D':
			if !inTime {
				unit = 1
			}
		case 'H':
			if inTime {
				unit = 2
			}
		case 'M':
			if inTime {
				unit = 3
			}
		case 'S':
			if inTime {
				unit = 4
			}
		}
		if unit < 0 || unit <= last || last == 0 {
			return Duration{}, valueErr("a duration's unit")
		}
		last = unit
		switch unit {
		case 0:
			d.Weeks = n
		case 1:
			d.Days = n
		case 2:
			d.Hours = n
		case 3:
			d.Minutes = n
		case 4:
			d.Seconds = n
		}
		s = s[i+1:]
	}
	if inTime && last < 2 {
		return Duration{}, valueErr("a duration's T without a time")
	}
	return d, nil
}

// String writes d in the form ParseDuration reads.
func (d Duration) String() string {
	var b strings.Builder
	if d.Negative {
		b.WriteByte('-')
	}
	b.WriteByte('P')
	days := d.Days
	if d.Weeks != 0 {
		if d.Days == 0 && d.Hours == 0 && d.Minutes == 0 && d.Seconds == 0 {
			b.WriteString(strconv.Itoa(d.Weeks) + "W")
			return b.String()
		}
		days += 7 * d.Weeks
	}
	if days != 0 {
		b.WriteString(strconv.Itoa(days) + "D")
	}
	if d.Hours != 0 || d.Minutes != 0 || d.Seconds != 0 {
		b.WriteByte('T')
		if d.Hours != 0 {
			b.WriteString(strconv.Itoa(d.Hours) + "H")
		}
		if d.Minutes != 0 {
			b.WriteString(strconv.Itoa(d.Minutes) + "M")
		}
		if d.Seconds != 0 {
			b.WriteString(strconv.Itoa(d.Seconds) + "S")
		}
	}
	if days == 0 && d.Hours == 0 && d.Minutes == 0 && d.Seconds == 0 {
		b.WriteString("0D")
	}
	return b.String()
}

// Nominal is the duration in days (weeks counted as 7) and exact seconds, both negative for a negative one.
func (d Duration) Nominal() (days, seconds int64) {
	days = 7*int64(d.Weeks) + int64(d.Days)
	seconds = 3600*int64(d.Hours) + 60*int64(d.Minutes) + int64(d.Seconds)
	if d.Negative {
		return -days, -seconds
	}
	return days, seconds
}

// onlyDays is a duration of whole days or weeks, as one after a DATE must be.
func (d Duration) onlyDays() bool { return d.Hours == 0 && d.Minutes == 0 && d.Seconds == 0 }

// ParseUTCOffset reads a UTC-OFFSET (RFC 5545 section 3.3.14), +HHMM or +HHMMSS or with -, into seconds.
// -0000 and -000000 are not allowed.
func ParseUTCOffset(s string) (int, error) {
	if len(s) != 5 && len(s) != 7 || s[0] != '+' && s[0] != '-' {
		return 0, valueErr("a UTC offset is +HHMM[SS] or -HHMM[SS]")
	}
	h, ok1 := digits(s[1:3])
	m, ok2 := digits(s[3:5])
	sec, ok3 := 0, true
	if len(s) == 7 {
		sec, ok3 = digits(s[5:])
	}
	if !ok1 || !ok2 || !ok3 || h > 23 || m > 59 || sec > 59 {
		return 0, valueErr("not a UTC offset")
	}
	n := h*3600 + m*60 + sec
	if s[0] == '-' {
		if n == 0 {
			return 0, valueErr("-0000 is not a UTC offset")
		}
		n = -n
	}
	return n, nil
}

// Period is a PERIOD value: a start date-time and either an end date-time or a positive duration.
type Period struct {
	Start       DateTime
	End         DateTime
	Duration    Duration
	HasDuration bool
}

// ParsePeriod reads start/end or start/duration (RFC 5545 section 3.3.9). An end before the start, when the
// two can be compared, is refused.
func ParsePeriod(s string) (Period, error) {
	a, b, ok := strings.Cut(s, "/")
	if !ok {
		return Period{}, valueErr("a period is start/end or start/duration")
	}
	start, err := ParseDateTime(a)
	if err != nil {
		return Period{}, err
	}
	p := Period{Start: start}
	if b != "" && (b[0] == 'P' || b[0] == '+' || b[0] == '-') {
		d, err := ParseDuration(b)
		if err != nil {
			return Period{}, err
		}
		if d.Negative {
			return Period{}, valueErr("a period's duration is negative")
		}
		p.Duration, p.HasDuration = d, true
		return p, nil
	}
	end, err := ParseDateTime(b)
	if err != nil {
		return Period{}, err
	}
	if c, ok := start.Compare(end); ok && c > 0 {
		return Period{}, valueErr("a period ends before it starts")
	}
	p.End = end
	return p, nil
}

// String writes p in the form ParsePeriod reads.
func (p Period) String() string {
	if p.HasDuration {
		return p.Start.String() + "/" + p.Duration.String()
	}
	return p.Start.String() + "/" + p.End.String()
}

// ParseInteger reads an INTEGER (RFC 5545 section 3.3.8): an optional sign and digits, within 32 bits.
func ParseInteger(s string) (int, error) {
	t := s
	if t != "" && (t[0] == '+' || t[0] == '-') {
		t = t[1:]
	}
	if t == "" || len(t) > 10 {
		return 0, valueErr("not an integer")
	}
	if _, ok := digits(t); !ok {
		return 0, valueErr("not an integer")
	}
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil {
		return 0, valueErr("an integer beyond 32 bits")
	}
	return int(n), nil
}
