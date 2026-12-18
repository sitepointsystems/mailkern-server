// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// contactSource is a mailbox with contacts: its contact folders, their contacts in pages of two, an index as the
// cursor. A changed contact is appended again, so a catch-up from the end sees it.
type contactSource struct {
	*fakeSource
	cmu      sync.Mutex
	cfolders []ContactFolder
	contacts map[string][]Contact
	listed   int
	failList bool
}

func newContactSource() *contactSource {
	s := &contactSource{fakeSource: newFake(), contacts: map[string][]Contact{}}
	s.folder("AAMk-inbox", "", "Inbox", KindInbox)
	s.add("AAMk-inbox", Message{ID: "in-1"})
	s.cfolders = []ContactFolder{{ID: "AAMk-contacts", Name: "Contacts"}, {ID: "AAMk-friends", Name: "Friends"}}
	s.card("AAMk-contacts", "c-1", "Ada Example", "")
	s.card("AAMk-contacts", "c-2", "Ben Example", "")
	s.contacts["AAMk-contacts"] = append(s.contacts["AAMk-contacts"], Contact{ID: "c-3", Version: "v1"}) // not converted
	s.card("AAMk-friends", "c-4", "Cleo Example", "")
	return s
}

func vcf(id, name, note string) []byte {
	c := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:urn:uuid:" + id + "\r\nFN:" + name + "\r\n"
	if note != "" {
		c += "NOTE:" + note + "\r\n"
	}
	return []byte(c + "END:VCARD\r\n")
}

func (s *contactSource) card(folder, id, name, note string) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	s.contacts[folder] = append(s.contacts[folder], Contact{ID: id, Card: vcf(id, name, note)})
}

func (s *contactSource) ContactFolders(context.Context) ([]ContactFolder, error) {
	return slices.Clone(s.cfolders), nil
}

func (s *contactSource) Contacts(_ context.Context, f ContactFolder, cursor string) (ContactPage, error) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	s.listed++
	if s.failList {
		return ContactPage{}, errors.New("the source cannot be reached")
	}
	at, _ := strconv.Atoi(cursor)
	all := s.contacts[f.ID]
	end := min(at+2, len(all))
	return ContactPage{Contacts: slices.Clone(all[at:end]), Next: strconv.Itoa(end), Done: end == len(all)}, nil
}

// countingBooks counts the cards put, and answers full while full is set.
type countingBooks struct {
	inner AddressBooks
	mu    sync.Mutex
	puts  int
	full  bool
}

func (b *countingBooks) PutCards(mb store.Mailbox, book string, cards [][]byte) ([]string, error) {
	b.mu.Lock()
	b.puts += len(cards)
	full := b.full
	b.mu.Unlock()
	if full {
		out := make([]string, len(cards))
		for i := range out {
			out[i] = CardFull
		}
		return out, nil
	}
	return b.inner.PutCards(mb, book, cards)
}

func (b *countingBooks) AddressBooks(mb store.Mailbox) ([]AddressBook, error) {
	return b.inner.AddressBooks(mb)
}

func (b *countingBooks) CreateAddressBook(mb store.Mailbox, name string) (string, error) {
	return b.inner.CreateAddressBook(mb, name)
}

// cardBooks is package addressbooks' adapter, which this package's tests cannot import: the address books of d.
func cardBooks(d *carddav.Direct) AddressBooks { return testBooks{d} }

type testBooks struct{ d *carddav.Direct }

func (b testBooks) AddressBooks(mb store.Mailbox) ([]AddressBook, error) {
	snap, err := b.d.Snapshot(mb)
	if err != nil {
		return nil, err
	}
	var out []AddressBook
	for _, e := range snap.Books {
		out = append(out, AddressBook{ID: e.ID, Name: e.DisplayName})
	}
	return out, nil
}

func (b testBooks) CreateAddressBook(mb store.Mailbox, name string) (string, error) {
	e, err := b.d.ImportBook(mb, name)
	return e.ID, err
}

func (b testBooks) PutCards(mb store.Mailbox, book string, cards [][]byte) ([]string, error) {
	_, results, err := b.d.Import(mb, book, cards, true)
	if errors.Is(err, carddav.ErrNotFound) {
		return nil, ErrNoAddressBook
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = CardFull
		switch r.Outcome {
		case carddav.ImportCreated, carddav.ImportReplaced, carddav.ImportUnchanged:
			out[i] = CardStored
		case carddav.ImportInvalid:
			out[i] = CardInvalid
		case carddav.ImportTooLarge:
			out[i] = CardTooLarge
		}
	}
	return out, nil
}

func newDirect(t *testing.T) *carddav.Direct {
	t.Helper()
	cst, err := carddav.OpenStorage(filepath.Join(t.TempDir(), "contacts"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	d, err := carddav.NewDirect(cst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// cardsIn is each address book's display name and the UIDs of its cards.
func cardsIn(t *testing.T, d *carddav.Direct) map[string][]string {
	t.Helper()
	snap, err := d.Snapshot(mb)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, b := range snap.Books {
		out[b.DisplayName] = []string{}
	}
	for _, c := range snap.Cards {
		name := snap.Book(c.Book).DisplayName
		out[name] = append(out[name], strings.TrimPrefix(c.UID, "urn:uuid:"))
	}
	for _, v := range out {
		slices.Sort(v)
	}
	return out
}

func contactJob(src Source) Job {
	j := job(src)
	j.Contacts, j.CatchUp = true, true
	return j
}

// The contacts come after the mail, each folder into the address book of its name (the account's own Contacts for
// the default folder); one the source could not convert is counted, not stored; a second run puts nothing.
func TestContactsIntoAddressBooks(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	d := newDirect(t)
	books := &countingBooks{inner: cardBooks(d)}
	e.SetAddressBooks(books)
	src := newContactSource()
	p, err := e.Run(ctx, contactJob(src))
	if err != nil {
		t.Fatal(err)
	}
	if p.State != StateFinished || p.Messages != 1 || p.Contacts == nil || *p.Contacts != (ContactCounts{Imported: 3, LeftOut: 1}) {
		t.Fatalf("%+v %+v", p, p.Contacts)
	}
	if p.LastError != "a contact could not be converted" {
		t.Errorf("last error %q", p.LastError)
	}
	want := map[string][]string{"Contacts": {"c-1", "c-2"}, "Friends": {"c-4"}}
	if got := cardsIn(t, d); !equalBooks(got, want) {
		t.Fatalf("%v", got)
	}
	if rep.reports[0].Contacts == nil {
		t.Error("the first report has no contact counts")
	}

	puts := books.puts
	p, err = e.Run(ctx, contactJob(src))
	if err != nil || *p.Contacts != (ContactCounts{Imported: 3, LeftOut: 1}) || books.puts != puts {
		t.Fatalf("%v %+v, %d cards put again", err, p.Contacts, books.puts-puts)
	}
}

func equalBooks(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

// A changed contact replaces its card; one the source deleted stays; a contact that could not be converted is
// tried again when it changes.
func TestContactChanged(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	d := newDirect(t)
	e.SetAddressBooks(cardBooks(d))
	src := newContactSource()
	if _, err := e.Run(ctx, contactJob(src)); err != nil {
		t.Fatal(err)
	}
	src.card("AAMk-contacts", "c-1", "Ada Example", "a new note")
	src.card("AAMk-contacts", "c-3", "Dan Example", "") // converted now
	p, err := e.Run(ctx, contactJob(src))
	if err != nil || *p.Contacts != (ContactCounts{Imported: 4}) {
		t.Fatalf("%v %+v", err, p.Contacts)
	}
	snap, _ := d.Snapshot(mb)
	if len(snap.Cards) != 4 {
		t.Fatalf("%d cards", len(snap.Cards))
	}
	for i := range snap.Cards {
		if snap.Cards[i].UID == "urn:uuid:c-1" {
			data, _ := d.Read(mb, &snap.Cards[i])
			if !strings.Contains(string(data), "NOTE:a new note") {
				t.Errorf("not replaced: %s", data)
			}
		}
	}
}

// An address book removed in the mailbox is made again for what comes; a full one leaves the page for the next
// run, which takes it.
func TestContactsBookGoneAndFull(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	d := newDirect(t)
	books := &countingBooks{inner: cardBooks(d)}
	e.SetAddressBooks(books)
	src := newContactSource()
	if _, err := e.Run(ctx, contactJob(src)); err != nil {
		t.Fatal(err)
	}
	snap, _ := d.Snapshot(mb)
	for _, b := range snap.Books {
		if b.DisplayName == "Friends" {
			if err := d.DestroyBook(mb, b.ID, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	src.card("AAMk-friends", "c-5", "Eve Example", "")
	books.full = true
	if _, err := e.Run(ctx, contactJob(src)); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("a full address book: %v", err)
	}
	books.full = false
	if _, err := e.Run(ctx, contactJob(src)); err != nil {
		t.Fatal(err)
	}
	if got := cardsIn(t, d); !equalBooks(got, map[string][]string{"Contacts": {"c-1", "c-2"}, "Friends": {"c-5"}}) {
		t.Fatalf("%v", got)
	}
}

// A job without Contacts reads none and reports no contact counts; one without address books leaves its contacts
// for a later run; a source that cannot list them stops the run; a damaged ledger ends the import.
func TestContactsEdges(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newContactSource()
	p, err := e.Run(ctx, job(src))
	if err != nil || p.Contacts != nil || src.listed != 0 {
		t.Fatalf("%v %+v, %d listings", err, p.Contacts, src.listed)
	}
	if p, err = e.Run(ctx, contactJob(src)); !errors.Is(err, ErrIncomplete) || p.LastError != "the address books cannot be used now" {
		t.Fatalf("%v %q", err, p.LastError)
	}
	e.SetAddressBooks(cardBooks(newDirect(t)))
	src.failList = true
	if _, err = e.Run(ctx, contactJob(src)); err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("a listing that fails: %v", err)
	}
	src.failList = false
	if err := st.AppendImportLog(mb, contactLedgerKey(mb, origin), []byte("{\"q\":1}\n")); err != nil {
		t.Fatal(err)
	}
	if p, err = e.Run(ctx, contactJob(src)); err != nil || p.State != StateFailed || p.Reason != ReasonLedgerDamaged {
		t.Fatalf("%v %+v", err, p)
	}
}

// The runner hands the queue's Contacts to the job.
func TestRunnerBringsContacts(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	e.SetAddressBooks(cardBooks(newDirect(t)))
	src := newContactSource()
	q := &fakeQueue{queued: []Queued{{ID: "mim_TEST", Source: "microsoft_365", Mailbox: mb, Account: "person@source.example", Contacts: true}}}
	r, err := NewRunner(e, q, func(context.Context, Queued) (Source, error) { return src, nil }, quiet())
	if err != nil {
		t.Fatal(err)
	}
	r.Tick(ctx)
	r.Wait()
	if p := rep.last(); p.State != StateFinished || p.Contacts == nil || p.Contacts.Imported != 3 {
		t.Fatalf("%+v %+v", p, p.Contacts)
	}
}

func FuzzContactLedger(f *testing.F) {
	k := strings.Repeat("ab", 16)
	f.Add([]byte(`{"b":"f","i":"book"}` + "\n" + `{"c":"f","v":"next"}` + "\n" + `{"m":"` + k + `","h":"` + k + `"}` + "\n" + `{"x":"` + k + `","h":"` + k + `"}` + "\n"))
	f.Add([]byte(`{"m":"` + k + `","x":"` + k + `","h":"` + k + `"}` + "\n" + `{"b":"f"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		st := newStore(t)
		if err := st.AppendImportLog(mb, contactLedgerKey(mb, origin), append(data, '\n')); err != nil {
			return
		}
		l, err := openContactLedger(st, mb, origin)
		if err != nil {
			if !errors.Is(err, ErrLedgerDamaged) {
				t.Fatal(err)
			}
			return
		}
		if c := l.counts(); c.Imported < 0 || c.LeftOut < 0 {
			t.Fatalf("%+v", c)
		}
	})
}
