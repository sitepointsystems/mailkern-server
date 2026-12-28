// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A family of origins (Job.Family, work item #2219): a shared Microsoft 365 mailbox answers at each of its addresses,
// and nothing Microsoft gives for an address says that two are one mailbox, so each address is an origin of its own.
// What is the same through both is the message. The family's log in the Mailkern mailbox therefore keeps, for each
// message an origin of the family brought, a hash of its Message-ID, the second it was received and the folder it went
// into; a message that another origin of the family brought is not stored again. Copies within one origin are all kept,
// as the source has them, and a message without a Message-ID or a received time is never left out.
//
// The log is one JSON line each, in the mailbox's imports/ directory beside the ledgers:
//
//	{"o":"<origin's ledger key>","k":"<key>"}  the origin brought a message with the key
//	{"h":"<origin's ledger key>"}              what the origin brought before the family had a log is in it too
//
// It reads as a ledger does: a torn last line is dropped, any other line that does not read is ErrLedgerDamaged.

// FamilySource is a Source that knows the cursors of its family's listings: the ledger of an import from before the
// family's log says by them that it is one of the family.
type FamilySource interface {
	OfFamily(cursor string) bool
}

type familyEntry struct {
	O string `json:"o,omitempty"`
	K string `json:"k,omitempty"`
	H string `json:"h,omitempty"`
}

type family struct {
	st   *store.Store
	mb   store.Mailbox
	key  string              // the log's
	own  string              // the ledger key of the origin this run is of
	keys map[string][]string // a message's key, and the origins that brought it
	read map[string]bool     // the origins whose earlier messages are in the log
}

func familyKey(mb store.Mailbox, name string) string { return ledgerKey(mb, "family\x00"+name) }

func openFamily(st *store.Store, mb store.Mailbox, name, origin string) (*family, error) {
	f := &family{st: st, mb: mb, key: familyKey(mb, name), own: ledgerKey(mb, origin), keys: map[string][]string{}, read: map[string]bool{}}
	data, err := st.ReadImportLog(mb, f.key)
	if err != nil {
		return nil, err
	}
	for n := 1; len(data) > 0; n++ {
		line, rest, whole := bytes.Cut(data, []byte("\n"))
		data = rest
		if !whole {
			break // torn by a crash
		}
		var e familyEntry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil || dec.More() || !f.apply(e) {
			return nil, fmt.Errorf("%w: the family's line %d", ErrLedgerDamaged, n)
		}
	}
	return f, nil
}

func (f *family) apply(e familyEntry) bool {
	switch {
	case e.H != "" && e.O == "" && e.K == "" && store.ValidBlobID(e.H):
		f.read[e.H] = true
	case e.H == "" && store.ValidBlobID(e.O) && store.ValidBlobID(e.K):
		if !slices.Contains(f.keys[e.K], e.O) {
			f.keys[e.K] = append(f.keys[e.K], e.O)
		}
	default:
		return false
	}
	return true
}

func (f *family) write(entries ...familyEntry) error {
	var lines []byte
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			return err
		}
		lines = append(append(lines, line...), '\n')
	}
	if len(lines) == 0 {
		return nil
	}
	if err := f.st.AppendImportLog(f.mb, f.key, lines); err != nil {
		return err
	}
	for _, e := range entries {
		f.apply(e)
	}
	return nil
}

// brought notes that this run's origin brought a message with the key; "" is a message without one.
func (f *family) brought(key string) error {
	if key == "" || slices.Contains(f.keys[key], f.own) {
		return nil
	}
	return f.write(familyEntry{O: f.own, K: key})
}

// elsewhere reports whether another origin of the family brought a message with the key.
func (f *family) elsewhere(key string) bool {
	return key != "" && slices.ContainsFunc(f.keys[key], func(o string) bool { return o != f.own })
}

// messageKey is a message's key in the family, "" when it has no Message-ID or no received time to know it by.
func messageKey(messageID string, received time.Time, place string) string {
	if messageID == "" || received.IsZero() {
		return ""
	}
	sum := sha256.Sum256([]byte("mailkern family key v1\x00" + messageID + "\x00" + strconv.FormatInt(received.Unix(), 10) + "\x00" + place))
	return hex.EncodeToString(sum[:16])
}

// placeOf is a mailbox folder's name with the folder of a role, or the one it is below, at the role's default name, so
// it is the same whatever the mailbox calls that folder.
func placeOf(folders []store.FolderInfo, id string) string {
	i := slices.IndexFunc(folders, func(fi store.FolderInfo) bool { return fi.ID == id })
	if i < 0 {
		return ""
	}
	name, place, longest := folders[i].Name, folders[i].Name, 0
	for _, fi := range folders {
		rest, below := strings.CutPrefix(name, fi.Name)
		if d := defaultName[fi.Role]; d != "" && len(fi.Name) > longest && below && (rest == "" || strings.HasPrefix(rest, store.FolderDelimiter)) {
			place, longest = d+rest, len(fi.Name)
		}
	}
	return place
}

// catchUp puts into the log what origins of the family brought before it had one, from their messages that are in the
// mailbox now, once for each origin. own is this run's ledger: one that is empty has nothing earlier.
func (f *family) catchUp(ctx context.Context, h *store.Handle, own *ledger, src FamilySource) error {
	if !f.read[f.own] && len(own.have) == 0 && len(own.cursor) == 0 {
		if err := f.write(familyEntry{H: f.own}); err != nil {
			return err
		}
	}
	names, err := f.st.ImportLogs(f.mb)
	if err != nil {
		return err
	}
	from := map[string]string{} // a message's blob, and the origin that brought it
	var origins []string
	for _, name := range names {
		if name == f.key || f.read[name] {
			continue
		}
		data, err := f.st.ReadImportLog(f.mb, name)
		if err != nil {
			return err
		}
		var l ledger
		if l.load(data) != nil {
			continue // of another kind (contacts, events), or damaged, which its own import says
		}
		shared := false
		for _, c := range l.cursor {
			shared = shared || src.OfFamily(c)
		}
		if !shared {
			continue
		}
		origins = append(origins, name)
		for blob := range l.have {
			from[blob] = name
		}
	}
	if len(origins) == 0 {
		return nil
	}
	folders := h.Folders()
	for _, fi := range folders {
		msgs, err := h.Messages(fi.ID)
		if err != nil {
			return err
		}
		place := placeOf(folders, fi.ID)
		var found []familyEntry
		for _, m := range msgs {
			origin := from[m.Blob]
			if origin == "" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			id, err := storedMessageID(h, m)
			if errors.Is(err, fs.ErrNotExist) {
				continue // expunged meanwhile
			}
			if err != nil {
				return err
			}
			if k := messageKey(id, m.InternalDate, place); k != "" && !slices.Contains(f.keys[k], origin) {
				found = append(found, familyEntry{O: origin, K: k})
			}
		}
		if err := f.write(found...); err != nil {
			return err
		}
	}
	done := make([]familyEntry, 0, len(origins))
	for _, o := range origins {
		done = append(done, familyEntry{H: o})
	}
	return f.write(done...)
}

func storedMessageID(h *store.Handle, m store.Message) (string, error) {
	r, err := h.OpenMessage(m)
	if err != nil {
		return "", err
	}
	defer r.Close()
	return headerMessageID(bufio.NewReaderSize(r, maxHeaderPeek)), nil
}
