// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Calendars and contacts in a backup (backup format version 2; work item #1146, slice S1; the gap docs/MAILSERVER.md
// names in M7.6b). The calendar and contact storages (internal/caldav, internal/carddav) keep a tenant's accounts
// under another root than the mail store:
//
//	<root>/accounts/<tenant>/<mailbox>/...
//
// A backup copies those account directories into the tenant's tar as calendars/<mailbox>/... and
// contacts/<mailbox>/..., and a restore puts them back under the roots it is given. This file knows nothing of the
// files' contents, only the storages' write order, which both share:
//
//   - A content file (an .ics, a .vcf, a todo's comments) never changes: every write is a new file under a new
//     random name, written before the index that names it, and removed only after the index stopped naming it.
//   - What does change are the control files: the account's list (calendars.json, addressbooks.json, and any
//     other such file at that level) and each collection's index.json. Each is replaced whole by a rename.
//
// So a directory is copied in rounds: read its control files, copy the content files and subdirectories not
// copied yet, read the control files again. When they are the same, nothing named by them was removed in between,
// and every file they name was there when the directory was listed: the copy is consistent and the control files
// are written. When they changed, another round copies what is new. A directory that keeps changing for
// davRounds rounds fails the backup, as a folder index does.
//
// A content file is a file whose name is a blob id with an extension (<32 hex>.ics, .vcf, .json); every other
// .json file is a control file. A name that is not of the storages' forms, a link, or a directory too deep is
// left out and counted as unknown.

// The two kinds of account directory a backup carries.
const (
	BackupCalendars = "calendars"
	BackupContacts  = "contacts"
)

const (
	maxDAVFile  = 256 << 20 // the largest file of a calendar or contact storage in a backup
	maxDAVDepth = 1         // directories below the account: a collection or comments/, and nothing under them
	davRounds   = 5
	maxDAVName  = 128
)

// davReadHook runs in each round between the copy of a directory's files and the second reading of its control
// files; tests write there.
var davReadHook func(dir string)

// BackupOptions are what a backup carries beside the mail.
type BackupOptions struct {
	// CalDAVRoot and CardDAVRoot are the calendar and contact storages' roots, clean absolute paths. Empty leaves
	// them out; a root that does not exist yet holds nothing.
	CalDAVRoot  string
	CardDAVRoot string
}

func (o BackupOptions) roots() [][2]string {
	return [][2]string{{BackupCalendars, o.CalDAVRoot}, {BackupContacts, o.CardDAVRoot}}
}

// DAVStats counts the account directories of one kind a backup wrote or a restore read.
type DAVStats struct {
	Accounts int   `json:"accounts"`
	Files    int   `json:"files"`
	Bytes    int64 `json:"bytes"`
}

// DAVCheck is what a restore's check of the calendars or contacts found: the collections (calendars, address
// books) and objects (events, todos, cards) the restored lists and indexes hold, the objects whose file is missing,
// and what did not load or does not match its index, as "mailbox/collection: error".
type DAVCheck struct {
	Collections int      `json:"collections"`
	Objects     int      `json:"objects"`
	Missing     int      `json:"missing"`
	Damaged     []string `json:"damaged,omitempty"`
}

// DAVChecker checks the account directories a restore staged under root, a storage root of the given kind
// (BackupCalendars or BackupContacts), for the tenant's listed mailboxes. The store does not know the storages'
// formats; the caller passes their checks (internal/backup does).
type DAVChecker func(kind, root, tenant string, mailboxes []string) (DAVCheck, error)

// RestoreOptions are where a restore puts what a backup carries beside the mail, and how it is checked.
type RestoreOptions struct {
	// CalDAVRoot and CardDAVRoot are the storages' roots. A backup that holds calendars or contacts is refused when
	// its root is not given, and so is one whose tenant already has an account directory there.
	CalDAVRoot  string
	CardDAVRoot string
	// Check checks the staged account directories before anything moves into place; nil skips the check.
	Check DAVChecker
	// Erased are store ids erased since (#1572): a restore never brings them back. A tenant in it, or with a
	// tombstone in the store, is not restored at all; a mailbox in it is left out of the tenant's restore. Both are
	// reported as skipped_erased. It comes from the control plane's list (bin/mailkern mail:erased-store-ids) when
	// the store's own tombstones are lost with it.
	Erased *ErasedIDs
}

// ErasedIDs are erased tenants and mailboxes, by store id.
type ErasedIDs struct {
	Tenants   map[string]bool
	Mailboxes map[Mailbox]bool
}

// Tenant reports whether the tenant is erased.
func (e *ErasedIDs) Tenant(tenant string) bool { return e != nil && e.Tenants[tenant] }

// Mailbox reports whether the mailbox, or its tenant, is erased.
func (e *ErasedIDs) Mailbox(mb Mailbox) bool { return e != nil && (e.Tenants[mb.Tenant] || e.Mailboxes[mb]) }

// ParseErasedIDs reads the control plane's list of erased store ids (bin/mailkern mail:erased-store-ids):
// {"erased": [{"tenant_store_id": "...", "mailbox_store_id": "..." | null}, ...]}. Every id must be in its form.
func ParseErasedIDs(data []byte) (*ErasedIDs, error) {
	var w struct {
		Erased []struct {
			Tenant  string  `json:"tenant_store_id"`
			Mailbox *string `json:"mailbox_store_id"`
		} `json:"erased"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("store: the list of erased store ids: %w", err)
	}
	if w.Erased == nil {
		return nil, errors.New("store: the list of erased store ids has no erased")
	}
	out := &ErasedIDs{Tenants: map[string]bool{}, Mailboxes: map[Mailbox]bool{}}
	for _, e := range w.Erased {
		if !ValidStoreID(e.Tenant) {
			return nil, errors.New("store: the list of erased store ids holds an id not in its form")
		}
		if e.Mailbox == nil {
			out.Tenants[e.Tenant] = true
			continue
		}
		mb := Mailbox{Tenant: e.Tenant, ID: *e.Mailbox}
		if !mb.Valid() {
			return nil, errors.New("store: the list of erased store ids holds an id not in its form")
		}
		out.Mailboxes[mb] = true
	}
	return out, nil
}

func (o RestoreOptions) root(kind string) string {
	if kind == BackupCalendars {
		return o.CalDAVRoot
	}
	return o.CardDAVRoot
}

// davNameOK reports whether one path component of a calendar or contact storage may be in a backup: the storages'
// ids and file names, never "." or "..".
func davNameOK(s string) bool {
	if s == "" || len(s) > maxDAVName {
		return false
	}
	for i := range len(s) {
		c := s[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '.' && c != '_' && c != '-') {
			return false
		}
	}
	return true
}

// davControl reports whether a file of a storage directory is a control file (see the top of this file).
func davControl(name string) bool {
	base, ok := strings.CutSuffix(name, ".json")
	return ok && !ValidBlobID(base)
}

// davTenantDir is <root>/accounts/<tenant> when every directory on the way is a real one; ok is false when it does
// not exist.
func davTenantDir(root, tenant string) (string, bool, error) {
	dir := root
	for _, part := range []string{"accounts", tenant} {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return dir, false, nil
		case err != nil:
			return "", false, fmt.Errorf("store: %w", err)
		case !info.IsDir():
			return "", false, fmt.Errorf("store: %s is not a directory", dir)
		}
	}
	return dir, true, nil
}

// dav copies the tenant's account directories of one kind into the stream.
func (b *backupWriter) dav(kind, root, tenant string) (*DAVStats, error) {
	if root == "" {
		return nil, nil
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, fmt.Errorf("store: the %s root must be a clean absolute path", kind)
	}
	st := &DAVStats{}
	dir, ok, err := davTenantDir(root, tenant)
	if err != nil || !ok {
		return st, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return st, fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		if !ValidStoreID(e.Name()) || !e.IsDir() {
			b.st.Unknown++
			continue
		}
		st.Accounts++
		prefix := kind + "/" + e.Name() + "/"
		if err := b.davDir(st, filepath.Join(dir, e.Name()), prefix, 0); err != nil {
			return st, fmt.Errorf("%s of %s: %w", kind, e.Name(), err)
		}
	}
	return st, nil
}

// readControls reads a directory's control files; gone is true when the directory is not there.
func readControls(dir string) (map[string][]byte, bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("store: %w", err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		if !davNameOK(e.Name()) || !davControl(e.Name()) || !e.Type().IsRegular() {
			continue
		}
		data, err := readRegular(filepath.Join(dir, e.Name()), maxDAVFile)
		if errors.Is(err, fs.ErrNotExist) {
			continue // replaced or removed: the next reading differs, and the round is done again
		}
		if err != nil {
			return nil, false, err
		}
		out[e.Name()] = data
	}
	return out, false, nil
}

// readRegular reads a regular file of at most max bytes; a link or anything else in its place is refused.
func readRegular(p string, max int64) ([]byte, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("store: %s is not a regular file", filepath.Base(p))
	}
	if info.Size() > max {
		return nil, fmt.Errorf("store: %s is larger than %d bytes", filepath.Base(p), max)
	}
	data, err := os.ReadFile(p)
	if err == nil && int64(len(data)) > max {
		err = fmt.Errorf("store: %s is larger than %d bytes", filepath.Base(p), max)
	}
	return data, err
}

// davDir copies one directory of an account and the directories below it, in rounds (see the top of this file).
func (b *backupWriter) davDir(st *DAVStats, dir, prefix string, depth int) error {
	done := map[string]bool{}
	for range davRounds {
		before, gone, err := readControls(dir)
		if err != nil || gone {
			return err // a directory removed meanwhile (a calendar deleted) is left out
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		for _, e := range entries {
			name := e.Name()
			if done[name] {
				continue
			}
			done[name] = true
			switch {
			case davNameOK(name) && davControl(name) && e.Type().IsRegular():
				delete(done, name) // read with the others
			case davNameOK(name) && e.Type().IsRegular():
				ok, err := b.file(prefix+name, filepath.Join(dir, name), maxDAVFile)
				if err != nil {
					return err
				}
				if ok {
					st.Files++
					info, _ := e.Info()
					if info != nil {
						st.Bytes += info.Size()
					}
				}
			case davNameOK(name) && e.IsDir() && depth < maxDAVDepth:
				if err := b.davDir(st, filepath.Join(dir, name), prefix+name+"/", depth+1); err != nil {
					return err
				}
			default:
				b.st.Unknown++
			}
		}
		if davReadHook != nil {
			davReadHook(dir)
		}
		after, gone, err := readControls(dir)
		if err != nil || gone {
			return err
		}
		if !maps.EqualFunc(before, after, bytes.Equal) {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(after)) {
			data := after[name]
			if err := b.bytes(prefix+name, data); err != nil {
				return err
			}
			b.st.Files++
			b.st.Bytes += int64(len(data))
			st.Files++
			st.Bytes += int64(len(data))
		}
		return nil
	}
	return errors.New("store: a calendar or contact directory kept changing while it was read; try again")
}

// davEntry maps a backup entry of the calendars or contacts to its path below a storage root, or fails for any
// name that is not one: <kind>/<mailbox>/<name>[/<name>[/<name>]].
func davEntry(tenant, name string) (kind, mailbox, rel string, ok bool) {
	p := strings.Split(name, "/")
	if len(p) < 3 || len(p) > 3+maxDAVDepth || p[0] != BackupCalendars && p[0] != BackupContacts || !ValidStoreID(p[1]) || !ValidStoreID(tenant) {
		return "", "", "", false
	}
	for _, c := range p[2:] {
		if !davNameOK(c) {
			return "", "", "", false
		}
	}
	return p[0], p[1], filepath.Join(append([]string{"accounts", tenant, p[1]}, p[2:]...)...), true
}

// davStage is where a restore puts one kind's account directories until they are checked: a directory in the
// storage's own tmp/ (so the rename into place stays on one file system), named as the storages name a directory
// they are removing, so the storage removes one an interrupted restore left at its next start.
type davStage struct {
	kind, root, dir string
	mailboxes       map[string]bool
	stats           DAVStats
	dirs            map[string]bool
	moved           bool
}

func newDAVStage(kind, root, tenant string) (*davStage, error) {
	if root == "" {
		return nil, fmt.Errorf("store: the backup holds %s; give the restore their root", kind)
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, fmt.Errorf("store: the %s root must be a clean absolute path", kind)
	}
	if _, ok, err := davTenantDir(root, tenant); err != nil {
		return nil, err
	} else if ok {
		return nil, fmt.Errorf("%w (its %s)", ErrTenantExists, kind)
	}
	tmp := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	dir := filepath.Join(tmp, "gone-"+newBlobID())
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return &davStage{kind: kind, root: root, dir: dir, mailboxes: map[string]bool{}, dirs: map[string]bool{}}, nil
}

func (d *davStage) path(rel string) string { return filepath.Join(d.dir, rel) }

// into moves the staged tenant directory into place; back undoes it when a later step fails.
func (d *davStage) into(tenant string) error {
	from := filepath.Join(d.dir, "accounts", tenant)
	if err := os.MkdirAll(from, 0o700); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for dir := range d.dirs {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	if err := syncDir(filepath.Dir(from)); err != nil {
		return err
	}
	accounts := filepath.Join(d.root, "accounts")
	if err := os.MkdirAll(accounts, 0o700); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	dest := filepath.Join(accounts, tenant)
	if err := os.Rename(from, dest); err != nil {
		if _, serr := os.Lstat(dest); serr == nil {
			return fmt.Errorf("%w (its %s)", ErrTenantExists, d.kind)
		}
		return fmt.Errorf("store: %w", err)
	}
	d.moved = true
	return syncDir(accounts)
}

func (d *davStage) back(tenant string) {
	if d.moved {
		_ = os.Rename(filepath.Join(d.root, "accounts", tenant), filepath.Join(d.dir, "accounts", tenant))
		d.moved = false
	}
}

func (d *davStage) mailboxList() []string { return slices.Sorted(maps.Keys(d.mailboxes)) }
