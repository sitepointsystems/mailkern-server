package carddav

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// The control plane's view of an account's contacts (M7.7, work item #462): what the contact screens, the /v1 API
// and the MCP tools show of a mailbox (its address books, their contacts, one contact), read only. mk-mail serves
// these on its internal port (package pim); the control plane checks contacts:read before it asks.

// Limits of the control plane's reads.
const (
	// MaxContactsPage is the most contacts one Contacts call returns.
	MaxContactsPage = 200
	// maxListBytes is the most bytes of cards one Contacts call reads; beyond it the answer says Truncated.
	maxListBytes = 64 << 20
	// maxValues is the most e-mail addresses, telephone numbers, addresses or web pages a contact's detail lists.
	maxValues = 20
	// MaxQueryBytes is the longest search text.
	MaxQueryBytes = 200
)

// The text cuts, in bytes.
const (
	cutShort = 500
	cutNote  = 8000
)

// ErrNotFound is an address book or a contact the account does not have.
var ErrNotFound = errors.New("carddav: no such address book or contact")

// ContactID is the id the control plane uses for a contact: its resource name, base64url without padding.
func ContactID(name string) string { return base64.RawURLEncoding.EncodeToString([]byte(name)) }

func contactName(id string) (string, bool) {
	if id == "" || len(id) > 400 {
		return "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || checkCardName(string(b)) != nil {
		return "", false
	}
	return string(b), true
}

// Contacts reads the address books of the storage for the control plane.
type Contacts struct {
	st       *Storage
	maxCards int
	direct   *Direct // the writes of an import (M8.6)
}

// NewContacts reads st with the limits of cfg.
func NewContacts(st *Storage, cfg Config) (*Contacts, error) {
	if st == nil {
		return nil, errors.New("carddav: the storage is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Contacts{st: st, maxCards: cfg.MaxCards, direct: &Direct{st: st, cfg: cfg}}, nil
}

// Import imports cards into an address book for the control plane (Direct.Import, M8.6).
func (c *Contacts) Import(mb store.Mailbox, bookID string, cards [][]byte, replace bool) (string, []ImportResult, error) {
	return c.direct.Import(mb, bookID, cards, replace)
}

// ImportBook makes the address book an import goes into (Direct.ImportBook).
func (c *Contacts) ImportBook(mb store.Mailbox, name string) (BookEntry, error) {
	return c.direct.ImportBook(mb, name)
}

// BookInfo is one address book of an account.
type BookInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
	Contacts    int    `json:"contacts"`
	Created     int64  `json:"created"`
}

// AddressBooks lists the account's address books. An account that never had one gets its first, as a contacts
// program would.
func (c *Contacts) AddressBooks(mb store.Mailbox) ([]BookInfo, error) {
	defer c.st.lock(mb)()
	list, err := c.st.books(mb)
	if err != nil {
		return nil, err
	}
	out := make([]BookInfo, 0, len(list.Books))
	for _, b := range list.Books {
		idx, err := c.st.index(mb, b.ID, c.maxCards)
		if err != nil {
			return nil, err
		}
		name := b.DisplayName
		if name == "" {
			name = b.Name
		}
		out = append(out, BookInfo{ID: b.ID, Name: b.Name, DisplayName: cut(name, cutShort), Description: cut(b.Description, cutShort), Contacts: len(idx.Cards), Created: b.Created})
	}
	return out, nil
}

// ContactSummary is one contact in a list.
type ContactSummary struct {
	Contact      string   `json:"contact"`
	UID          string   `json:"uid"`
	Name         string   `json:"name"`
	Organization string   `json:"organization"`
	Emails       []string `json:"emails"`
	Phones       []string `json:"phones"`
	Kind         string   `json:"kind"`
	// PhotoVersion changes when the photo changes; empty when the contact has none (photo.go).
	PhotoVersion string `json:"photo_version"`
	Modified     int64  `json:"modified"`
}

// ContactList is the answer of List.
type ContactList struct {
	Contacts []ContactSummary `json:"contacts"`
	// Total is how many contacts match; Next the offset of the next page, -1 when there is none.
	Total int `json:"total"`
	Next  int `json:"next"`
	// Truncated is set when the address book holds more cards than one call reads.
	Truncated bool `json:"truncated"`
}

// List lists the address book's contacts in order of name, those whose name, organization, e-mail addresses or
// telephone numbers contain query (without regard to case; empty matches all), from offset, at most max.
func (c *Contacts) List(mb store.Mailbox, bookID, query string, offset, max int) (ContactList, error) {
	if offset < 0 || max < 1 || max > MaxContactsPage || len(query) > MaxQueryBytes || !utf8.ValidString(query) {
		return ContactList{}, errors.New("carddav: the query, offset or count is not valid")
	}
	book, idx, err := c.lockedBook(mb, bookID)
	if err != nil {
		return ContactList{}, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	out := ContactList{Contacts: []ContactSummary{}, Next: -1}
	var all []ContactSummary
	var read int64
	for _, name := range idx.sortedNames() {
		card := idx.Cards[name]
		if read += card.Size; read > maxListBytes {
			out.Truncated = true
			break
		}
		parsed, err := c.readParsed(mb, book.ID, card)
		if err != nil {
			continue // removed or replaced meanwhile
		}
		sum := summaryOf(name, card, parsed)
		if q != "" && !matches(sum, q) {
			continue
		}
		all = append(all, sum)
	}
	slices.SortStableFunc(all, func(a, b ContactSummary) int {
		if x := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); x != 0 {
			return x
		}
		return strings.Compare(a.Contact, b.Contact)
	})
	out.Total = len(all)
	if offset < len(all) {
		end := min(len(all), offset+max)
		out.Contacts = all[offset:end]
		if end < len(all) {
			out.Next = end
		}
	}
	return out, nil
}

func matches(s ContactSummary, q string) bool {
	if strings.Contains(strings.ToLower(s.Name), q) || strings.Contains(strings.ToLower(s.Organization), q) {
		return true
	}
	for _, v := range append(slices.Clone(s.Emails), s.Phones...) {
		if strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

func summaryOf(name string, card *Card, c *vcard.Card) ContactSummary {
	s := ContactSummary{Contact: ContactID(name), UID: cut(card.UID, cutShort), Name: displayName(c), Organization: orgOf(c), Emails: []string{}, Phones: []string{}, Kind: strings.ToLower(text(c, "KIND", 40)), PhotoVersion: photoVersion(c), Modified: card.Modified}
	for _, p := range c.PropsNamed("EMAIL") {
		if len(s.Emails) < 3 {
			s.Emails = append(s.Emails, cut(clean(vcard.UnescapeText(p.Value)), 254))
		}
	}
	for _, p := range c.PropsNamed("TEL") {
		if len(s.Phones) < 3 {
			s.Phones = append(s.Phones, cut(clean(strings.TrimPrefix(vcard.UnescapeText(p.Value), "tel:")), 100))
		}
	}
	return s
}

// Value is one typed value of a contact: an e-mail address, a telephone number, an address or a web page.
type Value struct {
	Value string   `json:"value"`
	Types []string `json:"types"`
}

// Contact is one contact, as the contact's page shows it.
type Contact struct {
	Book         string   `json:"address_book"`
	Contact      string   `json:"contact"`
	UID          string   `json:"uid"`
	ETag         string   `json:"etag"`
	Version      string   `json:"version"`
	Kind         string   `json:"kind"`
	Name         string   `json:"name"`
	Family       string   `json:"family_name"`
	Given        string   `json:"given_name"`
	Nickname     string   `json:"nickname"`
	Organization string   `json:"organization"`
	Title        string   `json:"title"`
	Birthday     string   `json:"birthday"`
	Note         string   `json:"note"`
	Emails       []Value  `json:"emails"`
	Phones       []Value  `json:"phones"`
	Addresses    []Value  `json:"addresses"`
	URLs         []Value  `json:"urls"`
	Categories   []string `json:"categories"`
	Photo        bool     `json:"has_photo"` // the card holds one that Photo gives
	PhotoVersion string   `json:"photo_version"`
	Modified     int64    `json:"modified"`
}

// Contact reads one contact of the address book by its ContactID.
func (c *Contacts) Contact(mb store.Mailbox, bookID, contactID string) (Contact, error) {
	name, ok := contactName(contactID)
	if !ok {
		return Contact{}, ErrNotFound
	}
	book, idx, err := c.lockedBook(mb, bookID)
	if err != nil {
		return Contact{}, err
	}
	card := idx.Cards[name]
	if card == nil {
		return Contact{}, ErrNotFound
	}
	v, err := c.readParsed(mb, book.ID, card)
	if err != nil {
		return Contact{}, ErrNotFound
	}
	out := Contact{
		Book: book.ID, Contact: contactID, UID: cut(card.UID, cutShort), ETag: card.ETag, Version: card.Version,
		Kind: strings.ToLower(text(v, "KIND", 40)), Name: displayName(v), Nickname: text(v, "NICKNAME", cutShort),
		Organization: orgOf(v), Title: text(v, "TITLE", cutShort), Birthday: text(v, "BDAY", 40), Note: text(v, "NOTE", cutNote),
		Emails: values(v, "EMAIL", ""), Phones: values(v, "TEL", "tel:"), Addresses: addresses(v), URLs: values(v, "URL", ""),
		Categories: []string{}, PhotoVersion: photoVersion(v), Modified: card.Modified,
	}
	out.Photo = out.PhotoVersion != ""
	if p := v.Prop("N"); p != nil {
		if parts, err := vcard.SplitStructured(p.Value); err == nil && len(parts) >= 2 {
			out.Family = cut(clean(strings.Join(parts[0], " ")), cutShort)
			out.Given = cut(clean(strings.Join(parts[1], " ")), cutShort)
		}
	}
	for _, p := range v.PropsNamed("CATEGORIES") {
		if list, err := vcard.SplitList(p.Value); err == nil {
			for _, s := range list {
				if s = strings.TrimSpace(clean(s)); s != "" && len(out.Categories) < maxValues {
					out.Categories = append(out.Categories, cut(s, 100))
				}
			}
		}
	}
	return out, nil
}

func values(c *vcard.Card, prop, prefix string) []Value {
	out := []Value{}
	for _, p := range c.PropsNamed(prop) {
		if len(out) >= maxValues {
			break
		}
		out = append(out, Value{Value: cut(clean(strings.TrimPrefix(vcard.UnescapeText(p.Value), prefix)), cutShort), Types: typesOf(p)})
	}
	return out
}

// addresses are the ADR values written as lines: street, then postal code and locality, region, country.
func addresses(c *vcard.Card) []Value {
	out := []Value{}
	for _, p := range c.PropsNamed("ADR") {
		if len(out) >= maxValues {
			break
		}
		parts, err := vcard.SplitStructured(p.Value)
		if err != nil {
			continue
		}
		get := func(i int) string {
			if i < len(parts) {
				return strings.TrimSpace(clean(strings.Join(parts[i], " ")))
			}
			return ""
		}
		var lines []string
		for _, l := range []string{get(0), get(1), get(2), strings.TrimSpace(get(5) + " " + get(3)), get(4), get(6)} {
			if l != "" {
				lines = append(lines, l)
			}
		}
		out = append(out, Value{Value: cut(strings.Join(lines, "\n"), cutShort), Types: typesOf(p)})
	}
	return out
}

func typesOf(p *vcard.Property) []string {
	out := []string{}
	for _, t := range p.ParamValues("TYPE") {
		for _, one := range strings.Split(t, ",") {
			if one = strings.ToLower(strings.TrimSpace(clean(one))); one != "" && len(out) < 5 {
				out = append(out, cut(one, 40))
			}
		}
	}
	return out
}

// displayName is FN, or N made into a name, or the first e-mail address.
func displayName(c *vcard.Card) string {
	if s := text(c, "FN", cutShort); strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	if p := c.Prop("N"); p != nil {
		if parts, err := vcard.SplitStructured(p.Value); err == nil && len(parts) >= 2 {
			if s := strings.TrimSpace(strings.Join(parts[1], " ") + " " + strings.Join(parts[0], " ")); s != "" {
				return cut(clean(s), cutShort)
			}
		}
	}
	if p := c.Prop("EMAIL"); p != nil {
		return cut(clean(vcard.UnescapeText(p.Value)), cutShort)
	}
	return ""
}

func orgOf(c *vcard.Card) string {
	p := c.Prop("ORG")
	if p == nil {
		return ""
	}
	parts, err := vcard.SplitStructured(p.Value)
	if err != nil {
		return ""
	}
	var names []string
	for _, part := range parts {
		if s := strings.TrimSpace(strings.Join(part, " ")); s != "" {
			names = append(names, s)
		}
	}
	return cut(clean(strings.Join(names, ", ")), cutShort)
}

func text(c *vcard.Card, prop string, max int) string {
	p := c.Prop(prop)
	if p == nil {
		return ""
	}
	return cut(clean(vcard.UnescapeText(p.Value)), max)
}

// lockedBook reads an address book (by its store id) and its index under the account's lock.
func (c *Contacts) lockedBook(mb store.Mailbox, bookID string) (*AddressBook, *cardIndex, error) {
	if !mb.Valid() {
		return nil, nil, errors.New("carddav: the account's ids are not valid")
	}
	defer c.st.lock(mb)()
	list, err := c.st.books(mb)
	if err != nil {
		return nil, nil, err
	}
	var book *AddressBook
	for _, b := range list.Books {
		if b.ID == bookID {
			book = b
		}
	}
	if book == nil {
		return nil, nil, ErrNotFound
	}
	idx, err := c.st.index(mb, book.ID, c.maxCards)
	if err != nil {
		return nil, nil, err
	}
	return book, idx, nil
}

func (c *Contacts) readParsed(mb store.Mailbox, bookID string, card *Card) (*vcard.Card, error) {
	defer c.st.lock(mb)()
	raw, err := c.st.readCard(mb, bookID, card, vcard.MaxCardBytes)
	if err != nil {
		return nil, err
	}
	return vcard.Parse(raw)
}

// clean drops control characters other than the line break and the tab.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}

// cut is s cut to at most max bytes at a UTF-8 boundary.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[:max]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
