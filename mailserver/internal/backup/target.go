// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package backup writes the installation's backup sets to a storage target, keeps them for a number of days, and
// reads them back for a restore (work item #1146, docs/OPERATIONS.md "Backup sets"). Go standard library only.
//
// A set is one directory on the target, named by the UTC time it was started (20261215T033000Z), holding one
// gzipped tar per tenant in the store's backup format (internal/store, backup.go: the mail, and the calendars and
// contacts) and, last, set.json: what the set holds, each file's size and SHA-256. A set without its set.json is
// not a set: a run that failed half way never looks like a backup, and it is removed a day later. Files may be
// encrypted (crypt.go) with the installation's backup key; set.json is not, so the sets can be listed without
// the key, and holds nothing but ids, times, counts and sizes.
//
// Retention (Prune): the sets of the last N days are kept, and never fewer than MinSets; older ones are removed
// only after a new set has been written and checked, so a failed day never removes the last good backup.
//
// Targets are a small interface (Target). This file has the local path (a mounted disk, and the tests);
// webdav.go has the Storage Box over WebDAV and s3.go S3-compatible storage; config.go makes one from its JSON
// (TargetConfig) and checks that it works (CheckTarget).
package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotFound is a name the target does not hold.
var ErrNotFound = errors.New("backup: not on the target")

// Entry is one name in a target's listing.
type Entry struct {
	Name string // the last segment
	Dir  bool
	Size int64 // a file's
}

// Target is where backup sets are kept. Names are one or two segments joined by "/" (a set's directory, and a
// file in it); each segment is ValidName.
type Target interface {
	// Put stores what r yields under name, all of it or nothing: a target never lists a name whose content is not
	// complete. A name that exists is replaced. It returns the bytes stored.
	Put(ctx context.Context, name string, r io.Reader) (int64, error)
	// Get opens a file; ErrNotFound when there is none.
	Get(ctx context.Context, name string) (io.ReadCloser, error)
	// List lists what is directly in a directory ("" is the top), sorted by name; a missing directory is empty.
	List(ctx context.Context, dir string) ([]Entry, error)
	// Delete removes a file, or a directory with everything in it; a missing name is not an error.
	Delete(ctx context.Context, name string) error
	// String names the target for logs and errors, without a credential.
	String() string
}

const maxName = 128

// ValidName reports whether s may be one segment of a name on a target: letters, digits, '.', '_' and '-', not
// starting with a punctuation mark, at most 128 bytes.
func ValidName(s string) bool {
	if s == "" || len(s) > maxName {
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

// splitName checks a name of one or two segments.
func splitName(name string, allowTop bool) ([]string, error) {
	if name == "" && allowTop {
		return nil, nil
	}
	parts := strings.Split(name, "/")
	if len(parts) > 2 {
		return nil, fmt.Errorf("backup: %q is not a name on a target", name)
	}
	for _, p := range parts {
		if !ValidName(p) {
			return nil, fmt.Errorf("backup: %q is not a name on a target", name)
		}
	}
	return parts, nil
}

// Local is a target in a directory of this machine: a mounted disk, or the tests'.
type Local struct {
	dir string
}

// NewLocal is a target in dir, a clean absolute path; the directory is made when a set is first written.
func NewLocal(dir string) (*Local, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("backup: a local target is a clean absolute path")
	}
	return &Local{dir: dir}, nil
}

func (l *Local) String() string { return "local " + l.dir }

func (l *Local) path(name string, allowTop bool) (string, error) {
	parts, err := splitName(name, allowTop)
	if err != nil {
		return "", err
	}
	// the target's directory and a set's directory on the way are real directories, not links
	dirs := []string{l.dir}
	if len(parts) == 2 {
		dirs = append(dirs, filepath.Join(l.dir, parts[0]))
	}
	for _, d := range dirs {
		if info, err := os.Lstat(d); err == nil && !info.IsDir() {
			return "", fmt.Errorf("backup: %s is not a directory", d)
		}
	}
	return filepath.Join(append([]string{l.dir}, parts...)...), nil
}

// Put writes into a hidden temporary file beside the name, fsyncs it and renames it into place.
func (l *Local) Put(ctx context.Context, name string, r io.Reader) (int64, error) {
	p, err := l.path(name, false)
	if err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("backup: %w", err)
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	tmp := filepath.Join(dir, ".put-"+hex.EncodeToString(b[:]))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("backup: %w", err)
	}
	n, err := io.Copy(f, ctxReader{ctx, r})
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return n, fmt.Errorf("backup: writing %s: %w", name, err)
	}
	return n, syncDir(dir)
}

func (l *Local) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	p, err := l.path(name, false)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("backup: %s is not a file", name)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	return f, nil
}

func (l *Local) List(ctx context.Context, dir string) ([]Entry, error) {
	p, err := l.path(dir, true)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: %w", err)
	}
	var out []Entry
	for _, e := range entries {
		if !ValidName(e.Name()) {
			continue // a file being written, or not ours
		}
		switch {
		case e.IsDir():
			out = append(out, Entry{Name: e.Name(), Dir: true})
		case e.Type().IsRegular():
			info, err := e.Info()
			if err != nil {
				continue // removed meanwhile
			}
			out = append(out, Entry{Name: e.Name(), Size: info.Size()})
		}
	}
	return out, nil
}

func (l *Local) Delete(ctx context.Context, name string) error {
	p, err := l.path(name, false)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.RemoveAll(p); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return syncDir(filepath.Dir(p))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return err
	}
	return nil
}

// ctxReader stops a copy when its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
