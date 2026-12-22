// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// The bounce record of an entry (#1547, decisions B4 and B6 of its plan): which of its recipients are past the
// three-day deadline, so they are never delivered again even when room frees afterwards, and the bounce's own
// trace id, so a repeat after a crash is the same hand-over (the control plane's idempotency key) and never a
// second bounce. It is written next to the entry as <id>.bounce (tmp, fsync, rename, directory fsync) before
// anything is sent, kept by the replay with its entry, removed with it, and an orphan is removed at replay.
//
// The marker .bounce-since holds the time the spool first ran with the bounce: an entry's deadline is counted
// from the later of its receipt and that time, so nothing that waited before the deploy bounces in its first
// three days.

// Bounce reasons: the copy did not fit (5.2.2), the recipient is no longer known here (5.1.1), or its tenant was still
// suspended after thirty days (5.2.1, #1776).
const (
	BounceMailboxFull      = "mailbox_full"
	BounceUnknownRecipient = "unknown_recipient"
	BounceTenantSuspended  = "tenant_suspended"
)

// maxBounceBytes bounds a bounce record on disk.
const maxBounceBytes = 64 << 10

// sinceName is the grace marker's file in the spool directory.
const sinceName = ".bounce-since"

// Bounce is an entry's bounce record.
type Bounce struct {
	// TraceID is the bounce's own trace id, made once.
	TraceID string `json:"trace_id"`
	// Expired names each recipient past the deadline by its index in the envelope's Recipients.
	Expired []Expired `json:"expired"`
	// DecidedAt is when the last of them expired.
	DecidedAt time.Time `json:"decided_at"`
}

// Expired is one recipient past the deadline.
type Expired struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// Has reports whether the recipient at index i is past the deadline.
func (b Bounce) Has(i int) bool {
	return slices.ContainsFunc(b.Expired, func(e Expired) bool { return e.Index == i })
}

// check refuses a record that names an index outside n recipients, one twice, or an unknown reason.
func (b Bounce) check(n int) error {
	if !traceid.Valid(b.TraceID) {
		return errors.New("spool: the bounce record's trace id is not valid")
	}
	if len(b.Expired) == 0 {
		return errors.New("spool: the bounce record names no recipient")
	}
	seen := map[int]bool{}
	for _, e := range b.Expired {
		if e.Index < 0 || e.Index >= n {
			return fmt.Errorf("spool: the bounce record names recipient %d of %d", e.Index, n)
		}
		if seen[e.Index] {
			return fmt.Errorf("spool: the bounce record names recipient %d twice", e.Index)
		}
		seen[e.Index] = true
		if e.Reason != BounceMailboxFull && e.Reason != BounceUnknownRecipient && e.Reason != BounceTenantSuspended {
			return errors.New("spool: the bounce record has an unknown reason")
		}
	}
	return nil
}

func (s *Spool) bouncePath(id string) string    { return filepath.Join(s.cfg.Dir, id+".bounce") }
func (s *Spool) tmpBouncePath(id string) string { return filepath.Join(s.tmpDir(), id+".bounce") }

// ReadBounce returns an entry's bounce record; false when it has none.
func (s *Spool) ReadBounce(id string) (Bounce, bool, error) {
	s.mu.Lock()
	_, ok := s.entries[id]
	s.mu.Unlock()
	if !ok || !ValidID(id) {
		return Bounce{}, false, ErrNoEntry
	}
	data, err := s.fs.ReadFile(s.bouncePath(id), maxBounceBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return Bounce{}, false, nil
	}
	if err != nil {
		return Bounce{}, false, fmt.Errorf("spool: %w", err)
	}
	var b Bounce
	if err := json.Unmarshal(data, &b); err != nil {
		return Bounce{}, false, fmt.Errorf("spool: the bounce record cannot be read: %w", err)
	}
	return b, true, nil
}

// WriteBounce writes (or replaces) an entry's bounce record durably: tmp, fsync, rename, directory fsync. A crash
// before the rename leaves the entry as it was; the replay empties tmp/.
func (s *Spool) WriteBounce(id string, b Bounce) error {
	env, msg, err := s.Read(id)
	if err != nil {
		return err
	}
	_ = msg.Close()
	if err := b.check(len(env.Recipients)); err != nil {
		return err
	}
	b.DecidedAt = b.DecidedAt.UTC()
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tmp := s.tmpBouncePath(id)
	_ = s.fs.Remove(tmp) // a leftover of an attempt in this run
	f, err := s.fs.Create(tmp)
	if err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = s.fs.Remove(tmp)
		return fmt.Errorf("spool: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = s.fs.Remove(tmp)
		return fmt.Errorf("spool: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = s.fs.Remove(tmp)
		return fmt.Errorf("spool: %w", err)
	}
	if err := s.fs.Rename(tmp, s.bouncePath(id)); err != nil {
		_ = s.fs.Remove(tmp)
		return fmt.Errorf("spool: %w", err)
	}
	if err := s.fs.SyncDir(s.cfg.Dir); err != nil {
		return fmt.Errorf("spool: %w", err)
	}
	return nil
}

// BounceSince is the grace marker's time: when this spool first ran with the bounce. It is written once, at the
// first replay that finds none.
func (s *Spool) BounceSince() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.since
}

// readSince reads the grace marker, or writes it with now when there is none. The caller holds s.mu or is the
// replay.
func (s *Spool) readSince() (time.Time, error) {
	path := filepath.Join(s.cfg.Dir, sinceName)
	data, err := s.fs.ReadFile(path, 64)
	if err == nil {
		t, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
		if perr == nil {
			return t.UTC(), nil
		}
		// a damaged marker is written again: the grace starts over, which delays bounces and never hastens one
	} else if !errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, err
	}
	now := s.now().UTC()
	tmp := filepath.Join(s.tmpDir(), sinceName)
	f, err := s.fs.Create(tmp)
	if err != nil {
		return time.Time{}, err
	}
	if _, err := f.Write([]byte(now.Format(time.RFC3339Nano) + "\n")); err != nil {
		_ = f.Close()
		return time.Time{}, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return time.Time{}, err
	}
	if err := f.Close(); err != nil {
		return time.Time{}, err
	}
	if err := s.fs.Rename(tmp, path); err != nil {
		return time.Time{}, err
	}
	if err := s.fs.SyncDir(s.cfg.Dir); err != nil {
		return time.Time{}, err
	}
	return now, nil
}
