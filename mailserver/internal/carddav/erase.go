// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The erasure of an erased mailbox's address books (work item #1546): the store's erasure (store.AccountStorage)
// counts the account's cards first, then removes the whole account directory through RemoveAccount.

// CountAccount counts the cards of the account's address books, from what their indexes say. Nothing is written: an
// account never used has none (books would write the default list). An index that cannot be read is left out, and
// its error told.
func (s *Storage) CountAccount(mb store.Mailbox) (int, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return 0, err
	}
	if err := s.realDirs(acc); err != nil {
		return 0, err
	}
	data, err := s.readFile(filepath.Join(acc, "addressbooks.json"), maxBookList)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var list bookList
	if err := json.Unmarshal(data, &list); err != nil || list.Version != bookListVersion {
		return 0, errBadStorage
	}
	n := 0
	var errs []error
	for _, b := range list.Books {
		if b == nil || !store.ValidStoreID(b.ID) {
			errs = append(errs, errBadStorage)
			continue
		}
		idx, err := s.index(mb, b.ID, maxCheckCards)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n += len(idx.Cards)
	}
	return n, errors.Join(errs...)
}

// RemoveAccount removes the account's directory and all that is in it. It is renamed into tmp/ first, so a crash in
// the middle leaves either the whole directory or one in tmp/ that OpenStorage removes, never part of an account
// under its id. A link in its place goes, never what it names. An account that is not there is no error.
func (s *Storage) RemoveAccount(mb store.Mailbox) error {
	acc, err := s.accountDir(mb)
	if err != nil {
		return err
	}
	unlock := s.lock(mb)
	defer unlock()
	if err := s.realDirs(filepath.Dir(acc)); err != nil {
		return err
	}
	info, err := os.Lstat(acc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	if !info.IsDir() {
		if err := os.Remove(acc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("carddav: %w", err)
		}
		return syncDir(filepath.Dir(acc))
	}
	gone := filepath.Join(s.tmpDir(), "gone-"+newBlobID())
	if err := os.Rename(acc, gone); err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	if err := syncDir(filepath.Dir(acc)); err != nil {
		return err
	}
	if err := os.RemoveAll(gone); err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	return nil
}
