// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package addressbooks gives an import's contacts (#1147) the address books of the CardDAV storage: the engine's
// migrate.AddressBooks over carddav.Direct. It lives apart from the engine, which writes through the store and
// nothing else. A card is stored with the checks a contacts program's PUT gets, under the account's lock, and told
// to CardDAV and JMAP clients and the extensions as a change. Nothing is sent to anyone.
package addressbooks

import (
	"errors"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// New is the address books of d, for the engine.
func New(d *carddav.Direct) migrate.AddressBooks { return books{d} }

type books struct{ d *carddav.Direct }

func (b books) AddressBooks(mb store.Mailbox) ([]migrate.AddressBook, error) {
	snap, err := b.d.Snapshot(mb)
	if err != nil {
		return nil, err
	}
	out := make([]migrate.AddressBook, 0, len(snap.Books))
	for _, e := range snap.Books {
		out = append(out, migrate.AddressBook{ID: e.ID, Name: e.DisplayName})
	}
	return out, nil
}

func (b books) CreateAddressBook(mb store.Mailbox, name string) (string, error) {
	e, err := b.d.ImportBook(mb, name)
	return e.ID, err
}

func (b books) PutCards(mb store.Mailbox, book string, cards [][]byte) ([]string, error) {
	if book == "" {
		return nil, migrate.ErrNoAddressBook // "" would be the account's first to carddav
	}
	_, results, err := b.d.Import(mb, book, cards, true)
	if errors.Is(err, carddav.ErrNotFound) {
		return nil, migrate.ErrNoAddressBook
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = Outcome(r.Outcome)
	}
	return out, nil
}

// Outcome is the engine's outcome of one card carddav imported.
func Outcome(o string) string {
	switch o {
	case carddav.ImportCreated, carddav.ImportReplaced, carddav.ImportUnchanged, carddav.ImportExisting:
		return migrate.CardStored
	case carddav.ImportInvalid:
		return migrate.CardInvalid
	case carddav.ImportTooLarge:
		return migrate.CardTooLarge
	}
	return migrate.CardFull
}
