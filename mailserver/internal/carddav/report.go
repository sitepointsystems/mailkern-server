package carddav

import (
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// Limits of an addressbook-query's filter and address-data, besides those of the XML.
const (
	maxFilterNodes = 256 // prop-filters, param-filters and text-matches in one query
	maxFilterName  = 64
	maxTextMatch   = 4096
	maxDataProps   = 256 // CARDDAV:prop elements of one address-data
)

// filter, propFilter, paramFilter and textMatch are an addressbook-query's filter (RFC 6352 section 10.5).
type filter struct {
	allOf bool
	props []*propFilter
}

type propFilter struct {
	name         string
	allOf        bool
	isNotDefined bool
	texts        []*textMatch
	params       []*paramFilter
}

type paramFilter struct {
	name         string
	isNotDefined bool
	text         *textMatch
}

// The collations and match types of a text-match (RFC 6352 sections 8.3 and 10.5.4).
const (
	collUnicode = iota // i;unicode-casemap, the default
	collASCII          // i;ascii-casemap
	collOctet          // i;octet
)

const (
	matchContains = iota // the default
	matchEquals
	matchStartsWith
	matchEndsWith
)

type textMatch struct {
	value     string // folded by the collation
	collation int
	matchType int
	negate    bool
}

// errFilter is a filter we do not read (CARDDAV:supported-filter); errCollation one with a collation we do not
// have (CARDDAV:supported-collation).
var (
	errFilter    = errors.New("carddav: not a filter we support")
	errCollation = errors.New("carddav: the collation is not supported")
)

type filterParser struct{ nodes int }

func (fp *filterParser) count() error {
	fp.nodes++
	if fp.nodes > maxFilterNodes {
		return errFilter
	}
	return nil
}

func filterName(n *node) (string, error) {
	name, ok := n.attr("name")
	if !ok || name == "" || len(name) > maxFilterName {
		return "", errFilter
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return "", errFilter
		}
	}
	return strings.ToUpper(name), nil
}

// testAttr reads the test attribute: anyof (the default) or allof.
func testAttr(n *node) (allOf bool, err error) {
	switch v, _ := n.attr("test"); v {
	case "", "anyof":
		return false, nil
	case "allof":
		return true, nil
	}
	return false, errFilter
}

// parseFilter reads CARDDAV:filter: prop-filters combined by its test. A filter without one matches every card.
func parseFilter(n *node) (*filter, error) {
	if n == nil {
		return nil, errFilter
	}
	allOf, err := testAttr(n)
	if err != nil {
		return nil, err
	}
	f := &filter{allOf: allOf}
	fp := &filterParser{}
	for _, c := range n.Children {
		if !c.is(nsCardDAV, "prop-filter") {
			return nil, errFilter
		}
		pf, err := fp.prop(c)
		if err != nil {
			return nil, err
		}
		f.props = append(f.props, pf)
	}
	return f, nil
}

func (fp *filterParser) prop(n *node) (*propFilter, error) {
	if err := fp.count(); err != nil {
		return nil, err
	}
	name, err := filterName(n)
	if err != nil {
		return nil, err
	}
	allOf, err := testAttr(n)
	if err != nil {
		return nil, err
	}
	pf := &propFilter{name: name, allOf: allOf}
	for _, c := range n.Children {
		switch {
		case c.is(nsCardDAV, "is-not-defined"):
			pf.isNotDefined = true
		case c.is(nsCardDAV, "text-match"):
			if err := fp.count(); err != nil {
				return nil, err
			}
			tm, err := parseTextMatch(c)
			if err != nil {
				return nil, err
			}
			pf.texts = append(pf.texts, tm)
		case c.is(nsCardDAV, "param-filter"):
			if err := fp.count(); err != nil {
				return nil, err
			}
			pname, err := filterName(c)
			if err != nil {
				return nil, err
			}
			pmf := &paramFilter{name: pname}
			for _, cc := range c.Children {
				switch {
				case cc.is(nsCardDAV, "is-not-defined") && !pmf.isNotDefined && pmf.text == nil:
					pmf.isNotDefined = true
				case cc.is(nsCardDAV, "text-match") && !pmf.isNotDefined && pmf.text == nil:
					if pmf.text, err = parseTextMatch(cc); err != nil {
						return nil, err
					}
				default:
					return nil, errFilter
				}
			}
			pf.params = append(pf.params, pmf)
		default:
			return nil, errFilter
		}
	}
	if pf.isNotDefined && (len(pf.texts) > 0 || len(pf.params) > 0) {
		return nil, errFilter
	}
	return pf, nil
}

func parseTextMatch(n *node) (*textMatch, error) {
	if len(n.Children) > 0 || len(n.Text) > maxTextMatch {
		return nil, errFilter
	}
	tm := &textMatch{}
	switch col, _ := n.attr("collation"); col {
	case "", "i;unicode-casemap":
		tm.collation = collUnicode
	case "i;ascii-casemap":
		tm.collation = collASCII
	case "i;octet":
		tm.collation = collOctet
	default:
		return nil, errCollation
	}
	switch mt, _ := n.attr("match-type"); mt {
	case "", "contains":
		tm.matchType = matchContains
	case "equals":
		tm.matchType = matchEquals
	case "starts-with":
		tm.matchType = matchStartsWith
	case "ends-with":
		tm.matchType = matchEndsWith
	default:
		return nil, errFilter
	}
	switch neg, _ := n.attr("negate-condition"); neg {
	case "", "no":
	case "yes":
		tm.negate = true
	default:
		return nil, errFilter
	}
	tm.value = fold(n.Text, tm.collation)
	return tm, nil
}

// fold maps s by the collation: i;octet leaves it, i;ascii-casemap folds A to Z (RFC 4790 section 9.2), and
// i;unicode-casemap folds every letter to one case by Unicode's simple case folding. RFC 5051 also decomposes
// (NFKD); the Go standard library has no normalisation, so a precomposed letter and its decomposed form do not
// compare equal here. Text that is not UTF-8 is compared as bytes.
func fold(s string, collation int) string {
	switch collation {
	case collOctet:
		return s
	case collASCII:
		b := []byte(s)
		for i, c := range b {
			if c >= 'A' && c <= 'Z' {
				b[i] = c + 'a' - 'A'
			}
		}
		return string(b)
	}
	if !utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(foldRune(r))
	}
	return b.String()
}

// foldRune is the smallest rune of r's case-folding orbit, so every case of a letter maps to the same rune.
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < least {
			least = f
		}
	}
	return least
}

func (tm *textMatch) matches(s string) bool {
	s = fold(s, tm.collation)
	var ok bool
	switch tm.matchType {
	case matchEquals:
		ok = s == tm.value
	case matchStartsWith:
		ok = strings.HasPrefix(s, tm.value)
	case matchEndsWith:
		ok = strings.HasSuffix(s, tm.value)
	default:
		ok = strings.Contains(s, tm.value)
	}
	return ok != tm.negate
}

// matchCard applies the filter to a card (RFC 6352 section 10.5): anyof needs one prop-filter to match, allof
// every one; a filter without prop-filters matches every card.
func matchCard(f *filter, c *vcard.Card) bool {
	if len(f.props) == 0 {
		return true
	}
	for _, pf := range f.props {
		ok := matchProp(pf, c)
		if ok && !f.allOf {
			return true
		}
		if !ok && f.allOf {
			return false
		}
	}
	return f.allOf
}

// matchProp: is-not-defined holds when the card has no property of the name; otherwise some property of the name
// passes the prop-filter's tests (anyof: one of them, allof: all; no tests: being there is enough).
func matchProp(pf *propFilter, c *vcard.Card) bool {
	props := c.PropsNamed(pf.name)
	if pf.isNotDefined {
		return len(props) == 0
	}
	for _, p := range props {
		if len(pf.texts) == 0 && len(pf.params) == 0 {
			return true
		}
		value := vcard.UnescapeText(p.Value)
		some, all := false, true
		for _, tm := range pf.texts {
			ok := tm.matches(value)
			some, all = some || ok, all && ok
		}
		for _, pm := range pf.params {
			ok := matchParam(pm, p)
			some, all = some || ok, all && ok
		}
		if pf.allOf && all || !pf.allOf && some {
			return true
		}
	}
	return false
}

func matchParam(pm *paramFilter, p *vcard.Property) bool {
	var values []string
	found := false
	for _, prm := range p.Params {
		if prm.Name == pm.name {
			found = true
			values = append(values, prm.Values...)
		}
	}
	if pm.isNotDefined {
		return !found
	}
	if !found {
		return false
	}
	if pm.text == nil {
		return true
	}
	for _, v := range values {
		if pm.text.matches(v) {
			return true
		}
	}
	return false
}

// dataReq is what a REPORT asks of CARDDAV:address-data: whether it is wanted, and the properties to return
// (nil: all of them).
type dataReq struct {
	wanted bool
	props  map[string]bool // name -> novalue
}

var errUnsupportedData = errors.New("carddav: address data in another form")

// addressDataReq reads the CARDDAV:address-data element of a REPORT's prop (RFC 6352 section 10.4): only
// text/vcard, version 3.0 or 4.0; CARDDAV:allprop, or CARDDAV:prop elements naming the properties to return,
// each with novalue. A card is returned in the version it was stored in.
func addressDataReq(prop *node) (dataReq, error) {
	ad := prop.child(nsCardDAV, "address-data")
	if ad == nil {
		return dataReq{}, nil
	}
	req := dataReq{wanted: true}
	if ct, ok := ad.attr("content-type"); ok && !strings.EqualFold(ct, "text/vcard") {
		return req, errUnsupportedData
	}
	if v, ok := ad.attr("version"); ok && v != "3.0" && v != "4.0" {
		return req, errUnsupportedData
	}
	all := false
	for _, c := range ad.Children {
		switch {
		case c.is(nsCardDAV, "allprop"):
			all = true
		case c.is(nsCardDAV, "prop"):
			name, err := filterName(c)
			if err != nil {
				return req, errFilter
			}
			novalue := false
			switch v, _ := c.attr("novalue"); v {
			case "", "no":
			case "yes":
				novalue = true
			default:
				return req, errFilter
			}
			if req.props == nil {
				req.props = map[string]bool{}
			}
			if len(req.props) >= maxDataProps {
				return req, errFilter
			}
			req.props[name] = novalue
		}
	}
	if all && req.props != nil {
		return req, errFilter
	}
	return req, nil
}

// partial is the card with only the properties asked for, and VERSION, which every card needs. A property asked
// for with novalue keeps its name and parameters and loses its value.
func partial(content []byte, props map[string]bool) ([]byte, error) {
	c, err := vcard.Parse(content)
	if err != nil {
		return nil, err
	}
	out := &vcard.Card{}
	for _, p := range c.Props {
		novalue, asked := props[p.Name]
		switch {
		case p.Name == "VERSION":
		case !asked:
			continue
		case novalue:
			p.Value = ""
		}
		out.Props = append(out.Props, p)
	}
	return out.Encode()
}

// limitReq reads CARDDAV:limit (RFC 6352 section 8.6.1): the most results the client wants, or 0.
func limitReq(body *node) (int, error) {
	l := body.child(nsCardDAV, "limit")
	if l == nil {
		return 0, nil
	}
	nr := l.child(nsCardDAV, "nresults")
	if nr == nil || len(l.Children) != 1 {
		return 0, errFilter
	}
	n, err := strconv.Atoi(strings.TrimSpace(nr.Text))
	if err != nil || n < 1 || n > Ceilings.MaxCards {
		return 0, errFilter
	}
	return n, nil
}

// report answers the REPORTs addressbook-query and addressbook-multiget on an address book or one of its cards.
func (s *Server) report(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	if body == nil {
		http.Error(w, "A REPORT needs a body.", http.StatusBadRequest)
		return
	}
	isQuery := body.is(nsCardDAV, "addressbook-query")
	if !isQuery && !body.is(nsCardDAV, "addressbook-multiget") {
		davError(w, http.StatusForbidden, dav("supported-report"), "")
		return
	}
	req, ok := parsePropReq(body)
	if !ok {
		http.Error(w, "A property name is not one we read.", http.StatusBadRequest)
		return
	}
	var data dataReq
	if p := body.child(nsDAV, "prop"); p != nil {
		var err error
		data, err = addressDataReq(p)
		switch {
		case errors.Is(err, errUnsupportedData):
			davError(w, http.StatusForbidden, carddav("supported-address-data"), "")
			return
		case err != nil:
			http.Error(w, "The address-data element is not one we read.", http.StatusBadRequest)
			return
		}
	}
	var f *filter
	var hrefs []string
	limit := 0
	if isQuery {
		var err error
		if f, err = parseFilter(body.child(nsCardDAV, "filter")); err == nil {
			limit, err = limitReq(body)
		}
		switch {
		case errors.Is(err, errCollation):
			davError(w, http.StatusForbidden, carddav("supported-collation"), "")
			return
		case err != nil:
			davError(w, http.StatusForbidden, carddav("supported-filter"), "")
			return
		}
		switch r.Header.Get("Depth") {
		case "", "0", "1", "infinity":
		default:
			http.Error(w, "The Depth header is not 0, 1 or infinity.", http.StatusBadRequest)
			return
		}
	} else {
		for _, c := range body.Children {
			if c.is(nsDAV, "href") {
				if len(hrefs) >= s.cfg.MaxMultigetHrefs {
					http.Error(w, "The multiget names too many resources.", http.StatusRequestEntityTooLarge)
					return
				}
				hrefs = append(hrefs, strings.TrimSpace(c.Text))
			}
		}
	}

	defer s.st.lock(acc.Mailbox)()
	book, idx, ok := s.openBook(w, acc, t.book)
	if !ok {
		return
	}
	if t.kind == kindCard && idx.Cards[t.card] == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	m := newMultistatus(w)
	// one writes the response for the card called name; content is the card when already read.
	one := func(name string, content []byte) {
		c := idx.Cards[name]
		href := cardHref(acc, book.Name, name)
		if data.wanted && content == nil {
			var err error
			if content, err = s.st.readCard(acc.Mailbox, book.ID, c, int64(Ceilings.MaxResourceSize)); err != nil {
				s.log.Error("carddav: reading a card", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
				m.status(href, http.StatusInternalServerError)
				return
			}
		}
		if data.wanted && data.props != nil {
			var err error
			if content, err = partial(content, data.props); err != nil {
				s.log.Error("carddav: a stored card does not read back", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
				m.status(href, http.StatusInternalServerError)
				return
			}
		}
		extra := func(x *xmlWriter, n xml.Name) bool {
			if n != carddav("address-data") || !data.wanted {
				return false
			}
			x.text(n, string(content))
			return true
		}
		s.response(m, acc, res{kind: kindCard, href: href, book: book, seq: idx.Seq, card: c}, req, extra)
	}
	if isQuery {
		names := idx.sortedNames()
		if t.kind == kindCard {
			names = []string{t.card}
		} else if r.Header.Get("Depth") == "0" {
			names = nil // depth 0 on a collection asks about the collection, which is not a card
		}
		found := 0
		for _, name := range names {
			c := idx.Cards[name]
			var content []byte
			if len(f.props) > 0 {
				var err error
				if content, err = s.st.readCard(acc.Mailbox, book.ID, c, int64(Ceilings.MaxResourceSize)); err != nil {
					s.log.Error("carddav: reading a card", "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
					m.status(cardHref(acc, book.Name, name), http.StatusInternalServerError)
					continue
				}
				card, err := vcard.Parse(content)
				if err != nil || !matchCard(f, card) {
					continue // stored cards were parsed when they were put; one that no longer parses matches nothing
				}
			}
			if limit > 0 && found == limit {
				// More matches than the client asked for: the request-URI is reported with 507 (RFC 6352
				// section 8.6.2).
				href := bookHref(acc, book.Name)
				if t.kind == kindCard {
					href = cardHref(acc, book.Name, t.card)
				}
				m.statusError(href, http.StatusInsufficientStorage, dav("number-of-matches-within-limits"))
				break
			}
			found++
			one(name, content)
		}
		m.finish()
		return
	}
	for _, h := range hrefs {
		name, ok := hrefCard(acc, book, h)
		if !ok || idx.Cards[name] == nil || t.kind == kindCard && name != t.card {
			m.status(h, http.StatusNotFound)
			continue
		}
		one(name, nil)
	}
	m.finish()
}

// hrefCard reads a multiget's href (a path or an absolute URL) and returns the card's name when it names a card of
// book.
func hrefCard(acc Account, book *AddressBook, href string) (string, bool) {
	u, err := url.Parse(href)
	if err != nil || len(href) > 2048 {
		return "", false
	}
	t, ok := parseTarget(u.EscapedPath())
	if !ok || t.kind != kindCard || t.account != acc.Mailbox.ID || t.book != book.Name {
		return "", false
	}
	return t.card, true
}
