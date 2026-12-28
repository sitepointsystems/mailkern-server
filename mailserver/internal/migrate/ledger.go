// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The ledger of an import (store.ReadImportLog, store.AppendImportLog): one JSON object a line, appended and made
// durable before the engine goes on, so a restart picks up where the last line left it.
//
//	{"m":"<blob>","n":<bytes>}       a message is in the mailbox (n: its size)
//	{"x":"<blob>"}                   a message the source cannot give, or the store cannot take: not asked for again
//	{"r":"<blob>"}                   a run in which the source refused a message while it gave another (Refused); after
//	                                  MaxRefusals such lines the message gets its "x" line (#1133)
//	{"c":"<folder id>","v":"<cursor>"}  a folder's listing is read up to the cursor
//	{"d":"<folder id>"}              a folder's listing is read to its end
//	{"m":"<blob>","n":<bytes>,"k":["<key>",...],"f":<flags+1>}  a message of a dedupe job (Job.Dedupe), with its keys
//	                                  (keyHash) and the flags it came with (none: an entry from before #1033)
//	{"m":"<blob>","n":<bytes>,"a":"<part>"}  a message of a part of the source other than the mailbox itself
//	                                  (Folder.Part, such as the Online Archive, #1117), counted apart as well
//	{"u":"<blob>","k":["<key>",...]}  a message that is in the mailbox already from another folder: not asked for
//	                                  again, and not counted (without "k", from another origin of the family: family.go); with "p":"<blob>" the message here it is (#1033)
//
// A blob is the store's id of the imported message, derived from the mailbox, the origin and the source's id of the
// message (blobID), so the ledger holds no source id of a message and the same message always gets the same file. The
// ledger belongs to the mailbox and the origin (the source and its account), not to one import: a second import of
// the same account into the same mailbox skips what the first brought over. A last line without its newline is what a
// crash left and is dropped; any other line that does not read stops the import (ledger_damaged), never a guess.

type entry struct {
	M string   `json:"m,omitempty"`
	N int64    `json:"n,omitempty"`
	X string   `json:"x,omitempty"`
	C string   `json:"c,omitempty"`
	V string   `json:"v,omitempty"`
	D string   `json:"d,omitempty"`
	U string   `json:"u,omitempty"`
	K []string `json:"k,omitempty"`
	F int      `json:"f,omitempty"`
	P string   `json:"p,omitempty"`
	R string   `json:"r,omitempty"`
	A string   `json:"a,omitempty"`
}

// MaxRefusals is the number of runs in which the source refuses a message (Refused), each time while it gave another
// one, after which the message is left out.
const MaxRefusals = 3

// ErrLedgerDamaged is a ledger with a line that does not read.
var ErrLedgerDamaged = errors.New("migrate: the import's ledger is damaged")

type ledger struct {
	st  *store.Store
	mb  store.Mailbox
	key string

	// mu is held by every method, and by the engine from a dedupe job's look at the keys to the message's entry, so a
	// message put in meanwhile from here (Engine.Adopt) is never stored twice.
	mu sync.Mutex

	have    map[string]bool   // blobs imported, skipped or held already
	keys    map[string]string // the dedupe keys of the messages imported (keyHash), and the message each is of
	alias   map[string]string // the blobs of another folder's copies, and the message here each is
	flags   map[string]int    // the messages of a dedupe job, with the flags they came with + 1, or 0 when not known
	cursor  map[string]string
	done    map[string]bool
	msgs    int64
	bytes   int64
	skipped int
	left    map[string]bool // the blobs skipped
	refused map[string]int  // the runs that refused a blob
	givenUp int             // the blobs skipped because MaxRefusals runs refused them
	// parts are the messages counted in msgs that came from a part of the source other than the mailbox itself
	parts int64
}

// ledgerKey names an origin's ledger in a mailbox.
func ledgerKey(mb store.Mailbox, origin string) string {
	sum := sha256.Sum256([]byte("mailkern import ledger v1\x00" + mb.Tenant + "\x00" + mb.ID + "\x00" + origin))
	return hex.EncodeToString(sum[:16])
}

// blobID is the store's id of one source message imported into a mailbox from an origin.
func blobID(mb store.Mailbox, origin, messageID string) string {
	sum := sha256.Sum256([]byte("mailkern import v1\x00" + mb.Tenant + "\x00" + mb.ID + "\x00" + origin + "\x00" + messageID))
	return hex.EncodeToString(sum[:16])
}

func openLedger(st *store.Store, mb store.Mailbox, origin string) (*ledger, error) {
	l := &ledger{st: st, mb: mb, key: ledgerKey(mb, origin)}
	data, err := st.ReadImportLog(mb, l.key)
	if err != nil {
		return nil, err
	}
	if err := l.load(data); err != nil {
		return nil, err
	}
	return l, nil
}

// load reads a ledger's lines into l.
func (l *ledger) load(data []byte) error {
	l.have, l.keys, l.cursor, l.done = map[string]bool{}, map[string]string{}, map[string]string{}, map[string]bool{}
	l.alias, l.flags = map[string]string{}, map[string]int{}
	l.left, l.refused = map[string]bool{}, map[string]int{}
	l.msgs, l.bytes, l.skipped, l.givenUp, l.parts = 0, 0, 0, 0, 0
	for n := 1; len(data) > 0; n++ {
		line, rest, whole := bytes.Cut(data, []byte("\n"))
		data = rest
		if !whole {
			break // torn by a crash
		}
		var e entry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil || dec.More() || !l.apply(e) {
			return fmt.Errorf("%w: line %d", ErrLedgerDamaged, n)
		}
	}
	return nil
}

// apply takes one line; false when it is not one of the forms.
func (l *ledger) apply(e entry) bool {
	if len(e.K) > MaxKeys {
		return false
	}
	for _, k := range e.K {
		if len(k) != 32 || !store.ValidBlobID(k) {
			return false
		}
	}
	if e.A != "" && (e.M == "" || len(e.A) > maxPartName) {
		return false // a part goes with a message only
	}
	if e.R != "" {
		if e.M != "" || e.N != 0 || e.X != "" || e.C != "" || e.V != "" || e.D != "" || e.U != "" || e.K != nil || e.F != 0 || e.P != "" || !store.ValidBlobID(e.R) {
			return false // a refusal goes alone
		}
		l.refused[e.R]++
		return true
	}
	switch {
	case e.M != "" && e.X == "" && e.C == "" && e.V == "" && e.D == "" && e.U == "":
		if !store.ValidBlobID(e.M) || e.N < 0 || e.F < 0 || e.F > 256 || e.P != "" {
			return false
		}
		if !l.have[e.M] {
			l.have[e.M] = true
			l.msgs++
			l.bytes += e.N
			if e.A != "" {
				l.parts++
			}
		}
		if e.K != nil || e.F > 0 {
			l.flags[e.M] = e.F
		}
		for _, k := range e.K {
			if l.keys[k] == "" {
				l.keys[k] = e.M
			}
		}
	case e.U != "" && e.M == "" && e.N == 0 && e.X == "" && e.C == "" && e.V == "" && e.D == "" && e.F == 0:
		if !store.ValidBlobID(e.U) || e.P != "" && !store.ValidBlobID(e.P) {
			return false
		}
		l.have[e.U] = true
		primary := e.P
		if primary == "" {
			primary = l.holder(e.K)
		}
		if primary != "" && primary != e.U {
			l.alias[e.U] = primary
			for _, k := range e.K {
				if l.keys[k] == "" {
					l.keys[k] = primary
				}
			}
		}
	case e.K != nil || e.U != "" || e.F != 0 || e.P != "":
		return false // keys, flags and what it is a copy of go with a message only
	case e.X != "" && e.M == "" && e.N == 0 && e.C == "" && e.V == "" && e.D == "":
		if !store.ValidBlobID(e.X) {
			return false
		}
		if !l.have[e.X] {
			l.have[e.X], l.left[e.X] = true, true
			l.skipped++
			if l.refused[e.X] >= MaxRefusals {
				l.givenUp++
			}
		}
	case e.C != "" && e.M == "" && e.N == 0 && e.X == "" && e.D == "":
		if len(e.C) > MaxSourceID || len(e.V) > MaxCursor {
			return false
		}
		l.cursor[e.C] = e.V
	case e.D != "" && e.M == "" && e.N == 0 && e.X == "" && e.C == "" && e.V == "":
		if len(e.D) > MaxSourceID {
			return false
		}
		l.done[e.D] = true
	default:
		return false
	}
	return true
}

func (l *ledger) write(e entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := l.st.AppendImportLog(l.mb, l.key, append(line, '\n')); err != nil {
		return err
	}
	l.apply(e)
	return nil
}

// imported, duplicate, aliased and holder are called with l.mu held.

// imported notes a message of an import, or with keys or flags one of a dedupe job; part is the source's part it came
// from (Folder.Part), "" for the mailbox itself.
func (l *ledger) imported(blob string, size int64, keys []string, flags int, part string) error {
	return l.write(entry{M: blob, N: size, K: keys, F: flags, A: part})
}

func (l *ledger) duplicate(blob string, keys []string) error { return l.write(entry{U: blob, K: keys}) }

// aliased notes that blob, a message id of the source, is the message primary here.
func (l *ledger) aliased(blob, primary string) error {
	if l.have[blob] && l.alias[blob] == primary {
		return nil
	}
	return l.write(entry{U: blob, P: primary})
}

// holder is the message in the mailbox that has one of the keys, "" for none.
func (l *ledger) holder(keys []string) string {
	for _, k := range keys {
		if b := l.keys[k]; b != "" {
			return b
		}
	}
	return ""
}

// The rest take l.mu themselves.

func (l *ledger) skip(blob string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.write(entry{X: blob})
}

// refuse notes a run that refused blob and answers how many have.
func (l *ledger) refuse(blob string) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.write(entry{R: blob}); err != nil {
		return 0, err
	}
	return l.refused[blob], nil
}

// gave reports whether the source gave blob: it is in the ledger, and not as a message left out.
func (l *ledger) gave(blob string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.have[blob] && !l.left[blob]
}

// gaveUp is how many messages were left out because MaxRefusals runs refused them.
func (l *ledger) gaveUp() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.givenUp
}

func (l *ledger) folderDone(id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.write(entry{D: id})
}

func (l *ledger) readTo(id, cursor string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.cursor[id]; ok && c == cursor {
		return nil
	}
	return l.write(entry{C: id, V: cursor})
}

func (l *ledger) holds(blob string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.have[blob]
}

// noteDuplicate notes blob as a copy of a message here that has one of the keys; false when there is none.
func (l *ledger) noteDuplicate(blob string, keys []string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder(keys) == "" {
		return false, nil
	}
	return true, l.duplicate(blob, keys)
}

func (l *ledger) counts() (msgs, bytes int64, skipped int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.msgs, l.bytes, l.skipped
}

// partCount is how many of the messages came from a part other than the mailbox itself.
func (l *ledger) partCount() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.parts
}

// maxPartName is the longest name of a part the ledger takes.
const maxPartName = 64
