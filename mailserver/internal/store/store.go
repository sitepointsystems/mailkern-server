// Package store is mk-mail's mail store (docs/MAILSERVER.md, section 2): one file per message, never changed
// after delivery, under a directory per tenant and mailbox.
//
//	<root>/                                    default /var/lib/mailkern-mail, mode 0700
//	  tenants/<tenant id>/mailboxes/<mailbox id>/
//	    blobs/<2 hex>/<blob id>.eml            the messages
//	    folders.json                           the folders: names, roles, UIDVALIDITY
//	    folders/<folder id>/index.snap         a folder's index: the last snapshot ...
//	    folders/<folder id>/index.log          ... and the records since (journal.go)
//	    search/                                the word index, made from the messages (search.go)
//	  tenants/<tenant id>/holds/<mailbox id>/  what a litigation hold kept of removed mail (hold.go)
//	  tmp/<id>.tmp                             files being written, on the same file system
//
// Every path is built by one function, Path, from ids only: tenant and mailbox ids in the form of a UUID, which
// the control plane issues (and, until then, the mailbox file), and blob ids we make. A folder's name is never a
// path. A test fails if another package names the store's directories.
//
// Delivery (Deliver) writes the message to tmp/, fsyncs it, makes any missing directory and fsyncs its parent,
// renames the message into blobs/ and fsyncs that directory. The blob id of a delivery is derived from the spool
// id and the mailbox, so delivering the same spool entry again finds the blob already there and does nothing:
// a crash between two recipients never makes a duplicate and never loses a message.
//
// A mailbox's folders and their indexes are reached through its Handle (mailbox.go): UIDs, UIDVALIDITY, flags,
// keywords and modseq per folder, in our own journaled files (decision D1). The delivery's last step is the
// index record with the spool reference; a file found without its record gets one. Quotas are the store's
// third slice.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultRoot is the daemon's store, the data volume of docs/MAILSERVER.md, section 2.
const DefaultRoot = "/var/lib/mailkern-mail"

// Mailbox names a mailbox on disk: its tenant's store id and its own.
type Mailbox struct {
	Tenant, ID string
}

// Valid reports whether both ids have the form of a store id.
func (m Mailbox) Valid() bool { return ValidStoreID(m.Tenant) && ValidStoreID(m.ID) }

// ValidStoreID reports whether s is a store id: a UUID in lower-case hex with its four hyphens.
func ValidStoreID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

// ValidBlobID reports whether s is a blob id: 32 lower-case hex characters.
func ValidBlobID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// DeliveryBlobID is the blob id of one spool entry delivered into one mailbox: 128 bits of a SHA-256 over
// both. The spool id is 128 random bits, so the blob id cannot be guessed either.
func DeliveryBlobID(spoolID string, mb Mailbox) string {
	sum := sha256.Sum256([]byte("mailkern delivery v1\x00" + spoolID + "\x00" + mb.Tenant + "\x00" + mb.ID))
	return hex.EncodeToString(sum[:16])
}

// Kind is what a Loc names.
type Kind int

const (
	// KindTmpDir is <root>/tmp.
	KindTmpDir Kind = iota
	// KindTmp is a message being written: <root>/tmp/<blob>.tmp.
	KindTmp
	// KindMailbox is a mailbox's directory.
	KindMailbox
	// KindBlobs is a mailbox's blobs directory.
	KindBlobs
	// KindBlob is a delivered message: .../blobs/<first 2 hex of blob>/<blob>.eml.
	KindBlob
	// KindFan is one of the 256 directories in blobs/; Blob holds its 2 hex characters.
	KindFan
	// KindFolderList is a mailbox's folders.json.
	KindFolderList
	// KindFolders is a mailbox's folders/ directory.
	KindFolders
	// KindFolder is one folder's directory, folders/<folder id>.
	KindFolder
	// KindSnapshot is a folder's index.snap.
	KindSnapshot
	// KindLog is a folder's index.log.
	KindLog
	// KindQuarantine is a mailbox's quarantine directory: <root>/tenants/<tenant>/quarantine/<mailbox> (M1.11),
	// outside the mailbox, so no folder and no client sees what is held there.
	KindQuarantine
	// KindQuarantined is a held message: <quarantine directory>/<blob>.eml.
	KindQuarantined
	// KindTenants is <root>/tenants; KindTenant a tenant's directory, KindMailboxes its mailboxes/ and
	// KindQuarantines its quarantine/ (backup.go). Only Mailbox.Tenant is used.
	KindTenants
	KindTenant
	KindMailboxes
	KindQuarantines
	// KindUploads is a mailbox's uploads directory: <root>/tenants/<tenant>/uploads/<mailbox> (M4.6), outside the
	// mailbox, so backups leave these short-lived files out. KindUpload is one upload: <uploads>/<id>.up.
	KindUploads
	KindUpload
	// KindBayes is a tenant's token database of the learning filter: <root>/tenants/<tenant>/bayes.db (M6.1,
	// package bayes). Only Mailbox.Tenant is used.
	KindBayes
	// KindSettings is a mailbox's settings/ directory; KindSetting one document in it, settings/<Setting>.json
	// (settings.go). Setting is one of SettingNames.
	KindSettings
	KindSetting
	// KindHolds is a tenant's holds/ directory (M8.3, hold.go): <root>/tenants/<tenant>/holds. Only Mailbox.Tenant
	// is used. KindHold is one mailbox's: <holds>/<mailbox>, outside the mailbox, so no folder and no client sees
	// it. KindHeldCopy is a message kept there by a litigation hold, <hold>/<blob>.eml, and KindHeldNote what is
	// known of it, <hold>/<blob>.json.
	KindHolds
	KindHold
	KindHeldCopy
	KindHeldNote
	// KindRemovals is a tenant's removals/ directory (removal.go), KindRemoval the note of one mailbox's removal in it,
	// removals/<mailbox>.json, outside the mailbox, there until nothing of the mailbox is left.
	KindRemovals
	KindRemoval
	// KindImports is a mailbox's imports/ directory (M8.5, imports.go); KindImportLog one import's ledger in it,
	// imports/<Blob>.log, where Blob is a key in the form of a blob id. Inside the mailbox, so the ledger goes when
	// the mailbox goes; a backup leaves it out.
	KindImports
	KindImportLog
	// KindSearch is a mailbox's search/ directory, its word index (search.go): KindSearchManifest, KindSearchSegment
	// (seg-<Segment>.six) and KindSearchLog are the files in it. Made from the messages, so a backup leaves it out.
	KindSearch
	KindSearchManifest
	KindSearchSegment
	KindSearchLog
	// KindIcons is a tenant's icons/ directory, the domain icons from logo.dev (#1480, icons.go):
	// <root>/tenants/<tenant>/icons, kept per tenant and never shared. KindIconState is the lookups' state in it,
	// icons/state.json, and KindIcon one domain's icon, icons/<Blob>.png, where Blob is IconKey of the domain. Only
	// Mailbox.Tenant is used. Fetched again when lost, so a backup leaves them out.
	KindIcons
	KindIconState
	KindIcon
	// KindSharedIcons is the shared icons/ directory of the platform operator's logo.dev account (#1498, icons.go):
	// <root>/icons/shared, outside every tenant, filled only with the operator key's lookups. KindSharedIconState is
	// its state, icons/shared/state.json, and KindSharedIcon one domain's icon, icons/shared/<Blob>.png. No id but
	// Blob is used. A tenant's own key never reads or writes it; a backup leaves it out, as the tenants' icons.
	KindSharedIcons
	KindSharedIconState
	KindSharedIcon
	// KindErasures is a tenant's erased/ directory (#1546, erase.go): <root>/tenants/<tenant>/erased. Only
	// Mailbox.Tenant is used. KindErased is one erased mailbox's tombstone in it, erased/<mailbox>.json: the erasure's
	// id, its dates and counts, no content. It stays when everything else of the mailbox is gone, so the mailbox is
	// never made again under its id.
	KindErasures
	KindErased
	// KindTenantErasures is the store's erased/ directory of whole tenants (#1569, erase_tenant.go): <root>/erased.
	// KindTenantErased is one tenant's note and tombstone in it, erased/<tenant>.json: the erasure's id, its dates and
	// counts, no content. KindTrash is <root>/trash, where a tenant being erased is renamed to at once, and
	// KindTrashTenant its directory there, trash/<tenant>. Only Mailbox.Tenant is used.
	KindTenantErasures
	KindTenantErased
	KindTrash
	KindTrashTenant
)

// Loc is a place in the store, by ids.
type Loc struct {
	Kind    Kind
	Mailbox Mailbox
	Blob    string
	// Folder is a folder's store id, for KindFolder, KindSnapshot and KindLog.
	Folder string
	// Setting is a setting's name, for KindSetting.
	Setting string
	// Segment is a segment's id, for KindSearchSegment.
	Segment string
}

var errBadID = errors.New("store: an id is not in its form")

// Path is the one function that builds a path in the store. It refuses any id outside its form, so no name,
// "..", separator or other text can reach the file system.
func Path(root string, l Loc) (string, error) {
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", errors.New("store: the root must be a clean absolute path")
	}
	switch l.Kind {
	case KindTmpDir:
		return filepath.Join(root, "tmp"), nil
	case KindTmp:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		return filepath.Join(root, "tmp", l.Blob+".tmp"), nil
	case KindTenants:
		return filepath.Join(root, "tenants"), nil
	case KindTenantErasures:
		return filepath.Join(root, "erased"), nil
	case KindTrash:
		return filepath.Join(root, "trash"), nil
	case KindTenantErased, KindTrashTenant:
		if !ValidStoreID(l.Mailbox.Tenant) {
			return "", errBadID
		}
		if l.Kind == KindTrashTenant {
			return filepath.Join(root, "trash", l.Mailbox.Tenant), nil
		}
		return filepath.Join(root, "erased", l.Mailbox.Tenant+".json"), nil
	case KindSharedIcons:
		return filepath.Join(root, "icons", "shared"), nil
	case KindSharedIconState:
		return filepath.Join(root, "icons", "shared", "state.json"), nil
	case KindSharedIcon:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		return filepath.Join(root, "icons", "shared", l.Blob+".png"), nil
	case KindTenant, KindMailboxes, KindQuarantines, KindBayes, KindHolds, KindRemovals, KindErasures, KindIcons, KindIconState, KindIcon:
		if !ValidStoreID(l.Mailbox.Tenant) {
			return "", errBadID
		}
		tenant := filepath.Join(root, "tenants", l.Mailbox.Tenant)
		switch l.Kind {
		case KindIcons:
			return filepath.Join(tenant, "icons"), nil
		case KindIconState:
			return filepath.Join(tenant, "icons", "state.json"), nil
		case KindIcon:
			if !ValidBlobID(l.Blob) {
				return "", errBadID
			}
			return filepath.Join(tenant, "icons", l.Blob+".png"), nil
		case KindHolds:
			return filepath.Join(tenant, "holds"), nil
		case KindRemovals:
			return filepath.Join(tenant, "removals"), nil
		case KindErasures:
			return filepath.Join(tenant, "erased"), nil
		case KindBayes:
			return filepath.Join(tenant, "bayes.db"), nil
		case KindMailboxes:
			return filepath.Join(tenant, "mailboxes"), nil
		case KindQuarantines:
			return filepath.Join(tenant, "quarantine"), nil
		}
		return tenant, nil
	}
	if !l.Mailbox.Valid() {
		return "", errBadID
	}
	mailbox := filepath.Join(root, "tenants", l.Mailbox.Tenant, "mailboxes", l.Mailbox.ID)
	quarantine := filepath.Join(root, "tenants", l.Mailbox.Tenant, "quarantine", l.Mailbox.ID)
	uploads := filepath.Join(root, "tenants", l.Mailbox.Tenant, "uploads", l.Mailbox.ID)
	hold := filepath.Join(root, "tenants", l.Mailbox.Tenant, "holds", l.Mailbox.ID)
	switch l.Kind {
	case KindRemoval:
		return filepath.Join(root, "tenants", l.Mailbox.Tenant, "removals", l.Mailbox.ID+".json"), nil
	case KindErased:
		return filepath.Join(root, "tenants", l.Mailbox.Tenant, "erased", l.Mailbox.ID+".json"), nil
	case KindHold:
		return hold, nil
	case KindHeldCopy, KindHeldNote:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		if l.Kind == KindHeldNote {
			return filepath.Join(hold, l.Blob+".json"), nil
		}
		return filepath.Join(hold, l.Blob+".eml"), nil
	case KindUploads:
		return uploads, nil
	case KindUpload:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		return filepath.Join(uploads, l.Blob+".up"), nil
	case KindQuarantine:
		return quarantine, nil
	case KindQuarantined:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		return filepath.Join(quarantine, l.Blob+".eml"), nil
	case KindMailbox:
		return mailbox, nil
	case KindBlobs:
		return filepath.Join(mailbox, "blobs"), nil
	case KindBlob:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		return filepath.Join(mailbox, "blobs", l.Blob[:2], l.Blob+".eml"), nil
	case KindFan:
		if len(l.Blob) != 2 || !ValidBlobID(l.Blob+strings.Repeat("0", 30)) {
			return "", errBadID
		}
		return filepath.Join(mailbox, "blobs", l.Blob), nil
	case KindFolderList:
		return filepath.Join(mailbox, "folders.json"), nil
	case KindImports:
		return filepath.Join(mailbox, "imports"), nil
	case KindImportLog:
		if !ValidBlobID(l.Blob) {
			return "", errBadID
		}
		return filepath.Join(mailbox, "imports", l.Blob+".log"), nil
	case KindSearch:
		return filepath.Join(mailbox, "search"), nil
	case KindSearchManifest:
		return filepath.Join(mailbox, "search", "manifest.json"), nil
	case KindSearchSegment:
		if !validSegmentID(l.Segment) {
			return "", errBadID
		}
		return filepath.Join(mailbox, "search", "seg-"+l.Segment+".six"), nil
	case KindSearchLog:
		return filepath.Join(mailbox, "search", "fresh.log"), nil
	case KindSettings:
		return filepath.Join(mailbox, "settings"), nil
	case KindSetting:
		if !ValidSettingName(l.Setting) {
			return "", errBadID
		}
		return filepath.Join(mailbox, "settings", l.Setting+".json"), nil
	case KindFolders:
		return filepath.Join(mailbox, "folders"), nil
	case KindFolder, KindSnapshot, KindLog:
		if !ValidStoreID(l.Folder) {
			return "", errBadID
		}
		folder := filepath.Join(mailbox, "folders", l.Folder)
		switch l.Kind {
		case KindSnapshot:
			return filepath.Join(folder, "index.snap"), nil
		case KindLog:
			return filepath.Join(folder, "index.log"), nil
		}
		return folder, nil
	}
	return "", fmt.Errorf("store: unknown kind %d", l.Kind)
}

// Store is the mail store under one root.
type Store struct {
	root string
	fs   fileSystem
	log  *slog.Logger
	now  func() time.Time

	blobOpens atomic.Int64 // BlobOpens

	handlesMu sync.Mutex
	handles   map[Mailbox]*Handle
	quotas    QuotaSource
	holds     HoldSource

	// removals are the mailboxes removed or being removed (removal.go); removing is held by the one carrying one out
	goneMu   sync.RWMutex
	removals map[Mailbox]bool
	removing sync.Mutex
	// erasedTenants are the tenants erased or being erased (erase_tenant.go): every mailbox of theirs is gone
	erasedTenants map[string]bool

	// searches are the word indexes in use, their memory together within searchMemory bytes unless that is 0 (search.go)
	searchMu      sync.Mutex
	searches      map[Mailbox]*SearchIndex
	searchMemory  int64
	searchDamage  atomic.Int64  // the damaged parts of indexes met so far
	searchTrouble func(Mailbox) // told of an index that a search found wrong; set by NewIndexer, before any search

	// calendars and contacts are the storages an erase removes a mailbox's accounts from (erase.go)
	calendars, contacts AccountStorage

	// uses has when a request last used each mailbox: Mailbox to *atomic.Int64 (useOf)
	uses sync.Map

	hooksMu sync.RWMutex
	hooks   []func(Mailbox)

	// heldBytes is each counted tenant's held total (held_total.go, #1549); heldMu guards it and every change of a
	// held file
	heldMu    sync.Mutex
	heldBytes map[string]int64

	// tenantUse is each tenant's storage counter (tenant_usage.go, #1550)
	tenantUse tenantCounters
}

// OnChange calls f, from then on, with the mailbox of every change of a mailbox's state (a folder, a message, a
// thread). f is called with the mailbox's lock held, so it must return at once and never call back into the
// store; JMAP's event source uses it to wake its connections (M4.6).
func (s *Store) OnChange(f func(Mailbox)) {
	s.hooksMu.Lock()
	defer s.hooksMu.Unlock()
	s.hooks = append(s.hooks, f)
}

// started is what the uses of a mailbox are counted from, on the clock that never goes back.
var started = time.Now()

// useOf is where the time of the last use of a mailbox is kept; noUse is one that was never used.
func (s *Store) useOf(mb Mailbox) *atomic.Int64 {
	u, ok := s.uses.Load(mb)
	if !ok {
		first := &atomic.Int64{}
		first.Store(noUse)
		u, _ = s.uses.LoadOrStore(mb, first)
	}
	return u.(*atomic.Int64)
}

const noUse = math.MinInt64

func markUse(u *atomic.Int64) { u.Store(int64(time.Since(started))) }

// usedWithin reports whether a request took the mailbox's lock or opened a message of it that short a time ago. The
// indexer, whose own uses do not count, then waits (indexer.go).
func (s *Store) usedWithin(mb Mailbox, d time.Duration) bool {
	at := s.useOf(mb).Load()
	return at != noUse && time.Since(started)-time.Duration(at) < d
}

// useMutex is a mailbox's lock; taking it counts as a use of the mailbox.
type useMutex struct {
	sync.Mutex
	use *atomic.Int64 // nil: not counted
}

func (m *useMutex) Lock() {
	if m.use != nil {
		markUse(m.use)
	}
	m.Mutex.Lock()
}

func (s *Store) changed(mb Mailbox) {
	s.hooksMu.RLock()
	defer s.hooksMu.RUnlock()
	for _, f := range s.hooks {
		f(mb)
	}
}

// New opens the store at root: it makes the root and tmp/ if they are missing, and removes what an interrupted
// delivery left in tmp/.
func New(root string, log *slog.Logger) (*Store, error) {
	return newStore(root, osFS{}, log)
}

func newStore(root string, fsys fileSystem, log *slog.Logger) (*Store, error) {
	if log == nil {
		return nil, errors.New("store: a logger is required")
	}
	tmp, err := Path(root, Loc{Kind: KindTmpDir})
	if err != nil {
		return nil, err
	}
	s := &Store{root: root, fs: fsys, log: log, now: time.Now, handles: map[Mailbox]*Handle{}, removals: map[Mailbox]bool{}, erasedTenants: map[string]bool{}}
	if _, err := fsys.Mkdir(root); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := s.mkdir(tmp); err != nil {
		return nil, err
	}
	entries, err := fsys.ReadDir(tmp)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	removed, unknown := 0, 0
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".tmp")
		if !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
			unknown++
			continue
		}
		p, _ := Path(root, Loc{Kind: KindTmp, Blob: id})
		if err := fsys.Remove(p); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
		removed++
	}
	if removed > 0 {
		if err := fsys.SyncDir(tmp); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
	}
	if err := s.loadRemovals(); err != nil {
		return nil, err
	}
	log.Info("mail store ready", "root", root, "tmp_removed", removed, "tmp_unknown", unknown)
	return s, nil
}

// Root returns the store's root.
func (s *Store) Root() string { return s.root }

// mkdir makes dir if it is missing and then fsyncs its parent, so the new entry survives a crash.
func (s *Store) mkdir(dir string) error {
	made, err := s.fs.Mkdir(dir)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if made {
		if err := s.fs.SyncDir(filepath.Dir(dir)); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}

// mkdirs makes every missing directory from below the root down to dir.
func (s *Store) mkdirs(dir string) error {
	var missing []string
	for d := dir; d != s.root && len(d) > len(s.root); d = filepath.Dir(d) {
		missing = append(missing, d)
	}
	slices.Reverse(missing)
	for _, d := range missing {
		if err := s.mkdir(d); err != nil {
			return err
		}
	}
	return nil
}

// realDirs checks that every existing level from below the root down to dir is a directory and not a link, so
// no directory can point into another tenant's or mailbox's (docs/MAILSERVER.md, section 2, "Tenant isolation
// on disk"). Missing levels are fine; they are made as directories when needed.
func (s *Store) realDirs(dir string) error {
	for d := dir; d != s.root && len(d) > len(s.root); d = filepath.Dir(d) {
		info, err := s.fs.Lstat(d)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("store: %w", err)
		case !info.IsDir():
			return errors.New("store: a directory in a mailbox's path is a link or a file")
		}
	}
	return nil
}

// Has reports whether the mailbox holds the blob. Anything at the blob's path that is not a regular file is an
// error, never a message.
func (s *Store) Has(mb Mailbox, blob string) (bool, error) {
	p, err := Path(s.root, Loc{Kind: KindBlob, Mailbox: mb, Blob: blob})
	if err != nil {
		return false, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return false, err
	}
	info, err := s.fs.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return false, errors.New("store: a blob's path is not a regular file")
	}
	return true, nil
}

// Deliver writes one message into a mailbox as blob: prefix (the headers we add), then body to its end. It
// returns false when the blob is already there, which is how a repeated delivery is skipped. On an error,
// nothing is left behind but directories, and the delivery can be tried again.
func (s *Store) Deliver(mb Mailbox, blob string, prefix []byte, body io.Reader) (bool, error) {
	final, err := Path(s.root, Loc{Kind: KindBlob, Mailbox: mb, Blob: blob})
	if err != nil {
		return false, err
	}
	if s.gone(mb) {
		return false, ErrGone
	}
	tmp, _ := Path(s.root, Loc{Kind: KindTmp, Blob: blob})
	if have, err := s.Has(mb, blob); err != nil || have {
		return false, err
	}
	f, err := s.fs.Create(tmp)
	if errors.Is(err, fs.ErrExist) {
		// a leftover of an earlier failed attempt; the store has one delivery writer
		if err = s.fs.Remove(tmp); err == nil {
			f, err = s.fs.Create(tmp)
		}
	}
	if err != nil {
		return false, fmt.Errorf("store: create: %w", err)
	}
	if step, err := s.write(f, prefix, body, tmp, final); err != nil {
		_ = s.fs.Remove(tmp)
		return false, fmt.Errorf("store: %s: %w", step, err)
	}
	return true, nil
}

// Quarantine holds one message for a mailbox in the tenant's quarantine (M1.11), written as Deliver writes a
// blob: the temporary file, fsync, rename, fsync of the directory. It returns false when the message is already
// held, which is how a repeated delivery is skipped. The quarantine is outside the mailbox and its quota.
func (s *Store) Quarantine(mb Mailbox, blob string, prefix []byte, body io.Reader) (bool, error) {
	final, err := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mb, Blob: blob})
	if err != nil {
		return false, err
	}
	if s.gone(mb) { // a removed or erased mailbox's quarantine is not made again
		return false, ErrGone
	}
	tmp, _ := Path(s.root, Loc{Kind: KindTmp, Blob: blob})
	// #1549: the tenant's held total changes with the file, under heldMu, so a count never sees it half-way
	s.heldMu.Lock()
	defer s.heldMu.Unlock()
	if have, err := s.Quarantined(mb, blob); err != nil || have {
		return false, err
	}
	f, err := s.fs.Create(tmp)
	if errors.Is(err, fs.ErrExist) {
		if err = s.fs.Remove(tmp); err == nil {
			f, err = s.fs.Create(tmp)
		}
	}
	if err != nil {
		return false, fmt.Errorf("store: create: %w", err)
	}
	if step, err := s.write(f, prefix, body, tmp, final); err != nil {
		_ = s.fs.Remove(tmp)
		return false, fmt.Errorf("store: %s: %w", step, err)
	}
	if info, err := s.fs.Lstat(final); err == nil {
		s.heldChanged(mb.Tenant, info.Size())
	} else {
		delete(s.heldBytes, mb.Tenant) // counted again on next use
	}
	return true, nil
}

// Quarantined reports whether the mailbox's quarantine holds the blob; anything there that is not a regular file
// is an error.
func (s *Store) Quarantined(mb Mailbox, blob string) (bool, error) {
	p, err := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mb, Blob: blob})
	if err != nil {
		return false, err
	}
	if err := s.realDirs(filepath.Dir(p)); err != nil {
		return false, err
	}
	info, err := s.fs.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return false, errors.New("store: a held message's path is not a regular file")
	}
	return true, nil
}

func (s *Store) write(f file, prefix []byte, body io.Reader, tmp, final string) (string, error) {
	if _, err := f.Write(prefix); err != nil {
		_ = f.Close()
		return "write", err
	}
	if _, err := io.Copy(f, body); err != nil {
		_ = f.Close()
		return "copy", err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "sync", err
	}
	if err := f.Close(); err != nil {
		return "close", err
	}
	dir := filepath.Dir(final)
	if err := s.mkdirs(dir); err != nil {
		return "mkdir", err
	}
	if err := s.fs.Rename(tmp, final); err != nil {
		return "rename", err
	}
	if err := s.fs.SyncDir(dir); err != nil {
		return "sync directory", err
	}
	return "", nil
}

// OpenBlob opens a delivered message for reading. Only a regular file is opened.
func (s *Store) OpenBlob(mb Mailbox, blob string) (io.ReadCloser, error) {
	if mb.Valid() {
		markUse(s.useOf(mb))
	}
	return s.openBlob(mb, blob)
}

// openBlob is OpenBlob for the indexer, which does not count as a use of the mailbox.
func (s *Store) openBlob(mb Mailbox, blob string) (io.ReadCloser, error) {
	if s.gone(mb) { // removed or being removed: a session that still holds a handle reads nothing more (#1570)
		return nil, ErrGone
	}
	have, err := s.Has(mb, blob)
	if err != nil {
		return nil, err
	}
	if !have {
		return nil, fmt.Errorf("store: %w", fs.ErrNotExist)
	}
	p, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: mb, Blob: blob})
	s.blobOpens.Add(1)
	return s.fs.Open(p)
}

// BlobOpens is how many times a message file was opened for reading since the store was opened: what the searches
// cost, which their tests hold them to (docs/SEARCH-INDEX.md, section 5).
func (s *Store) BlobOpens() int64 { return s.blobOpens.Load() }

// Blobs lists a mailbox's blob ids, sorted. A missing mailbox has none; anything in blobs/ that is not ours is
// skipped and counted.
func (s *Store) Blobs(mb Mailbox) (ids []string, unknown int, err error) {
	dir, err := Path(s.root, Loc{Kind: KindBlobs, Mailbox: mb})
	if err != nil {
		return nil, 0, err
	}
	if err := s.realDirs(dir); err != nil {
		return nil, 0, err
	}
	fans, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: %w", err)
	}
	for _, fan := range fans {
		fanDir, err := Path(s.root, Loc{Kind: KindFan, Mailbox: mb, Blob: fan.Name()})
		if err != nil || !fan.IsDir() {
			unknown++
			continue
		}
		files, err := s.fs.ReadDir(fanDir)
		if err != nil {
			return nil, 0, fmt.Errorf("store: %w", err)
		}
		for _, f := range files {
			id, ok := strings.CutSuffix(f.Name(), ".eml")
			if !ok || !ValidBlobID(id) || id[:2] != fan.Name() || !f.Type().IsRegular() {
				unknown++
				continue
			}
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, unknown, nil
}
