// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jscalendar

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// native are the Event properties that map to iCalendar properties of their own; any other is kept in a JSPROP.
var native = map[string]bool{
	"@type": true, "version": true, "uid": true, "prodId": true, "created": true, "updated": true, "sequence": true,
	"title": true, "description": true, "start": true, "timeZone": true, "showWithoutTime": true, "duration": true,
	"endTimeZone": true, "status": true, "freeBusyStatus": true, "privacy": true, "priority": true, "color": true,
	"keywords": true, "locations": true, "participants": true, "organizerCalendarAddress": true, "alerts": true,
	"recurrenceRule": true, "recurrenceOverrides": true, "recurrenceId": true, "recurrenceIdTimeZone": true,
}

// recurrenceKeys are the properties a recurrence override never holds.
var recurrenceKeys = []string{"@type", "version", "uid", "prodId", "recurrenceRule", "recurrenceOverrides", "recurrenceId", "recurrenceIdTimeZone"}

// reader reads one calendar object.
type reader struct {
	cal   *ical.Component
	zones *ical.Zones
}

// FromICal reads the event of a calendar object (a VCALENDAR with the VEVENTs of one UID) as a JSCalendar Event.
func FromICal(cal *ical.Component) (map[string]any, error) {
	if cal == nil || cal.Name != "VCALENDAR" {
		return nil, errors.New("jscalendar: not a VCALENDAR")
	}
	var master *ical.Component
	var overrides []*ical.Component
	for _, c := range cal.ChildrenNamed("VEVENT") {
		switch {
		case c.Prop("RECURRENCE-ID") != nil:
			overrides = append(overrides, c)
		case master == nil:
			master = c
		}
	}
	r := &reader{cal: cal, zones: ical.NewZones(cal, nil)}
	if master == nil {
		if len(overrides) == 0 {
			return nil, errors.New("jscalendar: the object holds no event")
		}
		// an invitation to single instances: the first one stands for the object
		o := overrides[0]
		ev := r.event(o, true)
		if dt, err := o.Prop("RECURRENCE-ID").DateTime(); err == nil {
			local, tz, _ := r.when(dt)
			ev["recurrenceId"] = local
			if tz != "" {
				ev["recurrenceIdTimeZone"] = tz
			}
		}
		r.top(ev)
		return ev, nil
	}
	ev := r.event(master, true)
	r.top(ev)
	ro := map[string]any{}
	for _, p := range master.PropsNamed("RDATE") {
		for _, dt := range rdates(p) {
			ro[r.key(dt, ev)] = map[string]any{}
		}
	}
	for _, p := range master.PropsNamed("EXDATE") {
		dts, err := p.DateTimes()
		if err != nil {
			continue
		}
		for _, dt := range dts {
			ro[r.key(dt, ev)] = map[string]any{"excluded": true}
		}
	}
	for _, o := range overrides {
		dt, err := o.Prop("RECURRENCE-ID").DateTime()
		if err != nil {
			continue
		}
		key := r.key(dt, ev)
		if ex, _ := ro[key].(map[string]any); ex != nil && ex["excluded"] == true {
			continue // excluded and overridden: excluded wins, as RFC 5545 has it
		}
		base, _ := Instance(ev, key)
		ro[key] = Diff(base, r.event(o, false), recurrenceKeys...)
	}
	if len(ro) > 0 {
		ev["recurrenceOverrides"] = ro
	}
	return ev, nil
}

// Instance is the event at one of its recurrence ids (a key of recurrenceOverrides): the base event without its
// recurrence, starting then, with the override's patch applied. ok is false when the instance is excluded or the
// patch does not apply.
func Instance(ev map[string]any, key string) (map[string]any, bool) {
	inst := Clone(ev)
	for _, k := range []string{"recurrenceRule", "recurrenceOverrides", "recurrenceId", "recurrenceIdTimeZone"} {
		delete(inst, k)
	}
	inst["start"] = key
	ro, _ := ev["recurrenceOverrides"].(map[string]any)
	patch, _ := ro[key].(map[string]any)
	if patch == nil {
		return inst, true
	}
	if patch["excluded"] == true {
		return nil, false
	}
	if ApplyPatch(inst, Clone(patch)) != nil {
		return nil, false
	}
	return inst, true
}

// InstanceKey is the key in recurrenceOverrides of an instance with the RECURRENCE-ID rid: its date and time in the
// event's time zone.
func InstanceKey(cal *ical.Component, ev map[string]any, rid ical.DateTime) string {
	r := &reader{cal: cal, zones: ical.NewZones(cal, nil)}
	return r.key(rid, ev)
}

// rdates are the start times of an RDATE property.
func rdates(p *ical.Property) []ical.DateTime {
	if v, _ := p.Param("VALUE"); strings.EqualFold(v, "PERIOD") {
		tzid, hasTZ := p.Param("TZID")
		var out []ical.DateTime
		for _, s := range strings.Split(p.Value, ",") {
			per, err := ical.ParsePeriod(s)
			if err != nil {
				return nil
			}
			if hasTZ && !per.Start.UTC {
				per.Start.TZID = tzid
			}
			out = append(out, per.Start)
		}
		return out
	}
	dts, _ := p.DateTimes()
	return dts
}

// top sets the properties of the object as a whole.
func (r *reader) top(ev map[string]any) {
	ev["version"] = "2.0"
	if p := r.cal.Prop("PRODID"); p != nil {
		ev["prodId"] = ical.UnescapeText(p.Value)
	}
}

// when reads a date-time as a LocalDateTime and its TimeZoneId ("" for a floating one).
func (r *reader) when(dt ical.DateTime) (local, tz string, dateOnly bool) {
	switch {
	case dt.DateOnly:
		return LocalString(dt), "", true
	case dt.UTC:
		return LocalString(dt), "Etc/UTC", false
	case dt.TZID != "":
		if loc := ical.IANALocation(dt.TZID); loc != nil {
			name := loc.String()
			if name == "UTC" {
				name = "Etc/UTC"
			}
			return LocalString(dt), name, false
		}
		if r.zones.Location(dt.TZID) != nil {
			t, _ := r.zones.Instant(dt)
			return LocalString(ical.FromUnix(t)), "Etc/UTC", false
		}
	}
	return LocalString(dt), "", false
}

// instant is the Unix second of a date-time, its wall time read as UTC when it has no zone.
func (r *reader) instant(dt ical.DateTime) int64 {
	t, _ := r.zones.Instant(dt)
	return t
}

// key is a RECURRENCE-ID, RDATE or EXDATE as a key of recurrenceOverrides: in the event's time zone.
func (r *reader) key(dt ical.DateTime, ev map[string]any) string {
	tz, _ := ev["timeZone"].(string)
	if ev["showWithoutTime"] == true {
		return LocalString(ical.DateTime{Year: dt.Year, Month: dt.Month, Day: dt.Day})
	}
	if dt.DateOnly || tz == "" || !dt.UTC && dt.TZID == "" {
		return LocalString(dt)
	}
	loc := ZoneLocation(tz)
	if loc == nil {
		return LocalString(dt)
	}
	u := time.Unix(r.instant(dt), 0).In(loc)
	return u.Format("2006-01-02T15:04:05")
}

// event reads one VEVENT; recurrence is false for an override, whose RRULE is not its own.
func (r *reader) event(c *ical.Component, recurrence bool) map[string]any {
	ev := map[string]any{"@type": "Event"}
	text := func(name, key string) {
		if p := c.Prop(name); p != nil {
			ev[key] = ical.UnescapeText(p.Value)
		}
	}
	text("UID", "uid")
	text("SUMMARY", "title")
	text("DESCRIPTION", "description")
	text("COLOR", "color")

	var start ical.DateTime
	hasStart := false
	if p := c.Prop("DTSTART"); p != nil {
		if dt, err := p.DateTime(); err == nil {
			start, hasStart = dt, true
			local, tz, dateOnly := r.when(dt)
			ev["start"] = local
			if tz != "" {
				ev["timeZone"] = tz
			}
			if dateOnly {
				ev["showWithoutTime"] = true
			}
		}
	}
	if hasStart {
		r.duration(c, start, ev)
	}

	if p := c.Prop("STATUS"); p != nil {
		ev["status"] = strings.ToLower(p.Value)
	}
	if p := c.Prop("TRANSP"); p != nil {
		switch strings.ToUpper(p.Value) {
		case "TRANSPARENT":
			ev["freeBusyStatus"] = "free"
		case "OPAQUE":
			ev["freeBusyStatus"] = "busy"
		}
	}
	if p := c.Prop("CLASS"); p != nil {
		if v, ok := map[string]string{"PUBLIC": "public", "PRIVATE": "private", "CONFIDENTIAL": "secret"}[strings.ToUpper(p.Value)]; ok {
			ev["privacy"] = v
		}
	}
	for _, x := range []struct{ name, key string }{{"PRIORITY", "priority"}, {"SEQUENCE", "sequence"}} {
		if p := c.Prop(x.name); p != nil {
			if n, err := strconv.Atoi(strings.TrimSpace(p.Value)); err == nil && n >= 0 {
				ev[x.key] = n
			}
		}
	}
	utc := func(name string) (string, bool) {
		if p := c.Prop(name); p != nil {
			if dt, err := p.DateTime(); err == nil && !dt.DateOnly {
				return UTCString(wallUnix(dt)), true
			}
		}
		return "", false
	}
	if v, ok := utc("CREATED"); ok {
		ev["created"] = v
	}
	if v, ok := utc("LAST-MODIFIED"); ok {
		ev["updated"] = v
	} else if v, ok := utc("DTSTAMP"); ok {
		ev["updated"] = v
	}
	if cats := c.PropsNamed("CATEGORIES"); len(cats) > 0 {
		kw := map[string]any{}
		for _, p := range cats {
			for _, s := range ical.SplitText(p.Value) {
				if s = ical.UnescapeText(s); s != "" {
					kw[s] = true
				}
			}
		}
		if len(kw) > 0 {
			ev["keywords"] = kw
		}
	}
	r.locations(c, ev)
	r.participants(c, ev)
	r.alerts(c, ev)
	if recurrence {
		if p := c.Prop("RRULE"); p != nil {
			if rule, err := ical.ParseRecur(p.Value); err == nil {
				ev["recurrenceRule"] = r.rule(rule, ev)
			}
		}
	}
	// what JSCalendar has and iCalendar does not
	for _, p := range c.PropsNamed("JSPROP") {
		ptr, ok := p.Param("JSPTR")
		if !ok {
			continue
		}
		parts, ok := pointer(ptr)
		if !ok || len(parts) != 1 || native[parts[0]] || parts[0] == "" {
			continue
		}
		if v, ok := decodeValue(ical.UnescapeText(p.Value)); ok && v != nil {
			ev[parts[0]] = v
		}
	}
	return ev
}

// decodeValue reads a JSON value with its numbers as written, at most MaxDepth deep.
func decodeValue(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() || depth(v) > MaxDepth {
		return nil, false
	}
	return v, true
}

// duration reads DTEND or DURATION into duration (and endTimeZone).
func (r *reader) duration(c *ical.Component, start ical.DateTime, ev map[string]any) {
	var d span
	if p := c.Prop("DTEND"); p != nil {
		end, err := p.DateTime()
		if err != nil {
			return
		}
		_, startTZ, _ := r.when(start)
		_, endTZ, _ := r.when(end)
		switch {
		case start.DateOnly || end.DateOnly:
			if diff := wallUnix(end) - wallUnix(start); diff > 0 {
				d.days = diff / 86400
			}
		case startTZ == endTZ || startTZ == "" || endTZ == "":
			// in one zone (or floating): the difference of the wall times, in days and the rest
			if diff := wallUnix(end) - wallUnix(start); diff > 0 {
				d.days, d.seconds = diff/86400, diff%86400
				if start.TZID != "" && end.TZID != "" && start.TZID != end.TZID || start.UTC != end.UTC {
					// the same zone written two ways: the exact difference
					d = span{seconds: max(r.instant(end)-r.instant(start), 0)}
				}
			}
		default:
			ev["endTimeZone"] = endTZ
			d.seconds = max(r.instant(end)-r.instant(start), 0)
		}
	} else if p := c.Prop("DURATION"); p != nil {
		dur, err := ical.ParseDuration(p.Value)
		if err != nil || dur.Negative {
			return
		}
		d = spanOf(dur)
	} else if start.DateOnly {
		d.days = 1
	}
	if d.days != 0 || d.seconds != 0 {
		ev["duration"] = d.String()
	}
}

// locations reads LOCATION and GEO, or the locations kept whole in a JSPROP when they agree with LOCATION.
func (r *reader) locations(c *ical.Component, ev map[string]any) {
	lp, geo := c.Prop("LOCATION"), c.Prop("GEO")
	name := ""
	if lp != nil {
		name = ical.UnescapeText(lp.Value)
	}
	for _, p := range c.PropsNamed("JSPROP") {
		if ptr, _ := p.Param("JSPTR"); ptr != "locations" {
			continue
		}
		v, ok := decodeValue(ical.UnescapeText(p.Value))
		m, _ := v.(map[string]any)
		if !ok || len(m) == 0 {
			break
		}
		for _, e := range m {
			if loc, _ := e.(map[string]any); loc != nil && (lp == nil || loc["name"] == name) {
				ev["locations"] = m
				return
			}
		}
		break
	}
	if lp == nil && geo == nil {
		return
	}
	id := "1"
	loc := map[string]any{"@type": "Location"}
	if lp != nil {
		if v, ok := lp.Param("X-JMAP-ID"); ok && ValidID(v) {
			id = v
		}
		if name != "" {
			loc["name"] = name
		}
	}
	if geo != nil {
		if lat, lon, ok := strings.Cut(geo.Value, ";"); ok {
			if _, e1 := strconv.ParseFloat(lat, 64); e1 == nil {
				if _, e2 := strconv.ParseFloat(lon, 64); e2 == nil {
					loc["coordinates"] = "geo:" + lat + "," + lon
				}
			}
		}
	}
	if len(loc) > 1 {
		ev["locations"] = map[string]any{id: loc}
	}
}

// ParticipantID is the id of a participant read from iCalendar: made from its address, so it stays the same.
func ParticipantID(address string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(address))))
	return "p" + hex.EncodeToString(sum[:10])
}

func sameAddress(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// mailtoAddress is the email address of a mailto: URI, or "".
func mailtoAddress(uri string) string {
	if len(uri) > 7 && strings.EqualFold(uri[:7], "mailto:") {
		if a := uri[7:]; strings.Contains(a, "@") && controlFree(a, false) {
			return a
		}
	}
	return ""
}

func paramMap(p *ical.Property, name string) map[string]any {
	for _, prm := range p.Params {
		if prm.Name == name {
			m := map[string]any{}
			for _, v := range prm.Values {
				if v != "" {
					m[v] = true
				}
			}
			if len(m) > 0 {
				return m
			}
		}
	}
	return nil
}

// participants reads ORGANIZER and ATTENDEE.
func (r *reader) participants(c *ical.Component, ev map[string]any) {
	org := c.Prop("ORGANIZER")
	if org != nil && org.Value != "" {
		ev["organizerCalendarAddress"] = org.Value
	}
	parts := map[string]any{}
	id := func(p *ical.Property) string {
		if v, ok := p.Param("X-JMAP-ID"); ok && ValidID(v) {
			if _, taken := parts[v]; !taken {
				return v
			}
		}
		return ParticipantID(p.Value)
	}
	common := func(p *ical.Property, out map[string]any) {
		out["@type"] = "Participant"
		out["calendarAddress"] = p.Value
		if v, ok := p.Param("CN"); ok && v != "" {
			out["name"] = v
		}
		if v, ok := p.Param("EMAIL"); ok && v != "" {
			out["email"] = v
		} else if a := mailtoAddress(p.Value); a != "" {
			out["email"] = a
		}
		if v, ok := p.Param("SENT-BY"); ok {
			if a := mailtoAddress(v); a != "" {
				out["sentBy"] = a
			}
		}
	}
	orgSeen := false
	for _, a := range c.PropsNamed("ATTENDEE") {
		if a.Value == "" {
			continue
		}
		p := map[string]any{}
		common(a, p)
		if v, ok := a.Param("CUTYPE"); ok {
			switch k := strings.ToLower(v); k {
			case "unknown":
			case "room":
				p["kind"] = "location"
			default:
				p["kind"] = k
			}
		}
		if v, ok := a.Param("ROLE"); ok {
			switch strings.ToUpper(v) {
			case "CHAIR":
				p["role"] = "chair"
			case "OPT-PARTICIPANT":
				p["role"] = "optional"
			case "NON-PARTICIPANT":
				p["role"] = "informational"
			case "REQ-PARTICIPANT":
			default:
				p["role"] = strings.ToLower(v)
			}
		}
		p["participationStatus"] = "needs-action"
		if v, ok := a.Param("PARTSTAT"); ok && v != "" {
			p["participationStatus"] = strings.ToLower(v)
		}
		if v, ok := a.Param("RSVP"); ok && strings.EqualFold(v, "TRUE") {
			p["expectReply"] = true
		}
		for _, x := range []struct{ param, key string }{{"DELEGATED-TO", "delegatedTo"}, {"DELEGATED-FROM", "delegatedFrom"}, {"MEMBER", "memberOf"}} {
			if m := paramMap(a, x.param); m != nil {
				p[x.key] = m
			}
		}
		if org != nil && sameAddress(org.Value, a.Value) {
			p["isOwner"] = true
			orgSeen = true
			if _, named := p["name"]; !named {
				if v, ok := org.Param("CN"); ok && v != "" {
					p["name"] = v
				}
			}
		}
		parts[id(a)] = p
	}
	if org != nil && org.Value != "" && !orgSeen {
		p := map[string]any{"isOwner": true}
		common(org, p)
		parts[id(org)] = p
	}
	if len(parts) > 0 {
		ev["participants"] = parts
	}
}

// AlertID is the id of the alarm at index i (from 0) of a VEVENT: its UID, else X-WR-ALARMUID, else from the index.
func AlertID(a *ical.Component, i int) string {
	for _, name := range []string{"UID", "X-WR-ALARMUID"} {
		if p := a.Prop(name); p != nil && ValidID(p.Value) {
			return p.Value
		}
	}
	return "alert" + strconv.Itoa(i+1)
}

// alerts reads the VALARMs.
func (r *reader) alerts(c *ical.Component, ev map[string]any) {
	alerts := map[string]any{}
	for i, a := range c.ChildrenNamed("VALARM") {
		tp := a.Prop("TRIGGER")
		if tp == nil {
			continue
		}
		alert := map[string]any{"@type": "Alert"}
		if v, _ := tp.Param("VALUE"); strings.EqualFold(v, "DATE-TIME") {
			dt, err := tp.DateTime()
			if err != nil || !dt.UTC {
				continue
			}
			alert["trigger"] = map[string]any{"@type": "AbsoluteTrigger", "when": UTCString(wallUnix(dt))}
		} else {
			d, err := ical.ParseDuration(tp.Value)
			if err != nil {
				continue
			}
			trig := map[string]any{"@type": "OffsetTrigger", "offset": spanOf(d).String()}
			if v, _ := tp.Param("RELATED"); strings.EqualFold(v, "END") {
				trig["relativeTo"] = "end"
			}
			alert["trigger"] = trig
		}
		if p := a.Prop("ACTION"); p != nil && strings.EqualFold(p.Value, "EMAIL") {
			alert["action"] = "email"
		}
		if p := a.Prop("ACKNOWLEDGED"); p != nil {
			if dt, err := p.DateTime(); err == nil && !dt.DateOnly {
				alert["acknowledged"] = UTCString(wallUnix(dt))
			}
		}
		for _, p := range a.PropsNamed("RELATED-TO") {
			if v, _ := p.Param("RELTYPE"); strings.EqualFold(v, "SNOOZE") && ValidID(p.Value) {
				rel, _ := alert["relatedTo"].(map[string]any)
				if rel == nil {
					rel = map[string]any{}
					alert["relatedTo"] = rel
				}
				rel[p.Value] = map[string]any{"@type": "Relation", "relation": map[string]any{"snooze": true}}
			}
		}
		id := AlertID(a, i)
		if _, dup := alerts[id]; dup {
			id = "alert" + strconv.Itoa(i+1)
		}
		alerts[id] = alert
	}
	if len(alerts) > 0 {
		ev["alerts"] = alerts
	}
}

// rule reads an RRULE as a RecurrenceRule; UNTIL in the event's time zone.
func (r *reader) rule(rule ical.Recur, ev map[string]any) map[string]any {
	out := map[string]any{"@type": "RecurrenceRule", "frequency": strings.ToLower(rule.Freq)}
	if rule.Interval > 1 {
		out["interval"] = rule.Interval
	}
	if rule.Count > 0 {
		out["count"] = rule.Count
	}
	if rule.Until != nil {
		u := *rule.Until
		tz, _ := ev["timeZone"].(string)
		if loc := ZoneLocation(tz); u.UTC && loc != nil {
			out["until"] = time.Unix(wallUnix(u), 0).In(loc).Format("2006-01-02T15:04:05")
		} else {
			out["until"] = LocalString(u)
		}
	}
	if rule.WKST != "" {
		out["firstDayOfWeek"] = strings.ToLower(rule.WKST)
	}
	if rule.ByDay != nil {
		days := []any{}
		for _, d := range rule.ByDay {
			nd := map[string]any{"@type": "NDay", "day": strings.ToLower(d.Day)}
			if d.N != 0 {
				nd["nthOfPeriod"] = d.N
			}
			days = append(days, nd)
		}
		out["byDay"] = days
	}
	ints := func(key string, v []int) {
		if v != nil {
			out[key] = slices.Clone(v)
		}
	}
	ints("byMonthDay", rule.ByMonthDay)
	ints("byYearDay", rule.ByYearDay)
	ints("byWeekNo", rule.ByWeekNo)
	ints("byHour", rule.ByHour)
	ints("byMinute", rule.ByMinute)
	ints("bySecond", rule.BySecond)
	ints("bySetPosition", rule.BySetPos)
	if rule.ByMonth != nil {
		months := []any{}
		for _, m := range rule.ByMonth {
			months = append(months, strconv.Itoa(m))
		}
		out["byMonth"] = months
	}
	return out
}
