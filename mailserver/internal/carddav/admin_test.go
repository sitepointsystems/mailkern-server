package carddav

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func newContacts(t testing.TB, ts *testServer) *Contacts {
	t.Helper()
	c, err := NewContacts(ts.st, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAdminAddressBooksAndContacts(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.put(defBook+"alpha.vcf", card4("alpha", "Alpha Example", "N:Example;Alpha;;;", "EMAIL;TYPE=work:alpha@example.com", "TEL;VALUE=uri;TYPE=cell:tel:+45-1234", `ORG:Example Ltd\, Copenhagen;Research`, "TITLE:Engineer", "BDAY:--0412", `NOTE:First line\nsecond`, "ADR;TYPE=home:;;Street 1;Town;;1000;Denmark", "CATEGORIES:friends,work", "URL:https://example.com/alpha")), http.StatusCreated)
	expect(t, ts.put(defBook+"bravo.vcf", card3("bravo", "bravo Sample", "Sample;Bravo;;;", "EMAIL;TYPE=INTERNET,HOME:bravo@example.net")), http.StatusCreated)
	expect(t, ts.put(defBook+"delta.vcf", card4("delta", "Delta Other", "TEL:555 0100")), http.StatusCreated)
	c := newContacts(t, ts)

	books, err := c.AddressBooks(accA.Mailbox)
	if err != nil || len(books) != 1 || books[0].Name != DefaultBookName || books[0].DisplayName != "Contacts" || books[0].Contacts != 3 {
		t.Fatalf("books %+v, %v", books, err)
	}
	id := books[0].ID

	all, err := c.List(accA.Mailbox, id, "", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range all.Contacts {
		names = append(names, s.Name)
	}
	// in order of name without regard to case
	if strings.Join(names, "|") != "Alpha Example|bravo Sample|Delta Other" || all.Total != 3 || all.Next != -1 || all.Truncated {
		t.Fatalf("list %+v", all)
	}
	alpha := all.Contacts[0]
	if alpha.Contact != ContactID("alpha.vcf") || alpha.Organization != "Example Ltd, Copenhagen, Research" || strings.Join(alpha.Emails, ",") != "alpha@example.com" || strings.Join(alpha.Phones, ",") != "+45-1234" {
		t.Fatalf("alpha %+v", alpha)
	}

	page, err := c.List(accA.Mailbox, id, "", 1, 1)
	if err != nil || len(page.Contacts) != 1 || page.Contacts[0].Name != "bravo Sample" || page.Next != 2 || page.Total != 3 {
		t.Fatalf("page %+v, %v", page, err)
	}
	for q, want := range map[string]string{"EXAMPLE.NET": "bravo Sample", "research": "Alpha Example", "0100": "Delta Other", "nobody": ""} {
		got, err := c.List(accA.Mailbox, id, q, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, s := range got.Contacts {
			n = append(n, s.Name)
		}
		if strings.Join(n, "|") != want {
			t.Fatalf("query %q: %q, want %q", q, n, want)
		}
	}
	for _, bad := range []struct{ off, max int }{{-1, 10}, {0, 0}, {0, MaxContactsPage + 1}} {
		if _, err := c.List(accA.Mailbox, id, "", bad.off, bad.max); err == nil {
			t.Fatalf("offset %d, max %d taken", bad.off, bad.max)
		}
	}
	if _, err := c.List(accA.Mailbox, id, strings.Repeat("x", MaxQueryBytes+1), 0, 10); err == nil {
		t.Fatal("a long query was taken")
	}

	got, err := c.Contact(accA.Mailbox, id, ContactID("alpha.vcf"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Alpha Example" || got.Family != "Example" || got.Given != "Alpha" || got.Title != "Engineer" || got.Birthday != "--0412" || got.Note != "First line\nsecond" || got.Version != "4.0" || got.ETag == "" {
		t.Fatalf("alpha %+v", got)
	}
	if len(got.Addresses) != 1 || got.Addresses[0].Value != "Street 1\n1000 Town\nDenmark" || strings.Join(got.Addresses[0].Types, ",") != "home" {
		t.Fatalf("addresses %+v", got.Addresses)
	}
	if strings.Join(got.Categories, ",") != "friends,work" || len(got.URLs) != 1 || got.URLs[0].Value != "https://example.com/alpha" || len(got.Phones) != 1 || strings.Join(got.Phones[0].Types, ",") != "cell" {
		t.Fatalf("alpha %+v", got)
	}
	bravo, err := c.Contact(accA.Mailbox, id, ContactID("bravo.vcf"))
	if err != nil || len(bravo.Emails) != 1 || strings.Join(bravo.Emails[0].Types, ",") != "internet,home" || bravo.Version != "3.0" {
		t.Fatalf("bravo %+v, %v", bravo, err)
	}
	for _, bad := range []string{"", "%%", ContactID("missing.vcf"), ContactID("../x")} {
		if _, err := c.Contact(accA.Mailbox, id, bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("contact id %q: %v", bad, err)
		}
	}
	// another account never reaches this address book by its id
	if _, err := c.Contact(accB.Mailbox, id, ContactID("alpha.vcf")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account read the contact: %v", err)
	}
	if _, err := c.List(accB.Mailbox, id, "", 0, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account listed the contacts: %v", err)
	}
}
