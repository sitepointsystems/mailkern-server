// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/calendars"
)

// The fake Graph's calendars, as Microsoft's v1.0 pages describe them: a view shows a series as its occurrences, only
// the primary calendar has a delta, the delta names what is gone by its own id, and a series gives its changed and
// cancelled occurrences only when they are asked for by name. They take only a token
// issued for Calendars.Read (fake_test.go).

// calNow is the clock of these tests: the view begins on 2025-12-21.
var calNow = time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)

type fakeRow struct {
	id  string
	key int // its changeKey, and when the delta last had it
}

type fakeEvent struct {
	fields map[string]any
	rows   []*fakeRow // a single event's own, or a series' occurrences
	files  int
	status int // what a GET of it answers instead
}

func (e *fakeEvent) id() string   { return e.fields["id"].(string) }
func (e *fakeEvent) series() bool { return e.fields["type"] == "seriesMaster" }
func (e *fakeEvent) start() string {
	return e.fields["start"].(map[string]any)["dateTime"].(string)
}

type fakeCalendar struct {
	id, name, owner string
	def, shared     bool
	events          []*fakeEvent
	removed         []*fakeRow
}

type fakeCalendars struct {
	base     string
	all      []*fakeCalendar
	seq      int
	pageSize int
	forget   bool     // the next delta link is answered 410
	gets     []string // the events asked for
	paths    []string
	bad      []string // requests not as Microsoft's pages have them
}

// put makes or changes an event from its JSON; a series has occurrences of them.
func (f *fakeCalendars) put(cal int, js string, occurrences int) *fakeEvent {
	var fields map[string]any
	if err := json.Unmarshal([]byte(js), &fields); err != nil {
		panic(err)
	}
	f.seq++
	c := f.all[cal]
	e := &fakeEvent{fields: fields}
	c.events = slices.DeleteFunc(c.events, func(x *fakeEvent) bool { return x.id() == e.id() })
	c.events = append(c.events, e)
	if !e.series() {
		e.rows = []*fakeRow{{e.id(), f.seq}}
	}
	for i := range occurrences {
		e.rows = append(e.rows, &fakeRow{fmt.Sprintf("%s-o%d", e.id(), i), f.seq})
	}
	return e
}

func plainEvent(id, subject, start string) string {
	return `{"id":"` + id + `","type":"singleInstance","iCalUId":"` + id + `@example.com","subject":"` + subject + `",
		"start":{"dateTime":"` + start + `.0000000","timeZone":"UTC"},"end":{"dateTime":"` + start + `.0000000","timeZone":"UTC"},"originalStartTimeZone":"UTC"}`
}

func (f *fakeCalendars) serve(w http.ResponseWriter, r *http.Request, p string, q url.Values) {
	f.paths = append(f.paths, p)
	refuse := func(status int) { writeJSON(w, status, map[string]any{"error": map[string]any{"code": "Refused"}}) }
	if p == "/me/calendars" {
		at, _ := strconv.Atoi(q.Get("$skip"))
		out := map[string]any{"value": []any{}}
		if at < len(f.all) {
			c := f.all[at]
			out["value"] = []any{map[string]any{"id": c.id, "name": c.name, "isDefaultCalendar": c.def, "isSharedWithMe": c.shared,
				"owner": map[string]any{"name": "x", "address": c.owner}}}
		}
		if at+1 < len(f.all) {
			out["@odata.nextLink"] = f.base + "/me/calendars?$skip=" + strconv.Itoa(at+1)
		}
		writeJSON(w, 200, out)
		return
	}
	if id, ok := strings.CutPrefix(p, "/me/events/"); ok {
		f.event(w, r, id, q)
		return
	}
	if p == "/me/calendarView/delta" {
		f.delta(w, q)
		return
	}
	id, what, _ := strings.Cut(strings.TrimPrefix(p, "/me/calendars/"), "/")
	i := slices.IndexFunc(f.all, func(c *fakeCalendar) bool { return c.id == id })
	if i < 0 {
		refuse(404)
		return
	}
	if q.Get("$select") != listedFields {
		f.bad = append(f.bad, p+" without its $select")
	}
	from, to := q.Get("startDateTime"), q.Get("endDateTime")
	switch what {
	case "calendarView":
		if from == "" || to == "" {
			refuse(400)
			return
		}
	case "events":
		filter, ok := strings.CutPrefix(q.Get("$filter"), "start/dateTime ge '")
		if !ok {
			refuse(400)
			return
		}
		from, to = strings.TrimSuffix(filter, "'"), "9999"
	default:
		refuse(400)
		return
	}
	var rows []any
	for _, e := range f.all[i].events {
		inside := e.start() >= strings.TrimSuffix(from, "Z") && e.start() < strings.TrimSuffix(to, "Z")
		switch {
		case !inside:
		case what == "events" && e.series():
			rows = append(rows, map[string]any{"id": e.id(), "type": "seriesMaster", "changeKey": "m" + strconv.Itoa(f.seq)})
		default:
			for _, row := range e.rows {
				rows = append(rows, f.listed(e, row))
			}
		}
	}
	at, _ := strconv.Atoi(q.Get("$skip"))
	end := min(at+f.pageSize, len(rows))
	out := map[string]any{"value": append([]any{}, rows[at:end]...)}
	if end < len(rows) {
		q.Set("$skip", strconv.Itoa(end))
		out["@odata.nextLink"] = f.base + p + "?" + q.Encode()
	}
	writeJSON(w, 200, out)
}

func (f *fakeCalendars) listed(e *fakeEvent, row *fakeRow) map[string]any {
	v := map[string]any{"id": row.id, "changeKey": "k" + strconv.Itoa(row.key), "type": e.fields["type"]}
	if e.series() {
		v["type"], v["seriesMasterId"] = "occurrence", e.id()
	}
	return v
}

func (f *fakeCalendars) delta(w http.ResponseWriter, q url.Values) {
	since, at := 0, 0
	from, to := q.Get("startDateTime"), q.Get("endDateTime")
	switch {
	case q.Get("$deltatoken") != "":
		if f.forget {
			f.forget = false
			writeJSON(w, 410, map[string]any{"error": map[string]any{"code": "SyncStateNotFound"}})
			return
		}
		fmt.Sscanf(q.Get("$deltatoken"), "%d_%s", &since, &to)
	case q.Get("$skiptoken") != "":
		fmt.Sscanf(q.Get("$skiptoken"), "%d_%d_%s", &since, &at, &to)
	case q.Get("$select") != "" || from == "" || to == "":
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
		return
	}
	c := f.all[slices.IndexFunc(f.all, func(c *fakeCalendar) bool { return c.def })]
	var rows []any
	for _, e := range c.events {
		if e.start() < "2025-12-21" || e.start() >= to {
			continue
		}
		for _, row := range e.rows {
			if row.key > since {
				rows = append(rows, f.listed(e, row))
			}
		}
	}
	for _, row := range c.removed {
		if since > 0 && row.key > since {
			rows = append(rows, map[string]any{"id": row.id, "@removed": map[string]any{"reason": "deleted"}})
		}
	}
	end := min(at+f.pageSize, len(rows))
	out := map[string]any{"value": append([]any{}, rows[at:end]...)}
	if end < len(rows) {
		out["@odata.nextLink"] = f.base + "/me/calendarView/delta?$skiptoken=" + fmt.Sprintf("%d_%d_%s", since, end, to)
	} else {
		out["@odata.deltaLink"] = f.base + "/me/calendarView/delta?$deltatoken=" + fmt.Sprintf("%d_%s", f.seq, to)
	}
	writeJSON(w, 200, out)
}

func (f *fakeCalendars) event(w http.ResponseWriter, r *http.Request, id string, q url.Values) {
	id, files := strings.CutSuffix(id, "/attachments")
	for _, c := range f.all {
		for _, e := range c.events {
			if e.id() != id {
				continue
			}
			if e.status != 0 {
				writeJSON(w, e.status, map[string]any{"error": map[string]any{"code": "Refused"}})
				return
			}
			if files {
				value := make([]any, e.files)
				for i := range value {
					value[i] = map[string]any{"id": strconv.Itoa(i)}
				}
				writeJSON(w, 200, map[string]any{"value": value})
				return
			}
			if !strings.Contains(r.Header.Get("Prefer"), `outlook.timezone="UTC"`) {
				f.bad = append(f.bad, id+" not asked in UTC")
			}
			out := maps.Clone(e.fields)
			if q.Get("$expand") == "exceptionOccurrences" && q.Get("$select") == seriesFields {
				writeJSON(w, 200, map[string]any{"id": id, "cancelledOccurrences": out["cancelledOccurrences"], "exceptionOccurrences": out["exceptionOccurrences"]})
				return
			}
			f.gets = append(f.gets, id)
			delete(out, "cancelledOccurrences")
			delete(out, "exceptionOccurrences")
			writeJSON(w, 200, out)
			return
		}
	}
	writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
}

// spy is the CalDAV server's directory and mailer: every message to anyone goes through one of them.
type spy struct {
	mu            sync.Mutex
	looked, mails int
}

func (s *spy) Lookup(string) (caldav.Account, caldav.Locality, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.looked++
	return caldav.Account{}, caldav.Elsewhere, nil
}

func (s *spy) HandITIP(caldav.Account, string, string, []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mails++
	return nil
}

func (s *spy) Authenticate(http.ResponseWriter, *http.Request) (caldav.Account, bool) {
	return caldav.Account{}, false
}

// organizer is the account of the import, which organizes the corpus' meeting.
var organizer = caldav.Account{Address: "alex@example.com", Mailbox: mb}

type calendarEnv struct {
	*env
	f   *fakeCalendars
	srv *caldav.Server
	spy *spy
}

func newCalendarEnv(t *testing.T, change func(*caldav.Config)) *calendarEnv {
	t.Helper()
	v := &calendarEnv{env: newEnv(t), spy: &spy{}}
	st, err := caldav.OpenStorage(t.TempDir(), slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	cfg := caldav.DefaultConfig()
	if change != nil {
		change(&cfg)
	}
	if v.srv, err = caldav.New(cfg, v.spy, v.spy, st, slogDiscard()); err != nil {
		t.Fatal(err)
	}
	v.srv.SetMailer(v.spy)
	v.e.SetCalendars(calendars.New(v.srv))
	v.f = &fakeCalendars{base: v.g.srv.URL + "/v1.0", pageSize: 3, all: []*fakeCalendar{
		{id: "AAMk-team", name: "Team", owner: "Alex@example.com"},
		{id: "AAMk-main", name: "Kalender", owner: "alex@example.com", def: true},
		{id: "AAMk-kim", name: "Kim", owner: "kim@example.com"},
		{id: "AAMk-boss", name: "Boss", owner: "alex@example.com", shared: true},
	}}
	v.g.cals = v.f
	v.f.put(1, eventCorpus["weekly-moved-cancelled"], 5)
	v.f.put(1, eventCorpus["meeting"], 0)
	v.f.put(1, eventCorpus["attachments"], 0).files = 2
	v.f.put(1, plainEvent("AAMk-old", "Too old", "2025-12-01T10:00:00"), 0)
	v.f.put(1, plainEvent("AAMk-far", "Far ahead", "2035-03-01T10:00:00"), 0)
	v.f.put(0, eventCorpus["all-day"], 0)
	v.f.put(0, eventCorpus["daily-across-daylight-change"], 4)
	v.f.put(2, plainEvent("AAMk-kims", "Not ours", "2026-12-24T10:00:00"), 0)
	return v
}

// run is one run of the import, with a source of its own as every run has.
func (v *calendarEnv) run(t *testing.T) migrate.Progress {
	t.Helper()
	cfg := v.g.config()
	cfg.Now = func() time.Time { return calNow }
	cfg.Calendar = true // an import that brings the calendars asks Calendars.Read with every token (#1697 S4)
	tokens, err := NewTokens(cfg, v.g.refresh)
	if err != nil {
		t.Fatal(err)
	}
	src, err := New(cfg, tokens)
	if err != nil {
		t.Fatal(err)
	}
	v.f.gets, v.f.paths = nil, nil
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: src, CatchUp: true, Calendar: true, Account: organizer.Address})
	if err != nil {
		t.Fatal(err)
	}
	noSecrets(t, "the log", v.logs.String())
	if len(v.f.bad) > 0 {
		t.Fatalf("asked wrongly: %v", v.f.bad)
	}
	if len(v.g.beta) > 0 {
		t.Fatalf("asked of the beta: %v", v.g.beta)
	}
	if v.spy.looked != 0 || v.spy.mails != 0 {
		t.Fatalf("scheduling messages: %d lookups, %d mails", v.spy.looked, v.spy.mails)
	}
	return p
}

// objects are the events of each calendar, by UID, unfolded.
func (v *calendarEnv) objects(t *testing.T) map[string]map[string]string {
	t.Helper()
	snap, err := v.srv.Snapshot(organizer)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]string{}
	for _, c := range snap.Calendars {
		out[c.DisplayName] = map[string]string{}
	}
	for i := range snap.Events {
		e := &snap.Events[i]
		data, err := v.srv.ReadEvent(organizer, e)
		if err != nil {
			t.Fatal(err)
		}
		out[snap.Calendar(e.Calendar).DisplayName][e.UID] = strings.ReplaceAll(string(data), "\r\n ", "")
	}
	return out
}

func uids(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }

const (
	weeklyUID = "040000008200E00074C5B7101A82E00800000000A1B2C3D4"
	weeklyID  = "AAMkAGI1-weekly"
)

func has(t *testing.T, object string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(object, w) {
			t.Errorf("no %q in\n%s", w, object)
		}
	}
}

// Every calendar of the person's own arrives, the default one in the account's own, the series whole with its changes,
// the window from 12 months back to all of the future; other people's are counted; a second run fetches no event and
// changes nothing; nothing is sent to anyone.
func TestCalendarsThroughTheEngine(t *testing.T) {
	v := newCalendarEnv(t, nil)
	p := v.run(t)
	if p.State != migrate.StateFinished || p.Calendar == nil || p.Calendar.Imported != 6 || p.Calendar.LeftOut != 0 ||
		p.Calendar.Skipped["shared"] != 2 || !maps.Equal(p.Calendar.Lost, map[string]int64{"attachments": 2}) {
		t.Fatalf("%+v %+v", p, p.Calendar)
	}
	got := v.objects(t)
	if len(got) != 2 || !slices.Equal(uids(got["Calendar"]), []string{weeklyUID, "AAMk-far@example.com", "att-1@example.com", "meeting-1@example.com"}) ||
		!slices.Equal(uids(got["Team"]), []string{"allday-1@example.com", "daily-1@example.com"}) {
		t.Fatalf("%v", got)
	}
	has(t, got["Calendar"][weeklyUID], "RRULE:FREQ=WEEKLY", "EXDATE;TZID=Europe/Berlin:20260119T090000", "RECURRENCE-ID;TZID=Europe/Berlin:20260112T090000", "Weekly planning (moved)")
	has(t, got["Calendar"]["meeting-1@example.com"], "ORGANIZER;CN=Alex Example:mailto:alex@example.com", "mailto:sam@example.com", "PARTSTAT=ACCEPTED")
	has(t, got["Calendar"]["att-1@example.com"], "2 attachments of this event were not brought across")
	if slices.Contains(v.f.paths, "/me/calendars/AAMk-kim/calendarView") {
		t.Error("another person's calendar was read")
	}
	if n := len(v.f.gets); n != 6 {
		t.Errorf("%d events fetched: %v", n, v.f.gets)
	}

	p = v.run(t)
	if len(v.f.gets) != 0 || p.Calendar.Imported != 6 || p.Calendar.LeftOut != 0 {
		t.Fatalf("%v fetched, %+v", v.f.gets, p.Calendar)
	}
	if again := v.objects(t); !maps.Equal(again["Calendar"], got["Calendar"]) || !maps.Equal(again["Team"], got["Team"]) {
		t.Error("the second run changed something")
	}

	// the spy sees what is sent when a person makes the same meeting here
	own := strings.ReplaceAll(got["Calendar"]["meeting-1@example.com"], "meeting-1@", "meeting-2@")
	snap, err := v.srv.Snapshot(organizer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.srv.CreateEvent(organizer, snap.Calendars[0].ID, []byte(own), caldav.PutOptions{Schedule: true}); err != nil {
		t.Fatal(err)
	}
	if v.spy.mails == 0 {
		t.Error("the spy sees no mail at all")
	}
}

// A changed event replaces its object, by the delta and by the changeKey; an occurrence moved or cancelled replaces its
// series, though the delta names only the occurrence; an event deleted at Microsoft stays.
func TestCalendarsCatchUp(t *testing.T) {
	v := newCalendarEnv(t, nil)
	v.run(t)

	v.f.put(1, strings.Replace(eventCorpus["meeting"], "Review; budget, Q3", "Review, moved", 1), 0)
	v.f.put(0, strings.Replace(eventCorpus["all-day"], "Conference", "Conference, longer", 1), 0)
	main := v.f.all[1]
	for _, e := range main.events {
		if e.id() == weeklyID {
			e.fields["cancelledOccurrences"] = []any{"OID.x.2026-01-19", "OID.x.2026-02-02"}
			f := e.rows[4]
			e.rows = e.rows[:4]
			v.f.seq++
			f.key = v.f.seq
			main.removed = append(main.removed, f)
		}
	}
	main.events = slices.DeleteFunc(main.events, func(e *fakeEvent) bool { return e.id() == "AAMkAGI1-att" })
	p := v.run(t)
	got := v.objects(t)
	if p.Calendar.Imported != 6 || len(got["Calendar"]) != 4 || len(got["Team"]) != 2 {
		t.Fatalf("%+v %v", p.Calendar, got)
	}
	has(t, got["Calendar"]["meeting-1@example.com"], "SUMMARY:Review\\, moved")
	has(t, got["Team"]["allday-1@example.com"], "SUMMARY:Conference\\, longer")
	has(t, got["Calendar"][weeklyUID], "EXDATE;TZID=Europe/Berlin:20260119T090000", "EXDATE;TZID=Europe/Berlin:20260202T090000")
	slices.Sort(v.f.gets)
	if want := []string{"AAMkAGI1-allday", "AAMkAGI1-meeting", weeklyID}; !slices.Equal(v.f.gets, want) {
		t.Errorf("fetched %v", v.f.gets)
	}

	// an occurrence of a series in another calendar moves: a new changeKey of one row
	for _, e := range v.f.all[0].events {
		if e.series() {
			v.f.seq++
			e.rows[1].key = v.f.seq
			e.fields["subject"] = "Stand-up, new"
		}
	}
	v.run(t)
	has(t, v.objects(t)["Team"]["daily-1@example.com"], "SUMMARY:Stand-up\\, new")
	if !slices.Equal(v.f.gets, []string{"AAMkAGI1-daily"}) {
		t.Errorf("fetched %v", v.f.gets)
	}

	// a delta link Graph has forgotten: listed from the start, and what did not change is not fetched
	v.f.forget = true
	if p = v.run(t); p.Calendar.Imported != 6 || slices.Contains(v.f.gets, "AAMkAGI1-meeting") {
		t.Fatalf("%+v, fetched %v", p.Calendar, v.f.gets)
	}
	if n := len(v.objects(t)["Calendar"]); n != 4 {
		t.Errorf("%d events", n)
	}
}

// A calendar over its limit and a UID that is in another calendar of the mailbox are in the counts, as is an event
// Graph refuses or that cannot be converted.
func TestCalendarsLeftOut(t *testing.T) {
	v := newCalendarEnv(t, func(c *caldav.Config) { c.MaxObjects = 3 })
	other, err := v.srv.ImportCalendar(organizer, "Mine")
	if err != nil {
		t.Fatal(err)
	}
	obj, err := eventFromJSON([]byte(eventCorpus["all-day"]), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.srv.Import(organizer, other.ID, [][]byte{obj.Data}, false); err != nil {
		t.Fatal(err)
	}
	v.f.put(0, plainEvent("AAMk-refused", "Refused", "2026-12-24T10:00:00"), 0).status = 400
	v.f.put(0, plainEvent("AAMk-gone", "Gone", "2026-12-24T10:00:00"), 0).status = 404
	v.f.put(0, strings.Replace(plainEvent("AAMk-bad", "Bad", "2026-12-24T10:00:00"), `"timeZone":"UTC"`, `"timeZone":"Nowhere"`, 1), 0)
	p := v.run(t)
	want := map[string]int64{migrate.EventFull: 1, migrate.EventElsewhere: 1, reasonRefused: 1, reasonMalformed: 1}
	if p.State != migrate.StateFinished || p.Calendar.Imported != 4 || !maps.Equal(p.Calendar.Reasons, want) {
		t.Fatalf("%+v %+v", p, p.Calendar)
	}
	if got := v.objects(t); len(got["Calendar"]) != 3 || len(got["Mine"]) != 1 || !slices.Equal(uids(got["Team"]), []string{"daily-1@example.com"}) {
		t.Fatalf("%v", got)
	}
}

// At most four requests at once, a 429 waited out, and every request with immutable ids.
func TestCalendarsWithinTheLimits(t *testing.T) {
	v := newCalendarEnv(t, nil)
	for i := range 20 {
		v.f.put(0, plainEvent(fmt.Sprintf("AAMk-n%02d", i), "Many", "2026-12-24T10:00:00"), 0)
	}
	v.g.slowBodies = 2 * time.Millisecond
	v.g.throttle = 3
	p := v.run(t)
	if p.Calendar.Imported != 26 || v.g.maxFlight > MaxConcurrent || len(v.g.badPrefer) != 0 {
		t.Fatalf("%+v, %d at once, %v", p.Calendar, v.g.maxFlight, v.g.badPrefer)
	}
}

// An import that brings the calendars refreshes its tokens with Calendars.Read and nothing it does not bring; one that
// does not asks the scope as it was, so an import signed in before goes on (#1697 S4).
func TestCalendarTokenScope(t *testing.T) {
	v := newCalendarEnv(t, nil)
	if p := v.run(t); p.Calendar == nil || p.Calendar.Imported == 0 || len(v.g.scopes) == 0 {
		t.Fatalf("%+v, asked %v", p.Calendar, v.g.scopes)
	}
	for _, s := range v.g.scopes {
		if s != Scope+" "+CalendarsPermission {
			t.Errorf("asked %q, want the calendars' scope", s)
		}
	}
}

// Without Calendars.Read, Graph refuses the calendars: the fake does as Graph does, so the tests above prove the scope.
func TestCalendarsNeedTheirPermission(t *testing.T) {
	v := newCalendarEnv(t, nil)
	cfg := v.g.config()
	cfg.Contacts = true // another kind's permission does not read them
	tokens, err := NewTokens(cfg, v.g.refresh)
	if err != nil {
		t.Fatal(err)
	}
	src, err := New(cfg, tokens)
	if err != nil {
		t.Fatal(err)
	}
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: src, CatchUp: true, Calendar: true, Account: organizer.Address})
	if err == nil || len(v.f.paths) != 0 || p.Calendar != nil && p.Calendar.Imported > 0 {
		t.Fatalf("calendars without Calendars.Read: %+v %v", p.Calendar, err)
	}
}

// The sign-in asks Calendars.Read only for an import that brings the calendars, with the other permissions or without.
func TestCalendarSignInScope(t *testing.T) {
	g := newFakeGraph(t)
	const token = "mailkern-test-service-token-0123456789abcdef"
	h := Handler(g.config(), token, slogDiscard())
	for _, c := range [][2]string{
		{`{"calendar":false}`, Scope},
		{`{"calendar":true}`, Scope + " " + CalendarsPermission},
		{`{"contacts":true}`, Scope + " " + ContactsPermission},
		{`{"contacts":true,"calendar":true}`, Scope + " " + ContactsPermission + " " + CalendarsPermission},
		{`{"archive":true,"contacts":true,"calendar":true}`, ArchiveScope + " " + ContactsPermission + " " + CalendarsPermission},
	} {
		body, want := c[0], c[1]
		g.scopes = nil
		r := httptest.NewRequest(http.MethodPost, SignInPath, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 201 || len(g.scopes) != 1 || g.scopes[0] != want {
			t.Errorf("%s: %d %v", body, w.Code, g.scopes)
		}
	}
	if CalendarsPermission != "https://graph.microsoft.com/Calendars.Read" {
		t.Errorf("CalendarsPermission: %q", CalendarsPermission)
	}
}

// The view is whole days and no longer than Graph takes.
func TestCalendarWindow(t *testing.T) {
	s := &Source{c: &client{cfg: Config{Now: func() time.Time { return calNow }}}}
	start, end := s.calendarWindow()
	if start != time.Date(2025, 12, 21, 0, 0, 0, 0, time.UTC) || end.Sub(start) != 1825*24*time.Hour {
		t.Errorf("%s %s", start, end)
	}
}

func TestSeriesVersion(t *testing.T) {
	a := seriesVersion(map[string]string{"1": "x", "2": "x"})
	if a == "" || a != seriesVersion(map[string]string{"2": "x", "1": "x"}) || a == seriesVersion(map[string]string{"1": "x"}) ||
		a == seriesVersion(map[string]string{"1": "x", "2": "y"}) || seriesVersion(map[string]string{"1": "x", "2": ""}) != "" {
		t.Error("a series' version does not follow its occurrences")
	}
}
