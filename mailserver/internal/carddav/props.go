package carddav

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// res is one resource a response describes.
type res struct {
	kind kind
	href string
	book *AddressBook
	seq  uint64 // the address book's change counter
	card *Card
}

// propReq is what a PROPFIND or REPORT asks for: every live property (allprop, with include), the names only
// (propname), or the listed properties.
type propReq struct {
	all, names bool
	props      []xml.Name
}

// parsePropReq reads the propfind (or REPORT) element's choice. A body without one is allprop.
func parsePropReq(root *node) (propReq, bool) {
	var req propReq
	found := false
	for _, c := range root.Children {
		switch {
		case c.is(nsDAV, "allprop"):
			req.all, found = true, true
		case c.is(nsDAV, "propname"):
			req.names, found = true, true
		case c.is(nsDAV, "prop"):
			found = true
			for _, p := range c.Children {
				if !validXMLName(p.Name) {
					return propReq{}, false
				}
				req.props = append(req.props, p.Name)
			}
		case c.is(nsDAV, "include"):
			for _, p := range c.Children {
				if !validXMLName(p.Name) {
					return propReq{}, false
				}
				req.props = append(req.props, p.Name)
			}
		}
	}
	if !found {
		req.all = true
	}
	return req, true
}

// allprops are the live properties allprop answers (RFC 4918 section 9.1: the DAV: ones; RFC 6352 keeps its own
// out of allprop).
var allprops = []xml.Name{dav("resourcetype"), dav("displayname"), dav("getetag"), dav("getcontenttype"), dav("getcontentlength"), dav("getlastmodified")}

// knownProps are the names propname lists, those that writeProp may answer.
var knownProps = []xml.Name{
	dav("resourcetype"), dav("displayname"), dav("getetag"), dav("getcontenttype"), dav("getcontentlength"),
	dav("getlastmodified"), dav("current-user-principal"), dav("owner"), dav("supported-report-set"),
	dav("current-user-privilege-set"),
	carddav("addressbook-description"), carddav("supported-address-data"), carddav("max-resource-size"),
	carddav("supported-collation-set"), {Space: nsCS, Local: "getctag"},
}

var (
	privsOwned = []xml.Name{dav("read"), dav("write"), dav("write-properties"), dav("write-content"), dav("bind"), dav("unbind"), dav("read-current-user-privilege-set")}
	privsHome  = []xml.Name{dav("read"), dav("bind"), dav("unbind"), dav("read-current-user-privilege-set")}
)

// collations are the collations a text-match may name (RFC 6352 section 8.3), the default first.
var collations = []string{"i;unicode-casemap", "i;ascii-casemap", "i;octet"}

// writeProp writes the property name of r, or reports false when r does not have it.
func (s *Server) writeProp(x *xmlWriter, acc Account, r res, name xml.Name) bool {
	isBook := r.kind == kindBook
	isCard := r.kind == kindCard
	switch name {
	case dav("resourcetype"):
		x.open(name, false)
		switch r.kind {
		case kindHome:
			x.empty(dav("collection"))
		case kindBook:
			x.empty(dav("collection"))
			x.empty(carddav("addressbook"))
		}
		x.close(name)
	case dav("displayname"):
		switch r.kind {
		case kindHome:
			x.text(name, "Address books")
		case kindBook:
			dn := r.book.DisplayName
			if dn == "" {
				dn = r.book.Name
			}
			x.text(name, dn)
		default:
			return false
		}
	case dav("getetag"):
		if !isCard {
			return false
		}
		x.text(name, `"`+r.card.ETag+`"`)
	case dav("getcontenttype"):
		if !isCard {
			return false
		}
		x.text(name, contentType)
	case dav("getcontentlength"):
		if !isCard {
			return false
		}
		x.text(name, strconv.FormatInt(r.card.Size, 10))
	case dav("getlastmodified"):
		if !isCard {
			return false
		}
		x.text(name, time.Unix(r.card.Modified, 0).UTC().Format(http.TimeFormat))
	case dav("current-user-principal"):
		x.open(name, false)
		x.text(dav("href"), principalHref(acc))
		x.close(name)
	case dav("owner"):
		x.open(name, false)
		x.text(dav("href"), principalHref(acc))
		x.close(name)
	case dav("supported-report-set"):
		x.open(name, false)
		if r.kind != kindHome {
			for _, rep := range []string{"addressbook-query", "addressbook-multiget"} {
				x.open(dav("supported-report"), false)
				x.open(dav("report"), false)
				x.empty(carddav(rep))
				x.close(dav("report"))
				x.close(dav("supported-report"))
			}
		}
		x.close(name)
	case dav("current-user-privilege-set"):
		privs := privsOwned
		if r.kind == kindHome {
			privs = privsHome
		}
		x.open(name, false)
		for _, p := range privs {
			x.open(dav("privilege"), false)
			x.empty(p)
			x.close(dav("privilege"))
		}
		x.close(name)
	case carddav("addressbook-description"):
		if !isBook || r.book.Description == "" {
			return false
		}
		x.text(name, r.book.Description)
	case carddav("supported-address-data"):
		if !isBook {
			return false
		}
		x.open(name, false)
		x.b.WriteString(`<C:address-data-type content-type="text/vcard" version="3.0"/><C:address-data-type content-type="text/vcard" version="4.0"/>`)
		x.close(name)
	case carddav("max-resource-size"):
		if !isBook {
			return false
		}
		x.text(name, strconv.Itoa(s.cfg.MaxResourceSize))
	case carddav("supported-collation-set"):
		if !isBook {
			return false
		}
		x.open(name, false)
		for _, c := range collations {
			x.text(carddav("supported-collation"), c)
		}
		x.close(name)
	case xml.Name{Space: nsCS, Local: "getctag"}:
		if !isBook {
			return false
		}
		x.text(name, ctag(r))
	default:
		return false
	}
	return true
}

// ctag is the address book's CTag: its id and change counter, so an address book made again under the same name
// differs.
func ctag(r res) string { return fmt.Sprintf(`"%s-%d"`, r.book.ID, r.seq) }

// multistatus streams a 207 body: responses are written as they are made and flushed in chunks, so a depth-1
// listing of a large address book never sits whole in memory.
type multistatus struct {
	w       http.ResponseWriter
	x       *xmlWriter
	started bool
}

func newMultistatus(w http.ResponseWriter) *multistatus { return &multistatus{w: w, x: newXMLWriter()} }

func (m *multistatus) start() {
	if m.started {
		return
	}
	m.started = true
	m.w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	m.w.WriteHeader(http.StatusMultiStatus)
	m.x.open(dav("multistatus"), true)
}

func (m *multistatus) flush(force bool) {
	if force || m.x.b.Len() >= 64<<10 {
		_, _ = m.w.Write(m.x.b.Bytes())
		m.x.b.Reset()
	}
}

func (m *multistatus) finish() {
	m.start()
	m.x.close(dav("multistatus"))
	m.flush(true)
}

// status writes a response that carries only a status, such as 404 for an href of a multiget.
func (m *multistatus) status(href string, code int) {
	m.start()
	m.x.open(dav("response"), false)
	m.x.text(dav("href"), href)
	m.x.text(dav("status"), statusLine(code))
	m.x.close(dav("response"))
	m.flush(false)
}

// statusError writes a response with a status and a DAV:error naming the condition.
func (m *multistatus) statusError(href string, code int, cond xml.Name) {
	m.start()
	m.x.open(dav("response"), false)
	m.x.text(dav("href"), href)
	m.x.text(dav("status"), statusLine(code))
	m.x.open(dav("error"), false)
	m.x.empty(cond)
	m.x.close(dav("error"))
	m.x.close(dav("response"))
	m.flush(false)
}

func statusLine(code int) string { return fmt.Sprintf("HTTP/1.1 %d %s", code, http.StatusText(code)) }

// response writes the response for r: the properties found in a 200 propstat and the others in a 404 one.
// extra answers properties only a REPORT has (address-data); it reports false for any other name.
func (s *Server) response(m *multistatus, acc Account, r res, req propReq, extra func(*xmlWriter, xml.Name) bool) {
	m.start()
	x := m.x
	x.open(dav("response"), false)
	x.text(dav("href"), r.href)
	if req.names {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		probe := &xmlWriter{}
		for _, n := range knownProps {
			probe.b.Reset()
			if s.writeProp(probe, acc, r, n) {
				x.empty(n)
			}
		}
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(http.StatusOK))
		x.close(dav("propstat"))
		x.close(dav("response"))
		m.flush(false)
		return
	}
	names := req.props
	if req.all {
		names = append(append([]xml.Name{}, allprops...), req.props...)
	}
	var found bytes.Buffer
	var missing []xml.Name
	seen := map[xml.Name]bool{}
	one := &xmlWriter{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		one.b.Reset()
		if (extra != nil && extra(one, n)) || s.writeProp(one, acc, r, n) {
			found.Write(one.b.Bytes())
		} else if !req.all || containsName(req.props, n) {
			missing = append(missing, n)
		}
	}
	if found.Len() > 0 || len(missing) == 0 {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		x.b.Write(found.Bytes())
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(http.StatusOK))
		x.close(dav("propstat"))
	}
	if len(missing) > 0 {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		for _, n := range missing {
			x.empty(n)
		}
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(http.StatusNotFound))
		x.close(dav("propstat"))
	}
	x.close(dav("response"))
	m.flush(false)
}

func containsName(list []xml.Name, n xml.Name) bool {
	for _, l := range list {
		if l == n {
			return true
		}
	}
	return false
}

// propfind answers PROPFIND with depth 0 or 1; infinity is refused (RFC 4918 section 9.1, propfind-finite-depth).
func (s *Server) propfind(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	depth := r.Header.Get("Depth")
	switch depth {
	case "0", "1":
	case "", "infinity":
		davError(w, http.StatusForbidden, dav("propfind-finite-depth"), "")
		return
	default:
		http.Error(w, "The Depth header is not 0, 1 or infinity.", http.StatusBadRequest)
		return
	}
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	req := propReq{all: true}
	if body != nil {
		if !body.is(nsDAV, "propfind") {
			http.Error(w, "The body is not a DAV:propfind.", http.StatusBadRequest)
			return
		}
		if req, ok = parsePropReq(body); !ok {
			http.Error(w, "A property name is not one we read.", http.StatusBadRequest)
			return
		}
	}
	defer s.st.lock(acc.Mailbox)()
	if t.kind == kindHome {
		list := []res{{kind: kindHome, href: homeHref(acc)}}
		if depth == "1" {
			books, err := s.st.books(acc.Mailbox)
			if err != nil {
				s.internalError(w, acc, "reading the address books", err)
				return
			}
			for _, b := range books.Books {
				idx, err := s.st.index(acc.Mailbox, b.ID, s.cfg.MaxCards)
				if err != nil {
					s.internalError(w, acc, "reading an address book's index", err)
					return
				}
				list = append(list, res{kind: kindBook, href: bookHref(acc, b.Name), book: b, seq: idx.Seq})
			}
		}
		m := newMultistatus(w)
		for _, rr := range list {
			s.response(m, acc, rr, req, nil)
		}
		m.finish()
		return
	}
	book, idx, ok := s.openBook(w, acc, t.book)
	if !ok {
		return
	}
	if t.kind == kindCard {
		c := idx.Cards[t.card]
		if c == nil {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		m := newMultistatus(w)
		s.response(m, acc, res{kind: kindCard, href: cardHref(acc, book.Name, t.card), book: book, seq: idx.Seq, card: c}, req, nil)
		m.finish()
		return
	}
	m := newMultistatus(w)
	s.response(m, acc, res{kind: kindBook, href: bookHref(acc, book.Name), book: book, seq: idx.Seq}, req, nil)
	if depth == "1" {
		for _, name := range idx.sortedNames() {
			s.response(m, acc, res{kind: kindCard, href: cardHref(acc, book.Name, name), book: book, seq: idx.Seq, card: idx.Cards[name]}, req, nil)
		}
	}
	m.finish()
}

// openBook reads the address book called name and its index; it answers 404 or 500 itself. The caller holds the
// account's lock.
func (s *Server) openBook(w http.ResponseWriter, acc Account, name string) (*AddressBook, *cardIndex, bool) {
	books, err := s.st.books(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the address books", err)
		return nil, nil, false
	}
	book := books.byName(name)
	if book == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return nil, nil, false
	}
	idx, err := s.st.index(acc.Mailbox, book.ID, s.cfg.MaxCards)
	if err != nil {
		s.internalError(w, acc, "reading an address book's index", err)
		return nil, nil, false
	}
	return book, idx, true
}

// propUpdate is one property of a PROPPATCH or extended MKCOL: set to the element n, or removed.
type propUpdate struct {
	set  bool
	name xml.Name
	n    *node
}

// parseUpdates reads the set and remove elements under root, in order. Remove is refused when creating.
func parseUpdates(root *node, creating bool) ([]propUpdate, bool) {
	var out []propUpdate
	for _, op := range root.Children {
		set := op.is(nsDAV, "set")
		if !set && !op.is(nsDAV, "remove") {
			continue
		}
		if !set && creating {
			return nil, false
		}
		for _, p := range op.Children {
			if !p.is(nsDAV, "prop") {
				continue
			}
			for _, v := range p.Children {
				if !validXMLName(v.Name) || len(out) >= 64 {
					return nil, false
				}
				out = append(out, propUpdate{set: set, name: v.Name, n: v})
			}
		}
	}
	return out, true
}

// The limits of the properties a client sets.
const (
	maxDisplayName = 1024
	maxDescription = 8 << 10
)

// applyUpdate applies one update to book. It returns the status of the update: 200, 403 (protected or not a
// property we keep) or 409 (a value we refuse).
func applyUpdate(book *AddressBook, u propUpdate, creating bool) int {
	text := ""
	if u.n != nil {
		text = u.n.Text
	}
	switch u.name {
	case dav("displayname"):
		if !u.set {
			book.DisplayName = ""
			return http.StatusOK
		}
		if len(text) > maxDisplayName || hasControl(text) || len(u.n.Children) > 0 {
			return http.StatusConflict
		}
		book.DisplayName = text
	case carddav("addressbook-description"):
		if !u.set {
			book.Description = ""
			return http.StatusOK
		}
		if len(text) > maxDescription || hasControl(strings.NewReplacer("\n", "", "\t", "", "\r", "").Replace(text)) || len(u.n.Children) > 0 {
			return http.StatusConflict
		}
		book.Description = text
	case dav("resourcetype"):
		if !creating || !u.set || !isAddressBookType(u.n) {
			return http.StatusForbidden
		}
	default:
		if !u.set && !containsName(knownProps, u.name) {
			return http.StatusOK // removing a property that does not exist is not an error (RFC 4918 section 14.23)
		}
		return http.StatusForbidden
	}
	return http.StatusOK
}

// isAddressBookType: a resourcetype of exactly a collection and an address book.
func isAddressBookType(n *node) bool {
	return len(n.Children) == 2 && n.child(nsDAV, "collection") != nil && n.child(nsCardDAV, "addressbook") != nil
}

// propstatResult writes the outcome of updates: each name with its status, and 424 for the others when one
// failed.
func propstatResult(x *xmlWriter, updates []propUpdate, codes []int) {
	failed := false
	for _, c := range codes {
		if c != http.StatusOK {
			failed = true
		}
	}
	byCode := map[int][]xml.Name{}
	var order []int
	for i, u := range updates {
		code := codes[i]
		if failed && code == http.StatusOK {
			code = http.StatusFailedDependency
		}
		if _, ok := byCode[code]; !ok {
			order = append(order, code)
		}
		byCode[code] = append(byCode[code], u.name)
	}
	for _, code := range order {
		x.open(dav("propstat"), false)
		x.open(dav("prop"), false)
		for _, n := range byCode[code] {
			x.empty(n)
		}
		x.close(dav("prop"))
		x.text(dav("status"), statusLine(code))
		if code == http.StatusForbidden {
			x.open(dav("error"), false)
			x.empty(dav("cannot-modify-protected-property"))
			x.close(dav("error"))
		}
		x.close(dav("propstat"))
	}
}

// proppatch sets an address book's properties, all or none (RFC 4918 section 9.2). Other resources keep no
// properties a client may set, so every update there is refused with 403.
func (s *Server) proppatch(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	if body == nil || !body.is(nsDAV, "propertyupdate") {
		http.Error(w, "The body is not a DAV:propertyupdate.", http.StatusBadRequest)
		return
	}
	updates, ok := parseUpdates(body, false)
	if !ok {
		http.Error(w, "The body has a property name we do not read, or too many.", http.StatusBadRequest)
		return
	}
	defer s.st.lock(acc.Mailbox)()
	codes := make([]int, len(updates))
	href := homeHref(acc)
	switch t.kind {
	case kindBook:
		books, err := s.st.books(acc.Mailbox)
		if err != nil {
			s.internalError(w, acc, "reading the address books", err)
			return
		}
		book := books.byName(t.book)
		if book == nil {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		href = bookHref(acc, book.Name)
		next := *book
		changed, allOK := false, true
		for i, u := range updates {
			codes[i] = applyUpdate(&next, u, false)
			changed = changed || codes[i] == http.StatusOK
			allOK = allOK && codes[i] == http.StatusOK
		}
		if allOK && changed {
			*book = next
			if err := s.st.writeBooks(acc.Mailbox, books); err != nil {
				s.internalError(w, acc, "writing the address books", err)
				return
			}
			s.st.changed(acc.Mailbox, change{booksUpdated: []string{book.ID}})
		}
	case kindCard:
		_, idx, ok := s.openBook(w, acc, t.book)
		if !ok {
			return
		}
		if idx.Cards[t.card] == nil {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		href = cardHref(acc, t.book, t.card)
		fallthrough
	default:
		for i := range codes {
			codes[i] = http.StatusForbidden
		}
	}
	m := newMultistatus(w)
	m.start()
	m.x.open(dav("response"), false)
	m.x.text(dav("href"), href)
	propstatResult(m.x, updates, codes)
	m.x.close(dav("response"))
	m.finish()
}

// mkcol makes an address book: an extended MKCOL (RFC 5689; RFC 6352 section 6.3.1) whose resourcetype is a
// collection and an address book. The properties of the body are set with it, all or none. A plain MKCOL is
// refused: the home holds address books only.
func (s *Server) mkcol(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	body, ok := readXML(w, r)
	if !ok {
		return
	}
	if body == nil {
		davError(w, http.StatusForbidden, dav("valid-resourcetype"), "")
		return
	}
	if !body.is(nsDAV, "mkcol") {
		http.Error(w, "The body is not a DAV:mkcol.", http.StatusBadRequest)
		return
	}
	updates, ok := parseUpdates(body, true)
	if !ok {
		http.Error(w, "The body has a remove, a property name we do not read, or too many.", http.StatusBadRequest)
		return
	}
	typed := false
	for _, u := range updates {
		typed = typed || u.name == dav("resourcetype")
	}
	if !typed {
		davError(w, http.StatusForbidden, dav("valid-resourcetype"), "")
		return
	}
	defer s.st.lock(acc.Mailbox)()
	books, err := s.st.books(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the address books", err)
		return
	}
	if books.byName(t.book) != nil {
		w.Header().Set("Allow", allowBook)
		http.Error(w, "An address book exists at this URL.", http.StatusMethodNotAllowed)
		return
	}
	if len(books.Books) >= s.cfg.MaxAddressBooks {
		http.Error(w, "The account has as many address books as it may.", http.StatusInsufficientStorage)
		return
	}
	book := &AddressBook{ID: newStoreID(), Name: t.book, Created: s.now().Unix()}
	codes := make([]int, len(updates))
	allOK := true
	for i, u := range updates {
		codes[i] = applyUpdate(book, u, true)
		allOK = allOK && codes[i] == http.StatusOK
	}
	if !allOK {
		x := newXMLWriter()
		x.open(dav("mkcol-response"), true)
		propstatResult(x, updates, codes)
		x.close(dav("mkcol-response"))
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write(x.b.Bytes())
		return
	}
	books.Books = append(books.Books, book)
	if err := s.st.writeBooks(acc.Mailbox, books); err != nil {
		s.internalError(w, acc, "writing the address books", err)
		return
	}
	s.st.changed(acc.Mailbox, change{booksCreated: []string{book.ID}})
	w.Header().Set("Location", bookHref(acc, book.Name))
	w.WriteHeader(http.StatusCreated)
}

// deleteBook removes an address book and its cards: first from the list, then its directory.
func (s *Server) deleteBook(w http.ResponseWriter, acc Account, t target) {
	defer s.st.lock(acc.Mailbox)()
	books, err := s.st.books(acc.Mailbox)
	if err != nil {
		s.internalError(w, acc, "reading the address books", err)
		return
	}
	book := books.byName(t.book)
	if book == nil {
		http.Error(w, "Not found.", http.StatusNotFound)
		return
	}
	if err := s.st.dropBook(acc.Mailbox, books, book, s.cfg.MaxCards); err != nil {
		s.internalError(w, acc, "writing the address books", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
