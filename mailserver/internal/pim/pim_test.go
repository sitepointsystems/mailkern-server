package pim

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	token   = "service-token-for-tests"
	tenant  = "11111111-1111-4111-8111-111111111111"
	mailbox = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
)

// fakeCal records what it was asked and answers err when set.
type fakeCal struct {
	err   error
	asked []string
	acc   caldav.Account
}

func (f *fakeCal) Calendars(acc caldav.Account) ([]caldav.CalendarInfo, error) {
	f.asked, f.acc = append(f.asked, "calendars"), acc
	return []caldav.CalendarInfo{{ID: "c1", Name: "calendar", DisplayName: "Calendar <&>", Components: []string{"VEVENT"}}}, f.err
}
func (f *fakeCal) Events(acc caldav.Account, cal string, from, to int64, max int) (caldav.EventList, error) {
	f.asked, f.acc = append(f.asked, "events "+cal), acc
	return caldav.EventList{Instances: []caldav.Instance{{Event: "ZQ", Start: from, End: to}}}, f.err
}
func (f *fakeCal) Event(acc caldav.Account, cal, ev string) (caldav.Event, error) {
	f.asked, f.acc = append(f.asked, "event "+cal+" "+ev), acc
	return caldav.Event{Calendar: cal, Event: ev}, f.err
}
func (f *fakeCal) Invitations(acc caldav.Account, now int64) (caldav.InvitationList, error) {
	f.asked, f.acc = append(f.asked, "invitations"), acc
	return caldav.InvitationList{Invitations: []caldav.Invitation{}}, f.err
}
func (f *fakeCal) Answer(acc caldav.Account, cal, ev, answer, etag string) (caldav.Answered, error) {
	f.asked, f.acc = append(f.asked, "answer "+cal+" "+ev+" "+answer+" "+etag), acc
	return caldav.Answered{RepliedTo: "org@example.com"}, f.err
}
func (f *fakeCal) Now() int64 { return 1 }

type fakeCon struct {
	err   error
	asked []string
}

func (f *fakeCon) AddressBooks(mb store.Mailbox) ([]carddav.BookInfo, error) {
	f.asked = append(f.asked, "books "+mb.ID)
	return []carddav.BookInfo{{ID: "b1"}}, f.err
}
func (f *fakeCon) List(mb store.Mailbox, book, q string, off, max int) (carddav.ContactList, error) {
	f.asked = append(f.asked, "list "+book+" "+q)
	return carddav.ContactList{Contacts: []carddav.ContactSummary{}, Next: -1}, f.err
}
func (f *fakeCon) Contact(mb store.Mailbox, book, id string) (carddav.Contact, error) {
	f.asked = append(f.asked, "get "+book+" "+id)
	return carddav.Contact{Contact: id}, f.err
}

func (f *fakeCon) Photo(mb store.Mailbox, book, id string) (carddav.ContactPhoto, error) {
	f.asked = append(f.asked, "photo "+book+" "+id)
	return carddav.ContactPhoto{ContentType: "image/gif", Data: []byte("GIF89a"), Version: "v1"}, f.err
}

type fakeNotes struct {
	err   error
	asked []string
}

func (f *fakeNotes) List(mb store.Mailbox, q string, off, max int) (jmapd.NoteList, error) {
	f.asked = append(f.asked, fmt.Sprintf("list %s %d %d", q, off, max))
	return jmapd.NoteList{Notes: []jmapd.NoteSummary{}, Next: -1}, f.err
}
func (f *fakeNotes) Note(mb store.Mailbox, id string) (jmapd.NoteDetail, error) {
	f.asked = append(f.asked, "get "+id)
	return jmapd.NoteDetail{NoteSummary: jmapd.NoteSummary{Note: id}}, f.err
}

func call(t *testing.T, h http.Handler, path, body string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://mk-mail:8025"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	for _, x := range hdr {
		k, v, _ := strings.Cut(x, ": ")
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func body(ids string) string {
	return `{"tenant":"` + tenant + `","mailbox":"` + mailbox + `"` + ids + `}`
}

func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var p problem
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("not JSON: %s", w.Body.String())
	}
	return p.Error
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestTokenMethodAndBody(t *testing.T) {
	h := Handler(&fakeCal{}, &fakeCon{}, &fakeNotes{}, token, quiet)
	r := httptest.NewRequest(http.MethodPost, "/internal/v1/calendars/list", strings.NewReader(body("")))
	r.Header.Set("Authorization", "Bearer wrong")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong token: %d", w.Code)
	}
	// without a token set, nothing is served at all
	w = call(t, Handler(&fakeCal{}, &fakeCon{}, &fakeNotes{}, "", quiet), "/internal/v1/calendars/list", body(""))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no token configured: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodGet, "/internal/v1/calendars/list", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	for _, bad := range []string{
		"", "[]", `{"tenant":"x","mailbox":"y"}`, body(`,"extra":1`), body("") + body(""),
		body(`,"address":"A@example.com"`), body(`,"address":"a b@example.com"`), body(`,"address":"nobody"`),
		body(`,"query":"` + strings.Repeat("x", MaxBody) + `"`),
	} {
		if w := call(t, h, "/internal/v1/calendars/list", bad); w.Code != http.StatusBadRequest || errorOf(t, w) != "invalid_request" {
			t.Fatalf("body %.80q: %d %s", bad, w.Code, w.Body.String())
		}
	}
}

func TestCalendarCalls(t *testing.T) {
	cal := &fakeCal{}
	h := Handler(cal, nil, nil, token, quiet)
	w := call(t, h, "/internal/v1/calendars/list", body(""))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"display_name":"Calendar <&>"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if cal.acc.Mailbox != (store.Mailbox{Tenant: tenant, ID: mailbox}) {
		t.Fatalf("account %+v", cal.acc)
	}
	// the time range is checked before the calendar is asked
	for _, bad := range []string{
		body(`,"calendar":"c1"`), body(`,"calendar":"c1","from":10,"to":10`), body(`,"calendar":"c1","from":0,"to":99999999`),
		body(`,"from":0,"to":10`), body(`,"calendar":"c1","from":0,"to":10,"limit":5000`),
	} {
		if w := call(t, h, "/internal/v1/calendars/events", bad); w.Code != http.StatusBadRequest {
			t.Fatalf("events %s: %d", bad, w.Code)
		}
	}
	if w := call(t, h, "/internal/v1/calendars/events", body(`,"calendar":"c1","from":0,"to":3600`)); w.Code != http.StatusOK {
		t.Fatalf("events: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, h, "/internal/v1/calendars/event", body(`,"calendar":"c1","event":"ZQ"`)); w.Code != http.StatusBadRequest {
		t.Fatalf("an event without the address: %d", w.Code)
	}
	if w := call(t, h, "/internal/v1/calendars/invitations", body(`,"address":"a@example.com"`)); w.Code != http.StatusOK {
		t.Fatalf("invitations: %d", w.Code)
	}
	w = call(t, h, "/internal/v1/calendars/answer", body(`,"address":"a@example.com","calendar":"c1","event":"ZQ","answer":"accepted","etag":"e1"`))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"replied_to":"org@example.com"`) {
		t.Fatalf("answer: %d %s", w.Code, w.Body.String())
	}
	if cal.acc.Address != "a@example.com" {
		t.Fatalf("answered as %q", cal.acc.Address)
	}
	want := []string{"calendars", "events c1", "invitations", "answer c1 ZQ accepted e1"}
	if strings.Join(cal.asked, "|") != strings.Join(want, "|") {
		t.Fatalf("asked %q", cal.asked)
	}
	// the contacts are off here
	if w := call(t, h, "/internal/v1/contacts/books", body("")); w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "contacts_unavailable" {
		t.Fatalf("contacts off: %d %s", w.Code, w.Body.String())
	}
}

func TestErrorsSaySoWithoutContent(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		caldav.ErrNotFound:         {404, "not_found"},
		carddav.ErrNotFound:        {404, "not_found"},
		caldav.ErrChanged:          {409, "changed"},
		caldav.ErrNotInvited:       {409, "not_invited"},
		caldav.ErrRefused:          {409, "refused"},
		caldav.ErrBadAnswer:        {400, "invalid_answer"},
		caldav.ErrBusy:             {429, "busy"},
		errors.New("disk on fire"): {500, "store_error"},
	} {
		h := Handler(&fakeCal{err: err}, &fakeCon{err: err}, &fakeNotes{err: err}, token, quiet)
		for _, c := range []struct{ path, ids string }{
			{"/internal/v1/calendars/answer", `,"address":"a@example.com","calendar":"c1","event":"ZQ","answer":"accepted"`},
			{"/internal/v1/contacts/get", `,"address_book":"b1","contact":"ZQ"`},
			{"/internal/v1/contacts/photo", `,"address_book":"b1","contact":"ZQ"`},
		} {
			w := call(t, h, c.path, body(c.ids))
			if w.Code != want.status || errorOf(t, w) != want.code || strings.Contains(w.Body.String(), "fire") {
				t.Fatalf("%v on %s: %d %s", err, c.path, w.Code, w.Body.String())
			}
		}
	}
}

// The note calls (work item #741): the list searched and paged, one note by its id; not found and a store error
// say so without content; without the store they answer notes_unavailable.
func TestNoteCalls(t *testing.T) {
	nf := &fakeNotes{}
	h := Handler(nil, nil, nf, token, quiet)
	for _, c := range []struct {
		path, ids string
		status    int
	}{
		{"/internal/v1/notes/list", "", 200},
		{"/internal/v1/notes/list", `,"query":"plan","offset":50,"limit":200`, 200},
		{"/internal/v1/notes/list", `,"offset":-1`, 400},
		{"/internal/v1/notes/list", `,"limit":201`, 400},
		{"/internal/v1/notes/list", `,"query":"` + strings.Repeat("x", jmapd.MaxNoteQuery+1) + `"`, 400},
		{"/internal/v1/notes/get", `,"note":"n0123456789abcdef01234567"`, 200},
		{"/internal/v1/notes/get", "", 400},
		{"/internal/v1/notes/get", `,"note":"` + strings.Repeat("n", 65) + `"`, 400},
	} {
		if w := call(t, h, c.path, body(c.ids)); w.Code != c.status {
			t.Fatalf("%s %s: %d %s", c.path, c.ids, w.Code, w.Body.String())
		}
	}
	if strings.Join(nf.asked, "|") != "list  0 50|list plan 50 200|get n0123456789abcdef01234567" {
		t.Fatalf("asked %q", nf.asked)
	}
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		jmapd.ErrNoteNotFound:      {404, "not_found"},
		errors.New("disk on fire"): {500, "store_error"},
	} {
		w := call(t, Handler(nil, nil, &fakeNotes{err: err}, token, quiet), "/internal/v1/notes/get", body(`,"note":"n0123456789abcdef01234567"`))
		if w.Code != want.status || errorOf(t, w) != want.code || strings.Contains(w.Body.String(), "fire") {
			t.Fatalf("%v: %d %s", err, w.Code, w.Body.String())
		}
	}
	w := call(t, Handler(&fakeCal{}, &fakeCon{}, nil, token, quiet), "/internal/v1/notes/list", body(""))
	if w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "notes_unavailable" {
		t.Fatalf("no store: %d %s", w.Code, w.Body.String())
	}
}

func TestContactCalls(t *testing.T) {
	con := &fakeCon{}
	h := Handler(nil, con, nil, token, quiet)
	if w := call(t, h, "/internal/v1/calendars/list", body("")); w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "calendars_unavailable" {
		t.Fatalf("calendars off: %d %s", w.Code, w.Body.String())
	}
	for _, c := range []struct {
		path, ids string
		status    int
	}{
		{"/internal/v1/contacts/books", "", 200},
		{"/internal/v1/contacts/list", `,"address_book":"b1","query":"alpha"`, 200},
		{"/internal/v1/contacts/list", `,"query":"alpha"`, 400},
		{"/internal/v1/contacts/list", `,"address_book":"b1","offset":-1`, 400},
		{"/internal/v1/contacts/list", `,"address_book":"b1","limit":201`, 400},
		{"/internal/v1/contacts/get", `,"address_book":"b1","contact":"ZQ"`, 200},
		{"/internal/v1/contacts/get", `,"address_book":"b1"`, 400},
		{"/internal/v1/contacts/photo", `,"address_book":"b1","contact":"ZQ"`, 200},
		{"/internal/v1/contacts/photo", `,"address_book":"b1"`, 400},
		{"/internal/v1/contacts/photo", `,"contact":"ZQ"`, 400},
	} {
		if w := call(t, h, c.path, body(c.ids)); w.Code != c.status {
			t.Fatalf("%s %s: %d %s", c.path, c.ids, w.Code, w.Body.String())
		}
	}
	if strings.Join(con.asked, "|") != "books "+mailbox+"|list b1 alpha|get b1 ZQ|photo b1 ZQ" {
		t.Fatalf("asked %q", con.asked)
	}
}

// The photo call answers the type, the bytes in base64 and the version, which the control plane reads (#2759).
func TestPhotoCall(t *testing.T) {
	w := call(t, Handler(nil, &fakeCon{}, nil, token, quiet), "/internal/v1/contacts/photo", body(`,"address_book":"b1","contact":"ZQ"`))
	if got := strings.TrimSpace(w.Body.String()); got != `{"content_type":"image/gif","data":"R0lGODlh","version":"v1"}` {
		t.Fatalf("answered %s", got)
	}
}
