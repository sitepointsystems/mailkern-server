// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// What a linked account's write back and sending (package linked, work item #1033) ask of a dedupe job's ledger: which
// message here a message at the source is, a message put in from here, and a message that got a new id at the source
// because it was moved from here. The ledger of a dedupe job is kept open from its first use to Forget, and shared, so
// what is noted here counts for a pull that is running.

// MessageID is the Message-ID of a message, as the dedupe reads it (in lower case, without its angle brackets), "" for
// none.
func MessageID(msg []byte) string { return messageIDIn(msg[:min(len(msg), maxHeaderPeek)]) }

// RankOf is the order a dedupe job reads the folders in: of a message in several, the one it is kept in here.
func RankOf(k Kind) int { return kindRank(k) }

// BlobID is the message here that a source's message id is imported as.
func BlobID(mb store.Mailbox, origin, messageID string) string { return blobID(mb, origin, messageID) }

// shared is the dedupe ledger of an origin in a mailbox, read on first use and kept.
func (e *Engine) shared(mb store.Mailbox, origin string) (*ledger, error) {
	key := ledgerKey(mb, origin)
	e.mu.Lock()
	defer e.mu.Unlock()
	if l := e.ledgers[key]; l != nil {
		return l, nil
	}
	l, err := openLedger(e.store, mb, origin)
	if err != nil {
		return nil, err
	}
	e.ledgers[key] = l
	return l, nil
}

// Forget drops the ledger of an origin from memory; the next use reads it again.
func (e *Engine) Forget(mb store.Mailbox, origin string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.ledgers, ledgerKey(mb, origin))
}

// Adopt puts a message made here into the mailbox's folder of that kind, as one the source will have too: its
// Message-ID is in the ledger, so the source's own copy is not stored again. stored is false, with the message's blob,
// when the source's copy is here already.
func (e *Engine) Adopt(mb store.Mailbox, origin string, kind Kind, msg []byte, date time.Time, flags store.Flag) (blob string, stored bool, err error) {
	id := MessageID(msg)
	if id == "" || roleOf(kind) == "" {
		return "", false, errors.New("migrate: an adopted message needs a Message-ID and a well-known folder")
	}
	l, err := e.shared(mb, origin)
	if err != nil {
		return "", false, err
	}
	h, err := e.store.Open(mb)
	if err != nil {
		return "", false, err
	}
	folder, err := resolve(h, Target{Role: roleOf(kind)})
	if err != nil {
		return "", false, err
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	blob = hex.EncodeToString(b[:])
	keys := []string{keyHash("message-id:" + id)}
	l.mu.Lock()
	defer l.mu.Unlock()
	if held := l.holder(keys); held != "" {
		return held, false, nil
	}
	m, _, err := e.store.ImportMessage(mb, folder, blob, date, flags, int64(len(msg)), bytes.NewReader(msg))
	if err != nil {
		return "", false, err
	}
	if err := l.imported(blob, m.Size, keys, int(flags)+1, ""); err != nil {
		return "", false, err
	}
	return blob, true, nil
}

// Alias notes that the source's message id is, from now on, also the message primary here.
func (e *Engine) Alias(mb store.Mailbox, origin, messageID, primary string) error {
	l, err := e.shared(mb, origin)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.aliased(blobID(mb, origin, messageID), primary)
}

// Known is what the ledger says of a message at the source, by its BlobID: the message here it is, and whether the
// ledger knows it at all (one skipped is known and is no message here).
func (e *Engine) Known(mb store.Mailbox, origin string, blobs []string) (primary []string, known []bool, err error) {
	l, err := e.shared(mb, origin)
	if err != nil {
		return nil, nil, err
	}
	primary, known = make([]string, len(blobs)), make([]bool, len(blobs))
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, b := range blobs {
		known[i] = l.have[b]
		if p := l.alias[b]; p != "" {
			primary[i] = p
		} else if _, ok := l.flags[b]; ok {
			primary[i] = b
		}
	}
	return primary, known, nil
}

// Came is the flags a message of the dedupe job came with; known is false when the ledger does not say, held false
// for a message here that did not come from the source.
func (e *Engine) Came(mb store.Mailbox, origin string) (func(blob string) (flags store.Flag, known, held bool), error) {
	l, err := e.shared(mb, origin)
	if err != nil {
		return nil, err
	}
	return func(blob string) (store.Flag, bool, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		f, held := l.flags[blob]
		if f == 0 {
			return 0, false, held
		}
		return store.Flag(f - 1), true, held
	}, nil
}

// placement is where a run put the source's folders, by the source's folder id, and what each of the source's folders
// is for; whole when the run placed every one of them.
type placement struct {
	folders map[string]string
	kinds   map[string]Kind
	whole   bool
}

// Placed is where the runs put the folders of the source: the mailbox's folder, by the source's folder id; and the
// kind of every folder the source listed, placed or not. whole is true when the last run that ended placed every
// folder and no run is under way, or when one is under way and the one before it did: it keeps that placement until
// it ends. Otherwise folders holds those placed so far, and what is in the others is not known yet.
func (e *Engine) Placed(mb store.Mailbox, origin string) (folders map[string]string, kinds map[string]Kind, whole bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.placed[ledgerKey(mb, origin)]
	return maps.Clone(p.folders), maps.Clone(p.kinds), p.whole
}

// publish makes what this run placed so far the placement of its origin. Until the run ends, a whole placement of the
// run before stays; at its end the run's own replaces it, whole or not.
func (r *run) publish(whole, end bool) {
	p := placement{folders: maps.Clone(r.placed), kinds: map[string]Kind{}, whole: whole}
	for _, m := range r.mapped {
		p.kinds[m.Folder.ID] = m.Folder.Kind
	}
	key := ledgerKey(r.job.Mailbox, r.job.Origin)
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	if !end && r.e.placed[key].whole {
		return
	}
	r.e.placed[key] = p
}
