// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package trace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The events set aside (#2358): one the control plane fails on every time, while it takes others, would hold up its
// segment for ever. The shipper moves it here, a file each, readable only by mk-mail like the journal, so a person can
// see what was wrong with it. Nothing sends them again.
const (
	asideDir    = "aside"
	asideSuffix = ".json"
	// AsideAge is how long one is kept: as long as the control plane keeps the platform's own trace.
	AsideAge = 30 * 24 * time.Hour
	// MaxAside is how many are kept; past it the oldest go.
	MaxAside = 1000
)

// SetAside keeps e in the journal's aside directory. The same event again is the same file.
func (j *Journal) SetAside(e Entry) error {
	if err := checkFields(e.TraceID, e.Seq, e.At, e.Name, e.Tenant, e.Address); err != nil {
		return err // its trace id is the file's name
	}
	body, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	dir := filepath.Join(j.cfg.Dir, asideDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	name := filepath.Join(dir, fmt.Sprintf("%s-%d%s", e.TraceID, e.Seq, asideSuffix))
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	_, err = f.Write(append(body, '\n'))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	j.pruneAside()
	return nil
}

// pruneAside removes the events set aside over AsideAge ago, and the oldest past MaxAside.
func (j *Journal) pruneAside() {
	dir := filepath.Join(j.cfg.Dir, asideDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // none was ever set aside
	}
	type file struct {
		name string
		at   time.Time
	}
	var files []file
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), asideSuffix) {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, file{e.Name(), info.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b file) int { return b.at.Compare(a.at) }) // newest first
	oldest := j.now().Add(-AsideAge)
	for i, f := range files {
		if i >= MaxAside || f.at.Before(oldest) {
			if err := os.Remove(filepath.Join(dir, f.name)); err != nil && j.log != nil {
				j.log.Warn("a trace event set aside cannot be removed", "file", f.name, "error", err.Error())
			}
		}
	}
}
