package vcard

import (
	"errors"
	"fmt"
	"strings"
)

func valueErr(format string, a ...any) error {
	return errors.New("vcard: invalid value: " + fmt.Sprintf(format, a...))
}

// UnescapeText reads a text value (RFC 6350 section 3.4): \n and \N are line breaks, \\, \; and \, the
// character itself. A backslash before any other character is dropped, as common readers do (version 3.0
// writers often escape ':'); a lone one at the end stays.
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

// EscapeText writes s as a text value: \, ; and , escaped, a line break (LF, CRLF or a lone CR) as \n. Other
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

// split cuts s at every sep that is not escaped, counting the parts against *budget.
func split(s string, sep byte, budget *int) ([]string, error) {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i+1 < len(s) && s[i] == '\\' {
			i++
			continue
		}
		if i == len(s) || s[i] == sep {
			if *budget <= 0 {
				return nil, valueErr("more than %d values", MaxListValues)
			}
			*budget--
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out, nil
}

// SplitList reads a list of text values (NICKNAME, CATEGORIES): split at the commas that are not escaped,
// each part unescaped. More than MaxListValues values are refused.
func SplitList(s string) ([]string, error) {
	budget := MaxListValues
	parts, err := split(s, ',', &budget)
	if err != nil {
		return nil, err
	}
	for i := range parts {
		parts[i] = UnescapeText(parts[i])
	}
	return parts, nil
}

// SplitStructured reads a structured value (N, ADR, ORG, GENDER; RFC 6350 section 3.3): its components split
// at the semicolons that are not escaped, each a list split at the commas that are not, every value
// unescaped. An empty component is a list of one empty value. More than MaxListValues values in all are
// refused.
func SplitStructured(s string) ([][]string, error) {
	budget := MaxListValues
	comps, err := split(s, ';', &budget)
	if err != nil {
		return nil, err
	}
	budget = MaxListValues
	out := make([][]string, len(comps))
	for i, c := range comps {
		vals, err := split(c, ',', &budget)
		if err != nil {
			return nil, err
		}
		for j := range vals {
			vals[j] = UnescapeText(vals[j])
		}
		out[i] = vals
	}
	return out, nil
}

// JoinStructured writes a structured value: each value escaped, the values of a component joined with ',',
// the components with ';'. SplitStructured reads it back the same, an empty list read as one empty value.
func JoinStructured(comps [][]string) string {
	var b strings.Builder
	for i, c := range comps {
		if i > 0 {
			b.WriteByte(';')
		}
		for j, v := range c {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(EscapeText(v))
		}
	}
	return b.String()
}

// DateAndOrTime is a DATE-AND-OR-TIME value (RFC 6350 section 4.3.4): a date, a time or both, any part of
// which may be left out, as in a birthday without a year (--1231). A part not given is -1. A zone is only
// given with a time: UTC, or an offset from it in minutes.
type DateAndOrTime struct {
	Year, Month, Day     int
	Hour, Minute, Second int
	UTC                  bool
	HasOffset            bool
	Offset               int // minutes east of UTC, -1439 to 1439
}

func none() DateAndOrTime {
	return DateAndOrTime{Year: -1, Month: -1, Day: -1, Hour: -1, Minute: -1, Second: -1}
}

// HasDate is whether any part of a date is given.
func (d DateAndOrTime) HasDate() bool { return d.Year >= 0 || d.Month >= 0 || d.Day >= 0 }

// HasTime is whether any part of a time is given.
func (d DateAndOrTime) HasTime() bool { return d.Hour >= 0 || d.Minute >= 0 || d.Second >= 0 }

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
		if year < 0 || year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29 // without a year, 29 February is a date
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

// two reads exactly two digits at s[i:].
func two(s string, i int) (int, bool) {
	if i+2 > len(s) {
		return 0, false
	}
	return digits(s[i : i+2])
}

// parseDate reads the date forms of RFC 6350 section 4.3.1 (YYYYMMDD, YYYY-MM, YYYY, --MMDD, --MM, ---DD) and
// the extended YYYY-MM-DD that version 3.0 writers use. reduced is whether the form leaves out a part on the
// right (YYYY-MM, YYYY, --MM), which a date with a time may not.
func parseDate(s string, d *DateAndOrTime) (reduced bool, err error) {
	bad := valueErr("not a date")
	switch {
	case strings.HasPrefix(s, "---"):
		day, ok := two(s, 3)
		if !ok || len(s) != 5 {
			return false, bad
		}
		d.Day = day
	case strings.HasPrefix(s, "--"):
		m, ok := two(s, 2)
		if !ok {
			return false, bad
		}
		d.Month = m
		switch len(s) {
		case 4:
			reduced = true
		case 6:
			day, ok := two(s, 4)
			if !ok {
				return false, bad
			}
			d.Day = day
		default:
			return false, bad
		}
	default:
		if len(s) < 4 {
			return false, bad
		}
		y, ok := digits(s[:4])
		if !ok {
			return false, bad
		}
		d.Year = y
		rest := s[4:]
		switch {
		case rest == "":
			reduced = true
		case len(rest) == 4: // MMDD
			m, ok1 := two(rest, 0)
			day, ok2 := two(rest, 2)
			if !ok1 || !ok2 {
				return false, bad
			}
			d.Month, d.Day = m, day
		case len(rest) == 3 && rest[0] == '-': // -MM
			m, ok := two(rest, 1)
			if !ok {
				return false, bad
			}
			d.Month = m
			reduced = true
		case len(rest) == 6 && rest[0] == '-' && rest[3] == '-': // -MM-DD
			m, ok1 := two(rest, 1)
			day, ok2 := two(rest, 4)
			if !ok1 || !ok2 {
				return false, bad
			}
			d.Month, d.Day = m, day
		default:
			return false, bad
		}
	}
	if d.Month >= 0 && (d.Month < 1 || d.Month > 12) {
		return false, valueErr("a month out of range")
	}
	if d.Day >= 0 {
		m := d.Month
		if m < 0 {
			m = 1 // ---DD: any month, so up to 31
		}
		if d.Day < 1 || d.Day > daysIn(d.Year, m) {
			return false, valueErr("a day out of range")
		}
	}
	return reduced, nil
}

// parseZone reads Z, +hh, +hhmm or +hh:mm (or with -) at the end of a time.
func parseZone(z string, d *DateAndOrTime) error {
	if z == "Z" || z == "z" {
		d.UTC = true
		return nil
	}
	bad := valueErr("not a UTC offset")
	if len(z) < 3 || z[0] != '+' && z[0] != '-' {
		return bad
	}
	h, ok := two(z, 1)
	if !ok {
		return bad
	}
	m := 0
	switch r := z[3:]; {
	case r == "":
	case len(r) == 2:
		if m, ok = two(r, 0); !ok {
			return bad
		}
	case len(r) == 3 && r[0] == ':':
		if m, ok = two(r, 1); !ok {
			return bad
		}
	default:
		return bad
	}
	if h > 23 || m > 59 {
		return valueErr("a UTC offset out of range")
	}
	d.HasOffset = true
	d.Offset = h*60 + m
	if z[0] == '-' {
		d.Offset = -d.Offset
	}
	return nil
}

// parseTime reads the time forms of RFC 6350 section 4.3.2 (hh, hhmm, hhmmss, -mm, -mmss, --ss, each with an
// optional zone) and the extended hh:mm and hh:mm:ss. truncated is whether the form leaves out a part on the
// left (-mm, --ss), which a time after a date may not.
func parseTime(s string, d *DateAndOrTime) (truncated bool, err error) {
	bad := valueErr("not a time")
	lead := 0
	for lead < len(s) && lead < 2 && s[lead] == '-' {
		lead++
	}
	body := s[lead:]
	if k := strings.IndexAny(body, "Zz+-"); k >= 0 {
		if err := parseZone(body[k:], d); err != nil {
			return false, err
		}
		body = body[:k]
	}
	var parts []int
	if strings.IndexByte(body, ':') >= 0 {
		if lead > 0 || (len(body) != 5 && len(body) != 8) {
			return false, bad
		}
		for i := 0; i < len(body); i += 3 {
			n, ok := two(body, i)
			if !ok || i+2 < len(body) && body[i+2] != ':' {
				return false, bad
			}
			parts = append(parts, n)
		}
	} else {
		if len(body) == 0 || len(body)%2 != 0 || len(body)/2+lead > 3 {
			return false, bad
		}
		for i := 0; i < len(body); i += 2 {
			n, ok := two(body, i)
			if !ok {
				return false, bad
			}
			parts = append(parts, n)
		}
	}
	fields := []*int{&d.Hour, &d.Minute, &d.Second}[lead:]
	for i, n := range parts {
		*fields[i] = n
	}
	if d.Hour > 23 || d.Minute > 59 || d.Second > 60 {
		return false, valueErr("a time out of range")
	}
	return lead > 0, nil
}

// ParseDateAndOrTime reads a DATE-AND-OR-TIME value: a date, a time led by T, or a date and a time joined by
// T, where the date leaves out no part on the right and the time none on the left (RFC 6350 section 4.3.4).
// The extended forms of version 3.0 (1996-04-15, 1953-10-15T23:10:00Z, +05:30) are read too.
func ParseDateAndOrTime(s string) (DateAndOrTime, error) {
	d := none()
	date, tm, hasT := s, "", false
	if k := strings.IndexAny(s, "Tt"); k >= 0 {
		date, tm, hasT = s[:k], s[k+1:], true
	}
	if date != "" {
		reduced, err := parseDate(date, &d)
		if err != nil {
			return none(), err
		}
		if hasT && reduced {
			return none(), valueErr("a reduced date with a time")
		}
	}
	if hasT {
		truncated, err := parseTime(tm, &d)
		if err != nil {
			return none(), err
		}
		if date != "" && truncated {
			return none(), valueErr("a truncated time after a date")
		}
	}
	if !d.HasDate() && !d.HasTime() {
		return none(), valueErr("neither a date nor a time")
	}
	return d, nil
}

// ParseTimestamp reads a TIMESTAMP (RFC 6350 section 4.3.5, REV): a complete date and a complete time, with
// an optional zone; the extended form 1995-10-31T22:27:10Z of version 3.0 too.
func ParseTimestamp(s string) (DateAndOrTime, error) {
	d, err := ParseDateAndOrTime(s)
	if err != nil {
		return none(), err
	}
	if d.Year < 0 || d.Month < 0 || d.Day < 0 || d.Hour < 0 || d.Minute < 0 || d.Second < 0 {
		return none(), valueErr("not a complete date and time")
	}
	return d, nil
}

// String writes d in the basic form of RFC 6350, which ParseDateAndOrTime reads back the same.
func (d DateAndOrTime) String() string {
	var b strings.Builder
	p2 := func(n int) { fmt.Fprintf(&b, "%02d", n) }
	switch {
	case d.Year >= 0:
		fmt.Fprintf(&b, "%04d", d.Year)
		if d.Month >= 0 {
			if d.Day < 0 {
				b.WriteByte('-')
			}
			p2(d.Month)
		}
		if d.Day >= 0 {
			p2(d.Day)
		}
	case d.Month >= 0:
		b.WriteString("--")
		p2(d.Month)
		if d.Day >= 0 {
			p2(d.Day)
		}
	case d.Day >= 0:
		b.WriteString("---")
		p2(d.Day)
	}
	if !d.HasTime() {
		return b.String()
	}
	b.WriteByte('T')
	switch {
	case d.Hour >= 0:
		p2(d.Hour)
		if d.Minute >= 0 {
			p2(d.Minute)
			if d.Second >= 0 {
				p2(d.Second)
			}
		}
	case d.Minute >= 0:
		b.WriteByte('-')
		p2(d.Minute)
		if d.Second >= 0 {
			p2(d.Second)
		}
	default:
		b.WriteString("--")
		p2(d.Second)
	}
	switch {
	case d.UTC:
		b.WriteByte('Z')
	case d.HasOffset:
		o := d.Offset
		sign := byte('+')
		if o < 0 {
			sign, o = '-', -o
		}
		b.WriteByte(sign)
		p2(o / 60)
		p2(o % 60)
	}
	return b.String()
}

// ParseInteger reads an INTEGER (RFC 6350 section 4.5): an optional sign and up to 18 digits.
func ParseInteger(s string) (int64, error) {
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg, s = s[0] == '-', s[1:]
	}
	if len(s) > 18 {
		return 0, valueErr("an integer out of range")
	}
	n, ok := digits(s)
	if !ok {
		return 0, valueErr("not an integer")
	}
	if neg {
		return -int64(n), nil
	}
	return int64(n), nil
}
