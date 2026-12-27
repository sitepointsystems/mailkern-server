// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package jscalendar converts between iCalendar events (RFC 5545, package ical) and JSCalendar Event objects
// (JSCalendar 2.0: draft-ietf-calext-jscalendarbis, which obsoletes RFC 8984), for JMAP for calendars
// (draft-ietf-jmap-calendars; M7.9 of docs/MAILSERVER.md section 7, work item #464). The events stay stored as
// iCalendar, the form CalDAV clients read and write; JMAP shows them as JSCalendar and writes them back as
// iCalendar, the way draft-ietf-calext-jscalendar-icalendar describes.
//
// FromICal reads a calendar object that ical.Parse and ical.Validate accepted and the CalDAV rules allowed (one
// UID). ToICal writes an Event as a VCALENDAR with its VEVENTs, keeping what the event had in iCalendar that
// JSCalendar does not show (unknown properties, parameters and components of the object it replaces), and
// refuses an Event whose properties are not of their types, naming the property (*Invalid).
//
// What maps, both ways:
//
//   - UID (uid), PRODID (prodId), CREATED (created), LAST-MODIFIED or else DTSTAMP (updated), SEQUENCE (sequence),
//     SUMMARY (title), DESCRIPTION (description), STATUS (status), TRANSP (freeBusyStatus), CLASS (privacy:
//     CONFIDENTIAL is secret), PRIORITY (priority), COLOR (color), CATEGORIES (keywords).
//   - DTSTART (start, timeZone, showWithoutTime for a DATE), DTEND or DURATION (duration, endTimeZone when DTEND
//     is in another zone). A TZID that is an IANA name (or a vendor form of one) is the timeZone; another TZID
//     whose VTIMEZONE resolves is converted to UTC ("Etc/UTC"); a floating time has no timeZone.
//   - RRULE (recurrenceRule), and the overrides (recurrenceOverrides): EXDATE is {"excluded": true}, RDATE an
//     empty patch, and a VEVENT with RECURRENCE-ID the patch of the top-level properties in which it differs from
//     the master at that instance. An object of overrides only (an invitation to single instances) is shown as its
//     first instance with recurrenceId and recurrenceIdTimeZone.
//   - ORGANIZER (organizerCalendarAddress, and the participant who is the owner) and ATTENDEE (participants:
//     calendarAddress, name from CN, email from EMAIL or the mailto: address, kind from CUTYPE, role from ROLE,
//     participationStatus from PARTSTAT, expectReply from RSVP, delegatedTo, delegatedFrom, memberOf, sentBy).
//     A participant's id is the X-JMAP-ID parameter, or one made from its address, so it stays the same.
//   - LOCATION and GEO (locations: one Location, its id the X-JMAP-ID parameter or "1"; more than one, or more
//     than a name and coordinates, is kept whole in a JSPROP next to the LOCATION of the main one).
//   - VALARM (alerts: id from the alarm's UID, an OffsetTrigger from a duration TRIGGER with RELATED, an
//     AbsoluteTrigger from a DATE-TIME one, action display or email, acknowledged from ACKNOWLEDGED, a snooze
//     relation from RELATED-TO;RELTYPE=SNOOZE).
//   - Any other JSCalendar property of the event is kept as JSPROP;JSPTR=<name>:<JSON> (draft-ietf-calext-
//     jscalendar-icalendar), and read back from it.
//
// Limits: an object is at most ical.MaxBytes and every list is bounded by the parser; ToICal refuses more than
// MaxEntries entries of a map, a JSON value nested deeper than MaxDepth, and a value with a control character
// where none may be.
package jscalendar

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Limits of ToICal.
const (
	// MaxEntries is the most entries of one map (participants, alerts, overrides, keywords, …).
	MaxEntries = 1000
	// MaxDepth is the deepest JSON a JSPROP value or a patch may nest.
	MaxDepth = 16
	// MaxIDBytes is the longest id (an Id of RFC 8620, 1.2).
	MaxIDBytes = 255
	// maxPropName is the longest property name kept in a JSPROP.
	maxPropName = 255
)

// ProdID is the PRODID of the objects ToICal writes.
const ProdID = "-//Mailkern//JMAP Calendars//EN"

// Invalid is an Event ToICal refuses: Path names the property (a JSON pointer without the leading slash, such as
// "participants/p1/role"); Reason never quotes a value.
type Invalid struct {
	Path   string
	Reason string
}

func (e *Invalid) Error() string { return "jscalendar: " + e.Path + ": " + e.Reason }

func invalid(path, format string, a ...any) *Invalid {
	return &Invalid{Path: path, Reason: fmt.Sprintf(format, a...)}
}

// ValidID: 1 to 255 characters of the base64url alphabet (RFC 8620, 1.2).
func ValidID(s string) bool {
	if s == "" || len(s) > MaxIDBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// controlFree reports whether s has no control character (allowNL: but the line feed and tab).
func controlFree(s string, allowNL bool) bool {
	for _, r := range s {
		if (r == '\n' || r == '\t') && allowNL {
			continue
		}
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return false
		}
	}
	return true
}

// --- date-times ---

// LocalString writes the date and time of dt as a LocalDateTime ("2027-01-05T09:00:00"), whatever its zone.
func LocalString(dt ical.DateTime) string {
	return fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", dt.Year, dt.Month, dt.Day, dt.Hour, dt.Minute, min(dt.Second, 59))
}

// UTCString writes a Unix second as a UTCDateTime ("2027-01-05T09:00:00Z").
func UTCString(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02T15:04:05Z") }

// ParseLocal reads a LocalDateTime: YYYY-MM-DDTHH:MM:SS, with no fraction and no zone.
func ParseLocal(s string) (ical.DateTime, bool) {
	if len(s) != 19 || s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' {
		return ical.DateTime{}, false
	}
	dt, err := ical.ParseDateTime(s[:4] + s[5:7] + s[8:10] + "T" + s[11:13] + s[14:16] + s[17:19])
	if err != nil || dt.Second > 59 {
		return ical.DateTime{}, false
	}
	return dt, true
}

// ParseUTC reads a UTCDateTime: YYYY-MM-DDTHH:MM:SSZ (a fraction of a second is allowed and dropped).
func ParseUTC(s string) (int64, bool) {
	if !strings.HasSuffix(s, "Z") || len(s) < 20 {
		return 0, false
	}
	if i := strings.IndexByte(s, '.'); i == 19 {
		frac := s[20 : len(s)-1]
		if frac == "" || strings.Trim(frac, "0123456789") != "" {
			return 0, false
		}
		s = s[:19] + "Z"
	}
	dt, ok := ParseLocal(s[:len(s)-1])
	if !ok || len(s) != 20 {
		return 0, false
	}
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, dt.Second, 0, time.UTC).Unix(), true
}

// wallUnix is a date-time's wall time read as UTC.
func wallUnix(dt ical.DateTime) int64 {
	return time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, min(dt.Second, 59), 0, time.UTC).Unix()
}

// fromWall is the date-time of a wall time (Unix seconds read as UTC), without a zone.
func fromWall(w int64) ical.DateTime {
	dt := ical.FromUnix(w)
	dt.UTC = false
	return dt
}

// isUTCZone reports whether a TimeZoneId means UTC itself.
func isUTCZone(tz string) bool {
	return tz == "Etc/UTC" || tz == "UTC" || tz == "Etc/GMT" || tz == "GMT"
}

// ZoneLocation is the location of a JSCalendar TimeZoneId: an IANA name this server knows.
func ZoneLocation(tz string) *time.Location {
	if isUTCZone(tz) {
		return time.UTC
	}
	if len(tz) > 64 {
		return nil
	}
	return ical.IANALocation(tz)
}

// LocalIn is the LocalDateTime of a Unix second in loc.
func LocalIn(t int64, loc *time.Location) string {
	return time.Unix(t, 0).In(loc).Format("2006-01-02T15:04:05")
}

// Times is the start and end of an Event (or one instance) in Unix seconds: start in timeZone, or in floating (UTC
// when nil) for a floating event or one without time, and end after duration.
func Times(ev map[string]any, floating *time.Location) (start, end int64, ok bool) {
	s, _ := ev["start"].(string)
	dt, ok := ParseLocal(s)
	if !ok {
		return 0, 0, false
	}
	loc := floating
	if loc == nil {
		loc = time.UTC
	}
	if tz, _ := ev["timeZone"].(string); tz != "" && ev["showWithoutTime"] != true {
		if l := ZoneLocation(tz); l != nil {
			loc = l
		}
	}
	t := time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, dt.Second, 0, loc)
	var d span
	if ds, _ := ev["duration"].(string); ds != "" {
		d, _ = parseDuration(ds, false)
	}
	e := t.AddDate(0, 0, int(min(d.days, 3660000))).Add(time.Duration(min(d.seconds, 3660000*86400)) * time.Second)
	return t.Unix(), e.Unix(), true
}

// --- durations ---

// span is a duration: nominal days and exact seconds, both not negative, with a sign.
type span struct {
	neg     bool
	days    int64
	seconds int64
}

// parseDuration reads a JSCalendar Duration (signed for a SignedDuration): P with nW, nD, then T with nH, nM, nS.
func parseDuration(s string, signed bool) (span, bool) {
	var d span
	if signed && s != "" && (s[0] == '-' || s[0] == '+') {
		d.neg = s[0] == '-'
		s = s[1:]
	}
	if len(s) < 3 || s[0] != 'P' {
		return span{}, false
	}
	s = s[1:]
	inTime, any, order := false, false, 0
	for s != "" {
		if s[0] == 'T' {
			if inTime {
				return span{}, false
			}
			inTime, order = true, 2
			s = s[1:]
			if s == "" {
				return span{}, false
			}
			continue
		}
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i > 9 || i == len(s) {
			return span{}, false
		}
		n, _ := strconv.ParseInt(s[:i], 10, 64)
		unit := s[i]
		s = s[i+1:]
		rank := map[byte]int{'W': 1, 'D': 2, 'H': 3, 'M': 4, 'S': 5}[unit]
		// the units come in the order W, D, then after T: H, M, S, each at most once
		if rank == 0 || inTime != (rank >= 3) || rank <= order {
			return span{}, false
		}
		order, any = rank, true
		switch unit {
		case 'W':
			d.days += 7 * n
		case 'D':
			d.days += n
		case 'H':
			d.seconds += 3600 * n
		case 'M':
			d.seconds += 60 * n
		case 'S':
			d.seconds += n
		}
	}
	if !any {
		return span{}, false
	}
	return d, true
}

// OffsetSeconds is a SignedDuration, such as an OffsetTrigger's offset, in seconds; a day counts as 24 hours.
func OffsetSeconds(s string) (int64, bool) {
	d, ok := parseDuration(s, true)
	n := d.days*86400 + d.seconds
	if d.neg {
		n = -n
	}
	return n, ok
}

// String writes the duration: PnDTnHnMnS, P0D when it is nothing, and "-" first when negative.
func (d span) String() string {
	var b strings.Builder
	if d.neg && (d.days != 0 || d.seconds != 0) {
		b.WriteByte('-')
	}
	b.WriteByte('P')
	if d.days != 0 {
		b.WriteString(strconv.FormatInt(d.days, 10) + "D")
	}
	if d.seconds != 0 {
		b.WriteByte('T')
		h, m, s := d.seconds/3600, d.seconds/60%60, d.seconds%60
		if h != 0 {
			b.WriteString(strconv.FormatInt(h, 10) + "H")
		}
		if m != 0 {
			b.WriteString(strconv.FormatInt(m, 10) + "M")
		}
		if s != 0 {
			b.WriteString(strconv.FormatInt(s, 10) + "S")
		}
	}
	if d.days == 0 && d.seconds == 0 {
		if d.neg {
			return "PT0S"
		}
		b.WriteString("T0S")
	}
	return b.String()
}

// icalDuration is the duration as iCalendar writes it.
func (d span) icalDuration() ical.Duration {
	return ical.Duration{Negative: d.neg, Days: int(d.days), Hours: int(d.seconds / 3600), Minutes: int(d.seconds / 60 % 60), Seconds: int(d.seconds % 60)}
}

func spanOf(d ical.Duration) span {
	days, secs := d.Nominal()
	if d.Negative {
		return span{neg: true, days: -days, seconds: -secs}
	}
	return span{days: days, seconds: secs}
}

// --- JSON ---

// Canon is a JSON value's text with object keys sorted, for comparing values.
func Canon(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var x any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&x) != nil {
		return ""
	}
	b, _ = json.Marshal(x)
	return string(b)
}

// Clone is a deep copy of a JSON object.
func Clone(obj map[string]any) map[string]any {
	var out map[string]any
	b, _ := json.Marshal(obj)
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	_ = dec.Decode(&out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// depth is how deep a JSON value nests.
func depth(v any) int {
	switch x := v.(type) {
	case map[string]any:
		d := 0
		for _, e := range x {
			d = max(d, depth(e))
		}
		return d + 1
	case []any:
		d := 0
		for _, e := range x {
			d = max(d, depth(e))
		}
		return d + 1
	}
	return 0
}

// ApplyPatch applies a PatchObject (JSCalendar 1.5.9, RFC 8620 5.3) to obj: each key is a JSON pointer without its
// leading slash, set to the value or, with null, removed. Every part of a path but the last must name an object
// that exists, and no path may be a prefix of another. The error names the path.
func ApplyPatch(obj map[string]any, patch map[string]any) error {
	if len(patch) > MaxEntries {
		return invalid("", "the patch changes more than %d paths", MaxEntries)
	}
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if k == "" || len(k) > 4096 {
			return invalid(k, "a patch path is empty or too long")
		}
		for i := 0; i < len(k); i++ {
			if _, both := patch[k[:i]]; k[i] == '/' && both {
				return invalid(k, "a property is patched whole and by path at once")
			}
		}
		if depth(patch[k]) > MaxDepth {
			return invalid(k, "nested deeper than %d", MaxDepth)
		}
	}
	for _, k := range keys {
		parts, ok := pointer(k)
		if !ok {
			return invalid(k, "not a JSON pointer")
		}
		at := obj
		for _, p := range parts[:len(parts)-1] {
			next, ok := at[p].(map[string]any)
			if !ok {
				return invalid(k, "the path goes through a value that is not an object")
			}
			at = next
		}
		last := parts[len(parts)-1]
		if v := patch[k]; v == nil {
			delete(at, last)
		} else {
			at[last] = v
		}
	}
	return nil
}

// pointer splits a JSON pointer without its leading slash into its unescaped tokens.
func pointer(k string) ([]string, bool) {
	parts := strings.Split(k, "/")
	for i, p := range parts {
		if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(p, "~0", ""), "~1", ""), "~") {
			return nil, false
		}
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
	}
	return parts, true
}

// Diff is the PatchObject that turns base into next at the top level: each property that differs, with its value
// in next or null when next has none. The properties in skip are left out.
func Diff(base, next map[string]any, skip ...string) map[string]any {
	out := map[string]any{}
	for k, v := range next {
		if slices.Contains(skip, k) {
			continue
		}
		if b, ok := base[k]; !ok || Canon(b) != Canon(v) {
			out[k] = v
		}
	}
	for k := range base {
		if _, ok := next[k]; !ok && !slices.Contains(skip, k) {
			out[k] = nil
		}
	}
	return out
}
