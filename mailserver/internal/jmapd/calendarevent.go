// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jscalendar"
)

// CalendarEvent methods (draft-ietf-jmap-calendars, 5): the account's events as JSCalendar Event objects, converted
// from and to the stored iCalendar objects by package jscalendar.
//
//   - A CalendarEvent id is the event's id in the storage ("ev" and 32 hex digits): drawn when the event is made
//     (over JMAP or CalDAV) and kept when it is replaced or moved. An instance of a recurring event that
//     CalendarEvent/query expanded has a synthetic id: the event's id, "_" and its recurrence id written
//     YYYYMMDDTHHMMSS. /get shows that instance (overrides applied, recurrenceRule and recurrenceOverrides null),
//     /set updates its override in the event, and destroying it excludes the instance.
//   - An event is in one calendar (maxCalendarsPerEvent 1); changing calendarIds moves it, keeping its id. One uid
//     is one event in the account: another is alreadyExists with existingId.
//   - A write goes through CalDAV's own PUT, with the same checks and limits; sendSchedulingMessages sends the
//     scheduling messages a calendar program's write would (RFC 6638: REQUEST and CANCEL as organizer, REPLY as
//     attendee), never for a draft (isDraft). isOrigin is true when the event has no organizer or the organizer
//     is one of the account's addresses; then updated is set by the server and sequence goes up when more than
//     the per-user properties changed (5.9).
//   - created is set when an event is made, uid (a UUID) when the client gives none, and organizerCalendarAddress
//     when the event has participants but no organizer (the owner participant's address, else the account's).
//     utcStart and utcEnd are read only when asked for, and taken in /set as start and duration.
//   - CalendarEvent/query filters by every condition of 5.11.1 (text by words and quoted phrases, case-insensitive)
//     and sorts by start, uid, id, created and updated; expandRecurrences expands over at most maxExpandedQuery
//     days. A query that needs the events' contents reads them, at most maxQueryBytes in all.

// maxExpandedInstances is the most instances one expanded query may give.
const maxExpandedInstances = 50_000

// eventJMAPProps are a CalendarEvent's properties that are JMAP's, never written into the stored event.
var eventJMAPProps = []string{"id", "baseEventId", "calendarIds", "isOrigin", "utcStart", "utcEnd", "iCalendar", "blobId"}

// overrideForbidden are the properties a recurrence override may not change (5.9).
var overrideForbidden = []string{"id", "baseEventId", "calendarIds", "isOrigin", "isDraft", "utcStart", "utcEnd", "mayInviteSelf", "mayInviteOthers", "hideAttendees", "method", "uid"}

// perUserProps are changed without the sequence going up (5.4, 5.9).
var perUserProps = []string{"keywords", "color", "freeBusyStatus", "useDefaultAlerts", "alerts", "calendarIds", "isDraft", "updated", "sequence", "id", "isOrigin"}

var eventSorts = []string{"start", "uid", "id", "created", "updated"}

// syntheticID is the id of one instance of an event: the event's id, "_", and the recurrence id without punctuation.
func syntheticID(base, key string) string {
	return base + "_" + strings.NewReplacer("-", "", ":", "").Replace(key)
}

// splitSynthetic reads a synthetic id; ok is false for an id that is not one.
func splitSynthetic(id string) (base, key string, ok bool) {
	base, k, found := strings.Cut(id, "_")
	if !found || len(k) != 15 || k[8] != 'T' {
		return id, "", false
	}
	key = k[:4] + "-" + k[4:6] + "-" + k[6:8] + "T" + k[9:11] + ":" + k[11:13] + ":" + k[13:]
	if _, valid := jscalendar.ParseLocal(key); !valid {
		return id, "", false
	}
	return base, key, true
}

// loadedEvent is an event read from the storage.
type loadedEvent struct {
	entry *caldav.EventEntry
	cal   *ical.Component
	ev    map[string]any // the JSCalendar Event, without JMAP's properties
}

func (c *call) loadEvent(cal *caldav.Server, e *caldav.EventEntry) (*loadedEvent, error) {
	raw, err := cal.ReadEvent(c.calAccount(), e)
	if err != nil {
		return nil, err
	}
	obj, err := ical.Parse(raw)
	if err != nil {
		return nil, err
	}
	ev, err := jscalendar.FromICal(obj)
	if err != nil {
		return nil, err
	}
	return &loadedEvent{entry: e, cal: obj, ev: ev}, nil
}

// isOrigin: the event has no organizer, or the organizer is one of the account's addresses.
func (c *call) isOrigin(ev map[string]any) bool {
	org, _ := ev["organizerCalendarAddress"].(string)
	return org == "" || c.account.selfAddress(org)
}

// eventObject is the CalendarEvent: the Event with JMAP's properties.
func (c *call) eventObject(l *loadedEvent) map[string]any {
	obj := jscalendar.Clone(l.ev)
	obj["id"] = l.entry.ID
	obj["calendarIds"] = map[string]any{calendarID(l.entry.Calendar): true}
	obj["isOrigin"] = c.isOrigin(l.ev)
	for _, k := range []string{"isDraft", "useDefaultAlerts"} {
		if _, ok := obj[k]; !ok {
			obj[k] = false
		}
	}
	return obj
}

// hasInstance tells whether key is a recurrence id of the event: an override or extra instance that is not
// excluded, or an instance its rule makes.
func (c *call) hasInstance(l *loadedEvent, key string) (bool, *methodError) {
	ro, _ := l.ev["recurrenceOverrides"].(map[string]any)
	if p, ok := ro[key].(map[string]any); ok {
		return p["excluded"] != true, nil
	}
	if l.ev["recurrenceRule"] == nil {
		return false, nil
	}
	dt, _ := jscalendar.ParseLocal(key)
	wall := time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, dt.Second, 0, time.UTC).Unix()
	found := false
	e := c.instances(l, wall-2*86400, wall+2*86400, nil, func(k string, _, _ int64) bool {
		found = k == key
		return !found
	})
	return found, e
}

// instanceObject is one instance of an event as a CalendarEvent with a synthetic id.
func (c *call) instanceObject(l *loadedEvent, key string) (map[string]any, bool, *methodError) {
	ok, e := c.hasInstance(l, key)
	if e != nil || !ok {
		return nil, false, e
	}
	inst, ok := jscalendar.Instance(l.ev, key)
	if !ok {
		return nil, false, nil
	}
	full := c.eventObject(l)
	inst["id"] = syntheticID(l.entry.ID, key)
	inst["baseEventId"] = l.entry.ID
	inst["recurrenceId"] = key
	if tz, _ := l.ev["timeZone"].(string); tz != "" {
		inst["recurrenceIdTimeZone"] = tz
	}
	inst["recurrenceRule"], inst["recurrenceOverrides"] = nil, nil
	inst["calendarIds"], inst["isOrigin"] = full["calendarIds"], full["isOrigin"]
	for _, k := range []string{"isDraft", "useDefaultAlerts"} {
		if _, given := inst[k]; !given {
			inst[k] = full[k]
		}
	}
	return inst, true, nil
}

// instances yields the event's instances that overlap [from, to): the key of each (its recurrence id, or the start
// of an event that does not recur) and its start and end. Floating times are read in floating (nil: as UTC).
func (c *call) instances(l *loadedEvent, from, to int64, floating *time.Location, yield func(key string, start, end int64) bool) *methodError {
	if floating == nil {
		floating = time.UTC
	}
	opt := ical.ExpandOptions{Zones: ical.NewZones(l.cal, floating), From: from, To: to}
	err := ical.Expand(l.cal, "VEVENT", opt, func(in ical.Instance) bool {
		end := in.To
		if !in.HasEnd || end < in.From {
			end = in.From
		}
		if in.From >= to || end < from || end == from && end != in.From {
			return true
		}
		key, _ := l.ev["start"].(string)
		if in.Recurring {
			key = jscalendar.InstanceKey(l.cal, l.ev, in.RecurrenceID)
		}
		return yield(key, in.From, end)
	})
	if errors.Is(err, ical.ErrRecurrenceLimit) {
		return &methodError{Type: "cannotCalculateOccurrences", Description: "An event recurs in a way that takes too long to work out."}
	}
	return nil
}

// --- CalendarEvent/get (5.7) ---

func calendarEventGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID                 *string   `json:"accountId"`
		IDs                       *[]string `json:"ids"`
		Properties                *[]string `json:"properties"`
		RecurrenceOverridesBefore *string   `json:"recurrenceOverridesBefore"`
		RecurrenceOverridesAfter  *string   `json:"recurrenceOverridesAfter"`
		ReduceParticipants        bool      `json:"reduceParticipants"`
		TimeZone                  *string   `json:"timeZone"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.calendarsOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	floating := time.UTC
	if a.TimeZone != nil {
		if floating = jscalendar.ZoneLocation(*a.TimeZone); floating == nil {
			return nil, invalidArguments("timeZone is not a time zone this server knows.")
		}
	}
	bound := func(s *string) (int64, bool, *methodError) {
		if s == nil {
			return 0, false, nil
		}
		t, ok := jscalendar.ParseUTC(*s)
		if !ok {
			return 0, false, invalidArguments("recurrenceOverridesBefore and recurrenceOverridesAfter are UTCDateTimes.")
		}
		return t, true, nil
	}
	before, hasBefore, e := bound(a.RecurrenceOverridesBefore)
	if e != nil {
		return nil, e
	}
	after, hasAfter, e := bound(a.RecurrenceOverridesAfter)
	if e != nil {
		return nil, e
	}
	wantUTC := false
	if a.Properties != nil {
		for _, p := range *a.Properties {
			if p == "" || len(p) > maxIDLen {
				return nil, invalidArguments("A property name is empty or too long.")
			}
			wantUTC = wantUTC || p == "utcStart" || p == "utcEnd"
		}
		if wantUTC && slices.Contains(*a.Properties, "recurrenceOverrides") {
			return nil, invalidArguments("utcStart and utcEnd cannot be asked for with recurrenceOverrides.")
		}
	}
	snap, e := c.calSnapshot(cal)
	if e != nil {
		return nil, e
	}
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		for _, ev := range snap.Events {
			ids = append(ids, ev.ID)
		}
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet events; ask for them by id, in parts."}
	}
	var size int64
	for _, id := range ids {
		real, _ := c.resolveID(id)
		base, _, _ := splitSynthetic(real)
		if ev := snap.Event(base); ev != nil {
			size += ev.Size
		}
	}
	if size > maxGetBytes {
		return nil, &methodError{Type: "requestTooLarge", Description: "The events asked for are too large together; ask for fewer at once."}
	}
	loaded := map[string]*loadedEvent{}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		real, ok := c.resolveID(id)
		base, key, synth := splitSynthetic(real)
		entry := snap.Event(base)
		if !ok || entry == nil {
			notFound = append(notFound, id)
			continue
		}
		l := loaded[base]
		if l == nil {
			var err error
			l, err = c.loadEvent(cal, entry)
			if errors.Is(err, caldav.ErrNotFound) {
				notFound = append(notFound, id)
				continue
			} else if err != nil {
				return nil, c.storeFailed(err)
			}
			loaded[base] = l
		}
		var obj map[string]any
		if synth {
			inst, ok, e := c.instanceObject(l, key)
			if e != nil {
				return nil, e
			}
			if !ok {
				notFound = append(notFound, id)
				continue
			}
			obj = inst
		} else {
			obj = c.eventObject(l)
			if ro, _ := obj["recurrenceOverrides"].(map[string]any); ro != nil && (hasBefore || hasAfter) {
				for k := range ro {
					t, _, _ := jscalendar.Times(map[string]any{"start": k, "timeZone": obj["timeZone"], "showWithoutTime": obj["showWithoutTime"]}, floating)
					if hasBefore && t >= before || hasAfter && t < after {
						delete(ro, k)
					}
				}
			}
		}
		if a.ReduceParticipants {
			if parts, _ := obj["participants"].(map[string]any); parts != nil {
				for pid, v := range parts {
					p, _ := v.(map[string]any)
					addr, _ := p["calendarAddress"].(string)
					if p["isOwner"] != true && !c.account.selfAddress(addr) {
						delete(parts, pid)
					}
				}
			}
		}
		if wantUTC {
			if s, e, ok := jscalendar.Times(obj, floating); ok {
				obj["utcStart"], obj["utcEnd"] = jscalendar.UTCString(s), jscalendar.UTCString(e)
			}
		}
		if a.Properties != nil {
			out := map[string]any{"id": obj["id"]}
			for _, p := range *a.Properties {
				if v, ok := obj[p]; ok {
					out[p] = v
				}
			}
			obj = out
		}
		list = append(list, obj)
	}
	return map[string]any{"accountId": *a.AccountID, "state": snap.EventState, "list": list, "notFound": notFound}, nil
}

// --- CalendarEvent/changes (5.8) ---

func calendarEventChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return calChanges(c, args, true)
}

// --- CalendarEvent/set (5.9) ---

// eventCalendar reads calendarIds: exactly one calendar of the account that takes events.
func (c *call) eventCalendar(snap *caldav.Snapshot, v any) (*caldav.CalendarEntry, *setError) {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, badProps("calendarIds names the calendar the event is in.", "calendarIds")
	}
	if len(m) > 1 {
		return nil, badProps("An event is in one calendar (maxCalendarsPerEvent 1).", "calendarIds")
	}
	for id, t := range m {
		if b, ok := t.(bool); !ok || !b {
			return nil, badProps("calendarIds holds true for each calendar.", "calendarIds")
		}
		if k := c.calendarByID(snap, id); k != nil {
			return k, nil
		}
	}
	return nil, badProps("calendarIds names a calendar the account does not have.", "calendarIds")
}

// eventData writes an Event (without JMAP's properties) as iCalendar, keeping what old had that it does not show.
func (c *call) eventData(ev map[string]any, old *ical.Component) ([]byte, *setError) {
	if v, ok := ev["method"]; ok && v != nil {
		return nil, badProps("A stored event has no method.", "method")
	}
	out, err := jscalendar.ToICal(ev, old, jscalendar.Options{Now: c.srv.now(), Self: "mailto:" + c.account.Address})
	var inv *jscalendar.Invalid
	if errors.As(err, &inv) {
		return nil, badProps("The property "+printable(inv.Path, 200)+" is not valid: "+inv.Reason+".", topProperty(inv.Path))
	} else if err != nil {
		return nil, badProps("The event cannot be written as iCalendar.")
	}
	data, err := out.Encode()
	if err != nil {
		return nil, badProps("The event holds a value iCalendar cannot carry, such as a control character in a name.")
	}
	return data, nil
}

func eventSetError(c *call, err error) *setError {
	var conflict *caldav.UIDConflict
	var rejected *caldav.Rejected
	switch {
	case errors.Is(err, caldav.ErrNotFound):
		return &setError{Type: "notFound"}
	case errors.As(err, &conflict):
		return &setError{Type: "alreadyExists", Description: "Another event of the account has this uid.", ExistingID: conflict.Other}
	case errors.Is(err, caldav.ErrTooLarge):
		return &setError{Type: "tooLarge", Description: "The event is larger than a calendar keeps."}
	case errors.Is(err, caldav.ErrOverQuota):
		return &setError{Type: "overQuota", Description: "The calendar or the account is full."}
	case errors.Is(err, caldav.ErrTooManyAttendees):
		return badProps("The event has more participants than maxParticipantsPerEvent.", "participants")
	case errors.Is(err, caldav.ErrNoEvents):
		return badProps("The calendar does not take events.", "calendarIds")
	case errors.Is(err, caldav.ErrChanged):
		return &setError{Type: "stateMismatch", Description: "The event changed meanwhile; fetch it and try again."}
	case errors.Is(err, caldav.ErrBusy):
		return &setError{Type: "serverFail", Description: "The calendars are busy; try again."}
	case errors.As(err, &rejected):
		return badProps("The event is not one a calendar keeps (" + rejected.Condition + ").")
	}
	c.storeFailed(err)
	return &setError{Type: "serverFail"}
}

// eventInput prepares a CalendarEvent a client gave for writing: utcStart and utcEnd made start and duration, the
// organizer set when there are participants, and the draft and default-alerts flags kept only when they are set.
// calTZ is the calendar's time zone, for an event without one given utcStart.
func (c *call) eventInput(obj map[string]any, calTZ string) *setError {
	if v, ok := obj["utcStart"]; ok && v != nil {
		if s, ok := obj["start"]; ok && s != nil {
			return badProps("utcStart and start are not set together.", "utcStart")
		}
		s, _ := v.(string)
		t, ok := jscalendar.ParseUTC(s)
		if !ok {
			return badProps("utcStart is a UTCDateTime.", "utcStart")
		}
		tz, _ := obj["timeZone"].(string)
		if tz == "" {
			tz = calTZ
			if tz == "" {
				tz = "Etc/UTC"
			}
			obj["timeZone"] = tz
		}
		loc := jscalendar.ZoneLocation(tz)
		if loc == nil {
			return badProps("timeZone is not a time zone this server knows.", "timeZone")
		}
		obj["start"] = jscalendar.LocalIn(t, loc)
	}
	if v, ok := obj["utcEnd"]; ok && v != nil {
		if d, ok := obj["duration"]; ok && d != nil {
			return badProps("utcEnd and duration are not set together.", "utcEnd")
		}
		s, _ := v.(string)
		end, ok := jscalendar.ParseUTC(s)
		start, _, ok2 := jscalendar.Times(obj, time.UTC)
		if !ok || !ok2 || end < start {
			return badProps("utcEnd is a UTCDateTime after the start.", "utcEnd")
		}
		secs := end - start
		obj["duration"] = "PT" + strconv.FormatInt(secs, 10) + "S"
		if secs == 0 {
			delete(obj, "duration")
		}
	}
	if parts, _ := obj["participants"].(map[string]any); len(parts) > 0 {
		if org, _ := obj["organizerCalendarAddress"].(string); org == "" {
			for _, id := range sortedKeys(parts) {
				p, _ := parts[id].(map[string]any)
				if addr, _ := p["calendarAddress"].(string); addr != "" && p["isOwner"] == true {
					org = addr
					break
				}
			}
			if org == "" {
				org = "mailto:" + c.account.Address
			}
			obj["organizerCalendarAddress"] = org
		}
	}
	for _, k := range flagProps {
		if v, ok := obj[k]; ok {
			if _, isBool := v.(bool); !isBool && v != nil {
				return badProps(k+" is a boolean.", k)
			}
		}
	}
	return nil
}

// flagProps are booleans that default to false: kept with the event only when true.
var flagProps = []string{"isDraft", "useDefaultAlerts", "mayInviteSelf", "mayInviteOthers", "hideAttendees"}

// checkOverrides refuses a recurrence override that changes what only the event as a whole has (5.9).
func checkOverrides(obj map[string]any) *setError {
	ro, _ := obj["recurrenceOverrides"].(map[string]any)
	for key, v := range ro {
		p, _ := v.(map[string]any)
		for k := range p {
			first, _, _ := strings.Cut(k, "/")
			if slices.Contains(overrideForbidden, first) {
				return badProps("A recurrence override does not change "+printable(first, 100)+" ("+printable(key, 40)+").", "recurrenceOverrides")
			}
		}
	}
	return nil
}

// strip removes JMAP's properties, leaving the JSCalendar Event to store.
func strip(obj map[string]any) map[string]any {
	ev := jscalendar.Clone(obj)
	for _, k := range eventJMAPProps {
		delete(ev, k)
	}
	for _, k := range flagProps {
		if ev[k] != true {
			delete(ev, k)
		}
	}
	return ev
}

// nullsOmitted removes the top-level properties a client set to null on create (5.9: the same as leaving them out).
func nullsOmitted(obj map[string]any) {
	for k, v := range obj {
		if v == nil {
			delete(obj, k)
		}
	}
}

// changedForSequence tells whether an update changed more than the per-user properties.
func changedForSequence(before, after map[string]any) bool {
	return len(jscalendar.Diff(before, after, perUserProps...)) > 0
}

func calendarEventSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID              *string                    `json:"accountId"`
		IfInState              *string                    `json:"ifInState"`
		Create                 map[string]json.RawMessage `json:"create"`
		Update                 map[string]json.RawMessage `json:"update"`
		Destroy                []string                   `json:"destroy"`
		SendSchedulingMessages bool                       `json:"sendSchedulingMessages"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.calendarsOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	if len(a.Create)+len(a.Update)+len(a.Destroy) > c.srv.cfg.MaxObjectsInSet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInSet changes."}
	}
	acc, mb := c.calAccount(), c.account.Mailbox
	_, oldState := cal.Storage().States(mb)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	snap, e := c.calSnapshot(cal)
	if e != nil {
		return nil, e
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}
	now := func() string { return c.srv.now().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z") }
	// readBack reads an event just written, as the client sees it.
	readBack := func(entry caldav.EventEntry) (map[string]any, *loadedEvent, error) {
		if s := snap.Event(entry.ID); s != nil {
			*s = entry // the snapshot follows the write, for the next change of this request
		}
		l, err := c.loadEvent(cal, &entry)
		if err != nil {
			return nil, nil, err
		}
		return c.eventObject(l), l, nil
	}

	for _, cid := range sortedKeys(a.Create) {
		if !validID(cid) {
			notCreated[cid] = badProps("The creation id is not an Id.")
			continue
		}
		obj, ok := decodeJSON(a.Create[cid])
		if !ok {
			notCreated[cid] = badProps("The event is not an object.")
			continue
		}
		nullsOmitted(obj)
		asked := maps(obj)
		var se *setError
		for _, k := range []string{"id", "baseEventId", "isOrigin"} {
			if _, ok := obj[k]; ok {
				se = badProps(k+" is set by the server.", k)
			}
		}
		if se != nil {
			notCreated[cid] = se
			continue
		}
		k, se := c.eventCalendar(snap, obj["calendarIds"])
		if se == nil {
			se = c.eventInput(obj, k.TimeZoneID)
		}
		if se == nil {
			se = checkOverrides(obj)
		}
		if se != nil {
			notCreated[cid] = se
			continue
		}
		if _, ok := obj["uid"]; !ok {
			obj["uid"] = newUUID()
		}
		if _, ok := obj["created"]; !ok {
			obj["created"] = now()
		}
		if _, ok := obj["@type"]; !ok {
			obj["@type"] = "Event"
		}
		if c.isOrigin(obj) {
			obj["updated"] = now()
			if cr, _ := obj["created"].(string); cr > obj["updated"].(string) {
				obj["created"] = obj["updated"]
			}
		}
		draft := obj["isDraft"] == true
		data, se := c.eventData(strip(obj), nil)
		if se != nil {
			notCreated[cid] = se
			continue
		}
		entry, err := cal.CreateEvent(acc, k.ID, data, caldav.PutOptions{Schedule: a.SendSchedulingMessages && !draft})
		if err != nil {
			notCreated[cid] = eventSetError(c, err)
			continue
		}
		c.created[cid] = entry.ID
		if snap.Event(entry.ID) == nil {
			if snap, e = c.calSnapshot(cal); e != nil {
				return nil, e
			}
		}
		stored, _, err := readBack(entry)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		out := serverChanges(asked, stored)
		out["id"] = entry.ID
		created[cid] = out
	}

	for _, id := range sortedKeys(a.Update) {
		real, ok := c.resolveID(id)
		base, key, synth := splitSynthetic(real)
		entry := snap.Event(base)
		if !ok || entry == nil {
			notUpdated[id] = &setError{Type: "notFound"}
			continue
		}
		patch, ok := decodeJSON(a.Update[id])
		if !ok {
			notUpdated[id] = badProps("The patch is not an object.")
			continue
		}
		l, err := c.loadEvent(cal, entry)
		if err != nil {
			notUpdated[id] = eventSetError(c, err)
			continue
		}
		full := c.eventObject(l)
		fullBefore := maps(full) // the event as it was, for the sequence
		target := full
		if synth {
			inst, ok, e := c.instanceObject(l, key)
			if e != nil {
				return nil, e
			}
			if !ok {
				notUpdated[id] = &setError{Type: "notFound"}
				continue
			}
			target = inst
		}
		before := maps(target)
		if se := applyPatch(target, patch); se != nil {
			notUpdated[id] = se
			continue
		}
		var se *setError
		for _, k := range []string{"id", "baseEventId", "isOrigin", "uid", "recurrenceId"} {
			if canonJSON(target[k]) != canonJSON(before[k]) {
				se = badProps(k+" cannot be changed.", k)
			}
		}
		if se == nil && before["isDraft"] == false && target["isDraft"] == true {
			se = badProps("An event that is not a draft cannot become one.", "isDraft")
		}
		if se == nil && synth && canonJSON(target["calendarIds"]) != canonJSON(before["calendarIds"]) {
			se = badProps("An instance is in the calendars of its event; change calendarIds on the event.", "calendarIds")
		}
		var k *caldav.CalendarEntry
		if se == nil {
			k, se = c.eventCalendar(snap, target["calendarIds"])
		}
		if se == nil {
			if _, given := patch["utcStart"]; given {
				delete(target, "start")
			}
			if _, given := patch["utcEnd"]; given {
				delete(target, "duration")
			}
			if _, kept := patch["utcStart"]; !kept {
				delete(target, "utcStart")
			}
			if _, kept := patch["utcEnd"]; !kept {
				delete(target, "utcEnd")
			}
			se = c.eventInput(target, k.TimeZoneID)
		}
		if se == nil {
			se = checkOverrides(target)
		}
		if se != nil {
			notUpdated[id] = se
			continue
		}
		asked := maps(target)
		next := target
		if synth {
			// the instance becomes the override of its recurrence id in the event
			ev := jscalendar.Clone(l.ev)
			ro, _ := ev["recurrenceOverrides"].(map[string]any)
			old, had := ro[key].(map[string]any)
			delete(ro, key)
			baseInst, _ := jscalendar.Instance(ev, key)
			skip := append(slices.Clone(eventJMAPProps), "recurrenceId", "recurrenceIdTimeZone", "recurrenceRule", "recurrenceOverrides", "isDraft", "useDefaultAlerts", "mayInviteSelf", "mayInviteOthers", "hideAttendees", "updated", "sequence", "created")
			diff := jscalendar.Diff(baseInst, strip(target), skip...)
			if ro == nil {
				ro = map[string]any{}
			}
			switch {
			case len(diff) > 0:
				ro[key] = diff
			case had && len(old) == 0:
				ro[key] = map[string]any{} // an extra instance stays one
			}
			ev["recurrenceOverrides"] = ro
			if len(ro) == 0 {
				delete(ev, "recurrenceOverrides")
			}
			next = ev
			next["id"], next["calendarIds"] = full["id"], full["calendarIds"]
		}
		if c.isOrigin(next) {
			if changedForSequence(fullBefore, next) {
				oldSeq, _ := intOfJSON(fullBefore["sequence"])
				if newSeq, ok := intOfJSON(next["sequence"]); !ok || newSeq <= oldSeq {
					next["sequence"] = oldSeq + 1
				}
			}
			next["updated"] = now()
		}
		draft := next["isDraft"] == true
		data, se := c.eventData(strip(next), l.cal)
		if se != nil {
			notUpdated[id] = se
			continue
		}
		toCal := ""
		if k.ID != entry.Calendar {
			toCal = k.ID
		}
		stored, err := cal.UpdateEvent(acc, base, data, toCal, caldav.PutOptions{Schedule: a.SendSchedulingMessages && !draft, IfMatch: entry.ETag})
		if err != nil {
			notUpdated[id] = eventSetError(c, err)
			continue
		}
		obj, sl, err := readBack(stored)
		if err != nil {
			return nil, c.storeFailed(err)
		}
		if synth {
			inst, ok, _ := c.instanceObject(sl, key)
			if !ok {
				inst = map[string]any{}
			}
			obj = inst
		}
		out := serverChanges(asked, obj)
		delete(out, "id")
		if len(out) == 0 {
			updated[id] = nil
		} else {
			updated[id] = out
		}
	}

	for _, id := range a.Destroy {
		real, ok := c.resolveID(id)
		base, key, synth := splitSynthetic(real)
		entry := snap.Event(base)
		if !ok || entry == nil {
			notDestroyed[id] = &setError{Type: "notFound"}
			continue
		}
		var l *loadedEvent
		if synth || a.SendSchedulingMessages {
			var err error
			if l, err = c.loadEvent(cal, entry); err != nil {
				notDestroyed[id] = eventSetError(c, err)
				continue
			}
		}
		draft := l != nil && l.ev["isDraft"] == true
		opt := caldav.PutOptions{Schedule: a.SendSchedulingMessages && !draft, IfMatch: entry.ETag}
		if !synth {
			if err := cal.DestroyEvent(acc, base, opt); err != nil {
				notDestroyed[id] = eventSetError(c, err)
				continue
			}
			destroyed = append(destroyed, id)
			continue
		}
		// one instance: excluded, or an extra instance taken out
		has, e := c.hasInstance(l, key)
		if e != nil {
			return nil, e
		}
		if !has {
			notDestroyed[id] = &setError{Type: "notFound"}
			continue
		}
		ev := jscalendar.Clone(l.ev)
		ro, _ := ev["recurrenceOverrides"].(map[string]any)
		if ro == nil {
			ro = map[string]any{}
		}
		if p, _ := ro[key].(map[string]any); p != nil && len(p) == 0 {
			delete(ro, key)
		} else {
			ro[key] = map[string]any{"excluded": true}
		}
		ev["recurrenceOverrides"] = ro
		if len(ro) == 0 {
			delete(ev, "recurrenceOverrides")
		}
		if c.isOrigin(ev) {
			seq, _ := intOfJSON(ev["sequence"])
			ev["sequence"] = seq + 1
			ev["updated"] = now()
		}
		data, se := c.eventData(ev, l.cal)
		if se != nil {
			notDestroyed[id] = se
			continue
		}
		stored, err := cal.UpdateEvent(acc, base, data, "", opt)
		if err != nil {
			notDestroyed[id] = eventSetError(c, err)
			continue
		}
		if s := snap.Event(base); s != nil {
			*s = stored
		}
		destroyed = append(destroyed, id)
	}
	_, newState := cal.Storage().States(mb)
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orEmpty(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

// intOfJSON reads a whole JSON number.
func intOfJSON(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case float64:
		return int64(n), n == float64(int64(n))
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

// --- CalendarEvent/copy (5.10) ---

func calendarEventCopy(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		FromAccountID            *string                    `json:"fromAccountId"`
		IfFromInState            *string                    `json:"ifFromInState"`
		AccountID                *string                    `json:"accountId"`
		IfInState                *string                    `json:"ifInState"`
		Create                   map[string]json.RawMessage `json:"create"`
		OnSuccessDestroyOriginal bool                       `json:"onSuccessDestroyOriginal"`
		DestroyFromIfInState     *string                    `json:"destroyFromIfInState"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	switch {
	case a.FromAccountID == nil:
		return nil, invalidArguments("fromAccountId is required.")
	case *a.FromAccountID == *a.AccountID:
		return nil, invalidArguments("CalendarEvent/copy copies between two accounts; within one, use CalendarEvent/set.")
	}
	return nil, &methodError{Type: "fromAccountNotFound"}
}

// --- CalendarEvent/query (5.11) ---

// eventFilter is a FilterOperator (op set) or a FilterCondition.
type eventFilter struct {
	op    string
	conds []*eventFilter
	// the condition's parts; inCalendar is a store id ("" none, "-" one the account does not have)
	inCalendar        string
	after, before     int64
	hasAfter, hasBefr bool
	text              map[string][]string // condition name → words and phrases, lower case
	uid               *string
}

var eventTextConditions = []string{"text", "title", "description", "location", "owner", "participant"}

// words splits a search text into lower-case words and quoted phrases (5.11.1).
func words(s string) []string {
	var out []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			out = append(out, strings.ToLower(b.String()))
			b.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == '"' || ch == '\'':
			flush()
			for i++; i < len(s) && s[i] != ch; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				b.WriteByte(s[i])
			}
			flush()
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r':
			flush()
		default:
			b.WriteByte(ch)
		}
	}
	flush()
	return out
}

func (c *call) parseEventFilter(raw json.RawMessage, snap *caldav.Snapshot, loc *time.Location, depth int, count *int) (*eventFilter, *methodError) {
	*count++
	if depth > maxFilterDepth || *count > maxCardConditions {
		return nil, &methodError{Type: "unsupportedFilter", Description: "The filter is too deep or has too many conditions."}
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, invalidArguments("A filter is an object.")
	}
	if opRaw, ok := m["operator"]; ok {
		var op string
		var conds []json.RawMessage
		if json.Unmarshal(opRaw, &op) != nil || op != "AND" && op != "OR" && op != "NOT" || json.Unmarshal(m["conditions"], &conds) != nil || len(m) != 2 {
			return nil, invalidArguments("A FilterOperator has operator AND, OR or NOT and conditions.")
		}
		f := &eventFilter{op: op}
		for _, r := range conds {
			sub, e := c.parseEventFilter(r, snap, loc, depth+1, count)
			if e != nil {
				return nil, e
			}
			f.conds = append(f.conds, sub)
		}
		return f, nil
	}
	f := &eventFilter{text: map[string][]string{}}
	for k, v := range m {
		var s string
		if json.Unmarshal(v, &s) != nil {
			return nil, invalidArguments("The filter condition " + printable(k, 50) + " is a string.")
		}
		switch {
		case k == "inCalendar":
			f.inCalendar = "-"
			if cal := c.calendarByID(snap, s); cal != nil {
				f.inCalendar = cal.ID
			}
		case k == "after" || k == "before":
			dt, ok := jscalendar.ParseLocal(s)
			if !ok {
				return nil, invalidArguments(k + " is a LocalDateTime.")
			}
			t := ical.LocalToUTC(loc, time.Date(dt.Year, time.Month(dt.Month), dt.Day, dt.Hour, dt.Minute, dt.Second, 0, time.UTC).Unix())
			if k == "after" {
				f.after, f.hasAfter = t, true
			} else {
				f.before, f.hasBefr = t, true
			}
		case k == "uid":
			f.uid = &s
		case slices.Contains(eventTextConditions, k):
			if len(s) > maxQueryText {
				return nil, &methodError{Type: "unsupportedFilter", Description: "A search text is too long."}
			}
			f.text[k] = words(s)
		default:
			return nil, &methodError{Type: "unsupportedFilter", Description: "CalendarEvent has no filter condition " + printable(k, 50) + "."}
		}
	}
	return f, nil
}

func (f *eventFilter) needsContents() bool {
	if f == nil {
		return false
	}
	if f.op != "" {
		for _, s := range f.conds {
			if s.needsContents() {
				return true
			}
		}
		return false
	}
	return len(f.text) > 0 || f.hasAfter || f.hasBefr
}

// eventText is what a text condition looks in, lower case.
func eventText(ev map[string]any, field string) string {
	var b strings.Builder
	add := func(v any) {
		if s, ok := v.(string); ok {
			b.WriteString(strings.ToLower(s))
			b.WriteByte('\n')
		}
	}
	people := func(ownersOnly bool) {
		parts, _ := ev["participants"].(map[string]any)
		for _, v := range parts {
			p, _ := v.(map[string]any)
			if ownersOnly && p["isOwner"] != true {
				continue
			}
			add(p["name"])
			add(p["email"])
			add(p["calendarAddress"])
		}
	}
	places := func() {
		for _, key := range []string{"locations", "virtualLocations"} {
			locs, _ := ev[key].(map[string]any)
			for _, v := range locs {
				l, _ := v.(map[string]any)
				add(l["name"])
				add(l["description"])
			}
		}
	}
	switch field {
	case "title":
		add(ev["title"])
	case "description":
		add(ev["description"])
	case "location":
		places()
	case "owner":
		people(true)
	case "participant":
		people(false)
	default:
		add(ev["title"])
		add(ev["description"])
		places()
		people(false)
		kw, _ := ev["keywords"].(map[string]any)
		for k := range kw {
			add(k)
		}
	}
	return b.String()
}

func matchWords(hay string, ws []string) bool {
	for _, w := range ws {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// eventCandidate is an event (or one instance) a query looks at.
type eventCandidate struct {
	entry *caldav.EventEntry
	l     *loadedEvent
	// views are what the text conditions look in: the event and each changed instance (not expanded), or the
	// instance (expanded)
	views []map[string]any
	// span: the instances to look at for after and before (not expanded: the whole event), and whether it overlaps
	overlaps func(from, to int64, hasFrom, hasTo bool) (bool, *methodError)
}

func (f *eventFilter) match(e *eventCandidate) (bool, *methodError) {
	switch f.op {
	case "AND", "OR", "NOT":
		for _, s := range f.conds {
			ok, me := s.match(e)
			if me != nil {
				return false, me
			}
			switch {
			case f.op == "AND" && !ok, f.op == "NOT" && ok:
				return false, nil
			case f.op == "OR" && ok:
				return true, nil
			}
		}
		return f.op != "OR", nil
	}
	if f.inCalendar != "" && f.inCalendar != e.entry.Calendar {
		return false, nil
	}
	if f.uid != nil && *f.uid != e.entry.UID {
		return false, nil
	}
	for field, ws := range f.text {
		found := false
		for _, v := range e.views {
			if matchWords(eventText(v, field), ws) {
				found = true
				break
			}
		}
		if !found {
			return false, nil
		}
	}
	if f.hasAfter || f.hasBefr {
		if e.overlaps == nil {
			return false, nil
		}
		return e.overlaps(f.after, f.before, f.hasAfter, f.hasBefr)
	}
	return true, nil
}

func calendarEventQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID         *string          `json:"accountId"`
		Filter            *json.RawMessage `json:"filter"`
		Sort              *[]comparator    `json:"sort"`
		Position          int64            `json:"position"`
		Anchor            *string          `json:"anchor"`
		AnchorOffset      int64            `json:"anchorOffset"`
		Limit             *int64           `json:"limit"`
		CalculateTotal    bool             `json:"calculateTotal"`
		ExpandRecurrences bool             `json:"expandRecurrences"`
		TimeZone          *string          `json:"timeZone"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.calendarsOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.Limit != nil && *a.Limit < 0 {
		return nil, invalidArguments("limit must not be negative.")
	}
	loc := time.UTC
	if a.TimeZone != nil {
		if loc = jscalendar.ZoneLocation(*a.TimeZone); loc == nil {
			return nil, invalidArguments("timeZone is not a time zone this server knows.")
		}
	}
	var sorts []comparator
	if a.Sort != nil {
		sorts = *a.Sort
	}
	needs := false
	for _, s := range sorts {
		if !slices.Contains(eventSorts, s.Property) {
			return nil, &methodError{Type: "unsupportedSort", Description: "CalendarEvent sorts by start, uid, id, created or updated."}
		}
		needs = needs || s.Property == "created" || s.Property == "updated"
	}
	snap, e := c.calSnapshot(cal)
	if e != nil {
		return nil, e
	}
	var filter *eventFilter
	if a.Filter != nil && string(*a.Filter) != "null" {
		n := 0
		if filter, e = c.parseEventFilter(*a.Filter, snap, loc, 0, &n); e != nil {
			return nil, e
		}
	}
	if a.ExpandRecurrences {
		if filter == nil || filter.op != "" || !filter.hasAfter || !filter.hasBefr {
			return nil, invalidArguments("expandRecurrences needs a filter condition with after and before.")
		}
		if filter.before-filter.after > maxExpandedQuery*86400 {
			return nil, &methodError{Type: "expandDurationTooLarge", Description: "The span is longer than maxExpandedQueryDuration."}
		}
	}
	needs = needs || a.ExpandRecurrences || filter.needsContents()
	if needs {
		var size int64
		for _, ev := range snap.Events {
			size += ev.Size
		}
		if size > maxQueryBytes {
			return nil, &methodError{Type: "unsupportedFilter", Description: "The account's events are too many to filter or sort by their contents."}
		}
	}
	// the span every instance of an event lies in, for skipping events that cannot match (a floating time may lie
	// up to 14 hours either way)
	const slack = 14 * 3600
	outside := func(entry *caldav.EventEntry, f *eventFilter) bool {
		if f == nil || f.op != "" || !f.hasAfter && !f.hasBefr {
			return false
		}
		if entry.Never {
			return true
		}
		return f.hasAfter && entry.End < f.after-slack || f.hasBefr && entry.Start >= f.before+slack
	}

	type hit struct {
		id    string
		entry *caldav.EventEntry
		l     *loadedEvent
		start int64
		ev    map[string]any
	}
	var hits []hit
	for i := range snap.Events {
		entry := &snap.Events[i]
		if outside(entry, filter) {
			continue
		}
		var l *loadedEvent
		if needs {
			var err error
			if l, err = c.loadEvent(cal, entry); errors.Is(err, caldav.ErrNotFound) {
				continue
			} else if err != nil {
				continue // an object that does not convert is no match
			}
		}
		if !a.ExpandRecurrences {
			cand := &eventCandidate{entry: entry, l: l}
			if l != nil {
				cand.views = []map[string]any{l.ev}
				ro, _ := l.ev["recurrenceOverrides"].(map[string]any)
				for k, p := range ro {
					if pm, _ := p.(map[string]any); len(pm) > 0 {
						if inst, ok := jscalendar.Instance(l.ev, k); ok {
							cand.views = append(cand.views, inst)
						}
					}
				}
				cand.overlaps = func(from, to int64, hasFrom, hasTo bool) (bool, *methodError) {
					if !hasFrom {
						from = ical.AllFrom
					}
					if !hasTo {
						to = ical.AllTo
					}
					found := false
					me := c.instances(l, from, to, loc, func(string, int64, int64) bool { found = true; return false })
					return found, me
				}
			}
			if filter != nil {
				ok, me := filter.match(cand)
				if me != nil {
					return nil, me
				}
				if !ok {
					continue
				}
			}
			start := entry.Start
			if l != nil {
				if s, _, ok := jscalendar.Times(l.ev, loc); ok {
					start = s
				}
			}
			hits = append(hits, hit{id: entry.ID, entry: entry, l: l, start: start, ev: evOf(l)})
			continue
		}
		recurring := l.ev["recurrenceRule"] != nil || l.ev["recurrenceOverrides"] != nil
		var me *methodError
		ie := c.instances(l, filter.after, filter.before, loc, func(key string, start, end int64) bool {
			inst := l.ev
			if recurring {
				var ok bool
				if inst, ok = jscalendar.Instance(l.ev, key); !ok {
					return true
				}
			}
			cand := &eventCandidate{entry: entry, l: l, views: []map[string]any{inst}, overlaps: func(from, to int64, hasFrom, hasTo bool) (bool, *methodError) {
				return (!hasTo || start < to) && (!hasFrom || end > from || end == start && start >= from), nil
			}}
			ok, m := filter.match(cand)
			if m != nil {
				me = m
				return false
			}
			if ok {
				id := entry.ID
				if recurring {
					id = syntheticID(entry.ID, key)
				}
				hits = append(hits, hit{id: id, entry: entry, l: l, start: start, ev: inst})
				if len(hits) > maxExpandedInstances {
					me = &methodError{Type: "requestTooLarge", Description: "The span holds too many instances; query a shorter one."}
					return false
				}
			}
			return true
		})
		if me == nil {
			me = ie
		}
		if me != nil {
			return nil, me
		}
	}
	// one id once (an object of single instances may yield its id more than once)
	seenHit := map[string]bool{}
	hits = slices.DeleteFunc(hits, func(h hit) bool {
		dup := seenHit[h.id]
		seenHit[h.id] = true
		return dup
	})
	key := func(h hit, prop string) string {
		switch prop {
		case "uid":
			return h.entry.UID
		case "id":
			return h.id
		case "created", "updated":
			s, _ := h.ev[prop].(string)
			return s
		}
		return ""
	}
	slices.SortStableFunc(hits, func(x, y hit) int {
		for _, s := range sorts {
			r := 0
			if s.Property == "start" {
				r = cmpInt(x.start, y.start)
			} else {
				r = strings.Compare(key(x, s.Property), key(y, s.Property))
			}
			if s.IsAscending != nil && !*s.IsAscending {
				r = -r
			}
			if r != 0 {
				return r
			}
		}
		if r := cmpInt(x.start, y.start); r != 0 && len(sorts) == 0 {
			return r
		}
		return strings.Compare(x.id, y.id)
	})
	total := int64(len(hits))
	start := a.Position
	if a.Anchor != nil {
		real, _ := c.resolveID(*a.Anchor)
		i := slices.IndexFunc(hits, func(h hit) bool { return h.id == real })
		if i < 0 {
			return nil, &methodError{Type: "anchorNotFound"}
		}
		start = int64(i) + a.AnchorOffset
	} else if start < 0 {
		start += total
	}
	start = min(max(start, 0), total)
	end := total
	if a.Limit != nil && *a.Limit < end-start {
		end = start + *a.Limit
	}
	ids := make([]string, 0, end-start)
	for _, h := range hits[start:end] {
		ids = append(ids, h.id)
	}
	out := map[string]any{
		"accountId": *a.AccountID, "queryState": snap.EventState, "canCalculateChanges": false,
		"position": start, "ids": ids,
	}
	if a.CalculateTotal {
		out["total"] = total
	}
	return out, nil
}

func evOf(l *loadedEvent) map[string]any {
	if l == nil {
		return nil
	}
	return l.ev
}

// --- CalendarEvent/queryChanges (5.12) ---

func calendarEventQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID         *string          `json:"accountId"`
		Filter            *json.RawMessage `json:"filter"`
		Sort              *json.RawMessage `json:"sort"`
		SinceQueryState   *string          `json:"sinceQueryState"`
		MaxChanges        *int64           `json:"maxChanges"`
		UpToID            *string          `json:"upToId"`
		CalculateTotal    bool             `json:"calculateTotal"`
		ExpandRecurrences bool             `json:"expandRecurrences"`
		TimeZone          *string          `json:"timeZone"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	return nil, &methodError{Type: "cannotCalculateChanges", Description: "Query the events again."}
}
