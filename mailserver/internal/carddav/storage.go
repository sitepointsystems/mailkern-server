package carddav

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Storage keeps the address books of every account under one root, by ids only (principle 2 of the design: no
// name a client chose ever reaches the file system):
//
//	<root>/tmp/<blob>.tmp                                         a file being written
//	<root>/accounts/<tenant>/<mailbox>/addressbooks.json          the account's address books and their properties
//	<root>/accounts/<tenant>/<mailbox>/<address book id>/index.json  its cards: name, file, ETag, UID
//	<root>/accounts/<tenant>/<mailbox>/<address book id>/<blob>.vcf  one address object resource, as the client sent it
//
// It is the storage of package caldav (M7.3) for cards: every file is written in tmp/, fsynced and renamed into
// place, then its directory is fsynced, so a crash leaves the old file or the new one. A PUT writes the card's file
// first and the index after, so the index never names a file that is not there; the old file is removed last. The
// address book's change counter (its CTag) lives in its index, so it changes in the same rename as the cards.
//
// One lock per account serialises the account's writes and reads within this process; mk-mail is the only
// process that opens the storage. The root is not the CalDAV storage's root.
type Storage struct {
	root string
	log  *slog.Logger
	now  func() time.Time

	mu    sync.Mutex
	locks map[store.Mailbox]*sync.Mutex

	// changes is the log JMAP's /changes reads (changes.go, M7.8)
	changes *changeLog
}

// The versions of the files.
const (
	bookListVersion = 1
	indexVersion    = 1
)

// The largest addressbooks.json read; MaxAddressBooks address books with all their properties fit many times.
const maxBookList = 8 << 20

// AddressBook is one address book collection of an account.
type AddressBook struct {
	// ID is the address book's store id (a UUID), its directory.
	ID string `json:"id"`
	// Name is the last segment of its URL, as the client chose it.
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Created     int64  `json:"created"`
	// SortOrder and Unsubscribed are JMAP's sortOrder and isSubscribed (M7.8); CardDAV does not show them.
	SortOrder    uint32 `json:"sortOrder,omitempty"`
	Unsubscribed bool   `json:"unsubscribed,omitempty"`
}

type bookList struct {
	Version int            `json:"version"`
	Books   []*AddressBook `json:"addressBooks"`
}

// Card is one address object resource in an address book's index.
type Card struct {
	// ID is the card's JMAP id (M7.8): drawn when the card is made and kept when it is replaced or moved to
	// another address book. A card written before M7.8 has none; its id is then made from the address book and
	// its name (CardID).
	ID string `json:"id,omitempty"`
	// Blob is the file's id; a new one for every write.
	Blob string `json:"blob"`
	// ETag is the hash of the content, without the quotes.
	ETag string `json:"etag"`
	UID  string `json:"uid"`
	// Version is the card's VERSION, 3.0 or 4.0.
	Version  string `json:"version"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

type cardIndex struct {
	Version int `json:"version"`
	// Seq counts the address book's changes; the CTag is made from it.
	Seq   uint64           `json:"seq"`
	Cards map[string]*Card `json:"cards"`
}

var (
	errBadPath    = errors.New("carddav: a directory in the storage is a link or a file")
	errTooBig     = errors.New("carddav: a storage file is larger than its limit")
	errBadStorage = errors.New("carddav: a storage file is not in its form")
)

// OpenStorage opens the storage at root, a clean absolute path: it makes the root and tmp/ when they are missing
// and removes what an interrupted write left in tmp/.
func OpenStorage(root string, log *slog.Logger) (*Storage, error) {
	if log == nil {
		return nil, errors.New("carddav: a logger is required")
	}
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, errors.New("carddav: the storage root must be a clean absolute path")
	}
	s := &Storage{root: root, log: log, now: time.Now, locks: map[store.Mailbox]*sync.Mutex{}, changes: newChangeLog()}
	for _, d := range []string{root, s.tmpDir()} {
		if err := mkdir(d); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(s.tmpDir())
	if err != nil {
		return nil, fmt.Errorf("carddav: %w", err)
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".tmp"); ok && store.ValidBlobID(id) && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(s.tmpDir(), e.Name()))
		}
		if id, ok := strings.CutPrefix(e.Name(), "gone-"); ok && store.ValidBlobID(id) && e.Type().IsDir() {
			_ = os.RemoveAll(filepath.Join(s.tmpDir(), e.Name())) // an address book whose removal was interrupted
		}
	}
	return s, nil
}

func (s *Storage) tmpDir() string { return filepath.Join(s.root, "tmp") }

// accountDir is the account's directory; the ids are checked, so nothing else can be built.
func (s *Storage) accountDir(mb store.Mailbox) (string, error) {
	if !mb.Valid() {
		return "", errors.New("carddav: an id is not in its form")
	}
	return filepath.Join(s.root, "accounts", mb.Tenant, mb.ID), nil
}

func (s *Storage) bookDir(mb store.Mailbox, id string) (string, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return "", err
	}
	if !store.ValidStoreID(id) {
		return "", errors.New("carddav: an id is not in its form")
	}
	return filepath.Join(acc, id), nil
}

func (s *Storage) blobPath(mb store.Mailbox, book, blob string) (string, error) {
	dir, err := s.bookDir(mb, book)
	if err != nil {
		return "", err
	}
	if !store.ValidBlobID(blob) {
		return "", errors.New("carddav: an id is not in its form")
	}
	return filepath.Join(dir, blob+".vcf"), nil
}

// lock takes the account's lock; the caller calls the function it returns.
func (s *Storage) lock(mb store.Mailbox) func() {
	s.mu.Lock()
	l, ok := s.locks[mb]
	if !ok {
		l = &sync.Mutex{}
		s.locks[mb] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// realDirs checks that every directory from dir up to the root that exists is a directory, not a link.
func (s *Storage) realDirs(dir string) error {
	for d := dir; d != s.root && len(d) > len(s.root); d = filepath.Dir(d) {
		info, err := os.Lstat(d)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("carddav: %w", err)
		case !info.IsDir():
			return errBadPath
		}
	}
	return nil
}

// readFile reads a regular file of at most max bytes. A link in its place is refused.
func (s *Storage) readFile(name string, max int64) ([]byte, error) {
	if err := s.realDirs(filepath.Dir(name)); err != nil {
		return nil, err
	}
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errBadPath
	}
	if info.Size() > max {
		return nil, errTooBig
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errTooBig
	}
	return data, nil
}

// openFile opens a regular file for reading; a link in its place is refused.
func (s *Storage) openFile(name string) (*os.File, int64, error) {
	if err := s.realDirs(filepath.Dir(name)); err != nil {
		return nil, 0, err
	}
	info, err := os.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errBadPath
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, 0, err
	}
	return f, info.Size(), nil
}

func newBlobID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read does not fail (Go 1.24 and later)
	return hex.EncodeToString(b[:])
}

// newStoreID is a random UUID (version 4) in the store id form.
func newStoreID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// etagOf is the ETag of a content: 128 bits of its SHA-256, so the same content has the same ETag.
func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

// mkdir makes one directory, mode 0700, and fsyncs its parent when it made it. An existing directory is fine;
// anything else in its place is refused.
func mkdir(dir string) error {
	err := os.Mkdir(dir, 0o700)
	if err == nil {
		return syncDir(filepath.Dir(dir))
	}
	if errors.Is(err, fs.ErrExist) {
		if info, lerr := os.Lstat(dir); lerr == nil && info.IsDir() {
			return nil
		}
		return errBadPath
	}
	return fmt.Errorf("carddav: %w", err)
}

// mkdirs makes dir and its parents below the root.
func (s *Storage) mkdirs(dir string) error {
	if dir == s.root || len(dir) <= len(s.root) {
		return nil
	}
	if info, err := os.Lstat(dir); err == nil {
		if !info.IsDir() {
			return errBadPath
		}
		return nil
	}
	if err := s.mkdirs(filepath.Dir(dir)); err != nil {
		return err
	}
	return mkdir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	return nil
}

// writeAtomic writes final through a file in tmp/: written, fsynced, renamed, and the directory fsynced.
func (s *Storage) writeAtomic(final string, data []byte) error {
	return s.writeFile(final, data, true)
}

// writeFile is writeAtomic; without syncDir, the caller syncs the directory once after many files (an import).
func (s *Storage) writeFile(final string, data []byte, dirSync bool) error {
	dir := filepath.Dir(final)
	if err := s.realDirs(dir); err != nil {
		return err
	}
	if err := s.mkdirs(dir); err != nil {
		return err
	}
	tmp := filepath.Join(s.tmpDir(), newBlobID()+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	_, err = bw.Write(data)
	if err == nil {
		err = bw.Flush()
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if err = os.Rename(tmp, final); err == nil {
			if !dirSync {
				return nil
			}
			return syncDir(dir)
		}
	}
	_ = os.Remove(tmp)
	return fmt.Errorf("carddav: %w", err)
}

func (s *Storage) writeJSON(final string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	return s.writeAtomic(final, data)
}

// DefaultBookName is the address book an account gets the first time it is opened.
const DefaultBookName = "contacts"

// books reads the account's address books. An account without addressbooks.json gets one, "contacts", written
// at once, so a client always finds one to use.
func (s *Storage) books(mb store.Mailbox) (*bookList, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(filepath.Join(acc, "addressbooks.json"), maxBookList)
	if errors.Is(err, fs.ErrNotExist) {
		list := &bookList{Version: bookListVersion, Books: []*AddressBook{{
			ID: newStoreID(), Name: DefaultBookName, DisplayName: "Contacts", Created: s.now().Unix(),
		}}}
		if err := s.writeJSON(filepath.Join(acc, "addressbooks.json"), list); err != nil {
			return nil, err
		}
		s.changed(mb, change{booksCreated: []string{list.Books[0].ID}})
		return list, nil
	}
	if err != nil {
		return nil, err
	}
	var list bookList
	if err := json.Unmarshal(data, &list); err != nil || list.Version != bookListVersion {
		return nil, errBadStorage
	}
	for _, b := range list.Books {
		if b == nil || !store.ValidStoreID(b.ID) || checkBookName(b.Name) != nil {
			return nil, errBadStorage
		}
	}
	return &list, nil
}

func (l *bookList) byName(name string) *AddressBook {
	for _, b := range l.Books {
		if b.Name == name {
			return b
		}
	}
	return nil
}

func (s *Storage) writeBooks(mb store.Mailbox, list *bookList) error {
	acc, err := s.accountDir(mb)
	if err != nil {
		return err
	}
	return s.writeJSON(filepath.Join(acc, "addressbooks.json"), list)
}

// index reads an address book's index; one without an index is empty. maxCards bounds the file.
func (s *Storage) index(mb store.Mailbox, book string, maxCards int) (*cardIndex, error) {
	dir, err := s.bookDir(mb, book)
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(filepath.Join(dir, "index.json"), int64(maxCards)*4096+4096)
	if errors.Is(err, fs.ErrNotExist) {
		return &cardIndex{Version: indexVersion, Cards: map[string]*Card{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var idx cardIndex
	if err := json.Unmarshal(data, &idx); err != nil || idx.Version != indexVersion {
		return nil, errBadStorage
	}
	if idx.Cards == nil {
		idx.Cards = map[string]*Card{}
	}
	for name, c := range idx.Cards {
		if c == nil || !store.ValidBlobID(c.Blob) || checkCardName(name) != nil || c.ID != "" && !validCardID(c.ID) {
			return nil, errBadStorage
		}
	}
	return &idx, nil
}

func (s *Storage) writeIndex(mb store.Mailbox, book string, idx *cardIndex) error {
	dir, err := s.bookDir(mb, book)
	if err != nil {
		return err
	}
	return s.writeJSON(filepath.Join(dir, "index.json"), idx)
}

// usage is the bytes of every card of the account.
func (s *Storage) usage(mb store.Mailbox, list *bookList, maxCards int) (int64, error) {
	var n int64
	for _, b := range list.Books {
		idx, err := s.index(mb, b.ID, maxCards)
		if err != nil {
			return 0, err
		}
		for _, c := range idx.Cards {
			n += c.Size
		}
	}
	return n, nil
}

// readCard reads one card's file, at most max bytes.
func (s *Storage) readCard(mb store.Mailbox, book string, c *Card, max int64) ([]byte, error) {
	p, err := s.blobPath(mb, book, c.Blob)
	if err != nil {
		return nil, err
	}
	return s.readFile(p, max)
}

// storeCard writes one card of an address book: its file first, then the index, then the old file is removed.
// The caller holds the account's lock, has checked the limits and tells the change log. id is the card's JMAP
// id: "" for a new card (one is drawn) or to keep the id of the card it replaces.
func (s *Storage) storeCard(mb store.Mailbox, book string, idx *cardIndex, name string, data []byte, uid, version, id string) (*Card, error) {
	old := idx.Cards[name]
	switch {
	case id == "" && old != nil:
		id = old.ID // "" for a card from before M7.8, whose id stays the one made from its name
	case id == "":
		id = newCardID()
	}
	c := &Card{ID: id, Blob: newBlobID(), ETag: etagOf(data), UID: uid, Version: version, Size: int64(len(data)), Modified: s.now().Unix()}
	p, err := s.blobPath(mb, book, c.Blob)
	if err == nil {
		err = s.writeAtomic(p, data)
	}
	if err != nil {
		return nil, err
	}
	idx.Cards[name] = c
	idx.Seq++
	if err := s.writeIndex(mb, book, idx); err != nil {
		_ = os.Remove(p)
		if old != nil {
			idx.Cards[name] = old
		} else {
			delete(idx.Cards, name)
		}
		return nil, err
	}
	if old != nil {
		if op, err := s.blobPath(mb, book, old.Blob); err == nil {
			_ = os.Remove(op)
		}
	}
	return c, nil
}

// removeCard takes a card out of the index, then removes its file. The caller tells the change log.
func (s *Storage) removeCard(mb store.Mailbox, book string, idx *cardIndex, name string) error {
	c := idx.Cards[name]
	if c == nil {
		return nil
	}
	delete(idx.Cards, name)
	idx.Seq++
	if err := s.writeIndex(mb, book, idx); err != nil {
		idx.Cards[name] = c
		return err
	}
	if p, err := s.blobPath(mb, book, c.Blob); err == nil {
		_ = os.Remove(p)
	}
	return nil
}

// removeBook removes an address book's directory after the list no longer names it: it is renamed into tmp/
// first, so a crash in the middle leaves either the whole directory or one in tmp/ that OpenStorage removes, never
// half an address book under its id.
func (s *Storage) removeBook(mb store.Mailbox, book string) error {
	dir, err := s.bookDir(mb, book)
	if err != nil {
		return err
	}
	if err := s.realDirs(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	if !info.IsDir() {
		return errBadPath
	}
	gone := filepath.Join(s.tmpDir(), "gone-"+newBlobID())
	if err := os.Rename(dir, gone); err != nil {
		return fmt.Errorf("carddav: %w", err)
	}
	_ = syncDir(filepath.Dir(dir))
	return os.RemoveAll(gone)
}

// sortedNames is the index's names in order, so a listing is stable.
func (idx *cardIndex) sortedNames() []string {
	names := make([]string, 0, len(idx.Cards))
	for n := range idx.Cards {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
