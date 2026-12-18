// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"errors"
	"os"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Importing a contacts file (M8.6, work item #471): the cards package pimimport cut from it, stored in one
// address book at once. Each card gets the checks a contacts program's PUT gets (checkCard: one vCard 3.0 or 4.0
// that vcard.Validate accepts, with a UID; the size, card and account limits), but they are written under one lock
// with one write of the address book's index.
//
//   - A card whose UID the address book has already is left as it is (ImportExisting), or with replace written
//     over (ImportReplaced; ImportUnchanged when it is the same bytes). A second import of the same file therefore
//     adds nothing. RFC 6352 keeps a UID once per address book, so the same card may be in two address books.
//   - Everything is written or nothing is: a write that fails removes the files it wrote and leaves the index as it
//     was.

// The outcomes of one imported card.
const (
	ImportCreated   = "created"
	ImportReplaced  = "replaced"
	ImportUnchanged = "unchanged"
	ImportExisting  = "existing" // its UID is in the address book already, and replace was not asked for
	ImportInvalid   = "invalid"  // not a card an address book keeps
	ImportTooLarge  = "too_large"
	ImportFull      = "full" // the address book has as many cards as it may, or the account is full
)

// ImportResult is the outcome of one card, and its JMAP id when it was stored or left as it was.
type ImportResult struct {
	Outcome string
	Card    string
}

// MaxImportCards is the most cards one Import takes.
const MaxImportCards = 20_000

// ErrImportTooLarge is an import of more than MaxImportCards cards.
var ErrImportTooLarge = errors.New("carddav: more cards than one import takes")

// importWriters is how many files an import writes at once: each is fsynced, and the waits overlap.
const importWriters = 16

// importIndexFault, set by a test only, fails the write of the index after the files are written.
var importIndexFault func() error

// Import stores cards in the address book bookID, "" for the account's first (its default; an account that never
// had one gets it). It returns the address book's store id and one result per card, in their order. A storage
// error stores nothing.
func (d *Direct) Import(mb store.Mailbox, bookID string, cards [][]byte, replace bool) (string, []ImportResult, error) {
	if !mb.Valid() {
		return "", nil, errors.New("carddav: the account's ids are not valid")
	}
	if len(cards) > MaxImportCards {
		return "", nil, ErrImportTooLarge
	}
	type checked struct{ uid, version string }
	results := make([]ImportResult, len(cards))
	prep := make([]*checked, len(cards))
	for i, data := range cards {
		if len(data) > d.cfg.MaxResourceSize {
			results[i].Outcome = ImportTooLarge
			continue
		}
		uid, version, err := checkCard(data)
		if err != nil {
			results[i].Outcome = ImportInvalid
			continue
		}
		prep[i] = &checked{uid: uid, version: version}
	}

	defer d.st.lock(mb)()
	list, err := d.st.books(mb)
	if err != nil {
		return "", nil, err
	}
	var book *AddressBook
	for i, b := range list.Books {
		if bookID == "" && i == 0 || b.ID == bookID {
			book = b
			break
		}
	}
	if book == nil {
		return "", nil, ErrNotFound
	}
	idx, err := d.st.index(mb, book.ID, d.cfg.MaxCards)
	if err != nil {
		return "", nil, err
	}
	here := map[string]string{} // UID: the card's name in the address book
	for name, c := range idx.Cards {
		here[c.UID] = name
	}
	used, err := d.st.usage(mb, list, d.cfg.MaxCards)
	if err != nil {
		return "", nil, err
	}

	type stored struct {
		name     string
		old, obj *Card
		path     string
		data     []byte
	}
	var written []stored
	now := d.st.now().Unix()
	for i, data := range cards {
		p := prep[i]
		if p == nil {
			continue
		}
		name, exists := here[p.uid]
		var old *Card
		if exists {
			old = idx.Cards[name]
			switch {
			case !replace:
				results[i] = ImportResult{Outcome: ImportExisting, Card: CardID(book.ID, name, old)}
				continue
			case old.ETag == etagOf(data):
				results[i] = ImportResult{Outcome: ImportUnchanged, Card: CardID(book.ID, name, old)}
				continue
			}
		} else {
			if len(idx.Cards) >= d.cfg.MaxCards {
				results[i].Outcome = ImportFull
				continue
			}
			for name == "" || idx.Cards[name] != nil {
				name = newStoreID() + ".vcf"
			}
		}
		grow := int64(len(data))
		if old != nil {
			grow -= old.Size
		}
		if used+grow > d.cfg.MaxAccountBytes {
			results[i].Outcome = ImportFull
			continue
		}
		id := newCardID()
		if old != nil {
			id = CardID(book.ID, name, old)
		}
		c := &Card{ID: id, Blob: newBlobID(), ETag: etagOf(data), UID: p.uid, Version: p.version, Size: int64(len(data)), Modified: now}
		path, err := d.st.blobPath(mb, book.ID, c.Blob)
		if err != nil {
			return "", nil, err
		}
		written = append(written, stored{name: name, old: old, obj: c, path: path, data: data})
		idx.Cards[name] = c
		here[p.uid] = name
		used += grow
		results[i] = ImportResult{Outcome: ImportCreated, Card: id}
		if old != nil {
			results[i].Outcome = ImportReplaced
		}
	}
	if len(written) == 0 {
		return book.ID, results, nil
	}
	err = writeAll(len(written), func(i int) error { return d.st.writeFile(written[i].path, written[i].data, false) })
	var dir string
	if err == nil {
		dir, err = d.st.bookDir(mb, book.ID)
	}
	if err == nil {
		err = syncDir(dir)
	}
	if err == nil && importIndexFault != nil {
		err = importIndexFault()
	}
	if err == nil {
		idx.Seq++
		err = d.st.writeIndex(mb, book.ID, idx)
	}
	if err != nil {
		for _, w := range written {
			_ = os.Remove(w.path)
		}
		return "", nil, err
	}
	var ch change
	for _, w := range written {
		if w.old != nil {
			if op, err := d.st.blobPath(mb, book.ID, w.old.Blob); err == nil {
				_ = os.Remove(op)
			}
			ch.cardsUpdated = append(ch.cardsUpdated, w.obj.ID)
		} else {
			ch.cardsCreated = append(ch.cardsCreated, w.obj.ID)
		}
	}
	d.st.changed(mb, ch)
	return book.ID, results, nil
}

// ImportBook makes the address book an import goes into, named name ("Imported" when empty).
func (d *Direct) ImportBook(mb store.Mailbox, name string) (BookEntry, error) {
	if name == "" {
		name = "Imported"
	}
	return d.CreateBook(mb, BookProps{DisplayName: &name})
}

// writeAll calls write for 0 to n-1 from importWriters goroutines and returns the first error; after one, the
// rest are not started.
func writeAll(n int, write func(int) error) error {
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
	)
	next := make(chan int)
	for range min(importWriters, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := write(i); err != nil {
					mu.Lock()
					if first == nil {
						first = err
					}
					mu.Unlock()
				}
			}
		}()
	}
	for i := range n {
		mu.Lock()
		failed := first != nil
		mu.Unlock()
		if failed {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return first
}
