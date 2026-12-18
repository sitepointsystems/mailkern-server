package carddav

import (
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Direct gives the address books to a protocol other than CardDAV: JMAP for contacts (M7.8, work item #463). It
// works on the same storage, under the same account lock and with the same limits and checks as a CardDAV
// request, so a card made over JMAP is one a CardDAV client reads, and the other way round. Every write is told
// to the change log (changes.go).
type Direct struct {
	st  *Storage
	cfg Config
}

// The refusals of Direct's writes.
var (
	ErrBookHasContents = errors.New("carddav: the address book holds cards")
	ErrTooManyBooks    = errors.New("carddav: the account has as many address books as it may")
	ErrTooManyCards    = errors.New("carddav: the address book has as many cards as it may")
	ErrOverQuota       = errors.New("carddav: the account's address books are full")
	ErrTooLarge        = errors.New("carddav: the card is larger than an address object resource may be")
	ErrInvalidCard     = errors.New("carddav: not a card an address book keeps")
	ErrBadProperty     = errors.New("carddav: an address book's name or description is not valid")
)

// UIDConflict is a card whose UID another card of the address book has (RFC 6352 no-uid-conflict).
type UIDConflict struct{ Other string } // the other card's JMAP id

func (u *UIDConflict) Error() string { return "carddav: another card of the address book has this UID" }

// NewDirect works on st with the limits of cfg (those of the CardDAV server).
func NewDirect(st *Storage, cfg Config) (*Direct, error) {
	if st == nil {
		return nil, errors.New("carddav: the storage is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Direct{st: st, cfg: cfg}, nil
}

// Storage is the storage Direct works on.
func (d *Direct) Storage() *Storage { return d.st }

// Limits are the limits Direct keeps.
func (d *Direct) Limits() Config { return d.cfg }

// BookEntry is one address book of a snapshot.
type BookEntry struct {
	ID          string // the store id
	Name        string // the CardDAV URL segment
	DisplayName string
	Description string
	SortOrder   uint32
	Subscribed  bool
	Default     bool // the first address book of the list, where a new card goes when no other is named
	Created     int64
}

// CardEntry is one card of a snapshot.
type CardEntry struct {
	ID       string // the JMAP id
	Book     string // the address book's store id
	Name     string // the CardDAV resource name
	ETag     string
	UID      string
	Version  string
	Size     int64
	Modified int64
	blob     string
}

// BlobRef is the reference to the card's file that Read needs, for a copy of the entry outside this package (the
// extension API's CardEntry.Ref, #1427 S3); WithBlobRef gives the entry back with it.
func (e CardEntry) BlobRef() string { return e.blob }

// WithBlobRef is e with the reference to its file, as BlobRef gave it.
func (e CardEntry) WithBlobRef(ref string) CardEntry {
	e.blob = ref
	return e
}

// Snapshot is an account's address books and cards at one moment, with the states of that moment.
type Snapshot struct {
	Books     []BookEntry
	Cards     []CardEntry // ordered by ID
	BookState string
	CardState string
}

// Book is the address book with the store id, or nil.
func (s *Snapshot) Book(id string) *BookEntry {
	for i := range s.Books {
		if s.Books[i].ID == id {
			return &s.Books[i]
		}
	}
	return nil
}

// Card is the card with the JMAP id, or nil.
func (s *Snapshot) Card(id string) *CardEntry {
	i, ok := slices.BinarySearchFunc(s.Cards, id, func(c CardEntry, id string) int { return strings.Compare(c.ID, id) })
	if !ok {
		return nil
	}
	return &s.Cards[i]
}

// Snapshot reads the account's address books and cards. An account that never had one gets its first, as a
// contacts program would.
func (d *Direct) Snapshot(mb store.Mailbox) (*Snapshot, error) {
	if !mb.Valid() {
		return nil, errors.New("carddav: the account's ids are not valid")
	}
	defer d.st.lock(mb)()
	return d.snapshot(mb)
}

// snapshot is Snapshot under the lock.
func (d *Direct) snapshot(mb store.Mailbox) (*Snapshot, error) {
	list, err := d.st.books(mb)
	if err != nil {
		return nil, err
	}
	out := &Snapshot{}
	seen := map[string]bool{}
	for i, b := range list.Books {
		out.Books = append(out.Books, entryOf(b, i == 0))
		idx, err := d.st.index(mb, b.ID, d.cfg.MaxCards)
		if err != nil {
			return nil, err
		}
		for _, name := range idx.sortedNames() {
			c := idx.Cards[name]
			id := CardID(b.ID, name, c)
			if seen[id] {
				// a move cut short by a crash leaves the card in both address books; the first is the one shown
				continue
			}
			seen[id] = true
			out.Cards = append(out.Cards, CardEntry{ID: id, Book: b.ID, Name: name, ETag: c.ETag, UID: c.UID, Version: c.Version, Size: c.Size, Modified: c.Modified, blob: c.Blob})
		}
	}
	slices.SortFunc(out.Cards, func(a, b CardEntry) int { return strings.Compare(a.ID, b.ID) })
	out.BookState, out.CardState = d.st.States(mb)
	return out, nil
}

func entryOf(b *AddressBook, first bool) BookEntry {
	return BookEntry{ID: b.ID, Name: b.Name, DisplayName: b.DisplayName, Description: b.Description, SortOrder: b.SortOrder, Subscribed: !b.Unsubscribed, Default: first, Created: b.Created}
}

// Read reads a card of a snapshot. A card replaced or removed since is ErrNotFound.
func (d *Direct) Read(mb store.Mailbox, e *CardEntry) ([]byte, error) {
	defer d.st.lock(mb)()
	data, err := d.read(mb, e)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return data, err
}

func (d *Direct) read(mb store.Mailbox, e *CardEntry) ([]byte, error) {
	p, err := d.st.blobPath(mb, e.Book, e.blob)
	if err != nil {
		return nil, err
	}
	return d.st.readFile(p, int64(d.cfg.MaxResourceSize))
}

// BookProps are an address book's properties a JMAP client sets; nil leaves one as it is.
type BookProps struct {
	DisplayName *string
	Description *string
	SortOrder   *uint32
	Subscribed  *bool
}

func (p BookProps) apply(b *AddressBook) error {
	if p.DisplayName != nil {
		if len(*p.DisplayName) > maxDisplayName || hasControl(*p.DisplayName) {
			return ErrBadProperty
		}
		b.DisplayName = *p.DisplayName
	}
	if p.Description != nil {
		if len(*p.Description) > maxDescription || hasControl(strings.NewReplacer("\n", "", "\t", "").Replace(*p.Description)) {
			return ErrBadProperty
		}
		b.Description = *p.Description
	}
	if p.SortOrder != nil {
		b.SortOrder = *p.SortOrder
	}
	if p.Subscribed != nil {
		b.Unsubscribed = !*p.Subscribed
	}
	return nil
}

// CreateBook makes an address book. Its CardDAV URL segment is its store id.
func (d *Direct) CreateBook(mb store.Mailbox, p BookProps) (BookEntry, error) {
	defer d.st.lock(mb)()
	list, err := d.st.books(mb)
	if err != nil {
		return BookEntry{}, err
	}
	if len(list.Books) >= d.cfg.MaxAddressBooks {
		return BookEntry{}, ErrTooManyBooks
	}
	id := newStoreID()
	b := &AddressBook{ID: id, Name: id, Created: d.st.now().Unix()}
	if err := p.apply(b); err != nil {
		return BookEntry{}, err
	}
	list.Books = append(list.Books, b)
	if err := d.st.writeBooks(mb, list); err != nil {
		return BookEntry{}, err
	}
	d.st.changed(mb, change{booksCreated: []string{id}})
	return entryOf(b, len(list.Books) == 1), nil
}

// UpdateBook changes an address book's properties.
func (d *Direct) UpdateBook(mb store.Mailbox, id string, p BookProps) error {
	defer d.st.lock(mb)()
	list, err := d.st.books(mb)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list.Books, func(b *AddressBook) bool { return b.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	next := *list.Books[i]
	if err := p.apply(&next); err != nil {
		return err
	}
	if next == *list.Books[i] {
		return nil
	}
	old := list.Books[i]
	list.Books[i] = &next
	if err := d.st.writeBooks(mb, list); err != nil {
		list.Books[i] = old
		return err
	}
	d.st.changed(mb, change{booksUpdated: []string{id}})
	return nil
}

// SetDefaultBook makes an address book the default: it moves to the front of the list.
func (d *Direct) SetDefaultBook(mb store.Mailbox, id string) error {
	defer d.st.lock(mb)()
	list, err := d.st.books(mb)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list.Books, func(b *AddressBook) bool { return b.ID == id })
	switch {
	case i < 0:
		return ErrNotFound
	case i == 0:
		return nil
	}
	was := list.Books[0].ID
	b := list.Books[i]
	list.Books = slices.Insert(slices.Delete(list.Books, i, i+1), 0, b)
	if err := d.st.writeBooks(mb, list); err != nil {
		return err
	}
	d.st.changed(mb, change{booksUpdated: []string{id, was}})
	return nil
}

// DestroyBook removes an address book. One that holds cards is ErrBookHasContents unless removeContents.
func (d *Direct) DestroyBook(mb store.Mailbox, id string, removeContents bool) error {
	defer d.st.lock(mb)()
	list, err := d.st.books(mb)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list.Books, func(b *AddressBook) bool { return b.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	if !removeContents {
		idx, err := d.st.index(mb, id, d.cfg.MaxCards)
		if err != nil {
			return err
		}
		if len(idx.Cards) > 0 {
			return ErrBookHasContents
		}
	}
	if err := d.st.dropBook(mb, list, list.Books[i], d.cfg.MaxCards); err != nil {
		return err
	}
	if i == 0 && len(list.Books) > 0 {
		d.st.changed(mb, change{booksUpdated: []string{list.Books[0].ID}}) // the next is the default now
	}
	return nil
}

// CreateCard stores a new card in an address book, under a name of its own ("<uuid>.vcf").
func (d *Direct) CreateCard(mb store.Mailbox, book string, data []byte) (CardEntry, error) {
	defer d.st.lock(mb)()
	return d.put(mb, book, "", "", data, nil)
}

// UpdateCard replaces a card. edit gets the card as it is stored and its entry, under the account's lock so
// nothing changes it meanwhile, and gives the new card and the address book it is to be in (its own, or another
// to move it there).
func (d *Direct) UpdateCard(mb store.Mailbox, id string, edit func(old []byte, e *CardEntry) (data []byte, book string, err error)) (CardEntry, error) {
	defer d.st.lock(mb)()
	snap, err := d.snapshot(mb)
	if err != nil {
		return CardEntry{}, err
	}
	e := snap.Card(id)
	if e == nil {
		return CardEntry{}, ErrNotFound
	}
	old, err := d.read(mb, e)
	if err != nil {
		return CardEntry{}, err
	}
	data, book, err := edit(old, e)
	if err != nil {
		return CardEntry{}, err
	}
	if book == e.Book {
		return d.put(mb, book, e.Name, id, data, e)
	}
	// A move: the card is written into the other address book first, under the same id, then taken out of its
	// own; a crash between the two leaves it in both, and the snapshot shows the first (never neither).
	moved, err := d.put(mb, book, "", id, data, e)
	if err != nil {
		return CardEntry{}, err
	}
	idx, err := d.st.index(mb, e.Book, d.cfg.MaxCards)
	if err == nil {
		err = d.st.removeCard(mb, e.Book, idx, e.Name)
	}
	if err != nil {
		d.st.log.Warn("carddav: a moved card is left in its old address book too", "tenant", mb.Tenant, "mailbox", mb.ID, "err", err)
	}
	return moved, nil
}

// DestroyCard removes a card.
func (d *Direct) DestroyCard(mb store.Mailbox, id string) error {
	defer d.st.lock(mb)()
	snap, err := d.snapshot(mb)
	if err != nil {
		return err
	}
	e := snap.Card(id)
	if e == nil {
		return ErrNotFound
	}
	idx, err := d.st.index(mb, e.Book, d.cfg.MaxCards)
	if err != nil {
		return err
	}
	if err := d.st.removeCard(mb, e.Book, idx, e.Name); err != nil {
		return err
	}
	d.st.changed(mb, change{cardsDestroyed: []string{id}})
	return nil
}

// put checks and stores a card in book under the lock: by the rules of a CardDAV PUT (checkCard, no UID conflict,
// the counts and sizes). name "" draws a new one; id "" draws a new id. old is the card it replaces or moves, whose
// size does not count.
func (d *Direct) put(mb store.Mailbox, book, name, id string, data []byte, old *CardEntry) (CardEntry, error) {
	if len(data) > d.cfg.MaxResourceSize {
		return CardEntry{}, ErrTooLarge
	}
	uid, version, err := checkCard(data)
	if err != nil {
		return CardEntry{}, errors.Join(ErrInvalidCard, err)
	}
	list, err := d.st.books(mb)
	if err != nil {
		return CardEntry{}, err
	}
	var b *AddressBook
	for _, x := range list.Books {
		if x.ID == book {
			b = x
		}
	}
	if b == nil {
		return CardEntry{}, ErrNotFound
	}
	idx, err := d.st.index(mb, b.ID, d.cfg.MaxCards)
	if err != nil {
		return CardEntry{}, err
	}
	for n, c := range idx.Cards {
		if c.UID == uid && n != name {
			return CardEntry{}, &UIDConflict{Other: CardID(b.ID, n, c)}
		}
	}
	if name == "" {
		if len(idx.Cards) >= d.cfg.MaxCards {
			return CardEntry{}, ErrTooManyCards
		}
		for name == "" || idx.Cards[name] != nil {
			name = newStoreID() + ".vcf"
		}
	}
	used, err := d.st.usage(mb, list, d.cfg.MaxCards)
	if err != nil {
		return CardEntry{}, err
	}
	if old != nil {
		used -= old.Size
	}
	if used+int64(len(data)) > d.cfg.MaxAccountBytes {
		return CardEntry{}, ErrOverQuota
	}
	if id == "" && old == nil {
		id = newCardID()
	}
	c, err := d.st.storeCard(mb, b.ID, idx, name, data, uid, version, id)
	if err != nil {
		return CardEntry{}, err
	}
	id = CardID(b.ID, name, c)
	if old == nil {
		d.st.changed(mb, change{cardsCreated: []string{id}})
	} else {
		d.st.changed(mb, change{cardsUpdated: []string{id}})
	}
	return CardEntry{ID: id, Book: b.ID, Name: name, ETag: c.ETag, UID: c.UID, Version: c.Version, Size: c.Size, Modified: c.Modified, blob: c.Blob}, nil
}
