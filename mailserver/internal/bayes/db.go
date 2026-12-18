package bayes

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"slices"
)

// MaxTokensCeiling is the most tokens one tenant's database may hold, whatever Settings say: 1,000,000 tokens
// are a 16 MB file.
const MaxTokensCeiling = 1_000_000

// entry is one token and the number of trained spam and ham messages that held it. An entry is never kept with
// both counts at zero.
type entry struct {
	tok       Token
	spam, ham uint32
}

// DB is one tenant's token database: the messages trained of each kind, the tokens, sorted by value, and the
// ledger of the messages taught (ledger.go). It is not safe for use from several goroutines; Tenants guards it.
type DB struct {
	spam, ham uint32
	entries   []entry
	ledger    ledger
}

// NewDB is an empty database.
func NewDB() *DB { return &DB{ledger: newLedger()} }

// Messages are the numbers of spam and ham messages trained.
func (d *DB) Messages() (spam, ham int) { return int(d.spam), int(d.ham) }

// Len is the number of tokens held.
func (d *DB) Len() int { return len(d.entries) }

// counts gives a token's spam and ham counts; zero when it is not held.
func (d *DB) counts(t Token) (spam, ham uint32) {
	if i, ok := slices.BinarySearchFunc(d.entries, t, func(e entry, t Token) int { return cmp.Compare(e.tok, t) }); ok {
		return d.entries[i].spam, d.entries[i].ham
	}
	return 0, 0
}

// Learn trains one message, spam or ham: its message count and each of its distinct tokens' counts go up by one,
// stopping at the largest count rather than wrapping. At most MaxMessageTokens tokens are taken.
func (d *DB) Learn(tokens []Token, spam bool) {
	d.change(tokens, spam, +1)
}

// Unlearn takes back a message trained before as spam or ham (a user who moves it out of Junk again): the counts
// go down by one, stopping at zero, and a token with both counts at zero is dropped.
func (d *DB) Unlearn(tokens []Token, spam bool) {
	d.change(tokens, spam, -1)
}

func (d *DB) change(tokens []Token, spam bool, by int) {
	if spam {
		d.spam = add(d.spam, by)
	} else {
		d.ham = add(d.ham, by)
	}
	toks := distinct(tokens)
	var fresh []entry
	for _, t := range toks {
		i, ok := slices.BinarySearchFunc(d.entries, t, func(e entry, t Token) int { return cmp.Compare(e.tok, t) })
		if !ok {
			if by > 0 {
				e := entry{tok: t}
				bump(&e, spam, by)
				fresh = append(fresh, e)
			}
			continue
		}
		bump(&d.entries[i], spam, by)
	}
	if by < 0 {
		d.entries = slices.DeleteFunc(d.entries, func(e entry) bool { return e.spam == 0 && e.ham == 0 })
	}
	if len(fresh) > 0 {
		d.entries = merge(d.entries, fresh)
	}
}

// distinct gives at most MaxMessageTokens distinct tokens, sorted.
func distinct(tokens []Token) []Token {
	toks := slices.Clone(tokens[:min(len(tokens), MaxMessageTokens)])
	slices.Sort(toks)
	return slices.Compact(toks)
}

func bump(e *entry, spam bool, by int) {
	if spam {
		e.spam = add(e.spam, by)
	} else {
		e.ham = add(e.ham, by)
	}
}

// add is n+by, held between 0 and the largest uint32.
func add(n uint32, by int) uint32 {
	switch {
	case by > 0 && n == math.MaxUint32:
		return n
	case by < 0 && n == 0:
		return 0
	}
	return uint32(int64(n) + int64(by))
}

// merge gives the sorted union of two sorted lists with no token in both.
func merge(a, b []entry) []entry {
	out := make([]entry, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i].tok < b[j].tok {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	out = append(out, a[i:]...)
	return append(out, b[j:]...)
}

// Prune keeps the database at most max tokens: when it holds more, it keeps the nine tenths of max that were
// seen in the most messages, ties going to the lower token, so the result does not depend on the order of
// training. It reports whether it dropped any.
func (d *DB) Prune(max int) bool {
	if max < 1 || len(d.entries) <= max {
		return false
	}
	keep := max - max/10
	byUse := slices.Clone(d.entries)
	slices.SortFunc(byUse, func(a, b entry) int {
		if c := cmp.Compare(uint64(b.spam)+uint64(b.ham), uint64(a.spam)+uint64(a.ham)); c != 0 {
			return c
		}
		return cmp.Compare(a.tok, b.tok)
	})
	byUse = byUse[:keep]
	slices.SortFunc(byUse, func(a, b entry) int { return cmp.Compare(a.tok, b.tok) })
	d.entries = slices.Clip(byUse)
	return true
}

// The file of a database, version 2 (M6.2):
//
//	"MKBAYES2"                      8 bytes, the format and its version
//	spam messages, ham messages     uint32 each, big endian
//	n                               uint32, the number of tokens, at most MaxTokensCeiling
//	m                               uint32, the number of messages in the ledger, at most MaxLedger
//	n × (token uint64, spam uint32, ham uint32), strictly ascending by token, no entry with both counts zero
//	m × uint64, the ledger, oldest first: a message's key, its lowest bit 1 for spam and 0 for ham; no key twice
//	SHA-256 of all that comes before
//
// Version 1 (M6.1), "MKBAYES1", has no m and no ledger. It is still read, and written back as version 2.
const (
	magic       = "MKBAYES2"
	magicV1     = "MKBAYES1"
	headerSize  = len(magic) + 16
	headerV1    = len(magicV1) + 12
	entrySize   = 16
	ledgerEntry = 8
)

// MaxFileSize is the largest database file: MaxTokensCeiling tokens and MaxLedger messages.
const MaxFileSize = headerSize + MaxTokensCeiling*entrySize + MaxLedger*ledgerEntry + sha256.Size

// ErrCorrupt is a database file that is not in its form.
var ErrCorrupt = errors.New("bayes: the token database is not in its form")

// MarshalBinary writes the database in its file form, version 2.
func (d *DB) MarshalBinary() ([]byte, error) {
	if len(d.entries) > MaxTokensCeiling || d.ledger.len() > MaxLedger {
		return nil, errors.New("bayes: more tokens or messages than the ceiling")
	}
	b := make([]byte, 0, headerSize+len(d.entries)*entrySize+d.ledger.len()*ledgerEntry+sha256.Size)
	b = append(b, magic...)
	b = binary.BigEndian.AppendUint32(b, d.spam)
	b = binary.BigEndian.AppendUint32(b, d.ham)
	b = binary.BigEndian.AppendUint32(b, uint32(len(d.entries)))
	b = binary.BigEndian.AppendUint32(b, uint32(d.ledger.len()))
	for _, e := range d.entries {
		b = binary.BigEndian.AppendUint64(b, uint64(e.tok))
		b = binary.BigEndian.AppendUint32(b, e.spam)
		b = binary.BigEndian.AppendUint32(b, e.ham)
	}
	for _, v := range d.ledger.order {
		b = binary.BigEndian.AppendUint64(b, v)
	}
	sum := sha256.Sum256(b)
	return append(b, sum[:]...), nil
}

// Decode reads a database file, version 2 or 1. Anything out of its form is ErrCorrupt: a wrong length, a
// checksum that does not match, more tokens or messages than the ceilings, tokens out of order or repeated, a
// token with no count, or a message twice in the ledger.
func Decode(b []byte) (*DB, error) {
	if len(b) < headerV1+sha256.Size || len(b) > MaxFileSize {
		return nil, ErrCorrupt
	}
	head := headerSize
	switch string(b[:len(magic)]) {
	case magic:
	case magicV1:
		head = headerV1
	default:
		return nil, ErrCorrupt
	}
	if len(b) < head+sha256.Size {
		return nil, ErrCorrupt
	}
	body, sum := b[:len(b)-sha256.Size], b[len(b)-sha256.Size:]
	if got := sha256.Sum256(body); !bytes.Equal(got[:], sum) {
		return nil, ErrCorrupt
	}
	d := &DB{spam: binary.BigEndian.Uint32(b[8:]), ham: binary.BigEndian.Uint32(b[12:]), ledger: newLedger()}
	n := uint64(binary.BigEndian.Uint32(b[16:]))
	var m uint64
	if head == headerSize {
		m = uint64(binary.BigEndian.Uint32(b[20:]))
	}
	if n > MaxTokensCeiling || m > MaxLedger || uint64(len(body)) != uint64(head)+n*entrySize+m*ledgerEntry {
		return nil, ErrCorrupt
	}
	d.entries = make([]entry, n)
	for i := range d.entries {
		p := body[head+i*entrySize:]
		e := entry{tok: Token(binary.BigEndian.Uint64(p)), spam: binary.BigEndian.Uint32(p[8:]), ham: binary.BigEndian.Uint32(p[12:])}
		if e.spam == 0 && e.ham == 0 || i > 0 && e.tok <= d.entries[i-1].tok {
			return nil, ErrCorrupt
		}
		d.entries[i] = e
	}
	at := head + int(n)*entrySize
	for i := range int(m) {
		v := binary.BigEndian.Uint64(body[at+i*ledgerEntry:])
		if !d.ledger.push(v) {
			return nil, ErrCorrupt
		}
	}
	return d, nil
}
