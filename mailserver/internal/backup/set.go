// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The set format.
const (
	SetFormat   = "mailkern-backup-set"
	SetVersion  = 1
	setManifest = "set.json"
	idLayout    = "20060102T150405Z"
	// KindMail is a tenant's gzipped tar in the store's backup format.
	KindMail = "mail"
	// MinSets is the fewest sets retention keeps, however old.
	MinSets = 3
	// DefaultDays is the retention's default number of days (plan decision 8).
	DefaultDays = 14
	// MaxDays bounds the retention: ten years.
	MaxDays = 3650
	// incompleteAge is how old a set without its set.json is before it is removed: older than any run.
	incompleteAge = 24 * time.Hour
	maxManifest   = 16 << 20
)

var errUploadStopped = errors.New("backup: the upload stopped before the end")

// ErrBadSet is a set.json that does not read as one.
var ErrBadSet = errors.New("backup: the set's set.json is not readable as one")

// SetFile is one file of a set.
type SetFile struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Tenant string `json:"tenant,omitempty"`
	// Size and SHA256 are the bytes on the target, as stored (encrypted when the set is).
	Size   int64              `json:"size"`
	SHA256 string             `json:"sha256"`
	Stats  *store.BackupStats `json:"stats,omitempty"`
}

// Set is a set's set.json: what it holds.
type Set struct {
	Format    string    `json:"format"`
	Version   int       `json:"version"`
	ID        string    `json:"id"`
	Created   time.Time `json:"created"`
	Finished  time.Time `json:"finished"`
	Encrypted bool      `json:"encrypted"`
	KeyID     string    `json:"keyId,omitempty"`
	Files     []SetFile `json:"files"`
}

// Size is the bytes of the set's files on the target.
func (s *Set) Size() int64 {
	var n int64
	for _, f := range s.Files {
		n += f.Size
	}
	return n
}

// File is the set's file of a kind and tenant.
func (s *Set) File(kind, tenant string) (SetFile, bool) {
	for _, f := range s.Files {
		if f.Kind == kind && f.Tenant == tenant {
			return f, true
		}
	}
	return SetFile{}, false
}

// SetTime is the time a set's id names; ok is false for a name that is not a set's.
func SetTime(id string) (time.Time, bool) {
	t, err := time.Parse(idLayout, id)
	return t, err == nil && t.Format(idLayout) == id
}

// Source is what a set is made from: the mail store (store.Store opened with store.OpenForBackup).
type Source interface {
	Tenants() ([]string, error)
	BackupTenantWith(tenant string, w io.Writer, opts store.BackupOptions) (store.BackupStats, error)
}

// Options are one run's.
type Options struct {
	Source Source
	// DAV are the calendar and contact roots the tenants' tars carry.
	DAV store.BackupOptions
	// Key encrypts the set; nil writes it as it is (a switch the operator makes for a target of their own).
	Key *Key
	// Days is the retention: sets older than this many days go, MinSets kept whatever their age.
	Days int
	Now  func() time.Time
	Log  *slog.Logger
}

// Result is what a run did.
type Result struct {
	Set    Set
	Pruned []string // the sets retention removed
	// PruneErr is a removal that failed; the new set is good all the same, and the next run tries again.
	PruneErr error
}

// Run writes one set to the target, checks it, and then removes what retention no longer keeps. When anything
// fails before the set is complete and checked, what the run wrote is removed and no older set is touched.
func Run(ctx context.Context, t Target, opts Options) (Result, error) {
	var res Result
	if opts.Source == nil || opts.Log == nil {
		return res, errors.New("backup: a source and a logger are required")
	}
	if opts.Days < 1 || opts.Days > MaxDays {
		return res, fmt.Errorf("backup: keep sets for 1 to %d days", MaxDays)
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	started := now().UTC().Truncate(time.Second)
	set := Set{Format: SetFormat, Version: SetVersion, ID: started.Format(idLayout), Created: started, Files: []SetFile{}}
	if opts.Key != nil {
		set.Encrypted, set.KeyID = true, opts.Key.ID()
	}
	top, err := t.List(ctx, "")
	if err != nil {
		return res, fmt.Errorf("backup: listing %s: %w", t, err)
	}
	if slices.ContainsFunc(top, func(e Entry) bool { return e.Name == set.ID }) {
		return res, fmt.Errorf("backup: a set %s exists on %s", set.ID, t)
	}
	tenants, err := opts.Source.Tenants()
	if err != nil {
		return res, err
	}
	fail := func(err error) (Result, error) {
		// what this run wrote goes; a context that ended gets a fresh one for this
		if derr := t.Delete(context.WithoutCancel(ctx), set.ID); derr != nil {
			opts.Log.Warn("backup: the failed set could not be removed; the next run removes it", "set", set.ID, "error", derr.Error())
		}
		return res, err
	}
	for _, tenant := range tenants {
		f, err := writeTenant(ctx, t, set.ID, tenant, opts)
		if err != nil {
			return fail(fmt.Errorf("backup: tenant %s: %w", tenant, err))
		}
		set.Files = append(set.Files, f)
	}
	set.Finished = now().UTC().Truncate(time.Second)
	manifest, _ := json.MarshalIndent(set, "", "  ")
	if _, err := t.Put(ctx, set.ID+"/"+setManifest, bytes.NewReader(manifest)); err != nil {
		return fail(fmt.Errorf("backup: writing the set's %s: %w", setManifest, err))
	}
	if err := checkWritten(ctx, t, set); err != nil {
		return fail(err)
	}
	res.Set = set
	res.Pruned, res.PruneErr = Prune(ctx, t, now(), opts.Days)
	return res, nil
}

// writeTenant streams one tenant's tar through gzip, the encryption and a hash to the target.
func writeTenant(ctx context.Context, t Target, setID, tenant string, opts Options) (SetFile, error) {
	f := SetFile{Name: KindMail + "-" + tenant + ".tar.gz", Kind: KindMail, Tenant: tenant}
	if opts.Key != nil {
		f.Name += ".enc"
	}
	pr, pw := io.Pipe()
	sum := sha256.New()
	done := make(chan error, 1)
	var stats store.BackupStats
	go func() {
		err := func() error {
			out := io.MultiWriter(pw, sum)
			var w io.Writer = out
			var enc io.WriteCloser
			if opts.Key != nil {
				var err error
				if enc, err = Encrypt(out, *opts.Key); err != nil {
					return err
				}
				w = enc
			}
			zw := gzip.NewWriter(w)
			var err error
			if stats, err = opts.Source.BackupTenantWith(tenant, zw, opts.DAV); err != nil {
				return err
			}
			if err := zw.Close(); err != nil {
				return err
			}
			if enc != nil {
				return enc.Close()
			}
			return nil
		}()
		pw.CloseWithError(err)
		done <- err
	}()
	n, err := t.Put(ctx, setID+"/"+f.Name, pr)
	pr.CloseWithError(errUploadStopped) // the writer stops when the upload stopped early
	werr := <-done
	switch {
	case werr != nil && !errors.Is(werr, errUploadStopped):
		// the store's error is the cause; the upload saw only its end, but an upload it could not abort is said
		var stray *StrayUploadError
		if errors.As(err, &stray) {
			return f, fmt.Errorf("%w; %w", werr, stray)
		}
		return f, werr
	case err != nil:
		return f, err
	case werr != nil:
		return f, werr
	}
	f.Size, f.SHA256, f.Stats = n, hex.EncodeToString(sum.Sum(nil)), &stats
	return f, nil
}

// checkWritten is the check after a write: the target lists every file with the size written, and set.json reads
// back as it was written. (A restore drill of the newest set is the weekly check's.)
func checkWritten(ctx context.Context, t Target, set Set) error {
	entries, err := t.List(ctx, set.ID)
	if err != nil {
		return fmt.Errorf("backup: checking the set: %w", err)
	}
	sizes := map[string]int64{}
	for _, e := range entries {
		if !e.Dir {
			sizes[e.Name] = e.Size
		}
	}
	for _, f := range set.Files {
		if got, ok := sizes[f.Name]; !ok || got != f.Size {
			return fmt.Errorf("backup: checking the set: %s is not on the target with its %d bytes", f.Name, f.Size)
		}
	}
	back, err := ReadSet(ctx, t, set.ID)
	if err != nil {
		return fmt.Errorf("backup: checking the set: %w", err)
	}
	if back.ID != set.ID || len(back.Files) != len(set.Files) {
		return errors.New("backup: checking the set: its set.json does not read back as written")
	}
	return nil
}

// ReadSet reads a set's set.json.
func ReadSet(ctx context.Context, t Target, id string) (Set, error) {
	var s Set
	if _, ok := SetTime(id); !ok {
		return s, fmt.Errorf("backup: %q is not a set", id)
	}
	rc, err := t.Get(ctx, id+"/"+setManifest)
	if err != nil {
		return s, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxManifest+1))
	if err != nil {
		return s, err
	}
	if len(data) > maxManifest {
		return s, fmt.Errorf("%w: larger than its limit", ErrBadSet)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("%w: %v", ErrBadSet, err)
	}
	if s.Format != SetFormat || s.Version != SetVersion || s.ID != id {
		return s, fmt.Errorf("%w: not of format %s %d for %s", ErrBadSet, SetFormat, SetVersion, id)
	}
	for _, f := range s.Files {
		if !ValidName(f.Name) {
			return s, fmt.Errorf("%w: it names a file that cannot be one", ErrBadSet)
		}
	}
	return s, nil
}

// Sets lists the complete sets on the target, newest first, and the names of directories that look like sets but
// have no readable set.json (a run that failed, or one in progress).
func Sets(ctx context.Context, t Target) (sets []Set, incomplete []string, err error) {
	top, err := t.List(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	for _, e := range top {
		if _, ok := SetTime(e.Name); !ok || !e.Dir {
			continue
		}
		s, err := ReadSet(ctx, t, e.Name)
		if err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrBadSet) {
				incomplete = append(incomplete, e.Name)
				continue
			}
			return nil, nil, err
		}
		sets = append(sets, s)
	}
	slices.SortFunc(sets, func(a, b Set) int { return strings.Compare(b.ID, a.ID) })
	return sets, incomplete, nil
}

// Prune removes the sets retention no longer keeps: those older than days, beyond the newest MinSets; and what a
// failed run left once it is a day old. It is called after a new set was written and checked.
func Prune(ctx context.Context, t Target, now time.Time, days int) ([]string, error) {
	if days < 1 || days > MaxDays {
		return nil, fmt.Errorf("backup: keep sets for 1 to %d days", MaxDays)
	}
	sets, incomplete, err := Sets(ctx, t)
	if err != nil {
		return nil, err
	}
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	var gone []string
	for i, s := range sets {
		if i < MinSets || !s.Created.Before(cutoff) {
			continue
		}
		gone = append(gone, s.ID)
	}
	for _, id := range incomplete {
		if at, _ := SetTime(id); now.Sub(at) > incompleteAge {
			gone = append(gone, id)
		}
	}
	slices.Sort(gone)
	var removed []string
	for _, id := range gone {
		if err := t.Delete(ctx, id); err != nil {
			return removed, fmt.Errorf("backup: removing set %s: %w", id, err)
		}
		removed = append(removed, id)
	}
	return removed, nil
}

// Open opens one file of a set for reading, as the store's tar stream: it is downloaded into a temporary file in
// tmpDir first, its size and SHA-256 checked against set.json, then decrypted (with key; ErrNeedKey without one)
// and decompressed as it is read. The caller closes it, which removes the temporary file.
func Open(ctx context.Context, t Target, set Set, f SetFile, key *Key, tmpDir string) (io.ReadCloser, error) {
	if set.Encrypted && key == nil {
		return nil, ErrNeedKey
	}
	if set.Encrypted && key.ID() != set.KeyID {
		return nil, fmt.Errorf("%w: the set's key is %s, this key is %s", ErrWrongKey, set.KeyID, key.ID())
	}
	rc, err := t.Get(ctx, set.ID+"/"+f.Name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tmp, err := os.CreateTemp(tmpDir, "mailkern-restore-*")
	if err != nil {
		return nil, err
	}
	cleanup := func() { tmp.Close(); os.Remove(tmp.Name()) }
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, sum), ctxReader{ctx, rc})
	if err != nil {
		cleanup()
		return nil, err
	}
	if n != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
		cleanup()
		return nil, fmt.Errorf("backup: %s does not match the set's set.json (its size or SHA-256)", f.Name)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, err
	}
	r, err := Reader(tmp, key)
	if err != nil {
		cleanup()
		return nil, err
	}
	return &tempReader{Reader: r, close: cleanup}, nil
}

// Reader reads a backup file as the store's tar stream: decrypted when it is encrypted (ErrNeedKey without a
// key), then decompressed. The gzip stream's own check comes at its end: read it to its end (Drain).
func Reader(r io.Reader, key *Key) (io.Reader, error) {
	br := bufio.NewReader(r)
	start, _ := br.Peek(len(encMagic))
	var plain io.Reader = br
	if IsEncrypted(start) {
		if key == nil {
			return nil, ErrNeedKey
		}
		d, err := Decrypt(br, *key)
		if err != nil {
			return nil, err
		}
		plain = d
	}
	zr, err := gzip.NewReader(plain)
	if err != nil {
		return nil, fmt.Errorf("backup: not a gzipped backup: %w", err)
	}
	return zr, nil
}

type tempReader struct {
	io.Reader
	close func()
}

func (t *tempReader) Close() error { t.close(); return nil }

// Drain reads what is left of a backup file after the store's end marker, so the gzip stream's check (and the
// encryption's last chunk) is read too.
func Drain(r io.Reader) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return fmt.Errorf("backup: the file is damaged after its end marker: %w", err)
	}
	return nil
}

// RestoreTenant restores one tenant from a set into a store (and its calendar and contact roots) that does not hold
// it, and checks it: store.RestoreTenantWith with the calendars' and contacts' checks.
func RestoreTenant(ctx context.Context, t Target, setID, tenant string, key *Key, root string, dav store.RestoreOptions, tmpDir string, log *slog.Logger) (store.RestoreReport, error) {
	set, err := ReadSet(ctx, t, setID)
	if err != nil {
		return store.RestoreReport{}, err
	}
	f, ok := set.File(KindMail, tenant)
	if !ok {
		return store.RestoreReport{}, fmt.Errorf("backup: set %s holds no tenant %s", setID, tenant)
	}
	rc, err := Open(ctx, t, set, f, key, tmpDir)
	if err != nil {
		return store.RestoreReport{}, err
	}
	defer rc.Close()
	return RestoreFrom(root, rc, dav, log)
}

// RestoreFrom restores the store's tar stream r (from Reader or Open) with the calendars' and contacts' checks,
// and reads it to its end.
func RestoreFrom(root string, r io.Reader, dav store.RestoreOptions, log *slog.Logger) (store.RestoreReport, error) {
	if dav.Check == nil {
		dav.Check = CheckDAV
	}
	rep, err := store.RestoreTenantWith(root, r, log, dav)
	if err != nil {
		return rep, err
	}
	return rep, Drain(r)
}
