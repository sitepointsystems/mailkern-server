// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The contacts of an import (#1147 S1): a source that holds contacts as well as mail (Microsoft 365) hands each of
// its contact folders over as one vCard a contact, and the engine puts them, after the mail, into the mailbox's
// address books, each folder into the address book of its name (made when there is none). Like the mail it is read
// only at the source, restart-safe and caught up by the source's delta: a contact the source changed replaces the
// card it made before, one it did not change is not written again, and nothing the source deleted is deleted here.
// A contact the source cannot convert, or that is too large for an address book, is left out and counted.

// Contact is one contact at the source, as its folder's listing gives it.
type Contact struct {
	// ID is the source's id of the contact, which must not change while the contact lives there.
	ID string
	// Card is the contact as one vCard, with a UID of its own that stays the same for the contact; nil when the
	// source could not convert it.
	Card []byte
	// Version names the source's version of a contact it could not convert, so a changed one is tried again.
	Version string
}

// ContactFolder is one contact folder at the source.
type ContactFolder struct {
	// ID is the source's id of the folder; Name the name of the address book it goes into.
	ID, Name string
}

// ContactPage is one part of a contact folder's listing.
type ContactPage struct {
	Contacts []Contact
	// Next and Done are a Page's.
	Next string
	Done bool
}

// ContactSource is a Source that holds contacts too.
type ContactSource interface {
	// ContactFolders lists the source's contact folders, at most MaxContactFolders.
	ContactFolders(ctx context.Context) ([]ContactFolder, error)
	// Contacts lists a folder's contacts from cursor on ("" from the start), then what changed since.
	Contacts(ctx context.Context, folder ContactFolder, cursor string) (ContactPage, error)
}

// MaxContactFolders is the most contact folders an import reads; a mailbox holds at most this many address books.
const MaxContactFolders = 50

// AddressBook is one address book of a mailbox.
type AddressBook struct{ ID, Name string }

// The outcomes of one card an AddressBooks stores.
const (
	CardStored   = "stored"    // made, replaced, or the same as it was
	CardInvalid  = "invalid"   // not a card an address book keeps
	CardTooLarge = "too_large" // larger than a card may be
	CardFull     = "full"      // the address book or the account is full
)

// ErrNoAddressBook is an address book that is not there (any more).
var ErrNoAddressBook = errors.New("migrate: no such address book")

// AddressBooks are the mailbox's address books, where an import puts the contacts (package addressbooks, over
// carddav.Direct).
type AddressBooks interface {
	AddressBooks(mb store.Mailbox) ([]AddressBook, error)
	CreateAddressBook(mb store.Mailbox, name string) (string, error)
	// PutCards stores cards in an address book, each replacing the card of its UID: one outcome a card, in order.
	// A book that is not there is ErrNoAddressBook.
	PutCards(mb store.Mailbox, book string, cards [][]byte) ([]string, error)
}

// ContactCounts are the counts of an import's contacts, from its ledger: Imported in the address books, LeftOut
// not, because the source could not convert them or they are too large.
type ContactCounts struct {
	Imported, LeftOut int64
}

// SetAddressBooks gives the engine the address books a job with Contacts puts its contacts in. It is set before the
// first run; without it such a job counts an error and leaves the contacts for a later run.
func (e *Engine) SetAddressBooks(b AddressBooks) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.books = b
}

func (e *Engine) addressBooks() AddressBooks {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.books
}

// SetAddressBooks is the engine's.
func (r *Runner) SetAddressBooks(b AddressBooks) { r.engine.SetAddressBooks(b) }

// contacts imports the source's contacts, after the mail. Its errors are those of folder: a source that cannot be
// read stops the run, an address book that cannot take a card is counted and tried again by the next run.
func (r *run) contacts(ctx context.Context) error {
	src, ok := r.job.Source.(ContactSource)
	if !ok {
		r.fail("the source holds no contacts", nil)
		return nil
	}
	books := r.e.addressBooks()
	if books == nil {
		r.fail("the address books cannot be used now", nil)
		return nil
	}
	if r.cled == nil {
		led, err := openContactLedger(r.e.store, r.job.Mailbox, r.job.Origin)
		if err != nil {
			return err
		}
		r.cled = led
	}
	folders, err := src.ContactFolders(ctx)
	if err != nil {
		return fmt.Errorf("migrate: the contact folders: %w", err)
	}
	if len(folders) > MaxContactFolders {
		folders = folders[:MaxContactFolders]
		r.p.LastError = "the source has more contact folders than a mailbox holds address books"
	}
	for _, f := range folders {
		if f.ID == "" || len(f.ID) > MaxSourceID {
			continue
		}
		if err := r.contactFolder(ctx, src, books, f); err != nil {
			return err
		}
		if !r.report(ctx) {
			return errStop
		}
	}
	return nil
}

// contactFolder reads one contact folder's listing from its cursor into its address book.
func (r *run) contactFolder(ctx context.Context, src ContactSource, books AddressBooks, f ContactFolder) error {
	mb := r.job.Mailbox
	book, err := r.placeContacts(books, f, false)
	if err != nil {
		r.fail("an address book could not be made", err)
		return nil
	}
	cursor := r.cled.cursorOf(f.ID)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := src.Contacts(ctx, f, cursor)
		if err != nil {
			return fmt.Errorf("migrate: a contact folder's listing: %w", err)
		}
		if len(page.Next) > MaxCursor {
			r.fail("the source's listing went wrong", errors.New("a cursor longer than allowed"))
			return nil
		}
		var (
			cards [][]byte
			keys  []string
			sums  []string
		)
		for _, c := range page.Contacts {
			if c.ID == "" || len(c.ID) > MaxSourceID {
				r.fail("the source listed a contact without a usable id", nil)
				continue
			}
			key := contactKey(mb, r.job.Origin, c.ID)
			sum := contactSum(c)
			if r.cled.has(key, sum) {
				continue // the same as the last run brought it
			}
			if c.Card == nil {
				r.p.LastError = "a contact could not be converted"
				if err := r.cled.leftOut(key, sum); err != nil {
					return err
				}
				continue
			}
			cards, keys, sums = append(cards, c.Card), append(keys, key), append(sums, sum)
		}
		clean := true
		if len(cards) > 0 {
			outcomes, err := books.PutCards(mb, book, cards)
			if errors.Is(err, ErrNoAddressBook) { // removed meanwhile: made again
				if book, err = r.placeContacts(books, f, true); err == nil {
					outcomes, err = books.PutCards(mb, book, cards)
				}
			}
			if err != nil || len(outcomes) != len(cards) {
				r.fail("contacts could not be written", err)
				return nil
			}
			for i, o := range outcomes {
				switch o {
				case CardStored:
					err = r.cled.stored(keys[i], sums[i])
				case CardInvalid, CardTooLarge:
					r.p.LastError = "a contact is not a card an address book keeps"
					if o == CardTooLarge {
						r.p.LastError = "a contact is larger than an address book takes"
					}
					err = r.cled.leftOut(keys[i], sums[i])
				default:
					r.fail("an address book is full", nil)
					clean = false
				}
				if err != nil {
					return err
				}
			}
		}
		if !clean {
			return nil
		}
		if page.Next != "" {
			if err := r.cled.readTo(f.ID, page.Next); err != nil {
				return err
			}
		}
		if page.Done {
			return nil
		}
		if page.Next == "" || page.Next == cursor {
			r.fail("the source's listing went wrong", errors.New("a listing that does not move on"))
			return nil
		}
		cursor = page.Next
	}
}

// placeContacts is the address book a contact folder goes into: the one an earlier run put it in, while it is there;
// else the address book of the folder's name, made when the mailbox has none. again looks past the one in the
// ledger, which is gone.
func (r *run) placeContacts(books AddressBooks, f ContactFolder, again bool) (string, error) {
	mb := r.job.Mailbox
	list, err := books.AddressBooks(mb)
	if err != nil {
		return "", err
	}
	if id := r.cled.bookOf(f.ID); id != "" && !again {
		for _, b := range list {
			if b.ID == id {
				return id, nil
			}
		}
	}
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = "Contacts"
	}
	id := ""
	for _, b := range list {
		if strings.EqualFold(strings.TrimSpace(b.Name), name) {
			id = b.ID
			break
		}
	}
	if id == "" {
		if id, err = books.CreateAddressBook(mb, name); err != nil {
			return "", err
		}
	}
	return id, r.cled.place(f.ID, id)
}

// contactKey is a contact's key in the ledger: the source's id does not go in it.
func contactKey(mb store.Mailbox, origin, id string) string {
	return blobID(mb, origin, "contact\x00"+id)
}

// contactSum tells one version of a contact from another: its card, or the source's version of one it could not
// convert.
func contactSum(c Contact) string {
	h := sha256.New()
	if c.Card != nil {
		h.Write([]byte("card\x00"))
		h.Write(c.Card)
	} else {
		h.Write([]byte("unconverted\x00" + c.Version))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// The contacts' ledger: one per mailbox and origin, beside the mail's, in its own lines.
//
//	{"b":"<folder id>","i":"<address book id>"}  a contact folder goes into this address book
//	{"c":"<folder id>","v":"<cursor>"}           a contact folder's listing is read up to the cursor
//	{"m":"<contact>","h":"<sum>"}                a contact is in its address book as this version
//	{"x":"<contact>","h":"<sum>"}                this version of a contact is left out
//
// A contact is contactKey, a sum contactSum. The last line of a contact is the one that counts.
type contactEntry struct {
	B string `json:"b,omitempty"`
	I string `json:"i,omitempty"`
	C string `json:"c,omitempty"`
	V string `json:"v,omitempty"`
	M string `json:"m,omitempty"`
	X string `json:"x,omitempty"`
	H string `json:"h,omitempty"`
}

type contactLedger struct {
	st  *store.Store
	mb  store.Mailbox
	key string

	mu     sync.Mutex
	book   map[string]string // folder: address book
	cursor map[string]string
	sum    map[string]string // contact: the version last stored or left out
	left   map[string]bool   // contact: left out
	nLeft  int64
}

func contactLedgerKey(mb store.Mailbox, origin string) string {
	return ledgerKey(mb, origin+"\x00contacts")
}

func openContactLedger(st *store.Store, mb store.Mailbox, origin string) (*contactLedger, error) {
	l := &contactLedger{st: st, mb: mb, key: contactLedgerKey(mb, origin),
		book: map[string]string{}, cursor: map[string]string{}, sum: map[string]string{}, left: map[string]bool{}}
	data, err := st.ReadImportLog(mb, l.key)
	if err != nil {
		return nil, err
	}
	for n := 1; len(data) > 0; n++ {
		line, rest, whole := bytes.Cut(data, []byte("\n"))
		data = rest
		if !whole {
			break // torn by a crash
		}
		var e contactEntry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil || dec.More() || !l.apply(e) {
			return nil, fmt.Errorf("%w: the contacts' line %d", ErrLedgerDamaged, n)
		}
	}
	return l, nil
}

func (l *contactLedger) apply(e contactEntry) bool {
	switch {
	case e.B != "" && e.I != "" && e.C == "" && e.V == "" && e.M == "" && e.X == "" && e.H == "":
		if len(e.B) > MaxSourceID || len(e.I) > MaxSourceID {
			return false
		}
		l.book[e.B] = e.I
	case e.C != "" && e.B == "" && e.I == "" && e.M == "" && e.X == "" && e.H == "":
		if len(e.C) > MaxSourceID || len(e.V) > MaxCursor {
			return false
		}
		l.cursor[e.C] = e.V
	case (e.M != "") != (e.X != "") && e.B == "" && e.I == "" && e.C == "" && e.V == "":
		key := e.M + e.X
		if !store.ValidBlobID(key) || len(e.H) != 32 || !store.ValidBlobID(e.H) {
			return false
		}
		if l.left[key] {
			l.nLeft--
		}
		l.sum[key], l.left[key] = e.H, e.X != ""
		if e.X != "" {
			l.nLeft++
		}
	default:
		return false
	}
	return true
}

func (l *contactLedger) write(e contactEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.st.AppendImportLog(l.mb, l.key, append(line, '\n')); err != nil {
		return err
	}
	l.apply(e)
	return nil
}

func (l *contactLedger) has(key, sum string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sum[key] == sum
}

func (l *contactLedger) stored(key, sum string) error  { return l.write(contactEntry{M: key, H: sum}) }
func (l *contactLedger) leftOut(key, sum string) error { return l.write(contactEntry{X: key, H: sum}) }

func (l *contactLedger) place(folder, book string) error {
	if l.bookOf(folder) == book {
		return nil
	}
	return l.write(contactEntry{B: folder, I: book})
}

func (l *contactLedger) readTo(folder, cursor string) error {
	if l.cursorOf(folder) == cursor {
		return nil
	}
	return l.write(contactEntry{C: folder, V: cursor})
}

func (l *contactLedger) bookOf(folder string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.book[folder]
}

func (l *contactLedger) cursorOf(folder string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cursor[folder]
}

func (l *contactLedger) counts() ContactCounts {
	l.mu.Lock()
	defer l.mu.Unlock()
	return ContactCounts{Imported: int64(len(l.sum)) - l.nLeft, LeftOut: l.nLeft}
}
