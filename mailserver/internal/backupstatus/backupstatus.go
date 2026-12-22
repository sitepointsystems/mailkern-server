// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package backupstatus is the small file that says how the last backup and the last restore check went (#1719).
// mk-admin backup and verify-backup write it in the store's backups/, and mk-mail reports it on /healthz. It holds
// times, counts and store ids: never an address, a name or an error's text.
package backupstatus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	// Dir and File name the status file under the store's root, also when -out puts the backups elsewhere.
	Dir  = "backups"
	File = "status.json"

	version = 1
	// MaxStoredIDs and MaxReportedIDs bound the failed tenants named in the file and on /healthz, whose readers take
	// 16 KiB at most. Failed counts them all.
	MaxStoredIDs   = 1000
	MaxReportedIDs = 20
	// maxFile is well above a file with MaxStoredIDs ids (about 45 KiB).
	maxFile = 128 << 10
)

// Backup is one run of mk-admin backup over every tenant. OK is that every tenant was backed up.
type Backup struct {
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at"`
	OK       bool      `json:"ok"`
	// Tenants is how many tenants the store has, Failed how many of them were not backed up; FailedIDs names the first.
	Tenants   int      `json:"tenant_count"`
	Failed    int      `json:"failed"`
	FailedIDs []string `json:"failed_ids,omitempty"`
	// Bytes is the size of the backup files this run wrote.
	Bytes int64 `json:"bytes"`
}

// Check is one restore check, a run of mk-admin verify-backup. OK is that the backup restored and every folder loaded.
type Check struct {
	Started  time.Time `json:"started_at"`
	Finished time.Time `json:"finished_at"`
	OK       bool      `json:"ok"`
	Missing  int       `json:"missing"`
	Damaged  int       `json:"damaged"`
}

// Status is the file: the last run of each kind, and the last good one, which a failed run leaves as it is.
type Status struct {
	Version       int     `json:"version"`
	LastBackup    *Backup `json:"last_backup,omitempty"`
	LastGood      *Backup `json:"last_good_backup,omitempty"`
	LastCheck     *Check  `json:"last_check,omitempty"`
	LastGoodCheck *Check  `json:"last_good_check,omitempty"`
}

// The states of a Report.
const (
	StateRecorded   = "recorded"   // the file was read; what it does not hold has not been run
	StateNone       = "none"       // no file: nothing has been recorded yet
	StateUnreadable = "unreadable" // the file cannot be read, or is not a status file
)

// Report is the backups part of /healthz. It has no verdict on the age of a backup: that is the reader's.
type Report struct {
	State         string  `json:"state"`
	LastBackup    *Backup `json:"last_backup,omitempty"`
	LastGood      *Backup `json:"last_good_backup,omitempty"`
	LastCheck     *Check  `json:"last_check,omitempty"`
	LastGoodCheck *Check  `json:"last_good_check,omitempty"`
}

// ReportOf reads the status of the store at root for /healthz, with at most MaxReportedIDs failed ids.
func ReportOf(root string) Report {
	s, err := Read(root)
	if errors.Is(err, fs.ErrNotExist) {
		return Report{State: StateNone}
	}
	if err != nil {
		return Report{State: StateUnreadable}
	}
	if b := s.LastBackup; b != nil && len(b.FailedIDs) > MaxReportedIDs {
		b.FailedIDs = b.FailedIDs[:MaxReportedIDs]
	}
	return Report{State: StateRecorded, LastBackup: s.LastBackup, LastGood: s.LastGood, LastCheck: s.LastCheck, LastGoodCheck: s.LastGoodCheck}
}

// Read reads and checks the status file of the store at root; without one the error is fs.ErrNotExist.
func Read(root string) (Status, error) {
	p := filepath.Join(root, Dir, File)
	// Looked at before it is opened: opening a pipe would wait.
	if info, err := os.Lstat(p); err != nil {
		return Status{}, err
	} else if !info.Mode().IsRegular() {
		return Status{}, errors.New("the backup status is not a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return Status{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return Status{}, err
	}
	if len(data) > maxFile {
		return Status{}, errors.New("the backup status file is too large")
	}
	var s Status
	if err := json.Unmarshal(data, &s); err != nil {
		return Status{}, fmt.Errorf("the backup status file: %w", err)
	}
	if !s.valid() {
		return Status{}, errors.New("the backup status file does not hold a status of this version")
	}
	return s, nil
}

func (s Status) valid() bool {
	for _, b := range []*Backup{s.LastBackup, s.LastGood} {
		if b == nil {
			continue
		}
		if b.Started.IsZero() || b.Finished.IsZero() || b.Tenants < 0 || b.Failed < 0 || b.Bytes < 0 || len(b.FailedIDs) > MaxStoredIDs {
			return false
		}
		for _, id := range b.FailedIDs {
			if !store.ValidStoreID(id) {
				return false
			}
		}
	}
	for _, c := range []*Check{s.LastCheck, s.LastGoodCheck} {
		if c != nil && (c.Started.IsZero() || c.Finished.IsZero() || c.Missing < 0 || c.Damaged < 0) {
			return false
		}
	}
	return s.Version == version && (s.LastGood == nil || s.LastGood.OK) && (s.LastGoodCheck == nil || s.LastGoodCheck.OK)
}

// RecordBackup records a run over every tenant. failed are the store ids of the tenants not backed up.
func RecordBackup(root string, b Backup, failed []string) error {
	b.Started, b.Finished = whole(b.Started), whole(b.Finished)
	b.Failed = len(failed)
	b.FailedIDs = failed[:min(len(failed), MaxStoredIDs)]
	return update(root, func(s *Status) {
		s.LastBackup = &b
		if b.OK {
			s.LastGood = &b
		}
	})
}

// RecordCheck records a restore check.
func RecordCheck(root string, c Check) error {
	c.Started, c.Finished = whole(c.Started), whole(c.Finished)
	return update(root, func(s *Status) {
		s.LastCheck = &c
		if c.OK {
			s.LastGoodCheck = &c
		}
	})
}

func whole(t time.Time) time.Time { return t.UTC().Truncate(time.Second) }

// update reads the status, changes it and puts it in place whole. A file that cannot be read is replaced, or no run
// would ever be recorded again. There is no lock: a backup and a check that end within the same few milliseconds may
// lose one of the two records, until the next run.
func update(root string, change func(*Status)) error {
	// never make a store that is not there
	if info, err := os.Stat(root); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("no store at %s", root)
	}
	dir := filepath.Join(root, Dir)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	s, err := Read(root)
	if err != nil {
		s = Status{}
	}
	s.Version = version
	change(&s)
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".status-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone already once it is renamed
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, File))
	}
	if err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
