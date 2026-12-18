// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// A mailbox's settings (work item #794): small JSON documents a mailbox's owner sets over JMAP, kept in the
// mailbox's directory at settings/<name>.json, so they are backed up and restored with its mail and removed with
// it. The names are a fixed list; no name a client gives reaches the file system.
//
//   - "identities": the display name and the signatures of the mailbox's Identities (package jmapd).
//   - "sieve": the mailbox's Sieve scripts, the mail rules run at delivery (package sieve, work item #835).
//   - "push": the mailbox's JMAP push subscriptions (package jmapd, work item #689): where each browser gets its
//     push messages, the browser's keys for them, and whether the subscription is verified.
//   - "vacation": the mailbox's vacation response (package vacation, work item #836): on or off, its dates, its
//     subject and its text and HTML bodies.
//   - "vacation-replies": the senders the vacation response has answered while it is unchanged, with when, so each
//     gets one reply per period (package vacation). Only the delivery writes it.
//   - "acl": the rights the mailbox's folders grant to other mailboxes of its tenant (package acl, M8.2), in the
//     format before "acl2": folder id, then address, then the RFC 4314 rights letters. Only read, by a mailbox
//     without "acl2"; never written.
//   - "acl2": the same rights kept by the grantee's mailbox (package acl, work item #1325): folder id, then the
//     grantee's store id, then the rights letters.
//   - "labels": the mailbox's label list (package labels, work item #1197): each label's id, name, colour and order.
//     The labels themselves are keywords on the messages.
//   - "subscriptions": the senders the mailbox unsubscribed from (package jmapd, work item #1305): each sender's
//     address, when, and which way.
//   - "retention": when the retention sweep first saw the mailbox (package retention, work item #969): Trash and
//     Junk mail indexed before M8.3, which has no time it came into its folder, counts its days from then.

//
// Besides these, each extension (package ext, #1427 S2) has a namespace of its own: "ext-<extension>-<key>"
// (ExtSettingName), backed up and restored with the others. The names are checked by their form, never taken as
// they come. An extension that took over a setting the core kept for it before it was an extension (package ext's
// Legacy, API 1.2) has that name allowed at start (AllowLegacySetting), so the document stays where it was.

// MaxSetting is the largest settings document read or written.
const MaxSetting = 4 << 20

// SettingNames are the core's settings a mailbox may have.
var SettingNames = []string{"identities", "sieve", "push", "vacation", "vacation-replies", "acl", "acl2", "labels", "subscriptions", "apns", "retention"}

// The legacy settings extensions claimed (AllowLegacySetting), sorted.
var (
	legacyMu       sync.RWMutex
	legacySettings []string
)

// CoreSetting reports whether name is one of the core's own settings (SettingNames).
func CoreSetting(name string) bool { return slices.Contains(SettingNames, name) }

// AllowLegacySetting allows name as a setting an extension claimed (package exthost checks the claim's form and that
// it is no core setting). Called at start, before the store is used.
func AllowLegacySetting(name string) {
	legacyMu.Lock()
	defer legacyMu.Unlock()
	if i, found := slices.BinarySearch(legacySettings, name); !found {
		legacySettings = slices.Insert(legacySettings, i, name)
	}
}

// LegacySettingNames are the legacy settings extensions claimed, sorted.
func LegacySettingNames() []string {
	legacyMu.RLock()
	defer legacyMu.RUnlock()
	return slices.Clone(legacySettings)
}

// ValidSettingName reports whether name is one of SettingNames, an extension's setting (ExtSettingName) or a legacy
// setting an extension claimed.
func ValidSettingName(name string) bool {
	if slices.Contains(SettingNames, name) || validExtSetting(name) {
		return true
	}
	legacyMu.RLock()
	defer legacyMu.RUnlock()
	_, found := slices.BinarySearch(legacySettings, name)
	return found
}

// The extension settings' form: "ext-", the extension's name (a lower-case letter, then up to 31 lower-case letters
// and digits, no hyphen), "-", and the key (a lower-case letter or digit, then up to 63 lower-case letters, digits and
// hyphens). The rules are package ext's ValidName and ValidKey.
const (
	extSettingPrefix = "ext-"
	maxExtName       = 32
	maxExtKey        = 64
)

// ExtSettingName is the setting that holds key in extension's namespace, or false when either is not of the form.
func ExtSettingName(extension, key string) (string, bool) {
	if !validExtName(extension) || !validExtKey(key) {
		return "", false
	}
	return extSettingPrefix + extension + "-" + key, true
}

func validExtSetting(name string) bool {
	rest, ok := strings.CutPrefix(name, extSettingPrefix)
	if !ok {
		return false
	}
	extension, key, ok := strings.Cut(rest, "-")
	return ok && validExtName(extension) && validExtKey(key)
}

func validExtName(s string) bool {
	if len(s) == 0 || len(s) > maxExtName || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func validExtKey(s string) bool {
	if len(s) == 0 || len(s) > maxExtKey || s[0] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// extSettingNames are the extension settings a mailbox has, sorted; none when it has no settings yet.
func (s *Store) extSettingNames(mb Mailbox) ([]string, error) {
	dir, err := Path(s.root, Loc{Kind: KindSettings, Mailbox: mb})
	if err != nil {
		return nil, err
	}
	if err := s.realDirs(dir); err != nil {
		return nil, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	var names []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && validExtSetting(name) && e.Type().IsRegular() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// ReadSetting reads one of a mailbox's settings. A mailbox without it gives an error that is fs.ErrNotExist. A link
// or other non-regular file in its place is refused.
func (s *Store) ReadSetting(mb Mailbox, name string) ([]byte, error) {
	p, err := Path(s.root, Loc{Kind: KindSetting, Mailbox: mb, Setting: name})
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
		return nil, errors.New("store: a setting is not a regular file")
	}
	data, err := s.readFile(p, MaxSetting)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return data, nil
}

// WriteSetting replaces one of a mailbox's settings: written in tmp/, fsynced and renamed, so a crash leaves the
// old document or the new one, never a part.
func (s *Store) WriteSetting(mb Mailbox, name string, data []byte) error {
	if len(data) > MaxSetting {
		return errors.New("store: a setting is over its limit")
	}
	if s.gone(mb) {
		return ErrGone
	}
	p, err := Path(s.root, Loc{Kind: KindSetting, Mailbox: mb, Setting: name})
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
