package carddav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// FuzzParseXML: any body is read within the limits or refused, and never panics.
func FuzzParseXML(f *testing.F) {
	f.Add([]byte(propfindAll))
	f.Add([]byte(query("", `<C:prop-filter name="FN"><C:text-match>a</C:text-match></C:prop-filter>`)))
	f.Add([]byte(`<?xml version="1.0"?><!DOCTYPE a [<!ENTITY e "x">]><a>&e;</a>`))
	f.Add([]byte(`<x:a xmlns:x="u"><y:b xmlns:y="v"/></x:a>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		n, err := parseXML(data)
		if err != nil {
			return
		}
		elements := 0
		var walk func(*node, int)
		walk = func(n *node, depth int) {
			elements++
			if depth > MaxXMLDepth || len(n.Text) > MaxXMLText || len(n.Attrs) > MaxXMLAttrs {
				t.Fatalf("beyond a limit at depth %d", depth)
			}
			for _, c := range n.Children {
				walk(c, depth+1)
			}
		}
		walk(n, 1)
		if elements > MaxXMLElements {
			t.Fatalf("%d elements", elements)
		}
	})
}

// FuzzParseTarget: a path names one resource of a known kind with checked segments, or nothing.
func FuzzParseTarget(f *testing.F) {
	for _, p := range []string{home, defBook, defBook + "a%20b.vcf", defBook + "%2e%2e", "/dav/addressbooks/x/y/z", "/dav/addressbooks//"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		tg, ok := parseTarget(p)
		if !ok {
			return
		}
		if !Owns(p) {
			t.Fatalf("%q names a resource but is not ours", p)
		}
		switch tg.kind {
		case kindCard:
			if checkCardName(tg.card) != nil {
				t.Fatalf("card name %q", tg.card)
			}
			fallthrough
		case kindBook:
			if checkBookName(tg.book) != nil {
				t.Fatalf("address book name %q", tg.book)
			}
			fallthrough
		case kindHome:
			if len(tg.account) != 36 {
				t.Fatalf("account %q", tg.account)
			}
		default:
			t.Fatalf("kind %d", tg.kind)
		}
	})
}

// FuzzQuery: an addressbook-query body is refused, or its filter runs over sample cards without panicking and
// its address-data request gives cards that read back with only VERSION and the properties asked for.
func FuzzQuery(f *testing.F) {
	f.Add(query("", `<C:prop-filter name="FN"><C:text-match match-type="starts-with">ann</C:text-match></C:prop-filter>`))
	f.Add(query(` test="allof"`, `<C:prop-filter name="EMAIL" test="allof"><C:param-filter name="TYPE"><C:text-match>work</C:text-match></C:param-filter><C:text-match negate-condition="yes">x</C:text-match></C:prop-filter><C:prop-filter name="NOTE"><C:is-not-defined/></C:prop-filter>`))
	f.Add(strings.Replace(query("", `<C:prop-filter name="N"/>`), "<C:address-data/>", `<C:address-data><C:prop name="FN"/><C:prop name="EMAIL" novalue="yes"/></C:address-data>`, 1))
	samples := []string{
		card3("ann", "Ann Example", "Example;Ann;;;", "EMAIL;TYPE=INTERNET,WORK:ann@example.com", "item1.TEL;TYPE=CELL:+1 555 0100"),
		card4("bob", "Bob Müller", "N:Müller;Bob;;;", "NOTE:Line one\\nline two", "PHOTO:data:image/png;base64,AAAA"),
		card4("team", "The Team", "KIND:group", "MEMBER:urn:uuid:ann"),
	}
	cards := make([]*vcard.Card, len(samples))
	for i, s := range samples {
		c, err := vcard.Parse([]byte(s))
		if err != nil {
			f.Fatal(err)
		}
		cards[i] = c
	}
	f.Fuzz(func(t *testing.T, body string) {
		n, err := parseXML([]byte(body))
		if err != nil || !n.is(nsCardDAV, "addressbook-query") {
			return
		}
		if flt, err := parseFilter(n.child(nsCardDAV, "filter")); err == nil {
			for _, c := range cards {
				all := matchCard(flt, c)
				if len(flt.props) == 0 && !all {
					t.Fatal("an empty filter left a card out")
				}
			}
		}
		p := n.child(nsDAV, "prop")
		if p == nil {
			return
		}
		data, err := addressDataReq(p)
		if err != nil || data.props == nil {
			return
		}
		for i, s := range samples {
			out, err := partial([]byte(s), data.props)
			if err != nil {
				t.Fatalf("sample %d: %v", i, err)
			}
			c, err := vcard.Parse(out)
			if err != nil {
				t.Fatalf("sample %d does not read back: %v", i, err)
			}
			for _, prop := range c.Props {
				if _, asked := data.props[prop.Name]; !asked && prop.Name != "VERSION" {
					t.Fatalf("sample %d gave %s, which was not asked for", i, prop.Name)
				}
			}
		}
	})
}

// FuzzPut: whatever a client puts is stored and given back byte for byte, or refused with a 4xx; never a 5xx.
func FuzzPut(f *testing.F) {
	f.Add(card4("c@example.com", "C"))
	f.Add(card3("c@example.com", "C", "C;;;;", "EMAIL;TYPE=INTERNET:c@example.com"))
	f.Add(card4("c", "C") + card4("d", "D"))
	f.Add("BEGIN:VCARD\r\nEND:VCARD\r\n")
	ts := newTestServer(f, nil)
	f.Fuzz(func(t *testing.T, body string) {
		ts.t = t // the helpers report to the running input, not to f
		w := ts.put(defBook+"f.vcf", body)
		switch {
		case w.Code == http.StatusCreated || w.Code == http.StatusNoContent:
			g := ts.do(http.MethodGet, defBook+"f.vcf", "")
			if g.Code != http.StatusOK || g.Body.String() != body || g.Header().Get("ETag") != w.Header().Get("ETag") {
				t.Fatalf("GET after PUT: %d", g.Code)
			}
			if _, _, err := checkCard(g.Body.Bytes()); err != nil {
				t.Fatalf("the stored card does not read back: %v", err)
			}
			if d := ts.do(http.MethodDelete, defBook+"f.vcf", ""); d.Code != http.StatusNoContent {
				t.Fatalf("DELETE: %d", d.Code)
			}
		case w.Code >= 500:
			t.Fatalf("PUT: %d %s", w.Code, w.Body.String())
		}
	})
}
