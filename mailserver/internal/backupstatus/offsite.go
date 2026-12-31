// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backupstatus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"
)

const (
	// OffsiteFile is the file beside File in which the script that copies the backups off the server says how that went
	// (#1720; docs/OPERATIONS.md, "The off-site copy"). mk-mail only reads it: it has no access to the copy.
	OffsiteFile = "offsite.json"

	offsiteVersion = 1
	// maxOffsiteFile is well above a file with every field, about 300 bytes.
	maxOffsiteFile = 4 << 10
	// offsiteSkew is how far ahead of this clock a time may be. One further ahead would look fresh for as long.
	offsiteSkew = 5 * time.Minute
	// offsiteTime is the only form of a time in the file: UTC, whole seconds.
	offsiteTime = "2006-01-02T15:04:05Z"
)

// Copy is one run of the off-site copy. BackupFinished is when the backup in that copy ended, nil when the copy holds
// no backup of every tenant, and always nil for a failed copy.
type Copy struct {
	Finished       time.Time  `json:"finished_at"`
	OK             bool       `json:"ok"`
	BackupFinished *time.Time `json:"backup_finished_at"`
}

// Offsite is the offsite part of a Report. Its states are a Report's: StateNone is that no script has said anything.
type Offsite struct {
	State    string `json:"state"`
	LastCopy *Copy  `json:"last_copy,omitempty"`
	LastGood *Copy  `json:"last_good_copy,omitempty"`
}

// OffsiteOf reads the off-site copy's file of the store at root.
func OffsiteOf(root string, now time.Time) Offsite {
	data, err := readSmall(root, OffsiteFile, maxOffsiteFile)
	if errors.Is(err, fs.ErrNotExist) {
		return Offsite{State: StateNone}
	}
	if err == nil {
		var o Offsite
		if o, err = parseOffsite(data, now); err == nil {
			return o
		}
	}
	return Offsite{State: StateUnreadable}
}

// parseOffsite reads the file's text. Every field must be there and right: the file is written by a script, and half of
// one must never pass for a good copy.
func parseOffsite(data []byte, now time.Time) (Offsite, error) {
	type run struct {
		Finished       string  `json:"finished_at"`
		OK             *bool   `json:"ok"`
		BackupFinished *string `json:"backup_finished_at"`
	}
	var f struct {
		Version  int  `json:"version"`
		LastCopy *run `json:"last_copy"`
		LastGood *run `json:"last_good_copy"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return Offsite{}, err
	}
	if f.Version != offsiteVersion || f.LastCopy == nil {
		return Offsite{}, errors.New("not an off-site copy's file of this version")
	}
	parse := func(r *run) (*Copy, error) {
		if r == nil {
			return nil, nil
		}
		if r.OK == nil {
			return nil, errors.New("no result")
		}
		c := &Copy{OK: *r.OK}
		var err error
		if c.Finished, err = parseOffsiteTime(r.Finished, now); err != nil {
			return nil, err
		}
		if r.BackupFinished != nil {
			b, err := parseOffsiteTime(*r.BackupFinished, now)
			if err != nil {
				return nil, err
			}
			if !c.OK || b.After(c.Finished) {
				return nil, errors.New("a backup in a failed copy, or newer than its copy")
			}
			c.BackupFinished = &b
		}
		return c, nil
	}
	o := Offsite{State: StateRecorded}
	var err error
	if o.LastCopy, err = parse(f.LastCopy); err != nil {
		return Offsite{}, err
	}
	if o.LastGood, err = parse(f.LastGood); err != nil {
		return Offsite{}, err
	}
	switch g := o.LastGood; {
	case g == nil && o.LastCopy.OK, g != nil && !g.OK:
		return Offsite{}, errors.New("the last good copy is missing or not good")
	case g != nil && o.LastCopy.OK && (!g.Finished.Equal(o.LastCopy.Finished) || !sameTime(g.BackupFinished, o.LastCopy.BackupFinished)):
		return Offsite{}, errors.New("the last copy is good and not the last good one")
	case g != nil && g.Finished.After(o.LastCopy.Finished):
		return Offsite{}, errors.New("the last good copy is newer than the last one")
	}
	return o, nil
}

func parseOffsiteTime(s string, now time.Time) (time.Time, error) {
	t, err := time.Parse(offsiteTime, s)
	if err != nil {
		return time.Time{}, err
	}
	// time.Parse also takes fractions of a second
	if t.Format(offsiteTime) != s || t.Year() < 2000 || t.After(now.Add(offsiteSkew)) {
		return time.Time{}, fmt.Errorf("not a time of a copy: %.40q", s)
	}
	return t, nil
}

func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}
