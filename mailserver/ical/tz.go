package ical

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the IANA zones, so a TZID resolves the same in every image
)

// Time zones (M7.4, work item #459). A TZID is resolved, in this order:
//
//  1. as an IANA name in Go's zone database (embedded, so every build resolves the same), also after a vendor
//     prefix such as /mozilla.org/20050126_1/ or /freeassociation.sourceforge.net/Tzfile/ is taken off;
//  2. through the object's VTIMEZONE of that TZID: its X-LIC-LOCATION when that is an IANA name, else its own
//     STANDARD and DAYLIGHT observances, compiled into a zone (vtimezoneLocation);
//  3. not at all: the time is then read as a wall time whose instant lies within MaxUTCOffset of it.
//
// The database comes first because clients often send a VTIMEZONE that holds only the current rules (one
// observance of each kind from 1970 or 2007), and they themselves show the time by their own database: a
// VTIMEZONE is what makes a name no database knows (a Windows name such as "W. Europe Standard Time") exact.
//
// A wall time is turned into an instant by RFC 5545 section 3.3.5: a time that occurs twice (when the clocks go
// back) is the first of the two; one that does not occur (when they go forward) is read with the offset before
// the gap.

// Limits of a VTIMEZONE compiled into a zone.
const (
	// MaxZoneTransitions is the most changes of offset a VTIMEZONE may define up to ZoneHorizonYear; one with
	// more is not compiled and its times stay unresolved.
	MaxZoneTransitions = 5000
	// ZoneHorizonYear is the last year whose changes of offset are compiled from an observance's RRULE; after it
	// the last offset holds.
	ZoneHorizonYear = 2200
	// MaxUTCOffset is the furthest a wall time of an unresolved zone may lie from UTC: 14 hours, the largest
	// offset of any zone now (UTC+14; the smallest is UTC-12).
	MaxUTCOffset = 14 * 3600
	maxZoneCache = 512
	maxTZIDBytes = 255
)

// zoneCache holds compiled zones: IANA names by name, VTIMEZONEs by the hash of their content. Each map is
// emptied when it reaches maxZoneCache.
var zoneCache struct {
	sync.Mutex
	iana map[string]*time.Location
	vtz  map[[32]byte]*time.Location
}

// IANALocation resolves an IANA zone name, or a name with a vendor prefix ending in one, through Go's zone
// database. It is nil for anything else: a Windows name, "Local", a relative or odd path.
func IANALocation(tzid string) *time.Location {
	if tzid == "" || len(tzid) > maxTZIDBytes {
		return nil
	}
	if loc := ianaExact(tzid); loc != nil {
		return loc
	}
	// A vendor prefix: /<vendor>/<version>/Area/Location. Try the last two and three segments (one alone could be
	// a file such as localtime, not a zone).
	segs := strings.Split(strings.Trim(tzid, "/"), "/")
	for n := 2; n <= 3 && n < len(segs); n++ {
		if loc := ianaExact(strings.Join(segs[len(segs)-n:], "/")); loc != nil {
			return loc
		}
	}
	return nil
}

// ianaExact looks a name up as it is; only the characters IANA names use, and never "Local".
func ianaExact(name string) *time.Location {
	if name == "" || len(name) > 64 || name == "Local" || name[0] == '/' || strings.Contains(name, "..") {
		return nil
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '/' || c == '_' || c == '-' || c == '+') {
			return nil
		}
	}
	zoneCache.Lock()
	defer zoneCache.Unlock()
	if loc, ok := zoneCache.iana[name]; ok {
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		loc = nil
	}
	if zoneCache.iana == nil || len(zoneCache.iana) >= maxZoneCache {
		zoneCache.iana = map[string]*time.Location{}
	}
	zoneCache.iana[name] = loc
	return loc
}

// TimezoneLocation resolves a VTIMEZONE component: its TZID or X-LIC-LOCATION as an IANA name, else its
// observances compiled into a zone. It is nil when none of these works.
func TimezoneLocation(vtz *Component) *time.Location {
	if vtz == nil || vtz.Name != "VTIMEZONE" {
		return nil
	}
	if p := vtz.Prop("TZID"); p != nil {
		if loc := IANALocation(p.Value); loc != nil {
			return loc
		}
	}
	if p := vtz.Prop("X-LIC-LOCATION"); p != nil {
		if loc := IANALocation(p.Value); loc != nil {
			return loc
		}
	}
	key := hashComponent(vtz)
	zoneCache.Lock()
	loc, ok := zoneCache.vtz[key]
	zoneCache.Unlock()
	if ok {
		return loc
	}
	loc, err := vtimezoneLocation(vtz)
	if err != nil {
		loc = nil
	}
	zoneCache.Lock()
	if zoneCache.vtz == nil || len(zoneCache.vtz) >= maxZoneCache {
		zoneCache.vtz = map[[32]byte]*time.Location{}
	}
	zoneCache.vtz[key] = loc
	zoneCache.Unlock()
	return loc
}

// hashComponent is a hash of a component's whole content, names, parameters and values with their lengths.
func hashComponent(c *Component) [32]byte {
	h := sha256.New()
	var n [8]byte
	put := func(s string) {
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	var walk func(*Component)
	walk = func(c *Component) {
		put("B" + c.Name)
		for _, p := range c.Props {
			put(p.Name)
			for _, prm := range p.Params {
				put(prm.Name)
				for _, v := range prm.Values {
					put(v)
				}
			}
			put(p.Value)
		}
		for _, ch := range c.Children {
			walk(ch)
		}
		put("E")
	}
	walk(c)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// Zones resolves the TZIDs of one object, with the zone a floating time is read in (nil: none).
type Zones struct {
	vtz      map[string]*Component
	resolved map[string]*time.Location
	// Floating is the zone of floating times and dates (CalDAV: the query's or the calendar's time zone), or nil.
	Floating *time.Location
}

// NewZones collects the VTIMEZONEs of cal; floating may be nil.
func NewZones(cal *Component, floating *time.Location) *Zones {
	z := &Zones{vtz: map[string]*Component{}, resolved: map[string]*time.Location{}, Floating: floating}
	if cal != nil {
		for _, c := range cal.ChildrenNamed("VTIMEZONE") {
			if p := c.Prop("TZID"); p != nil {
				if _, dup := z.vtz[p.Value]; !dup {
					z.vtz[p.Value] = c
				}
			}
		}
	}
	return z
}

// Location resolves a TZID by the order at the top of this file, or nil.
func (z *Zones) Location(tzid string) *time.Location {
	if loc, ok := z.resolved[tzid]; ok {
		return loc
	}
	loc := IANALocation(tzid)
	if loc == nil {
		if c := z.vtz[tzid]; c != nil {
			loc = TimezoneLocation(c)
		}
	}
	if len(z.resolved) < 1024 {
		z.resolved[tzid] = loc
	}
	return loc
}

// Instant is the Unix second a DATE or DATE-TIME means (a date: its midnight, which is floating). exact is false
// when it cannot be known: a floating time without a floating zone, a TZID that does not resolve, or a floating
// zone more than MaxUTCOffset from UTC at that time. Then t is the wall time read as UTC, and the instant lies
// within MaxUTCOffset of it.
func (z *Zones) Instant(dt DateTime) (t int64, exact bool) {
	wall := dt.wall()
	switch {
	case dt.UTC:
		return wall, true
	case dt.TZID != "" && !dt.DateOnly:
		if loc := z.Location(dt.TZID); loc != nil {
			return LocalToUTC(loc, wall), true
		}
		return wall, false
	case z != nil && z.Floating != nil:
		t := LocalToUTC(z.Floating, wall)
		if d := t - wall; d <= MaxUTCOffset && d >= -MaxUTCOffset {
			return t, true
		}
	}
	return wall, false
}

// wall is the date and time read as UTC, in Unix seconds; a leap second counts as second 59.
func (d DateTime) wall() int64 {
	return civilDays(d.Year, d.Month, d.Day)*86400 + int64(d.Hour*3600+d.Minute*60+min(d.Second, 59))
}

// LocalToUTC is the instant a wall time (Unix seconds of the wall time read as UTC) means in loc, by RFC 5545
// section 3.3.5: the first of two instants, and in a gap the offset before the gap.
func LocalToUTC(loc *time.Location, wall int64) int64 {
	const window = 26 * 3600 // offsets are below 24 hours, so every instant of wall lies within this
	t := wall - window
	best, found := int64(0), false
	gap, hasGap := int64(0), false
	for i := 0; i < 64; i++ {
		tt := time.Unix(t, 0).In(loc)
		_, off := tt.Zone()
		start, end := tt.ZoneBounds()
		c := wall - int64(off)
		if (start.IsZero() || c >= start.Unix()) && (end.IsZero() || c < end.Unix()) && (!found || c < best) {
			best, found = c, true
		}
		if end.IsZero() || end.Unix() > wall+window {
			break
		}
		e := end.Unix()
		_, next := time.Unix(e, 0).In(loc).Zone()
		// Clocks going forward at e leave out the wall times [e+off, e+next): read them with off.
		if next > off && wall >= e+int64(off) && wall < e+int64(next) && !hasGap {
			gap, hasGap = c, true
		}
		t = e
	}
	switch {
	case found:
		return best
	case hasGap:
		return gap
	}
	_, off := time.Unix(wall, 0).In(loc).Zone()
	return wall - int64(off)
}

// FromUnix is the UTC DATE-TIME of a Unix second.
func FromUnix(t int64) DateTime {
	u := time.Unix(t, 0).UTC()
	return DateTime{Year: u.Year(), Month: int(u.Month()), Day: u.Day(), Hour: u.Hour(), Minute: u.Minute(), Second: u.Second(), UTC: true}
}

var errZone = errors.New("ical: the time zone cannot be compiled")

// zoneType is one kind of local time a VTIMEZONE defines.
type zoneType struct {
	off  int
	dst  bool
	name string
}

// vtimezoneLocation compiles a VTIMEZONE's observances into a zone: every onset (DTSTART, each RDATE and each
// instance of the RRULE up to ZoneHorizonYear) is the instant its local time means at TZOFFSETFROM, after which
// TZOFFSETTO holds. Before the first onset the first observance's TZOFFSETFROM holds.
func vtimezoneLocation(vtz *Component) (*time.Location, error) {
	type onset struct {
		at int64
		zoneType
	}
	var onsets []onset
	horizon := civilDays(ZoneHorizonYear+1, 1, 1) * 86400
	budget := maxRecurSteps
	for _, obs := range vtz.Children {
		if obs.Name != "STANDARD" && obs.Name != "DAYLIGHT" {
			continue
		}
		fp, tp, sp := obs.Prop("TZOFFSETFROM"), obs.Prop("TZOFFSETTO"), obs.Prop("DTSTART")
		if fp == nil || tp == nil || sp == nil {
			return nil, errZone
		}
		from, err1 := ParseUTCOffset(fp.Value)
		to, err2 := ParseUTCOffset(tp.Value)
		start, err3 := sp.DateTime()
		if err1 != nil || err2 != nil || err3 != nil || start.DateOnly || start.UTC || start.TZID != "" {
			return nil, errZone
		}
		zt := zoneType{off: to, dst: obs.Name == "DAYLIGHT", name: zoneName(obs, to)}
		add := func(at int64) error {
			if len(onsets) >= MaxZoneTransitions {
				return errZone
			}
			onsets = append(onsets, onset{at, zt})
			return nil
		}
		if err := add(start.wall() - int64(from)); err != nil {
			return nil, err
		}
		for _, p := range obs.PropsNamed("RDATE") {
			vals, err := rdateValues(p)
			if err != nil {
				return nil, errZone
			}
			for _, v := range vals {
				at := v.Start.wall()
				if !v.Start.UTC {
					at -= int64(from)
				}
				if err := add(at); err != nil {
					return nil, err
				}
			}
		}
		if p := obs.Prop("RRULE"); p != nil {
			r, err := ParseRecur(p.Value)
			if err != nil {
				return nil, errZone
			}
			fixed := time.FixedZone("", from)
			it := newRuleIter(r, start, func(d DateTime) (int64, bool) {
				if d.UTC {
					return d.wall(), true
				}
				return LocalToUTC(fixed, d.wall()), true
			}, &budget)
			for {
				w, ok, err := it.next()
				if err != nil {
					return nil, errZone
				}
				if !ok || w-int64(from) >= horizon {
					break
				}
				if w == start.wall() {
					continue // DTSTART, added above
				}
				if err := add(w - int64(from)); err != nil {
					return nil, err
				}
			}
		}
	}
	if len(onsets) == 0 {
		return nil, errZone
	}
	sort.SliceStable(onsets, func(i, j int) bool { return onsets[i].at < onsets[j].at })
	// Before the first onset: its TZOFFSETFROM. Find it again from the observance that made the first onset.
	first := initialType(vtz, onsets[0].at)
	types := []zoneType{first} // type 0 is used by no transition, so Go takes it for the time before the first
	index := map[zoneType]int{}
	var trans []int64
	var idx []byte
	for i, o := range onsets {
		if i+1 < len(onsets) && onsets[i+1].at == o.at {
			continue // two onsets at one instant: the later one written wins
		}
		k, ok := index[o.zoneType]
		if !ok {
			if len(types) >= 255 {
				return nil, errZone
			}
			k = len(types)
			types = append(types, o.zoneType)
			index[o.zoneType] = k
		}
		trans = append(trans, o.at)
		idx = append(idx, byte(k))
	}
	data := tzif(types, trans, idx)
	name := "VTIMEZONE"
	if p := vtz.Prop("TZID"); p != nil {
		name = p.Value
	}
	return time.LoadLocationFromTZData(name, data)
}

// initialType is the local time before the first onset: the TZOFFSETFROM of the observance with that onset.
func initialType(vtz *Component, firstAt int64) zoneType {
	for _, obs := range vtz.Children {
		fp, sp := obs.Prop("TZOFFSETFROM"), obs.Prop("DTSTART")
		if fp == nil || sp == nil {
			continue
		}
		from, err1 := ParseUTCOffset(fp.Value)
		start, err2 := sp.DateTime()
		if err1 == nil && err2 == nil && start.wall()-int64(from) == firstAt {
			return zoneType{off: from, name: offsetName(from)}
		}
	}
	return zoneType{name: "UTC"}
}

// zoneName is an observance's TZNAME when it is a plain abbreviation, else the offset written out.
func zoneName(obs *Component, off int) string {
	if p := obs.Prop("TZNAME"); p != nil && len(p.Value) >= 2 && len(p.Value) <= 16 {
		ok := true
		for i := 0; i < len(p.Value); i++ {
			c := p.Value[i]
			if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '-') {
				ok = false
				break
			}
		}
		if ok {
			return p.Value
		}
	}
	return offsetName(off)
}

func offsetName(off int) string {
	sign := byte('+')
	if off < 0 {
		sign, off = '-', -off
	}
	b := []byte{sign, byte('0' + off/36000), byte('0' + off/3600%10), byte('0' + off/600%6), byte('0' + off/60%10)}
	return string(b)
}

// tzif writes a version 2 TZif file (RFC 8536) with no data in its version 1 part, 64-bit transitions, no leap
// seconds and no footer rule: after the last transition its type holds.
func tzif(types []zoneType, trans []int64, idx []byte) []byte {
	var chars []byte
	nameAt := map[string]int{}
	for _, t := range types {
		if _, ok := nameAt[t.name]; !ok {
			nameAt[t.name] = len(chars)
			chars = append(append(chars, t.name...), 0)
		}
	}
	var b []byte
	header := func(timecnt, typecnt, charcnt int) {
		b = append(b, "TZif2"...)
		b = append(b, make([]byte, 15)...)
		for _, n := range []int{0, 0, 0, timecnt, typecnt, charcnt} { // isutcnt, isstdcnt, leapcnt, ...
			b = binary.BigEndian.AppendUint32(b, uint32(n))
		}
	}
	// Version 1 part: one type, no transitions.
	header(0, 1, 1)
	b = append(b, 0, 0, 0, 0, 0, 0, 0)
	// Version 2 part.
	header(len(trans), len(types), len(chars))
	for _, t := range trans {
		b = binary.BigEndian.AppendUint64(b, uint64(t))
	}
	b = append(b, idx...)
	for _, t := range types {
		b = binary.BigEndian.AppendUint32(b, uint32(int32(t.off)))
		dst := byte(0)
		if t.dst {
			dst = 1
		}
		b = append(b, dst, byte(nameAt[t.name]))
	}
	b = append(b, chars...)
	return append(b, '\n', '\n')
}
