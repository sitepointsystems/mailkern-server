// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jscalendar"
)

// JMAP for calendars (draft-ietf-jmap-calendars-36, in the RFC Editor queue when this was written; M7.9 of
// docs/MAILSERVER.md section 7, work item #464): the account's calendars as Calendar objects (this file) and their
// events as CalendarEvent objects (calendarevent.go), on the CalDAV server's storage (caldav.Server's direct API),
// so an event made in a calendar program over CalDAV is one a JMAP client reads and changes, and the other way
// round. The events are JSCalendar 2.0 (draft-ietf-calext-jscalendarbis), converted by package jscalendar.
//
//   - The capability is offered only when the daemon gives the server the calendars (SetCalendars: CalDAV on and
//     its storage opened); a request that names it otherwise is unknownCapability.
//   - A Calendar id is "c" and the calendar's store id without hyphens. Only calendars that take events (VEVENT)
//     are shown: JMAP calendars has no tasks. name is the CalDAV display name (or the URL segment); description,
//     color, sortOrder, isSubscribed, isVisible, includeInAvailability, timeZone and the default alerts are kept
//     with it in calendars.json. isDefault is the calendar the storage calls the default; onSuccessSetIsDefault
//     moves it. shareWith is always null (no sharing yet), and myRights gives the account everything but mayShare.
//   - ParticipantIdentity: one per address of the account (the mailbox address first, the default, then its
//     aliases), calendarAddress its mailto: URI. They follow the account's addresses, so /set refuses every change
//     (forbidden), as the draft allows (3.3).
//   - CalendarEventNotification: there are none, as no one else can change the account's events (no sharing); the
//     methods answer accordingly, so a client that asks is not refused.
//   - The states are those of the storage's change log (caldav/changes.go): /changes tells what was created,
//     updated and destroyed since a state of the running server, by CalDAV or JMAP, and cannotCalculateChanges for
//     one from before a restart. CalendarEvent/queryChanges always answers cannotCalculateChanges (allowed by
//     RFC 8620, 5.6), so a client queries again.
//   - Push: Calendar, CalendarEvent, ParticipantIdentity and CalendarEventNotification are types of the event
//     source; the storage tells of its changes like the mail store.

// CapCalendars is the JMAP calendars capability (draft-ietf-jmap-calendars, 1.5.1).
const CapCalendars = "urn:ietf:params:jmap:calendars"

// maxExpandedQuery is the longest span CalendarEvent/query expands recurrences over, in days.
const maxExpandedQuery = 400

// SetCalendars gives the server the account's calendars, and with them the calendars and the todos (todos.go)
// capabilities. Call it before serving.
func (s *Server) SetCalendars(cal *caldav.Server) {
	s.calendars = cal
	if cal != nil {
		cal.Storage().OnChange(s.hub.signal)
	}
}

// calendarsCapability is the account's calendars capability (draft-ietf-jmap-calendars, 1.5.1).
func (s *Server) calendarsCapability() map[string]any {
	var participants any
	if s.calendars != nil {
		participants = s.calendars.Limits().MaxAttendees
	}
	return map[string]any{
		"maxCalendarsPerEvent": 1, "minDateTime": "0001-01-01T00:00:00Z", "maxDateTime": "9999-12-31T23:59:59Z",
		"maxExpandedQueryDuration": "P" + strconv.Itoa(maxExpandedQuery) + "D", "maxParticipantsPerEvent": participants,
		"mayCreateCalendar": true,
	}
}

var calendarProperties = []string{
	"id", "name", "description", "color", "sortOrder", "isSubscribed", "isVisible", "isDefault",
	"includeInAvailability", "defaultAlertsWithTime", "defaultAlertsWithoutTime", "timeZone", "shareWith", "myRights",
}

func calendarID(storeID string) string { return "c" + strings.ReplaceAll(storeID, "-", "") }

// calAccount is the CalDAV account of the request's.
func (c *call) calAccount() caldav.Account {
	return caldav.Account{Address: c.account.Address, Aliases: c.account.Aliases, Mailbox: c.account.Mailbox}
}

// calendarsOf checks the accountId and gives the calendars.
func (c *call) calendarsOf(acct *string) (*caldav.Server, *methodError) {
	switch {
	case acct == nil:
		return nil, invalidArguments("accountId is required.")
	case *acct != accountID(c.account.Mailbox):
		return nil, &methodError{Type: "accountNotFound"}
	case c.srv.calendars == nil:
		return nil, &methodError{Type: "serverFail", Description: "The calendars are not available."}
	}
	return c.srv.calendars, nil
}

func (c *call) calSnapshot(cal *caldav.Server) (*caldav.Snapshot, *methodError) {
	snap, err := cal.Snapshot(c.calAccount())
	if err != nil {
		return nil, c.storeFailed(err)
	}
	return snap, nil
}

// calendarByID finds a snapshot's calendar that takes events by its Calendar id (or a creation reference).
func (c *call) calendarByID(snap *caldav.Snapshot, id string) *caldav.CalendarEntry {
	real, ok := c.resolveID(id)
	if !ok {
		return nil
	}
	for i := range snap.Calendars {
		if snap.Calendars[i].Events && calendarID(snap.Calendars[i].ID) == real {
			return &snap.Calendars[i]
		}
	}
	return nil
}

func rawOrNull(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func calendarObject(e *caldav.CalendarEntry) map[string]any {
	name := e.DisplayName
	if name == "" {
		name = e.Name
	}
	orNull := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	return map[string]any{
		"id": calendarID(e.ID), "name": name, "description": orNull(e.Description), "color": orNull(e.Color),
		"sortOrder": e.SortOrder, "isSubscribed": e.Subscribed, "isVisible": e.Visible, "isDefault": e.Default,
		"includeInAvailability": e.Availability, "defaultAlertsWithTime": rawOrNull(e.AlertsTimed),
		"defaultAlertsWithoutTime": rawOrNull(e.AlertsAllDay), "timeZone": orNull(e.TimeZoneID), "shareWith": nil,
		"myRights": map[string]bool{
			"mayReadFreeBusy": true, "mayReadItems": true, "mayWriteAll": true, "mayWriteOwn": true,
			"mayUpdatePrivate": true, "mayRSVP": true, "mayShare": false, "mayDelete": true,
		},
	}
}

// --- Calendar/get (draft-ietf-jmap-calendars, 4.1) ---

func calendarGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.calendarsOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, calendarProperties, "Calendar")
	if e != nil {
		return nil, e
	}
	snap, e := c.calSnapshot(cal)
	if e != nil {
		return nil, e
	}
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		for _, k := range snap.Calendars {
			if k.Events {
				ids = append(ids, calendarID(k.ID))
			}
		}
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet calendars."}
	}
	list, notFound, seen := []map[string]any{}, []string{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		k := c.calendarByID(snap, id)
		if k == nil {
			notFound = append(notFound, id)
			continue
		}
		obj, out := calendarObject(k), map[string]any{}
		for _, p := range props {
			out[p] = obj[p]
		}
		list = append(list, out)
	}
	return map[string]any{"accountId": *a.AccountID, "state": snap.CalendarState, "list": list, "notFound": notFound}, nil
}

// --- Calendar/changes (4.2) and CalendarEvent/changes (5.8) ---

func calendarChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	return calChanges(c, args, false)
}

func calChanges(c *call, args map[string]json.RawMessage, events bool) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	cal, e := c.calendarsOf(a.AccountID)
	if e != nil {
		return nil, e
	}
	if a.SinceState == nil {
		return nil, invalidArguments("sinceState is required.")
	}
	limit := c.srv.cfg.MaxObjectsInGet
	if a.MaxChanges != nil {
		if *a.MaxChanges < 1 {
			return nil, invalidArguments("maxChanges must be above 0.")
		}
		limit = int(min(*a.MaxChanges, int64(limit)))
	}
	get := cal.Storage().CalendarChanges
	if events {
		get = cal.Storage().EventChanges
	}
	ch, err := get(c.account.Mailbox, *a.SinceState, limit)
	if errors.Is(err, caldav.ErrStateUnknown) {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	} else if err != nil {
		return nil, c.storeFailed(err)
	}
	ids := func(list []string) []string {
		if events {
			return orEmpty(list)
		}
		out := make([]string, len(list))
		for i, id := range list {
			out[i] = calendarID(id)
		}
		return out
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": *a.SinceState, "newState": ch.NewState, "hasMoreChanges": ch.HasMore,
		"created": ids(ch.Created), "updated": ids(ch.Updated), "destroyed": ids(ch.Destroyed),
	}, nil
}

// --- Calendar/set (4.3) ---

// defaultAlerts checks a defaultAlertsWithTime or defaultAlertsWithoutTime value: null, or a map of alert ids to
// Alerts whose trigger is not an AbsoluteTrigger.
func defaultAlerts(raw json.RawMessage, key string) (*json.RawMessage, *setError) {
	if string(raw) == "null" {
		null := json.RawMessage("null")
		return &null, nil
	}
	m, ok := decodeJSON(raw)
	if !ok || len(m) > jscalendar.MaxEntries {
		return nil, badProps(key+" is null or a map of alert ids to Alerts.", key)
	}
	// the same checks an event's alerts get
	probe := map[string]any{"uid": "x", "start": "2000-01-01T00:00:00", "alerts": m}
	if _, err := jscalendar.ToICal(probe, nil, jscalendar.Options{Self: "mailto:x@example.com"}); err != nil {
		return nil, badProps(key+" holds an alert that is not valid.", key)
	}
	for _, v := range m {
		a, _ := v.(map[string]any)
		if t, _ := a["trigger"].(map[string]any); t["@type"] == "AbsoluteTrigger" {
			return nil, badProps("A default alert has no AbsoluteTrigger.", key)
		}
	}
	return &raw, nil
}

// calendarProps reads a Calendar's writable properties from a create or an update; creating requires a name.
func calendarProps(obj map[string]json.RawMessage, creating bool) (caldav.CalendarProps, *setError) {
	var p caldav.CalendarProps
	nullable := func(raw json.RawMessage, key string) (*string, *setError) {
		var s *string
		if json.Unmarshal(raw, &s) != nil {
			return nil, badProps(key+" is a string or null.", key)
		}
		empty := ""
		if s == nil {
			s = &empty
		}
		return s, nil
	}
	for key, raw := range obj {
		var se *setError
		switch key {
		case "name":
			var s string
			if json.Unmarshal(raw, &s) != nil || s == "" || len(s) > 255 {
				return p, badProps("name is a string of 1 to 255 bytes.", "name")
			}
			p.DisplayName = &s
		case "description":
			p.Description, se = nullable(raw, key)
		case "color":
			p.Color, se = nullable(raw, key)
		case "timeZone":
			p.TimeZoneID, se = nullable(raw, key)
		case "sortOrder":
			var n uint32
			if json.Unmarshal(raw, &n) != nil || n >= 1<<31 {
				return p, badProps("sortOrder is an integer from 0 to 2^31-1.", "sortOrder")
			}
			p.SortOrder = &n
		case "isSubscribed", "isVisible":
			var b bool
			if json.Unmarshal(raw, &b) != nil {
				return p, badProps(key+" is a boolean.", key)
			}
			if key == "isSubscribed" {
				p.Subscribed = &b
			} else {
				p.Visible = &b
			}
		case "includeInAvailability":
			var s string
			if json.Unmarshal(raw, &s) != nil || s != "all" && s != "attending" && s != "none" {
				return p, badProps("includeInAvailability is all, attending or none.", key)
			}
			p.Availability = &s
		case "defaultAlertsWithTime":
			p.AlertsTimed, se = defaultAlerts(raw, key)
		case "defaultAlertsWithoutTime":
			p.AlertsAllDay, se = defaultAlerts(raw, key)
		case "shareWith":
			if string(raw) != "null" && string(raw) != "{}" {
				return p, &setError{Type: "forbidden", Description: "Calendars are not shared yet.", Properties: []string{"shareWith"}}
			}
		case "id", "isDefault", "myRights":
			return p, badProps(key+" is set by the server.", key)
		default:
			return p, badProps("Calendar has no property "+printable(key, 100)+".", printable(key, 100))
		}
		if se != nil {
			return p, se
		}
	}
	if creating && p.DisplayName == nil {
		return p, badProps("name is required.", "name")
	}
	return p, nil
}

func calendarSetError(c *call, err error, props ...string) *setError {
	switch {
	case errors.Is(err, caldav.ErrNotFound):
		return &setError{Type: "notFound"}
	case errors.Is(err, caldav.ErrTooManyCalendars):
		return &setError{Type: "overQuota", Description: "The account has as many calendars as it may."}
	case errors.Is(err, caldav.ErrBadProperty):
		return badProps("A property is not valid: the name or description too long or with a control character, the color not #RRGGBB, or the time zone not one this server knows.", props...)
	case errors.Is(err, caldav.ErrCalendarHasEvents):
		return &setError{Type: "calendarHasEvent", Description: "The calendar holds events; destroy them, or set onDestroyRemoveEvents."}
	}
	c.storeFailed(err)
	return &setError{Type: "serverFail"}
}

func writtenProps(obj map[string]json.RawMessage) []string {
	var out []string
	for k := range obj {
		out = append(out, k)
	}
	return out
}

func calendarSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID             *string                               `json:"accountId"`
		IfInState             *string                               `json:"ifInState"`
		Create                map[string]map[string]json.RawMessage `json:"create"`
		Update                map[string]map[string]json.RawMessage `json:"update"`
		Destroy               []string                              `json:"destroy"`
		OnDestroyRemoveEvents bool                                  `json:"onDestroyRemoveEvents"`
		OnSuccessSetIsDefault *string                               `json:"onSuccessSetIsDefault"`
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
	oldState, _ := cal.Storage().States(mb)
	if a.IfInState != nil && *a.IfInState != oldState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	created, notCreated := map[string]any{}, map[string]*setError{}
	updated, notUpdated := map[string]any{}, map[string]*setError{}
	destroyed, notDestroyed := []string{}, map[string]*setError{}
	for _, cid := range sortedKeys(a.Create) {
		if !validID(cid) {
			notCreated[cid] = badProps("The creation id is not an Id.")
			continue
		}
		p, se := calendarProps(a.Create[cid], true)
		if se != nil {
			notCreated[cid] = se
			continue
		}
		k, err := cal.CreateCalendar(acc, p)
		if err != nil {
			notCreated[cid] = calendarSetError(c, err, writtenProps(a.Create[cid])...)
			continue
		}
		id := calendarID(k.ID)
		c.created[cid] = id
		obj := calendarObject(&k)
		out := map[string]any{"id": id}
		for _, p := range calendarProperties {
			if _, given := a.Create[cid][p]; !given && p != "id" {
				out[p] = obj[p]
			}
		}
		created[cid] = out
	}
	snap, e := c.calSnapshot(cal)
	if e != nil {
		return nil, e
	}
	for _, id := range sortedKeys(a.Update) {
		k := c.calendarByID(snap, id)
		if k == nil {
			notUpdated[id] = &setError{Type: "notFound"}
			continue
		}
		p, se := calendarProps(a.Update[id], false)
		if se != nil {
			notUpdated[id] = se
			continue
		}
		if err := cal.UpdateCalendar(acc, k.ID, p); err != nil {
			notUpdated[id] = calendarSetError(c, err, writtenProps(a.Update[id])...)
			continue
		}
		updated[id] = nil
	}
	for _, id := range a.Destroy {
		k := c.calendarByID(snap, id)
		if k == nil {
			notDestroyed[id] = &setError{Type: "notFound"}
			continue
		}
		if err := cal.DestroyCalendar(acc, k.ID, a.OnDestroyRemoveEvents); err != nil {
			notDestroyed[id] = calendarSetError(c, err)
			continue
		}
		destroyed = append(destroyed, id)
	}
	if a.OnSuccessSetIsDefault != nil && len(notCreated)+len(notUpdated)+len(notDestroyed) == 0 {
		snap, e := c.calSnapshot(cal)
		if e != nil {
			return nil, e
		}
		var was string
		for _, k := range snap.Calendars {
			if k.Default {
				was = calendarID(k.ID)
			}
		}
		if k := c.calendarByID(snap, *a.OnSuccessSetIsDefault); k != nil && calendarID(k.ID) != was {
			if err := cal.SetDefaultCalendar(acc, k.ID); err != nil {
				return nil, c.storeFailed(err)
			}
			// the server-set isDefault of both is told (draft-ietf-jmap-calendars, 4.3)
			for id, def := range map[string]bool{calendarID(k.ID): true, was: false} {
				if id == "" {
					continue
				}
				for cid, made := range c.created {
					if made == id && created[cid] != nil {
						created[cid].(map[string]any)["isDefault"] = def
						id = ""
					}
				}
				if id != "" {
					updated[id] = map[string]any{"isDefault": def}
				}
			}
		}
	}
	newState, _ := cal.Storage().States(mb)
	return map[string]any{
		"accountId": *a.AccountID, "oldState": oldState, "newState": newState,
		"created": orNil(created), "updated": orNil(updated), "destroyed": orEmpty(destroyed),
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

// --- ParticipantIdentity (draft-ietf-jmap-calendars, 3) ---

type participantIdentity struct {
	id, address string
}

// participantIdentities are the account's addresses as ParticipantIdentity objects, the mailbox address first.
func (a Account) participantIdentities() []participantIdentity {
	var out []participantIdentity
	for _, i := range a.identities() {
		sum := sha256.Sum256([]byte(strings.ToLower(i.email)))
		out = append(out, participantIdentity{"pi" + hex.EncodeToString(sum[:8]), i.email})
	}
	return out
}

// selfAddress tells whether a calendar address is one of the account's (mailto: one of its addresses).
func (a Account) selfAddress(uri string) bool {
	if len(uri) < 7 || !strings.EqualFold(uri[:7], "mailto:") {
		return false
	}
	for _, i := range a.identities() {
		if strings.EqualFold(strings.TrimSpace(uri[7:]), i.email) {
			return true
		}
	}
	return false
}

// participantIdentityState changes when the account's addresses do.
func participantIdentityState(a Account) string { return "pi" + identityStateOf(a) }

var participantIdentityProperties = []string{"id", "name", "calendarAddress", "isDefault"}

func participantIdentityGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	props, e := pickProperties(a.Properties, participantIdentityProperties, "ParticipantIdentity")
	if e != nil {
		return nil, e
	}
	all := c.account.participantIdentities()
	var ids []string
	if a.IDs != nil {
		ids = *a.IDs
	} else {
		for _, i := range all {
			ids = append(ids, i.id)
		}
	}
	if len(ids) > c.srv.cfg.MaxObjectsInGet {
		return nil, &methodError{Type: "requestTooLarge", Description: "More than maxObjectsInGet identities."}
	}
	list, notFound := []map[string]any{}, []string{}
	for _, id := range ids {
		found := false
		for n, i := range all {
			if i.id != id {
				continue
			}
			found = true
			obj := map[string]any{"id": i.id, "name": "", "calendarAddress": "mailto:" + i.address, "isDefault": n == 0}
			out := map[string]any{}
			for _, p := range props {
				out[p] = obj[p]
			}
			list = append(list, out)
			break
		}
		if !found {
			notFound = append(notFound, id)
		}
	}
	return map[string]any{"accountId": *a.AccountID, "state": participantIdentityState(c.account), "list": list, "notFound": notFound}, nil
}

func participantIdentityChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	if a.SinceState == nil {
		return nil, invalidArguments("sinceState is required.")
	}
	state := participantIdentityState(c.account)
	if *a.SinceState != state {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": state, "newState": state, "hasMoreChanges": false,
		"created": []string{}, "updated": []string{}, "destroyed": []string{},
	}, nil
}

func participantIdentitySet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID             *string                    `json:"accountId"`
		IfInState             *string                    `json:"ifInState"`
		Create                map[string]json.RawMessage `json:"create"`
		Update                map[string]json.RawMessage `json:"update"`
		Destroy               []string                   `json:"destroy"`
		OnSuccessSetIsDefault *string                    `json:"onSuccessSetIsDefault"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	state := participantIdentityState(c.account)
	if a.IfInState != nil && *a.IfInState != state {
		return nil, &methodError{Type: "stateMismatch"}
	}
	forbidden := &setError{Type: "forbidden", Description: "The participant identities are the account's addresses; they are set by the server."}
	notCreated, notUpdated, notDestroyed := map[string]*setError{}, map[string]*setError{}, map[string]*setError{}
	for k := range a.Create {
		notCreated[k] = forbidden
	}
	for k := range a.Update {
		notUpdated[k] = forbidden
	}
	for _, k := range a.Destroy {
		notDestroyed[k] = forbidden
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": state, "newState": state,
		"created": nil, "updated": nil, "destroyed": []string{},
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

// --- CalendarEventNotification (draft-ietf-jmap-calendars, 7): none, as no one else changes the account's events ---

const notificationState = "n0"

func notificationGet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string   `json:"accountId"`
		IDs        *[]string `json:"ids"`
		Properties *[]string `json:"properties"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	notFound := []string{}
	if a.IDs != nil {
		notFound = append(notFound, *a.IDs...)
	}
	return map[string]any{"accountId": *a.AccountID, "state": notificationState, "list": []any{}, "notFound": notFound}, nil
}

func notificationChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID  *string `json:"accountId"`
		SinceState *string `json:"sinceState"`
		MaxChanges *int64  `json:"maxChanges"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	if a.SinceState == nil || *a.SinceState != notificationState {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": notificationState, "newState": notificationState, "hasMoreChanges": false,
		"created": []string{}, "updated": []string{}, "destroyed": []string{},
	}, nil
}

func notificationSet(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string                    `json:"accountId"`
		IfInState *string                    `json:"ifInState"`
		Create    map[string]json.RawMessage `json:"create"`
		Update    map[string]json.RawMessage `json:"update"`
		Destroy   []string                   `json:"destroy"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	if a.IfInState != nil && *a.IfInState != notificationState {
		return nil, &methodError{Type: "stateMismatch"}
	}
	notCreated, notUpdated, notDestroyed := map[string]*setError{}, map[string]*setError{}, map[string]*setError{}
	for k := range a.Create {
		notCreated[k] = &setError{Type: "forbidden", Description: "Notifications are made by the server."}
	}
	for k := range a.Update {
		notUpdated[k] = &setError{Type: "forbidden", Description: "Notifications cannot be changed, only destroyed."}
	}
	for _, k := range a.Destroy {
		notDestroyed[k] = &setError{Type: "notFound"}
	}
	return map[string]any{
		"accountId": *a.AccountID, "oldState": notificationState, "newState": notificationState,
		"created": nil, "updated": nil, "destroyed": []string{},
		"notCreated": orNil(notCreated), "notUpdated": orNil(notUpdated), "notDestroyed": orNil(notDestroyed),
	}, nil
}

func notificationQuery(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID      *string          `json:"accountId"`
		Filter         *json.RawMessage `json:"filter"`
		Sort           *json.RawMessage `json:"sort"`
		Position       int64            `json:"position"`
		Anchor         *string          `json:"anchor"`
		AnchorOffset   int64            `json:"anchorOffset"`
		Limit          *int64           `json:"limit"`
		CalculateTotal bool             `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	if a.Anchor != nil {
		return nil, &methodError{Type: "anchorNotFound"}
	}
	out := map[string]any{"accountId": *a.AccountID, "queryState": notificationState, "canCalculateChanges": true, "position": 0, "ids": []string{}}
	if a.CalculateTotal {
		out["total"] = 0
	}
	return out, nil
}

func notificationQueryChanges(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID       *string          `json:"accountId"`
		Filter          *json.RawMessage `json:"filter"`
		Sort            *json.RawMessage `json:"sort"`
		SinceQueryState *string          `json:"sinceQueryState"`
		MaxChanges      *int64           `json:"maxChanges"`
		UpToID          *string          `json:"upToId"`
		CalculateTotal  bool             `json:"calculateTotal"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, e := c.calendarsOf(a.AccountID); e != nil {
		return nil, e
	}
	if a.SinceQueryState == nil || *a.SinceQueryState != notificationState {
		return nil, &methodError{Type: "cannotCalculateChanges"}
	}
	out := map[string]any{"accountId": *a.AccountID, "oldQueryState": notificationState, "newQueryState": notificationState, "removed": []string{}, "added": []any{}}
	if a.CalculateTotal {
		out["total"] = 0
	}
	return out, nil
}
