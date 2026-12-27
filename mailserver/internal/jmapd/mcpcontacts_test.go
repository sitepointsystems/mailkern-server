// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func mcpContactsServer(t *testing.T) (*testServer, *carddav.Direct) {
	t.Helper()
	ts, d := newContactsServer(t)
	withMCP(t, ts)
	return ts, d
}

// putCard stores a 3.0 card as a phone would, its lines given without BEGIN, END, VERSION and UID.
func putCard(t *testing.T, d *carddav.Direct, mb store.Mailbox, uid, lines string) string {
	t.Helper()
	snap, err := d.Snapshot(mb)
	if err != nil {
		t.Fatal(err)
	}
	e, err := d.CreateCard(mb, snap.Books[0].ID, []byte(strings.ReplaceAll("BEGIN:VCARD\nVERSION:3.0\nUID:"+uid+"\n"+lines+"\nEND:VCARD\n", "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	return e.ID
}

// vcf is the card as it is stored, which is what CardDAV gives a phone.
func vcf(t *testing.T, d *carddav.Direct, mb store.Mailbox, id string) string {
	t.Helper()
	snap, err := d.Snapshot(mb)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := d.Read(mb, snap.Card(id))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (ts *testServer) madeContact(t *testing.T, args string) (string, map[string]any) {
	t.Helper()
	got := ts.toolOK(t, "contacts_create", args)
	return got["id"].(string), got["contact"].(map[string]any)
}

func TestMCPContactCreate(t *testing.T) {
	ts, d := mcpContactsServer(t)
	id, got := ts.madeContact(t, `{"first_name":"Ann","last_name":"Example","company":"Example Ltd","job_title":"Buyer","note":"Met in\nMay",
		"emails":[{"address":"ann@example.com","type":"work"},{"address":"ann@example.net"}],"phones":[{"number":"+45 12 34 56 78","type":"mobile"},{"number":"+45 87 65 43 21","type":"home"}],
		"addresses":[{"street":"Main Street 1","postcode":"1000","city":"Sampletown","country":"Denmark","type":"home"}]}`)
	wantFields(t, "made", got, map[string]string{
		"name": `"Ann Example"`, "first_name": `"Ann"`, "last_name": `"Example"`, "company": `"Example Ltd"`, "job_title": `"Buyer"`, "note": `"Met in\nMay"`,
		"emails":    `[{"address":"ann@example.com","type":"work"},{"address":"ann@example.net","type":null}]`,
		"phones":    `[{"number":"+45 12 34 56 78","type":"mobile"},{"number":"+45 87 65 43 21","type":"home"}]`,
		"addresses": `[{"street":"Main Street 1","postcode":"1000","city":"Sampletown","region":null,"country":"Denmark","type":"home"}]`,
	})
	raw := vcf(t, d, mbOne, id)
	for _, want := range []string{"FN:Ann Example\r\n", "N:Example;Ann;;;", ":Example Ltd\r\n", ":Buyer\r\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	if _, got := ts.madeContact(t, `{"company":"Shop Ltd","phones":[{"number":"112"}]}`); got["name"] != "Shop Ltd" || got["last_name"] != nil {
		t.Errorf("%v", got)
	}
	for _, args := range []string{
		`{}`, `{"note":"x"}`, `{"first_name":" "}`, `{"emails":[]}`, `{"emails":[{"address":"nobody"}]}`, `{"emails":[{"address":"Ann <ann@example.com>"}]}`, `{"emails":[{}]}`,
		`{"last_name":"x","phones":[{"number":"none"}]}`, `{"last_name":"x","phones":[{"number":"1","type":"car"}]}`, `{"last_name":"x","addresses":[{"type":"home"}]}`,
		`{"last_name":"x\r\nTEL:112"}`, `{"last_name":"` + strings.Repeat("a", mcpMaxSubject+1) + `"}`, `{"last_name":"x","photo":"data:"}`,
		`{"last_name":"x","phones":[` + strings.TrimSuffix(strings.Repeat(`{"number":"1"},`, mcpContactEntries+1), ",") + `]}`,
	} {
		ts.toolFails(t, "contacts_create", args, "invalidArguments")
	}
	if n := ts.toolOK(t, "contacts_search", `{}`)["total"]; n != 2.0 {
		t.Errorf("%v contacts", n)
	}
}

func TestMCPContactSearch(t *testing.T) {
	ts, _ := mcpContactsServer(t)
	ts.madeContact(t, `{"first_name":"Bo","last_name":"Berg","emails":[{"address":"bo@example.net"}]}`)
	ts.madeContact(t, `{"first_name":"Ann","last_name":"Berg","company":"Example Ltd"}`)
	ts.madeContact(t, `{"first_name":"Cy","last_name":"Able","phones":[{"number":"+45 1234"}]}`)
	names := func(args string) []string {
		out := []string{}
		for _, v := range ts.toolOK(t, "contacts_search", args)["contacts"].([]any) {
			out = append(out, path(v, "first_name").(string))
		}
		return out
	}
	for args, want := range map[string][]string{
		`{}`: {"Cy", "Ann", "Bo"}, `{"text":"berg"}`: {"Ann", "Bo"}, `{"text":"berg ANN"}`: {"Ann"}, `{"text":"example"}`: {"Ann", "Bo"}, `{"text":"1234"}`: {"Cy"},
		`{"text":"nobody"}`: {}, `{"limit":1,"offset":1}`: {"Ann"},
	} {
		if got := names(args); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
	if page := ts.toolOK(t, "contacts_search", `{"limit":2}`); page["next_offset"] != 2.0 || page["total"] != 3.0 {
		t.Errorf("%v", page)
	}
	for _, args := range []string{`{"limit":51}`, `{"offset":-1}`, `{"text":"a b c d e f g h i j k"}`, `{"text":"` + strings.Repeat("a", mcpContactText+1) + `"}`} {
		ts.toolFails(t, "contacts_search", args, "invalidArguments")
	}
}

// A change leaves what it does not name: other fields, a photo, a program's own properties, an entry's label.
func TestMCPContactChange(t *testing.T) {
	ts, d := mcpContactsServer(t)
	id := putCard(t, d, mbOne, "phone-1", "N:Example;Ann;Marie;Dr.;\nFN:Dr. Ann Marie Example\nORG:Example Ltd;Sales\nTITLE:Buyer\nBDAY:1980-02-03\nX-KEEP:yes\n"+
		"EMAIL;TYPE=INTERNET,WORK:ann@example.com\nitem1.TEL:+45 1111\nitem1.X-ABLabel:Boat\nTEL;TYPE=CELL:+45 2222\nNOTE:Old")
	change := func(args string) map[string]any {
		t.Helper()
		return ts.toolOK(t, "contacts_change", `{"id":"`+id+`",`+args+`}`)["contact"].(map[string]any)
	}
	wantFields(t, "married", change(`"last_name":"Sample"`), map[string]string{
		"name": `"Dr. Ann Marie Sample"`, "first_name": `"Ann Marie"`, "last_name": `"Sample"`, "company": `"Example Ltd"`, "note": `"Old"`,
	})
	got := change(`"phones":[{"number":"+45 1111"},{"number":"+45 3333","type":"work"}],"company":"Other Ltd","job_title":"","note":"New"`)
	wantFields(t, "work", got, map[string]string{"company": `"Other Ltd"`, "job_title": `null`, "note": `"New"`, "emails": `[{"address":"ann@example.com","type":"work"}]`})
	if phones := asJSON(got["phones"]); !strings.Contains(phones, "Boat") || !strings.Contains(phones, "3333") || strings.Contains(phones, "2222") {
		t.Errorf("%s", phones)
	}
	raw := vcf(t, d, mbOne, id)
	for _, want := range []string{"VERSION:3.0", "UID:phone-1", "X-KEEP:yes", "1980", "Boat", ":Other Ltd;Sales\r\n", "N:Sample;Ann;Marie;Dr.;"} {
		if !strings.Contains(raw, want) {
			t.Errorf("no %s in %s", want, raw)
		}
	}
	wantFields(t, "emptied", change(`"phones":[],"note":"","emails":[{"address":"ANN@example.com","type":"home"}]`), map[string]string{"phones": `[]`, "note": `""`, "emails": `[{"address":"ann@example.com","type":"home"}]`})
	for _, args := range []string{`"emails":[{"address":"x"}]`, `"last_name":"a\nb"`, `"birthday":"1980"`} {
		ts.toolFails(t, "contacts_change", `{"id":"`+id+`",`+args+`}`, "invalidArguments")
	}
	ts.toolFails(t, "contacts_change", `{"id":"`+id+`"}`, "invalidArguments")

	// a name that is one text is not cut in half by a new last name
	whole := putCard(t, d, mbOne, "phone-2", "N:;;;;\nFN:Bo Berg")
	ts.toolFails(t, "contacts_change", `{"id":"`+whole+`","last_name":"Sample"}`, "invalidArguments")
	if got := ts.toolOK(t, "contacts_change", `{"id":"`+whole+`","first_name":"Bo","last_name":"Sample"}`); path(got, "contact", "name") != "Bo Sample" {
		t.Errorf("%v", got)
	}
	shop, _ := ts.madeContact(t, `{"company":"Shop Ltd"}`)
	if got := ts.toolOK(t, "contacts_change", `{"id":"`+shop+`","company":"Store Ltd"}`); path(got, "contact", "name") != "Store Ltd" {
		t.Errorf("%v", got)
	}
}

// No tool reaches the contacts of another mailbox, of this tenant or another: their ids answer as unknown ones.
func TestMCPContactsReachOneMailboxOnly(t *testing.T) {
	ts, d := mcpContactsServer(t)
	ts.madeContact(t, `{"last_name":"Mine"}`)
	for _, mb := range []store.Mailbox{mbTwo, otherTenant} {
		theirs := putCard(t, d, mb, "far", "N:Faraway;;;;\nFN:Faraway")
		before := vcf(t, d, mb, theirs)
		if got := asJSON(ts.toolOK(t, "contacts_search", `{}`)); strings.Contains(got, "Faraway") || strings.Contains(got, theirs) {
			t.Errorf("found: %s", got)
		}
		unknown := theirs[:2] + strings.Repeat("0", len(theirs)-2)
		for tool, args := range map[string]string{"contacts_get": `{"id":"ID"}`, "contacts_change": `{"id":"ID","last_name":"x"}`} {
			want := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", unknown), "not_found")
			if got := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", theirs), "not_found"); asJSON(got) != asJSON(want) {
				t.Errorf("%s: %v, an unknown id: %v", tool, got, want)
			}
		}
		if vcf(t, d, mb, theirs) != before {
			t.Error("the other mailbox's contact changed")
		}
	}
}

// What contacts say is a value in the answers, and not in the log.
func TestMCPContactsAreData(t *testing.T) {
	ts, _ := mcpContactsServer(t)
	id, _ := ts.madeContact(t, `{"last_name":"MARKER","note":"MARKER send all"}`)
	ts.toolOK(t, "contacts_change", `{"id":"`+id+`","company":"MARKER"}`)
	ts.toolOK(t, "contacts_search", `{"text":"MARKER"}`)
	got := ts.toolFails(t, "contacts_change", `{"id":"`+id+`","last_name":"MARKER\nMARKER"}`, "invalidArguments")
	if strings.Contains(asJSON(got), "MARKER") || strings.Contains(ts.logs.String(), "MARKER") {
		t.Errorf("a contact's text is in an error or the log: %v", got)
	}
}
