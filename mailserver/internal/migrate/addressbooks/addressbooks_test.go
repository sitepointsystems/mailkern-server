// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package addressbooks

import (
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var mb = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

func card(uid, fn string) []byte {
	return []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:" + fn + "\r\nEND:VCARD\r\n")
}

// The account's first address book is there before anything is made; a card is made, then replaced by its UID;
// one that is not a card is invalid; a book that is gone is migrate.ErrNoAddressBook.
func TestBooks(t *testing.T) {
	st, err := carddav.OpenStorage(filepath.Join(t.TempDir(), "contacts"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	d, err := carddav.NewDirect(st, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	b := New(d)
	list, err := b.AddressBooks(mb)
	if err != nil || len(list) != 1 || list[0].Name != "Contacts" {
		t.Fatalf("%+v %v", list, err)
	}
	id, err := b.CreateAddressBook(mb, "Family")
	if err != nil || id == "" {
		t.Fatal(err)
	}
	out, err := b.PutCards(mb, id, [][]byte{card("u-1", "One"), []byte("not a card"), card("u-1", "One again")})
	if err != nil || len(out) != 3 || out[0] != migrate.CardStored || out[1] != migrate.CardInvalid || out[2] != migrate.CardStored {
		t.Fatalf("%v %v", out, err)
	}
	snap, _ := d.Snapshot(mb)
	if len(snap.Cards) != 1 {
		t.Fatalf("%d cards", len(snap.Cards))
	}
	if data, _ := d.Read(mb, &snap.Cards[0]); string(data) != string(card("u-1", "One again")) {
		t.Errorf("%s", data)
	}
	if err := d.DestroyBook(mb, id, true); err != nil {
		t.Fatal(err)
	}
	for _, book := range []string{id, ""} {
		if _, err := b.PutCards(mb, book, [][]byte{card("u-2", "Two")}); !errors.Is(err, migrate.ErrNoAddressBook) {
			t.Errorf("%q: %v", book, err)
		}
	}
	for o, want := range map[string]string{carddav.ImportFull: migrate.CardFull, carddav.ImportTooLarge: migrate.CardTooLarge, carddav.ImportUnchanged: migrate.CardStored} {
		if got := Outcome(o); got != want {
			t.Errorf("%s: %s", o, got)
		}
	}
}
