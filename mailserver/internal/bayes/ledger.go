package bayes

import "slices"

// MessageKey names a message taught to the filter (M6.2): the training worker makes it from a SHA-256 of the
// message's file, so the same message, or a copy of it, is known when it is taught again. Its lowest bit is not
// used.
type MessageKey uint64

// MaxLedger is the most messages a tenant's ledger remembers (a 1.6 MB part of the file). Past it the one taught
// first is forgotten: taught again, it counts again.
const MaxLedger = 200_000

// ledger is the messages a database was taught and how, in the order first taught: each a key with its lowest
// bit set for spam.
type ledger struct {
	order []uint64
	spam  map[uint64]bool // key without the bit => taught as spam
}

func newLedger() ledger { return ledger{spam: make(map[uint64]bool)} }

func (l *ledger) len() int { return len(l.order) }

// push adds an entry read from a file; false when its key is there already.
func (l *ledger) push(v uint64) bool {
	k := v &^ 1
	if _, ok := l.spam[k]; ok {
		return false
	}
	l.spam[k] = v&1 == 1
	l.order = append(l.order, v)
	return true
}

// Taught is what teaching a message did.
type Taught uint8

const (
	// Learnt: the message was new to the database and is learnt.
	Learnt Taught = 1 + iota
	// Relearnt: it was taught the other way before; that is taken back and it is learnt this way.
	Relearnt
	// Known: it was taught this way already; nothing changed.
	Known
)

func (t Taught) String() string {
	switch t {
	case Learnt:
		return "learnt"
	case Relearnt:
		return "relearnt"
	case Known:
		return "known"
	}
	return "none"
}

// Teach trains a message the users judged, once: a message the ledger knows as taught this way changes nothing,
// one taught the other way is unlearnt first (a user who moves it out of Junk again), and a new one is learnt
// and remembered. The tokens must be the message's own each time, as they are when they are read from its file.
func (d *DB) Teach(key MessageKey, tokens []Token, spam bool) Taught {
	if d.ledger.spam == nil {
		d.ledger = newLedger()
	}
	k := uint64(key) &^ 1
	was, ok := d.ledger.spam[k]
	switch {
	case ok && was == spam:
		return Known
	case ok:
		d.Unlearn(tokens, was)
		d.Learn(tokens, spam)
		d.ledger.spam[k] = spam
		i := slices.IndexFunc(d.ledger.order, func(v uint64) bool { return v&^1 == k })
		d.ledger.order[i] = k | bit(spam)
		return Relearnt
	}
	d.Learn(tokens, spam)
	d.ledger.push(k | bit(spam))
	for len(d.ledger.order) > MaxLedger {
		delete(d.ledger.spam, d.ledger.order[0]&^1)
		d.ledger.order = d.ledger.order[1:]
	}
	return Learnt
}

// Taught reports whether the ledger knows a message, and as spam or ham.
func (d *DB) Taught(key MessageKey) (spam, ok bool) {
	spam, ok = d.ledger.spam[uint64(key)&^1]
	return spam, ok
}

func bit(spam bool) uint64 {
	if spam {
		return 1
	}
	return 0
}
