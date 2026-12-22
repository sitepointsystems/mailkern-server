// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package calendars

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var mb = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

type noAuth struct{}

func (noAuth) Authenticate(http.ResponseWriter, *http.Request) (caldav.Account, bool) {
	return caldav.Account{}, false
}

func event(uid, summary string) []byte {
	return []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:" + uid +
		"\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:20261224T100000Z\r\nSUMMARY:" + summary + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
}

// The account's own calendar is there before anything is made; an event is made, then replaced by its UID; a UID of
// another calendar, a full calendar and what is no event have their outcomes; a calendar that is gone, and one too
// many, are the engine's errors.
func TestCalendars(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := caldav.OpenStorage(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	cfg := caldav.DefaultConfig()
	cfg.MaxObjects, cfg.MaxCalendars = 1, 2
	srv, err := caldav.New(cfg, noAuth{}, nil, st, log)
	if err != nil {
		t.Fatal(err)
	}
	c := New(srv)
	list, err := c.Calendars(mb)
	if err != nil || len(list) != 1 || !list[0].Default || list[0].Name != "Calendar" {
		t.Fatalf("%+v %v", list, err)
	}
	id, err := c.CreateCalendar(mb, "Team")
	if err != nil || id == "" {
		t.Fatal(err)
	}
	if _, err := c.CreateCalendar(mb, "One too many"); !errors.Is(err, migrate.ErrTooManyCalendars) {
		t.Errorf("%v", err)
	}
	out, err := c.PutEvents(mb, "a@example.com", id, [][]byte{event("u-1", "One"), []byte("nothing"), event("u-1", "One again"), event("u-2", "Two")})
	if want := []string{migrate.EventStored, migrate.EventInvalid, migrate.EventStored, migrate.EventFull}; err != nil || !slices.Equal(out, want) {
		t.Fatalf("%v %v", out, err)
	}
	if out, err = c.PutEvents(mb, "", list[0].ID, [][]byte{event("u-1", "One")}); err != nil || !slices.Equal(out, []string{migrate.EventElsewhere}) {
		t.Fatalf("%v %v", out, err)
	}
	acc := caldav.Account{Mailbox: mb}
	snap, err := srv.Snapshot(acc)
	if err != nil || len(snap.Events) != 1 {
		t.Fatalf("%v %v", snap, err)
	}
	if data, _ := srv.ReadEvent(acc, &snap.Events[0]); string(data) != string(event("u-1", "One again")) {
		t.Errorf("%s", data)
	}
	if err := srv.DestroyCalendar(acc, id, true); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{id, ""} {
		if _, err := c.PutEvents(mb, "", gone, [][]byte{event("u-3", "Three")}); !errors.Is(err, migrate.ErrNoCalendar) {
			t.Errorf("%q: %v", gone, err)
		}
	}
	for o, want := range map[string]string{caldav.ImportUnchanged: migrate.EventStored, caldav.ImportTooLarge: migrate.EventTooLarge,
		caldav.ImportAttendees: migrate.EventTooManyAttendees, caldav.ImportUnsupported: migrate.EventInvalid} {
		if got := Outcome(o); got != want {
			t.Errorf("%s: %s", o, got)
		}
	}
}
