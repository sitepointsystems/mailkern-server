// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The erasure of an erased mailbox's calendars (work item #1546): the store's erasure (store.AccountStorage) counts
// the account's objects first, then removes the whole account directory through RemoveAccount.

// CountAccount counts the objects of the account's calendars and scheduling inbox, from what their indexes say.
// Nothing is written: an account never used has none. An index that cannot be read is left out, and its error told.
func (s *Storage) CountAccount(mb store.Mailbox) (int, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return 0, err
	}
	if err := s.realDirs(acc); err != nil {
		return 0, err
	}
	ids := []string{inboxID}
	var errs []error
	data, err := s.readFile(filepath.Join(acc, "calendars.json"), maxCalendarList)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		errs = append(errs, err)
	default:
		var list calendarList
		if err := json.Unmarshal(data, &list); err != nil || list.Version != calendarListVersion {
			errs = append(errs, errBadStorage)
			break
		}
		for _, cal := range list.Calendars {
			if cal != nil && store.ValidStoreID(cal.ID) {
				ids = append(ids, cal.ID)
			}
		}
	}
	n := 0
	for _, id := range ids {
		dir, err := s.calendarDir(mb, id)
		if err != nil {
			return n, err
		}
		if _, err := os.Lstat(filepath.Join(dir, "index.json")); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		idx, err := s.index(mb, id, maxCheckObjects)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		n += len(idx.Objects)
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
		return fmt.Errorf("caldav: %w", err)
	}
	if !info.IsDir() {
		if err := os.Remove(acc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("caldav: %w", err)
		}
		return syncDir(filepath.Dir(acc))
	}
	gone := filepath.Join(s.tmpDir(), "gone-"+newBlobID())
	if err := os.Rename(acc, gone); err != nil {
		return fmt.Errorf("caldav: %w", err)
	}
	if err := syncDir(filepath.Dir(acc)); err != nil {
		return err
	}
	if err := os.RemoveAll(gone); err != nil {
		return fmt.Errorf("caldav: %w", err)
	}
	return nil
}
