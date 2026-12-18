package ical

import (
	"strconv"
	"strings"
)

// Recur is a recurrence rule, the value of RRULE (RFC 5545 section 3.3.10). Count and Interval are 0 when not
// given (an interval of 1). It is read and checked here; expanding it into occurrences is a later slice.
type Recur struct {
	Freq       string
	Until      *DateTime
	Count      int
	Interval   int
	BySecond   []int
	ByMinute   []int
	ByHour     []int
	ByDay      []WeekdayNum
	ByMonthDay []int
	ByYearDay  []int
	ByWeekNo   []int
	ByMonth    []int
	BySetPos   []int
	WKST       string
}

// WeekdayNum is one BYDAY value: a weekday (MO to SU) and, when N is not 0, which one in the month or year
// (1 is the first, -1 the last).
type WeekdayNum struct {
	N   int
	Day string
}

var freqs = map[string]bool{"SECONDLY": true, "MINUTELY": true, "HOURLY": true, "DAILY": true, "WEEKLY": true, "MONTHLY": true, "YEARLY": true}

var weekdays = map[string]bool{"MO": true, "TU": true, "WE": true, "TH": true, "FR": true, "SA": true, "SU": true}

// ParseRecur reads a recurrence rule strictly: every part known and given once, FREQ required, UNTIL and COUNT
// not both, every number in its range, at most MaxRecurList values in a list and the combinations RFC 5545
// forbids refused (an ordinal BYDAY outside MONTHLY and YEARLY, BYMONTHDAY with WEEKLY, BYYEARDAY with DAILY,
// WEEKLY or MONTHLY, BYWEEKNO outside YEARLY, BYSETPOS alone). Names and values are read case-insensitively.
// The parts of RFC 7529 (RSCALE, SKIP) are not supported and refused.
func ParseRecur(s string) (Recur, error) {
	var r Recur
	if s == "" {
		return r, valueErr("an empty recurrence rule")
	}
	parts := strings.Split(s, ";")
	if len(parts) > 14 {
		return r, valueErr("a recurrence rule with too many parts")
	}
	seen := map[string]bool{}
	for _, part := range parts {
		k, v, ok := strings.Cut(part, "=")
		if !ok || v == "" {
			return Recur{}, valueErr("a recurrence rule part without a value")
		}
		k = strings.ToUpper(k)
		if seen[k] {
			return Recur{}, valueErr("a recurrence rule part given twice")
		}
		seen[k] = true
		var err error
		switch k {
		case "FREQ":
			r.Freq = strings.ToUpper(v)
			if !freqs[r.Freq] {
				return Recur{}, valueErr("an unknown FREQ")
			}
		case "UNTIL":
			var dt DateTime
			if dt, err = parseDateOrTime(v); err == nil {
				r.Until = &dt
			}
		case "COUNT":
			r.Count, err = recurNumber(v)
		case "INTERVAL":
			r.Interval, err = recurNumber(v)
		case "BYSECOND":
			r.BySecond, err = recurList(v, 0, 60, false)
		case "BYMINUTE":
			r.ByMinute, err = recurList(v, 0, 59, false)
		case "BYHOUR":
			r.ByHour, err = recurList(v, 0, 23, false)
		case "BYMONTHDAY":
			r.ByMonthDay, err = recurList(v, 1, 31, true)
		case "BYYEARDAY":
			r.ByYearDay, err = recurList(v, 1, 366, true)
		case "BYWEEKNO":
			r.ByWeekNo, err = recurList(v, 1, 53, true)
		case "BYMONTH":
			r.ByMonth, err = recurList(v, 1, 12, false)
		case "BYSETPOS":
			r.BySetPos, err = recurList(v, 1, 366, true)
		case "BYDAY":
			r.ByDay, err = recurDays(v)
		case "WKST":
			r.WKST = strings.ToUpper(v)
			if !weekdays[r.WKST] {
				return Recur{}, valueErr("an unknown WKST")
			}
		default:
			return Recur{}, valueErr("an unknown recurrence rule part")
		}
		if err != nil {
			return Recur{}, err
		}
	}
	switch {
	case r.Freq == "":
		return Recur{}, valueErr("a recurrence rule without FREQ")
	case r.Until != nil && r.Count != 0:
		return Recur{}, valueErr("a recurrence rule with both UNTIL and COUNT")
	case r.ByMonthDay != nil && r.Freq == "WEEKLY":
		return Recur{}, valueErr("BYMONTHDAY with FREQ=WEEKLY")
	case r.ByYearDay != nil && (r.Freq == "DAILY" || r.Freq == "WEEKLY" || r.Freq == "MONTHLY"):
		return Recur{}, valueErr("BYYEARDAY with FREQ=DAILY, WEEKLY or MONTHLY")
	case r.ByWeekNo != nil && r.Freq != "YEARLY":
		return Recur{}, valueErr("BYWEEKNO without FREQ=YEARLY")
	case r.BySetPos != nil && r.BySecond == nil && r.ByMinute == nil && r.ByHour == nil && r.ByDay == nil &&
		r.ByMonthDay == nil && r.ByYearDay == nil && r.ByWeekNo == nil && r.ByMonth == nil:
		return Recur{}, valueErr("BYSETPOS without another BYxxx part")
	}
	for _, d := range r.ByDay {
		if d.N != 0 && (r.Freq != "MONTHLY" && r.Freq != "YEARLY" || r.Freq == "YEARLY" && r.ByWeekNo != nil) {
			return Recur{}, valueErr("a numbered BYDAY outside FREQ=MONTHLY or YEARLY, or with BYWEEKNO")
		}
	}
	return r, nil
}

func recurNumber(v string) (int, error) {
	if len(v) > 7 {
		return 0, valueErr("a recurrence rule number beyond %d", MaxRecurNumber)
	}
	n, ok := digits(v)
	if !ok || n < 1 || n > MaxRecurNumber {
		return 0, valueErr("a recurrence rule number out of range")
	}
	return n, nil
}

// signedNumber reads [+|-] and at most 3 digits.
func signedNumber(v string, signed bool) (int, bool) {
	neg := false
	if signed && v != "" && (v[0] == '+' || v[0] == '-') {
		neg = v[0] == '-'
		v = v[1:]
	}
	if len(v) > 3 {
		return 0, false
	}
	n, ok := digits(v)
	if neg {
		n = -n
	}
	return n, ok
}

// recurList reads a comma list of numbers from lo to hi; a signed list also takes -hi to -lo, never 0.
func recurList(v string, lo, hi int, signed bool) ([]int, error) {
	items := strings.Split(v, ",")
	if len(items) > MaxRecurList {
		return nil, valueErr("a recurrence rule list longer than %d", MaxRecurList)
	}
	out := make([]int, 0, len(items))
	for _, it := range items {
		n, ok := signedNumber(it, signed)
		a := n
		if a < 0 {
			a = -a
		}
		if !ok || a < lo || a > hi || signed && n == 0 {
			return nil, valueErr("a recurrence rule list value out of range")
		}
		out = append(out, n)
	}
	return out, nil
}

func recurDays(v string) ([]WeekdayNum, error) {
	items := strings.Split(v, ",")
	if len(items) > MaxRecurList {
		return nil, valueErr("a recurrence rule list longer than %d", MaxRecurList)
	}
	out := make([]WeekdayNum, 0, len(items))
	for _, it := range items {
		if len(it) < 2 {
			return nil, valueErr("not a BYDAY value")
		}
		day := strings.ToUpper(it[len(it)-2:])
		if !weekdays[day] {
			return nil, valueErr("not a BYDAY value")
		}
		w := WeekdayNum{Day: day}
		if num := it[:len(it)-2]; num != "" {
			n, ok := signedNumber(num, true)
			a := n
			if a < 0 {
				a = -a
			}
			if !ok || a < 1 || a > 53 {
				return nil, valueErr("a BYDAY number out of range")
			}
			w.N = n
		}
		out = append(out, w)
	}
	return out, nil
}

// String writes r in the form ParseRecur reads, FREQ first and the other parts in a fixed order.
func (r Recur) String() string {
	var b strings.Builder
	b.WriteString("FREQ=" + r.Freq)
	if r.Until != nil {
		b.WriteString(";UNTIL=" + r.Until.String())
	}
	if r.Count != 0 {
		b.WriteString(";COUNT=" + strconv.Itoa(r.Count))
	}
	if r.Interval != 0 {
		b.WriteString(";INTERVAL=" + strconv.Itoa(r.Interval))
	}
	list := func(name string, v []int) {
		if v == nil {
			return
		}
		b.WriteString(";" + name + "=")
		for i, n := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(n))
		}
	}
	list("BYSECOND", r.BySecond)
	list("BYMINUTE", r.ByMinute)
	list("BYHOUR", r.ByHour)
	if r.ByDay != nil {
		b.WriteString(";BYDAY=")
		for i, d := range r.ByDay {
			if i > 0 {
				b.WriteByte(',')
			}
			if d.N != 0 {
				b.WriteString(strconv.Itoa(d.N))
			}
			b.WriteString(d.Day)
		}
	}
	list("BYMONTHDAY", r.ByMonthDay)
	list("BYYEARDAY", r.ByYearDay)
	list("BYWEEKNO", r.ByWeekNo)
	list("BYMONTH", r.ByMonth)
	list("BYSETPOS", r.BySetPos)
	if r.WKST != "" {
		b.WriteString(";WKST=" + r.WKST)
	}
	return b.String()
}
