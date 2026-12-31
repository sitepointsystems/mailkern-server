// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

// A device's Sync state for one collection (work item #779), kept in its device state (state.go) by folder key. It
// is what the device knows at its sync key, so the next Sync can say what changed:
//
//   - Known: the UIDs of the messages the device holds, as ranges ("1-40,42"). A known UID that is gone (or marked
//     \Deleted) is a Delete; one that fell out of the filter's window a SoftDelete; a message in the window that is not
//     known an Add, the newest first.
//   - ModSeq: every flag change up to this modseq has been sent. A known message with a higher modseq is a Change,
//     unless the modseq is the one the device's own change gave it (Echo).
//   - Prev: the same three at the sync key before, so a device whose answer was lost and that asks again with its
//     old key is answered from there. AddsAt are the drafts the request that made Key added, by ClientId, so a
//     repeated Add is not made twice.
//   - The options the device sent (filter, body preferences, MIME support): a later Sync may leave them out. The
//     options of a Sync that only fetches items are for that answer and are not kept (#2622).
//
// The UIDs are those of the folder's UIDVALIDITY; a folder made again under the same name is another folder key.

// Limits of the mail state.
const (
	maxCollections = 2 * maxIDs // collection states of one device
	maxBodyPrefs   = 4
	maxEcho        = 1000
	maxAddsAt      = 100
	maxClientID    = 64
)

type collState struct {
	Key     uint64            `json:"key"`
	Counter uint64            `json:"counter"`
	Known   string            `json:"known,omitempty"`
	ModSeq  uint64            `json:"modseq,omitempty"`
	Echo    map[string]uint64 `json:"echo,omitempty"`
	Prev    *collSnap         `json:"prev,omitempty"`
	AddsAt  map[string]string `json:"adds_at,omitempty"`
	Opts    syncOptions       `json:"opts"`
	// Items are the contacts or events a device has in a collection of the address books or calendars (pim.go,
	// #780): their JMAP ids with a short form of their ETags. Supported are the elements the device said it
	// supports there ([MS-ASCMD] 2.2.3.168); none said is all of them.
	Items     map[string]string `json:"items,omitempty"`
	Supported []string          `json:"supported,omitempty"`
}

type collSnap struct {
	Key    uint64            `json:"key"`
	Known  string            `json:"known,omitempty"`
	ModSeq uint64            `json:"modseq,omitempty"`
	Echo   map[string]uint64 `json:"echo,omitempty"`
	Items  map[string]string `json:"items,omitempty"`
}

// syncOptions are a collection's Options as the device last sent them.
type syncOptions struct {
	Filter       int        `json:"filter,omitempty"`
	Body         []bodyPref `json:"body,omitempty"`
	MIMESupport  int        `json:"mime,omitempty"`
	Conversation bool       `json:"conv,omitempty"`
}

// bodyPref is one BodyPreference ([MS-ASAIRS] 2.2.2.7).
type bodyPref struct {
	Type       int   `json:"t"`
	Truncation int64 `json:"n,omitempty"` // 0: none
	AllOrNone  bool  `json:"a,omitempty"`
	Preview    int   `json:"p,omitempty"`
}

// lastSync is a device's last full Sync request: its collections by folder key, and the window sizes.
type lastSync struct {
	Collections []lastColl `json:"c"`
	Window      int        `json:"w,omitempty"`
}

type lastColl struct {
	Key    string `json:"k"`
	Window int    `json:"w,omitempty"`
}

func (cs *collState) check() error {
	if _, err := parseUIDSet(cs.Known); err != nil {
		return err
	}
	if cs.Prev != nil {
		if _, err := parseUIDSet(cs.Prev.Known); err != nil {
			return err
		}
	}
	if len(cs.Echo) > maxEcho || len(cs.AddsAt) > maxAddsAt || len(cs.Opts.Body) > maxBodyPrefs || len(cs.Items) > maxItems ||
		cs.Prev != nil && len(cs.Prev.Items) > maxItems || len(cs.Supported) > 100 {
		return errors.New("eas: the device state: a collection over its limits")
	}
	return nil
}

// maxItems bounds the contacts or events of one collection in a device's state.
const maxItems = 100_000

// base is the snapshot at the sync key the device sent, or false for a key that is neither the current one nor the one
// before. Key 0 is an empty snapshot.
func (cs *collState) base(key uint64) (collSnap, bool) {
	switch {
	case key == 0:
		return collSnap{}, true
	case key == cs.Key:
		return collSnap{Key: cs.Key, Known: cs.Known, ModSeq: cs.ModSeq, Echo: cs.Echo, Items: cs.Items}, true
	case cs.Prev != nil && key == cs.Prev.Key:
		return *cs.Prev, true
	}
	return collSnap{}, false
}

// advance gives a new sync key at which the device knows next, coming from the snapshot from.
func (cs *collState) advance(from, next collSnap) uint64 {
	cs.Counter++
	if from.Key == 0 {
		cs.Prev = nil
	} else {
		p := from
		cs.Prev = &p
	}
	cs.Key, cs.Known, cs.ModSeq, cs.Echo, cs.Items = cs.Counter, next.Known, next.ModSeq, next.Echo, next.Items
	return cs.Key
}

// uidSet is a sorted set of UIDs without repeats.
type uidSet []uint32

func (s uidSet) has(uid uint32) bool {
	_, ok := slices.BinarySearch(s, uid)
	return ok
}

func (s uidSet) without(gone map[uint32]bool) uidSet {
	if len(gone) == 0 {
		return s
	}
	out := make(uidSet, 0, len(s))
	for _, u := range s {
		if !gone[u] {
			out = append(out, u)
		}
	}
	return out
}

func (s uidSet) with(add []uint32) uidSet {
	if len(add) == 0 {
		return s
	}
	out := append(slices.Clone(s), add...)
	slices.Sort(out)
	return slices.Compact(out)
}

// String writes the set as ranges: "1-40,42".
func (s uidSet) String() string {
	var b strings.Builder
	for i := 0; i < len(s); {
		j := i
		for j+1 < len(s) && s[j+1] == s[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatUint(uint64(s[i]), 10))
		if j > i {
			b.WriteByte('-')
			b.WriteString(strconv.FormatUint(uint64(s[j]), 10))
		}
		i = j + 1
	}
	return b.String()
}

var errUIDSet = errors.New("eas: the device state: a bad UID set")

// parseUIDSet reads what String writes, strictly: ascending, not overlapping, at most maxSetUIDs UIDs.
func parseUIDSet(s string) (uidSet, error) {
	if s == "" {
		return nil, nil
	}
	var out uidSet
	last := uint64(0)
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.ParseUint(lo, 10, 32)
		if err != nil || a == 0 || a <= last || (len(lo) > 1 && lo[0] == '0') {
			return nil, errUIDSet
		}
		b := a
		if isRange {
			if b, err = strconv.ParseUint(hi, 10, 32); err != nil || b <= a || (len(hi) > 1 && hi[0] == '0') {
				return nil, errUIDSet
			}
		}
		if len(out)+int(b-a+1) > maxSetUIDs {
			return nil, errUIDSet
		}
		for u := a; u <= b; u++ {
			out = append(out, uint32(u))
		}
		last = b
	}
	return out, nil
}

// maxSetUIDs bounds a known set: a folder's messages (ext.MaxMessagesPerFolder).
const maxSetUIDs = 1_000_000
