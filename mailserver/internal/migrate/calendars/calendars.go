// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package calendars gives an import's events (#1697) the calendars of the CalDAV storage: the engine's
// migrate.Calendars over caldav.Server. It lives apart from the engine, which writes through the store and nothing
// else. An event is stored with the checks a calendar program's PUT gets, under the account's lock, and told to CalDAV
// and JMAP clients as a change. It goes through caldav.Server.Import, which sends nothing to an organizer or attendee.
package calendars

import (
	"errors"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// New is the calendars of s, for the engine.
func New(s *caldav.Server) migrate.Calendars { return calendars{s} }

type calendars struct{ s *caldav.Server }

func (c calendars) Calendars(mb store.Mailbox) ([]migrate.Calendar, error) {
	snap, err := c.s.Snapshot(caldav.Account{Mailbox: mb})
	if err != nil {
		return nil, err
	}
	out := make([]migrate.Calendar, 0, len(snap.Calendars))
	for _, e := range snap.Calendars {
		if e.Events {
			out = append(out, migrate.Calendar{ID: e.ID, Name: e.DisplayName, Default: e.Default})
		}
	}
	return out, nil
}

func (c calendars) CreateCalendar(mb store.Mailbox, name string) (string, error) {
	e, err := c.s.ImportCalendar(caldav.Account{Mailbox: mb}, name)
	if errors.Is(err, caldav.ErrTooManyCalendars) {
		return "", migrate.ErrTooManyCalendars
	}
	return e.ID, err
}

func (c calendars) PutEvents(mb store.Mailbox, address, calendar string, objects [][]byte) ([]string, error) {
	if calendar == "" {
		return nil, migrate.ErrNoCalendar // "" would be the account's default to caldav
	}
	_, results, err := c.s.Import(caldav.Account{Address: address, Mailbox: mb}, calendar, objects, true)
	if errors.Is(err, caldav.ErrNotFound) {
		return nil, migrate.ErrNoCalendar
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = Outcome(r.Outcome)
	}
	return out, nil
}

// Outcome is the engine's outcome of one object caldav imported.
func Outcome(o string) string {
	switch o {
	case caldav.ImportCreated, caldav.ImportReplaced, caldav.ImportUnchanged, caldav.ImportExisting:
		return migrate.EventStored
	case caldav.ImportElsewhere:
		return migrate.EventElsewhere
	case caldav.ImportTooLarge:
		return migrate.EventTooLarge
	case caldav.ImportAttendees:
		return migrate.EventTooManyAttendees
	case caldav.ImportFull:
		return migrate.EventFull
	}
	return migrate.EventInvalid
}
