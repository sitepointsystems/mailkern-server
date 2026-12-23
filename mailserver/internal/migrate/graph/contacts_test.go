// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/addressbooks"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// The fake Graph's contacts: the default folder, the folders under it, and each folder's delta, which gives the
// contacts changed since its token (a change is a new seq).

type fakeContact struct {
	fields    map[string]any // the contact's JSON, without its id
	id        string
	seq       int
	removed   bool
	photo     []byte
	photoType string
}

type fakeContactFolder struct {
	id, name, parent string // parent "" is the default folder itself
	contacts         []*fakeContact
}

func (g *fakeGraph) defaultContacts() *fakeContactFolder {
	for _, f := range g.cfolders {
		if f.parent == "" {
			return f
		}
	}
	return nil
}

func (g *fakeGraph) contactFolder(id string) *fakeContactFolder {
	for _, f := range g.cfolders {
		if f.id == id {
			return f
		}
	}
	return nil
}

// contact adds or changes a contact.
func (g *fakeGraph) contact(folder, id string, fields map[string]any) *fakeContact {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.contactSeq++
	f := g.contactFolder(folder)
	for _, c := range f.contacts {
		if c.id == id {
			c.fields, c.seq = fields, g.contactSeq
			return c
		}
	}
	c := &fakeContact{id: id, fields: fields, seq: g.contactSeq}
	f.contacts = append(f.contacts, c)
	return c
}

func (g *fakeGraph) serveContacts(w http.ResponseWriter, p string, q url.Values) {
	g.paths = append(g.paths, p)
	notFound := func() { writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}}) }
	switch {
	case p == "/me/contacts":
		def := g.defaultContacts()
		value := []any{}
		if def != nil && len(def.contacts) > 0 && q.Get("$top") == "1" {
			value = append(value, map[string]any{"parentFolderId": def.id})
		}
		writeJSON(w, 200, map[string]any{"value": value})
	case p == "/me/contactFolders":
		def := g.defaultContacts()
		if def == nil {
			writeJSON(w, 200, map[string]any{"value": []any{}})
			return
		}
		g.listContactFolders(w, def.id, "", q)
	case strings.HasSuffix(p, "/childFolders"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/me/contactFolders/"), "/childFolders")
		if g.contactFolder(id) == nil {
			notFound()
			return
		}
		g.listContactFolders(w, id, id, q)
	case strings.HasSuffix(p, "/contacts/delta"):
		g.contactDelta(w, strings.TrimSuffix(strings.TrimPrefix(p, "/me/contactFolders/"), "/contacts/delta"), q)
	case strings.HasSuffix(p, "/photo/$value"):
		parts := strings.Split(strings.TrimPrefix(p, "/me/contactFolders/"), "/")
		f := g.contactFolder(parts[0])
		if f == nil || len(parts) != 5 {
			notFound()
			return
		}
		for _, c := range f.contacts {
			if c.id == parts[2] && c.photo != nil {
				w.Header().Set("Content-Type", c.photoType)
				_, _ = w.Write(c.photo)
				return
			}
		}
		notFound()
	case strings.HasPrefix(p, "/me/contactFolders/") && !strings.Contains(strings.TrimPrefix(p, "/me/contactFolders/"), "/"):
		f := g.contactFolder(strings.TrimPrefix(p, "/me/contactFolders/"))
		if f == nil {
			notFound()
			return
		}
		writeJSON(w, 200, map[string]any{"id": f.id, "displayName": f.name})
	default:
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
	}
}

// listContactFolders answers the folders under parent, one a page.
func (g *fakeGraph) listContactFolders(w http.ResponseWriter, parent, path string, q url.Values) {
	var kids []*fakeContactFolder
	for _, f := range g.cfolders {
		if f.parent == parent {
			kids = append(kids, f)
		}
	}
	at, _ := strconv.Atoi(q.Get("$skip"))
	out := map[string]any{"value": []any{}}
	if at < len(kids) {
		out["value"] = []any{map[string]any{"id": kids[at].id, "displayName": kids[at].name, "parentFolderId": parent}}
	}
	if at+1 < len(kids) {
		base := g.srv.URL + "/v1.0/me/contactFolders"
		if path != "" {
			base += "/" + path + "/childFolders"
		}
		out["@odata.nextLink"] = base + "?$select=id,displayName&$top=100&$skip=" + strconv.Itoa(at+1)
	}
	writeJSON(w, 200, out)
}

// contactDelta answers a folder's delta: pages of pageSize of the contacts changed since the token (all on the first
// call, without those removed), then a delta link with the current seq.
func (g *fakeGraph) contactDelta(w http.ResponseWriter, id string, q url.Values) {
	f := g.contactFolder(id)
	if f == nil {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"code": "ErrorItemNotFound"}})
		return
	}
	since, at := 0, 0
	switch {
	case q.Get("$deltatoken") != "":
		if g.forget {
			g.forget = false
			writeJSON(w, 410, map[string]any{"error": map[string]any{"code": "SyncStateNotFound"}})
			return
		}
		since, _ = strconv.Atoi(q.Get("$deltatoken"))
	case q.Get("$skiptoken") != "":
		s, a, _ := strings.Cut(q.Get("$skiptoken"), "-")
		since, _ = strconv.Atoi(s)
		at, _ = strconv.Atoi(a)
	case q.Get("$select") != contactFields:
		writeJSON(w, 400, map[string]any{"error": map[string]any{"code": "BadRequest"}})
		return
	}
	var view []*fakeContact
	for _, c := range f.contacts {
		if c.seq > since && (since > 0 || !c.removed) {
			view = append(view, c)
		}
	}
	end := min(at+g.pageSize, len(view))
	value := []any{}
	for _, c := range view[at:end] {
		v := map[string]any{"id": c.id}
		if c.removed {
			v["@removed"] = map[string]any{"reason": "deleted"}
		} else {
			for k, x := range c.fields {
				v[k] = x
			}
		}
		value = append(value, v)
	}
	out := map[string]any{"value": value}
	base := g.srv.URL + "/v1.0/me/contactFolders/" + id + "/contacts/delta"
	if end < len(view) {
		out["@odata.nextLink"] = base + "?$skiptoken=" + strconv.Itoa(since) + "-" + strconv.Itoa(end)
	} else {
		out["@odata.deltaLink"] = base + "?$deltatoken=" + strconv.Itoa(g.contactSeq)
	}
	writeJSON(w, 200, out)
}

var jpeg = append([]byte{0xff, 0xd8, 0xff, 0xe0}, bytes.Repeat([]byte{7}, 300)...)

// fullContact is a contact with every field the conversion knows.
func fullContact() map[string]any {
	return map[string]any{
		"changeKey": "EQAAABYAAAA", "lastModifiedDateTime": "2026-11-02T09:10:11Z",
		"displayName": "Dr. Ada Q. Example Jr.", "givenName": "Ada", "middleName": "Q.", "surname": "Example",
		"title": "Dr.", "generation": "Jr.", "nickName": "Addy", "initials": "A.Q.E.", "fileAs": "Example, Ada",
		"yomiGivenName": "Ada-yomi", "yomiSurname": "Example-yomi", "yomiCompanyName": "Company-yomi",
		"emailAddresses": []any{map[string]any{"name": "Ada", "address": "ada@example.com"}, map[string]any{"name": "", "address": "ada.private@example.com"}, map[string]any{"name": "x", "address": ""}},
		"imAddresses":    []any{"sip:ada@example.com", "ada_example"},
		"businessPhones": []any{"+45 11 22 33 44"}, "homePhones": []any{"+45 55 66 77 88", ""}, "mobilePhone": "+45 99 00 11 22",
		"jobTitle": "Chief engineer", "companyName": "Example; Sons, Ltd", "department": "R&D", "officeLocation": "Building 2",
		"profession": "Engineer", "businessHomePage": "https://example.com/ada", "assistantName": "Ben Example", "manager": "Cleo Example",
		"homeAddress":     map[string]any{"street": "Example Street 1\r\nSecond floor", "city": "Exampleton", "state": "", "countryOrRegion": "Denmark", "postalCode": "1000"},
		"businessAddress": map[string]any{"street": "Office Road 2", "city": "Exampleton", "postalCode": "2000"},
		"otherAddress":    map[string]any{},
		"birthday":        "1604-07-04T11:59:00Z", "personalNotes": "Met at a conference.\nLikes tea.",
		"spouseName": "Dan Example", "children": []any{"Eve Example", "Finn Example"}, "categories": []any{"Friends", "Work, mostly"},
	}
}

// Every field of a contact lands in the card, those an address book has no place for as X- properties.
func TestContactCard(t *testing.T) {
	var c wireContact
	b, _ := json.Marshal(fullContact())
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	c.ID = "AAMkContact1"
	card, err := contactCard(&c, &photo{mediaType: "image/jpeg", data: jpeg})
	if err != nil {
		t.Fatal(err)
	}
	s := string(card)
	unfolded := strings.ReplaceAll(s, "\r\n ", "")
	for _, want := range []string{
		"BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + contactUID("AAMkContact1") + "\r\n",
		"\r\nFN:Dr. Ada Q. Example Jr.\r\n",
		"\r\nN:Example;Ada;Q.;Dr.;Jr.\r\n",
		"\r\nNICKNAME:Addy\r\n",
		"\r\nX-PHONETIC-FIRST-NAME:Ada-yomi\r\n", "\r\nX-PHONETIC-LAST-NAME:Example-yomi\r\n", "\r\nX-PHONETIC-ORG:Company-yomi\r\n",
		"\r\nORG:Example\\; Sons\\, Ltd;R&D\r\n",
		"\r\nTITLE:Chief engineer\r\n", "\r\nROLE:Engineer\r\n",
		"\r\nEMAIL;PREF=1:ada@example.com\r\n", "\r\nEMAIL:ada.private@example.com\r\n",
		"\r\nTEL;VALUE=text;TYPE=work,voice:+45 11 22 33 44\r\n", "\r\nTEL;VALUE=text;TYPE=home,voice:+45 55 66 77 88\r\n",
		"\r\nTEL;VALUE=text;TYPE=cell:+45 99 00 11 22\r\n",
		"\r\nADR;TYPE=home:;;Example Street 1\\nSecond floor;Exampleton;;1000;Denmark\r\n",
		"\r\nADR;TYPE=work:;;Office Road 2;Exampleton;;2000;\r\n",
		"\r\nURL;TYPE=work:https://example.com/ada\r\n",
		"\r\nBDAY:--0704\r\n",
		"\r\nNOTE:Met at a conference.\\nLikes tea.\r\n",
		"\r\nCATEGORIES:Friends,Work\\, mostly\r\n",
		"\r\nRELATED;VALUE=text;TYPE=spouse:Dan Example\r\n",
		"\r\nRELATED;VALUE=text;TYPE=child:Eve Example\r\n", "\r\nRELATED;VALUE=text;TYPE=child:Finn Example\r\n",
		"\r\nIMPP:sip:ada@example.com\r\n", "\r\nX-MS-IMADDRESS:ada_example\r\n",
		"\r\nX-MS-ASSISTANT:Ben Example\r\n", "\r\nX-MS-MANAGER:Cleo Example\r\n",
		"\r\nX-MS-OFFICE-LOCATION:Building 2\r\n", "\r\nX-MS-INITIALS:A.Q.E.\r\n", "\r\nX-MS-FILE-AS:Example\\, Ada\r\n",
		"\r\nREV:20261102T091011Z\r\n",
		"\r\nPHOTO:data:image/jpeg;base64,/9j/4AcH",
	} {
		if !strings.Contains(unfolded, want) {
			t.Errorf("no %q in\n%s", want, unfolded)
		}
	}
	if strings.Count(s, "\r\nEMAIL") != 2 || strings.Count(s, "\r\nTEL") != 3 || strings.Count(s, "\r\nADR") != 2 {
		t.Errorf("an empty value made a property:\n%s", s)
	}
	again, _ := contactCard(&c, &photo{mediaType: "image/jpeg", data: jpeg})
	if !bytes.Equal(card, again) {
		t.Error("the same contact makes another card")
	}
}

// A contact with nothing but an id still makes a card; the name falls back as a person would read it.
func TestContactCardNames(t *testing.T) {
	for _, tc := range []struct {
		fields map[string]any
		fn     string
	}{
		{map[string]any{}, ""},
		{map[string]any{"givenName": "Ada", "surname": "Example"}, "Ada Example"},
		{map[string]any{"companyName": "Example Ltd"}, "Example Ltd"},
		{map[string]any{"emailAddresses": []any{map[string]any{"address": "x@example.com"}}}, "x@example.com"},
		{map[string]any{"birthday": "1990-02-03T00:00:00Z"}, ""},
	} {
		var c wireContact
		b, _ := json.Marshal(tc.fields)
		_ = json.Unmarshal(b, &c)
		c.ID = "id"
		card, err := contactCard(&c, nil)
		if err != nil {
			t.Fatalf("%v: %v", tc.fields, err)
		}
		if !strings.Contains(string(card), "\r\nFN:"+tc.fn+"\r\n") {
			t.Errorf("%v:\n%s", tc.fields, card)
		}
	}
	if b := birthday("1990-02-03T11:59:00Z"); b != "19900203" {
		t.Errorf("birthday %q", b)
	}
}

func slogDiscard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type contactEnv struct {
	*env
	d *carddav.Direct
}

func newContactEnv(t *testing.T) *contactEnv {
	t.Helper()
	v := newEnv(t)
	cst, err := carddav.OpenStorage(filepath.Join(t.TempDir(), "contacts"), slogDiscard())
	if err != nil {
		t.Fatal(err)
	}
	d, err := carddav.NewDirect(cst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	v.e.SetAddressBooks(addressbooks.New(d))
	cfg := v.g.config()
	cfg.Contacts = true // an import that brings the contacts asks Contacts.Read with every token (#1147 S4)
	tokens, err := NewTokens(cfg, testRefresh)
	if err != nil {
		t.Fatal(err)
	}
	if v.src, err = New(cfg, tokens); err != nil {
		t.Fatal(err)
	}
	v.g.cfolders = []*fakeContactFolder{
		{id: "AAMk-cdefault", name: "Contacts"},
		{id: "AAMk-cfamily", name: "Family", parent: "AAMk-cdefault"},
		{id: "AAMk-ckids", name: "Kids", parent: "AAMk-cfamily"},
		{id: "AAMk-cwork", name: "Work", parent: "AAMk-cdefault"},
	}
	ada := v.g.contact("AAMk-cdefault", "AAMk-ada", fullContact())
	ada.photo, ada.photoType = jpeg, "image/jpeg"
	v.g.contact("AAMk-cdefault", "AAMk-ben", map[string]any{"displayName": "Ben Example", "lastModifiedDateTime": "2026-10-01T00:00:00Z"})
	v.g.contact("AAMk-cdefault", "AAMk-cleo", map[string]any{"displayName": "Cleo Example"})
	v.g.contact("AAMk-cfamily", "AAMk-dan", map[string]any{"displayName": "Dan Example"})
	v.g.contact("AAMk-ckids", "AAMk-eve", map[string]any{"displayName": "Eve Example"})
	return &contactEnv{env: v, d: d}
}

func (v *contactEnv) run(t *testing.T) migrate.Progress {
	t.Helper()
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: v.src, CatchUp: true, Contacts: true})
	if err != nil {
		t.Fatal(err)
	}
	noSecrets(t, "the log", v.logs.String())
	return p
}

// books is each address book's name and its cards' FN, sorted.
func (v *contactEnv) books(t *testing.T) map[string][]string {
	t.Helper()
	snap, err := v.d.Snapshot(mb)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, b := range snap.Books {
		out[b.DisplayName] = []string{}
	}
	for i := range snap.Cards {
		data, err := v.d.Read(mb, &snap.Cards[i])
		if err != nil {
			t.Fatal(err)
		}
		c, err := vcard.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		name := snap.Book(snap.Cards[i].Book).DisplayName
		out[name] = append(out[name], vcard.UnescapeText(c.Prop("FN").Value))
	}
	for _, v := range out {
		slices.Sort(v)
	}
	return out
}

func (v *contactEnv) card(t *testing.T, id string) string {
	t.Helper()
	snap, _ := v.d.Snapshot(mb)
	for i := range snap.Cards {
		if snap.Cards[i].UID == contactUID(id) {
			data, _ := v.d.Read(mb, &snap.Cards[i])
			return strings.ReplaceAll(string(data), "\r\n ", "")
		}
	}
	t.Fatalf("no card of %s", id)
	return ""
}

// A test mailbox's contact folders arrive as address books with photos (S1's acceptance); a second run adds nothing;
// a changed contact updates; one deleted at Microsoft stays; a contact with a field Mailkern has no place for keeps it;
// the report counts the contacts.
func TestContactsThroughTheEngine(t *testing.T) {
	v := newContactEnv(t)
	p := v.run(t)
	if p.State != migrate.StateFinished || p.Messages != 7 || p.Contacts == nil || *p.Contacts != (migrate.ContactCounts{Imported: 5}) {
		t.Fatalf("%+v %+v", p, p.Contacts)
	}
	want := map[string][]string{
		"Contacts": {"Ben Example", "Cleo Example", "Dr. Ada Q. Example Jr."}, "Family": {"Dan Example"},
		"Family / Kids": {"Eve Example"}, "Work": {},
	}
	if got := v.books(t); !equalBooks(got, want) {
		t.Fatalf("%v", got)
	}
	ada := v.card(t, "AAMk-ada")
	if !strings.Contains(ada, "PHOTO:data:image/jpeg;base64,/9j/4AcH") || !strings.Contains(ada, "X-MS-MANAGER:Cleo Example") {
		t.Errorf("%s", ada)
	}
	if len(v.g.badPrefer) > 0 {
		t.Fatalf("asked without the immutable id: %v", v.g.badPrefer)
	}

	_, cardState := v.d.Storage().States(mb)
	before := len(v.g.paths)
	p = v.run(t)
	if _, now := v.d.Storage().States(mb); now != cardState || *p.Contacts != (migrate.ContactCounts{Imported: 5}) {
		t.Fatalf("a second run changed the address books: %+v", p.Contacts)
	}
	for _, path := range v.g.paths[before:] {
		if strings.HasSuffix(path, "/photo/$value") {
			t.Errorf("a second run fetched a photo again: %s", path)
		}
	}

	ben := fullContact()
	ben["displayName"], ben["personalNotes"] = "Ben Example", "A new note."
	v.g.contact("AAMk-cdefault", "AAMk-ben", ben)
	v.g.mu.Lock()
	v.g.contactFolder("AAMk-cfamily").contacts[0].removed = true
	v.g.contactSeq++
	v.g.contactFolder("AAMk-cfamily").contacts[0].seq = v.g.contactSeq
	v.g.mu.Unlock()
	p = v.run(t)
	if *p.Contacts != (migrate.ContactCounts{Imported: 5}) {
		t.Fatalf("%+v", p.Contacts)
	}
	if b := v.card(t, "AAMk-ben"); !strings.Contains(b, "NOTE:A new note.") {
		t.Errorf("not updated: %s", b)
	}
	if got := v.books(t); len(got["Family"]) != 1 || len(got["Contacts"]) != 3 {
		t.Errorf("%v", got)
	}
}

func equalBooks(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !slices.Equal(v, w) {
			return false
		}
	}
	return true
}

// A photo too large or not an image is left out of the card; a card too large for an address book is left out and
// counted; a delta link Graph forgot reads the folder again and stores nothing twice.
func TestContactsLeftOut(t *testing.T) {
	v := newContactEnv(t)
	big := v.g.contact("AAMk-cwork", "AAMk-big", map[string]any{"displayName": "Big Photo"})
	big.photo, big.photoType = bytes.Repeat([]byte{1}, maxPhoto+1), "image/jpeg"
	odd := v.g.contact("AAMk-cwork", "AAMk-odd", map[string]any{"displayName": "Odd Photo"})
	odd.photo, odd.photoType = []byte("<svg/>"), "image/svg+xml"
	v.g.contact("AAMk-cwork", "AAMk-huge", map[string]any{"displayName": "Huge Notes", "personalNotes": strings.Repeat("note ", 300<<10)})
	p := v.run(t)
	if *p.Contacts != (migrate.ContactCounts{Imported: 7, LeftOut: 1}) || p.LastError != "a contact is larger than an address book takes" {
		t.Fatalf("%+v %q", p.Contacts, p.LastError)
	}
	for _, id := range []string{"AAMk-big", "AAMk-odd"} {
		if c := v.card(t, id); strings.Contains(c, "PHOTO") {
			t.Errorf("%s has a photo", id)
		}
	}
	_, cardState := v.d.Storage().States(mb)
	v.g.forget = true
	p = v.run(t)
	if _, now := v.d.Storage().States(mb); now != cardState || *p.Contacts != (migrate.ContactCounts{Imported: 7, LeftOut: 1}) {
		t.Fatalf("a forgotten delta link changed the address books: %+v", p.Contacts)
	}
}

// Without Contacts the import asks Graph for no contact.
func TestNoContactsUnlessAsked(t *testing.T) {
	v := newContactEnv(t)
	if _, err := v.env.run(t, false); err != nil {
		t.Fatal(err)
	}
	if len(v.g.paths) != 0 {
		t.Fatalf("asked for %v", v.g.paths)
	}
}

// An import that brings the contacts refreshes its tokens with Contacts.Read (#1147 S4); one that does not asks the
// scope as it was, so an import signed in with Mail.Read only goes on as before.
func TestContactsTokenScope(t *testing.T) {
	v := newContactEnv(t)
	v.run(t)
	if len(v.g.scopes) == 0 {
		t.Fatal("no token was asked")
	}
	for _, s := range v.g.scopes {
		if s != Scope+" "+ContactsPermission {
			t.Errorf("asked %q, want the contacts' scope", s)
		}
	}
	plain := newEnv(t)
	if _, err := plain.run(t, false); err != nil {
		t.Fatal(err)
	}
	for _, s := range plain.g.scopes {
		if s != Scope {
			t.Errorf("an import of the mail alone asked %q", s)
		}
	}
}

// Without Contacts.Read, Graph refuses the contacts: the fake does as Graph does, so the tests above prove the scope.
func TestContactsNeedTheirPermission(t *testing.T) {
	v := newContactEnv(t)
	tokens, _ := NewTokens(v.g.config(), testRefresh)
	v.src, _ = New(v.g.config(), tokens)
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: v.src, CatchUp: true, Contacts: true})
	if err == nil && p.State == migrate.StateFinished && p.Contacts != nil && p.Contacts.Imported > 0 {
		t.Fatalf("contacts came without Contacts.Read: %+v", p.Contacts)
	}
}

// The sign-in asks Contacts.Read only for an import that brings the contacts, with the archive's permission or without.
func TestContactsSignInScope(t *testing.T) {
	g := newFakeGraph(t)
	const token = "mailkern-test-service-token-0123456789abcdef"
	h := Handler(g.config(), token, slogDiscard())
	for _, c := range [][2]string{
		{`{}`, Scope},
		{`{"contacts":false}`, Scope},
		{`{"contacts":true}`, Scope + " " + ContactsPermission},
		{`{"archive":true,"contacts":true}`, ArchiveScope + " " + ContactsPermission},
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
	if ContactsPermission != "https://graph.microsoft.com/Contacts.Read" {
		t.Errorf("ContactsPermission: %q", ContactsPermission)
	}
}

func FuzzContactCard(f *testing.F) {
	b, _ := json.Marshal(fullContact())
	f.Add(b, true)
	f.Add([]byte(`{"displayName":"\u0000\r\n;,\\","birthday":"0000-01-01T00:00:00Z","imAddresses":["a:b;c","x:\u0001"],"homeAddress":{"street":"\n"}}`), false)
	f.Add([]byte(`{"categories":[",",""],"children":[" "],"emailAddresses":[{"address":"\ufffd"}],"lastModifiedDateTime":"9999-12-31T23:59:59Z"}`), true)
	f.Fuzz(func(t *testing.T, data []byte, withPhoto bool) {
		var c wireContact
		if json.Unmarshal(data, &c) != nil {
			return
		}
		c.ID = "AAMk-fuzz"
		var p *photo
		if withPhoto {
			p = &photo{mediaType: "image/png", data: data}
		}
		card, err := contactCard(&c, p)
		if err != nil {
			return
		}
		parsed, err := vcard.Parse(card)
		if err != nil {
			t.Fatalf("a card that does not read: %v\n%s", err, card)
		}
		if err := vcard.Validate(parsed); err != nil {
			t.Fatalf("a card that is not valid: %v\n%s", err, card)
		}
		if u := parsed.Prop("UID"); u == nil || u.Value != contactUID("AAMk-fuzz") {
			t.Fatalf("the UID: %s", card)
		}
	})
}
