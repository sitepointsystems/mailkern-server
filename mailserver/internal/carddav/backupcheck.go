// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// maxCheckCards bounds an index the restore check reads: far more than an address book holds.
const maxCheckCards = 1 << 20

// CheckAccount checks one account's address books as a restore put them (store.RestoreTenantWith; work item
// #1146): the list loads, every address book's index loads, and every card an index names has its file, with the
// size and ETag the index has. Nothing is written: an account without a list has no address books here.
func (s *Storage) CheckAccount(mb store.Mailbox) (store.DAVCheck, error) {
	var c store.DAVCheck
	acc, err := s.accountDir(mb)
	if err != nil {
		return c, err
	}
	data, err := s.readFile(filepath.Join(acc, "addressbooks.json"), maxBookList)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return c, nil
	case err != nil:
		c.Damaged = append(c.Damaged, mb.ID+"/addressbooks.json: "+err.Error())
		return c, nil
	}
	var list bookList
	if err := json.Unmarshal(data, &list); err != nil || list.Version != bookListVersion {
		c.Damaged = append(c.Damaged, mb.ID+"/addressbooks.json: "+errBadStorage.Error())
		return c, nil
	}
	for _, b := range list.Books {
		if b == nil || !store.ValidStoreID(b.ID) || checkBookName(b.Name) != nil {
			c.Damaged = append(c.Damaged, mb.ID+"/addressbooks.json: "+errBadStorage.Error())
			continue
		}
		c.Collections++
		idx, err := s.index(mb, b.ID, maxCheckCards)
		if err != nil {
			c.Damaged = append(c.Damaged, mb.ID+"/"+b.ID+": "+err.Error())
			continue
		}
		for _, name := range idx.sortedNames() {
			card := idx.Cards[name]
			c.Objects++
			data, err := s.readCard(mb, b.ID, card, card.Size)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				c.Missing++
			case err != nil:
				c.Damaged = append(c.Damaged, mb.ID+"/"+b.ID+"/"+card.Blob+": "+err.Error())
			case int64(len(data)) != card.Size || etagOf(data) != card.ETag:
				c.Damaged = append(c.Damaged, mb.ID+"/"+b.ID+"/"+card.Blob+": the file does not match its index")
			}
		}
	}
	return c, nil
}
