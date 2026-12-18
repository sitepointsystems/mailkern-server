// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A mailbox's scripts, kept in its "sieve" setting (store.ReadSetting): backed up and restored with its mail and
// removed with it. JMAP for Sieve (package jmapd) writes them; the delivery reads the active one.
//
//   - Seq counts the changes; each script records the change that made it and the last that changed it, and a
//     destroyed script leaves its id and change (at most maxTombstones; Floor is the oldest change still known), so
//     SieveScript/changes can answer from any state since Floor.
//   - At most one script is active.

// SettingName is the store setting the scripts are kept in.
const SettingName = "sieve"

const maxTombstones = 256

// Scripts are a mailbox's scripts.
type Scripts struct {
	Version   int         `json:"version"`
	Seq       uint64      `json:"seq"`
	Floor     uint64      `json:"floor"`
	Active    string      `json:"active,omitempty"`
	List      []Stored    `json:"scripts"`
	Destroyed []Tombstone `json:"destroyed,omitempty"`
}

// Stored is one script.
type Stored struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Created uint64 `json:"created"`
	Updated uint64 `json:"updated"`
}

// Tombstone is a destroyed script: its id, the change that destroyed it and the one that made it.
type Tombstone struct {
	ID      string `json:"id"`
	Seq     uint64 `json:"seq"`
	Created uint64 `json:"created"`
}

// BlobID is the JMAP blob id of a script's content: "R" and 32 hex characters of its SHA-256.
func BlobID(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "R" + hex.EncodeToString(sum[:16])
}

// Load reads a mailbox's scripts; a mailbox without any has none. A setting that cannot be read is an error.
func Load(st *store.Store, mb store.Mailbox) (Scripts, error) {
	data, err := st.ReadSetting(mb, SettingName)
	if errors.Is(err, fs.ErrNotExist) {
		return Scripts{Version: 1}, nil
	}
	if err != nil {
		return Scripts{}, err
	}
	var s Scripts
	if err := json.Unmarshal(data, &s); err != nil {
		return Scripts{}, fmt.Errorf("sieve: the scripts setting: %w", err)
	}
	if s.Version != 1 {
		return Scripts{}, fmt.Errorf("sieve: the scripts setting has version %d", s.Version)
	}
	return s, nil
}

// Save writes a mailbox's scripts.
func Save(st *store.Store, mb store.Mailbox, s Scripts) error {
	s.Version = 1
	if len(s.Destroyed) > maxTombstones {
		cut := len(s.Destroyed) - maxTombstones
		s.Floor = max(s.Floor, s.Destroyed[cut-1].Seq)
		s.Destroyed = append([]Tombstone(nil), s.Destroyed[cut:]...)
	}
	if s.List == nil {
		s.List = []Stored{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	return st.WriteSetting(mb, SettingName, buf.Bytes())
}

// ActiveScript is the active script, if there is one.
func (s Scripts) ActiveScript() (Stored, bool) {
	if s.Active == "" {
		return Stored{}, false
	}
	for _, sc := range s.List {
		if sc.ID == s.Active {
			return sc, true
		}
	}
	return Stored{}, false
}
