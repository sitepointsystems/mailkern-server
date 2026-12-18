package ical

import (
	"errors"
	"math"
	"sort"
	"strings"
)

// The expansion of recurrences (RFC 5545 sections 3.3.10 and 3.8.5; M7.4, work item #459).
//
// A rule is expanded period by period (a year, month, week, day, hour, minute or second, every INTERVAL): the
// days of the period are filtered by BYMONTH, BYWEEKNO, BYYEARDAY, BYMONTHDAY and BYDAY, combined with the times
// of BYHOUR, BYMINUTE and BYSECOND, sorted, and BYSETPOS picks from that set. A part not given is taken from
// DTSTART where RFC 5545 says so (the day of the month for MONTHLY, the weekday for WEEKLY, ...). A date that
// does not exist (30 February, the 31st of a short month) is no instance. DTSTART is always the first instance
// and counts towards COUNT; UNTIL is inclusive. The rule runs in DTSTART's wall time, so a daily meeting at
// 09:00 stays at 09:00 across a change of offset.
//
// The work is bounded: every period and every candidate costs a step, at most MaxRecurSteps for one expansion,
// and a period may hold at most maxPeriodSet candidates. Beyond either, Expand stops with ErrRecurrenceLimit and
// the caller has to assume the worst (CalDAV answers such an object to every time range).

const (
	// MaxRecurSteps is the most work one expansion may do: a step per period and per candidate instance.
	MaxRecurSteps = 500_000
	// MaxYear is the last year a recurrence runs to.
	MaxYear       = 9999
	maxRecurSteps = MaxRecurSteps
	maxPeriodSet  = 50_000
	day           = 86400
)

// ErrRecurrenceLimit is an expansion that needs more work than MaxRecurSteps, or a period of more than
// maxPeriodSet candidates. The instances yielded before it are right; there may be more.
var ErrRecurrenceLimit = errors.New("ical: the recurrence needs more work than allowed")

// civilDays is the number of days from 1970-01-01 to the date (proleptic Gregorian; negative before 1970).
func civilDays(y, m, d int) int64 {
	yy := int64(y)
	if m <= 2 {
		yy--
	}
	era := floorDiv(yy, 400)
	yoe := yy - era*400
	mm := int64(m)
	if mm > 2 {
		mm -= 3
	} else {
		mm += 9
	}
	doy := (153*mm+2)/5 + int64(d) - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// civil is the date of a day number.
func civil(days int64) (y, m, d int) {
	z := days + 719468
	era := floorDiv(z, 146097)
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	yy := yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d = int(doy - (153*mp+2)/5 + 1)
	if mp < 10 {
		m = int(mp + 3)
	} else {
		m = int(mp - 9)
	}
	if m <= 2 {
		yy++
	}
	return int(yy), m, d
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

func floorMod(a, b int64) int64 { return a - floorDiv(a, b)*b }

// weekday is 0 for Monday to 6 for Sunday (1970-01-01 was a Thursday).
func weekday(days int64) int { return int(floorMod(days+3, 7)) }

var weekdayIndex = map[string]int{"MO": 0, "TU": 1, "WE": 2, "TH": 3, "FR": 4, "SA": 5, "SU": 6}

func daysInYear(y int) int {
	if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
		return 366
	}
	return 365
}

// week1Start is the first day of week 1 of year y: the week, beginning on wkst, that holds 4 January.
func week1Start(y, wkst int) int64 {
	j4 := civilDays(y, 1, 4)
	return j4 - int64((weekday(j4)-wkst+7)%7)
}

// weekNo is the week of a day in its own week-numbering year, and how many weeks that year has.
func weekNo(d int64, wkst int) (no, weeks int) {
	y, _, _ := civil(d)
	s := week1Start(y, wkst)
	if d < s {
		y--
		s = week1Start(y, wkst)
	} else if s1 := week1Start(y+1, wkst); d >= s1 {
		y++
		s = s1
	}
	return int((d-s)/7) + 1, int((week1Start(y+1, wkst) - s) / 7)
}

// wallDateTime is the wall time w (Unix seconds of the wall time read as UTC) in the form of f: a date, a UTC
// time, or a local time with f's TZID.
func wallDateTime(w int64, f DateTime) DateTime {
	days := floorDiv(w, day)
	y, m, d := civil(days)
	out := DateTime{Year: y, Month: m, Day: d, DateOnly: f.DateOnly, UTC: f.UTC, TZID: f.TZID}
	if !f.DateOnly {
		s := int(w - days*day)
		out.Hour, out.Minute, out.Second = s/3600, s/60%60, s%60
	}
	return out
}

// Shift is d moved by so many seconds of wall time, in its own form (a date keeps only the day).
func (d DateTime) Shift(seconds int64) DateTime { return wallDateTime(d.wall()+seconds, d) }

// resolver turns a date or date-time into an instant (Zones.Instant).
type resolver func(DateTime) (int64, bool)

// ruleIter yields the wall times of one RRULE in order, DTSTART first.
type ruleIter struct {
	r        Recur
	start    DateTime
	startW   int64
	resolve  resolver
	budget   *int
	interval int64
	k        int64 // the next period, counted in INTERVALs from DTSTART's
	buf      []int64
	count    int
	started  bool // DTSTART was yielded or skipped
	done     bool
	err      error
	// The parts, with RFC 5545's defaults from DTSTART filled in.
	byMonth, byMonthDay, byYearDay, byWeekNo []int
	byDay                                    []WeekdayNum
	hours, minutes, seconds                  []int
	wkst                                     int
	ordinalInMonth                           bool
	// The period of DTSTART: its year, month index (year*12+month-1), week start, day, or hour, minute or second.
	base int64
}

var freqRank = map[string]int{"YEARLY": 0, "MONTHLY": 1, "WEEKLY": 2, "DAILY": 3, "HOURLY": 4, "MINUTELY": 5, "SECONDLY": 6}

func newRuleIter(r Recur, start DateTime, resolve resolver, budget *int) *ruleIter {
	it := &ruleIter{r: r, start: start, startW: start.wall(), resolve: resolve, budget: budget, interval: int64(max(r.Interval, 1))}
	it.wkst = 0
	if r.WKST != "" {
		it.wkst = weekdayIndex[r.WKST]
	}
	rank := freqRank[r.Freq]
	if start.DateOnly && rank >= freqRank["HOURLY"] {
		it.err = ErrRecurrenceLimit // a rule of hours on a date has no meaning we can give it
		return it
	}
	startDay := floorDiv(it.startW, day)
	it.byMonth, it.byMonthDay, it.byYearDay, it.byWeekNo, it.byDay = r.ByMonth, r.ByMonthDay, r.ByYearDay, r.ByWeekNo, r.ByDay
	switch r.Freq {
	case "YEARLY":
		if r.ByWeekNo == nil && r.ByYearDay == nil && r.ByMonthDay == nil && r.ByDay == nil {
			it.byMonthDay = []int{start.Day}
			if r.ByMonth == nil {
				it.byMonth = []int{start.Month}
			}
		} else if r.ByWeekNo != nil && r.ByDay == nil && r.ByYearDay == nil && r.ByMonthDay == nil {
			it.byDay = []WeekdayNum{{Day: weekdayName(weekday(startDay))}}
		}
		it.ordinalInMonth = r.ByMonth != nil
	case "MONTHLY":
		if r.ByMonthDay == nil && r.ByDay == nil {
			it.byMonthDay = []int{start.Day}
		}
		it.ordinalInMonth = true
	case "WEEKLY":
		if r.ByDay == nil {
			it.byDay = []WeekdayNum{{Day: weekdayName(weekday(startDay))}}
		}
	}
	if start.DateOnly {
		it.hours, it.minutes, it.seconds = []int{0}, []int{0}, []int{0}
	} else {
		it.hours = timePart(r.ByHour, start.Hour, rank < freqRank["HOURLY"])
		it.minutes = timePart(r.ByMinute, start.Minute, rank < freqRank["MINUTELY"])
		it.seconds = timePart(r.BySecond, min(start.Second, 59), rank < freqRank["SECONDLY"])
	}
	switch r.Freq {
	case "YEARLY":
		it.base = int64(start.Year)
	case "MONTHLY":
		it.base = int64(start.Year)*12 + int64(start.Month-1)
	case "WEEKLY":
		it.base = startDay - int64((weekday(startDay)-it.wkst+7)%7)
	case "DAILY":
		it.base = startDay
	case "HOURLY":
		it.base = floorDiv(it.startW, 3600)
	case "MINUTELY":
		it.base = floorDiv(it.startW, 60)
	default:
		it.base = it.startW
	}
	return it
}

func weekdayName(i int) string { return [...]string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}[i] }

// timePart is a BYHOUR, BYMINUTE or BYSECOND list sorted (60 left out: a leap second is no instance we make), or
// DTSTART's value when the list is not given and the frequency is coarser, or nil (any) when it is not.
func timePart(list []int, def int, coarser bool) []int {
	if list == nil {
		if coarser {
			return []int{def}
		}
		return nil
	}
	out := make([]int, 0, len(list))
	for _, v := range list {
		if v < 60 {
			out = append(out, v)
		}
	}
	sort.Ints(out)
	return dedupeInts(out)
}

func dedupeInts(s []int) []int {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// skipTo moves a rule without COUNT to the period before the one that holds w, so instances long before a time
// range are not made one by one. DTSTART is skipped too when it lies before w.
func (it *ruleIter) skipTo(w int64) {
	if it.r.Count != 0 || w <= it.startW || it.k != 0 || it.started {
		return
	}
	var diff int64
	switch it.r.Freq {
	case "YEARLY":
		y, _, _ := civil(floorDiv(w, day))
		diff = int64(y) - it.base
	case "MONTHLY":
		y, m, _ := civil(floorDiv(w, day))
		diff = int64(y)*12 + int64(m-1) - it.base
	case "WEEKLY":
		diff = floorDiv(floorDiv(w, day)-it.base, 7)
	case "DAILY":
		diff = floorDiv(w, day) - it.base
	case "HOURLY":
		diff = floorDiv(w, 3600) - it.base
	case "MINUTELY":
		diff = floorDiv(w, 60) - it.base
	default:
		diff = w - it.base
	}
	if diff -= 1; diff > 0 {
		it.k = diff / it.interval
	}
	it.started = true
}

// pastUntil reports whether the wall time w is after UNTIL (inclusive). An instant not known exactly is past it
// only when it is past it whatever its offset.
func (it *ruleIter) pastUntil(w int64) bool {
	u := it.r.Until
	if u == nil {
		return false
	}
	switch {
	case u.DateOnly:
		return floorDiv(w, day) > floorDiv(u.wall(), day)
	case u.UTC && !it.start.UTC:
		t, exact := it.resolve(wallDateTime(w, it.start))
		if !exact {
			t -= MaxUTCOffset
		}
		return t > u.wall()
	}
	return w > u.wall()
}

// next yields the next wall time; ok is false at the end.
func (it *ruleIter) next() (w int64, ok bool, err error) {
	if it.err != nil {
		return 0, false, it.err
	}
	if !it.started {
		it.started = true
		it.count++
		return it.startW, true, nil
	}
	for !it.done {
		if len(it.buf) > 0 {
			w := it.buf[0]
			it.buf = it.buf[1:]
			if w <= it.startW {
				continue
			}
			if it.pastUntil(w) || it.r.Count != 0 && it.count >= it.r.Count {
				it.done = true
				break
			}
			it.count++
			return w, true, nil
		}
		if err := it.fill(); err != nil {
			it.err = err
			return 0, false, err
		}
	}
	return 0, false, nil
}

// fill makes the candidates of the next period into buf.
func (it *ruleIter) fill() error {
	if *it.budget--; *it.budget < 0 {
		return ErrRecurrenceLimit
	}
	n := it.base + it.k*it.interval
	if it.r.Freq == "WEEKLY" {
		n = it.base + it.k*it.interval*7
	}
	it.k++
	var days []int64
	var first int64 // the period's first wall second
	scan := func(from, to int64) { // the days of [from, to) that pass the day filters
		for d := from; d < to; d++ {
			if it.dayMatches(d) {
				days = append(days, d)
			}
		}
		*it.budget -= int(to - from)
	}
	var times []int64 // seconds into the day
	switch it.r.Freq {
	case "YEARLY":
		if n > MaxYear {
			it.done = true
			return nil
		}
		y := int(n)
		first = civilDays(y, 1, 1) * day
		if it.byMonth != nil && it.byWeekNo == nil && it.byYearDay == nil {
			for _, m := range sortedCopy(it.byMonth) {
				s := civilDays(y, m, 1)
				scan(s, s+int64(daysIn(y, m)))
			}
		} else {
			s := civilDays(y, 1, 1)
			scan(s, s+int64(daysInYear(y)))
		}
		times = it.dayTimes()
	case "MONTHLY":
		y, m := int(floorDiv(n, 12)), int(floorMod(n, 12))+1
		if y > MaxYear {
			it.done = true
			return nil
		}
		s := civilDays(y, m, 1)
		first = s * day
		scan(s, s+int64(daysIn(y, m)))
		times = it.dayTimes()
	case "WEEKLY":
		first = n * day
		scan(n, n+7)
		times = it.dayTimes()
	case "DAILY":
		first = n * day
		scan(n, n+1)
		times = it.dayTimes()
	default:
		unit := map[string]int64{"HOURLY": 3600, "MINUTELY": 60, "SECONDLY": 1}[it.r.Freq]
		first = n * unit
		d := floorDiv(first, day)
		scan(d, d+1)
		sec := int(first - d*day)
		h, mi, s := sec/3600, sec/60%60, sec%60
		if !inList(it.hours, h) {
			break
		}
		switch it.r.Freq {
		case "HOURLY":
			for _, m := range orAll(it.minutes, 60) {
				for _, x := range orAll(it.seconds, 60) {
					times = append(times, int64(h*3600+m*60+x))
				}
			}
		case "MINUTELY":
			if inList(it.minutes, mi) {
				for _, x := range orAll(it.seconds, 60) {
					times = append(times, int64(h*3600+mi*60+x))
				}
			}
		default:
			if inList(it.minutes, mi) && inList(it.seconds, s) {
				times = append(times, int64(sec))
			}
		}
	}
	if y, _, _ := civil(floorDiv(first, day)); y > MaxYear {
		it.done = true
		return nil
	}
	if len(days)*len(times) > maxPeriodSet {
		return ErrRecurrenceLimit
	}
	set := make([]int64, 0, len(days)*len(times))
	for _, d := range days {
		for _, t := range times {
			set = append(set, d*day+t)
		}
	}
	*it.budget -= len(set)
	if it.r.BySetPos != nil {
		var picked []int64
		for _, p := range it.r.BySetPos {
			i := p - 1
			if p < 0 {
				i = len(set) + p
			}
			if i >= 0 && i < len(set) {
				picked = append(picked, set[i])
			}
		}
		sort.Slice(picked, func(a, b int) bool { return picked[a] < picked[b] })
		set = dedupe64(picked)
	}
	it.buf = set
	// A period that starts after UNTIL (with a margin for the offset) holds no instance, nor does any after it.
	if it.r.Until != nil && first > it.r.Until.wall()+2*day {
		it.done, it.buf = true, nil
	}
	return nil
}

func sortedCopy(s []int) []int {
	out := append([]int(nil), s...)
	sort.Ints(out)
	return dedupeInts(out)
}

func dedupe64(s []int64) []int64 {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

func inList(list []int, v int) bool {
	if list == nil {
		return true
	}
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func orAll(list []int, n int) []int {
	if list != nil {
		return list
	}
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// dayTimes is every time of day the rule gives, for a frequency of a day or coarser, sorted.
func (it *ruleIter) dayTimes() []int64 {
	out := make([]int64, 0, len(it.hours)*len(it.minutes)*len(it.seconds))
	for _, h := range it.hours {
		for _, m := range it.minutes {
			for _, s := range it.seconds {
				out = append(out, int64(h*3600+m*60+s))
			}
		}
	}
	return out
}

// dayMatches applies BYMONTH, BYWEEKNO, BYYEARDAY, BYMONTHDAY and BYDAY to one day.
func (it *ruleIter) dayMatches(d int64) bool {
	y, m, md := civil(d)
	if it.byMonth != nil && !inList(it.byMonth, m) {
		return false
	}
	if it.byWeekNo != nil {
		no, weeks := weekNo(d, it.wkst)
		ok := false
		for _, w := range it.byWeekNo {
			if w == no || w < 0 && weeks+1+w == no {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	yd := int(d-civilDays(y, 1, 1)) + 1
	if it.byYearDay != nil {
		n := daysInYear(y)
		ok := false
		for _, v := range it.byYearDay {
			if v == yd || v < 0 && n+1+v == yd {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if it.byMonthDay != nil {
		n := daysIn(y, m)
		ok := false
		for _, v := range it.byMonthDay {
			if v == md || v < 0 && n+1+v == md {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if it.byDay != nil {
		wd := weekday(d)
		ok := false
		for _, bd := range it.byDay {
			if weekdayIndex[bd.Day] != wd {
				continue
			}
			if bd.N == 0 {
				ok = true
				break
			}
			var nth, last int
			if it.ordinalInMonth {
				nth, last = (md-1)/7+1, (daysIn(y, m)-md)/7+1
			} else {
				nth, last = (yd-1)/7+1, (daysInYear(y)-yd)/7+1
			}
			if bd.N == nth || bd.N == -last {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// rdate is one RDATE value: a date, a date-time or a period.
type rdate struct {
	Start  DateTime
	End    DateTime
	HasEnd bool
	Dur    Duration
	HasDur bool
}

// rdateValues reads an RDATE property; a period's TZID applies to its start and end.
func rdateValues(p *Property) ([]rdate, error) {
	if p.valueType("DATE-TIME") != "PERIOD" {
		dts, err := p.DateTimes()
		if err != nil {
			return nil, err
		}
		out := make([]rdate, len(dts))
		for i, d := range dts {
			out[i] = rdate{Start: d}
		}
		return out, nil
	}
	tzid, hasTZ := p.Param("TZID")
	var out []rdate
	for _, s := range strings.Split(p.Value, ",") {
		per, err := ParsePeriod(s)
		if err != nil {
			return nil, err
		}
		if hasTZ && !per.Start.UTC {
			per.Start.TZID = tzid
			if !per.HasDuration && !per.End.UTC {
				per.End.TZID = tzid
			}
		}
		out = append(out, rdate{Start: per.Start, End: per.End, HasEnd: !per.HasDuration, Dur: per.Duration, HasDur: per.HasDuration})
	}
	return out, nil
}

// Instance is one occurrence of a component: a component that does not recur, one instance of a recurrence
// set, or an overridden instance (a component with RECURRENCE-ID).
type Instance struct {
	// Comp describes the instance: the master, an override, or a THISANDFUTURE override for the instances after it.
	Comp *Component
	// Recurring is set for an instance of a recurrence set (then RecurrenceID is its RECURRENCE-ID); Override
	// for a component with RECURRENCE-ID at its own time.
	Recurring    bool
	Override     bool
	RecurrenceID DateTime
	// Start is the instance's start in the form of its DTSTART; HasStart is false for a VTODO with only DUE, a
	// VJOURNAL without DTSTART or a VEVENT without DTSTART.
	Start    DateTime
	HasStart bool
	// From and To are the instance's start and end in Unix seconds. To equals From for an instant; a VTODO
	// without DTSTART has DUE as both. HasEnd is false when the component gives no end (a VTODO with only
	// DTSTART); a VEVENT or VJOURNAL on a date lasts the day.
	From, To int64
	HasEnd   bool
	// Exact is false when a time of the instance is in a zone that does not resolve, or floating without a zone:
	// From and To are then wall times read as UTC, each within MaxUTCOffset of the truth.
	Exact bool
}

// All is every instance: the From and To of ExpandOptions without bound.
const (
	AllFrom = math.MinInt64
	AllTo   = math.MaxInt64
)

// ExpandOptions bound an expansion.
type ExpandOptions struct {
	// Zones resolves the object's TZIDs and floating times; nil reads every local time as unresolved.
	Zones *Zones
	// From and To: instances that cannot overlap [From, To) (Unix seconds) may be left out. math.MinInt64 and
	// math.MaxInt64 ask for all of them.
	From, To int64
}

// Expand yields the instances of the object's components named comp (VEVENT, VTODO or VJOURNAL): first each
// override (a component with RECURRENCE-ID) as it stands, then each master's recurrence set in order (DTSTART,
// RRULE and RDATE, without EXDATE and without the overridden instances; after a RANGE=THISANDFUTURE override, its
// change of start and length and its properties apply). It stops when yield returns false. ErrRecurrenceLimit
// means the work ran out; what was yielded before it stands.
func Expand(cal *Component, comp string, opt ExpandOptions, yield func(Instance) bool) error {
	z := opt.Zones
	if z == nil {
		z = NewZones(nil, nil)
	}
	budget := maxRecurSteps
	var masters, overrides []*Component
	for _, c := range cal.ChildrenNamed(comp) {
		if c.Prop("RECURRENCE-ID") != nil {
			overrides = append(overrides, c)
		} else {
			masters = append(masters, c)
		}
	}
	for _, o := range overrides {
		rid, err := o.Prop("RECURRENCE-ID").DateTime()
		if err != nil {
			continue
		}
		inst := ownInstance(o, z)
		inst.Recurring, inst.Override, inst.RecurrenceID = true, true, rid
		if !yield(inst) {
			return nil
		}
	}
	for _, m := range masters {
		ok, err := expandMaster(m, overrides, z, opt, &budget, yield)
		if err != nil || !ok {
			return err
		}
	}
	return nil
}

// Unbounded reports whether a component recurs without end: an RRULE without COUNT or UNTIL.
func Unbounded(c *Component) bool {
	p := c.Prop("RRULE")
	if p == nil {
		return false
	}
	r, err := ParseRecur(p.Value)
	return err == nil && r.Count == 0 && r.Until == nil
}

// matcher finds a date or date-time among a set: by instant when both are exact, else by wall time; a date in
// the set also matches every date-time on that day.
type matcher struct {
	z           *Zones
	instant     map[int64]bool // the exact values, by instant
	wallInexact map[int64]bool // the values that do not resolve, by wall time
	wallAll     map[int64]bool // every date-time value, by wall time
	date        map[int64]bool // the dates, by day
}

func newMatcher(z *Zones) *matcher {
	return &matcher{z: z, instant: map[int64]bool{}, wallInexact: map[int64]bool{}, wallAll: map[int64]bool{}, date: map[int64]bool{}}
}

func (m *matcher) add(dt DateTime) {
	if dt.DateOnly {
		m.date[floorDiv(dt.wall(), day)] = true
		return
	}
	if t, exact := m.z.Instant(dt); exact {
		m.instant[t] = true
	} else {
		m.wallInexact[dt.wall()] = true
	}
	m.wallAll[dt.wall()] = true
}

func (m *matcher) has(dt DateTime) bool {
	w := dt.wall()
	if m.date[floorDiv(w, day)] {
		return true
	}
	if dt.DateOnly {
		return false
	}
	if t, exact := m.z.Instant(dt); exact {
		return m.instant[t] || m.wallInexact[w]
	}
	return m.wallAll[w]
}

// rangeOverride is a RANGE=THISANDFUTURE override: from its RECURRENCE-ID on, instances move by shift and take
// its properties and length.
type rangeOverride struct {
	comp  *Component
	rid   int64 // the RECURRENCE-ID's instant (or wall time)
	shift int64
}

// expandMaster yields a master's recurrence set; ok is false when yield stopped it.
func expandMaster(m *Component, overrides []*Component, z *Zones, opt ExpandOptions, budget *int, yield func(Instance) bool) (bool, error) {
	sp := m.Prop("DTSTART")
	rrule := m.Prop("RRULE")
	rdates := m.PropsNamed("RDATE")
	var start DateTime
	var err error
	if sp != nil {
		start, err = sp.DateTime()
	}
	if sp == nil || err != nil || rrule == nil && len(rdates) == 0 {
		return yield(ownInstance(m, z)), nil
	}
	uid := ""
	if p := m.Prop("UID"); p != nil {
		uid = p.Value
	}
	// The overrides of this master: those replacing one instance, and those of RANGE=THISANDFUTURE.
	replaced := newMatcher(z)
	var ranges []rangeOverride
	for _, o := range overrides {
		if p := o.Prop("UID"); p == nil || p.Value != uid {
			continue
		}
		rp := o.Prop("RECURRENCE-ID")
		rid, err := rp.DateTime()
		if err != nil {
			continue
		}
		replaced.add(rid)
		if r, _ := rp.Param("RANGE"); strings.EqualFold(r, "THISANDFUTURE") {
			ro := rangeOverride{comp: o, rid: instantOrWall(z, rid)}
			if os := o.Prop("DTSTART"); os != nil {
				if odt, err := os.DateTime(); err == nil && odt.DateOnly == rid.DateOnly {
					ro.shift = odt.wall() - rid.wall()
				}
			}
			ranges = append(ranges, ro)
		}
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].rid < ranges[j].rid })
	excluded := newMatcher(z)
	for _, p := range m.PropsNamed("EXDATE") {
		dts, err := p.DateTimes()
		if err != nil {
			continue
		}
		for _, d := range dts {
			excluded.add(d)
		}
	}
	var rds []rdate
	for _, p := range rdates {
		vals, err := rdateValues(p)
		if err == nil {
			rds = append(rds, vals...)
		}
	}
	sort.SliceStable(rds, func(i, j int) bool { return instantOrWall(z, rds[i].Start) < instantOrWall(z, rds[j].Start) })

	// How far an instance can reach: its longest length, the largest shift, and a day either way for offsets.
	reach := int64(2 * day)
	reach += componentReach(m)
	for _, ro := range ranges {
		reach = max(reach, 2*day+componentReach(ro.comp)+abs64(ro.shift))
	}
	var rule *ruleIter
	if rrule != nil {
		r, err := ParseRecur(rrule.Value)
		if err == nil {
			rule = newRuleIter(r, start, z.Instant, budget)
			if opt.From != math.MinInt64 {
				rule.skipTo(sat(opt.From, -reach))
			}
		}
	}
	if rule == nil {
		// No rule (or one that does not read): DTSTART and the RDATEs.
		rds = append([]rdate{{Start: start}}, rds...)
		sort.SliceStable(rds, func(i, j int) bool { return instantOrWall(z, rds[i].Start) < instantOrWall(z, rds[j].Start) })
	}
	limit := sat(opt.To, reach)
	var ruleNext *DateTime
	pull := func() error {
		if rule == nil || ruleNext != nil {
			return nil
		}
		w, ok, err := rule.next()
		if err != nil {
			return err
		}
		if ok && w <= limit {
			d := wallDateTime(w, start)
			ruleNext = &d
		} else {
			rule = nil
		}
		return nil
	}
	var last *DateTime
	ri := 0
	for {
		if err := pull(); err != nil {
			return true, err
		}
		var cur DateTime
		var per *rdate
		switch {
		case ruleNext != nil && (ri >= len(rds) || instantOrWall(z, *ruleNext) <= instantOrWall(z, rds[ri].Start)):
			cur = *ruleNext
			ruleNext = nil
		case ri < len(rds):
			per = &rds[ri]
			cur = per.Start
			ri++
			if instantOrWall(z, cur) > limit {
				ri = len(rds)
				continue
			}
		default:
			return true, nil
		}
		if *budget--; *budget < 0 {
			return true, ErrRecurrenceLimit
		}
		if last != nil && sameTime(z, *last, cur) {
			continue // an RDATE that the rule gives too, or the other way round
		}
		c := cur
		last = &c
		if excluded.has(cur) || replaced.has(cur) {
			continue
		}
		inst := Instance{Comp: m, Recurring: true, RecurrenceID: cur, Start: cur, HasStart: true}
		comp := m
		t := instantOrWall(z, cur)
		for i := len(ranges) - 1; i >= 0; i-- {
			if ranges[i].rid < t {
				comp = ranges[i].comp
				inst.Comp = comp
				if ranges[i].shift != 0 {
					inst.Start = wallDateTime(cur.wall()+ranges[i].shift, cur)
				}
				break
			}
		}
		recurringTimes(&inst, comp, per, z)
		if !yield(inst) {
			return false, nil
		}
	}
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// sat is a+b, held within the int64 range.
func sat(a, b int64) int64 {
	switch {
	case b > 0 && a > math.MaxInt64-b:
		return math.MaxInt64
	case b < 0 && a < math.MinInt64-b:
		return math.MinInt64
	}
	return a + b
}

func instantOrWall(z *Zones, dt DateTime) int64 {
	t, _ := z.Instant(dt)
	return t
}

func sameTime(z *Zones, a, b DateTime) bool {
	if a.DateOnly != b.DateOnly {
		return false
	}
	ta, ea := z.Instant(a)
	tb, eb := z.Instant(b)
	if ea && eb {
		return ta == tb
	}
	return a.wall() == b.wall()
}

// componentReach is the longest a component's instance can last, in seconds, with a nominal day as 25 hours.
func componentReach(c *Component) int64 {
	s, hasStart := dateProp(c, "DTSTART")
	if d, ok := durationProp(c); ok {
		days, secs := d.Nominal()
		return max(0, days*(day+3600)+secs)
	}
	for _, name := range []string{"DTEND", "DUE"} {
		if e, ok := dateProp(c, name); ok && hasStart {
			return max(0, e.wall()-s.wall()+2*MaxUTCOffset+3600)
		}
	}
	return day + 3600
}

func dateProp(c *Component, name string) (DateTime, bool) {
	p := c.Prop(name)
	if p == nil {
		return DateTime{}, false
	}
	d, err := p.DateTime()
	return d, err == nil
}

func durationProp(c *Component) (Duration, bool) {
	p := c.Prop("DURATION")
	if p == nil {
		return Duration{}, false
	}
	d, err := ParseDuration(p.Value)
	return d, err == nil && !d.Negative
}

// ownInstance is a component at its own DTSTART: one that does not recur, or an override.
func ownInstance(c *Component, z *Zones) Instance {
	inst := Instance{Comp: c, Exact: true}
	start, hasStart := dateProp(c, "DTSTART")
	if !hasStart {
		if due, ok := dateProp(c, "DUE"); ok {
			t, exact := z.Instant(due)
			inst.From, inst.To, inst.HasEnd, inst.Exact = t, t, true, exact
		}
		return inst
	}
	inst.Start, inst.HasStart = start, true
	from, exact := z.Instant(start)
	inst.From, inst.To, inst.Exact = from, from, exact
	endName := "DTEND"
	if c.Name == "VTODO" {
		endName = "DUE"
	}
	if e, ok := dateProp(c, endName); ok {
		to, ex := z.Instant(e)
		inst.To, inst.HasEnd, inst.Exact = max(to, from), true, exact && ex
		return inst
	}
	finishEnd(&inst, c, start, from, z)
	return inst
}

// finishEnd sets the end of an instance from DURATION, or the default of a VEVENT or VJOURNAL on a date.
func finishEnd(inst *Instance, c *Component, start DateTime, from int64, z *Zones) {
	if d, ok := durationProp(c); ok {
		to, ex := addDuration(z, start, from, d)
		inst.To, inst.HasEnd, inst.Exact = max(to, from), true, inst.Exact && ex
		return
	}
	if start.DateOnly && c.Name != "VTODO" {
		to, ex := z.Instant(wallDateTime(start.wall()+day, start))
		inst.To, inst.HasEnd, inst.Exact = max(to, from), true, inst.Exact && ex
	}
}

// addDuration is start plus d: its days nominal (the same wall time so many days later), its time exact.
func addDuration(z *Zones, start DateTime, from int64, d Duration) (int64, bool) {
	days, secs := d.Nominal()
	if days == 0 {
		return from + secs, true
	}
	t, exact := z.Instant(wallDateTime(start.wall()+days*day, start))
	return t + secs, exact
}

// recurringTimes sets From and To of an instance of a recurrence set made at inst.Start, with comp's length: a
// DTEND or DUE gives the same exact length to every instance (a date one the same number of days), DURATION a
// nominal one, and an RDATE period its own.
func recurringTimes(inst *Instance, comp *Component, per *rdate, z *Zones) {
	start := inst.Start
	from, exact := z.Instant(start)
	inst.From, inst.To, inst.Exact = from, from, exact
	if per != nil && (per.HasEnd || per.HasDur) {
		if per.HasEnd {
			to, ex := z.Instant(per.End)
			inst.To, inst.HasEnd, inst.Exact = max(to, from), true, exact && ex
		} else {
			to, ex := addDuration(z, start, from, per.Dur)
			inst.To, inst.HasEnd, inst.Exact = max(to, from), true, exact && ex
		}
		return
	}
	endName := "DTEND"
	if comp.Name == "VTODO" {
		endName = "DUE"
	}
	cs, hasCS := dateProp(comp, "DTSTART")
	if e, ok := dateProp(comp, endName); ok && hasCS {
		if start.DateOnly || cs.DateOnly {
			days := floorDiv(e.wall(), day) - floorDiv(cs.wall(), day)
			to, ex := z.Instant(wallDateTime(start.wall()+days*day, start))
			inst.To, inst.HasEnd, inst.Exact = max(to, from), true, exact && ex
			return
		}
		ts, ex1 := z.Instant(cs)
		te, ex2 := z.Instant(e)
		inst.To, inst.HasEnd, inst.Exact = from+max(te-ts, 0), true, exact && ex1 && ex2
		return
	}
	finishEnd(inst, comp, start, from, z)
}
