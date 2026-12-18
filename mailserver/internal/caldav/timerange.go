package caldav

import (
	"errors"
	"math"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// span is the time a component covers, in Unix seconds, for the time-range filter of RFC 4791 section 9.9.
// Start equal to End is an instant. Never is a component no time range matches (a VJOURNAL without DTSTART).
//
// Since M7.4 (#459) recurrences are expanded (ical.Expand) and every instance is tested on its own, and time
// zones are resolved (ical.Zones). A span is wider than the instance only where the truth cannot be known:
//   - a time in a TZID that resolves neither through Go's zone database nor through the object's VTIMEZONE, and a
//     floating time or a date when neither the query (CALDAV:timezone) nor the calendar
//     (CALDAV:calendar-timezone) gives a zone, is widened by 14 hours each way, the largest UTC offset there is;
//   - a VTODO is matched by the rules of the table in section 9.9 with inclusive ends, and one with only
//     COMPLETED or CREATED, or none of its dates, matches every range;
//   - a recurrence that needs more work than ical.MaxRecurSteps matches every range.
//
// In the index an object keeps the union of its instances' spans (to the end of time for a rule without end), and
// Exact when that union is the object's one instance, known exactly: then a query is answered from the index
// alone; otherwise the index only rules objects out and the rest are read and expanded.
type span struct {
	Start int64 `json:"s"`
	End   int64 `json:"e"`
	Never bool  `json:"n,omitempty"`
}

const (
	minTime = math.MinInt64
	maxTime = math.MaxInt64
	// widen is how far a wall time of unknown offset may lie from UTC.
	widen = ical.MaxUTCOffset
	day   = 86400
)

var always = span{Start: minTime, End: maxTime}

// overlaps applies the test of section 9.9 to the range [start, end): an interval overlaps when it starts before
// the range ends and ends after it starts; an instant when it lies in the range.
func (s span) overlaps(start, end int64) bool {
	if s.Never {
		return false
	}
	if s.Start == s.End {
		return s.Start >= start && s.Start < end
	}
	return s.Start < end && s.End > start
}

// union is the smallest span covering a and b.
func union(a, b span) span {
	switch {
	case a.Never:
		return b
	case b.Never:
		return a
	}
	return span{Start: min(a.Start, b.Start), End: max(a.End, b.End)}
}

// add is a+b held within the int64 range.
func add(a, b int64) int64 {
	switch {
	case b > 0 && a > maxTime-b:
		return maxTime
	case b < 0 && a < minTime-b:
		return minTime
	}
	return a + b
}

// window is an instant known within [lo, hi]: the instant itself, or an inclusive window when it is uncertain.
func window(lo, hi int64) span {
	if lo == hi {
		return span{Start: lo, End: lo}
	}
	return span{Start: lo, End: add(hi, 1)}
}

// instanceSpan is the span of one instance of a VEVENT, VTODO or VJOURNAL by the table of section 9.9.
func instanceSpan(in ical.Instance) span {
	from, to := in.From, in.To
	if !in.Exact {
		from, to = add(from, -widen), add(to, widen)
	}
	switch in.Comp.Name {
	case "VEVENT":
		if !in.HasStart {
			return always
		}
		if in.To > in.From {
			return span{Start: from, End: to}
		}
		return window(from, to)
	case "VTODO":
		hasDue := in.Comp.Prop("DUE") != nil
		hasDur := in.Comp.Prop("DURATION") != nil
		switch {
		case in.HasStart && (hasDur || hasDue) && in.HasEnd:
			return span{Start: from, End: add(to, 1)}
		case in.HasStart:
			return window(from, to)
		case in.HasEnd:
			return span{Start: add(from, -1), End: add(to, 1)}
		}
		return always
	case "VJOURNAL":
		if !in.HasStart {
			return span{Never: true}
		}
		if in.To > in.From {
			return span{Start: from, End: to}
		}
		return window(from, to)
	}
	return always
}

// instanceComps are the components whose time is that of their instances.
func instanceComp(name string) bool { return name == "VEVENT" || name == "VTODO" || name == "VJOURNAL" }

// overlapping is the set of the object's components named comp with an instance in [start, end): a master for
// one of its own instances, an override for its own time, and a THISANDFUTURE override for the instances it
// moves. When the expansion runs out of work, every such component is in the set.
func overlapping(cal *ical.Component, comp string, z *ical.Zones, start, end int64) map[*ical.Component]bool {
	out := map[*ical.Component]bool{}
	kids := len(cal.ChildrenNamed(comp))
	err := ical.Expand(cal, comp, ical.ExpandOptions{Zones: z, From: start, To: end}, func(in ical.Instance) bool {
		if !out[in.Comp] && instanceSpan(in).overlaps(start, end) {
			out[in.Comp] = true
		}
		return len(out) < kids
	})
	if errors.Is(err, ical.ErrRecurrenceLimit) {
		for _, c := range cal.ChildrenNamed(comp) {
			out[c] = true
		}
	}
	return out
}

// objectSpan is the union of the spans of every instance of the object's components named comp, and whether it
// is exact: one instance that does not recur, known exactly.
func objectSpan(cal *ical.Component, comp string) (span, bool) {
	z := ical.NewZones(cal, nil)
	unbounded := false
	for _, c := range cal.ChildrenNamed(comp) {
		if c.Prop("RECURRENCE-ID") == nil && ical.Unbounded(c) {
			unbounded = true
		}
	}
	out, exact, n := span{Never: true}, true, 0
	err := ical.Expand(cal, comp, ical.ExpandOptions{Zones: z, From: ical.AllFrom, To: ical.AllTo}, func(in ical.Instance) bool {
		n++
		out = union(out, instanceSpan(in))
		if in.Recurring || !in.Exact || n > 1 {
			exact = false
		}
		if unbounded && in.Recurring && !in.Override {
			// The first instance of a rule without end: from here on, every time may hold one.
			out = union(out, span{Start: out.Start, End: maxTime})
			return false
		}
		return true
	})
	if err != nil {
		return always, false
	}
	return out, exact
}

// propSpan is the span of a date or date-time property for a prop-filter's time-range: an instant, or a day for
// a date. A property that is not a date matches no range.
func propSpan(p *ical.Property, z *ical.Zones) span {
	dt, err := p.DateTime()
	if err != nil {
		return span{Never: true}
	}
	t, exact := z.Instant(dt)
	lo, hi := t, t
	if !exact {
		lo, hi = add(t, -widen), add(t, widen)
	}
	if dt.DateOnly {
		end, ex := z.Instant(dt.Shift(day))
		if !ex {
			end = add(end, widen)
		}
		return span{Start: lo, End: max(end, lo+1)}
	}
	return window(lo, hi)
}

// timezoneLocation reads a CALDAV:timezone or CALDAV:calendar-timezone value (an iCalendar object of
// VTIMEZONEs) into the zone of its first VTIMEZONE; nil when it holds none that resolves.
func timezoneLocation(text string) *time.Location {
	if text == "" || len(text) > maxTimezone {
		return nil
	}
	cal, err := ical.Parse([]byte(text))
	if err != nil || ical.Validate(cal) != nil {
		return nil
	}
	for _, c := range cal.ChildrenNamed("VTIMEZONE") {
		return ical.TimezoneLocation(c)
	}
	return nil
}
