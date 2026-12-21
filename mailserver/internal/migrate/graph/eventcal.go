// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// The conversion of a Microsoft 365 event (Graph's event resource, v1.0) to one iCalendar object (RFC 5545), as
// the calendar stores it: one UID, no METHOD (#1697 S3a; the plan's decisions 7 to 12). A pure function: Graph's
// JSON in, the object out, no network.
//
//	iCalUId (the series master's for a series)   UID (else one drawn from the immutable id)
//	start, end, isAllDay     DTSTART, DTEND (a date for an all-day event)
//	originalStartTimeZone, recurrence.range.recurrenceTimeZone   the TZID, as the IANA zone of the Windows name
//	recurrence               RRULE (the six patterns of Microsoft; a relative one of several days with BYSETPOS)
//	cancelledOccurrences     EXDATE
//	exceptionOccurrences     a VEVENT with RECURRENCE-ID each (one that is cancelled: EXDATE)
//	subject, body            SUMMARY, DESCRIPTION (HTML as text)
//	location, locations      LOCATION (else the online meeting's link)
//	onlineMeeting.joinUrl    a line of DESCRIPTION
//	categories               CATEGORIES
//	sensitivity              CLASS (private PRIVATE, confidential CONFIDENTIAL)
//	showAs                   TRANSP (free TRANSPARENT), X-MICROSOFT-CDO-BUSYSTATUS (Outlook's own)
//	importance               PRIORITY (high 1, low 9)
//	isCancelled              STATUS:CANCELLED
//	organizer, attendees     ORGANIZER, ATTENDEE with ROLE, CUTYPE and PARTSTAT, as data: nothing is sent
//	isReminderOn, reminderMinutesBeforeStart   one VALARM, ACTION:DISPLAY
//	createdDateTime, lastModifiedDateTime      CREATED, LAST-MODIFIED and DTSTAMP
//	hasAttachments           not brought: a line of DESCRIPTION says so
//
// Times. The instant is exact and the wall time is kept: a time is read in the zone Graph gives it (the reader asks
// for UTC) and written in the zone the event was made in, when that zone resolves (an IANA name, or a Windows name
// through the CLDR table, ical.WindowsZone). A series repeats in local time, so it is written in its zone too. A
// zone that does not resolve (Outlook's tzone://Microsoft/Custom) leaves the event at its instants in UTC: exact
// for a single event, while a series then repeats in UTC across a change of daylight saving time. It is named
// (lossZone).
//
// Nothing is dropped in silence: what could not be converted is left out of the object and counted in Lost, by a
// fixed name the import's report shows. An event that cannot be converted at all is an *eventError with a fixed
// reason. The object is the same bytes for the same event, so what did not change at Microsoft is not written again.

// eventProdID is the PRODID of an imported object.
const eventProdID = "-//Mailkern//Microsoft 365 import//EN"

// Limits of the text of an imported event: room for what a person writes, far within ical's line limit.
const (
	maxEventDescription = 60_000
	maxEventText        = 4096
	maxEventName        = 256
	maxEventCategories  = 50
	maxReminderMinutes  = 9_999_999 // the most digits a DURATION number may have in ical
)

// What an object leaves out or does not keep exactly, by the name the report counts it under.
type eventLoss string

const (
	// lossPattern: the series' repeat could not be converted; its first occurrence is stored on its own.
	lossPattern eventLoss = "recurrence_pattern"
	// lossException: a changed occurrence of a series could not be converted and is left out.
	lossException eventLoss = "exception"
	// lossCancelled: a cancelled occurrence of a series could not be read, so it still shows.
	lossCancelled eventLoss = "cancelled_occurrence"
	// lossAttachments: attachments not brought, one count per attachment (per event when the number is unknown).
	lossAttachments eventLoss = "attachments"
	// lossZone: a time zone that does not resolve; the times are stored at their instants in UTC.
	lossZone eventLoss = "time_zone"
	// lossDescription: a description longer than maxEventDescription, cut.
	lossDescription eventLoss = "description_cut"
)

// Why an event is not converted at all.
const (
	// reasonMalformed: no start, a time that does not read, or neither iCalUId nor id.
	reasonMalformed = "malformed"
	// reasonOccurrence: an occurrence or exception on its own; it belongs to its series master's object.
	reasonOccurrence = "occurrence"
	// reasonInvalid: the object made does not read back or is not valid (a fault of the conversion).
	reasonInvalid = "invalid"
)

type eventError struct{ Reason string }

func (e *eventError) Error() string { return "graph: the event cannot be converted: " + e.Reason }

// eventObject is one converted event: the calendar object and what it left out.
type eventObject struct {
	UID  string
	Data []byte
	Lost map[eventLoss]int
}

func (o *eventObject) lose(l eventLoss, n int) {
	if n > 0 {
		o.Lost[l] += n
	}
}

type wireDateTimeZone struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

type wireRecipient struct {
	EmailAddress wireEmail `json:"emailAddress"`
}

type wireResponse struct {
	Response string `json:"response"`
}

type wireAttendee struct {
	Type         string       `json:"type"`
	EmailAddress wireEmail    `json:"emailAddress"`
	Status       wireResponse `json:"status"`
}

type wireOnlineMeeting struct {
	JoinURL string `json:"joinUrl"`
}

type wireLocation struct {
	DisplayName string `json:"displayName"`
}

type wireBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

type wirePattern struct {
	Type           string   `json:"type"`
	Interval       int      `json:"interval"`
	Month          int      `json:"month"`
	DayOfMonth     int      `json:"dayOfMonth"`
	DaysOfWeek     []string `json:"daysOfWeek"`
	FirstDayOfWeek string   `json:"firstDayOfWeek"`
	Index          string   `json:"index"`
}

type wireRange struct {
	Type                string `json:"type"`
	StartDate           string `json:"startDate"`
	EndDate             string `json:"endDate"`
	RecurrenceTimeZone  string `json:"recurrenceTimeZone"`
	NumberOfOccurrences int    `json:"numberOfOccurrences"`
}

type wireRecurrence struct {
	Pattern wirePattern `json:"pattern"`
	Range   wireRange   `json:"range"`
}

type wireEvent struct {
	ID                         string             `json:"id"`
	ChangeKey                  string             `json:"changeKey"`
	ICalUID                    string             `json:"iCalUId"`
	Type                       string             `json:"type"`
	SeriesMasterID             string             `json:"seriesMasterId"`
	Subject                    string             `json:"subject"`
	Body                       *wireBody          `json:"body"`
	Start                      *wireDateTimeZone  `json:"start"`
	End                        *wireDateTimeZone  `json:"end"`
	OriginalStart              string             `json:"originalStart"`
	OriginalStartTimeZone      string             `json:"originalStartTimeZone"`
	OriginalEndTimeZone        string             `json:"originalEndTimeZone"`
	IsAllDay                   bool               `json:"isAllDay"`
	IsCancelled                bool               `json:"isCancelled"`
	Sensitivity                string             `json:"sensitivity"`
	ShowAs                     string             `json:"showAs"`
	Importance                 string             `json:"importance"`
	IsReminderOn               bool               `json:"isReminderOn"`
	ReminderMinutesBeforeStart int                `json:"reminderMinutesBeforeStart"`
	Organizer                  *wireRecipient     `json:"organizer"`
	Attendees                  []wireAttendee     `json:"attendees"`
	Location                   *wireLocation      `json:"location"`
	Locations                  []wireLocation     `json:"locations"`
	OnlineMeeting              *wireOnlineMeeting `json:"onlineMeeting"`
	Categories                 []string           `json:"categories"`
	HasAttachments             bool               `json:"hasAttachments"`
	CreatedDateTime            string             `json:"createdDateTime"`
	LastModifiedDateTime       string             `json:"lastModifiedDateTime"`
	Recurrence                 *wireRecurrence    `json:"recurrence"`
	CancelledOccurrences       []string           `json:"cancelledOccurrences"`
	ExceptionOccurrences       []wireEvent        `json:"exceptionOccurrences"`
}

// eventUID is the UID of an event without an iCalUId, drawn from its immutable id.
func eventUID(id string) string {
	sum := sha256.Sum256([]byte("mailkern microsoft365 event v1\x00" + id))
	sum[6] = sum[6]&0x0f | 0x80 // version 8 (RFC 9562 section 5.8)
	sum[8] = sum[8]&0x3f | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// zone is where a time is written: loc with its IANA name as TZID, or UTC (loc nil). exact is false when the zone
// the event names did not resolve, so UTC stands in for it.
type zone struct {
	loc   *time.Location
	exact bool
}

// utcNames are the names of UTC itself, which is written with Z rather than as a TZID.
var utcNames = []string{"UTC", "Etc/UTC", "Etc/GMT", "GMT", "Etc/Universal", "Universal", "Etc/Zulu", "Zulu", "UCT",
	"Etc/UCT", "Etc/GMT0", "Etc/GMT+0", "Etc/GMT-0", "GMT0", "GMT+0", "GMT-0", "Etc/Greenwich", "Greenwich"}

// graphZone resolves a zone name as Graph writes it: an IANA name, a Windows name (CLDR) or UTC. ok is false for
// "" and for a name that does not resolve (tzone://Microsoft/Custom, a name the table lacks).
func graphZone(name string) (z zone, ok bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return zone{}, false
	}
	if strings.EqualFold(name, "tzone://Microsoft/Utc") {
		return zone{exact: true}, true
	}
	loc := ical.IANALocation(name)
	if loc == nil {
		if iana := ical.WindowsZone(name); iana != "" {
			loc = ical.IANALocation(iana)
		}
	}
	if loc == nil {
		return zone{}, false
	}
	if slices.Contains(utcNames, loc.String()) {
		return zone{exact: true}, true
	}
	return zone{loc: loc, exact: true}, true
}

func (z zone) location() *time.Location {
	if z.loc == nil {
		return time.UTC
	}
	return z.loc
}

// dateTime is a DATE-TIME property of the instant t (Unix seconds), in the zone.
func (z zone) dateTime(name string, t int64) ical.Property {
	if z.loc == nil {
		return ical.Property{Name: name, Value: time.Unix(t, 0).UTC().Format("20060102T150405Z")}
	}
	return ical.Property{Name: name, Params: []ical.Param{{Name: "TZID", Values: []string{z.loc.String()}}},
		Value: time.Unix(t, 0).In(z.loc).Format("20060102T150405")}
}

// day is the date the instant t falls on in the zone (days since 1970-01-01). Where the zone is not known, an
// all-day time (midnight somewhere, so within 14 hours of a UTC midnight) is taken to the nearest UTC midnight.
func (z zone) day(t int64) int64 {
	if !z.exact {
		t += 12 * 3600
	} else {
		_, off := time.Unix(t, 0).In(z.location()).Zone()
		t += int64(off)
	}
	return floorDiv(t, 86400)
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

func dateValue(day int64) string { return time.Unix(day*86400, 0).UTC().Format("20060102") }

func dateProp(name string, day int64) ical.Property {
	return ical.Property{Name: name, Params: []ical.Param{{Name: "VALUE", Values: []string{"DATE"}}}, Value: dateValue(day)}
}

// Times Mailkern writes: years 1 to 9999, a day of margin for a zone's offset.
var (
	minTime = time.Date(1, 1, 2, 0, 0, 0, 0, time.UTC).Unix()
	maxTime = time.Date(9999, 12, 30, 0, 0, 0, 0, time.UTC).Unix()
)

// graphWall reads Graph's dateTime ("2026-01-14T09:00:00.0000000", no offset) as a wall time: Unix seconds of it
// read as UTC.
func graphWall(s string) (int64, bool) {
	t, err := time.Parse("2006-01-02T15:04:05", strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	w := t.Unix()
	return w, w >= minTime && w <= maxTime
}

// graphInstant is the instant of a dateTimeTimeZone, in Unix seconds.
func graphInstant(d *wireDateTimeZone) (int64, bool) {
	if d == nil {
		return 0, false
	}
	wall, ok := graphWall(d.DateTime)
	if !ok {
		return 0, false
	}
	z, ok := graphZone(d.TimeZone)
	if !ok {
		return 0, false
	}
	return ical.LocalToUTC(z.location(), wall), true
}

// graphOffsetTime reads an RFC 3339 time (originalStart, createdDateTime), in Unix seconds.
func graphOffsetTime(s string) (int64, bool) {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	u := t.Unix()
	return u, u >= minTime && u <= maxTime
}

// eventFromJSON reads one event as Graph sends it and converts it (eventCalendar).
func eventFromJSON(data []byte, attachments int) (*eventObject, error) {
	var e wireEvent
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, &eventError{reasonMalformed}
	}
	return eventCalendar(&e, attachments)
}

// plainUID tells whether an iCalUId can be the UID as it is: 1 to ical.MaxUIDBytes of UTF-8 printable characters,
// without white space at either end and without a character a TEXT value escapes. Outlook's are hexadecimal.
func plainUID(s string) bool {
	if s == "" || len(s) > ical.MaxUIDBytes || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' || r == ';' || r == ',' {
			return false
		}
	}
	return true
}

// eventCalendar converts an event: a single event or a series master with its exceptionOccurrences and
// cancelledOccurrences. attachments is how many attachments the event has (0 when hasAttachments is set and the
// number is unknown).
func eventCalendar(e *wireEvent, attachments int) (*eventObject, error) {
	if e == nil {
		return nil, &eventError{reasonMalformed}
	}
	if e.Type == "occurrence" || e.Type == "exception" {
		return nil, &eventError{reasonOccurrence}
	}
	uid := e.ICalUID
	if !plainUID(uid) {
		if strings.TrimSpace(e.ID) == "" {
			return nil, &eventError{reasonMalformed}
		}
		uid = eventUID(e.ID)
	}
	out := &eventObject{UID: uid, Lost: map[eventLoss]int{}}
	series := e.Recurrence != nil

	zname := e.OriginalStartTimeZone
	if series && strings.TrimSpace(e.Recurrence.Range.RecurrenceTimeZone) != "" {
		zname = e.Recurrence.Range.RecurrenceTimeZone
	}
	// The zone the event was made in; else the zone of its start as Graph gave it when that is a real one (not UTC);
	// else UTC, with an all-day time taken to the nearest midnight.
	z, ok := graphZone(zname)
	if !ok {
		if strings.TrimSpace(zname) != "" {
			out.lose(lossZone, 1)
		}
		z = zone{}
		if e.Start != nil {
			if sz, ok := graphZone(e.Start.TimeZone); ok && sz.loc != nil {
				z = sz
			}
		}
	}

	master, start, err := eventComponent(e, uid, z, attachments, out)
	if err != nil {
		return nil, err
	}
	cal := &ical.Component{Name: "VCALENDAR", Props: []ical.Property{{Name: "VERSION", Value: "2.0"}, {Name: "PRODID", Value: eventProdID}}}
	cal.Children = append(cal.Children, master)

	if series {
		rule, ok := recurRule(e.Recurrence, e.IsAllDay, z)
		if !ok {
			out.lose(lossPattern, 1)
		} else {
			master.Props = append(master.Props, ical.Property{Name: "RRULE", Value: rule})
			overrides := seriesChanges(e, uid, z, start, master, out)
			cal.Children = append(cal.Children, overrides...)
		}
	}

	data, err := cal.Encode()
	if err != nil {
		return nil, &eventError{reasonInvalid}
	}
	// what is stored must read back: the calendar checks it again
	parsed, err := ical.Parse(data)
	if err == nil {
		err = ical.Validate(parsed)
	}
	if err != nil {
		return nil, &eventError{reasonInvalid}
	}
	out.Data = data
	return out, nil
}

// seriesChanges adds an EXDATE to master for each cancelled occurrence and returns a VEVENT with RECURRENCE-ID for
// each changed one. start is the master's start (Unix seconds).
func seriesChanges(e *wireEvent, uid string, z zone, start int64, master *ical.Component, out *eventObject) []*ical.Component {
	// The time of day of the series, in its zone: a cancelled occurrence is named by its date only.
	loc := z.location()
	ms := time.Unix(start, 0).In(loc)
	if !z.exact {
		ms = time.Unix(start, 0).UTC()
	}
	secondOfDay := int64(ms.Hour()*3600 + ms.Minute()*60 + ms.Second())

	// An occurrence is keyed by its date in an all-day series, else by its instant.
	key := func(at int64) int64 {
		if e.IsAllDay {
			return z.day(at)
		}
		return at
	}
	excluded := map[int64]bool{}
	var exdates []int64
	exclude := func(k int64) {
		if !excluded[k] {
			excluded[k] = true
			exdates = append(exdates, k)
		}
	}
	for _, c := range e.CancelledOccurrences {
		day, ok := occurrenceDate(c)
		switch {
		case !ok:
			out.lose(lossCancelled, 1)
		case e.IsAllDay:
			exclude(day)
		case z.loc == nil:
			exclude(day*86400 + secondOfDay)
		default:
			exclude(ical.LocalToUTC(loc, day*86400+secondOfDay))
		}
	}

	type change struct {
		at   int64
		comp *ical.Component
	}
	var changes []change
	seen := map[int64]bool{}
	for i := range e.ExceptionOccurrences {
		x := &e.ExceptionOccurrences[i]
		at, ok := graphOffsetTime(x.OriginalStart)
		if !ok {
			out.lose(lossException, 1)
			continue
		}
		if x.IsCancelled {
			exclude(key(at))
			continue
		}
		if seen[key(at)] {
			out.lose(lossException, 1)
			continue
		}
		xz, ok := graphZone(x.OriginalStartTimeZone)
		if !ok {
			xz = z
		}
		comp, _, err := eventComponent(x, uid, xz, 0, out)
		if err != nil {
			out.lose(lossException, 1)
			continue
		}
		seen[key(at)] = true
		var rid ical.Property
		if e.IsAllDay {
			rid = dateProp("RECURRENCE-ID", z.day(at))
		} else {
			rid = z.dateTime("RECURRENCE-ID", at)
		}
		// RECURRENCE-ID right after UID, where people look for it
		comp.Props = slices.Insert(comp.Props, 1, rid)
		changes = append(changes, change{at, comp})
	}

	slices.Sort(exdates)
	for _, k := range exdates {
		if e.IsAllDay {
			master.Props = append(master.Props, dateProp("EXDATE", k))
		} else {
			master.Props = append(master.Props, z.dateTime("EXDATE", k))
		}
	}
	slices.SortFunc(changes, func(a, b change) int { return cmp.Compare(a.at, b.at) })
	comps := make([]*ical.Component, len(changes))
	for i, c := range changes {
		comps[i] = c.comp
	}
	return comps
}

// occurrenceDate reads the date at the end of a cancelled occurrence's id ("OID.<id>.2026-01-21"), in days since
// 1970-01-01.
func occurrenceDate(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	i := strings.LastIndexByte(s, '.')
	t, err := time.Parse("2006-01-02", s[i+1:])
	if err != nil || t.Year() < 2 || t.Year() > 9998 {
		return 0, false
	}
	return t.Unix() / 86400, true
}

// eventComponent writes the VEVENT of one event (a single event, a series master or an exception), without RRULE
// and RECURRENCE-ID, and returns its start.
func eventComponent(e *wireEvent, uid string, z zone, attachments int, out *eventObject) (*ical.Component, int64, error) {
	start, ok := graphInstant(e.Start)
	if !ok {
		return nil, 0, &eventError{reasonMalformed}
	}
	end, ok := graphInstant(e.End)
	if !ok || end < start {
		end = start
	}
	c := &ical.Component{Name: "VEVENT"}
	add := func(name, value string, params ...ical.Param) {
		c.Props = append(c.Props, ical.Property{Name: name, Params: params, Value: value})
	}
	text := func(name, value string, max int) {
		if v := cleanText(value, max); v != "" {
			add(name, ical.EscapeText(v))
		}
	}
	utc := func(t int64) string { return time.Unix(t, 0).UTC().Format("20060102T150405Z") }

	add("UID", uid)
	created, hasCreated := graphOffsetTime(e.CreatedDateTime)
	modified, hasModified := graphOffsetTime(e.LastModifiedDateTime)
	switch {
	case hasModified:
		add("DTSTAMP", utc(modified))
	case hasCreated:
		add("DTSTAMP", utc(created))
	default:
		add("DTSTAMP", utc(start))
	}
	if e.IsAllDay {
		sd, ed := z.day(start), z.day(end)
		if ed <= sd {
			ed = sd + 1
		}
		c.Props = append(c.Props, dateProp("DTSTART", sd), dateProp("DTEND", ed))
	} else {
		ez, ok := graphZone(e.OriginalEndTimeZone)
		if !ok || !z.exact {
			ez = z
		}
		c.Props = append(c.Props, z.dateTime("DTSTART", start), ez.dateTime("DTEND", end))
	}
	if hasCreated {
		add("CREATED", utc(created))
	}
	if hasModified {
		add("LAST-MODIFIED", utc(modified))
	}
	text("SUMMARY", e.Subject, maxEventText)

	join := ""
	if e.OnlineMeeting != nil {
		join = cleanText(e.OnlineMeeting.JoinURL, maxEventText)
	}
	var where []string
	if e.Location != nil {
		if v := cleanText(e.Location.DisplayName, maxEventText); v != "" {
			where = append(where, v)
		}
	}
	for _, l := range e.Locations {
		if v := cleanText(l.DisplayName, maxEventText); v != "" && !slices.Contains(where, v) {
			where = append(where, v)
		}
	}
	if len(where) == 0 && join != "" {
		where = append(where, join)
	}
	text("LOCATION", strings.Join(where, "; "), maxEventText)

	desc := ""
	if e.Body != nil {
		desc = e.Body.Content
		if strings.EqualFold(e.Body.ContentType, "html") {
			desc = mailtext.HTMLToLines(desc)
		}
	}
	if full := cleanText(desc, math.MaxInt);len(full) > maxEventDescription {
		out.lose(lossDescription, 1)
		desc = cleanText(full, maxEventDescription)
	} else {
		desc = full
	}
	var notes []string
	if join != "" && !strings.Contains(desc, join) {
		notes = append(notes, "Online meeting: "+join)
	}
	switch {
	case attachments == 1:
		notes = append(notes, "1 attachment of this event was not brought across from Microsoft 365.")
	case attachments > 1:
		notes = append(notes, strconv.Itoa(attachments)+" attachments of this event were not brought across from Microsoft 365.")
	case e.HasAttachments:
		notes = append(notes, "The attachments of this event were not brought across from Microsoft 365.")
	}
	if attachments > 0 {
		out.lose(lossAttachments, attachments)
	} else if e.HasAttachments {
		out.lose(lossAttachments, 1)
	}
	if len(notes) > 0 {
		if desc != "" {
			desc += "\n\n"
		}
		desc += strings.Join(notes, "\n")
	}
	if desc != "" {
		add("DESCRIPTION", ical.EscapeText(desc))
	}

	var cats []string
	for _, v := range e.Categories {
		if v = cleanText(v, maxEventName); v != "" && !slices.Contains(cats, ical.EscapeText(v)) && len(cats) < maxEventCategories {
			cats = append(cats, ical.EscapeText(v))
		}
	}
	if len(cats) > 0 {
		add("CATEGORIES", strings.Join(cats, ","))
	}
	switch e.Sensitivity {
	case "private":
		add("CLASS", "PRIVATE")
	case "confidential":
		add("CLASS", "CONFIDENTIAL")
	}
	if busy := busyStatus(e.ShowAs); busy != "" {
		if busy == "FREE" {
			add("TRANSP", "TRANSPARENT")
		} else {
			add("TRANSP", "OPAQUE")
		}
		add("X-MICROSOFT-CDO-BUSYSTATUS", busy)
	}
	switch e.Importance {
	case "high":
		add("PRIORITY", "1")
	case "low":
		add("PRIORITY", "9")
	}
	if e.IsCancelled {
		add("STATUS", "CANCELLED")
	}
	if e.Organizer != nil {
		if addr, ok := mailAddress(e.Organizer.EmailAddress.Address); ok {
			add("ORGANIZER", "mailto:"+addr, nameParam(e.Organizer.EmailAddress.Name)...)
		}
	}
	for _, a := range e.Attendees {
		addr, ok := mailAddress(a.EmailAddress.Address)
		if !ok {
			continue
		}
		params := nameParam(a.EmailAddress.Name)
		switch a.Type {
		case "optional":
			params = append(params, ical.Param{Name: "ROLE", Values: []string{"OPT-PARTICIPANT"}})
		case "resource":
			params = append(params, ical.Param{Name: "CUTYPE", Values: []string{"RESOURCE"}},
				ical.Param{Name: "ROLE", Values: []string{"NON-PARTICIPANT"}})
		default:
			params = append(params, ical.Param{Name: "ROLE", Values: []string{"REQ-PARTICIPANT"}})
		}
		if ps := partStat(a.Status.Response); ps != "" {
			params = append(params, ical.Param{Name: "PARTSTAT", Values: []string{ps}})
		}
		add("ATTENDEE", "mailto:"+addr, params...)
	}
	if e.IsReminderOn && e.ReminderMinutesBeforeStart >= 0 && e.ReminderMinutesBeforeStart <= maxReminderMinutes {
		trigger := "PT0S"
		if n := e.ReminderMinutesBeforeStart; n > 0 {
			trigger = fmt.Sprintf("-PT%dM", n)
		}
		c.Children = append(c.Children, &ical.Component{Name: "VALARM", Props: []ical.Property{
			{Name: "ACTION", Value: "DISPLAY"},
			{Name: "TRIGGER", Value: trigger},
			{Name: "DESCRIPTION", Value: "Reminder"},
		}})
	}
	return c, start, nil
}

// recurRule is Graph's recurrence as an RRULE for a series starting in the zone. ok is false for a pattern it
// cannot express. Outlook's monthly and yearly patterns on a day a month lacks (the 31st, the 29th of February)
// fall on the month's last day; BYMONTHDAY with BYSETPOS=-1 says the same.
func recurRule(r *wireRecurrence, allDay bool, z zone) (string, bool) {
	p := r.Pattern
	interval := p.Interval
	if interval < 1 {
		interval = 1
	}
	if interval > ical.MaxRecurNumber {
		return "", false
	}
	parts := []string{"", "INTERVAL=" + strconv.Itoa(interval)}
	days := func() (string, bool) {
		if len(p.DaysOfWeek) == 0 || len(p.DaysOfWeek) > 7 {
			return "", false
		}
		var out []string
		for _, d := range p.DaysOfWeek {
			w, ok := weekday(d)
			if !ok {
				return "", false
			}
			if !slices.Contains(out, w) {
				out = append(out, w)
			}
		}
		return strings.Join(out, ","), true
	}
	monthDay := func(d, month int) (string, bool) {
		if d < 1 || d > 31 {
			return "", false
		}
		short := 28 // the fewest days the month can have
		switch month {
		case 0:
		case 4, 6, 9, 11:
			short = 30
		case 2:
			if d > 29 {
				return "", false // no 30th or 31st of February, nor does Outlook offer it
			}
		default:
			short = 31
		}
		if d <= short {
			return "BYMONTHDAY=" + strconv.Itoa(d), true
		}
		var list []string
		for i := short; i <= d; i++ {
			list = append(list, strconv.Itoa(i))
		}
		return "BYMONTHDAY=" + strings.Join(list, ",") + ";BYSETPOS=-1", true
	}
	relative := func() (string, bool) {
		ds, ok := days()
		if !ok {
			return "", false
		}
		n, ok := map[string]int{"": 1, "first": 1, "second": 2, "third": 3, "fourth": 4, "last": -1}[p.Index]
		if !ok {
			return "", false
		}
		if !strings.Contains(ds, ",") {
			return "BYDAY=" + strconv.Itoa(n) + ds, true
		}
		return "BYDAY=" + ds + ";BYSETPOS=" + strconv.Itoa(n), true
	}
	month := func() (string, bool) {
		if p.Month < 1 || p.Month > 12 {
			return "", false
		}
		return "BYMONTH=" + strconv.Itoa(p.Month), true
	}
	switch p.Type {
	case "daily":
		parts[0] = "FREQ=DAILY"
	case "weekly":
		parts[0] = "FREQ=WEEKLY"
		ds, ok := days()
		if !ok {
			return "", false
		}
		wkst := "SU" // Graph's default first day of the week
		if p.FirstDayOfWeek != "" {
			if wkst, ok = weekday(p.FirstDayOfWeek); !ok {
				return "", false
			}
		}
		parts = append(parts, "BYDAY="+ds, "WKST="+wkst)
	case "absoluteMonthly":
		parts[0] = "FREQ=MONTHLY"
		md, ok := monthDay(p.DayOfMonth, 0)
		if !ok {
			return "", false
		}
		parts = append(parts, md)
	case "relativeMonthly":
		parts[0] = "FREQ=MONTHLY"
		rel, ok := relative()
		if !ok {
			return "", false
		}
		parts = append(parts, rel)
	case "absoluteYearly":
		parts[0] = "FREQ=YEARLY"
		m, ok1 := month()
		md, ok2 := monthDay(p.DayOfMonth, p.Month)
		if !ok1 || !ok2 {
			return "", false
		}
		parts = append(parts, m, md)
	case "relativeYearly":
		parts[0] = "FREQ=YEARLY"
		m, ok1 := month()
		rel, ok2 := relative()
		if !ok1 || !ok2 {
			return "", false
		}
		parts = append(parts, m, rel)
	default:
		return "", false
	}
	switch r.Range.Type {
	case "noEnd":
	case "numbered":
		n := r.Range.NumberOfOccurrences
		if n < 1 || n > ical.MaxRecurNumber {
			return "", false
		}
		parts = append(parts, "COUNT="+strconv.Itoa(n))
	case "endDate":
		t, err := time.Parse("2006-01-02", strings.TrimSpace(r.Range.EndDate))
		if err != nil || t.Year() < 2 || t.Year() > 9998 {
			return "", false
		}
		if allDay {
			parts = append(parts, "UNTIL="+t.Format("20060102"))
			break
		}
		// the last moment of that day in the series' zone
		next := t.Unix() + 86400
		if z.loc != nil {
			next = ical.LocalToUTC(z.loc, next)
		}
		parts = append(parts, "UNTIL="+time.Unix(next-1, 0).UTC().Format("20060102T150405Z"))
	default:
		return "", false
	}
	rule := strings.Join(parts, ";")
	if _, err := ical.ParseRecur(rule); err != nil {
		return "", false
	}
	return rule, true
}

// weekday is Graph's day of the week ("monday") as RFC 5545 writes it ("MO").
func weekday(d string) (string, bool) {
	i := slices.Index([]string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}, d)
	if i < 0 {
		return "", false
	}
	return [...]string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}[i], true
}

// busyStatus is Graph's showAs as Outlook's X-MICROSOFT-CDO-BUSYSTATUS writes it, or "".
func busyStatus(showAs string) string {
	switch showAs {
	case "free", "tentative", "busy", "oof":
		return strings.ToUpper(showAs)
	case "workingElsewhere":
		return "WORKINGELSEWHERE"
	}
	return ""
}

// partStat is an attendee's response as a PARTSTAT, or "".
func partStat(response string) string {
	switch response {
	case "accepted":
		return "ACCEPTED"
	case "tentativelyAccepted":
		return "TENTATIVE"
	case "declined":
		return "DECLINED"
	case "none", "notResponded":
		return "NEEDS-ACTION"
	}
	return ""
}

// cleanText is s as UTF-8 without the control characters a value may not hold (line breaks and tabs stay), trimmed
// and cut at max bytes on a character's boundary.
func cleanText(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}

// mailAddress is an address of a person as a mailto: URI takes it, or ok false.
func mailAddress(s string) (string, bool) {
	s = strings.TrimSpace(s)
	at := strings.LastIndexByte(s, '@')
	if at < 1 || at == len(s)-1 || len(s) > 320 || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`"<>\`, r) {
			return "", false
		}
	}
	return s, true
}

// nameParam is the CN parameter of a name, or none.
func nameParam(name string) []ical.Param {
	name = strings.Join(strings.Fields(cleanText(name, maxEventName)), " ")
	if name == "" {
		return nil
	}
	return []ical.Param{{Name: "CN", Values: []string{name}}}
}
