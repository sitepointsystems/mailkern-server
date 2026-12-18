// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// maxCheckObjects bounds an index the restore check reads: far more than a calendar holds.
const maxCheckObjects = 1 << 20

// CheckAccount checks one account's calendars as a restore put them (store.RestoreTenantWith; work item #1146):
// the list loads, every calendar's index (and the scheduling inbox's) loads, and every object an index names has
// its file, with the size and ETag the index has. Nothing is written: an account without a list has no calendars
// here (the storage makes its default one on the first use).
func (s *Storage) CheckAccount(mb store.Mailbox) (store.DAVCheck, error) {
	var c store.DAVCheck
	acc, err := s.accountDir(mb)
	if err != nil {
		return c, err
	}
	ids := []string{}
	data, err := s.readFile(filepath.Join(acc, "calendars.json"), maxCalendarList)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		c.Damaged = append(c.Damaged, mb.ID+"/calendars.json: "+err.Error())
	default:
		var list calendarList
		if err := json.Unmarshal(data, &list); err != nil || list.Version != calendarListVersion {
			c.Damaged = append(c.Damaged, mb.ID+"/calendars.json: "+errBadStorage.Error())
			break
		}
		for _, cal := range list.Calendars {
			if cal == nil || !store.ValidStoreID(cal.ID) || checkCalendarName(cal.Name) != nil {
				c.Damaged = append(c.Damaged, mb.ID+"/calendars.json: "+errBadStorage.Error())
				continue
			}
			ids = append(ids, cal.ID)
		}
	}
	ids = append(ids, inboxID)
	for _, id := range ids {
		dir, err := s.calendarDir(mb, id)
		if err != nil {
			return c, err
		}
		if id == inboxID {
			if _, err := s.readFile(filepath.Join(dir, "index.json"), int64(maxCheckObjects)*4096+4096); errors.Is(err, fs.ErrNotExist) {
				continue // a scheduling inbox never used
			}
		}
		c.Collections++
		idx, err := s.index(mb, id, maxCheckObjects)
		if err != nil {
			c.Damaged = append(c.Damaged, mb.ID+"/"+id+": "+err.Error())
			continue
		}
		for _, name := range idx.sortedNames() {
			o := idx.Objects[name]
			c.Objects++
			data, err := s.readObject(mb, id, o, o.Size)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				c.Missing++
			case err != nil:
				c.Damaged = append(c.Damaged, mb.ID+"/"+id+"/"+o.Blob+": "+err.Error())
			case int64(len(data)) != o.Size || etagOf(data) != o.ETag:
				c.Damaged = append(c.Damaged, mb.ID+"/"+id+"/"+o.Blob+": the file does not match its index")
			}
		}
	}
	return c, nil
}
