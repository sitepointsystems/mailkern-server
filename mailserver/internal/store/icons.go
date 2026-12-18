// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
)

// The domain icons from logo.dev (#1480; package domainicons). Each tenant has its own icons/ directory, never
// shared with another tenant: the lookups' state (state.json) and one PNG per domain that has an icon, named by
// IconKey, so no domain name reaches the file system. The JMAP capability (#1481) reads them with ReadIcon.

// MaxIconBytes is the largest icon file kept.
const MaxIconBytes = 1 << 20

// IconKey is the file name of a domain's icon, in the form of a blob id: 128 bits of a SHA-256 over the domain
// (lower case, as the lookups keep it).
func IconKey(domain string) string {
	sum := sha256.Sum256([]byte("mailkern domain icon v1\x00" + domain))
	return hex.EncodeToString(sum[:16])
}

// ReadIconState reads a tenant's lookup state, at most max bytes. A tenant without one gives an error that is
// fs.ErrNotExist; a link or other non-regular file in its place is refused.
func (s *Store) ReadIconState(tenant string, max int64) ([]byte, error) {
	return s.readTenantFile(Loc{Kind: KindIconState, Mailbox: Mailbox{Tenant: tenant}}, max)
}

// WriteIconState replaces a tenant's lookup state atomically (written in tmp/, fsynced, renamed).
func (s *Store) WriteIconState(tenant string, data []byte) error {
	return s.writeTenantFile(Loc{Kind: KindIconState, Mailbox: Mailbox{Tenant: tenant}}, data)
}

// ReadIcon reads the icon of a domain of a tenant, a PNG of at most MaxIconBytes. One that is not there gives an
// error that is fs.ErrNotExist.
func (s *Store) ReadIcon(tenant, domain string) ([]byte, error) {
	return s.readTenantFile(Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: tenant}, Blob: IconKey(domain)}, MaxIconBytes)
}

// ReadIconByKey reads a tenant's icon by its IconKey, the form the JMAP blob id carries (#1481). A key not in that
// form, or an icon that is not there, gives an error; the latter is fs.ErrNotExist.
func (s *Store) ReadIconByKey(tenant, key string) ([]byte, error) {
	return s.readTenantFile(Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: tenant}, Blob: key}, MaxIconBytes)
}

// HasIcon reports whether a tenant holds an icon for the domain: a regular file at its place. Anything else there
// (a link, a directory) is an error, never an icon.
func (s *Store) HasIcon(tenant, domain string) (bool, error) {
	p, err := Path(s.root, Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: tenant}, Blob: IconKey(domain)})
	if err != nil {
		return false, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return false, err
	}
	info, err := s.fs.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return false, errors.New("store: an icon file is not a regular file")
	}
	return true, nil
}

// HasIcons reports whether a tenant holds any icon at all: a regular <IconKey>.png in its icons/ directory.
func (s *Store) HasIcons(tenant string) (bool, error) {
	dir, err := Path(s.root, Loc{Kind: KindIcons, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return false, err
	}
	if err := s.realDirs(dir); err != nil {
		return false, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		key, ok := strings.CutSuffix(e.Name(), ".png")
		if ok && ValidBlobID(key) && e.Type().IsRegular() {
			return true, nil
		}
	}
	return false, nil
}

// WriteIcon replaces the icon of a domain of a tenant atomically. The caller has checked that it is a PNG.
func (s *Store) WriteIcon(tenant, domain string, png []byte) error {
	if len(png) == 0 || len(png) > MaxIconBytes {
		return errors.New("store: an icon must be 1 byte to 1 MiB")
	}
	return s.writeTenantFile(Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: tenant}, Blob: IconKey(domain)}, png)
}

// RemoveIcon removes the icon of a domain of a tenant; one that is not there is no error.
func (s *Store) RemoveIcon(tenant, domain string) error {
	p, err := Path(s.root, Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: tenant}, Blob: IconKey(domain)})
	if err != nil {
		return err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	if err := s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

func (s *Store) readTenantFile(l Loc, max int64) ([]byte, error) {
	p, err := Path(s.root, l)
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return nil, err
	}
	info, err := s.fs.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("store: an icon file is not a regular file")
	}
	data, err := s.readFile(p, max)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return data, nil
}

func (s *Store) writeTenantFile(l Loc, data []byte) error {
	p, err := Path(s.root, l)
	if err != nil {
		return err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	return s.writeAtomic(p, func(w io.Writer) error {
		_, err := io.Copy(w, bytes.NewReader(data))
		return err
	})
}
