// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// The held total per tenant (#1549, MAILSERVER.md section 4): the bytes of every message the tenant's quarantine
// holds, over all its mailboxes, for the backstop above the tenant's quarantine cap. A tenant's total is counted from
// its files the first time it is asked for after a start, so it is right after a crash, and then kept with every
// change: a copy written by Quarantine adds its size, one removed by Release, DeleteHeld or an expiry or eviction
// takes it off. An erasure forgets the total, and the next use counts again. heldMu is held around the count and
// around each change of a held file, so a file is never counted twice or missed.

// HeldBytes is the size of everything the tenant's quarantine holds now, counted from its files on first use.
func (s *Store) HeldBytes(tenant string) (int64, error) {
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	return s.heldTotalLocked(tenant)
}

func (s *Store) heldTotalLocked(tenant string) (int64, error) {
	if n, ok := s.heldBytes[tenant]; ok {
		return n, nil
	}
	if !(Mailbox{Tenant: tenant, ID: tenant}).Valid() {
		return 0, errors.New("store: a bad tenant id")
	}
	dir, err := Path(s.root, Loc{Kind: KindQuarantines, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return 0, err
	}
	mailboxes, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		mailboxes, err = nil, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}
	var total int64
	for _, m := range mailboxes {
		if !m.IsDir() {
			continue
		}
		entries, err := s.fs.ReadDir(filepath.Join(dir, m.Name()))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return 0, fmt.Errorf("store: %w", err)
		}
		for _, e := range entries {
			if id, ok := strings.CutSuffix(e.Name(), ".eml"); !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
				continue
			}
			info, err := s.fs.Lstat(filepath.Join(dir, m.Name(), e.Name()))
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return 0, fmt.Errorf("store: %w", err)
			}
			total += info.Size()
		}
	}
	if s.heldBytes == nil {
		s.heldBytes = map[string]int64{}
	}
	s.heldBytes[tenant] = total
	return total, nil
}

// heldChanged adds delta to the tenant's total, if it is counted; called with heldMu held.
func (s *Store) heldChanged(tenant string, delta int64) {
	if n, ok := s.heldBytes[tenant]; ok {
		if n += delta; n < 0 {
			n = 0
		}
		s.heldBytes[tenant] = n
	}
}

// forgetHeld drops the tenant's total after an erasure removed held files: the next use counts again.
func (s *Store) forgetHeld(tenant string) {
	s.heldMu.Lock()
	delete(s.heldBytes, tenant)
	s.heldMu.Unlock()
}
