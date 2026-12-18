package carddav

import (
	"container/list"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The change log of the address books (M7.8, work item #463), for JMAP's AddressBook/changes and
// ContactCard/changes (RFC 8620 section 5.2). Every write of the storage, by CardDAV or by JMAP, tells it which
// cards and address books were created, updated or destroyed, under their JMAP ids.
//
// It is kept in memory only, like the mail store's (store/changes.go). A state names the account log's epoch, a
// random value drawn when the log of the account is first used in this process, so a state from before a restart
// is never mistaken for one of now: its changes cannot be told, and a JMAP client is told so
// (cannotCalculateChanges) and reads the cards again.
//
// Bounds: maxLogRecords records an account (an older state is unknown once its records are dropped),
// maxLogRecordsAll in all and maxLogAccounts accounts; past either, the account whose log was used longest ago is
// forgotten, and its states become unknown.
const (
	maxLogRecords    = 4096
	maxLogRecordsAll = 1 << 18
	maxLogAccounts   = 1 << 16
)

// ErrStateUnknown is a state whose changes cannot be told: from before a restart, too old, of another account,
// or not a state at all.
var ErrStateUnknown = errors.New("carddav: the changes since this state cannot be told")

// The kinds of a change.
const (
	recCreated = iota + 1
	recUpdated
	recDestroyed
)

type logRecord struct {
	id   string
	seq  uint64
	kind uint8
}

// objLog is the changes of one type, cards or address books, in the order they happened.
type objLog struct {
	seq   uint64
	floor uint64 // a state below this is unknown: its records were dropped
	recs  []logRecord
}

type accountLog struct {
	epoch        string
	cards, books objLog
	at           *list.Element // in changeLog.used
}

type changeLog struct {
	mu       sync.Mutex
	accounts map[store.Mailbox]*accountLog
	used     *list.List // the accounts, the one used last at the front
	records  int
	notify   []func(store.Mailbox)
}

func newChangeLog() *changeLog {
	return &changeLog{accounts: map[store.Mailbox]*accountLog{}, used: list.New()}
}

// change is what one write did, by JMAP ids.
type change struct {
	cardsCreated, cardsUpdated, cardsDestroyed []string
	booksCreated, booksUpdated, booksDestroyed []string
}

func (c change) empty() bool {
	return len(c.cardsCreated)+len(c.cardsUpdated)+len(c.cardsDestroyed)+len(c.booksCreated)+len(c.booksUpdated)+len(c.booksDestroyed) == 0
}

// OnChange adds a function told of every change of an account's address books, after it is logged: JMAP's push
// and the extensions' change notifications each add one. It must not block. Call it before the storage is used.
func (s *Storage) OnChange(f func(store.Mailbox)) {
	s.changes.mu.Lock()
	s.changes.notify = append(s.changes.notify, f)
	s.changes.mu.Unlock()
}

// changed logs a write and tells the watcher.
func (s *Storage) changed(mb store.Mailbox, ch change) {
	if ch.empty() {
		return
	}
	l := s.changes
	l.mu.Lock()
	a := l.account(mb)
	add := func(o *objLog, ids []string, kind uint8) {
		for _, id := range ids {
			o.seq++
			o.recs = append(o.recs, logRecord{id: id, seq: o.seq, kind: kind})
			l.records++
		}
	}
	add(&a.cards, ch.cardsCreated, recCreated)
	add(&a.cards, ch.cardsUpdated, recUpdated)
	add(&a.cards, ch.cardsDestroyed, recDestroyed)
	add(&a.books, ch.booksCreated, recCreated)
	add(&a.books, ch.booksUpdated, recUpdated)
	add(&a.books, ch.booksDestroyed, recDestroyed)
	for _, o := range []*objLog{&a.cards, &a.books} {
		if n := len(o.recs) - maxLogRecords; n > 0 {
			o.floor = o.recs[n-1].seq
			o.recs = append([]logRecord(nil), o.recs[n:]...)
			l.records -= n
		}
	}
	for l.records > maxLogRecordsAll && len(l.accounts) > 1 {
		l.forgetOldest(mb)
	}
	notify := l.notify
	l.mu.Unlock()
	for _, f := range notify {
		f(mb)
	}
}

// forget drops the account's log, so every state of it is unknown from now on.
func (s *Storage) forget(mb store.Mailbox) {
	l := s.changes
	l.mu.Lock()
	l.drop(mb)
	l.mu.Unlock()
}

// drop forgets one account's log. The caller holds l.mu.
func (l *changeLog) drop(mb store.Mailbox) {
	if a, ok := l.accounts[mb]; ok {
		l.records -= len(a.cards.recs) + len(a.books.recs)
		l.used.Remove(a.at)
		delete(l.accounts, mb)
	}
}

// account is the account's log, made when it has none. The caller holds l.mu.
func (l *changeLog) account(mb store.Mailbox) *accountLog {
	if a, ok := l.accounts[mb]; ok {
		l.used.MoveToFront(a.at)
		return a
	}
	for len(l.accounts) >= maxLogAccounts {
		l.forgetOldest(mb)
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	a := &accountLog{epoch: hex.EncodeToString(b[:])}
	a.at = l.used.PushFront(mb)
	l.accounts[mb] = a
	return a
}

// forgetOldest drops the log used longest ago, never keep's.
func (l *changeLog) forgetOldest(keep store.Mailbox) {
	e := l.used.Back()
	if e != nil && e.Value.(store.Mailbox) == keep {
		e = e.Prev()
	}
	if e != nil {
		l.drop(e.Value.(store.Mailbox))
	}
}

func (a *accountLog) state(o *objLog) string { return a.epoch + "-" + strconv.FormatUint(o.seq, 10) }

// parse reads one of this epoch's states of o.
func (a *accountLog) parse(o *objLog, state string) (uint64, bool) {
	epoch, n, ok := strings.Cut(state, "-")
	if !ok || epoch != a.epoch || n == "" || len(n) > 20 {
		return 0, false
	}
	v, err := strconv.ParseUint(n, 10, 64)
	if err != nil || strconv.FormatUint(v, 10) != n || v > o.seq || v < o.floor {
		return 0, false
	}
	return v, true
}

// Changes is what changed of one type since a state (RFC 8620 section 5.2).
type Changes struct {
	NewState                    string
	HasMore                     bool
	Created, Updated, Destroyed []string
}

// since collapses o's records after the state into created, updated and destroyed ids: an id made and removed
// since is left out, one removed and made again (a card moved to another address book, or deleted and put
// again under its name) is updated. At most max ids are told; then NewState is the state after the last record
// told and HasMore is set.
func (a *accountLog) since(o *objLog, state string, max int) (Changes, error) {
	from, ok := a.parse(o, state)
	if !ok {
		return Changes{}, ErrStateUnknown
	}
	type seen struct{ first, last uint8 }
	ids := map[string]*seen{}
	var order []string
	out := Changes{Created: []string{}, Updated: []string{}, Destroyed: []string{}}
	upTo := from
	for _, r := range o.recs {
		if r.seq <= from {
			continue
		}
		if e, ok := ids[r.id]; ok {
			e.last = r.kind
		} else {
			if len(order) >= max {
				out.HasMore = true
				break
			}
			ids[r.id] = &seen{first: r.kind, last: r.kind}
			order = append(order, r.id)
		}
		upTo = r.seq
	}
	// The records after the cut, of listed ids too, are told by the next call, from NewState.
	for _, id := range order {
		e := ids[id]
		switch {
		case e.first == recCreated && e.last == recDestroyed:
		case e.first == recCreated:
			out.Created = append(out.Created, id)
		case e.last == recDestroyed:
			out.Destroyed = append(out.Destroyed, id)
		default:
			out.Updated = append(out.Updated, id)
		}
	}
	out.NewState = a.epoch + "-" + strconv.FormatUint(upTo, 10)
	return out, nil
}

// States are the account's current states of its address books and of its cards.
func (s *Storage) States(mb store.Mailbox) (books, cards string) {
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	return a.state(&a.books), a.state(&a.cards)
}

// BookChanges and CardChanges tell what changed since a state, at most max ids (max at least 1).
func (s *Storage) BookChanges(mb store.Mailbox, state string, max int) (Changes, error) {
	return s.objChanges(mb, state, max, false)
}

func (s *Storage) CardChanges(mb store.Mailbox, state string, max int) (Changes, error) {
	return s.objChanges(mb, state, max, true)
}

func (s *Storage) objChanges(mb store.Mailbox, state string, max int, cards bool) (Changes, error) {
	if max < 1 {
		return Changes{}, errors.New("carddav: max must be at least 1")
	}
	l := s.changes
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.account(mb)
	if cards {
		return a.since(&a.cards, state, max)
	}
	return a.since(&a.books, state, max)
}

// newCardID draws a card's JMAP id: "c" and 128 random bits in hex.
func newCardID() string { return "c" + newBlobID() }

// validCardID is the form of a card id: "c" and 32 lower-case hex digits.
func validCardID(id string) bool { return len(id) == 33 && id[0] == 'c' && store.ValidBlobID(id[1:]) }

// CardID is the JMAP id of a card of an address book: the one kept in its index, or for a card from before M7.8
// one made from the address book's id and the card's name, so it stays the same until the card is removed.
func CardID(book, name string, c *Card) string {
	if c != nil && c.ID != "" {
		return c.ID
	}
	sum := sha256.Sum256([]byte("mailkern card id\x00" + book + "\x00" + name))
	return "c" + hex.EncodeToString(sum[:16])
}

// dropBook removes an address book with its cards: from the list first, then its directory. The caller holds the
// account's lock. Each card and the address book are logged as destroyed.
func (s *Storage) dropBook(mb store.Mailbox, books *bookList, book *AddressBook, maxCards int) error {
	// An index that cannot be read does not keep the address book: its cards cannot be told one by one then, so
	// the account's log is forgotten and every client reads the cards again.
	var ids []string
	idx, ierr := s.index(mb, book.ID, maxCards)
	if ierr == nil {
		for name, c := range idx.Cards {
			ids = append(ids, CardID(book.ID, name, c))
		}
	}
	kept := make([]*AddressBook, 0, len(books.Books))
	for _, b := range books.Books {
		if b != book {
			kept = append(kept, b)
		}
	}
	old := books.Books
	books.Books = kept
	if err := s.writeBooks(mb, books); err != nil {
		books.Books = old
		return err
	}
	if ierr != nil {
		s.log.Warn("carddav: a removed address book's index could not be read; the account's changes start again", "tenant", mb.Tenant, "mailbox", mb.ID, "err", ierr)
		s.forget(mb)
	}
	s.changed(mb, change{cardsDestroyed: ids, booksDestroyed: []string{book.ID}})
	if err := s.removeBook(mb, book.ID); err != nil {
		s.log.Warn("carddav: a removed address book's files are left", "tenant", mb.Tenant, "mailbox", mb.ID, "err", err)
	}
	return nil
}
