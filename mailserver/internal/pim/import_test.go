// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pim

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/pimimport"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

type noAuth struct{}

func (noAuth) Authenticate(w http.ResponseWriter, r *http.Request) (caldav.Account, bool) {
	http.Error(w, "no", http.StatusUnauthorized)
	return caldav.Account{}, false
}

type noDir struct{}

func (noDir) Lookup(string) (caldav.Account, caldav.Locality, error) {
	return caldav.Account{}, caldav.Elsewhere, nil
}

// realStores is a CalDAV server and a contacts reader on storages of their own.
func realStores(t *testing.T) (*caldav.Server, *carddav.Contacts) {
	t.Helper()
	cst, err := caldav.OpenStorage(t.TempDir(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	cfg := caldav.DefaultConfig()
	cfg.InsecureHTTP = true
	cal, err := caldav.New(cfg, noAuth{}, noDir{}, cst, quiet)
	if err != nil {
		t.Fatal(err)
	}
	bst, err := carddav.OpenStorage(t.TempDir(), quiet)
	if err != nil {
		t.Fatal(err)
	}
	con, err := carddav.NewContacts(bst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	return cal, con
}

func importBody(extra string, file []byte) string {
	return body(`,"address":"a@example.com"` + extra + `,"data":"` + base64.StdEncoding.EncodeToString(file) + `"`)
}

func importAnswer(t *testing.T, w *httptest.ResponseRecorder) ImportAnswer {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var a ImportAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

const icsFile = "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//EN\nMETHOD:PUBLISH\nX-WR-CALNAME:Holidays\n" +
	"BEGIN:VEVENT\nUID:one\nDTSTAMP:20270101T000000Z\nDTSTART;VALUE=DATE:20270101\nSUMMARY:New year\nEND:VEVENT\n" +
	"BEGIN:VEVENT\nUID:two\nDTSTAMP:20270101T000000Z\nDTSTART:20270105T090000Z\nORGANIZER:mailto:a@example.com\nATTENDEE:mailto:x@example.org\nEND:VEVENT\n" +
	"BEGIN:VFREEBUSY\nUID:fb\nDTSTAMP:20270101T000000Z\nEND:VFREEBUSY\n" +
	"BEGIN:VEVENT\nUID:bad\nDTSTAMP:20270101T000000Z\nDTSTART:nope\nSUMMARY:Secret words\nEND:VEVENT\n" +
	"END:VCALENDAR\n"

func TestImportCalendarCall(t *testing.T) {
	cal, con := realStores(t)
	h := Handler(cal, con, nil, token, quiet)
	path := "/internal/v1/calendars/import"

	// Into a new calendar named after the file: two events stored, the invitation not sent, the rest counted.
	a := importAnswer(t, call(t, h, path, importBody(`,"new":true`, []byte(icsFile))))
	if !a.Into.Created || a.Into.DisplayName != "Holidays" || a.Objects != 4 || a.Counts["created"] != 2 || a.Counts["unsupported"] != 1 || a.Counts["invalid"] != 1 {
		t.Fatalf("answer %+v", a)
	}
	if len(a.Problems) != 2 || a.Problems[0].Type != "vfreebusy" || a.Problems[0].Position != 3 || a.Problems[1].Reason != "invalid" {
		t.Fatalf("problems %+v", a.Problems)
	}
	w := call(t, h, path, importBody(`,"new":true`, []byte(icsFile)))
	if strings.Contains(w.Body.String(), "Secret") || strings.Contains(w.Body.String(), "New year") {
		t.Fatalf("the answer quotes the file: %s", w.Body.String())
	}
	// That second one made a calendar of its own, whose events are elsewhere already.
	if b := importAnswer(t, w); b.Counts["elsewhere"] != 2 || b.Into.ID == a.Into.ID {
		t.Fatalf("second %+v", b)
	}
	// Into the first calendar again: existing; with replace: unchanged.
	b := importAnswer(t, call(t, h, path, importBody(`,"into":"`+a.Into.ID+`"`, []byte(icsFile))))
	if b.Counts["existing"] != 2 || b.Into.Created {
		t.Fatalf("again %+v", b)
	}
	b = importAnswer(t, call(t, h, path, importBody(`,"into":"`+a.Into.ID+`","replace":true`, []byte(icsFile))))
	if b.Counts["unchanged"] != 2 {
		t.Fatalf("replace %+v", b)
	}
	acc := caldav.Account{Address: "a@example.com", Mailbox: store.Mailbox{Tenant: tenant, ID: mailbox}}
	snap, err := cal.Snapshot(acc)
	if err != nil || len(snap.Events) != 2 {
		t.Fatalf("%v, %+v", err, snap)
	}

	// The refusals: a broken file says its line and never its text; bad requests; an unknown calendar.
	w = call(t, h, path, importBody("", []byte("Secret first line\nBEGIN:VCALENDAR\n")))
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"line":1`) || strings.Contains(w.Body.String(), "Secret") {
		t.Fatalf("broken file: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{
		body(`,"address":"a@example.com"`), // no data
		importBody(`,"into":"x"`, []byte(icsFile)),
		importBody(`,"into":"`+a.Into.ID+`","new":true`, []byte(icsFile)),
		importBody(`,"name":"Named"`, []byte(icsFile)), // a name without new
		importBody(`,"new":true,"name":"a\u0007b"`, []byte(icsFile)),
		importBody(`,"other":1`, []byte(icsFile)),
		body(`,"data":"` + base64.StdEncoding.EncodeToString([]byte(icsFile)) + `"`), // no address
	} {
		if w := call(t, h, path, bad); w.Code != http.StatusBadRequest {
			t.Fatalf("%.80s: %d", bad, w.Code)
		}
	}
	if w := call(t, h, path, importBody(`,"into":"00000000-0000-4000-8000-00000000abcd"`, []byte(icsFile))); w.Code != http.StatusNotFound {
		t.Fatalf("unknown calendar: %d", w.Code)
	}
	// A file larger than the limit is refused before it is read.
	big := bytes.Repeat([]byte("x"), pimimport.MaxFileBytes+1)
	if w := call(t, h, path, importBody("", big)); w.Code != http.StatusBadRequest {
		t.Fatalf("too large: %d", w.Code)
	}
	// Without the stores, or with a reader that cannot import, 503.
	if w := call(t, Handler(nil, nil, nil, token, quiet), path, importBody("", []byte(icsFile))); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no calendars: %d", w.Code)
	}
	if w := call(t, Handler(&fakeCal{}, &fakeCon{}, nil, token, quiet), path, importBody("", []byte(icsFile))); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no importer: %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(importBody("", []byte(icsFile))))
	r.Header.Set("Authorization", "Bearer wrong")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong token: %d", w.Code)
	}
}

func TestImportContactsCall(t *testing.T) {
	cal, con := realStores(t)
	h := Handler(cal, con, nil, token, quiet)
	path := "/internal/v1/contacts/import"
	file := []byte("BEGIN:VCARD\nVERSION:3.0\nFN:Ann Example\nN:Example;Ann;;;\nEMAIL:ann@example.com\nEND:VCARD\n" +
		"BEGIN:VCARD\nVERSION:2.1\nN:Old\nEND:VCARD\n" +
		"BEGIN:VCARD\nVERSION:4.0\nFN:Bo\nUID:bo\nEND:VCARD\n")
	a := importAnswer(t, call(t, h, path, importBody("", file)))
	if a.Into.Created || a.Into.ID == "" || a.Objects != 3 || a.Counts["created"] != 2 || a.Counts["version_2_1"] != 1 || a.Problems[0].Position != 2 || a.Problems[0].Type != "vcard" {
		t.Fatalf("answer %+v", a)
	}
	// The card without a UID is found again by the UID made for it.
	if b := importAnswer(t, call(t, h, path, importBody(`,"into":"`+a.Into.ID+`"`, file))); b.Counts["existing"] != 2 {
		t.Fatalf("again %+v", b)
	}
	b := importAnswer(t, call(t, h, path, importBody(`,"new":true,"name":"From the old phone"`, file)))
	if !b.Into.Created || b.Into.DisplayName != "From the old phone" || b.Counts["created"] != 2 {
		t.Fatalf("new book %+v", b)
	}
	list, err := con.List(store.Mailbox{Tenant: tenant, ID: mailbox}, a.Into.ID, "ann", 0, 10)
	if err != nil || list.Total != 1 || list.Contacts[0].Emails[0] != "ann@example.com" {
		t.Fatalf("%v %+v", err, list)
	}
	// No address is needed for contacts; nothing to import into a new book makes none.
	only21 := []byte("BEGIN:VCARD\nVERSION:2.1\nN:Old\nEND:VCARD\n")
	c := importAnswer(t, call(t, h, path, body(`,"new":true,"data":"`+base64.StdEncoding.EncodeToString(only21)+`"`)))
	if c.Into.ID != "" || c.Counts["version_2_1"] != 1 {
		t.Fatalf("only 2.1 %+v", c)
	}
	books, _ := con.AddressBooks(store.Mailbox{Tenant: tenant, ID: mailbox})
	if len(books) != 2 {
		t.Fatalf("%d address books", len(books))
	}
}

// Any request body is refused or gives valid ids, a valid target and a file within the limit.
func FuzzDecodeImport(f *testing.F) {
	f.Add([]byte(importBody(`,"new":true,"name":"x"`, []byte(icsFile))))
	f.Add([]byte(importBody(`,"into":"00000000-0000-4000-8000-00000000abcd","replace":true`, []byte("x"))))
	f.Add([]byte(`{"tenant":"../x","mailbox":"y","data":"!!"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		req, err := DecodeImport(bytes.NewReader(data))
		if err != nil {
			return
		}
		if !(store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}).Valid() || len(req.Data) == 0 || len(req.Data) > pimimport.MaxFileBytes ||
			req.Into != "" && (req.New || !store.ValidStoreID(req.Into)) || req.Name != "" && !req.New || len(req.Name) > maxNameBytes || hasControl(req.Name) {
			t.Fatalf("taken: %+v", req)
		}
	})
}
