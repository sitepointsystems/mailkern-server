// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// The calendars of a Microsoft 365 mailbox (#1697 S3b), read with Calendars.Read at Graph v1.0, never changed: every
// calendar the person owns, from 12 months back to all of the future, each event as one iCalendar object
// (eventcal.go).
//
// v1.0 has a delta for the primary calendar only, over a calendar view, so there are two ways to list:
//
//   - the primary calendar by calendarView/delta: all of the window once, then what changed since;
//   - any other calendar by its calendarView, whole in every run, each event with its changeKey, which the engine's
//     ledger compares with the one it brought.
//
// A calendar view shows a series as its occurrences. They are gathered to their series master, which is what is
// fetched, with its changed and cancelled occurrences. A series' version is made of the ids and changeKeys of all the
// occurrences listed, so one moved, added or cancelled is a new version. The delta names a cancelled occurrence by its
// own id only ("@removed"), not by its series, so a round with something removed has every series of the calendar
// looked at again; the engine writes only those whose object changed.
//
// A view is viewDays long, which ends about four years ahead. The events that start after it are listed by their start
// instead (/events with $filter, which gives a series as its master), so all of the future is read, but for a series
// begun before the view that has no occurrence in it.

var _ migrate.CalendarSource = (*Source)(nil)

const (
	// viewDays is the length of a calendar view: Graph is known to refuse one of more than 1,825 days, though its
	// pages do not say so.
	viewDays = 1825
	// viewPage and deltaPage are the events a page asks for: a view's hold a few fields, the delta's ($select is not
	// supported there) whole events with their text.
	viewPage  = 1000
	deltaPage = 50
	// maxListed bounds the occurrences one listing gathers.
	maxListed = 500_000
	// maxAttachmentPages bounds the listing that counts an event's attachments.
	maxAttachmentPages = 10
	// preferUTC asks for every time in UTC, as eventcal.go reads them.
	preferUTC = `outlook.timezone="UTC"`
	// listedFields are the fields a listing needs.
	listedFields = "id,changeKey,type,seriesMasterId"
	// seriesFields are asked of a series master for its exceptions, which come with the same fields: createdDateTime
	// and lastModifiedDateTime are not among them, as Microsoft's page says they do not go with $select.
	seriesFields = "id,type,subject,body,start,end,originalStart,originalStartTimeZone,originalEndTimeZone,isAllDay," +
		"isCancelled,sensitivity,showAs,importance,isReminderOn,reminderMinutesBeforeStart,organizer,attendees,location," +
		"locations,onlineMeeting,categories,hasAttachments,exceptionOccurrences,cancelledOccurrences"
	// defaultCalendarName is the name of a calendar Graph gives none for.
	defaultCalendarName = "Calendar"
	// reasonRefused is an event Graph does not give for a reason of the event's own (eventsOwn).
	reasonRefused = "refused"
)

type wireCalendar struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	IsDefault bool      `json:"isDefaultCalendar"`
	IsShared  bool      `json:"isSharedWithMe"`
	Owner     wireEmail `json:"owner"`
}

// Calendars lists the person's own calendars, the default one first. A calendar someone shared with them is counted
// only: it says so, or its owner is not the owner of the default calendar.
func (s *Source) Calendars(ctx context.Context) (migrate.SourceCalendars, error) {
	var all []wireCalendar
	seen := map[string]bool{}
	next := s.c.cfg.Graph + "/me/calendars?$top=100"
	for next != "" {
		var page struct {
			Value    []wireCalendar `json:"value"`
			NextLink string         `json:"@odata.nextLink"`
		}
		if err := s.getJSON(ctx, next, "a calendar listing", &page); err != nil {
			return migrate.SourceCalendars{}, err
		}
		for _, c := range page.Value {
			if c.ID != "" && len(c.ID) <= migrate.MaxSourceID && !seen[c.ID] {
				seen[c.ID] = true
				all = append(all, c)
			}
		}
		if page.NextLink == next || len(all) > maxListed {
			return migrate.SourceCalendars{}, errors.New("graph: a calendar listing that does not move on")
		}
		next = page.NextLink
	}
	me := ""
	for _, c := range all {
		if c.IsDefault {
			me = strings.TrimSpace(c.Owner.Address)
		}
	}
	var out migrate.SourceCalendars
	for _, c := range all {
		owner := strings.TrimSpace(c.Owner.Address)
		if !c.IsDefault && (c.IsShared || me != "" && owner != "" && !strings.EqualFold(owner, me)) {
			out.Shared++
			continue
		}
		own := migrate.SourceCalendar{ID: c.ID, Name: cmp.Or(c.Name, defaultCalendarName), Default: c.IsDefault}
		if own.Default {
			out.Calendars = slices.Insert(out.Calendars, 0, own)
		} else {
			out.Calendars = append(out.Calendars, own)
		}
	}
	return out, nil
}

// calendarWindow is the view an import reads now: from 12 months back, viewDays long, on whole days, so that the runs
// of one day list the same.
func (s *Source) calendarWindow() (start, end time.Time) {
	now := s.c.cfg.Now().UTC()
	start = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(-1, 0, 0)
	return start, start.AddDate(0, 0, viewDays)
}

func windowQuery(start, end time.Time) string {
	return "?startDateTime=" + start.Format(time.RFC3339) + "&endDateTime=" + end.Format(time.RFC3339)
}

// wireListed is an event of a listing.
type wireListed struct {
	ID        string          `json:"id"`
	ChangeKey string          `json:"changeKey"`
	Type      string          `json:"type"`
	MasterID  string          `json:"seriesMasterId"`
	Removed   json.RawMessage `json:"@removed"`
}

// eventListing gathers a listing's occurrences to the events to fetch.
type eventListing struct {
	n       int
	single  map[string]string            // id: changeKey
	series  map[string]map[string]string // the master's id: the ids listed of it, with their changeKeys
	again   map[string]bool              // series to fetch whatever their version
	removed bool
}

func newEventListing() *eventListing {
	return &eventListing{single: map[string]string{}, series: map[string]map[string]string{}, again: map[string]bool{}}
}

func (l *eventListing) add(page []wireListed) error {
	if l.n += len(page); l.n > maxListed {
		return errors.New("graph: a calendar with more events than an import lists")
	}
	for i := range page {
		e := &page[i]
		if len(e.Removed) > 0 && string(e.Removed) != "null" {
			l.removed = true
			continue
		}
		master := e.MasterID
		if e.Type == "seriesMaster" {
			master = e.ID
		}
		if master == "" {
			l.single[e.ID] = e.ChangeKey
			continue
		}
		if l.series[master] == nil {
			l.series[master] = map[string]string{}
		}
		l.series[master][e.ID] = e.ChangeKey
	}
	return nil
}

// events are the listing's events by id, each with its version: "" (fetch it each time) when a changeKey is missing.
func (l *eventListing) events() []migrate.CalendarEvent {
	out := make([]migrate.CalendarEvent, 0, len(l.single)+len(l.series)+len(l.again))
	for id, key := range l.single {
		out = append(out, migrate.CalendarEvent{ID: id, Version: key})
	}
	for id, seen := range l.series {
		if !l.again[id] {
			out = append(out, migrate.CalendarEvent{ID: id, Version: seriesVersion(seen)})
		}
	}
	for id := range l.again {
		out = append(out, migrate.CalendarEvent{ID: id})
	}
	slices.SortFunc(out, func(a, b migrate.CalendarEvent) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func seriesVersion(seen map[string]string) string {
	lines := make([]string, 0, len(seen))
	for id, key := range seen {
		if key == "" {
			return ""
		}
		lines = append(lines, id+"\x00"+key)
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// follow reads a listing from u to its end into l and answers its delta link, "" for a listing that has none.
func (s *Source) follow(ctx context.Context, u string, l *eventListing, prefer ...string) (delta string, err error) {
	for {
		var page struct {
			Value     []wireListed `json:"value"`
			NextLink  string       `json:"@odata.nextLink"`
			DeltaLink string       `json:"@odata.deltaLink"`
		}
		if err := s.getJSON(ctx, u, "an event listing", &page, prefer...); err != nil {
			return "", err
		}
		if err := l.add(page.Value); err != nil {
			return "", err
		}
		if page.NextLink == "" {
			return page.DeltaLink, nil
		}
		if page.NextLink == u {
			return "", errors.New("graph: an event listing that does not move on")
		}
		u = page.NextLink
	}
}

func (s *Source) calendarURL(cal migrate.SourceCalendar) string {
	return s.c.cfg.Graph + "/me/calendars/" + url.PathEscape(cal.ID)
}

// listView lists the view of a calendar from start to end.
func (s *Source) listView(ctx context.Context, cal migrate.SourceCalendar, start, end time.Time, l *eventListing) error {
	_, err := s.follow(ctx, s.calendarURL(cal)+"/calendarView"+windowQuery(start, end)+
		fmt.Sprintf("&$select=%s&$top=%d", listedFields, viewPage), l)
	return err
}

// listLater lists the events that start at end or after it.
func (s *Source) listLater(ctx context.Context, cal migrate.SourceCalendar, end time.Time, l *eventListing) error {
	filter := url.QueryEscape("start/dateTime ge '" + end.Format("2006-01-02T15:04:05") + "'")
	_, err := s.follow(ctx, s.calendarURL(cal)+"/events?$filter="+filter+"&$select="+listedFields+"&$top=100", l)
	return err
}

// Events lists a calendar's events in one page. The primary calendar's cursor is the end of the view its delta is
// bound to and the delta link; a delta link Graph has forgotten starts the calendar again. Any other calendar has no
// cursor. A calendar that went away is done.
func (s *Source) Events(ctx context.Context, cal migrate.SourceCalendar, cursor string) (migrate.EventPage, error) {
	page, err := s.listEvents(ctx, cal, cursor)
	if cursor != "" && statusOf(err) == http.StatusGone {
		page, err = s.listEvents(ctx, cal, "")
	}
	if statusOf(err) == http.StatusNotFound {
		return migrate.EventPage{Done: true, Next: cursor}, nil
	}
	return page, err
}

func (s *Source) listEvents(ctx context.Context, cal migrate.SourceCalendar, cursor string) (migrate.EventPage, error) {
	l := newEventListing()
	start, end := s.calendarWindow()
	if !cal.Default {
		if err := s.listView(ctx, cal, start, end, l); err != nil {
			return migrate.EventPage{}, err
		}
		if err := s.listLater(ctx, cal, end, l); err != nil {
			return migrate.EventPage{}, err
		}
		return migrate.EventPage{Events: l.events(), Done: true}, nil
	}
	u := s.c.cfg.Graph + "/me/calendarView/delta" + windowQuery(start, end)
	bound, link, _ := strings.Cut(cursor, " ")
	catchUp := false
	if t, err := time.Parse(time.RFC3339, bound); err == nil && link != "" {
		u, end, catchUp = link, t, true
	}
	delta, err := s.follow(ctx, u, l, fmt.Sprintf("odata.maxpagesize=%d", deltaPage))
	if err != nil {
		return migrate.EventPage{}, err
	}
	if delta == "" {
		return migrate.EventPage{}, errors.New("graph: an event listing without its next or delta link")
	}
	if catchUp && l.removed && start.Before(end) {
		view := newEventListing()
		if err := s.listView(ctx, cal, start, end, view); err != nil {
			return migrate.EventPage{}, err
		}
		for id := range view.series {
			l.again[id] = true
		}
	}
	if err := s.listLater(ctx, cal, end, l); err != nil {
		return migrate.EventPage{}, err
	}
	return migrate.EventPage{Events: l.events(), Next: end.Format(time.RFC3339) + " " + delta, Done: true}, nil
}

// eventsOwn tells whether err is about the one event asked for and not about the source: an answer that does not
// read, or a refusal (4xx) that is not one of permission or absence.
func eventsOwn(err error) bool {
	var bad *answerError
	if errors.As(err, &bad) {
		return true
	}
	switch st := statusOf(err); st {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return false
	default:
		return st >= 400 && st < 500
	}
}

// Event fetches one event and converts it: a series with its changed and cancelled occurrences, which Graph gives
// only when it is asked for them by name, and the number of attachments, which are not brought.
func (s *Source) Event(ctx context.Context, _ migrate.SourceCalendar, e migrate.CalendarEvent) (migrate.EventObject, error) {
	obj, err := s.event(ctx, e.ID)
	var unconverted *eventError
	switch {
	case errors.As(err, &unconverted):
		return migrate.EventObject{Reason: unconverted.Reason}, nil
	case eventsOwn(err):
		return migrate.EventObject{Reason: reasonRefused}, nil
	case err != nil:
		return migrate.EventObject{}, err
	}
	out := migrate.EventObject{Data: obj.Data, Lost: map[string]int{}}
	for l, n := range obj.Lost {
		out.Lost[string(l)] = n
	}
	return out, nil
}

func (s *Source) event(ctx context.Context, id string) (*eventObject, error) {
	u := s.c.cfg.Graph + "/me/events/" + url.PathEscape(id)
	var e wireEvent
	if err := s.getJSON(ctx, u, "an event", &e, preferUTC); err != nil {
		return nil, err
	}
	if e.Type == "seriesMaster" || e.Recurrence != nil {
		var changes struct {
			Cancelled  []string    `json:"cancelledOccurrences"`
			Exceptions []wireEvent `json:"exceptionOccurrences"`
		}
		if err := s.getJSON(ctx, u+"?$select="+seriesFields+"&$expand=exceptionOccurrences", "a series", &changes, preferUTC); err != nil {
			return nil, err
		}
		e.CancelledOccurrences, e.ExceptionOccurrences = changes.Cancelled, changes.Exceptions
		for i := range e.ExceptionOccurrences {
			// one organizer in all components, or the calendar takes none of them (RFC 6638 section 3.2.4.2)
			e.ExceptionOccurrences[i].Organizer = e.Organizer
		}
	}
	attachments := 0
	if e.HasAttachments {
		var err error
		if attachments, err = s.countAttachments(ctx, u); err != nil {
			return nil, err
		}
	}
	return eventCalendar(&e, attachments)
}

// countAttachments is how many attachments the event at u has, 0 when Graph does not say.
func (s *Source) countAttachments(ctx context.Context, u string) (int, error) {
	n := 0
	next := u + "/attachments?$select=id&$top=100"
	for range maxAttachmentPages {
		var page struct {
			Value []struct {
				ID string `json:"id"`
			} `json:"value"`
			NextLink string `json:"@odata.nextLink"`
		}
		err := s.getJSON(ctx, next, "an event's attachments", &page)
		if eventsOwn(err) || statusOf(err) == http.StatusNotFound {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		n += len(page.Value)
		if page.NextLink == "" {
			break
		}
		next = page.NextLink
	}
	return n, nil
}
