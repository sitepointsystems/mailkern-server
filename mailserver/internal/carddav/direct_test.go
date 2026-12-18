package carddav

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func newDirect(t *testing.T, mod func(*Config)) *Direct {
	t.Helper()
	st, err := OpenStorage(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	if mod != nil {
		mod(&cfg)
	}
	d, err := NewDirect(st, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func vcf(uid string) []byte {
	return []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Someone\r\nUID:" + uid + "\r\nEND:VCARD\r\n")
}

func TestChangeLog(t *testing.T) {
	d := newDirect(t, nil)
	st, mb := d.Storage(), accA.Mailbox
	_, s0 := st.States(mb)
	add := func(c change) { st.changed(mb, c) }
	add(change{cardsCreated: []string{"c1", "c2"}})
	add(change{cardsUpdated: []string{"c1"}})
	_, s1 := st.States(mb)
	add(change{cardsDestroyed: []string{"c2"}})
	add(change{cardsCreated: []string{"c3"}})
	add(change{cardsDestroyed: []string{"c1"}})
	add(change{cardsCreated: []string{"c1"}}) // made again under the id it had: an update for who knew it
	ch, err := st.CardChanges(mb, s0, 100)
	if err != nil || !slices.Equal(ch.Created, []string{"c1", "c3"}) || len(ch.Updated)+len(ch.Destroyed) != 0 || ch.HasMore {
		t.Errorf("since s0: %+v %v", ch, err)
	}
	ch, err = st.CardChanges(mb, s1, 100)
	if err != nil || !slices.Equal(ch.Created, []string{"c3"}) || !slices.Equal(ch.Updated, []string{"c1"}) || !slices.Equal(ch.Destroyed, []string{"c2"}) {
		t.Errorf("since s1: %+v %v", ch, err)
	}
	// one id at a time: each call tells one more, and the last ends where the log ends
	state, seen := s1, []string{}
	for range 10 {
		ch, err = st.CardChanges(mb, state, 1)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ch.Created...)
		seen = append(seen, ch.Updated...)
		seen = append(seen, ch.Destroyed...)
		state = ch.NewState
		if !ch.HasMore {
			break
		}
	}
	_, now := st.States(mb)
	slices.Sort(seen)
	if state != now || !slices.Equal(slices.Compact(seen), []string{"c1", "c2", "c3"}) {
		t.Errorf("paged: %v ending at %s, not %s", seen, state, now)
	}
	books, _ := st.States(mb)
	for _, bad := range []string{"", "x", s0 + "0", "0000000000000000-0", strings.Split(s0, "-")[0] + "-999", strings.Split(s0, "-")[0] + "-01", books + "x"} {
		if _, err := st.CardChanges(mb, bad, 10); !errors.Is(err, ErrStateUnknown) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := st.CardChanges(accB.Mailbox, s0, 10); !errors.Is(err, ErrStateUnknown) {
		t.Errorf("another account's state: %v", err)
	}
	// past maxLogRecords, the oldest states are unknown and the newest still known
	for i := range maxLogRecords {
		add(change{cardsUpdated: []string{"c" + strconv.Itoa(i)}})
	}
	if _, err := st.CardChanges(mb, s1, 10); !errors.Is(err, ErrStateUnknown) {
		t.Errorf("a state older than the log: %v", err)
	}
	_, recent := st.States(mb)
	add(change{cardsUpdated: []string{"c9"}})
	if ch, err := st.CardChanges(mb, recent, 10); err != nil || !slices.Equal(ch.Updated, []string{"c9"}) {
		t.Errorf("a recent state: %+v %v", ch, err)
	}
	// forgetting gives a new epoch
	st.forget(mb)
	if _, err := st.CardChanges(mb, recent, 10); !errors.Is(err, ErrStateUnknown) {
		t.Errorf("a state of a forgotten log: %v", err)
	}
}

func TestChangeLogBounds(t *testing.T) {
	l := newChangeLog()
	s := &Storage{changes: l}
	for i := range maxLogAccounts + 10 {
		mb := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: strconv.Itoa(i)}
		s.changed(mb, change{cardsCreated: []string{"c"}})
	}
	if len(l.accounts) > maxLogAccounts || l.records > maxLogAccounts {
		t.Errorf("%d accounts, %d records", len(l.accounts), l.records)
	}
	big := make([]string, maxLogRecords)
	for i := range big {
		big[i] = "c" + strconv.Itoa(i)
	}
	for i := range maxLogRecordsAll/maxLogRecords + 4 {
		s.changed(store.Mailbox{Tenant: "t", ID: "big" + strconv.Itoa(i)}, change{cardsUpdated: big})
	}
	total := 0
	for _, a := range l.accounts {
		total += len(a.cards.recs) + len(a.books.recs)
	}
	if l.records > maxLogRecordsAll || total != l.records {
		t.Errorf("%d records counted, %d held, at most %d", l.records, total, maxLogRecordsAll)
	}
}

func TestDirectCards(t *testing.T) {
	d := newDirect(t, func(c *Config) { c.MaxCards = 3; c.MaxAccountBytes = 1000 })
	mb := accA.Mailbox
	snap, err := d.Snapshot(mb)
	if err != nil || len(snap.Books) != 1 || !snap.Books[0].Default || snap.Books[0].Name != DefaultBookName {
		t.Fatalf("%+v %v", snap, err)
	}
	home := snap.Books[0].ID
	other, err := d.CreateBook(mb, BookProps{DisplayName: ptr("Other")})
	if err != nil || other.Default || other.Name != other.ID {
		t.Fatalf("%+v %v", other, err)
	}
	a, err := d.CreateCard(mb, home, vcf("ua"))
	if err != nil || !validCardID(a.ID) || !strings.HasSuffix(a.Name, ".vcf") {
		t.Fatalf("%+v %v", a, err)
	}
	var conflict *UIDConflict
	if _, err := d.CreateCard(mb, home, vcf("ua")); !errors.As(err, &conflict) || conflict.Other != a.ID {
		t.Errorf("a UID twice: %v", err)
	}
	if _, err := d.CreateCard(mb, home, []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:x\r\nEND:VCARD\r\n")); !errors.Is(err, ErrInvalidCard) {
		t.Errorf("a card without FN: %v", err)
	}
	if _, err := d.CreateCard(mb, "00000000-0000-4000-8000-000000000000", vcf("ub")); !errors.Is(err, ErrNotFound) {
		t.Errorf("an address book that is not there: %v", err)
	}
	// a move keeps the id, and the same UID may be in another address book
	moved, err := d.UpdateCard(mb, a.ID, func(old []byte, e *CardEntry) ([]byte, string, error) { return old, other.ID, nil })
	if err != nil || moved.ID != a.ID || moved.Book != other.ID {
		t.Fatalf("move: %+v %v", moved, err)
	}
	if _, err := d.CreateCard(mb, home, vcf("ua")); err != nil {
		t.Errorf("the UID in the other address book: %v", err)
	}
	snap, _ = d.Snapshot(mb)
	if len(snap.Cards) != 2 || snap.Card(a.ID) == nil || snap.Card(a.ID).Book != other.ID {
		t.Errorf("after the move: %+v", snap.Cards)
	}
	if _, err := d.UpdateCard(mb, "c00000000000000000000000000000000", func([]byte, *CardEntry) ([]byte, string, error) { return nil, "", nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("updating what is not there: %v", err)
	}
	// the limits of a CardDAV PUT hold
	if _, err := d.CreateCard(mb, home, []byte(strings.Replace(string(vcf("big")), "FN:Someone", "FN:"+strings.Repeat("x", 1000), 1))); !errors.Is(err, ErrOverQuota) {
		t.Errorf("past the account's bytes: %v", err)
	}
	d.cfg.MaxAccountBytes = 1 << 20
	for _, u := range []string{"u1", "u2", "u3"} {
		_, err = d.CreateCard(mb, home, vcf(u))
	}
	if !errors.Is(err, ErrTooManyCards) {
		t.Errorf("past the cards of an address book: %v", err)
	}
	if err := d.DestroyBook(mb, other.ID, false); !errors.Is(err, ErrBookHasContents) {
		t.Errorf("destroying a full address book: %v", err)
	}
	if err := d.DestroyCard(mb, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DestroyCard(mb, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("destroying it again: %v", err)
	}
	if err := d.SetDefaultBook(mb, other.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DestroyBook(mb, other.ID, false); err != nil {
		t.Fatal(err)
	}
	snap, _ = d.Snapshot(mb)
	if len(snap.Books) != 1 || snap.Books[0].ID != home || !snap.Books[0].Default {
		t.Errorf("after destroying the default: %+v", snap.Books)
	}
	if err := d.UpdateBook(mb, home, BookProps{DisplayName: ptr("a\x01b")}); !errors.Is(err, ErrBadProperty) {
		t.Errorf("a control character in a name: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

// A card from before M7.8 has no id in the index: its id is made from its name, and stays when it is replaced.
func TestCardIDOfOldIndex(t *testing.T) {
	d := newDirect(t, nil)
	mb := accA.Mailbox
	snap, _ := d.Snapshot(mb)
	book := snap.Books[0].ID
	dir, _ := d.st.bookDir(mb, book)
	blob := newBlobID()
	if err := d.st.writeAtomic(filepath.Join(dir, blob+".vcf"), vcf("old")); err != nil {
		t.Fatal(err)
	}
	index := `{"version":1,"seq":1,"cards":{"old.vcf":{"blob":"` + blob + `","etag":"e","uid":"old","version":"4.0","size":60,"modified":1}}}`
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(index), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, _ = d.Snapshot(mb)
	want := CardID(book, "old.vcf", nil)
	if len(snap.Cards) != 1 || snap.Cards[0].ID != want || !validCardID(want) {
		t.Fatalf("%+v, want %s", snap.Cards, want)
	}
	if e, err := d.UpdateCard(mb, want, func(old []byte, _ *CardEntry) ([]byte, string, error) { return old, book, nil }); err != nil || e.ID != want {
		t.Errorf("replaced: %+v %v", e, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), []byte(strings.Replace(index, `"blob"`, `"id":"../x","blob"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Snapshot(mb); !errors.Is(err, errBadStorage) {
		t.Errorf("an index with a bad id: %v", err)
	}
}

// CardDAV's writes are in the change log too.
func TestCardDAVLogsChanges(t *testing.T) {
	ts := newTestServer(t, nil)
	mb := accA.Mailbox
	_, s0 := ts.st.States(mb)
	home := "/dav/addressbooks/" + mb.ID + "/"
	expect(t, ts.put(home+"contacts/x.vcf", string(vcf("x"))), 201)
	expect(t, ts.put(home+"contacts/x.vcf", strings.Replace(string(vcf("x")), "Someone", "Else", 1)), 204)
	books0, s1 := ts.st.States(mb)
	ch, err := ts.st.CardChanges(mb, s0, 10)
	if err != nil || len(ch.Created) != 1 || len(ch.Updated) != 0 {
		t.Fatalf("%+v %v", ch, err)
	}
	id := ch.Created[0]
	expect(t, ts.do("MKCOL", home+"work/", `<?xml version="1.0"?><D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:set><D:prop><D:resourcetype><D:collection/><C:addressbook/></D:resourcetype></D:prop></D:set></D:mkcol>`), 201)
	expect(t, ts.put(home+"work/y.vcf", string(vcf("y"))), 201)
	expect(t, ts.do("DELETE", home+"contacts/x.vcf", ""), 204)
	expect(t, ts.do("DELETE", home+"work/", ""), 204)
	ch, err = ts.st.CardChanges(mb, s1, 10)
	if err != nil || len(ch.Created) != 0 || !slices.Equal(ch.Destroyed, []string{id}) {
		t.Errorf("cards: %+v %v", ch, err)
	}
	bch, err := ts.st.BookChanges(mb, books0, 10)
	if err != nil || len(bch.Created)+len(bch.Updated)+len(bch.Destroyed) != 0 {
		t.Errorf("books (made and removed since): %+v %v", bch, err)
	}
}
