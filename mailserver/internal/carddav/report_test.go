package carddav

import (
	"net/http"
	"strings"
	"testing"
)

// sampleBook puts three cards into the default address book.
func sampleBook(t *testing.T, ts *testServer) {
	t.Helper()
	for name, c := range map[string]string{
		"ann.vcf":  card3("ann", "Ann Example", "Example;Ann;;;", "EMAIL;TYPE=INTERNET,WORK:ann@example.com", "item1.TEL;TYPE=CELL:+1 555 0100", "NICKNAME:Annie"),
		"bob.vcf":  card4("bob", "Bob Müller", "N:Müller;Bob;;;", "EMAIL;TYPE=home:bob@example.org", "NOTE:Line one\\nline two\\, with a comma"),
		"team.vcf": card4("team", "The Team", "KIND:group", "MEMBER:urn:uuid:ann"),
	} {
		expect(t, ts.put(defBook+name, c), http.StatusCreated)
	}
}

// hrefs is the card names a multistatus answer names, in order.
func hrefs(body string) []string {
	var out []string
	for _, part := range strings.Split(body, "<D:href>")[1:] {
		h := part[:strings.Index(part, "</D:href>")]
		out = append(out, strings.TrimPrefix(h, defBook))
	}
	return out
}

func TestAddressbookQuery(t *testing.T) {
	ts := newTestServer(t, nil)
	sampleBook(t, ts)
	cases := []struct {
		name, attrs, filter string
		want                []string
	}{
		{"no filter", "", "", []string{"ann.vcf", "bob.vcf", "team.vcf"}},
		{"contains, unicode-casemap by default", "", `<C:prop-filter name="FN"><C:text-match>MÜLL</C:text-match></C:prop-filter>`, []string{"bob.vcf"}},
		{"ascii-casemap does not fold ü", "", `<C:prop-filter name="FN"><C:text-match collation="i;ascii-casemap">MÜLL</C:text-match></C:prop-filter>`, nil},
		{"octet", "", `<C:prop-filter name="FN"><C:text-match collation="i;octet">ann</C:text-match></C:prop-filter>`, nil},
		{"equals", "", `<C:prop-filter name="EMAIL"><C:text-match match-type="equals">ANN@example.com</C:text-match></C:prop-filter>`, []string{"ann.vcf"}},
		{"starts-with", "", `<C:prop-filter name="FN"><C:text-match match-type="starts-with">the</C:text-match></C:prop-filter>`, []string{"team.vcf"}},
		{"ends-with", "", `<C:prop-filter name="EMAIL"><C:text-match match-type="ends-with">.org</C:text-match></C:prop-filter>`, []string{"bob.vcf"}},
		{"negate", "", `<C:prop-filter name="FN"><C:text-match negate-condition="yes">ann</C:text-match></C:prop-filter>`, []string{"bob.vcf", "team.vcf"}},
		{"is-not-defined", "", `<C:prop-filter name="EMAIL"><C:is-not-defined/></C:prop-filter>`, []string{"team.vcf"}},
		{"present", "", `<C:prop-filter name="NICKNAME"/>`, []string{"ann.vcf"}},
		{"grouped property", "", `<C:prop-filter name="tel"><C:text-match>0100</C:text-match></C:prop-filter>`, []string{"ann.vcf"}},
		{"unescaped text", "", `<C:prop-filter name="NOTE"><C:text-match>one
line two, with</C:text-match></C:prop-filter>`, []string{"bob.vcf"}},
		{"param-filter", "", `<C:prop-filter name="EMAIL"><C:param-filter name="TYPE"><C:text-match match-type="equals">work</C:text-match></C:param-filter></C:prop-filter>`, []string{"ann.vcf"}},
		{"param-filter is-not-defined", "", `<C:prop-filter name="EMAIL"><C:param-filter name="PREF"><C:is-not-defined/></C:param-filter></C:prop-filter>`, []string{"ann.vcf", "bob.vcf"}},
		{"anyof", "", `<C:prop-filter name="FN"><C:text-match>ann</C:text-match></C:prop-filter><C:prop-filter name="KIND"/>`, []string{"ann.vcf", "team.vcf"}},
		{"allof", ` test="allof"`, `<C:prop-filter name="FN"><C:text-match>x</C:text-match></C:prop-filter><C:prop-filter name="EMAIL"/>`, []string{"ann.vcf"}},
		{"prop-filter allof", "", `<C:prop-filter name="EMAIL" test="allof"><C:text-match>example</C:text-match><C:text-match match-type="ends-with">.com</C:text-match></C:prop-filter>`, []string{"ann.vcf"}},
		{"prop-filter anyof", "", `<C:prop-filter name="EMAIL"><C:text-match>nobody</C:text-match><C:text-match match-type="ends-with">.org</C:text-match></C:prop-filter>`, []string{"bob.vcf"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts.t = t
			body := expect(t, ts.do("REPORT", defBook, query(c.attrs, c.filter), "Depth: 1"), http.StatusMultiStatus)
			got := hrefs(body)
			if strings.Join(got, " ") != strings.Join(c.want, " ") {
				t.Fatalf("got %v, want %v\n%s", got, c.want, body)
			}
		})
	}
	ts.t = t

	// The card comes back as it was stored, escaped for XML.
	body := expect(t, ts.do("REPORT", defBook, query("", `<C:prop-filter name="UID"><C:text-match match-type="equals">ann</C:text-match></C:prop-filter>`), "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<C:address-data>BEGIN:VCARD&#xD;\nVERSION:3.0&#xD;\n", "<D:getetag>")
	// Depth 0 on the collection asks about the collection, not its cards; on a card, about that card.
	if got := hrefs(expect(t, ts.do("REPORT", defBook, query("", ""), "Depth: 0"), http.StatusMultiStatus)); len(got) != 0 {
		t.Fatalf("depth 0: %v", got)
	}
	if got := hrefs(expect(t, ts.do("REPORT", defBook+"bob.vcf", query("", ""), "Depth: 0"), http.StatusMultiStatus)); strings.Join(got, " ") != "bob.vcf" {
		t.Fatalf("on a card: %v", got)
	}

	// Refusals.
	mustContain(t, expect(t, ts.do("REPORT", defBook, query("", `<C:prop-filter name="FN"><C:text-match collation="i;nope">x</C:text-match></C:prop-filter>`)), http.StatusForbidden), "<C:supported-collation/>")
	for _, bad := range []string{
		`<C:prop-filter name="FN"><C:text-match match-type="fuzzy">x</C:text-match></C:prop-filter>`,
		`<C:prop-filter><C:text-match>x</C:text-match></C:prop-filter>`,
		`<C:prop-filter name="F N"/>`,
		`<C:prop-filter name="FN"><C:is-not-defined/><C:text-match>x</C:text-match></C:prop-filter>`,
		`<C:prop-filter name="FN" test="some"/>`,
		`<C:comp-filter name="VCARD"/>`,
		strings.Repeat(`<C:prop-filter name="FN"/>`, maxFilterNodes+1),
	} {
		mustContain(t, expect(t, ts.do("REPORT", defBook, query("", bad)), http.StatusForbidden), "<C:supported-filter/>")
	}
	noFilter := `<C:addressbook-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/></D:prop></C:addressbook-query>`
	mustContain(t, expect(t, ts.do("REPORT", defBook, noFilter), http.StatusForbidden), "<C:supported-filter/>")
	mustContain(t, expect(t, ts.do("REPORT", defBook, `<K:calendar-query xmlns:K="urn:ietf:params:xml:ns:caldav"/>`), http.StatusForbidden), "<D:supported-report/>")
	expect(t, ts.do("REPORT", defBook, ""), http.StatusBadRequest)
	expect(t, ts.do("REPORT", defBook, query("", ""), "Depth: 2"), http.StatusBadRequest)
	expect(t, ts.do("REPORT", home, query("", "")), http.StatusMethodNotAllowed)
	expect(t, ts.do("REPORT", defBook+"none.vcf", query("", "")), http.StatusNotFound)
}

func TestQueryLimit(t *testing.T) {
	ts := newTestServer(t, nil)
	sampleBook(t, ts)
	limited := strings.Replace(query("", ""), "</C:filter>", "</C:filter><C:limit><C:nresults>2</C:nresults></C:limit>", 1)
	body := expect(t, ts.do("REPORT", defBook, limited, "Depth: 1"), http.StatusMultiStatus)
	if got := hrefs(body); strings.Join(got, " ") != "ann.vcf bob.vcf " {
		t.Fatalf("got %q", got)
	}
	mustContain(t, body, "<D:href>"+defBook+"</D:href><D:status>HTTP/1.1 507 Insufficient Storage</D:status><D:error><D:number-of-matches-within-limits/>")
	// Exactly as many as asked: no 507.
	body = expect(t, ts.do("REPORT", defBook, strings.Replace(limited, ">2<", ">3<", 1), "Depth: 1"), http.StatusMultiStatus)
	mustNotContain(t, body, "507")
	for _, bad := range []string{">0<", ">x<", ">1000000000<"} {
		expect(t, ts.do("REPORT", defBook, strings.Replace(limited, ">2<", bad, 1), "Depth: 1"), http.StatusForbidden)
	}
}

func TestAddressData(t *testing.T) {
	ts := newTestServer(t, nil)
	sampleBook(t, ts)
	ask := func(data string) string {
		return `<C:addressbook-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop>` + data + `</D:prop><D:href>` + defBook + `ann.vcf</D:href></C:addressbook-multiget>`
	}
	// Only the properties asked for, and VERSION; NICKNAME without its value.
	body := expect(t, ts.do("REPORT", defBook, ask(`<C:address-data content-type="text/vcard" version="3.0"><C:prop name="FN"/><C:prop name="nickname" novalue="yes"/></C:address-data>`)), http.StatusMultiStatus)
	mustContain(t, body, "BEGIN:VCARD&#xD;\nVERSION:3.0&#xD;\nFN:Ann Example&#xD;\nNICKNAME:&#xD;\nEND:VCARD&#xD;\n")
	mustNotContain(t, body, "EMAIL", "Annie")
	body = expect(t, ts.do("REPORT", defBook, ask(`<C:address-data><C:allprop/></C:address-data>`)), http.StatusMultiStatus)
	mustContain(t, body, "EMAIL;TYPE=INTERNET,WORK:ann@example.com")

	mustContain(t, expect(t, ts.do("REPORT", defBook, ask(`<C:address-data content-type="application/vcard+json"/>`)), http.StatusForbidden), "<C:supported-address-data/>")
	mustContain(t, expect(t, ts.do("REPORT", defBook, ask(`<C:address-data version="2.1"/>`)), http.StatusForbidden), "<C:supported-address-data/>")
	expect(t, ts.do("REPORT", defBook, ask(`<C:address-data><C:allprop/><C:prop name="FN"/></C:address-data>`)), http.StatusBadRequest)
	expect(t, ts.do("REPORT", defBook, ask(`<C:address-data><C:prop name="FN" novalue="maybe"/></C:address-data>`)), http.StatusBadRequest)
}

func TestAddressbookMultiget(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxMultigetHrefs = 4 })
	sampleBook(t, ts)
	mg := func(hs ...string) string {
		s := `<C:addressbook-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop>`
		for _, h := range hs {
			s += "<D:href>" + h + "</D:href>"
		}
		return s + "</C:addressbook-multiget>"
	}
	other := HomeHref(accB.Mailbox.ID) + DefaultBookName + "/ann.vcf"
	body := expect(t, ts.do("REPORT", defBook, mg(defBook+"bob.vcf", "https://dav.example.com"+defBook+"ann.vcf", defBook+"none.vcf", other)), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defBook+"bob.vcf</D:href><D:propstat>", "FN:Bob Müller", "FN:Ann Example",
		"<D:href>"+defBook+"none.vcf</D:href><D:status>HTTP/1.1 404 Not Found</D:status>",
		"<D:href>"+other+"</D:href><D:status>HTTP/1.1 404 Not Found</D:status>")
	expect(t, ts.do("REPORT", defBook, mg("a", "b", "c", "d", "e")), http.StatusRequestEntityTooLarge)
	// On a card, only that card.
	body = expect(t, ts.do("REPORT", defBook+"bob.vcf", mg(defBook+"bob.vcf", defBook+"ann.vcf")), http.StatusMultiStatus)
	mustContain(t, body, "FN:Bob Müller", "<D:href>"+defBook+"ann.vcf</D:href><D:status>HTTP/1.1 404 Not Found</D:status>")
}

func TestFold(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"Müller", "MÜLLER", true},
		{"Σίσυφος", "ΣΊΣΥΦΟΣ", true},
		// Full case folding (ß to ss) is not simple folding.
		{"straße", "STRASSE", false},
		// The Kelvin sign folds with k.
		{"K", "K", true},
		{"\xff", "\xff", true},
	} {
		if (fold(c.a, collUnicode) == fold(c.b, collUnicode)) != c.same {
			t.Errorf("fold(%q) == fold(%q): %v", c.a, c.b, !c.same)
		}
	}
	if fold("ÄBC", collASCII) != "Äbc" || fold("ABC", collOctet) != "ABC" {
		t.Error("ascii-casemap or octet")
	}
}
