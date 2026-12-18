// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package discovery

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "99999999-9999-4999-8999-999999999999"
	token   = "test-service-token"
)

var (
	mbOne   = store.Mailbox{Tenant: tenantA, ID: "22222222-2222-4222-8222-222222222222"}
	mbTwo   = store.Mailbox{Tenant: tenantA, ID: "33333333-3333-4333-8333-333333333333"}
	mbOther = store.Mailbox{Tenant: tenantB, ID: "44444444-4444-4444-8444-444444444444"}
	// a mailbox id the store of tenant A does not have
	mbNone = store.Mailbox{Tenant: tenantA, ID: "55555555-5555-4555-8555-555555555555"}
)

// holds puts the mailboxes it names on hold.
type holds struct{ on atomic.Value }

func (h *holds) Held(mb store.Mailbox) bool {
	m, _ := h.on.Load().(map[store.Mailbox]bool)
	return m[mb]
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type fixture struct {
	st    *store.Store
	holds *holds
	srv   http.Handler
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "store"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	hs := &holds{}
	hs.on.Store(map[store.Mailbox]bool{})
	st.SetHolds(hs)
	return &fixture{st: st, holds: hs, srv: Handler(st, token, quiet())}
}

func (f *fixture) open(t *testing.T, mb store.Mailbox) *store.Handle {
	t.Helper()
	h, err := f.st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func message(from, to, subject, body string) string {
	return "From: " + from + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\nDate: Mon, 02 Mar 2026 09:00:00 +0000\r\n\r\n" + body + "\r\n"
}

func put(t *testing.T, h *store.Handle, folder, raw string, date time.Time) store.Message {
	t.Helper()
	m, err := h.Append(folder, strings.NewReader(raw), date, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var (
	jan = time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC)
	feb = time.Date(2026, 2, 10, 8, 0, 0, 0, time.UTC)
	mar = time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC)
)

// seed gives tenant A two mailboxes with mail in two folders, one message kept by a hold, and tenant B a mailbox
// with the same words.
func (f *fixture) seed(t *testing.T) {
	t.Helper()
	one := f.open(t, mbOne)
	put(t, one, one.Inbox(), message("Ann <ann@example.com>", "one@example.com", "Budget for the merger", "the merger numbers"), jan)
	put(t, one, one.Inbox(), message("Bob <bob@example.com>", "one@example.com", "Lunch", "sandwiches"), feb)
	sent, _ := one.FolderByName("Sent")
	put(t, one, sent.ID, message("one@example.com", "Carl <carl@example.com>", "Re: merger", "agreed on the merger"), mar)
	two := f.open(t, mbTwo)
	put(t, two, two.Inbox(), message("Ann <ann@example.com>", "two@example.com", "Merger timeline", "dates"), feb)
	gone := put(t, two, two.Inbox(), message("Dan <dan@example.com>", "two@example.com", "Shred the merger file", "please delete"), mar)
	f.holds.on.Store(map[store.Mailbox]bool{mbTwo: true})
	if _, err := two.Expunge(two.Inbox(), []uint32{gone.UID}); err != nil {
		t.Fatal(err)
	}
	other := f.open(t, mbOther)
	put(t, other, other.Inbox(), message("Ann <ann@example.com>", "x@example.com", "Merger elsewhere", "merger"), feb)
}

func (f *fixture) call(t *testing.T, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, r)
	return w
}

func (f *fixture) search(t *testing.T, req Request) SearchAnswer {
	t.Helper()
	w := f.call(t, SearchPath, req)
	if w.Code != http.StatusOK {
		t.Fatalf("search: %d %s", w.Code, w.Body.String())
	}
	var a SearchAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func both() []string { return []string{mbTwo.ID, mbOne.ID} }

func subjects(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Subject
	}
	return out
}

// A search across the tenant finds the messages of every mailbox named, in their folders and in the hold area, in
// the fixed order, and nothing of another tenant.
func TestSearchAcrossATenant(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	a := f.search(t, Request{Tenant: tenantA, Mailboxes: append(both(), mbOther.ID), Text: "merger"})
	got := subjects(a.Hits)
	want := []string{"Budget for the merger", "Re: merger", "Merger timeline", "Shred the merger file"}
	if !sameSet(got, want) || len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if a.Next != "" {
		t.Fatalf("a search within its bounds has no next: %q", a.Next)
	}
	for _, h := range a.Hits {
		if h.Mailbox == mbOther.ID {
			t.Fatal("a mailbox of another tenant was searched")
		}
		switch h.Subject {
		case "Shred the merger file":
			if h.Area != "held" || h.Folder != "INBOX" || h.Removed == 0 || h.UID != 0 || h.FolderID != "" {
				t.Fatalf("the held hit: %+v", h)
			}
		case "Re: merger":
			if h.Area != "folder" || h.Folder != "Sent" || h.UID == 0 || h.InternalDate != mar.Unix() {
				t.Fatalf("the Sent hit: %+v", h)
			}
			if h.From != "one@example.com" || h.To != "Carl <carl@example.com>" || h.Sent == 0 {
				t.Fatalf("the headline: %+v", h)
			}
		}
	}
	// the order: mailboxes by id (mbOne before mbTwo), and in mbTwo its folders before the hold area
	if a.Hits[len(a.Hits)-1].Area != "held" || a.Hits[0].Mailbox != mbOne.ID {
		t.Fatalf("the order: %+v", a.Hits)
	}
}

// The fields and the dates narrow a search; with none, every message is found.
func TestSearchConditions(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	cases := []struct {
		name string
		req  Request
		want []string
	}{
		{"from", Request{From: "ann"}, []string{"Budget for the merger", "Merger timeline"}},
		{"to", Request{To: "carl"}, []string{"Re: merger"}},
		{"subject", Request{Subject: "merger", From: "dan"}, []string{"Shred the merger file"}},
		{"phrase", Request{Text: `"merger numbers"`}, []string{"Budget for the merger"}},
		{"phrase in the wrong order", Request{Text: `"numbers merger"`}, nil},
		{"after", Request{Text: "merger", After: ptr(feb.Unix())}, []string{"Re: merger", "Merger timeline", "Shred the merger file"}},
		{"before", Request{Text: "merger", Before: ptr(feb.Unix())}, []string{"Budget for the merger"}},
		{"held only", Request{Held: "only"}, []string{"Shred the merger file"}},
		{"held excluded", Request{Text: "shred", Held: "exclude"}, nil},
		{"everything", Request{}, []string{"Budget for the merger", "Lunch", "Re: merger", "Merger timeline", "Shred the merger file"}},
		{"no letters", Request{Text: "!!"}, nil},
	}
	for _, indexed := range []bool{false, true} {
		if indexed {
			for _, mb := range []store.Mailbox{mbOne, mbTwo} {
				if _, err := f.st.RebuildSearch(mb); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, c := range cases {
			c.req.Tenant, c.req.Mailboxes = tenantA, both()
			got := subjects(f.search(t, c.req).Hits)
			if len(got) != len(c.want) || !sameSet(got, c.want) {
				t.Errorf("%s (indexed %v): got %q, want %q", c.name, indexed, got, c.want)
			}
		}
	}
}

// Page by page, every hit comes once, in the same order as in one page.
func TestSearchPagesWithTheCursor(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	all := f.search(t, Request{Tenant: tenantA, Mailboxes: both()}).Hits
	var paged []Hit
	cursor := ""
	for range 20 {
		a := f.search(t, Request{Tenant: tenantA, Mailboxes: both(), Limit: 2, Cursor: cursor})
		paged = append(paged, a.Hits...)
		if cursor = a.Next; cursor == "" {
			break
		}
	}
	if cursor != "" || !slices.EqualFunc(all, paged, func(a, b Hit) bool { return a.Blob == b.Blob && a.Area == b.Area }) {
		t.Fatalf("paged %q, all %q", subjects(paged), subjects(all))
	}
}

// A search that comes to a bound of its work stops after a whole message and goes on from there.
func TestSearchStopsAtItsBounds(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	defer func(e, r int) { maxExamined, maxReads = e, r }(maxExamined, maxReads)
	for _, bound := range []string{"examined", "reads"} {
		maxExamined, maxReads = 200_000, 5_000
		if bound == "examined" {
			maxExamined = 1
		} else {
			maxReads = 1
		}
		var found []string
		cursor, calls := "", 0
		for calls = 1; calls < 20; calls++ {
			a := f.search(t, Request{Tenant: tenantA, Mailboxes: both(), Text: "merger", Cursor: cursor})
			found = append(found, subjects(a.Hits)...)
			if cursor = a.Next; cursor == "" {
				break
			}
		}
		if len(found) != 4 || calls < 4 {
			t.Fatalf("%s: %q in %d calls", bound, found, calls)
		}
	}
}

// A search past its time still looks at one message, so it moves on, and answers a cursor.
func TestSearchStopsAtItsTime(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	defer func(d time.Duration) { searchTime = d }(searchTime)
	searchTime = -time.Second
	a := f.search(t, Request{Tenant: tenantA, Mailboxes: both()})
	if len(a.Hits) != 1 || a.Examined != 1 || a.Next == "" {
		t.Fatalf("%+v", a)
	}
	b := f.search(t, Request{Tenant: tenantA, Mailboxes: both(), Cursor: a.Next})
	if len(b.Hits) != 1 || b.Hits[0].Blob == a.Hits[0].Blob {
		t.Fatalf("%+v", b)
	}
}

// A mailbox the store does not have is not made by a search; a mailbox of another tenant is not found under this one.
func TestSearchMakesNothing(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	a := f.search(t, Request{Tenant: tenantA, Mailboxes: []string{mbNone.ID}})
	if len(a.Hits) != 0 {
		t.Fatalf("%+v", a)
	}
	ids, err := f.st.MailboxIDs(tenantA)
	if err != nil || slices.Contains(ids, mbNone.ID) {
		t.Fatalf("the search made the mailbox: %v %v", ids, err)
	}
	if a := f.search(t, Request{Tenant: tenantA, Mailboxes: []string{mbOther.ID}}); len(a.Hits) != 0 {
		t.Fatalf("another tenant's mailbox: %+v", a)
	}
}

// Every request outside the rules is refused before the store is read.
func TestRefusals(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	r := httptest.NewRequest(http.MethodPost, SearchPath, strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	f.srv.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("without the token: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodPost, SearchPath, strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer wrong")
	w = httptest.NewRecorder()
	f.srv.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong token: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodGet, ExportPath, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	f.srv.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	many := make([]string, MaxMailboxes+1)
	for i := range many {
		many[i] = mbOne.ID
	}
	for name, body := range map[string]any{
		"unknown field":    map[string]any{"tenant": tenantA, "mailboxes": both(), "folder": "INBOX"},
		"bad tenant":       Request{Tenant: "../" + tenantA, Mailboxes: both()},
		"no mailbox":       Request{Tenant: tenantA},
		"bad mailbox":      Request{Tenant: tenantA, Mailboxes: []string{"x"}},
		"twice":            Request{Tenant: tenantA, Mailboxes: []string{mbOne.ID, mbOne.ID}},
		"too many":         Request{Tenant: tenantA, Mailboxes: many},
		"long text":        Request{Tenant: tenantA, Mailboxes: both(), Text: strings.Repeat("a", MaxText+1)},
		"bad held":         Request{Tenant: tenantA, Mailboxes: both(), Held: "all"},
		"negative date":    Request{Tenant: tenantA, Mailboxes: both(), After: ptr(-1)},
		"large page":       Request{Tenant: tenantA, Mailboxes: both(), Limit: MaxPage + 1},
		"negative limit":   Request{Tenant: tenantA, Mailboxes: both(), Limit: -1},
		"foreign cursor":   Request{Tenant: tenantA, Mailboxes: both(), Cursor: mbOther.ID + ".held." + strings.Repeat("a", 32)},
		"bad cursor":       Request{Tenant: tenantA, Mailboxes: both(), Cursor: mbOne.ID + ".x.1"},
		"leading zero":     Request{Tenant: tenantA, Mailboxes: both(), Cursor: mbOne.ID + "." + mbTwo.ID + ".01"},
		"too many words":   Request{Tenant: tenantA, Mailboxes: both(), Text: strings.Repeat("w ", 17)},
		"date after 9999":  Request{Tenant: tenantA, Mailboxes: both(), Before: ptr(maxUnix + 1)},
		"label of another": Request{Tenant: tenantA, Mailboxes: both(), Labels: map[string]Label{mbOther.ID: {ID: "mbx_1", Address: "x@example.com"}}},
		"label with space": Request{Tenant: tenantA, Mailboxes: both(), Labels: map[string]Label{mbOne.ID: {ID: "mbx_1", Address: "x @example.com"}}},
		"label id":         Request{Tenant: tenantA, Mailboxes: both(), Labels: map[string]Label{mbOne.ID: {ID: "../x", Address: "x@example.com"}}},
	} {
		if w := f.call(t, SearchPath, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := f.call(t, ExportPath, Request{Tenant: tenantA, Mailboxes: both(), Limit: MaxExportMessages + 1}); w.Code != http.StatusBadRequest {
		t.Errorf("a large export: %d", w.Code)
	}
	noStore := Handler(nil, token, quiet())
	r = httptest.NewRequest(http.MethodPost, SearchPath, strings.NewReader(`{"tenant":"`+tenantA+`","mailboxes":["`+mbOne.ID+`"]}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	noStore.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "discovery_unavailable") {
		t.Fatalf("without a store: %d %s", w.Code, w.Body.String())
	}
}

func readExport(t *testing.T, w *httptest.ResponseRecorder) (map[string][]byte, Manifest) {
	t.Helper()
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for i, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		files[zf.Name] = data
		if zf.Name == "manifest.json" && i != len(zr.File)-1 {
			t.Fatal("the manifest is not the last file")
		}
	}
	var man Manifest
	if err := json.Unmarshal(files["manifest.json"], &man); err != nil {
		t.Fatalf("manifest: %v", err)
	}
	return files, man
}

// The export holds each message found byte for byte, with its SHA-256 in the manifest, the kept one too.
func TestExport(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	labels := map[string]Label{mbOne.ID: {ID: "mbx_one", Address: "one@example.com"}, mbTwo.ID: {ID: "mbx_two", Address: "two@example.com"}}
	files, man := readExport(t, f.call(t, ExportPath, Request{Tenant: tenantA, Mailboxes: both(), Labels: labels, Text: "merger"}))
	if man.Format != ExportFormat || man.Version != 1 || man.Tenant != tenantA || !man.Complete || man.Next != "" {
		t.Fatalf("%+v", man)
	}
	if len(man.Messages) != 4 || len(files) != 5 || man.Counts["messages"] != 4 || man.Query.Text != "merger" || man.Query.Mailboxes != 2 {
		t.Fatalf("%d messages, %d files, %+v", len(man.Messages), len(files), man)
	}
	held := 0
	for _, e := range man.Messages {
		if l := labels[e.Mailbox]; e.MailboxID != l.ID || e.MailboxAddress != l.Address {
			t.Fatalf("the label of %+v", e)
		}
		data := files[e.Path]
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != e.SHA256 || int64(len(data)) != e.Size || !bytes.Contains(data, []byte("erger")) {
			t.Fatalf("%s: the file is not the message", e.Path)
		}
		var original io.ReadCloser
		var err error
		if e.Area == "held" {
			held++
			if !strings.Contains(e.Path, "/held/") || e.Removed == "" {
				t.Fatalf("%+v", e)
			}
			original, err = f.st.OpenHeldCopy(store.Mailbox{Tenant: tenantA, ID: e.Mailbox}, e.Blob)
		} else {
			original, err = f.st.OpenBlob(store.Mailbox{Tenant: tenantA, ID: e.Mailbox}, e.Blob)
		}
		if err != nil {
			t.Fatal(err)
		}
		want, _ := io.ReadAll(original)
		original.Close()
		if !bytes.Equal(want, data) {
			t.Fatalf("%s differs from the store's file", e.Path)
		}
	}
	if held != 1 {
		t.Fatalf("%d held", held)
	}
}

// An export of fewer messages than found says where the next one starts, and the parts together are the whole.
func TestExportInParts(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	var all []string
	cursor := ""
	for parts := 1; ; parts++ {
		_, man := readExport(t, f.call(t, ExportPath, Request{Tenant: tenantA, Mailboxes: both(), Limit: 2, Cursor: cursor}))
		for _, e := range man.Messages {
			all = append(all, e.Blob)
		}
		if man.Complete != (man.Next == "") {
			t.Fatalf("%+v", man)
		}
		if cursor = man.Next; cursor == "" {
			break
		}
		if parts > 10 {
			t.Fatal("the export does not end")
		}
	}
	if len(all) != 5 {
		t.Fatalf("%d messages over the parts", len(all))
	}
	slices.Sort(all)
	if len(slices.Compact(all)) != 5 {
		t.Fatal("a message came twice")
	}
}

// An export stops at its bytes after a whole message.
func TestExportStopsAtItsBytes(t *testing.T) {
	f := newFixture(t)
	f.seed(t)
	defer func(b int64) { maxExportBytes = b }(maxExportBytes)
	maxExportBytes = 1
	_, man := readExport(t, f.call(t, ExportPath, Request{Tenant: tenantA, Mailboxes: both()}))
	if len(man.Messages) != 1 || man.Complete || man.Next == "" {
		t.Fatalf("%+v", man)
	}
}

func ptr(v int64) *int64 { return &v }

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
