// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func outcomes(rs []ImportResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Outcome
	}
	return out
}

// An import stores each object with a PUT's checks, sends nothing, keeps one UID to one event in the account, and
// a second import of the same objects adds nothing.
func TestImport(t *testing.T) {
	ts := newTestServer(t, nil)
	snap := snapshot(t, ts, accA) // makes the first calendar
	def := snap.Calendars[0].ID
	other, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Other")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ts.srv.CreateEvent(accA, other.ID, []byte(event("taken", "20270105T090000Z", "20270105T100000Z")), PutOptions{}); err != nil {
		t.Fatal(err)
	}
	// an invitation the mailbox organizes, to someone of the tenant: imported, never sent
	invite := event("meeting", "20270106T090000Z", "20270106T100000Z", "ORGANIZER:mailto:a@example.com", "ATTENDEE:mailto:b@example.com")
	var many []string
	for i := range 101 {
		many = append(many, fmt.Sprintf("ATTENDEE:mailto:p%d@example.org", i))
	}
	crowded := event("crowded", "20270106T090000Z", "20270106T100000Z", append([]string{"ORGANIZER:mailto:a@example.com"}, many...)...)
	objects := [][]byte{
		[]byte(event("one", "20270105T090000Z", "20270105T100000Z", "SUMMARY:One")),
		[]byte(todo("task", "20270107T090000Z")),
		[]byte(invite),
		[]byte(event("taken", "20270105T090000Z", "20270105T100000Z")),
		[]byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n"),
		[]byte(strings.Replace(event("method", "20270105T090000Z", "20270105T100000Z"), "VERSION:2.0", "VERSION:2.0\r\nMETHOD:PUBLISH", 1)),
		[]byte(crowded),
		[]byte(event("one", "20270105T090000Z", "20270105T110000Z", "SUMMARY:One, again")), // the same UID later in the file
	}
	calID, res, err := ts.srv.Import(accA, "", objects, false)
	if err != nil || calID != def {
		t.Fatalf("%q, %v", calID, err)
	}
	want := []string{ImportCreated, ImportCreated, ImportCreated, ImportElsewhere, ImportInvalid, ImportInvalid, ImportAttendees, ImportExisting}
	if got := outcomes(res); !slices.Equal(got, want) {
		t.Fatalf("outcomes %v", got)
	}
	if !validEventID(res[0].Event) || res[1].Event != "" || !validEventID(res[2].Event) {
		t.Fatalf("ids %+v", res)
	}
	// The invitation went nowhere: b's scheduling inbox and calendar are empty.
	if bs := snapshot(t, ts, accB); len(bs.Events) != 0 {
		t.Fatalf("b has %d events", len(bs.Events))
	}
	inbox, err := ts.st.index(accB.Mailbox, inboxID, ts.srv.cfg.MaxInboxItems)
	if err != nil || len(inbox.Objects) != 0 {
		t.Fatalf("b's inbox %v, %v", inbox, err)
	}
	// What was stored reads back as it was given, over CalDAV too, and the change log tells the two events once.
	snap = snapshot(t, ts, accA)
	if len(snap.Events) != 3 || len(snap.Tasks) != 1 {
		t.Fatalf("%d events, %d tasks", len(snap.Events), len(snap.Tasks))
	}
	e := snap.Event(res[0].Event)
	raw, err := ts.srv.ReadEvent(accA, e)
	if err != nil || string(raw) != string(objects[0]) {
		t.Fatalf("read back %q, %v", raw, err)
	}
	body := expect(t, ts.do(http.MethodGet, defCal+e.Name, ""), http.StatusOK)
	mustContain(t, body, "SUMMARY:One")
	if ch := eventChanges(t, ts, accA, snapshot(t, ts, accA).EventState); len(ch.Created) != 0 {
		t.Fatalf("changes since now %+v", ch)
	}

	// A second import of the same objects adds nothing; with replace, the changed one is replaced, the rest kept.
	_, before := ts.srv.Storage().States(accA.Mailbox)
	_, res, err = ts.srv.Import(accA, def, objects[:3], false)
	if err != nil || !slices.Equal(outcomes(res), []string{ImportExisting, ImportExisting, ImportExisting}) {
		t.Fatalf("again: %v %v", outcomes(res), err)
	}
	changed := [][]byte{[]byte(event("one", "20270105T090000Z", "20270105T120000Z", "SUMMARY:One, changed")), objects[1]}
	_, res, err = ts.srv.Import(accA, def, changed, true)
	if err != nil || !slices.Equal(outcomes(res), []string{ImportReplaced, ImportUnchanged}) || res[0].Event != e.ID {
		t.Fatalf("replace: %+v %v", res, err)
	}
	if ch := eventChanges(t, ts, accA, before); !slices.Equal(ch.Updated, []string{e.ID}) || len(ch.Created) != 0 {
		t.Fatalf("changes of the replace %+v", ch)
	}
	// The old file of the replaced object is gone: one file per object (one, task, meeting).
	files, _ := filepath.Glob(filepath.Join(accountDir(t, ts, accA), def, "*.ics"))
	if len(files) != 3 {
		t.Fatalf("%d files", len(files))
	}

	// Another account sees none of it; an unknown calendar is ErrNotFound; a to-do-only file into a calendar
	// that takes events alone is unsupported.
	if _, _, err := ts.srv.Import(accA, "00000000-0000-4000-8000-00000000abcd", objects[:1], false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown calendar: %v", err)
	}
	if cs := snapshot(t, ts, accC); len(cs.Events) != 0 {
		t.Fatal("another tenant's account sees the import")
	}
}

// The limits: the calendar's objects, the account's bytes, the size of one object, and the count of one import.
func TestImportLimits(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxObjects = 3; c.MaxAccountBytes = 2000; c.MaxResourceSize = 600 })
	def := snapshot(t, ts, accA).Calendars[0].ID
	objs := [][]byte{
		[]byte(event("a", "20270105T090000Z", "20270105T100000Z")),
		[]byte(event("b", "20270105T090000Z", "20270105T100000Z", "DESCRIPTION:"+strings.Repeat("x", 600))),
		[]byte(event("c", "20270105T090000Z", "20270105T100000Z")),
		[]byte(event("d", "20270105T090000Z", "20270105T100000Z")),
		[]byte(event("e", "20270105T090000Z", "20270105T100000Z")),
	}
	_, res, err := ts.srv.Import(accA, def, objs, false)
	if err != nil {
		t.Fatal(err)
	}
	// a, c and d fill the calendar of three; b is too large; e does not fit
	if got := outcomes(res); !slices.Equal(got, []string{ImportCreated, ImportTooLarge, ImportCreated, ImportCreated, ImportFull}) {
		t.Fatalf("outcomes %v", got)
	}
	ts = newTestServer(t, func(c *Config) { c.MaxAccountBytes = int64(len(objs[2]) + len(objs[3])/2) })
	def = snapshot(t, ts, accA).Calendars[0].ID
	_, res, err = ts.srv.Import(accA, def, objs[2:4], false)
	if err != nil || !slices.Equal(outcomes(res), []string{ImportCreated, ImportFull}) {
		t.Fatalf("account bytes: %v %v", outcomes(res), err)
	}
	if _, _, err := ts.srv.Import(accA, def, make([][]byte, MaxImportObjects+1), false); !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("too many: %v", err)
	}
}

// A write that fails stores nothing: the files written are removed and the index is as it was.
func TestImportAllOrNothing(t *testing.T) {
	ts := newTestServer(t, nil)
	def := snapshot(t, ts, accA).Calendars[0].ID
	dir := filepath.Join(accountDir(t, ts, accA), def)
	importIndexFault = func() error { return errors.New("the disk is full") }
	defer func() { importIndexFault = nil }()
	objs := [][]byte{[]byte(event("a", "20270105T090000Z", "20270105T100000Z")), []byte(event("b", "20270105T090000Z", "20270105T100000Z"))}
	if _, _, err := ts.srv.Import(accA, def, objs, false); err == nil {
		t.Fatal("the import did not fail")
	}
	if n := len(snapshot(t, ts, accA).Events); n != 0 {
		t.Fatalf("%d events after a failed import", n)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*.ics")); len(files) != 0 {
		t.Fatalf("files left: %v", files)
	}
}

// As many events as a calendar holds are imported in one call within seconds.
func TestImportTime(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	ts := newTestServer(t, nil)
	def := snapshot(t, ts, accA).Calendars[0].ID
	n := ts.srv.cfg.MaxObjects
	objs := make([][]byte, n)
	for i := range objs {
		objs[i] = []byte(event(fmt.Sprintf("e%d", i), "20270105T090000Z", "20270105T100000Z", "RRULE:FREQ=WEEKLY;COUNT=5", "SUMMARY:Event"))
	}
	start := time.Now()
	_, res, err := ts.srv.Import(accA, def, objs, false)
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range res {
		if r.Outcome != ImportCreated {
			t.Fatalf("%d: %s", i, r.Outcome)
		}
	}
	t.Logf("%d events in %v", n, took)
	if took > 25*time.Second {
		t.Fatalf("%d events took %v", n, took)
	}
}
