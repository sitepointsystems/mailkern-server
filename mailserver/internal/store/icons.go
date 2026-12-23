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

// The domain icons from logo.dev (#1480; package domainicons). There is one icon store per logo.dev account (#1498):
//   - a tenant with its own key has its own icons/ directory, never read or written for another tenant
//     (TenantIcons);
//   - the platform operator's key has the shared one, <root>/icons/shared, for every tenant that runs on it
//     (SharedIcons).
//
// Each holds the lookups' state (state.json) and one PNG per domain that has an icon, named by IconKey, so no domain
// name reaches the file system. The JMAP capability (#1481) reads them, and only for the domains the asking tenant
// itself references (package domainicons, Served).

// MaxIconBytes is the largest icon file kept.
const MaxIconBytes = 1 << 20

// IconKey is the file name of a domain's icon, in the form of a blob id: 128 bits of a SHA-256 over the domain
// (lower case, as the lookups keep it).
func IconKey(domain string) string {
	sum := sha256.Sum256([]byte("mailkern domain icon v1\x00" + domain))
	return hex.EncodeToString(sum[:16])
}

// IconStore is one icon store: a tenant's own or the shared one.
type IconStore struct {
	s      *Store
	tenant string // the tenant's store id; "" for the shared store
	shared bool
}

// TenantIcons is the icon store of a tenant's own logo.dev key: tenants/<tenant>/icons.
func (s *Store) TenantIcons(tenant string) IconStore { return IconStore{s: s, tenant: tenant} }

// SharedIcons is the icon store of the platform operator's logo.dev key: icons/shared.
func (s *Store) SharedIcons() IconStore { return IconStore{s: s, shared: true} }

// Shared reports whether this is the shared store.
func (o IconStore) Shared() bool { return o.shared }

func (o IconStore) loc(kind Kind, blob string) Loc {
	if o.shared {
		switch kind {
		case KindIcons:
			kind = KindSharedIcons
		case KindIconState:
			kind = KindSharedIconState
		case KindIcon:
			kind = KindSharedIcon
		}
		return Loc{Kind: kind, Blob: blob}
	}
	return Loc{Kind: kind, Mailbox: Mailbox{Tenant: o.tenant}, Blob: blob}
}

// ReadState reads the store's lookup state, at most max bytes. A store without one gives an error that is
// fs.ErrNotExist; a link or other non-regular file in its place is refused.
func (o IconStore) ReadState(max int64) ([]byte, error) {
	return o.s.readIconFile(o.loc(KindIconState, ""), max)
}

// WriteState replaces the store's lookup state atomically (written in tmp/, fsynced, renamed).
func (o IconStore) WriteState(data []byte) error {
	return o.s.writeIconFile(o.loc(KindIconState, ""), data)
}

// Read reads the icon of a domain, a PNG of at most MaxIconBytes. One that is not there gives an error that is
// fs.ErrNotExist.
func (o IconStore) Read(domain string) ([]byte, error) {
	return o.ReadByKey(IconKey(domain))
}

// ReadByKey reads an icon by its IconKey, the form the JMAP blob id carries (#1481). A key not in that form, or an
// icon that is not there, gives an error; the latter is fs.ErrNotExist.
func (o IconStore) ReadByKey(key string) ([]byte, error) {
	return o.s.readIconFile(o.loc(KindIcon, key), MaxIconBytes)
}

// Has reports whether the store holds an icon for the domain: a regular file at its place. Anything else there (a
// link, a directory) is an error, never an icon.
func (o IconStore) Has(domain string) (bool, error) {
	p, err := Path(o.s.root, o.loc(KindIcon, IconKey(domain)))
	if err != nil {
		return false, err
	}
	if err := o.s.realDirs(filepath.Dir(p)); err != nil {
		return false, err
	}
	info, err := o.s.fs.Lstat(p)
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

// Any reports whether the store holds any icon at all: a regular <IconKey>.png in its directory.
func (o IconStore) Any() (bool, error) {
	dir, err := Path(o.s.root, o.loc(KindIcons, ""))
	if err != nil {
		return false, err
	}
	if err := o.s.realDirs(dir); err != nil {
		return false, err
	}
	entries, err := o.s.fs.ReadDir(dir)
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

// Write replaces the icon of a domain atomically. The caller has checked that it is a PNG.
func (o IconStore) Write(domain string, png []byte) error {
	if len(png) == 0 || len(png) > MaxIconBytes {
		return errors.New("store: an icon must be 1 byte to 1 MiB")
	}
	return o.s.writeIconFile(o.loc(KindIcon, IconKey(domain)), png)
}

// Remove removes the icon of a domain; one that is not there is no error.
func (o IconStore) Remove(domain string) error {
	p, err := Path(o.s.root, o.loc(KindIcon, IconKey(domain)))
	if err != nil {
		return err
	}
	if err := o.s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	if err := o.s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// Empty removes every icon of the store and its lookup state, then its directory once nothing else is in it (Remove
// icons, #1495). It answers how many icons it removed. What is not the store's own (a link, a directory, a file of
// another name) is left as it is, and keeps the directory. A store that is not there is empty already.
func (o IconStore) Empty() (int, error) {
	dir, err := Path(o.s.root, o.loc(KindIcons, ""))
	if err != nil {
		return 0, err
	}
	if err := o.s.realDirs(dir); err != nil {
		return 0, err
	}
	entries, err := o.s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}
	removed := 0
	for _, e := range entries {
		var p string
		if key, ok := strings.CutSuffix(e.Name(), ".png"); ok && ValidBlobID(key) {
			p, err = Path(o.s.root, o.loc(KindIcon, key))
		} else if e.Name() == "state.json" {
			p, err = Path(o.s.root, o.loc(KindIconState, ""))
		} else {
			continue
		}
		if err != nil {
			return removed, err
		}
		info, err := o.s.fs.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, fmt.Errorf("store: %w", err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := o.s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("store: %w", err)
		}
		if e.Name() != "state.json" {
			removed++
		}
	}
	if err := o.s.fs.SyncDir(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return removed, fmt.Errorf("store: %w", err)
	}
	_ = o.s.fs.Remove(dir) // only when empty: what is not the store's own keeps it
	return removed, nil
}

// The tenant's own store, by the tenant's store id (the form from before #1498).

// ReadIconState reads a tenant's lookup state (TenantIcons(tenant).ReadState).
func (s *Store) ReadIconState(tenant string, max int64) ([]byte, error) {
	return s.TenantIcons(tenant).ReadState(max)
}

// WriteIconState replaces a tenant's lookup state (TenantIcons(tenant).WriteState).
func (s *Store) WriteIconState(tenant string, data []byte) error {
	return s.TenantIcons(tenant).WriteState(data)
}

// ReadIcon reads a domain's icon in a tenant's own store.
func (s *Store) ReadIcon(tenant, domain string) ([]byte, error) { return s.TenantIcons(tenant).Read(domain) }

// ReadIconByKey reads an icon by its IconKey in a tenant's own store.
func (s *Store) ReadIconByKey(tenant, key string) ([]byte, error) {
	return s.TenantIcons(tenant).ReadByKey(key)
}

// HasIcon reports whether a tenant's own store holds an icon for the domain.
func (s *Store) HasIcon(tenant, domain string) (bool, error) { return s.TenantIcons(tenant).Has(domain) }

// HasIcons reports whether a tenant's own store holds any icon at all.
func (s *Store) HasIcons(tenant string) (bool, error) { return s.TenantIcons(tenant).Any() }

// WriteIcon replaces a domain's icon in a tenant's own store.
func (s *Store) WriteIcon(tenant, domain string, png []byte) error {
	return s.TenantIcons(tenant).Write(domain, png)
}

// RemoveIcon removes a domain's icon from a tenant's own store.
func (s *Store) RemoveIcon(tenant, domain string) error { return s.TenantIcons(tenant).Remove(domain) }

func (s *Store) readIconFile(l Loc, max int64) ([]byte, error) {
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

func (s *Store) writeIconFile(l Loc, data []byte) error {
	p, err := Path(s.root, l)
	if err != nil {
		return err
	}
	if l.Mailbox.Tenant != "" && s.tenantErased(l.Mailbox.Tenant) { // nothing is made again under an erased tenant's id
		return ErrGone
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return err
	}
	return s.writeAtomic(p, func(w io.Writer) error {
		_, err := io.Copy(w, bytes.NewReader(data))
		return err
	})
}
