// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// reportTries is how many times ReportFormats asks the directory for a tenant's mailboxes, RescanEvery apart, before it
// says the tenant is not counted.
const reportTries = 10

// FormatCount is how far one tenant's stored grants have moved from the old format (LegacySettingName, by address) to
// SettingName (by mailbox), #1325: counts only, never an address. The old files are removed only once no mailbox
// that the directory lists is left on the old format alone.
type FormatCount struct {
	Mailboxes  int // mailboxes in the store, listed or not
	Current    int // with SettingName and not the old file
	Both       int // with both: SettingName counts, the old file is left over
	LegacyOnly int // with the old file alone: still on the old format
	// LegacyUnlisted: of LegacyOnly, mailboxes the directory does not list (deleted, not erased). Their grants give
	// nothing and are not counted below.
	LegacyUnlisted int
	LegacyGrants   int // grants in the old files of the listed LegacyOnly mailboxes
	Dropped        int // of LegacyGrants, the ones the read drops: to an address with no mailbox that can log in
	Unreadable     int // mailboxes with a grants file that cannot be read or is not valid
}

// CountFormats counts a tenant's mailboxes in the store by the format of their stored grants. It only reads.
// ErrUnavailable: the tenant has mailboxes in the store and the directory lists none of them now (the control plane
// cannot be reached), so an address with no mailbox cannot be told from one that is not answered.
func (s *Service) CountFormats(tenant string) (FormatCount, error) {
	var c FormatCount
	ids, err := s.st.MailboxIDs(tenant)
	if err != nil {
		return c, err
	}
	if len(ids) == 0 {
		return c, nil
	}
	principals := s.dir.Principals(tenant)
	listed := map[store.Mailbox]bool{}
	for _, p := range principals {
		if p.Mailbox.Tenant == tenant {
			listed[p.Mailbox] = true
		}
	}
	if !slices.ContainsFunc(ids, func(id string) bool { return listed[store.Mailbox{Tenant: tenant, ID: id}] }) {
		return FormatCount{}, ErrUnavailable
	}
	byAddress := grantees(tenant, principals)
	for _, id := range ids {
		mb := store.Mailbox{Tenant: tenant, ID: id}
		c.Mailboxes++
		current, err := s.setting(mb, SettingName)
		hasCurrent := err == nil
		if err == nil {
			_, err = parseDocument(current)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			c.Unreadable++
			continue
		}
		data, err := s.setting(mb, LegacySettingName)
		if errors.Is(err, fs.ErrNotExist) {
			if hasCurrent {
				c.Current++
			}
			continue
		}
		if hasCurrent {
			c.Both++
			continue
		}
		var old map[string]map[string]Rights
		if err == nil {
			old, err = parseLegacy(data)
		}
		if err != nil {
			c.Unreadable++
			continue
		}
		c.LegacyOnly++
		if !listed[mb] {
			c.LegacyUnlisted++
			continue
		}
		for _, m := range old {
			c.LegacyGrants += len(m)
		}
		_, dropped := byMailbox(mb, old, byAddress)
		c.Dropped += dropped
	}
	return c, nil
}

// ReportFormats logs, once at startup, each tenant's FormatCount, so the switch to SettingName can be followed in the
// log and the old files removed when it is done (#1325). A tenant the directory does not answer for is asked again
// every retry, at most reportTries times; then it is logged as not counted. It returns when every tenant is logged or
// ctx ends.
func (s *Service) ReportFormats(ctx context.Context) {
	tenants, err := s.st.Tenants()
	if err != nil {
		s.log.Error("sharing: the stored grants cannot be counted", "error", err.Error())
		return
	}
	for try := 1; len(tenants) > 0; try++ {
		var again []string
		for _, tenant := range tenants {
			c, err := s.CountFormats(tenant)
			switch {
			case errors.Is(err, ErrUnavailable):
				again = append(again, tenant)
			case err != nil:
				s.log.Error("sharing: a tenant's stored grants cannot be counted", "tenant", tenant, "error", err.Error())
			default:
				s.log.Info("sharing: the stored grants by format", "tenant", tenant, "mailboxes", c.Mailboxes,
					"by_mailbox", c.Current, "both", c.Both, "old_only", c.LegacyOnly, "old_only_unlisted", c.LegacyUnlisted,
					"old_grants", c.LegacyGrants, "old_grants_dropped", c.Dropped, "unreadable", c.Unreadable)
			}
		}
		tenants = again
		if len(tenants) == 0 {
			return
		}
		if try >= reportTries {
			for _, tenant := range tenants {
				s.log.Warn("sharing: a tenant's stored grants are not counted: the directory lists none of its mailboxes", "tenant", tenant)
			}
			return
		}
		t := time.NewTimer(s.retry)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
