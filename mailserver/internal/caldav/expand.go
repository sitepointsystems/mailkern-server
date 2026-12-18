package caldav

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The calendar data of a REPORT with CALDAV:expand or CALDAV:limit-recurrence-set (RFC 4791 sections 9.6.5 and
// 9.6.6; M7.4, #459).

const (
	// maxExpandInstances is the most instances one object's expanded data may hold.
	maxExpandInstances = 5000
	// maxExpandBytes is about the largest one object's expanded data may be (the sum of its values).
	maxExpandBytes = 8 << 20
)

// errExpandLimit is an expansion beyond maxExpandInstances or maxExpandBytes.
var errExpandLimit = errors.New("caldav: the expansion is too large")

// expandData is the object with each recurrence expanded into the instances that overlap tr: every instance a
// component of its own with RECURRENCE-ID, no RRULE, RDATE, EXDATE or EXRULE, no VTIMEZONE, and every date-time
// in UTC. A date stays a date; a time whose zone does not resolve (or floating without a zone) stays as written.
// Instances are in order of their start.
func expandData(data []byte, comp string, tr *timeRange, floating *time.Location) ([]byte, error) {
	cal, err := ical.Parse(data)
	if err != nil {
		return nil, err
	}
	z := ical.NewZones(cal, floating)
	out := &ical.Component{Name: cal.Name, Props: cal.Props}
	for _, c := range cal.Children {
		if c.Name != "VTIMEZONE" && c.Name != comp {
			out.Children = append(out.Children, c)
		}
	}
	type item struct {
		from int64
		c    *ical.Component
	}
	var items []item
	size := 0
	var limit error
	err = ical.Expand(cal, comp, ical.ExpandOptions{Zones: z, From: tr.start, To: tr.end}, func(in ical.Instance) bool {
		if !instanceSpan(in).overlaps(tr.start, tr.end) {
			return true
		}
		c := instanceComponent(in, z)
		size += componentSize(c)
		if len(items) >= maxExpandInstances || size > maxExpandBytes {
			limit = errExpandLimit
			return false
		}
		items = append(items, item{in.From, c})
		return true
	})
	switch {
	case limit != nil:
		return nil, limit
	case err != nil:
		return nil, errExpandLimit
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].from < items[j].from })
	for _, it := range items {
		out.Children = append(out.Children, it.c)
	}
	return out.Encode()
}

// limitRecurrenceSet is the object with only the overrides that bear on tr: the master stays, an override stays
// when its own time or the time it replaces overlaps tr, and a THISANDFUTURE override when it begins before tr
// ends. The object is given back as it was stored when nothing is left out.
func limitRecurrenceSet(data []byte, comp string, tr *timeRange, floating *time.Location) ([]byte, error) {
	cal, err := ical.Parse(data)
	if err != nil {
		return nil, err
	}
	z := ical.NewZones(cal, floating)
	keep := map[*ical.Component]bool{}
	_ = ical.Expand(cal, comp, ical.ExpandOptions{Zones: z, From: tr.start, To: tr.end}, func(in ical.Instance) bool {
		if !in.Override {
			return false // the overrides come first; the master's instances are not needed
		}
		length := in.To - in.From
		rid, exact := z.Instant(in.RecurrenceID)
		was := span{Start: rid, End: add(rid, length)}
		if !exact {
			was = span{Start: add(rid, -widen), End: add(add(rid, length), widen+1)}
		}
		rp := in.Comp.Prop("RECURRENCE-ID")
		r, _ := rp.Param("RANGE")
		if instanceSpan(in).overlaps(tr.start, tr.end) || was.overlaps(tr.start, tr.end) ||
			strings.EqualFold(r, "THISANDFUTURE") && was.Start < tr.end {
			keep[in.Comp] = true
		}
		return true
	})
	removed := false
	out := &ical.Component{Name: cal.Name, Props: cal.Props}
	for _, c := range cal.Children {
		if c.Name == comp && c.Prop("RECURRENCE-ID") != nil && !keep[c] {
			removed = true
			continue
		}
		out.Children = append(out.Children, c)
	}
	if !removed {
		return data, nil
	}
	return out.Encode()
}

// instanceComponent writes one instance as a component of its own (RFC 4791 section 9.6.5).
func instanceComponent(in ical.Instance, z *ical.Zones) *ical.Component {
	src := in.Comp
	c := &ical.Component{Name: src.Name}
	hadRID := false
	for i := range src.Props {
		p := &src.Props[i]
		switch p.Name {
		case "RRULE", "RDATE", "EXDATE", "EXRULE":
			continue
		case "DTSTART":
			if in.HasStart {
				c.Props = append(c.Props, timeProp(p, in.Start, in.From, in.Exact))
				continue
			}
		case "DTEND", "DUE":
			if in.HasStart && in.HasEnd {
				c.Props = append(c.Props, endProp(p, in))
				continue
			}
		case "RECURRENCE-ID":
			hadRID = true
			if in.Recurring {
				c.Props = append(c.Props, ridProp(p, in.RecurrenceID, z))
				continue
			}
		}
		c.Props = append(c.Props, utcProp(p, z))
	}
	if in.Recurring && !hadRID {
		c.Props = append(c.Props, ridProp(nil, in.RecurrenceID, z))
	}
	for _, ch := range src.Children {
		c.Children = append(c.Children, utcComponent(ch, z))
	}
	return c
}

// utcComponent is c with its date-times in UTC where they resolve.
func utcComponent(c *ical.Component, z *ical.Zones) *ical.Component {
	out := &ical.Component{Name: c.Name}
	for i := range c.Props {
		out.Props = append(out.Props, utcProp(&c.Props[i], z))
	}
	for _, ch := range c.Children {
		out.Children = append(out.Children, utcComponent(ch, z))
	}
	return out
}

// withoutParams is p's parameters without those named.
func withoutParams(p *ical.Property, names ...string) []ical.Param {
	if p == nil {
		return nil
	}
	var out []ical.Param
	for _, prm := range p.Params {
		drop := false
		for _, n := range names {
			drop = drop || prm.Name == n
		}
		if !drop {
			out = append(out, prm)
		}
	}
	return out
}

// timeProp is a DTSTART-like property at dt (the instant t): a date as a date, an exact time in UTC, any other
// as written with its parameters.
func timeProp(p *ical.Property, dt ical.DateTime, t int64, exact bool) ical.Property {
	switch {
	case dt.DateOnly:
		return ical.Property{Name: p.Name, Params: append(withoutParams(p, "TZID", "VALUE"), ical.Param{Name: "VALUE", Values: []string{"DATE"}}), Value: dt.String()}
	case exact:
		return ical.Property{Name: p.Name, Params: withoutParams(p, "TZID", "VALUE"), Value: ical.FromUnix(t).String()}
	}
	return ical.Property{Name: p.Name, Params: withoutParams(p, "VALUE"), Value: dt.String()}
}

// endProp is the DTEND or DUE of an instance.
func endProp(p *ical.Property, in ical.Instance) ical.Property {
	if in.Start.DateOnly {
		days := (in.To - in.From + day/2) / day
		return timeProp(p, in.Start.Shift(days*day), 0, false)
	}
	end := in.Start.Shift(in.To - in.From)
	if !in.Exact {
		// The end in the start's form; a TZID of the end that differs is the start's now.
		q := *p
		q.Params = withoutParams(p, "TZID")
		if in.Start.TZID != "" {
			q.Params = append(q.Params, ical.Param{Name: "TZID", Values: []string{in.Start.TZID}})
		}
		return timeProp(&q, end, 0, false)
	}
	return timeProp(p, end, in.To, true)
}

// ridProp is the RECURRENCE-ID of an instance, without RANGE.
func ridProp(p *ical.Property, rid ical.DateTime, z *ical.Zones) ical.Property {
	q := ical.Property{Name: "RECURRENCE-ID", Params: withoutParams(p, "RANGE")}
	if rid.TZID != "" && p == nil {
		q.Params = append(q.Params, ical.Param{Name: "TZID", Values: []string{rid.TZID}})
	}
	t, exact := z.Instant(rid)
	return timeProp(&q, rid, t, exact && !rid.DateOnly)
}

// utcProp is p with its date-times in UTC when it has a TZID that resolves; otherwise p as it is.
func utcProp(p *ical.Property, z *ical.Zones) ical.Property {
	if _, ok := p.Param("TZID"); !ok {
		return *p
	}
	dts, err := p.DateTimes()
	if err != nil {
		return *p
	}
	vals := make([]string, len(dts))
	for i, dt := range dts {
		t, exact := z.Instant(dt)
		if !exact {
			return *p
		}
		vals[i] = ical.FromUnix(t).String()
	}
	return ical.Property{Name: p.Name, Params: withoutParams(p, "TZID", "VALUE"), Value: strings.Join(vals, ",")}
}

// componentSize is about the bytes a component takes written out.
func componentSize(c *ical.Component) int {
	n := 2*len(c.Name) + 20
	for _, p := range c.Props {
		n += len(p.Name) + len(p.Value) + 3
		for _, prm := range p.Params {
			n += len(prm.Name) + 2
			for _, v := range prm.Values {
				n += len(v) + 3
			}
		}
	}
	for _, ch := range c.Children {
		n += componentSize(ch)
	}
	return n
}
