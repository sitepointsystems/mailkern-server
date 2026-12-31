// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The time zone of a calendar item ([MS-ASCAL] 2.2.2.42, [MS-ASDTYPE] 2.7): a TIME_ZONE_INFORMATION structure of
// 172 bytes, base64 encoded. Bias is minutes west of UTC (UTC = local + Bias); the standard and daylight parts each
// have a name of 32 UTF-16 units, a SYSTEMTIME saying when the part starts (month, day of week, week of the month
// with 5 for the last one, hour and minute, in the local time in force before the change; year 0, a rule that
// recurs every year) and a bias added to Bias. A month of 0 is a zone without daylight saving time.
//
// A zone of the store (an IANA name, or a VTIMEZONE the object carries) is written as the rules in force in the year
// of the item. A blob a device sends is matched to an IANA zone with the same rules in that year (its own name first
// where it is one, then a list of common zones); one that matches none is written as a VTIMEZONE of its own.

const tzBlobSize = 172

// tzRule is when a part of the zone starts each year.
type tzRule struct {
	Month, DayOfWeek, Week, Hour, Minute int // DayOfWeek 0 is Sunday; Week 1 to 5, 5 the last
}

type tzBlob struct {
	Bias             int // minutes west of UTC
	StdName, DstName string
	Std, Dst         tzRule // Std.Month 0: no daylight saving time
	StdBias, DstBias int
}

// utcBlob is UTC.
var utcBlob = tzBlob{}

func (b tzBlob) hasDST() bool { return b.Std.Month != 0 && b.Dst.Month != 0 }

// encode is the base64 of the structure.
func (b tzBlob) encode() string {
	buf := make([]byte, tzBlobSize)
	le := binary.LittleEndian
	le.PutUint32(buf[0:], uint32(int32(b.Bias)))
	putName(buf[4:68], b.StdName)
	putRule(buf[68:84], b.Std)
	le.PutUint32(buf[84:], uint32(int32(b.StdBias)))
	putName(buf[88:152], b.DstName)
	putRule(buf[152:168], b.Dst)
	le.PutUint32(buf[168:], uint32(int32(b.DstBias)))
	return base64.StdEncoding.EncodeToString(buf)
}

func putName(dst []byte, s string) {
	u := utf16.Encode([]rune(s))
	if len(u) > 31 {
		u = u[:31]
	}
	for i, c := range u {
		binary.LittleEndian.PutUint16(dst[2*i:], c)
	}
}

func putRule(dst []byte, r tzRule) {
	le := binary.LittleEndian
	if r.Month == 0 {
		return
	}
	le.PutUint16(dst[2:], uint16(r.Month))
	le.PutUint16(dst[4:], uint16(r.DayOfWeek))
	le.PutUint16(dst[6:], uint16(r.Week))
	le.PutUint16(dst[8:], uint16(r.Hour))
	le.PutUint16(dst[10:], uint16(r.Minute))
}

// decodeTZ reads a blob a device sent. Values out of range make it unusable (false).
func decodeTZ(s string) (tzBlob, bool) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(raw) != tzBlobSize {
		return tzBlob{}, false
	}
	le := binary.LittleEndian
	b := tzBlob{Bias: int(int32(le.Uint32(raw[0:]))), StdName: getName(raw[4:68]), StdBias: int(int32(le.Uint32(raw[84:]))),
		DstName: getName(raw[88:152]), DstBias: int(int32(le.Uint32(raw[168:])))}
	var ok1, ok2 bool
	b.Std, ok1 = getRule(raw[68:84])
	b.Dst, ok2 = getRule(raw[152:168])
	if !ok1 || !ok2 || b.Bias < -14*60 || b.Bias > 14*60 || b.StdBias < -120 || b.StdBias > 120 || b.DstBias < -120 || b.DstBias > 120 {
		return tzBlob{}, false
	}
	if !b.hasDST() {
		b.Std, b.Dst, b.DstBias = tzRule{}, tzRule{}, 0
	}
	return b, true
}

func getName(src []byte) string {
	u := make([]uint16, 0, 32)
	for i := 0; i+1 < len(src); i += 2 {
		c := binary.LittleEndian.Uint16(src[i:])
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	s := string(utf16.Decode(u))
	if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r == 0xfffd }) {
		return ""
	}
	return s
}

// getRule reads a SYSTEMTIME as a yearly rule. A rule with a year (an absolute date) is read as the yearly one of
// that month, weekday and week, which is what every device sends anyway.
func getRule(src []byte) (tzRule, bool) {
	le := binary.LittleEndian
	r := tzRule{Month: int(le.Uint16(src[2:])), DayOfWeek: int(le.Uint16(src[4:])), Week: int(le.Uint16(src[6:])),
		Hour: int(le.Uint16(src[8:])), Minute: int(le.Uint16(src[10:]))}
	if r.Month == 0 {
		return tzRule{}, true
	}
	if r.Month > 12 || r.DayOfWeek > 6 || r.Week < 1 || r.Week > 5 || r.Hour > 23 || r.Minute > 59 {
		return tzRule{}, false
	}
	return r, true
}

// offsets are the standard and daylight offsets, in seconds east of UTC.
func (b tzBlob) offsets() (std, dst int) {
	return -(b.Bias + b.StdBias) * 60, -(b.Bias + b.DstBias) * 60
}

// ruleDay is the day of the month the rule falls on in year.
func ruleDay(r tzRule, year int) int {
	first := time.Date(year, time.Month(r.Month), 1, 0, 0, 0, 0, time.UTC)
	d := 1 + (r.DayOfWeek-int(first.Weekday())+7)%7 + (r.Week-1)*7
	last := time.Date(year, time.Month(r.Month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
	for d > last {
		d -= 7
	}
	return d
}

// transition is the instant (Unix seconds) the rule changes the clocks in year, read in the offset before it.
func transition(r tzRule, year, offBefore int) int64 {
	t := time.Date(year, time.Month(r.Month), ruleDay(r, year), r.Hour, r.Minute, 0, 0, time.UTC)
	return t.Unix() - int64(offBefore)
}

// offsetAt is the zone's offset, seconds east of UTC, at the instant t.
func (b tzBlob) offsetAt(t time.Time) int {
	std, dst := b.offsets()
	if !b.hasDST() {
		return std
	}
	y := t.UTC().Year()
	u := t.Unix()
	toDST := transition(b.Dst, y, std)
	toStd := transition(b.Std, y, dst)
	if toDST < toStd { // northern: daylight time in the middle of the year
		if u >= toDST && u < toStd {
			return dst
		}
		return std
	}
	if u >= toStd && u < toDST {
		return std
	}
	return dst
}

// wall is the local time of t in the zone, as a time in UTC with that clock reading.
func (b tzBlob) wall(t time.Time) time.Time {
	return t.UTC().Add(time.Duration(b.offsetAt(t)) * time.Second)
}

// fromWall is the instant a local clock reading (a time whose UTC fields are the reading) means in the zone.
func (b tzBlob) fromWall(w time.Time) time.Time {
	std, _ := b.offsets()
	guess := w.Add(-time.Duration(std) * time.Second)
	off := b.offsetAt(guess)
	t := w.Add(-time.Duration(off) * time.Second)
	if b.offsetAt(t) != off { // near a change: take the offset in force at the result
		t = w.Add(-time.Duration(b.offsetAt(t)) * time.Second)
	}
	return t
}

// blobFor is the zone loc in the year year: the offsets and the rules of its two changes in that year.
func blobFor(loc *time.Location, year int) tzBlob {
	if loc == nil {
		return utcBlob
	}
	start := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(year+1, 1, 1, 0, 0, 0, 0, time.UTC)
	type change struct {
		at          time.Time
		before, off int
		dst         bool
	}
	var changes []change
	t := start
	for i := 0; i < 16; i++ {
		_, zend := t.In(loc).ZoneBounds()
		if zend.IsZero() || !zend.Before(end) {
			break
		}
		_, before := t.In(loc).Zone()
		_, off := zend.In(loc).Zone()
		changes = append(changes, change{at: zend, before: before, off: off, dst: zend.In(loc).IsDST()})
		t = zend
	}
	_, janOff := start.In(loc).Zone()
	if len(changes) != 2 || changes[0].dst == changes[1].dst {
		_, off := time.Date(year, 7, 1, 0, 0, 0, 0, time.UTC).In(loc).Zone()
		if len(changes) == 0 {
			off = janOff
		}
		return tzBlob{Bias: -off / 60, StdName: zoneLabel(loc)}
	}
	var toStd, toDST change
	for _, c := range changes {
		if c.dst {
			toDST = c
		} else {
			toStd = c
		}
	}
	rule := func(c change) tzRule {
		w := c.at.Add(time.Duration(c.before) * time.Second).UTC()
		week := (w.Day()-1)/7 + 1
		if w.Day()+7 > time.Date(w.Year(), w.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day() {
			week = 5
		}
		return tzRule{Month: int(w.Month()), DayOfWeek: int(w.Weekday()), Week: week, Hour: w.Hour(), Minute: w.Minute()}
	}
	return tzBlob{Bias: -toStd.off / 60, StdName: zoneLabel(loc), Std: rule(toStd), Dst: rule(toDST),
		DstBias: -(toDST.off - toStd.off) / 60, DstName: zoneLabel(loc)}
}

func zoneLabel(loc *time.Location) string {
	if n := loc.String(); n != "Local" && n != "UTC" && len(n) <= 31 {
		return n
	}
	return ""
}

// sameRules compares two blobs without their names.
func sameRules(a, b tzBlob) bool {
	a.StdName, a.DstName, b.StdName, b.DstName = "", "", "", ""
	return a == b
}

// commonZones are tried, in order, for a blob whose name is not an IANA zone.
var commonZones = []string{
	"Europe/Copenhagen", "Europe/London", "Europe/Berlin", "Europe/Paris", "Europe/Helsinki", "Europe/Athens",
	"Europe/Lisbon", "Europe/Moscow", "Europe/Istanbul", "Atlantic/Reykjavik", "America/New_York",
	"America/Chicago", "America/Denver", "America/Phoenix", "America/Los_Angeles", "America/Anchorage",
	"Pacific/Honolulu", "America/Halifax", "America/St_Johns", "America/Sao_Paulo", "America/Argentina/Buenos_Aires",
	"America/Mexico_City", "America/Bogota", "America/Santiago", "America/Toronto", "America/Vancouver",
	"Africa/Johannesburg", "Africa/Lagos", "Africa/Cairo", "Africa/Nairobi", "Asia/Dubai", "Asia/Karachi",
	"Asia/Kolkata", "Asia/Kathmandu", "Asia/Dhaka", "Asia/Bangkok", "Asia/Shanghai", "Asia/Singapore",
	"Asia/Hong_Kong", "Asia/Tokyo", "Asia/Seoul", "Asia/Jerusalem", "Asia/Tehran", "Australia/Perth",
	"Australia/Adelaide", "Australia/Darwin", "Australia/Brisbane", "Australia/Sydney", "Australia/Hobart",
	"Pacific/Auckland", "Pacific/Fiji", "UTC",
}

// ianaFor finds an IANA zone with the blob's rules in year: its own name first, then commonZones; "" for none.
func ianaFor(b tzBlob, year int) string {
	for _, n := range []string{b.StdName, b.DstName} {
		if loc := ical.IANALocation(n); loc != nil && sameRules(blobFor(loc, year), b) {
			return loc.String()
		}
	}
	for _, n := range commonZones {
		if loc := ical.IANALocation(n); loc != nil && sameRules(blobFor(loc, year), b) {
			return loc.String()
		}
	}
	return ""
}

// vtimezone writes the blob as a VTIMEZONE named tzid, its rules starting in year.
func (b tzBlob) vtimezone(tzid string, year int) *ical.Component {
	std, dst := b.offsets()
	vtz := &ical.Component{Name: "VTIMEZONE", Props: []ical.Property{{Name: "TZID", Value: tzid}}}
	obs := func(name string, r tzRule, from, to int) *ical.Component {
		c := &ical.Component{Name: name}
		start := fmt.Sprintf("%04d0101T000000", min(max(year, 1601), 9999))
		if r.Month != 0 {
			start = fmt.Sprintf("%04d%02d%02dT%02d%02d00", min(max(year, 1601), 9999), r.Month, ruleDay(r, min(max(year, 1601), 9999)), r.Hour, r.Minute)
		}
		c.Props = append(c.Props, ical.Property{Name: "DTSTART", Value: start},
			ical.Property{Name: "TZOFFSETFROM", Value: utcOffset(from)}, ical.Property{Name: "TZOFFSETTO", Value: utcOffset(to)})
		if r.Month != 0 {
			n := r.Week
			if n == 5 {
				n = -1
			}
			day := [...]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}[r.DayOfWeek]
			c.Props = append(c.Props, ical.Property{Name: "RRULE", Value: fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d;BYDAY=%d%s", r.Month, n, day)})
		}
		return c
	}
	if !b.hasDST() {
		vtz.Children = append(vtz.Children, obs("STANDARD", tzRule{}, std, std))
		return vtz
	}
	vtz.Children = append(vtz.Children, obs("STANDARD", b.Std, dst, std), obs("DAYLIGHT", b.Dst, std, dst))
	return vtz
}

func utcOffset(sec int) string {
	sign := "+"
	if sec < 0 {
		sign, sec = "-", -sec
	}
	return fmt.Sprintf("%s%02d%02d", sign, sec/3600, sec/60%60)
}

// customTZID is the TZID of a blob that matches no IANA zone.
func (b tzBlob) customTZID() string {
	if n := strings.TrimSpace(b.StdName); n != "" && len(n) <= 60 && !strings.ContainsAny(n, "\";:,") {
		return n
	}
	std, _ := b.offsets()
	return "UTC" + utcOffset(std)
}
