package caldav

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

// Storage keeps the calendars of every account under one root, by ids only (principle 2 of the design: no name a
// client chose ever reaches the file system):
//
//	<root>/tmp/<blob>.tmp                                   a file being written
//	<root>/accounts/<tenant>/<mailbox>/calendars.json       the account's calendars and their properties
//	<root>/accounts/<tenant>/<mailbox>/<calendar id>/index.json  the calendar's objects: name, file, ETag, UID
//	<root>/accounts/<tenant>/<mailbox>/<calendar id>/<blob>.ics  one calendar object resource, as the client sent it
//
// Every file is written in tmp/, fsynced and renamed into place, then its directory is fsynced, so a crash leaves
// the old file or the new one. A PUT writes the object's file first and the index after, so the index never names
// a file that is not there; the old file is removed last. A crash between the two leaves a file no index names,
// which nothing reads (it is removed with its calendar). The calendar's change counter (its CTag) lives in its
// index, so it changes in the same rename as the objects.
//
// One lock per account serialises the account's writes and reads within this process; mk-mail is the only
// process that opens the storage.
type Storage struct {
	root string
	log  *slog.Logger
	now  func() time.Time

	mu    sync.Mutex
	locks map[store.Mailbox]*sync.Mutex

	// changes is the log JMAP's /changes reads (changes.go, M7.9)
	changes *changeLog
}

// The versions of the files.
const (
	calendarListVersion = 1
	indexVersion        = 1
)

// The largest calendars.json read; MaxCalendars calendars with all their properties fit many times.
const maxCalendarList = 8 << 20

// Calendar is one calendar collection of an account.
type Calendar struct {
	// ID is the calendar's store id (a UUID), its directory.
	ID string `json:"id"`
	// Name is the last segment of its URL, as the client chose it.
	Name        string   `json:"name"`
	DisplayName string   `json:"displayName,omitempty"`
	Description string   `json:"description,omitempty"`
	Color       string   `json:"color,omitempty"`
	Order       string   `json:"order,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	Components  []string `json:"components"`
	Created     int64    `json:"created"`
	// Transp is CALDAV:schedule-calendar-transp: "transparent" keeps the calendar out of free-busy (RFC 6638
	// section 9.1); empty is opaque.
	Transp string `json:"transp,omitempty"`

	// The properties only JMAP has (M7.9, direct.go): a calendar the user unsubscribed from or hid, which events
	// count for availability ("" is all), the IANA time zone and the default alerts as the client gave them.
	Unsubscribed bool            `json:"unsubscribed,omitempty"`
	Hidden       bool            `json:"hidden,omitempty"`
	Availability string          `json:"availability,omitempty"`
	TimeZoneID   string          `json:"tzid,omitempty"`
	AlertsTimed  json.RawMessage `json:"alertsTimed,omitempty"`
	AlertsAllDay json.RawMessage `json:"alertsAllDay,omitempty"`

	// special is "inbox" for the scheduling inbox, which is not in the list of calendars.
	special string
}

type calendarList struct {
	Version   int         `json:"version"`
	Calendars []*Calendar `json:"calendars"`
	// Default is the store id of the calendar JMAP shows as the default (M7.9); empty or gone means the first.
	Default string `json:"default,omitempty"`
}

// Object is one calendar object resource in a calendar's index.
type Object struct {
	// Blob is the file's id; a new one for every write.
	Blob string `json:"blob"`
	// ETag is the hash of the content, without the quotes.
	ETag     string `json:"etag"`
	UID      string `json:"uid"`
	Comp     string `json:"comp"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	// Span is the time the object's components cover (timerange.go), for calendar-query without parsing.
	Span span `json:"span"`
	// Exact is set when Span is the object's one instance, known exactly, so a time range is answered from the
	// index alone (M7.4). An index written before has no such flag, and its objects are read and expanded.
	Exact bool `json:"exact,omitempty"`
	// ScheduleTag is the object's Schedule-Tag (RFC 6638 section 3.2.10), set for a scheduling object: it changes
	// when the client or an organizer's message changes the object, not when an attendee's reply is recorded.
	ScheduleTag string `json:"stag,omitempty"`
	// ID is the event's JMAP id (M7.9, changes.go): drawn when the object is made and kept when it is replaced or
	// moved. An object stored before has none; its id is made from its calendar and name (EventObjectID).
	ID string `json:"id,omitempty"`
}

type objectIndex struct {
	Version int `json:"version"`
	// Seq counts the calendar's changes; the CTag is made from it.
	Seq     uint64             `json:"seq"`
	Objects map[string]*Object `json:"objects"`
}

var (
	errNotFound   = errors.New("caldav: not found")
	errExists     = errors.New("caldav: exists")
	errBadPath    = errors.New("caldav: a directory in the storage is a link or a file")
	errTooBig     = errors.New("caldav: a storage file is larger than its limit")
	errBadStorage = errors.New("caldav: a storage file is not in its form")
)

// OpenStorage opens the storage at root, a clean absolute path: it makes the root and tmp/ when they are missing
// and removes what an interrupted write left in tmp/.
func OpenStorage(root string, log *slog.Logger) (*Storage, error) {
	if log == nil {
		return nil, errors.New("caldav: a logger is required")
	}
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, errors.New("caldav: the storage root must be a clean absolute path")
	}
	s := &Storage{root: root, log: log, now: time.Now, locks: map[store.Mailbox]*sync.Mutex{}, changes: newChangeLog()}
	for _, d := range []string{root, s.tmpDir()} {
		if err := mkdir(d); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(s.tmpDir())
	if err != nil {
		return nil, fmt.Errorf("caldav: %w", err)
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".tmp"); ok && store.ValidBlobID(id) && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(s.tmpDir(), e.Name()))
		}
		if id, ok := strings.CutPrefix(e.Name(), "gone-"); ok && store.ValidBlobID(id) && e.Type().IsDir() {
			_ = os.RemoveAll(filepath.Join(s.tmpDir(), e.Name())) // a calendar whose removal was interrupted
		}
	}
	return s, nil
}

func (s *Storage) tmpDir() string { return filepath.Join(s.root, "tmp") }

// accountDir is the account's directory; the ids are checked, so nothing else can be built.
func (s *Storage) accountDir(mb store.Mailbox) (string, error) {
	if !mb.Valid() {
		return "", errors.New("caldav: an id is not in its form")
	}
	return filepath.Join(s.root, "accounts", mb.Tenant, mb.ID), nil
}

func (s *Storage) calendarDir(mb store.Mailbox, id string) (string, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return "", err
	}
	if !store.ValidStoreID(id) {
		return "", errors.New("caldav: an id is not in its form")
	}
	return filepath.Join(acc, id), nil
}

func (s *Storage) blobPath(mb store.Mailbox, cal, blob string) (string, error) {
	dir, err := s.calendarDir(mb, cal)
	if err != nil {
		return "", err
	}
	if !store.ValidBlobID(blob) {
		return "", errors.New("caldav: an id is not in its form")
	}
	return filepath.Join(dir, blob+".ics"), nil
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
			return fmt.Errorf("caldav: %w", err)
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
	return fmt.Errorf("caldav: %w", err)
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
		return fmt.Errorf("caldav: %w", err)
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("caldav: %w", err)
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
		return fmt.Errorf("caldav: %w", err)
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
	return fmt.Errorf("caldav: %w", err)
}

func (s *Storage) writeJSON(final string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("caldav: %w", err)
	}
	return s.writeAtomic(final, data)
}

// calendars reads the account's calendars. An account without calendars.json gets one calendar, "calendar",
// written at once, so a client always finds one to use.
func (s *Storage) calendars(mb store.Mailbox) (*calendarList, error) {
	acc, err := s.accountDir(mb)
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(filepath.Join(acc, "calendars.json"), maxCalendarList)
	if errors.Is(err, fs.ErrNotExist) {
		list := &calendarList{Version: calendarListVersion, Calendars: []*Calendar{{
			ID: newStoreID(), Name: "calendar", DisplayName: "Calendar", Components: []string{"VEVENT", "VTODO"}, Created: s.now().Unix(),
		}}}
		if err := s.writeJSON(filepath.Join(acc, "calendars.json"), list); err != nil {
			return nil, err
		}
		s.changed(mb, change{calsCreated: []string{list.Calendars[0].ID}})
		return list, nil
	}
	if err != nil {
		return nil, err
	}
	var list calendarList
	if err := json.Unmarshal(data, &list); err != nil || list.Version != calendarListVersion {
		return nil, errBadStorage
	}
	for _, c := range list.Calendars {
		if c == nil || !store.ValidStoreID(c.ID) || checkCalendarName(c.Name) != nil {
			return nil, errBadStorage
		}
	}
	return &list, nil
}

func (l *calendarList) byName(name string) *Calendar {
	for _, c := range l.Calendars {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (s *Storage) writeCalendars(mb store.Mailbox, list *calendarList) error {
	acc, err := s.accountDir(mb)
	if err != nil {
		return err
	}
	return s.writeJSON(filepath.Join(acc, "calendars.json"), list)
}

// index reads a calendar's index; a calendar without one is empty. max bounds the file.
func (s *Storage) index(mb store.Mailbox, cal string, maxObjects int) (*objectIndex, error) {
	dir, err := s.calendarDir(mb, cal)
	if err != nil {
		return nil, err
	}
	data, err := s.readFile(filepath.Join(dir, "index.json"), int64(maxObjects)*4096+4096)
	if errors.Is(err, fs.ErrNotExist) {
		return &objectIndex{Version: indexVersion, Objects: map[string]*Object{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var idx objectIndex
	if err := json.Unmarshal(data, &idx); err != nil || idx.Version != indexVersion {
		return nil, errBadStorage
	}
	if idx.Objects == nil {
		idx.Objects = map[string]*Object{}
	}
	for name, o := range idx.Objects {
		if o == nil || !store.ValidBlobID(o.Blob) || checkObjectName(name) != nil || o.ID != "" && !validEventID(o.ID) {
			return nil, errBadStorage
		}
	}
	return &idx, nil
}

func (s *Storage) writeIndex(mb store.Mailbox, cal string, idx *objectIndex) error {
	dir, err := s.calendarDir(mb, cal)
	if err != nil {
		return err
	}
	return s.writeJSON(filepath.Join(dir, "index.json"), idx)
}

// usage is the bytes of every object of the account.
func (s *Storage) usage(mb store.Mailbox, list *calendarList, maxObjects int) (int64, error) {
	var n int64
	for _, c := range list.Calendars {
		idx, err := s.index(mb, c.ID, maxObjects)
		if err != nil {
			return 0, err
		}
		for _, o := range idx.Objects {
			n += o.Size
		}
	}
	return n, nil
}

// readObject reads one object's file, at most max bytes.
func (s *Storage) readObject(mb store.Mailbox, cal string, o *Object, max int64) ([]byte, error) {
	p, err := s.blobPath(mb, cal, o.Blob)
	if err != nil {
		return nil, err
	}
	return s.readFile(p, max)
}

// removeCalendar removes a calendar's directory after the list no longer names it: it is renamed into tmp/ first,
// so a crash in the middle leaves either the whole directory or one in tmp/ that OpenStorage removes, never half a
// calendar under its id.
func (s *Storage) removeCalendar(mb store.Mailbox, cal string) error {
	dir, err := s.calendarDir(mb, cal)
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
		return fmt.Errorf("caldav: %w", err)
	}
	if !info.IsDir() {
		return errBadPath
	}
	gone := filepath.Join(s.tmpDir(), "gone-"+newBlobID())
	if err := os.Rename(dir, gone); err != nil {
		return fmt.Errorf("caldav: %w", err)
	}
	_ = syncDir(filepath.Dir(dir))
	return os.RemoveAll(gone)
}

// sortedNames is the index's names in order, so a listing is stable.
func (idx *objectIndex) sortedNames() []string {
	names := make([]string, 0, len(idx.Objects))
	for n := range idx.Objects {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
