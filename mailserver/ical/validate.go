package ical

import (
	"fmt"
	"strconv"
	"strings"
)

// componentRule is what RFC 5545 section 3.6 says of one component: the properties it must have exactly once,
// those it may have at most once, and the components it may sit in.
type componentRule struct {
	required []string
	once     []string
	parents  []string
	extra    func(v *validator, c *Component, path string) error
}

var rules map[string]componentRule

func init() {
	rules = map[string]componentRule{
		"VCALENDAR": {
			required: []string{"PRODID", "VERSION"},
			once:     []string{"CALSCALE", "METHOD"},
			parents:  []string{""},
			extra:    checkCalendar,
		},
		"VEVENT": {
			required: []string{"UID", "DTSTAMP"},
			once: []string{"DTSTART", "CLASS", "CREATED", "DESCRIPTION", "GEO", "LAST-MODIFIED", "LOCATION", "ORGANIZER",
				"PRIORITY", "SEQUENCE", "STATUS", "SUMMARY", "TRANSP", "URL", "RECURRENCE-ID", "RRULE", "DTEND", "DURATION"},
			parents: []string{"VCALENDAR"},
			extra:   checkEvent,
		},
		"VTODO": {
			required: []string{"UID", "DTSTAMP"},
			once: []string{"CLASS", "COMPLETED", "CREATED", "DESCRIPTION", "DTSTART", "GEO", "LAST-MODIFIED", "LOCATION",
				"ORGANIZER", "PERCENT-COMPLETE", "PRIORITY", "RECURRENCE-ID", "SEQUENCE", "STATUS", "SUMMARY", "URL", "RRULE",
				"DUE", "DURATION"},
			parents: []string{"VCALENDAR"},
			extra:   checkTodo,
		},
		"VJOURNAL": {
			required: []string{"UID", "DTSTAMP"},
			once: []string{"CLASS", "CREATED", "DTSTART", "LAST-MODIFIED", "ORGANIZER", "RECURRENCE-ID", "SEQUENCE", "STATUS",
				"SUMMARY", "URL", "RRULE"},
			parents: []string{"VCALENDAR"},
			extra:   checkJournal,
		},
		"VFREEBUSY": {
			required: []string{"UID", "DTSTAMP"},
			once:     []string{"CONTACT", "DTSTART", "DTEND", "ORGANIZER", "URL"},
			parents:  []string{"VCALENDAR"},
			extra:    checkFreeBusy,
		},
		"VTIMEZONE": {
			required: []string{"TZID"},
			once:     []string{"LAST-MODIFIED", "TZURL"},
			parents:  []string{"VCALENDAR"},
			extra:    checkTimezone,
		},
		"STANDARD": {
			required: []string{"DTSTART", "TZOFFSETTO", "TZOFFSETFROM"},
			once:     []string{"RRULE"},
			parents:  []string{"VTIMEZONE"},
			extra:    checkObservance,
		},
		"VALARM": {
			required: []string{"ACTION", "TRIGGER"},
			once:     []string{"DURATION", "REPEAT", "DESCRIPTION", "SUMMARY"},
			parents:  []string{"VEVENT", "VTODO"},
			extra:    checkAlarm,
		},
	}
	daylight := rules["STANDARD"]
	rules["DAYLIGHT"] = daylight
}

// propChecks read the value of every property whose type RFC 5545 fixes, wherever it sits in a known component.
var propChecks = map[string]func(p *Property) error{
	"DTSTAMP":          utcDateTime,
	"CREATED":          utcDateTime,
	"LAST-MODIFIED":    utcDateTime,
	"COMPLETED":        utcDateTime,
	"DTSTART":          anyDateTime,
	"DTEND":            anyDateTime,
	"DUE":              anyDateTime,
	"RECURRENCE-ID":    anyDateTime,
	"EXDATE":           func(p *Property) error { _, err := p.DateTimes(); return err },
	"RDATE":            checkRDate,
	"DURATION":         func(p *Property) error { _, err := ParseDuration(p.Value); return err },
	"RRULE":            func(p *Property) error { _, err := ParseRecur(p.Value); return err },
	"TRIGGER":          checkTrigger,
	"TZOFFSETFROM":     func(p *Property) error { _, err := ParseUTCOffset(p.Value); return err },
	"TZOFFSETTO":       func(p *Property) error { _, err := ParseUTCOffset(p.Value); return err },
	"SEQUENCE":         intRange(0, 1<<31-1),
	"PRIORITY":         intRange(0, 9),
	"PERCENT-COMPLETE": intRange(0, 100),
	"REPEAT":           intRange(0, 1<<31-1),
	"GEO":              checkGeo,
	"UID":              checkUID,
	"FREEBUSY":         checkFreeBusyValue,
	"TRANSP":           oneOf("OPAQUE", "TRANSPARENT"),
}

// statuses are the STATUS values each component may have (RFC 5545 section 3.8.1.11).
var statuses = map[string][]string{
	"VEVENT":   {"TENTATIVE", "CONFIRMED", "CANCELLED"},
	"VTODO":    {"NEEDS-ACTION", "COMPLETED", "IN-PROCESS", "CANCELLED"},
	"VJOURNAL": {"DRAFT", "FINAL", "CANCELLED"},
}

type validator struct {
	hasMethod bool
	tzids     map[string]bool
}

// Validate checks a parsed object against the rules of RFC 5545 a stored object must keep:
//   - VCALENDAR with PRODID and VERSION:2.0, CALSCALE only GREGORIAN, and at least one component;
//   - each known component (VEVENT, VTODO, VJOURNAL, VFREEBUSY, VTIMEZONE, STANDARD, DAYLIGHT, VALARM) only
//     where the RFC puts it, with its required properties once and the single ones at most once;
//   - the value of every property whose type is fixed (dates, durations, offsets, integers, RRULE, GEO, ...);
//   - DTEND and DURATION (DUE and DURATION) not both, an end not before its start, the same value type for
//     DTSTART, DTEND, DUE and an RRULE's UNTIL, a whole-day DURATION after a DATE, a TZID once per VTIMEZONE,
//     an observance's DTSTART in local time, and an alarm's required parts for its ACTION.
//
// Components of other names (X- and later RFCs) are kept and not checked, but may not hold known ones. TZID
// parameters are not required to name a VTIMEZONE of the object: clients often refer to well-known zones.
// The first problem found is returned as a *Problem.
func Validate(cal *Component) error {
	if cal == nil || cal.Name != "VCALENDAR" {
		return &Problem{Path: "/", Reason: "not a VCALENDAR"}
	}
	v := &validator{tzids: map[string]bool{}}
	v.hasMethod = cal.Prop("METHOD") != nil
	return v.check(cal, "", "VCALENDAR")
}

func (v *validator) check(c *Component, parent, path string) error {
	rule, known := rules[c.Name]
	if known && rule.parents != nil && !contains(rule.parents, parent) {
		return &Problem{Path: path, Reason: c.Name + " cannot be inside " + parent}
	}
	if known {
		counts := make(map[string]int, len(c.Props))
		for i := range c.Props {
			counts[c.Props[i].Name]++
		}
		for _, name := range rule.required {
			if counts[name] != 1 {
				return &Problem{Path: path, Reason: "needs exactly one " + name}
			}
		}
		for _, name := range rule.once {
			if counts[name] > 1 {
				return &Problem{Path: path, Reason: "more than one " + name}
			}
		}
		for i := range c.Props {
			p := &c.Props[i]
			if f := propChecks[p.Name]; f != nil {
				if err := f(p); err != nil {
					return &Problem{Path: path, Reason: p.Name + ": " + strings.TrimPrefix(err.Error(), "ical: invalid value: ")}
				}
			}
			if p.Name == "STATUS" {
				if allowed, ok := statuses[c.Name]; ok && !contains(allowed, strings.ToUpper(p.Value)) {
					return &Problem{Path: path, Reason: "a STATUS this component cannot have"}
				}
			}
		}
		if rule.extra != nil {
			if err := rule.extra(v, c, path); err != nil {
				return err
			}
		}
	}
	index := map[string]int{}
	for _, ch := range c.Children {
		index[ch.Name]++
		chPath := path + "/" + ch.Name + "#" + strconv.Itoa(index[ch.Name])
		if !known {
			if _, k := rules[ch.Name]; k {
				return &Problem{Path: chPath, Reason: ch.Name + " cannot be inside " + c.Name}
			}
		}
		if err := v.check(ch, c.Name, chPath); err != nil {
			return err
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func utcDateTime(p *Property) error {
	if p.valueType("DATE-TIME") != "DATE-TIME" {
		return valueErr("must be a date-time")
	}
	dt, err := p.DateTime()
	if err != nil {
		return err
	}
	if !dt.UTC {
		return valueErr("must be in UTC")
	}
	return nil
}

func anyDateTime(p *Property) error { _, err := p.DateTime(); return err }

func checkRDate(p *Property) error {
	if p.valueType("DATE-TIME") != "PERIOD" {
		_, err := p.DateTimes()
		return err
	}
	tzid, hasTZ := p.Param("TZID")
	for _, s := range strings.Split(p.Value, ",") {
		per, err := ParsePeriod(s)
		if err != nil {
			return err
		}
		if hasTZ && (per.Start.UTC || tzid == "") {
			return valueErr("a TZID on a UTC period")
		}
	}
	return nil
}

func checkTrigger(p *Property) error {
	switch p.valueType("DURATION") {
	case "DURATION":
		_, err := ParseDuration(p.Value)
		return err
	case "DATE-TIME":
		dt, err := ParseDateTime(p.Value)
		if err != nil {
			return err
		}
		if !dt.UTC {
			return valueErr("an absolute trigger must be in UTC")
		}
		return nil
	}
	return valueErr("a trigger is a duration or a date-time")
}

func intRange(lo, hi int) func(p *Property) error {
	return func(p *Property) error {
		n, err := ParseInteger(p.Value)
		if err != nil {
			return err
		}
		if n < lo || n > hi {
			return valueErr("out of range %d to %d", lo, hi)
		}
		return nil
	}
}

func oneOf(values ...string) func(p *Property) error {
	return func(p *Property) error {
		if !contains(values, strings.ToUpper(p.Value)) {
			return valueErr("not one of %s", strings.Join(values, ", "))
		}
		return nil
	}
}

func checkGeo(p *Property) error {
	lat, lon, ok := strings.Cut(p.Value, ";")
	if !ok {
		return valueErr("GEO is latitude;longitude")
	}
	a, err1 := strconv.ParseFloat(lat, 64)
	b, err2 := strconv.ParseFloat(lon, 64)
	if err1 != nil || err2 != nil || len(lat) > 32 || len(lon) > 32 || !(a >= -90 && a <= 90) || !(b >= -180 && b <= 180) {
		return valueErr("GEO out of range")
	}
	return nil
}

func checkUID(p *Property) error {
	if p.Value == "" || len(p.Value) > MaxUIDBytes {
		return valueErr("a UID is 1 to %d bytes", MaxUIDBytes)
	}
	return nil
}

func checkFreeBusyValue(p *Property) error {
	for _, s := range strings.Split(p.Value, ",") {
		per, err := ParsePeriod(s)
		if err != nil {
			return err
		}
		if !per.Start.UTC || !per.HasDuration && !per.End.UTC {
			return valueErr("a free/busy period must be in UTC")
		}
	}
	return nil
}

// dt reads a property the generic checks have already read; ok is false when c has none.
func dt(c *Component, name string) (DateTime, bool) {
	p := c.Prop(name)
	if p == nil {
		return DateTime{}, false
	}
	d, err := p.DateTime()
	return d, err == nil
}

func checkCalendar(v *validator, c *Component, path string) error {
	if c.Prop("VERSION").Value != "2.0" {
		return &Problem{Path: path, Reason: "VERSION must be 2.0"}
	}
	if p := c.Prop("CALSCALE"); p != nil && !strings.EqualFold(p.Value, "GREGORIAN") {
		return &Problem{Path: path, Reason: "only CALSCALE:GREGORIAN is supported"}
	}
	if p := c.Prop("METHOD"); p != nil && !validName(p.Value) {
		return &Problem{Path: path, Reason: "METHOD is not a name"}
	}
	if len(c.Children) == 0 {
		return &Problem{Path: path, Reason: "a calendar without components"}
	}
	return nil
}

// checkEnd checks an end (DTEND, DUE) against DTSTART: the same value type and not before it.
func checkEnd(c *Component, path, endName string) error {
	start, hasStart := dt(c, "DTSTART")
	end, hasEnd := dt(c, endName)
	if !hasStart || !hasEnd {
		return nil
	}
	if start.DateOnly != end.DateOnly {
		return &Problem{Path: path, Reason: endName + " and DTSTART are not both dates or both date-times"}
	}
	if cmp, ok := start.Compare(end); ok && cmp > 0 {
		return &Problem{Path: path, Reason: endName + " before DTSTART"}
	}
	return nil
}

// checkSpan applies the rules of VEVENT and VTODO to DTSTART, the end, DURATION and RRULE.
func checkSpan(c *Component, path, endName string) error {
	if c.Prop(endName) != nil && c.Prop("DURATION") != nil {
		return &Problem{Path: path, Reason: endName + " and DURATION together"}
	}
	if err := checkEnd(c, path, endName); err != nil {
		return err
	}
	start, hasStart := dt(c, "DTSTART")
	if p := c.Prop("DURATION"); p != nil {
		if !hasStart {
			return &Problem{Path: path, Reason: "DURATION without DTSTART"}
		}
		if d, err := ParseDuration(p.Value); err == nil && start.DateOnly && !d.onlyDays() {
			return &Problem{Path: path, Reason: "a DURATION of hours after a DTSTART date"}
		}
	}
	return checkUntil(c, path, start, hasStart)
}

func checkUntil(c *Component, path string, start DateTime, hasStart bool) error {
	p := c.Prop("RRULE")
	if p == nil {
		return nil
	}
	if !hasStart {
		return &Problem{Path: path, Reason: "RRULE without DTSTART"}
	}
	r, err := ParseRecur(p.Value)
	if err == nil && r.Until != nil && r.Until.DateOnly != start.DateOnly {
		return &Problem{Path: path, Reason: "RRULE's UNTIL and DTSTART are not both dates or both date-times"}
	}
	return nil
}

func checkEvent(v *validator, c *Component, path string) error {
	if c.Prop("DTSTART") == nil && !v.hasMethod {
		return &Problem{Path: path, Reason: "needs DTSTART"}
	}
	return checkSpan(c, path, "DTEND")
}

func checkTodo(v *validator, c *Component, path string) error { return checkSpan(c, path, "DUE") }

func checkJournal(v *validator, c *Component, path string) error {
	start, hasStart := dt(c, "DTSTART")
	return checkUntil(c, path, start, hasStart)
}

func checkFreeBusy(v *validator, c *Component, path string) error {
	for _, name := range []string{"DTSTART", "DTEND"} {
		if d, ok := dt(c, name); ok && !d.UTC {
			return &Problem{Path: path, Reason: name + " must be in UTC"}
		}
	}
	return checkEnd(c, path, "DTEND")
}

func checkTimezone(v *validator, c *Component, path string) error {
	tzid := c.Prop("TZID").Value
	if tzid == "" {
		return &Problem{Path: path, Reason: "an empty TZID"}
	}
	if v.tzids[tzid] {
		return &Problem{Path: path, Reason: "a second VTIMEZONE with the same TZID"}
	}
	v.tzids[tzid] = true
	if len(c.ChildrenNamed("STANDARD")) == 0 && len(c.ChildrenNamed("DAYLIGHT")) == 0 {
		return &Problem{Path: path, Reason: "a VTIMEZONE without STANDARD or DAYLIGHT"}
	}
	return nil
}

func checkObservance(v *validator, c *Component, path string) error {
	start, ok := dt(c, "DTSTART")
	if !ok || start.DateOnly || start.UTC || start.TZID != "" {
		return &Problem{Path: path, Reason: "DTSTART must be a local date-time"}
	}
	return checkUntil(c, path, start, true)
}

func checkAlarm(v *validator, c *Component, path string) error {
	if (c.Prop("DURATION") == nil) != (c.Prop("REPEAT") == nil) {
		return &Problem{Path: path, Reason: "DURATION and REPEAT go together"}
	}
	need := func(name string) error {
		if c.Prop(name) == nil {
			return &Problem{Path: path, Reason: fmt.Sprintf("an alarm of this ACTION needs %s", name)}
		}
		return nil
	}
	switch strings.ToUpper(c.Prop("ACTION").Value) {
	case "DISPLAY":
		return need("DESCRIPTION")
	case "EMAIL":
		for _, name := range []string{"DESCRIPTION", "SUMMARY", "ATTENDEE"} {
			if err := need(name); err != nil {
				return err
			}
		}
	case "AUDIO":
		if len(c.PropsNamed("ATTACH")) > 1 {
			return &Problem{Path: path, Reason: "more than one ATTACH in an AUDIO alarm"}
		}
	}
	return nil
}
