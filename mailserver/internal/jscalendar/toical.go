// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jscalendar

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Options are the choices of one ToICal.
type Options struct {
	// Now is the DTSTAMP of an event that gives no updated.
	Now time.Time
	// Self is the account's calendar address (a mailto: URI): the recipient of an email alert.
	Self string
}

// mappedProps are the VEVENT properties ToICal writes from the Event; the others of the object it replaces are kept.
var mappedProps = map[string]bool{
	"UID": true, "DTSTAMP": true, "DTSTART": true, "DTEND": true, "DURATION": true, "SUMMARY": true, "DESCRIPTION": true,
	"STATUS": true, "TRANSP": true, "CLASS": true, "PRIORITY": true, "SEQUENCE": true, "CREATED": true,
	"LAST-MODIFIED": true, "COLOR": true, "CATEGORIES": true, "LOCATION": true, "GEO": true, "ORGANIZER": true,
	"ATTENDEE": true, "RRULE": true, "RDATE": true, "EXDATE": true, "RECURRENCE-ID": true, "JSPROP": true,
}

// mappedAlarmProps are the VALARM properties ToICal writes from an Alert.
var mappedAlarmProps = map[string]bool{
	"UID": true, "X-WR-ALARMUID": true, "ACTION": true, "TRIGGER": true, "ACKNOWLEDGED": true, "RELATED-TO": true,
	"DESCRIPTION": true, "SUMMARY": true, "ATTENDEE": true,
}

// mappedParams are the ATTENDEE and ORGANIZER parameters ToICal writes from a Participant.
var mappedParams = map[string]bool{
	"CN": true, "EMAIL": true, "CUTYPE": true, "ROLE": true, "PARTSTAT": true, "RSVP": true, "DELEGATED-TO": true,
	"DELEGATED-FROM": true, "MEMBER": true, "SENT-BY": true, "X-JMAP-ID": true,
}

// writer writes one Event.
type writer struct {
	opt Options
	// the event's start form: its zone ("" floating), whether it is a date
	tz       string
	dateOnly bool
}

// ToICal writes an Event as a VCALENDAR, keeping what old (the object it replaces, or nil) had that the Event does
// not show. The Event holds only JSCalendar properties: the JMAP ones (id, calendarIds, …) are removed first.
func ToICal(ev map[string]any, old *ical.Component, opt Options) (*ical.Component, error) {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	if t, ok := ev["@type"]; ok && t != "Event" {
		return nil, invalid("@type", "an event is of type Event")
	}
	if depth(ev) > MaxDepth+4 {
		return nil, invalid("", "nested too deep")
	}
	cal := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: ProdID}}}
	if v, ok := ev["prodId"]; ok && v != nil {
		s, ok := v.(string)
		if !ok || s == "" || len(s) > 1024 || !controlFree(s, false) {
			return nil, invalid("prodId", "a string without control characters")
		}
		cal.Props[1].Value = ical.EscapeText(s)
	}
	var oldMaster *ical.Component
	oldOverrides := map[string]*ical.Component{}
	if old != nil {
		for _, p := range old.Props {
			if p.Name != "VERSION" && p.Name != "PRODID" && p.Name != "METHOD" {
				cal.Props = append(cal.Props, p)
			}
		}
		for _, c := range old.Children {
			switch {
			case c.Name != "VEVENT":
				cal.Children = append(cal.Children, c)
			case c.Prop("RECURRENCE-ID") != nil:
				if dt, err := c.Prop("RECURRENCE-ID").DateTime(); err == nil {
					oldOverrides[LocalString(dt)] = c
				}
			case oldMaster == nil:
				oldMaster = c
			}
		}
	}
	w := &writer{opt: opt}

	if rid, ok := ev["recurrenceId"]; ok && rid != nil {
		// one instance of a recurrence: written with its RECURRENCE-ID, the other instances of old kept
		for _, k := range []string{"recurrenceRule", "recurrenceOverrides"} {
			if v, ok := ev[k]; ok && v != nil {
				return nil, invalid(k, "an instance (with recurrenceId) has no %s", k)
			}
		}
		key, ok := rid.(string)
		dt, ok2 := ParseLocal(key)
		if !ok || !ok2 {
			return nil, invalid("recurrenceId", "a LocalDateTime")
		}
		c, err := w.vevent(ev, oldOverrides[LocalString(dt)], "")
		if err != nil {
			return nil, err
		}
		ridTZ := w.tz
		if v, ok := ev["recurrenceIdTimeZone"]; ok && v != nil {
			s, ok := v.(string)
			if !ok || ZoneLocation(s) == nil {
				return nil, invalid("recurrenceIdTimeZone", "a time zone this server knows")
			}
			ridTZ = s
		}
		c.Props = slices.Insert(c.Props, 2, w.dateProp("RECURRENCE-ID", dt, ridTZ, w.dateOnly))
		for k, o := range oldOverrides {
			if k != LocalString(dt) {
				cal.Children = append(cal.Children, o)
			}
		}
		cal.Children = append(cal.Children, c)
		return cal, nil
	}

	master, err := w.vevent(ev, oldMaster, "")
	if err != nil {
		return nil, err
	}
	if v, ok := ev["recurrenceRule"]; ok && v != nil {
		p, err := w.rrule(v)
		if err != nil {
			return nil, err
		}
		master.Props = slices.Insert(master.Props, 1, p)
	}
	cal.Children = append(cal.Children, master)
	ro, err := mapOf(ev, "recurrenceOverrides")
	if err != nil {
		return nil, err
	}
	keys := sortedKeys(ro)
	tz, dateOnly := w.tz, w.dateOnly
	base := Clone(ev)
	for _, k := range []string{"recurrenceRule", "recurrenceOverrides"} {
		delete(base, k)
	}
	for _, key := range keys {
		path := "recurrenceOverrides/" + escapeToken(key)
		dt, ok := ParseLocal(key)
		if !ok {
			return nil, invalid(path, "the key is a LocalDateTime")
		}
		if dateOnly && (dt.Hour != 0 || dt.Minute != 0 || dt.Second != 0) {
			return nil, invalid(path, "an event without time recurs on dates")
		}
		patch, ok := ro[key].(map[string]any)
		if !ok {
			return nil, invalid(path, "a PatchObject")
		}
		switch {
		case patch["excluded"] == true:
			master.Props = append(master.Props, w.dateProp("EXDATE", dt, tz, dateOnly))
			continue
		case len(patch) == 0:
			master.Props = append(master.Props, w.dateProp("RDATE", dt, tz, dateOnly))
			continue
		}
		for k := range patch {
			first, _, _ := strings.Cut(k, "/")
			if slices.Contains(recurrenceKeys, first) || first == "excluded" {
				return nil, invalid(path+"/"+escapeToken(k), "an override does not change %s", first)
			}
		}
		inst := Clone(base)
		inst["start"] = key
		if err := ApplyPatch(inst, Clone(patch)); err != nil {
			if inv, ok := err.(*Invalid); ok {
				return nil, invalid(path+"/"+escapeToken(inv.Path), "%s", inv.Reason)
			}
			return nil, err
		}
		ow := &writer{opt: opt}
		c, err := ow.vevent(inst, oldOverrides[LocalString(dt)], path+"/")
		if err != nil {
			return nil, err
		}
		c.Props = slices.Insert(c.Props, 2, w.dateProp("RECURRENCE-ID", dt, tz, dateOnly))
		cal.Children = append(cal.Children, c)
	}
	return cal, nil
}

func escapeToken(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// mapOf reads an optional object property: nil when absent or null.
func mapOf(obj map[string]any, key string) (map[string]any, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, invalid(key, "an object")
	}
	if len(m) > MaxEntries {
		return nil, invalid(key, "more than %d entries", MaxEntries)
	}
	return m, nil
}

// intOf reads a JSON number that is a whole number.
func intOf(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case float64:
		if n == math.Trunc(n) && math.Abs(n) < 1<<53 {
			return int64(n), true
		}
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

// dateProp writes a date-time property in the event's start form: a DATE, UTC, a TZID or floating.
func (w *writer) dateProp(name string, dt ical.DateTime, tz string, dateOnly bool) ical.Property {
	dt.TZID, dt.UTC, dt.DateOnly = "", false, false
	switch {
	case dateOnly:
		dt.DateOnly = true
		return ical.Property{Name: name, Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE"}}}, Value: dt.String()}
	case tz == "":
		return ical.Property{Name: name, Value: dt.String()}
	case isUTCZone(tz):
		dt.UTC = true
		return ical.Property{Name: name, Value: dt.String()}
	}
	return ical.Property{Name: name, Params: []ical.Param{{Name: "TZID", Values: []string{tz}}}, Value: dt.String()}
}

// str reads an optional string property; nil, absent and "" are "".
func str(obj map[string]any, key, path string, allowNL bool, maxLen int) (string, error) {
	v, ok := obj[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok || len(s) > maxLen || !controlFree(s, allowNL) {
		return "", invalid(path+key, "a string of at most %d bytes without control characters", maxLen)
	}
	return s, nil
}

// vevent writes one VEVENT of obj (the master or an instance); path prefixes the property names in errors.
func (w *writer) vevent(obj map[string]any, old *ical.Component, path string) (*ical.Component, error) {
	c := &ical.Component{Name: "VEVENT"}
	add := func(name, value string, params ...ical.Param) {
		c.Props = append(c.Props, ical.Property{Name: name, Params: params, Value: value})
	}
	uid, err := str(obj, "uid", path, false, ical.MaxUIDBytes)
	if err != nil {
		return nil, err
	}
	if uid == "" {
		return nil, invalid(path+"uid", "an event has a uid")
	}
	add("UID", ical.EscapeText(uid))

	updated := w.opt.Now.Unix()
	hasUpdated := false
	if v, ok := obj["updated"]; ok && v != nil {
		s, _ := v.(string)
		t, ok := ParseUTC(s)
		if !ok {
			return nil, invalid(path+"updated", "a UTCDateTime")
		}
		updated, hasUpdated = t, true
	}
	add("DTSTAMP", ical.FromUnix(updated).String())

	if err := w.when(obj, path, c); err != nil {
		return nil, err
	}

	for _, x := range []struct {
		key, prop string
		nl        bool
		max       int
	}{{"title", "SUMMARY", false, 64 << 10}, {"description", "DESCRIPTION", true, 1 << 20}} {
		s, err := str(obj, x.key, path, x.nl, x.max)
		if err != nil {
			return nil, err
		}
		if s != "" {
			add(x.prop, ical.EscapeText(s))
		}
	}
	enum := func(key, prop string, values map[string]string) error {
		v, ok := obj[key]
		if !ok || v == nil {
			return nil
		}
		s, _ := v.(string)
		out, ok := values[s]
		if !ok {
			return invalid(path+key, "not a value this server keeps")
		}
		add(prop, out)
		return nil
	}
	if err := enum("status", "STATUS", map[string]string{"confirmed": "CONFIRMED", "tentative": "TENTATIVE", "cancelled": "CANCELLED"}); err != nil {
		return nil, err
	}
	if err := enum("freeBusyStatus", "TRANSP", map[string]string{"free": "TRANSPARENT", "busy": "OPAQUE"}); err != nil {
		return nil, err
	}
	if err := enum("privacy", "CLASS", map[string]string{"public": "PUBLIC", "private": "PRIVATE", "secret": "CONFIDENTIAL"}); err != nil {
		return nil, err
	}
	for _, x := range []struct {
		key, prop string
		max       int64
	}{{"priority", "PRIORITY", 9}, {"sequence", "SEQUENCE", math.MaxInt32}} {
		v, ok := obj[x.key]
		if !ok || v == nil {
			continue
		}
		n, ok := intOf(v)
		if !ok || n < 0 || n > x.max {
			return nil, invalid(path+x.key, "a whole number from 0 to %d", x.max)
		}
		add(x.prop, strconv.FormatInt(n, 10))
	}
	if v, ok := obj["created"]; ok && v != nil {
		s, _ := v.(string)
		t, ok := ParseUTC(s)
		if !ok {
			return nil, invalid(path+"created", "a UTCDateTime")
		}
		add("CREATED", ical.FromUnix(t).String())
	}
	if hasUpdated {
		add("LAST-MODIFIED", ical.FromUnix(updated).String())
	}
	color, err := str(obj, "color", path, false, 64)
	if err != nil {
		return nil, err
	}
	if color != "" {
		add("COLOR", color)
	}
	kw, err := mapOf(obj, "keywords")
	if err != nil {
		return nil, invalid(path+"keywords", "a set of strings")
	}
	if len(kw) > 0 {
		var vals []string
		for _, k := range sortedKeys(kw) {
			if kw[k] != true || k == "" || len(k) > 1024 || !controlFree(k, false) {
				return nil, invalid(path+"keywords", "a set of strings without control characters")
			}
			vals = append(vals, ical.EscapeText(k))
		}
		add("CATEGORIES", strings.Join(vals, ","))
	}
	if err := w.locations(obj, path, c); err != nil {
		return nil, err
	}
	if err := w.participants(obj, old, path, c); err != nil {
		return nil, err
	}
	// what has no iCalendar property of its own
	for _, k := range sortedKeys(obj) {
		v := obj[k]
		if native[k] || v == nil {
			continue
		}
		if k == "" || len(k) > maxPropName || !controlFree(k, false) {
			return nil, invalid(path+escapeToken(k), "not a property name")
		}
		if depth(v) > MaxDepth {
			return nil, invalid(path+escapeToken(k), "nested deeper than %d", MaxDepth)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, invalid(path+escapeToken(k), "not a JSON value")
		}
		add("JSPROP", ical.EscapeText(string(b)), ical.Param{Name: "JSPTR", Values: []string{escapeToken(k)}})
	}
	if old != nil {
		for _, p := range old.Props {
			if !mappedProps[p.Name] {
				c.Props = append(c.Props, p)
			}
		}
	}
	if err := w.alerts(obj, old, path, c); err != nil {
		return nil, err
	}
	if old != nil {
		for _, ch := range old.Children {
			if ch.Name != "VALARM" {
				c.Children = append(c.Children, ch)
			}
		}
	}
	return c, nil
}

// when writes DTSTART and DTEND from start, timeZone, showWithoutTime, duration and endTimeZone.
func (w *writer) when(obj map[string]any, path string, c *ical.Component) error {
	s, _ := obj["start"].(string)
	start, ok := ParseLocal(s)
	if !ok {
		return invalid(path+"start", "an event has a start, a LocalDateTime")
	}
	tz := ""
	if v, ok := obj["timeZone"]; ok && v != nil {
		tz, _ = v.(string)
		if ZoneLocation(tz) == nil {
			return invalid(path+"timeZone", "a time zone this server knows")
		}
	}
	if v, ok := obj["showWithoutTime"]; ok && v != nil {
		b, ok := v.(bool)
		if !ok {
			return invalid(path+"showWithoutTime", "a boolean")
		}
		w.dateOnly = b
	}
	if w.dateOnly {
		if start.Hour != 0 || start.Minute != 0 || start.Second != 0 {
			return invalid(path+"start", "an event without time starts at midnight")
		}
		tz = ""
	}
	w.tz = tz
	c.Props = append(c.Props, w.dateProp("DTSTART", start, tz, w.dateOnly))

	var d span
	if v, ok := obj["duration"]; ok && v != nil {
		s, _ := v.(string)
		if d, ok = parseDuration(s, false); !ok {
			return invalid(path+"duration", "a Duration")
		}
	}
	endTZ := ""
	if v, ok := obj["endTimeZone"]; ok && v != nil {
		endTZ, _ = v.(string)
		if ZoneLocation(endTZ) == nil || tz == "" {
			return invalid(path+"endTimeZone", "a time zone this server knows, for an event with a timeZone")
		}
	}
	if d.days > 3660000 || d.seconds > 3660000*86400 {
		return invalid(path+"duration", "too long")
	}
	switch {
	case w.dateOnly:
		if d.seconds != 0 {
			return invalid(path+"duration", "an event without time lasts whole days")
		}
		if d.days > 0 {
			end := fromWall(wallUnix(start) + d.days*86400)
			c.Props = append(c.Props, w.dateProp("DTEND", end, "", true))
		}
	case d.days != 0 || d.seconds != 0:
		loc := time.UTC
		if tz != "" {
			loc = ZoneLocation(tz)
		}
		t := time.Date(start.Year, time.Month(start.Month), start.Day, start.Hour, start.Minute, start.Second, 0, loc)
		t = t.AddDate(0, 0, int(d.days)).Add(time.Duration(d.seconds) * time.Second)
		if t.Year() > ical.MaxYear {
			return invalid(path+"duration", "ends after the year %d", ical.MaxYear)
		}
		endZone := tz
		if endTZ != "" && endTZ != tz {
			t, endZone = t.In(ZoneLocation(endTZ)), endTZ
		}
		end := ical.DateTime{Year: t.Year(), Month: int(t.Month()), Day: t.Day(), Hour: t.Hour(), Minute: t.Minute(), Second: t.Second()}
		c.Props = append(c.Props, w.dateProp("DTEND", end, endZone, false))
	}
	return nil
}

// locations writes LOCATION and GEO of the main location, and the whole map in a JSPROP when they cannot hold it.
func (w *writer) locations(obj map[string]any, path string, c *ical.Component) error {
	locs, err := mapOf(obj, "locations")
	if err != nil || len(locs) == 0 {
		return err
	}
	ids := sortedKeys(locs)
	main := ""
	if m, _ := obj["mainLocationId"].(string); locs[m] != nil {
		main = m
	}
	whole := len(locs) > 1
	for _, id := range ids {
		loc, ok := locs[id].(map[string]any)
		if !ValidID(id) || !ok {
			return invalid(path+"locations/"+escapeToken(id), "a Location under an Id")
		}
		for k, v := range loc {
			switch k {
			case "@type":
				if v != "Location" {
					return invalid(path+"locations/"+id+"/@type", "Location")
				}
			case "name", "coordinates":
				if s, ok := v.(string); !ok || len(s) > 64<<10 || !controlFree(s, false) {
					return invalid(path+"locations/"+id+"/"+k, "a string without control characters")
				}
			default:
				whole = true
			}
		}
		if main == "" && loc["name"] != nil {
			main = id
		}
	}
	if main == "" {
		main = ids[0]
	}
	loc := locs[main].(map[string]any)
	if name, _ := loc["name"].(string); name != "" {
		var params []ical.Param
		if main != "1" {
			params = []ical.Param{{Name: "X-JMAP-ID", Values: []string{main}}}
		}
		c.Props = append(c.Props, ical.Property{Name: "LOCATION", Params: params, Value: ical.EscapeText(name)})
	} else if main != "1" {
		whole = true
	}
	if geo, _ := loc["coordinates"].(string); geo != "" {
		lat, lon, ok := strings.Cut(strings.TrimPrefix(geo, "geo:"), ",")
		if i := strings.IndexAny(lon, ",;"); i >= 0 {
			lon = lon[:i] // an altitude or parameters: GEO has none
			whole = true
		}
		_, e1 := strconv.ParseFloat(lat, 64)
		_, e2 := strconv.ParseFloat(lon, 64)
		if ok && strings.HasPrefix(geo, "geo:") && e1 == nil && e2 == nil {
			c.Props = append(c.Props, ical.Property{Name: "GEO", Value: lat + ";" + lon})
		} else {
			whole = true
		}
	}
	if whole {
		b, err := json.Marshal(locs)
		if err != nil || depth(locs) > MaxDepth {
			return invalid(path+"locations", "not a JSON value")
		}
		c.Props = append(c.Props, ical.Property{Name: "JSPROP", Params: []ical.Param{{Name: "JSPTR", Values: []string{"locations"}}}, Value: ical.EscapeText(string(b))})
	}
	return nil
}

var (
	cutypes   = map[string]string{"individual": "INDIVIDUAL", "group": "GROUP", "resource": "RESOURCE", "location": "ROOM"}
	roles     = map[string]string{"chair": "CHAIR", "required": "REQ-PARTICIPANT", "optional": "OPT-PARTICIPANT", "informational": "NON-PARTICIPANT"}
	partstats = map[string]string{"needs-action": "NEEDS-ACTION", "accepted": "ACCEPTED", "declined": "DECLINED", "tentative": "TENTATIVE", "delegated": "DELEGATED"}
)

// validAddress: a URI of at most 2048 bytes without control characters or spaces.
func validAddress(s string) bool {
	return s != "" && len(s) <= 2048 && strings.Contains(s, ":") && controlFree(s, false) && !strings.ContainsAny(s, " \"")
}

// participants writes ORGANIZER and ATTENDEE, keeping the parameters of old's that do not map.
func (w *writer) participants(obj map[string]any, old *ical.Component, path string, c *ical.Component) error {
	parts, err := mapOf(obj, "participants")
	if err != nil {
		return err
	}
	org := ""
	if v, ok := obj["organizerCalendarAddress"]; ok && v != nil {
		org, _ = v.(string)
		if !validAddress(org) {
			return invalid(path+"organizerCalendarAddress", "a URI")
		}
	}
	oldParams := func(name, addr string) []ical.Param {
		if old == nil {
			return nil
		}
		for _, p := range old.PropsNamed(name) {
			if sameAddress(p.Value, addr) {
				var keep []ical.Param
				for _, prm := range p.Params {
					if !mappedParams[prm.Name] {
						keep = append(keep, prm)
					}
				}
				return keep
			}
		}
		return nil
	}
	type entry struct {
		id   string
		p    map[string]any
		addr string
	}
	var list []entry
	for _, id := range sortedKeys(parts) {
		pp := path + "participants/" + escapeToken(id)
		p, ok := parts[id].(map[string]any)
		if !ValidID(id) || !ok {
			return invalid(pp, "a Participant under an Id")
		}
		addr, _ := p["calendarAddress"].(string)
		if addr == "" {
			continue // no calendar address: iCalendar has no place for it
		}
		if !validAddress(addr) {
			return invalid(pp+"/calendarAddress", "a URI")
		}
		if org == "" && p["isOwner"] == true {
			org = addr
		}
		list = append(list, entry{id, p, addr})
	}
	if org == "" && len(list) > 0 {
		org = list[0].addr
	}
	common := func(e entry, pp string) ([]ical.Param, error) {
		var params []ical.Param
		param := func(name string, values ...string) { params = append(params, ical.Param{Name: name, Values: values}) }
		for _, k := range []string{"name", "email", "sentBy"} {
			if v, ok := e.p[k]; ok && v != nil {
				if s, ok := v.(string); !ok || len(s) > 1024 || !controlFree(s, false) {
					return nil, invalid(pp+"/"+k, "a string without control characters")
				}
			}
		}
		if s, _ := e.p["name"].(string); s != "" {
			param("CN", s)
		}
		if s, _ := e.p["email"].(string); s != "" && !strings.EqualFold(s, mailtoAddress(e.addr)) {
			param("EMAIL", s)
		}
		if s, _ := e.p["sentBy"].(string); s != "" {
			param("SENT-BY", "mailto:"+s)
		}
		if e.id != ParticipantID(e.addr) {
			param("X-JMAP-ID", e.id)
		}
		return params, nil
	}
	if org != "" {
		params := oldParams("ORGANIZER", org)
		for _, e := range list {
			if sameAddress(e.addr, org) {
				own, err := common(e, path+"participants/"+escapeToken(e.id))
				if err != nil {
					return err
				}
				params = append(own, params...)
				break
			}
		}
		c.Props = append(c.Props, ical.Property{Name: "ORGANIZER", Params: params, Value: org})
	}
	for _, e := range list {
		pp := path + "participants/" + escapeToken(e.id)
		attends := false
		for _, k := range []string{"participationStatus", "role", "expectReply", "kind", "delegatedTo", "delegatedFrom", "memberOf"} {
			if v, ok := e.p[k]; ok && v != nil {
				attends = true
			}
		}
		if sameAddress(e.addr, org) && !attends {
			continue // the organizer, not an attendee
		}
		params, err := common(e, pp)
		if err != nil {
			return err
		}
		param := func(name string, values ...string) { params = append(params, ical.Param{Name: name, Values: values}) }
		for _, x := range []struct {
			key, param string
			values     map[string]string
		}{{"kind", "CUTYPE", cutypes}, {"role", "ROLE", roles}, {"participationStatus", "PARTSTAT", partstats}} {
			v, ok := e.p[x.key]
			if !ok || v == nil {
				continue
			}
			s, _ := v.(string)
			out, known := x.values[s]
			if !known {
				return invalid(pp+"/"+x.key, "not a value this server keeps")
			}
			if x.key != "role" || s != "required" {
				param(x.param, out)
			}
		}
		if v, ok := e.p["expectReply"]; ok && v != nil {
			b, ok := v.(bool)
			if !ok {
				return invalid(pp+"/expectReply", "a boolean")
			}
			if b {
				param("RSVP", "TRUE")
			}
		}
		for _, x := range []struct{ key, param string }{{"delegatedTo", "DELEGATED-TO"}, {"delegatedFrom", "DELEGATED-FROM"}, {"memberOf", "MEMBER"}} {
			m, err := mapOf(e.p, x.key)
			if err != nil {
				return invalid(pp+"/"+x.key, "a set of URIs")
			}
			if len(m) == 0 {
				continue
			}
			keys := sortedKeys(m)
			if len(keys) > ical.MaxParamValues {
				return invalid(pp+"/"+x.key, "more than %d", ical.MaxParamValues)
			}
			for _, k := range keys {
				if m[k] != true || !validAddress(k) {
					return invalid(pp+"/"+x.key, "a set of URIs")
				}
			}
			param(x.param, keys...)
		}
		if v, ok := e.p["isOwner"]; ok && v != nil {
			if _, ok := v.(bool); !ok {
				return invalid(pp+"/isOwner", "a boolean")
			}
		}
		params = append(params, oldParams("ATTENDEE", e.addr)...)
		c.Props = append(c.Props, ical.Property{Name: "ATTENDEE", Params: params, Value: e.addr})
	}
	return nil
}

// alerts writes the VALARMs, keeping the properties of old's alarm of the same id that do not map.
func (w *writer) alerts(obj map[string]any, old *ical.Component, path string, c *ical.Component) error {
	alerts, err := mapOf(obj, "alerts")
	if err != nil || len(alerts) == 0 {
		return err
	}
	oldAlarms := map[string]*ical.Component{}
	if old != nil {
		for i, a := range old.ChildrenNamed("VALARM") {
			oldAlarms[AlertID(a, i)] = a
		}
	}
	title, _ := obj["title"].(string)
	for _, id := range sortedKeys(alerts) {
		ap := path + "alerts/" + escapeToken(id)
		a, ok := alerts[id].(map[string]any)
		if !ValidID(id) || !ok {
			return invalid(ap, "an Alert under an Id")
		}
		if t, ok := a["@type"]; ok && t != "Alert" {
			return invalid(ap+"/@type", "Alert")
		}
		va := &ical.Component{Name: "VALARM"}
		add := func(name, value string, params ...ical.Param) {
			va.Props = append(va.Props, ical.Property{Name: name, Params: params, Value: value})
		}
		add("UID", id)
		action := "DISPLAY"
		switch a["action"] {
		case nil, "display":
		case "email":
			action = "EMAIL"
		default:
			return invalid(ap+"/action", "display or email")
		}
		add("ACTION", action)
		trig, ok := a["trigger"].(map[string]any)
		if !ok {
			return invalid(ap+"/trigger", "an OffsetTrigger or AbsoluteTrigger")
		}
		switch trig["@type"] {
		case "AbsoluteTrigger":
			s, _ := trig["when"].(string)
			t, ok := ParseUTC(s)
			if !ok {
				return invalid(ap+"/trigger/when", "a UTCDateTime")
			}
			add("TRIGGER", ical.FromUnix(t).String(), ical.Param{Name: "VALUE", Values: []string{"DATE-TIME"}})
		case "OffsetTrigger", nil:
			s, _ := trig["offset"].(string)
			d, ok := parseDuration(s, true)
			if !ok || d.days > 100000 {
				return invalid(ap+"/trigger/offset", "a SignedDuration")
			}
			var params []ical.Param
			switch trig["relativeTo"] {
			case nil, "start":
			case "end":
				params = []ical.Param{{Name: "RELATED", Values: []string{"END"}}}
			default:
				return invalid(ap+"/trigger/relativeTo", "start or end")
			}
			add("TRIGGER", d.icalDuration().String(), params...)
		default:
			return invalid(ap+"/trigger/@type", "a trigger type this server keeps")
		}
		if v, ok := a["acknowledged"]; ok && v != nil {
			s, _ := v.(string)
			t, ok := ParseUTC(s)
			if !ok {
				return invalid(ap+"/acknowledged", "a UTCDateTime")
			}
			add("ACKNOWLEDGED", ical.FromUnix(t).String())
		}
		rel, err := mapOf(a, "relatedTo")
		if err != nil {
			return invalid(ap+"/relatedTo", "a map of Relations")
		}
		for _, k := range sortedKeys(rel) {
			r, _ := rel[k].(map[string]any)
			kinds, _ := r["relation"].(map[string]any)
			if !ValidID(k) || r == nil {
				return invalid(ap+"/relatedTo", "a map of Relations")
			}
			if kinds["snooze"] == true {
				add("RELATED-TO", k, ical.Param{Name: "RELTYPE", Values: []string{"SNOOZE"}})
			}
		}
		prev := oldAlarms[id]
		keep := func(name, def string) {
			if prev != nil {
				if ps := prev.PropsNamed(name); len(ps) > 0 {
					for _, p := range ps {
						va.Props = append(va.Props, *p)
					}
					return
				}
			}
			if def != "" {
				add(name, def)
			}
		}
		desc := title
		if desc == "" {
			desc = "Reminder"
		}
		keep("DESCRIPTION", ical.EscapeText(desc))
		if action == "EMAIL" {
			keep("SUMMARY", ical.EscapeText(desc))
			if !validAddress(w.opt.Self) && (prev == nil || prev.Prop("ATTENDEE") == nil) {
				return invalid(ap+"/action", "an email alert needs the account's address")
			}
			keep("ATTENDEE", w.opt.Self)
		}
		if prev != nil {
			for _, p := range prev.Props {
				if !mappedAlarmProps[p.Name] {
					va.Props = append(va.Props, p)
				}
			}
			for _, ch := range prev.Children {
				va.Children = append(va.Children, ch)
			}
		}
		c.Children = append(c.Children, va)
	}
	return nil
}

var frequencies = []string{"yearly", "monthly", "weekly", "daily", "hourly", "minutely", "secondly"}

// rrule writes a RecurrenceRule as RRULE, UNTIL in the form RFC 5545 asks for DTSTART's.
func (w *writer) rrule(v any) (ical.Property, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return ical.Property{}, invalid("recurrenceRule", "a RecurrenceRule")
	}
	bad := func(k, what string) (ical.Property, error) {
		return ical.Property{}, invalid("recurrenceRule/"+k, "%s", what)
	}
	var r ical.Recur
	ints := func(k string, lo, hi int64) ([]int, error) {
		v, ok := m[k]
		if !ok || v == nil {
			return nil, nil
		}
		list, ok := v.([]any)
		if !ok || len(list) == 0 || len(list) > ical.MaxRecurList {
			return nil, invalid("recurrenceRule/"+k, "a list of numbers")
		}
		out := make([]int, 0, len(list))
		for _, e := range list {
			n, ok := intOf(e)
			if !ok || n < lo || n > hi || n == 0 && lo < 0 {
				return nil, invalid("recurrenceRule/"+k, "a list of numbers in range")
			}
			out = append(out, int(n))
		}
		return out, nil
	}
	for k, v := range m {
		var err error
		switch k {
		case "@type":
			if v != "RecurrenceRule" {
				return bad(k, "RecurrenceRule")
			}
		case "frequency":
			s, _ := v.(string)
			if !slices.Contains(frequencies, s) {
				return bad(k, "a frequency")
			}
			r.Freq = strings.ToUpper(s)
		case "interval", "count":
			n, ok := intOf(v)
			if !ok || n < 1 || n > ical.MaxRecurNumber {
				return bad(k, "a number from 1")
			}
			if k == "interval" {
				if n > 1 {
					r.Interval = int(n)
				}
			} else {
				r.Count = int(n)
			}
		case "rscale":
			if v != "gregorian" {
				return bad(k, "gregorian")
			}
		case "skip":
			if v != "omit" {
				return bad(k, "omit")
			}
		case "firstDayOfWeek":
			s, _ := v.(string)
			if !slices.Contains([]string{"mo", "tu", "we", "th", "fr", "sa", "su"}, s) {
				return bad(k, "a day")
			}
			r.WKST = strings.ToUpper(s)
		case "until":
			s, _ := v.(string)
			dt, ok := ParseLocal(s)
			if !ok {
				return bad(k, "a LocalDateTime")
			}
			switch {
			case w.dateOnly:
				dt = ical.DateTime{Year: dt.Year, Month: dt.Month, Day: dt.Day, DateOnly: true}
			case w.tz == "":
			default:
				t := ical.LocalToUTC(ZoneLocation(w.tz), wallUnix(dt))
				dt = ical.FromUnix(t)
			}
			r.Until = &dt
		case "byDay":
			list, ok := v.([]any)
			if !ok || len(list) == 0 || len(list) > ical.MaxRecurList {
				return bad(k, "a list of NDay")
			}
			for _, e := range list {
				nd, _ := e.(map[string]any)
				day, _ := nd["day"].(string)
				if nd == nil || !slices.Contains([]string{"mo", "tu", "we", "th", "fr", "sa", "su"}, day) {
					return bad(k, "a list of NDay")
				}
				wd := ical.WeekdayNum{Day: strings.ToUpper(day)}
				if x, ok := nd["nthOfPeriod"]; ok && x != nil {
					n, ok := intOf(x)
					if !ok || n == 0 || n < -53 || n > 53 {
						return bad(k, "nthOfPeriod from -53 to 53, not 0")
					}
					wd.N = int(n)
				}
				r.ByDay = append(r.ByDay, wd)
			}
		case "byMonth":
			list, ok := v.([]any)
			if !ok || len(list) == 0 || len(list) > 12 {
				return bad(k, "a list of months")
			}
			for _, e := range list {
				s, _ := e.(string)
				n, err := strconv.Atoi(s)
				if err != nil || n < 1 || n > 12 {
					return bad(k, "months from \"1\" to \"12\"")
				}
				r.ByMonth = append(r.ByMonth, n)
			}
		case "byMonthDay":
			r.ByMonthDay, err = ints(k, -31, 31)
		case "byYearDay":
			r.ByYearDay, err = ints(k, -366, 366)
		case "byWeekNo":
			r.ByWeekNo, err = ints(k, -53, 53)
		case "byHour":
			r.ByHour, err = ints(k, 0, 23)
		case "byMinute":
			r.ByMinute, err = ints(k, 0, 59)
		case "bySecond":
			r.BySecond, err = ints(k, 0, 60)
		case "bySetPosition":
			r.BySetPos, err = ints(k, -366, 366)
		default:
			return bad(k, "not a property of a RecurrenceRule")
		}
		if err != nil {
			return ical.Property{}, err
		}
	}
	if r.Freq == "" {
		return bad("frequency", "a recurrence rule has a frequency")
	}
	if r.Count != 0 && r.Until != nil {
		return bad("count", "count and until do not go together")
	}
	text := r.String()
	if _, err := ical.ParseRecur(text); err != nil {
		return bad("frequency", "the rule's parts do not go together")
	}
	return ical.Property{Name: "RRULE", Value: text}, nil
}
