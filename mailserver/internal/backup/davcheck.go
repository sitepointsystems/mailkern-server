// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"fmt"
	"log/slog"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// CheckDAV is the store's check of restored calendars and contacts (store.DAVChecker): it opens the staged root as
// the calendar or contact storage and checks each restored account (caldav and carddav CheckAccount).
func CheckDAV(kind, root, tenant string, mailboxes []string) (store.DAVCheck, error) {
	var out store.DAVCheck
	log := slog.New(slog.DiscardHandler)
	var check func(store.Mailbox) (store.DAVCheck, error)
	switch kind {
	case store.BackupCalendars:
		st, err := caldav.OpenStorage(root, log)
		if err != nil {
			return out, err
		}
		check = st.CheckAccount
	case store.BackupContacts:
		st, err := carddav.OpenStorage(root, log)
		if err != nil {
			return out, err
		}
		check = st.CheckAccount
	default:
		return out, fmt.Errorf("backup: no check for %q", kind)
	}
	for _, id := range mailboxes {
		c, err := check(store.Mailbox{Tenant: tenant, ID: id})
		if err != nil {
			return out, err
		}
		out.Collections += c.Collections
		out.Objects += c.Objects
		out.Missing += c.Missing
		out.Damaged = append(out.Damaged, c.Damaged...)
	}
	return out, nil
}
