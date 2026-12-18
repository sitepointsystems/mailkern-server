package bayes

import (
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Storage keeps each tenant's database file: the store (store.ReadBayes and store.WriteBayes) in the daemon.
type Storage interface {
	// ReadBayes reads a tenant's file, at most max bytes; an error that is fs.ErrNotExist when it has none.
	ReadBayes(tenant string, max int64) ([]byte, error)
	// WriteBayes replaces a tenant's file, atomically.
	WriteBayes(tenant string, data []byte) error
}

// Settings of the filter.
type Settings struct {
	// Floor is the trained messages needed before a tenant's database scores.
	Floor Floor
	// MaxTokens is the most tokens one tenant's database keeps: training past it prunes (DB.Prune).
	MaxTokens int
	// MaxLoaded is the most tenants' databases held in memory; the one used longest ago goes first.
	MaxLoaded int
}

// DefaultSettings: the default floor, 300,000 tokens (a 4.8 MB file and as much memory) and 8 databases in
// memory.
var DefaultSettings = Settings{Floor: DefaultFloor, MaxTokens: 300_000, MaxLoaded: 8}

// MaxLoadedCeiling is the most databases MaxLoaded may hold in memory.
const MaxLoadedCeiling = 256

// Validate checks the settings against their ranges.
func (s Settings) Validate() error {
	if err := s.Floor.Validate(); err != nil {
		return err
	}
	if s.MaxTokens < 1000 || s.MaxTokens > MaxTokensCeiling {
		return errors.New("bayes: MaxTokens is from 1,000 to 1,000,000")
	}
	if s.MaxLoaded < 1 || s.MaxLoaded > MaxLoadedCeiling {
		return errors.New("bayes: MaxLoaded is from 1 to 256")
	}
	return nil
}

// Tenants are the tenants' databases: read from Storage when first used, held in memory up to MaxLoaded, and
// written back after each training. A tenant is named by its store id, so one tenant's training never reaches
// another's database.
type Tenants struct {
	st  Storage
	set Settings

	// trainMu makes training one at a time, so a database is never read while another training of it is
	// being written.
	trainMu sync.Mutex
	// mu guards loaded and use, and is held while a database is read, so a tenant is loaded once.
	mu     sync.Mutex
	loaded map[string]*loadedDB
	use    uint64
}

type loadedDB struct {
	mu   sync.RWMutex
	db   *DB
	used uint64
}

// NewTenants holds the tenants' databases kept in st.
func NewTenants(st Storage, set Settings) (*Tenants, error) {
	if err := set.Validate(); err != nil {
		return nil, err
	}
	return &Tenants{st: st, set: set, loaded: make(map[string]*loadedDB)}, nil
}

var errTenant = errors.New("bayes: a tenant is named by its store id")

// get gives a tenant's database, reading it when it is not in memory: an empty one when the tenant has none.
func (t *Tenants) get(tenant string) (*loadedDB, error) {
	if !store.ValidStoreID(tenant) {
		return nil, errTenant
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.use++
	if l, ok := t.loaded[tenant]; ok {
		l.used = t.use
		return l, nil
	}
	data, err := t.st.ReadBayes(tenant, int64(MaxFileSize))
	var db *DB
	switch {
	case errors.Is(err, fs.ErrNotExist):
		db = NewDB()
	case err != nil:
		return nil, fmt.Errorf("bayes: %w", err)
	default:
		if db, err = Decode(data); err != nil {
			return nil, err
		}
	}
	db.Prune(t.set.MaxTokens) // a file from a time the setting was higher
	l := &loadedDB{db: db, used: t.use}
	t.keep(tenant, l)
	return l, nil
}

// keep puts a database in memory, dropping the one used longest ago when MaxLoaded are there. mu is held.
func (t *Tenants) keep(tenant string, l *loadedDB) {
	t.loaded[tenant] = l
	for len(t.loaded) > t.set.MaxLoaded {
		oldest := ""
		for k, v := range t.loaded {
			if oldest == "" || v.used < t.loaded[oldest].used {
				oldest = k
			}
		}
		delete(t.loaded, oldest)
	}
}

// Classify gives a tenant's opinion of a message's tokens; not scored below the floor. A database that cannot be
// read is an error, and the caller scores the message without the filter.
func (t *Tenants) Classify(tenant string, tokens []Token) (Classification, error) {
	l, err := t.get(tenant)
	if err != nil {
		return Classification{Probability: 0.5}, err
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.db.Classify(tokens, t.set.Floor), nil
}

// Messages gives the numbers of spam and ham messages a tenant has trained.
func (t *Tenants) Messages(tenant string) (spam, ham int, err error) {
	l, err := t.get(tenant)
	if err != nil {
		return 0, 0, err
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	spam, ham = l.db.Messages()
	return spam, ham, nil
}

// Change is one training step: a message's tokens learnt as spam or ham, or, with Undo, taken back.
type Change struct {
	Tokens []Token
	Spam   bool
	Undo   bool
}

// MaxChanges is the most training steps in one call, so one call's work is bounded.
const MaxChanges = 1000

// Train applies the changes to a tenant's database and writes it, pruned to MaxTokens. When the write fails the
// database in memory is dropped, so the next use reads the file again: memory never runs ahead of the disk. A
// database file that is not in its form is not overwritten: training it gives ErrCorrupt.
func (t *Tenants) Train(tenant string, changes []Change) error {
	if len(changes) > MaxChanges {
		return errors.New("bayes: more than 1,000 changes in one training")
	}
	return t.change(tenant, func(db *DB) {
		for _, c := range changes {
			if c.Undo {
				db.Unlearn(c.Tokens, c.Spam)
			} else {
				db.Learn(c.Tokens, c.Spam)
			}
		}
	})
}

// Lesson is one message the users judged: its key, its tokens, and spam or ham (M6.2).
type Lesson struct {
	Key    MessageKey
	Tokens []Token
	Spam   bool
}

// Teach teaches a tenant's database the lessons, each once (DB.Teach), and writes it as Train does. It gives what
// each lesson did; on an error nothing of it is kept.
func (t *Tenants) Teach(tenant string, lessons []Lesson) ([]Taught, error) {
	if len(lessons) > MaxChanges {
		return nil, errors.New("bayes: more than 1,000 lessons in one training")
	}
	out := make([]Taught, len(lessons))
	err := t.change(tenant, func(db *DB) {
		for i, l := range lessons {
			out[i] = db.Teach(l.Key, l.Tokens, l.Spam)
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// change applies a change to a tenant's database and writes it: see Train.
func (t *Tenants) change(tenant string, apply func(*DB)) error {
	t.trainMu.Lock()
	defer t.trainMu.Unlock()
	l, err := t.get(tenant)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	apply(l.db)
	l.db.Prune(t.set.MaxTokens)
	data, err := l.db.MarshalBinary()
	if err == nil {
		err = t.st.WriteBayes(tenant, data)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		if t.loaded[tenant] == l {
			delete(t.loaded, tenant)
		}
		return fmt.Errorf("bayes: %w", err)
	}
	// Put it back if it was dropped from memory meanwhile, over any copy read before this write.
	t.use++
	l.used = t.use
	t.keep(tenant, l)
	return nil
}
