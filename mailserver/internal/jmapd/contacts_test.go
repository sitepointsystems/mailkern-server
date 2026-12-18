package jmapd

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
)

// newContactsServer is a test server with the contacts capability on its own address book storage.
func newContactsServer(t *testing.T) (*testServer, *carddav.Direct) {
	t.Helper()
	ts := newTestServer(t, nil)
	st, err := carddav.OpenStorage(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	d, err := carddav.NewDirect(st, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	ts.SetContacts(d)
	return ts, d
}

const usingContacts = `"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:contacts"]`

// contactCall makes one contacts method call as one@ and returns its response's name and arguments.
func (ts *testServer) contactCall(t *testing.T, name, args string) (string, map[string]any) {
	t.Helper()
	return ts.contactCallAs(t, userOne, passOne, name, args)
}

func (ts *testServer) contactCallAs(t *testing.T, user, pass, name, args string) (string, map[string]any) {
	t.Helper()
	args = strings.ReplaceAll(args, "ACCT", accountID(mbOne))
	r := ts.call(t, http.MethodPost, "/jmap/api", `{`+usingContacts+`,"methodCalls":[["`+name+`",`+args+`,"c"]]}`, user, pass, nil)
	if r.status != 200 {
		t.Fatalf("%s: %d %s", name, r.status, r.body)
	}
	resp := responses(t, r.json(t))
	if len(resp) != 1 {
		t.Fatalf("%s: %v", name, resp)
	}
	return resp[0][0].(string), resp[0][1].(map[string]any)
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func path(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func TestContactsSession(t *testing.T) {
	plain := newTestServer(t, nil)
	r := plain.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil)
	if strings.Contains(string(r.body), CapContacts) {
		t.Errorf("the session names contacts without address books: %s", r.body)
	}
	r = plain.call(t, http.MethodPost, "/jmap/api", `{`+usingContacts+`,"methodCalls":[]}`, userOne, passOne, nil)
	if r.status != 400 || !strings.Contains(string(r.body), "unknownCapability") {
		t.Errorf("contacts without address books: %d %s", r.status, r.body)
	}

	ts, _ := newContactsServer(t)
	s := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	id := accountID(mbOne)
	if path(s, "capabilities", CapContacts) == nil || path(s, "primaryAccounts", CapContacts) != id ||
		jsonOf(t, path(s, "accounts", id, "accountCapabilities", CapContacts)) != `{"maxAddressBooksPerCard":1,"mayCreateAddressBook":true}` {
		t.Errorf("session: %s", jsonOf(t, s))
	}
	if s["state"] == plain.sessionState(Account{Address: userOne, Mailbox: mbOne}) {
		t.Error("the session state does not change with the capability")
	}
}

func TestAddressBooks(t *testing.T) {
	ts, d := newContactsServer(t)
	_, got := ts.contactCall(t, "AddressBook/get", `{"accountId":"ACCT"}`)
	list := got["list"].([]any)
	if len(list) != 1 || path(list[0], "name") != "Contacts" || path(list[0], "isDefault") != true || path(list[0], "description") != nil ||
		jsonOf(t, path(list[0], "myRights")) != `{"mayDelete":true,"mayRead":true,"mayShare":false,"mayWrite":true}` {
		t.Fatalf("the first address book: %s", jsonOf(t, got))
	}
	first := path(list[0], "id").(string)
	state0 := got["state"].(string)

	_, set := ts.contactCall(t, "AddressBook/set", `{"accountId":"ACCT","create":{
		"w":{"name":"Work","description":"Colleagues","sortOrder":2},
		"bad":{"description":"no name"},
		"server":{"name":"x","isDefault":true},
		"shared":{"name":"x","shareWith":{"someone":{"mayRead":true}}}
	},"onSuccessSetIsDefault":"#w"}`)
	work := path(set, "created", "w", "id")
	if work == nil || path(set, "created", "w", "isSubscribed") != true || path(set, "notCreated", "bad", "type") != "invalidProperties" ||
		path(set, "notCreated", "server", "type") != "invalidProperties" || path(set, "notCreated", "shared", "type") != "forbidden" {
		t.Fatalf("AddressBook/set create: %s", jsonOf(t, set))
	}
	// onSuccessSetIsDefault waits for every change to succeed: one create failed, so the default stays
	_, got = ts.contactCall(t, "AddressBook/get", `{"accountId":"ACCT","ids":["`+work.(string)+`"],"properties":["name","isDefault"]}`)
	if jsonOf(t, got["list"]) != `[{"id":"`+work.(string)+`","isDefault":false,"name":"Work"}]` {
		t.Errorf("Work: %s", jsonOf(t, got))
	}
	_, set = ts.contactCall(t, "AddressBook/set", `{"accountId":"ACCT","update":{"`+work.(string)+`":{"name":"Office","isSubscribed":false}},"onSuccessSetIsDefault":"`+work.(string)+`"}`)
	if _, ok := path(set, "updated").(map[string]any)[work.(string)]; !ok {
		t.Fatalf("update: %s", jsonOf(t, set))
	}
	_, got = ts.contactCall(t, "AddressBook/get", `{"accountId":"ACCT"}`)
	books := map[string]map[string]any{}
	for _, b := range got["list"].([]any) {
		books[path(b, "id").(string)] = b.(map[string]any)
	}
	if books[work.(string)]["isDefault"] != true || books[work.(string)]["name"] != "Office" || books[work.(string)]["isSubscribed"] != false || books[first]["isDefault"] != false {
		t.Errorf("after the update: %s", jsonOf(t, got))
	}
	_, ch := ts.contactCall(t, "AddressBook/changes", `{"accountId":"ACCT","sinceState":"`+state0+`"}`)
	if jsonOf(t, ch["created"]) != `["`+work.(string)+`"]` || jsonOf(t, ch["updated"]) != `["`+first+`"]` || jsonOf(t, ch["destroyed"]) != `[]` {
		t.Errorf("changes: %s", jsonOf(t, ch))
	}

	// a book with a card is destroyed only with onDestroyRemoveContents
	_, cs := ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","create":{"a":{"addressBookIds":{"`+work.(string)+`":true},"name":{"full":"A"}}}}`)
	card := path(cs, "created", "a", "id")
	_, set = ts.contactCall(t, "AddressBook/set", `{"accountId":"ACCT","destroy":["`+work.(string)+`"]}`)
	if path(set, "notDestroyed", work.(string), "type") != "addressBookHasContents" {
		t.Fatalf("destroying a full address book: %s", jsonOf(t, set))
	}
	_, cardsBefore := ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":[]}`)
	_, set = ts.contactCall(t, "AddressBook/set", `{"accountId":"ACCT","destroy":["`+work.(string)+`"],"onDestroyRemoveContents":true}`)
	if jsonOf(t, set["destroyed"]) != `["`+work.(string)+`"]` {
		t.Fatalf("destroy: %s", jsonOf(t, set))
	}
	_, ch = ts.contactCall(t, "ContactCard/changes", `{"accountId":"ACCT","sinceState":"`+cardsBefore["state"].(string)+`"}`)
	if jsonOf(t, ch["destroyed"]) != `["`+card.(string)+`"]` {
		t.Errorf("the card of the destroyed address book: %s", jsonOf(t, ch))
	}
	snap, err := d.Snapshot(mbOne)
	if err != nil || len(snap.Books) != 1 || len(snap.Cards) != 0 || !snap.Books[0].Default {
		t.Errorf("snapshot: %+v %v", snap, err)
	}
	if _, e := ts.contactCall(t, "AddressBook/changes", `{"accountId":"ACCT","sinceState":"nope-1"}`); e["type"] != "cannotCalculateChanges" {
		t.Errorf("an unknown state: %v", e)
	}
}

func TestContactCardsLifecycle(t *testing.T) {
	ts, d := newContactsServer(t)
	_, books := ts.contactCall(t, "AddressBook/get", `{"accountId":"ACCT"}`)
	book := path(books["list"].([]any)[0], "id").(string)
	_, set := ts.contactCall(t, "AddressBook/set", `{"accountId":"ACCT","create":{"o":{"name":"Other"}}}`)
	other := path(set, "created", "o", "id").(string)
	_, got := ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":null}`)
	state0 := got["state"].(string)

	_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","create":{
		"jane":{"addressBookIds":{"`+book+`":true},"name":{"components":[{"kind":"given","value":"Jane"},{"kind":"surname","value":"Doe"}]},
			"emails":{"e1":{"address":"jane@example.com","contexts":{"work":true},"pref":1}},"phones":{"p1":{"number":"+1 555 0100","features":{"mobile":true}}},
			"speakToAs":{"grammaticalGender":"feminine"}},
		"nobook":{"name":{"full":"x"}},
		"twobooks":{"addressBookIds":{"`+book+`":true,"`+other+`":true}},
		"withid":{"id":"c1","addressBookIds":{"`+book+`":true}},
		"badmail":{"addressBookIds":{"`+book+`":true},"emails":{"e":{"address":5}}}
	}}`)
	created := path(set, "created", "jane").(map[string]any)
	id, _ := created["id"].(string)
	uid, _ := created["uid"].(string)
	if id == "" || !strings.HasPrefix(uid, "urn:uuid:") || created["created"] == nil || created["updated"] == nil || created["emails"] != nil {
		t.Fatalf("create: %s", jsonOf(t, set))
	}
	for cid, prop := range map[string]string{"nobook": "addressBookIds", "twobooks": "addressBookIds", "withid": "id", "badmail": "emails"} {
		if se := path(set, "notCreated", cid).(map[string]any); se["type"] != "invalidProperties" || jsonOf(t, se["properties"]) != `["`+prop+`"]` {
			t.Errorf("%s: %s", cid, jsonOf(t, se))
		}
	}
	_, got = ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":["`+id+`","cnone"]}`)
	card := got["list"].([]any)[0].(map[string]any)
	if path(card, "emails", "e1", "address") != "jane@example.com" || jsonOf(t, card["addressBookIds"]) != `{"`+book+`":true}` ||
		path(card, "speakToAs", "grammaticalGender") != "feminine" || jsonOf(t, got["notFound"]) != `["cnone"]` || card["@type"] != "Card" {
		t.Fatalf("get: %s", jsonOf(t, got))
	}
	snap, _ := d.Snapshot(mbOne)
	raw, err := d.Read(mbOne, snap.Card(id))
	if err != nil || !strings.HasPrefix(string(raw), "BEGIN:VCARD\r\nVERSION:4.0\r\n") || !strings.Contains(string(raw), "EMAIL;TYPE=work;PREF=1;PROP-ID=e1:jane@example.com\r\n") || !strings.Contains(string(raw), "FN;DERIVED=TRUE:Jane Doe\r\n") {
		t.Fatalf("stored: %s %v", raw, err)
	}

	// a patch, a refused patch, a move
	_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","update":{
		"`+id+`":{"emails/e1/address":"jane.doe@example.com","name/full":"Jane Doe","phones":null,"nicknames":{"k":{"name":"JD"}}}
	}}`)
	if u := path(set, "updated", id); u == nil || path(u, "updated") == nil || path(u, "emails") != nil {
		t.Fatalf("update: %s", jsonOf(t, set))
	}
	for patch, want := range map[string]string{
		`{"uid":"other"}`: "invalidProperties", `{"id":"c2"}`: "invalidProperties", `{"emails/e9/address":"x"}`: "invalidPatch",
		`{"emails":{},"emails/e1":null}`: "invalidPatch", `{"addressBookIds":{}}`: "invalidProperties", `{"emails/e1/address":7}`: "invalidProperties",
	} {
		_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","update":{"`+id+`":`+patch+`}}`)
		if path(set, "notUpdated", id, "type") != want {
			t.Errorf("%s: %s", patch, jsonOf(t, set))
		}
	}
	_, mid := ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":[]}`)
	_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","update":{"`+id+`":{"addressBookIds/`+book+`":null,"addressBookIds/`+other+`":true}}}`)
	if _, ok := path(set, "updated").(map[string]any)[id]; !ok {
		t.Fatalf("move: %s", jsonOf(t, set))
	}
	_, got = ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":["`+id+`"],"properties":["addressBookIds","name","phones"]}`)
	card = got["list"].([]any)[0].(map[string]any)
	if jsonOf(t, card["addressBookIds"]) != `{"`+other+`":true}` || path(card, "name", "full") != "Jane Doe" || card["phones"] != nil || len(card) != 3 {
		t.Fatalf("after the move: %s", jsonOf(t, got))
	}
	_, ch := ts.contactCall(t, "ContactCard/changes", `{"accountId":"ACCT","sinceState":"`+mid["state"].(string)+`"}`)
	if jsonOf(t, ch["updated"]) != `["`+id+`"]` || jsonOf(t, ch["created"]) != `[]` || jsonOf(t, ch["destroyed"]) != `[]` {
		t.Errorf("a move is an update: %s", jsonOf(t, ch))
	}

	// two cards of one address book cannot share a uid
	_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","create":{"dup":{"addressBookIds":{"`+other+`":true},"uid":"`+uid+`"}}}`)
	if path(set, "notCreated", "dup", "type") != "invalidProperties" || jsonOf(t, path(set, "notCreated", "dup", "properties")) != `["uid"]` {
		t.Errorf("a uid twice: %s", jsonOf(t, set))
	}
	if _, e := ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","ifInState":"`+state0+`","destroy":["`+id+`"]}`); e["type"] != "stateMismatch" {
		t.Errorf("ifInState: %v", e)
	}
	_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","destroy":["`+id+`","cnone"]}`)
	if jsonOf(t, set["destroyed"]) != `["`+id+`"]` || path(set, "notDestroyed", "cnone", "type") != "notFound" {
		t.Fatalf("destroy: %s", jsonOf(t, set))
	}
	_, ch = ts.contactCall(t, "ContactCard/changes", `{"accountId":"ACCT","sinceState":"`+state0+`"}`)
	if jsonOf(t, ch["created"]) != `[]` || jsonOf(t, ch["updated"]) != `[]` || jsonOf(t, ch["destroyed"]) != `[]` || ch["newState"] == state0 {
		t.Errorf("made and destroyed since: %s", jsonOf(t, ch))
	}
	if _, e := ts.contactCall(t, "ContactCard/copy", `{"fromAccountId":"ACCT","accountId":"ACCT","create":{}}`); e["type"] != "invalidArguments" {
		t.Errorf("copy: %v", e)
	}
	if _, e := ts.contactCall(t, "ContactCard/queryChanges", `{"accountId":"ACCT","sinceQueryState":"x"}`); e["type"] != "cannotCalculateChanges" {
		t.Errorf("queryChanges: %v", e)
	}
}

// cardAuth opens one@ for the CardDAV server.
type cardAuthOne struct{}

func (cardAuthOne) Authenticate(http.ResponseWriter, *http.Request) (carddav.Account, bool) {
	return carddav.Account{Address: userOne, Mailbox: mbOne}, true
}

// A card a CardDAV client puts is a ContactCard; one changed over JMAP stays a 3.0 card with its labels.
func TestContactsWithCardDAV(t *testing.T) {
	ts, d := newContactsServer(t)
	dav, err := carddav.New(carddav.Config{InsecureHTTP: true, MaxResourceSize: 1 << 20, MaxAddressBooks: 50, MaxCards: 100, MaxAccountBytes: 1 << 24, MaxMultigetHrefs: 10, MaxConcurrentRequests: 4}, cardAuthOne{}, d.Storage(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(dav.Handler())
	defer hs.Close()
	_, got := ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":[]}`)
	state := got["state"].(string)
	card := "BEGIN:VCARD\r\nVERSION:3.0\r\nN:Smith;John;;;\r\nFN:John Smith\r\nitem1.EMAIL;type=INTERNET;type=HOME:john@example.com\r\nitem1.X-ABLabel:Other\r\nUID:card-from-dav\r\nX-PHONETIC-FIRST-NAME:Jon\r\nEND:VCARD\r\n"
	req, _ := http.NewRequest(http.MethodPut, hs.URL+"/dav/addressbooks/"+mbOne.ID+"/contacts/john.vcf", strings.NewReader(card))
	req.Header.Set("Content-Type", "text/vcard")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("PUT: %v %v", resp, err)
	}
	resp.Body.Close()
	_, ch := ts.contactCall(t, "ContactCard/changes", `{"accountId":"ACCT","sinceState":"`+state+`"}`)
	created, _ := ch["created"].([]any)
	if len(created) != 1 {
		t.Fatalf("changes after a CardDAV PUT: %s", jsonOf(t, ch))
	}
	id := created[0].(string)
	_, got = ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":["`+id+`"]}`)
	c := got["list"].([]any)[0]
	if path(c, "uid") != "card-from-dav" || path(c, "emails", "e1", "label") != "Other" || path(c, "emails", "e1", "contexts", "private") != true {
		t.Fatalf("the CardDAV card: %s", jsonOf(t, got))
	}
	_, set := ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","update":{"`+id+`":{"notes":{"n":{"note":"met at the fair\nline two"}}}}}`)
	if _, ok := path(set, "updated").(map[string]any)[id]; !ok {
		t.Fatalf("update: %s", jsonOf(t, set))
	}
	resp, err = http.Get(hs.URL + "/dav/addressbooks/" + mbOne.ID + "/contacts/john.vcf")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, line := range []string{"VERSION:3.0", "N:Smith;John;;;", "item1.EMAIL;TYPE=home,INTERNET;PROP-ID=e1:john@example.com", "item1.X-ABLabel:Other", "NOTE;PROP-ID=n:met at the fair\\nline two", "X-PHONETIC-FIRST-NAME:Jon", "UID:card-from-dav"} {
		if !strings.Contains(string(body), line+"\r\n") {
			t.Errorf("CardDAV reads no line %q:\n%s", line, body)
		}
	}
	// and a CardDAV DELETE is a destroyed card
	_, got = ts.contactCall(t, "ContactCard/get", `{"accountId":"ACCT","ids":[]}`)
	req, _ = http.NewRequest(http.MethodDelete, hs.URL+"/dav/addressbooks/"+mbOne.ID+"/contacts/john.vcf", nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE: %v %v", resp, err)
	}
	_, ch = ts.contactCall(t, "ContactCard/changes", `{"accountId":"ACCT","sinceState":"`+got["state"].(string)+`"}`)
	if jsonOf(t, ch["destroyed"]) != `["`+id+`"]` {
		t.Errorf("changes after a CardDAV DELETE: %s", jsonOf(t, ch))
	}
}

func TestContactCardQuery(t *testing.T) {
	ts, _ := newContactsServer(t)
	_, books := ts.contactCall(t, "AddressBook/get", `{"accountId":"ACCT"}`)
	book := path(books["list"].([]any)[0], "id").(string)
	_, set := ts.contactCall(t, "AddressBook/set", `{"accountId":"ACCT","create":{"o":{"name":"Other"}}}`)
	other := path(set, "created", "o", "id").(string)
	_, set = ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","create":{
		"a":{"addressBookIds":{"`+book+`":true},"uid":"u-a","name":{"components":[{"kind":"given","value":"Ann"},{"kind":"surname","value":"Zeta"}]},"emails":{"e":{"address":"ann@example.com"}},"created":"2020-01-01T00:00:00Z"},
		"b":{"addressBookIds":{"`+book+`":true},"uid":"u-b","name":{"components":[{"kind":"given","value":"Bob"},{"kind":"surname","value":"Alpha"}]},"organizations":{"o":{"name":"Example Corp"}},"notes":{"n":{"note":"Plays chess"}},"created":"2024-01-01T00:00:00Z"},
		"g":{"addressBookIds":{"`+other+`":true},"uid":"u-g","kind":"group","name":{"full":"Chess club"},"members":{"u-b":true},"created":"2022-06-01T00:00:00Z"}
	}}`)
	ids := map[string]string{}
	for _, k := range []string{"a", "b", "g"} {
		ids[k], _ = path(set, "created", k, "id").(string)
		if ids[k] == "" {
			t.Fatalf("create: %s", jsonOf(t, set))
		}
	}
	q := func(args string) []string {
		t.Helper()
		_, r := ts.contactCall(t, "ContactCard/query", `{"accountId":"ACCT",`+args+`}`)
		list, ok := r["ids"].([]any)
		if !ok {
			t.Fatalf("query %s: %s", args, jsonOf(t, r))
		}
		var out []string
		for _, id := range list {
			for k, v := range ids {
				if v == id {
					out = append(out, k)
				}
			}
		}
		return out
	}
	for args, want := range map[string]string{
		`"filter":{"email":"ANN@"}`:                  "a",
		`"filter":{"name/surname":"alp"}`:            "b",
		`"filter":{"text":"chess"}`:                  "b,g",
		`"filter":{"organization":"example"}`:        "b",
		`"filter":{"inAddressBook":"` + other + `"}`: "g",
		`"filter":{"uid":"u-a"}`:                     "a",
		`"filter":{"kind":"group"}`:                  "g",
		`"filter":{"hasMember":"u-b"}`:               "g",
		`"filter":{"createdAfter":"2021-01-01T00:00:00Z","createdBefore":"2023-01-01T00:00:00Z"}`:                                        "g",
		`"filter":{"operator":"NOT","conditions":[{"inAddressBook":"` + other + `"}]},"sort":[{"property":"name/surname"}]`:              "b,a",
		`"filter":{"operator":"OR","conditions":[{"note":"chess"},{"email":"ann"}]},"sort":[{"property":"created","isAscending":false}]`: "b,a",
		`"sort":[{"property":"name/given"}],"position":1,"limit":1`:                                                                      "a",
		`"filter":{"inAddressBook":"bnone"}`: "",
	} {
		got := q(args)
		if want == "" && len(got) == 0 {
			continue
		}
		if g := strings.Join(got, ","); !slices.Equal(got, strings.Split(want, ",")) {
			if want != "b,g" || g != "g,b" && g != "b,g" {
				t.Errorf("%s: %s, want %s", args, g, want)
			}
		}
	}
	_, r := ts.contactCall(t, "ContactCard/query", `{"accountId":"ACCT","sort":[{"property":"name/given"}],"anchor":"`+ids["b"]+`","anchorOffset":-1,"calculateTotal":true}`)
	if r["total"] != 3.0 || r["position"] != 1.0 || r["canCalculateChanges"] != false {
		t.Errorf("anchor: %s", jsonOf(t, r))
	}
	for args, want := range map[string]string{
		`"filter":{"nosuch":"x"}`:                         "unsupportedFilter",
		`"filter":{"email":5}`:                            "unsupportedFilter",
		`"sort":[{"property":"name/full"}]`:               "unsupportedSort",
		`"sort":[{"property":"created","collation":"x"}]`: "unsupportedSort",
		`"anchor":"cnone"`:                                "anchorNotFound",
		`"filter":{"createdAfter":"yesterday"}`:           "invalidArguments",
		`"filter":` + strings.Repeat(`{"operator":"NOT","conditions":[`, 12) + `{}` + strings.Repeat(`]}`, 12): "unsupportedFilter",
	} {
		if name, e := ts.contactCall(t, "ContactCard/query", `{"accountId":"ACCT",`+args+`}`); name != "error" || e["type"] != want {
			t.Errorf("%s: %s %s, want %s", args, name, jsonOf(t, e), want)
		}
	}
}

func TestContactsIsolation(t *testing.T) {
	ts, _ := newContactsServer(t)
	_, books := ts.contactCall(t, "AddressBook/get", `{"accountId":"ACCT"}`)
	book := path(books["list"].([]any)[0], "id").(string)
	_, set := ts.contactCall(t, "ContactCard/set", `{"accountId":"ACCT","create":{"a":{"addressBookIds":{"`+book+`":true},"name":{"full":"Private"}}}}`)
	id := path(set, "created", "a", "id").(string)
	two := accountID(mbTwo)
	if _, e := ts.contactCallAs(t, userTwo, passTwo, "ContactCard/get", `{"accountId":"ACCT","ids":["`+id+`"]}`); e["type"] != "accountNotFound" {
		t.Errorf("one@'s account from two@: %v", e)
	}
	_, got := ts.contactCallAs(t, userTwo, passTwo, "ContactCard/get", `{"accountId":"`+two+`","ids":["`+id+`"]}`)
	if jsonOf(t, got["notFound"]) != `["`+id+`"]` {
		t.Errorf("one@'s card in two@'s account: %s", jsonOf(t, got))
	}
	_, set = ts.contactCallAs(t, userTwo, passTwo, "ContactCard/set", `{"accountId":"`+two+`","create":{"x":{"addressBookIds":{"`+book+`":true}}},"update":{"`+id+`":{"name/full":"x"}},"destroy":["`+id+`"]}`)
	if path(set, "notCreated", "x", "type") != "invalidProperties" || path(set, "notUpdated", id, "type") != "notFound" || path(set, "notDestroyed", id, "type") != "notFound" {
		t.Errorf("two@ writing one@'s: %s", jsonOf(t, set))
	}
	if _, e := ts.contactCallAs(t, userTwo, passTwo, "AddressBook/set", `{"accountId":"`+two+`","destroy":["`+book+`"]}`); path(e, "notDestroyed", book, "type") != "notFound" {
		t.Errorf("two@ destroying one@'s address book: %s", jsonOf(t, e))
	}
}

func TestContactsPush(t *testing.T) {
	ts, d := newContactsServer(t)
	acc := Account{Address: userOne, Mailbox: mbOne}
	snap, _ := d.Snapshot(mbOne) // makes the first address book
	before := ts.ownPushStates(acc, []string{"AddressBook", "ContactCard"})
	if before["AddressBook"] == "" || before["ContactCard"] == "" {
		t.Fatalf("states: %v", before)
	}
	wake, _ := ts.hub.join(mbOne)
	defer ts.hub.leave(mbOne, wake)
	if _, err := d.CreateCard(mbOne, snap.Books[0].ID, []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:x\r\nUID:u\r\nEND:VCARD\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("a change of the address books does not wake the event source")
	}
	after := ts.ownPushStates(acc, []string{"AddressBook", "ContactCard"})
	if after["ContactCard"] == before["ContactCard"] || after["AddressBook"] != before["AddressBook"] {
		t.Errorf("states %v, then %v", before, after)
	}
}

func TestApplyPatch(t *testing.T) {
	obj := map[string]any{"a": map[string]any{"b": 1.0, "c~/": 2.0}, "l": []any{1.0}}
	if se := applyPatch(obj, map[string]any{"a/b": nil, "a/c~0~1": 3.0, "n": "x"}); se != nil {
		t.Fatal(se)
	}
	if jsonOf(t, obj) != `{"a":{"c~/":3},"l":[1],"n":"x"}` {
		t.Errorf("patched: %s", jsonOf(t, obj))
	}
	for _, p := range []map[string]any{{"l/0": 2.0}, {"x/y": 1.0}, {"": 1.0}, {"a": nil, "a/b": 1.0}, {"a~2": 1.0}} {
		if se := applyPatch(map[string]any{"a": map[string]any{}, "l": []any{}}, p); se == nil || se.Type != "invalidPatch" {
			t.Errorf("%v: %v", p, se)
		}
	}
}
