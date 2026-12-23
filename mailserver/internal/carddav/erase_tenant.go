// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The erasure of an erased tenant's address books (work item #1569): CountTenant and RemoveTenant of
// store.AccountStorage.

// tenantAccounts lists the ids of the tenant's accounts, sorted; a tenant with none has none.
func (s *Storage) tenantAccounts(tenant string) (string, []string, error) {
	if !store.ValidStoreID(tenant) {
		return "", nil, errors.New("carddav: an id is not in its form")
	}
	dir := filepath.Join(s.root, "accounts", tenant)
	if err := s.realDirs(dir); err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return dir, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("carddav: %w", err)
	}
	var ids []string
	for _, e := range entries {
		if store.ValidStoreID(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	slices.Sort(ids)
	return dir, ids, nil
}

// ListAccounts lists every account directory, with its date, for the sweep of leftovers (#1573).
func (s *Storage) ListAccounts() ([]store.AccountDir, error) {
	root := filepath.Join(s.root, "accounts")
	if err := s.realDirs(root); err != nil {
		return nil, err
	}
	tenants, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("carddav: %w", err)
	}
	var out []store.AccountDir
	for _, t := range tenants {
		if !t.IsDir() || !store.ValidStoreID(t.Name()) {
			continue
		}
		_, ids, err := s.tenantAccounts(t.Name())
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			info, err := os.Lstat(filepath.Join(root, t.Name(), id))
			if err != nil {
				continue // removed a moment ago
			}
			out = append(out, store.AccountDir{Mailbox: store.Mailbox{Tenant: t.Name(), ID: id}, Modified: info.ModTime()})
		}
	}
	return out, nil
}

// CountTenant counts the contacts of all the tenant's accounts, from what their indexes say.
func (s *Storage) CountTenant(tenant string) (int, error) {
	_, ids, err := s.tenantAccounts(tenant)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, id := range ids {
		c, err := s.CountAccount(store.Mailbox{Tenant: tenant, ID: id})
		n += c
		if err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}

// RemoveTenant removes the tenant's directory of accounts and all that is in it. With every account's lock held it
// is renamed into tmp/ in one step, so it is unreachable at once and a crash leaves one in tmp/ that OpenStorage
// removes. A link in its place goes, never what it names. A tenant with no accounts is no error.
func (s *Storage) RemoveTenant(tenant string) error {
	dir, ids, err := s.tenantAccounts(tenant)
	if err != nil {
		return err
	}
	for _, id := range ids {
		unlock := s.lock(store.Mailbox{Tenant: tenant, ID: id})
		defer unlock()
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	if !info.IsDir() {
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("carddav: %w", err)
		}
		return syncDir(filepath.Dir(dir))
	}
	gone := filepath.Join(s.tmpDir(), "gone-"+newBlobID())
	if err := os.Rename(dir, gone); err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	if err := syncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.RemoveAll(gone); err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	return nil
}
