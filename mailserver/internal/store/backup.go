package store

import (
	"archive/tar"
	"bytes"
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
	"time"
)

// Backup and restore (docs/MAILSERVER.md, section 2 "Backup and restore"; decision D6: mk-admin backup writes
// files that the host's six-hourly backup picks up, and no backup credential enters this repository).
//
// A backup is one tar stream per tenant, made while mk-mail runs. Messages never change and the index journals
// only grow, so the order of the reads is what makes it consistent:
//
//  1. a mailbox's folders.json;
//  2. each listed folder's index: the snapshot, then the log. A snapshot is a file renamed into place and then
//     the log is cut, so the snapshot's identity is read before and after the log: if it changed, a snapshot
//     happened in between and the folder is read again. (The design paused snapshots during the copy; mk-admin is
//     another process, so this check takes the pause's place.) A folder removed meanwhile is left out of the list;
//  3. the blobs, so every blob the copied indexes name was there when they were read. A blob expunged in between
//     is missing from the backup, and the restore's check counts it;
//  4. the tenant's quarantine;
//  5. what litigation holds kept (hold.go), each note before its message;
//  6. from version 2, the tenant's calendars and contacts, when their roots are given (backupdav.go);
//  7. from version 3, the tenant's learned spam filter, bayes.db (M6.1, #1556): its token database is replaced
//     by a rename (WriteBayes), so the one file opened is whole, the training as it was at that moment.
//
// The stream starts with a manifest and ends with a marker that counts the files and bytes, so a cut backup is
// refused. Restore writes a tenant that does not exist yet into a staging directory under tmp/, opens and checks
// every mailbox and folder there, and only then renames the tenant into place.
//
// Not in a backup: tmp/, the inbound spool and the trace journal (minutes of transient data), and the ACME
// account key and certificate (a private key, and a certificate is issued again); and a mailbox's search/, which is
// made again from its messages (search.go).

// The backup format.
const (
	BackupFormat   = "mailkern-mail-backup"
	BackupVersion  = 3 // 2 adds the calendars and contacts (backupdav.go), 3 the learned spam filter; a restore reads 1 and 2 too
	backupBayes    = "bayes.db"
	backupManifest = "mailkern-backup.json"
	backupEnd      = "mailkern-backup-end.json"
	maxManifest    = 64 << 10
	maxIndexBackup = 256 << 20 // a folder's snapshot or log, held in memory while its consistency is checked
	maxBackupBlob  = 1 << 30
	// MaxBayesBackup is the largest bayes.db a backup copies or a restore writes: above the learning filter's own
	// largest file (bayes.MaxFileSize, about 17.6 MB; a test in package bayes keeps it so).
	MaxBayesBackup = 32 << 20
	indexRetries   = 5
)

// indexReadHook runs between the reads of a snapshot and its log; tests make a snapshot there.
var indexReadHook func()

// ErrTenantExists is a restore into a store that already holds the tenant.
var ErrTenantExists = errors.New("store: the tenant exists in this store; restore into a store without it")

// BackupManifest is a backup's first entry.
type BackupManifest struct {
	Format  string    `json:"format"`
	Version int       `json:"version"`
	Tenant  string    `json:"tenant"`
	Created time.Time `json:"created"`
}

// BackupStats counts what a backup wrote, or a restore read.
type BackupStats struct {
	Mailboxes   int `json:"mailboxes"`
	Folders     int `json:"folders"`
	Blobs       int `json:"blobs"`
	Quarantined int `json:"quarantined"`
	// Held counts the messages a litigation hold kept (hold.go); a backup from before holds has none.
	Held  int   `json:"held,omitempty"`
	Files int   `json:"files"` // every entry but the manifest and the end marker
	Bytes int64 `json:"bytes"`
	// Vanished counts blobs and held messages removed between their listing and their copy; Unknown, what is in
	// the tenant's directories and not the store's (skipped). Both are only set by a backup.
	Vanished int `json:"vanished,omitempty"`
	Unknown  int `json:"unknown,omitempty"`
	// Calendars and Contacts count the account directories of each (format version 2), when their roots were
	// given; their files and bytes are in Files and Bytes too.
	Calendars *DAVStats `json:"calendars,omitempty"`
	Contacts  *DAVStats `json:"contacts,omitempty"`
	// Bayes is 1 when the tenant's learned spam filter (bayes.db) is in the backup (format version 3); a tenant that
	// never trained one has none. Its file and bytes are in Files and Bytes too.
	Bayes int `json:"bayes,omitempty"`
}

// OpenForBackup opens an existing store for BackupTenant and Tenants only. Unlike New it writes nothing, and it
// leaves tmp/ alone: mk-mail may be writing a delivery there.
func OpenForBackup(root string, log *slog.Logger) (*Store, error) {
	if _, err := Path(root, Loc{Kind: KindTmpDir}); err != nil {
		return nil, err
	}
	if log == nil {
		return nil, errors.New("store: a logger is required")
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("store: no store at %s", root)
	}
	return &Store{root: root, fs: osFS{}, log: log, now: time.Now, handles: map[Mailbox]*Handle{}}, nil
}

// BackupDirAllowed reports whether out (clean and absolute, like root) may hold backup files: not the store's
// root, nor in its tenants/ or tmp/, nor in the spool's or the ACME directory's default places under it.
func BackupDirAllowed(root, out string) bool {
	if out == root {
		return false
	}
	for _, own := range []string{"tenants", "tmp", "spool", "acme", BackupCalendars, BackupContacts} {
		dir := filepath.Join(root, own)
		if out == dir || strings.HasPrefix(out, dir+string(filepath.Separator)) {
			return false
		}
	}
	return true
}

// Tenants lists the tenants in the store, sorted.
func (s *Store) Tenants() ([]string, error) {
	dir, err := Path(s.root, Loc{Kind: KindTenants})
	if err != nil {
		return nil, err
	}
	ids, _, err := s.listIDs(dir)
	return ids, err
}

// listIDs lists the store ids that are directories in dir, sorted; a missing dir has none.
func (s *Store) listIDs(dir string) (ids []string, unknown int, err error) {
	if err := s.realDirs(dir); err != nil {
		return nil, 0, err
	}
	entries, err := s.fs.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		if !ValidStoreID(e.Name()) || !e.IsDir() {
			unknown++
			continue
		}
		ids = append(ids, e.Name())
	}
	slices.Sort(ids)
	return ids, unknown, nil
}

type backupWriter struct {
	s  *Store
	tw *tar.Writer
	st BackupStats
	at time.Time
}

func (b *backupWriter) bytes(name string, data []byte) error {
	if err := b.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(data)), Mode: 0o600, ModTime: b.at}); err != nil {
		return err
	}
	_, err := b.tw.Write(data)
	return err
}

// file copies a regular file into the stream; a missing one is skipped (false).
func (b *backupWriter) file(name, path string, max int64) (bool, error) {
	info, err := b.s.fs.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: %w", err)
	case !info.Mode().IsRegular():
		return false, fmt.Errorf("store: %s is not a regular file", name)
	case info.Size() > max:
		return false, fmt.Errorf("store: %s is larger than %d bytes", name, max)
	}
	f, err := b.s.fs.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: %w", err)
	}
	defer f.Close()
	if err := b.tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: info.Size(), Mode: 0o600, ModTime: info.ModTime().UTC().Truncate(time.Second)}); err != nil {
		return false, err
	}
	n, err := io.Copy(b.tw, io.LimitReader(f, info.Size()))
	if err != nil {
		return false, err
	}
	if n != info.Size() {
		return false, fmt.Errorf("store: %s changed while it was copied", name)
	}
	b.st.Files++
	b.st.Bytes += n
	return true, nil
}

// BackupTenant writes a backup of one tenant's mail to w as a tar stream.
func (s *Store) BackupTenant(tenant string, w io.Writer) (BackupStats, error) {
	return s.BackupTenantWith(tenant, w, BackupOptions{})
}

// BackupTenantWith writes a backup of one tenant to w as a tar stream: its mail, and its calendars and contacts
// from the roots opts gives.
func (s *Store) BackupTenantWith(tenant string, w io.Writer, opts BackupOptions) (BackupStats, error) {
	if !ValidStoreID(tenant) {
		return BackupStats{}, errBadID
	}
	tdir, _ := Path(s.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: tenant}})
	if err := s.realDirs(tdir); err != nil {
		return BackupStats{}, err
	}
	if info, err := s.fs.Lstat(tdir); err != nil || !info.IsDir() {
		return BackupStats{}, fmt.Errorf("store: no tenant %s in this store", tenant)
	}
	b := &backupWriter{s: s, tw: tar.NewWriter(w), at: s.now().UTC().Truncate(time.Second)}
	manifest, _ := json.Marshal(BackupManifest{Format: BackupFormat, Version: BackupVersion, Tenant: tenant, Created: b.at})
	if err := b.bytes(backupManifest, manifest); err != nil {
		return b.st, err
	}
	mbDir, _ := Path(s.root, Loc{Kind: KindMailboxes, Mailbox: Mailbox{Tenant: tenant}})
	mailboxes, unknown, err := s.listIDs(mbDir)
	if err != nil {
		return b.st, err
	}
	b.st.Unknown += unknown
	for _, id := range mailboxes {
		if err := b.mailbox(Mailbox{Tenant: tenant, ID: id}); err != nil {
			return b.st, fmt.Errorf("mailbox %s: %w", id, err)
		}
	}
	qDir, _ := Path(s.root, Loc{Kind: KindQuarantines, Mailbox: Mailbox{Tenant: tenant}})
	held, unknown, err := s.listIDs(qDir)
	if err != nil {
		return b.st, err
	}
	b.st.Unknown += unknown
	for _, id := range held {
		if err := b.quarantine(Mailbox{Tenant: tenant, ID: id}); err != nil {
			return b.st, fmt.Errorf("quarantine %s: %w", id, err)
		}
	}
	hDir, _ := Path(s.root, Loc{Kind: KindHolds, Mailbox: Mailbox{Tenant: tenant}})
	kept, unknown, err := s.listIDs(hDir)
	if err != nil {
		return b.st, err
	}
	b.st.Unknown += unknown
	for _, id := range kept {
		if err := b.hold(Mailbox{Tenant: tenant, ID: id}); err != nil {
			return b.st, fmt.Errorf("hold %s: %w", id, err)
		}
	}
	bayesPath, _ := Path(s.root, Loc{Kind: KindBayes, Mailbox: Mailbox{Tenant: tenant}})
	if ok, err := b.file(backupBayes, bayesPath, MaxBayesBackup); err != nil {
		return b.st, fmt.Errorf("the learned spam filter: %w", err)
	} else if ok {
		b.st.Bayes = 1
	}
	for _, kr := range opts.roots() {
		st, err := b.dav(kr[0], kr[1], tenant)
		if err != nil {
			return b.st, err
		}
		if kr[0] == BackupCalendars {
			b.st.Calendars = st
		} else {
			b.st.Contacts = st
		}
	}
	end, _ := json.Marshal(b.st)
	if err := b.bytes(backupEnd, end); err != nil {
		return b.st, err
	}
	return b.st, b.tw.Close()
}

func (b *backupWriter) mailbox(mb Mailbox) error {
	s := b.s
	dir, _ := Path(s.root, Loc{Kind: KindMailbox, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return err
	}
	prefix := "mailboxes/" + mb.ID + "/"
	b.st.Mailboxes++
	listPath, _ := Path(s.root, Loc{Kind: KindFolderList, Mailbox: mb})
	if info, err := s.fs.Lstat(listPath); err == nil && !info.Mode().IsRegular() {
		return errors.New("store: folders.json is not a regular file")
	}
	data, err := s.readFile(listPath, maxFolderList)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// never opened: its blobs only (a restore opens it with the default folders)
	case err != nil:
		return err
	default:
		list, err := parseFolderList(data)
		if err != nil {
			return err
		}
		type index struct {
			id        string
			snap, log []byte
		}
		var kept []FolderInfo
		var indexes []index
		for _, fi := range list.Folders {
			snap, log, ok, err := s.readIndex(mb, fi.ID)
			if err != nil {
				return fmt.Errorf("folder %s: %w", fi.ID, err)
			}
			if ok {
				kept = append(kept, fi)
				indexes = append(indexes, index{fi.ID, snap, log})
			}
		}
		list.Folders = kept
		out, err := jsonIndent(list)
		if err != nil {
			return err
		}
		if err := b.bytes(prefix+"folders.json", out); err != nil {
			return err
		}
		b.st.Files++
		b.st.Bytes += int64(len(out))
		for _, ix := range indexes {
			for _, part := range []struct {
				name string
				data []byte
			}{{"index.snap", ix.snap}, {"index.log", ix.log}} {
				if part.data == nil {
					continue
				}
				if err := b.bytes(prefix+"folders/"+ix.id+"/"+part.name, part.data); err != nil {
					return err
				}
				b.st.Files++
				b.st.Bytes += int64(len(part.data))
			}
			b.st.Folders++
		}
	}
	blobs, unknown, err := s.Blobs(mb)
	if err != nil {
		return err
	}
	b.st.Unknown += unknown
	for _, id := range blobs {
		p, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: mb, Blob: id})
		ok, err := b.file(prefix+"blobs/"+id[:2]+"/"+id+".eml", p, maxBackupBlob)
		if err != nil {
			return err
		}
		if ok {
			b.st.Blobs++
		} else {
			b.st.Vanished++
		}
	}
	// The settings (settings.go), each read whole: one is replaced by a rename, so the copy is the old document or
	// the new one. The extensions' settings come after the core's, the legacy ones they claimed (settings.go) first.
	extSettings, err := s.extSettingNames(mb)
	if err != nil {
		return err
	}
	for _, name := range slices.Concat(SettingNames, LegacySettingNames(), extSettings) {
		data, err := s.ReadSetting(mb, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("setting %s: %w", name, err)
		}
		if err := b.bytes(prefix+"settings/"+name+".json", data); err != nil {
			return err
		}
		b.st.Files++
		b.st.Bytes += int64(len(data))
	}
	return nil
}

func (b *backupWriter) quarantine(mb Mailbox) error {
	s := b.s
	dir, _ := Path(s.root, Loc{Kind: KindQuarantine, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return err
	}
	entries, err := s.fs.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".eml")
		if !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
			b.st.Unknown++
			continue
		}
		p, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mb, Blob: id})
		ok, err := b.file("quarantine/"+mb.ID+"/"+id+".eml", p, maxBackupBlob)
		if err != nil {
			return err
		}
		if ok {
			b.st.Quarantined++
		} else {
			b.st.Vanished++
		}
	}
	return nil
}

// hold copies what a litigation hold kept of a mailbox (hold.go): each note, then its message.
func (b *backupWriter) hold(mb Mailbox) error {
	s := b.s
	dir, _ := Path(s.root, Loc{Kind: KindHold, Mailbox: mb})
	if err := s.realDirs(dir); err != nil {
		return err
	}
	entries, err := s.fs.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && ValidBlobID(id) {
			continue // with its message
		}
		id, ok := strings.CutSuffix(e.Name(), ".eml")
		if !ok || !ValidBlobID(id) || !e.Type().IsRegular() {
			b.st.Unknown++
			continue
		}
		notePath, _ := Path(s.root, Loc{Kind: KindHeldNote, Mailbox: mb, Blob: id})
		note, err := s.readFile(notePath, maxHeldNote)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		default:
			if err := b.bytes("holds/"+mb.ID+"/"+id+".json", note); err != nil {
				return err
			}
			b.st.Files++
			b.st.Bytes += int64(len(note))
		}
		p, _ := Path(s.root, Loc{Kind: KindHeldCopy, Mailbox: mb, Blob: id})
		ok, err = b.file("holds/"+mb.ID+"/"+id+".eml", p, maxBackupBlob)
		if err != nil {
			return err
		}
		if ok {
			b.st.Held++
		} else {
			b.st.Vanished++
		}
	}
	return nil
}

// readIndex reads a folder's snapshot and log as one consistent pair (see the top of this file). ok is false
// when the folder has neither, as after its removal.
func (s *Store) readIndex(mb Mailbox, folder string) (snap, log []byte, ok bool, err error) {
	snapPath, _ := Path(s.root, Loc{Kind: KindSnapshot, Mailbox: mb, Folder: folder})
	logPath, _ := Path(s.root, Loc{Kind: KindLog, Mailbox: mb, Folder: folder})
	if err := s.realDirs(filepath.Dir(logPath)); err != nil {
		return nil, nil, false, err
	}
	read := func(p string) ([]byte, error) {
		info, err := s.fs.Lstat(p)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("store: an index file is not a regular file")
		}
		return s.readFile(p, maxIndexBackup)
	}
	for range indexRetries {
		before, berr := s.fs.Lstat(snapPath)
		if berr != nil && !errors.Is(berr, fs.ErrNotExist) {
			return nil, nil, false, fmt.Errorf("store: %w", berr)
		}
		snap = nil
		if berr == nil {
			if snap, err = read(snapPath); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, nil, false, err
			}
		}
		if indexReadHook != nil {
			indexReadHook()
		}
		log, err = read(logPath)
		if errors.Is(err, fs.ErrNotExist) {
			log = nil
		} else if err != nil {
			return nil, nil, false, err
		}
		after, aerr := s.fs.Lstat(snapPath)
		same := berr != nil && errors.Is(aerr, fs.ErrNotExist) ||
			berr == nil && aerr == nil && os.SameFile(before, after) && before.ModTime().Equal(after.ModTime()) && before.Size() == after.Size()
		if same {
			return snap, log, snap != nil || log != nil, nil
		}
	}
	return nil, nil, false, errors.New("store: the folder's index kept changing while it was read; try again")
}

// RestoreReport is what a restore read and what its check found.
type RestoreReport struct {
	BackupStats
	Tenant  string    `json:"tenant"`
	Created time.Time `json:"created"`
	// Messages are the messages the restored indexes hold; Missing those whose file is not in the backup (expunged
	// while it was made); Orphans the files no index names (delivered while it was made).
	Messages int `json:"messages"`
	Missing  int `json:"missing"`
	Orphans  int `json:"orphans"`
	// Damaged names the folders whose index did not load, as "mailbox/folder: error", and the calendars and
	// address books whose check failed, as "calendars/mailbox/...: error".
	Damaged []string `json:"damaged,omitempty"`
	// CalendarCheck and ContactCheck are what the check of the restored calendars and contacts found, when the
	// backup held them and the restore was given a check.
	CalendarCheck *DAVCheck `json:"calendarCheck,omitempty"`
	ContactCheck  *DAVCheck `json:"contactCheck,omitempty"`
	// SkippedErased are the store ids an erasure took since the backup was made (#1572): the tenant's when the whole
	// tenant is erased, and nothing is restored then; else the mailboxes left out of the restore.
	SkippedErased []string `json:"skipped_erased,omitempty"`
}

// backupEntry maps an entry name to its place in the store, or fails for any name that is not one.
func backupEntry(tenant, name string) (Loc, int64, bool) {
	p := strings.Split(name, "/")
	mb := Mailbox{Tenant: tenant}
	switch {
	case len(p) == 1 && p[0] == backupBayes:
		return Loc{Kind: KindBayes, Mailbox: mb}, MaxBayesBackup, true
	case len(p) == 3 && p[0] == "mailboxes" && p[2] == "folders.json":
		mb.ID = p[1]
		return Loc{Kind: KindFolderList, Mailbox: mb}, maxFolderList, mb.Valid()
	case len(p) == 5 && p[0] == "mailboxes" && p[2] == "folders" && (p[4] == "index.snap" || p[4] == "index.log"):
		mb.ID = p[1]
		kind := KindSnapshot
		if p[4] == "index.log" {
			kind = KindLog
		}
		return Loc{Kind: kind, Mailbox: mb, Folder: p[3]}, maxIndexBackup, mb.Valid() && ValidStoreID(p[3])
	case len(p) == 4 && p[0] == "mailboxes" && p[2] == "settings":
		mb.ID = p[1]
		name, ok := strings.CutSuffix(p[3], ".json")
		return Loc{Kind: KindSetting, Mailbox: mb, Setting: name}, MaxSetting, ok && mb.Valid() && ValidSettingName(name)
	case len(p) == 5 && p[0] == "mailboxes" && p[2] == "blobs":
		mb.ID = p[1]
		id, ok := strings.CutSuffix(p[4], ".eml")
		return Loc{Kind: KindBlob, Mailbox: mb, Blob: id}, maxBackupBlob, ok && mb.Valid() && ValidBlobID(id) && p[3] == id[:2]
	case len(p) == 3 && p[0] == "quarantine":
		mb.ID = p[1]
		id, ok := strings.CutSuffix(p[2], ".eml")
		return Loc{Kind: KindQuarantined, Mailbox: mb, Blob: id}, maxBackupBlob, ok && mb.Valid() && ValidBlobID(id)
	case len(p) == 3 && p[0] == "holds":
		mb.ID = p[1]
		if id, ok := strings.CutSuffix(p[2], ".json"); ok {
			return Loc{Kind: KindHeldNote, Mailbox: mb, Blob: id}, maxHeldNote, mb.Valid() && ValidBlobID(id)
		}
		id, ok := strings.CutSuffix(p[2], ".eml")
		return Loc{Kind: KindHeldCopy, Mailbox: mb, Blob: id}, maxBackupBlob, ok && mb.Valid() && ValidBlobID(id)
	}
	return Loc{}, 0, false
}

// readMarker reads a small JSON entry strictly.
func readMarker(tr *tar.Reader, h *tar.Header, name string, into any) error {
	if h.Name != name || h.Typeflag != tar.TypeReg || h.Size > maxManifest {
		return fmt.Errorf("store: not a Mailkern backup: expected %s", name)
	}
	data, err := io.ReadAll(io.LimitReader(tr, maxManifest))
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("store: %s: %w", name, err)
	}
	return nil
}

// RestoreTenant restores a backup (a tar stream) into the store at root, which must not hold its tenant. The
// store may be in use by mk-mail: nothing outside the new tenant and a staging directory in tmp/ is touched.
func RestoreTenant(root string, r io.Reader, log *slog.Logger) (RestoreReport, error) {
	return RestoreTenantWith(root, r, log, RestoreOptions{})
}

// RestoreTenantWith is RestoreTenant that also puts the backup's calendars and contacts under the roots opts gives,
// checks them with opts.Check, and moves them into place with the mail. A backup that holds them is refused when
// their root is not given.
func RestoreTenantWith(root string, r io.Reader, log *slog.Logger, opts RestoreOptions) (RestoreReport, error) {
	var rep RestoreReport
	tmpDir, err := Path(root, Loc{Kind: KindTmpDir})
	if err != nil {
		return rep, err
	}
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil {
		return rep, fmt.Errorf("store: not a Mailkern backup: %w", err)
	}
	var m BackupManifest
	if err := readMarker(tr, h, backupManifest, &m); err != nil {
		return rep, err
	}
	if m.Format != BackupFormat || m.Version < 1 || m.Version > BackupVersion || !ValidStoreID(m.Tenant) {
		return rep, fmt.Errorf("store: a backup of format %q version %d, not %s %d", printableName(m.Format), m.Version, BackupFormat, BackupVersion)
	}
	rep.Tenant, rep.Created = m.Tenant, m.Created
	tenant := Mailbox{Tenant: m.Tenant}
	// an erased tenant is never brought back (#1572): its tombstone in the store, or the control plane's list
	tomb, _ := Path(root, Loc{Kind: KindTenantErased, Mailbox: tenant})
	if _, err := os.Lstat(tomb); err == nil || opts.Erased.Tenant(m.Tenant) {
		rep.SkippedErased = []string{m.Tenant}
		return rep, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return rep, fmt.Errorf("store: %w", err)
	}
	dest, _ := Path(root, Loc{Kind: KindTenant, Mailbox: tenant})
	if _, err := os.Lstat(dest); err == nil {
		return rep, ErrTenantExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return rep, fmt.Errorf("store: %w", err)
	}
	for _, kind := range []string{BackupCalendars, BackupContacts} {
		if r := opts.root(kind); r != "" {
			if _, ok, err := davTenantDir(r, m.Tenant); err != nil {
				return rep, err
			} else if ok {
				return rep, fmt.Errorf("%w (its %s)", ErrTenantExists, kind)
			}
		}
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return rep, fmt.Errorf("store: %w", err)
	}
	stage, err := os.MkdirTemp(tmpDir, "restore-")
	if err != nil {
		return rep, fmt.Errorf("store: %w", err)
	}
	defer os.RemoveAll(stage)

	mailboxes, quarantines, dirs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	davStages := map[string]*davStage{}
	// the erased mailboxes left out (#1572): their entries are read and counted for the end marker, never written
	skipped, davSkipped := map[string]bool{}, map[string]DAVStats{}
	defer func() {
		for _, d := range davStages {
			_ = os.RemoveAll(d.dir)
		}
	}()
	var end *BackupStats
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rep, fmt.Errorf("store: the backup cannot be read: %w", err)
		}
		if end != nil {
			return rep, errors.New("store: entries after the end marker")
		}
		if h.Name == backupEnd {
			end = &BackupStats{}
			if err := readMarker(tr, h, backupEnd, end); err != nil {
				return rep, err
			}
			continue
		}
		if kind, mailbox, rel, ok := davEntry(m.Tenant, h.Name); ok && m.Version >= 2 {
			if h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > maxDAVFile {
				return rep, fmt.Errorf("store: the backup holds an entry that is not the store's: %q", printableName(h.Name))
			}
			if opts.Erased.Mailbox(Mailbox{Tenant: m.Tenant, ID: mailbox}) { // read and counted, never written (#1572)
				n, err := io.Copy(io.Discard, io.LimitReader(tr, h.Size))
				if err != nil {
					return rep, fmt.Errorf("store: the backup cannot be read: %w", err)
				}
				skipped[mailbox] = true
				st := davSkipped[kind]
				st.Files++
				st.Bytes += n
				davSkipped[kind] = st
				rep.Files++
				rep.Bytes += n
				continue
			}
			d := davStages[kind]
			if d == nil {
				if d, err = newDAVStage(kind, opts.root(kind), m.Tenant); err != nil {
					return rep, err
				}
				davStages[kind] = d
			}
			n, err := writeEntry(d.path(rel), tr, h.Size, d.dirs)
			if err != nil {
				return rep, err
			}
			d.mailboxes[mailbox] = true
			d.stats.Files++
			d.stats.Bytes += n
			rep.Files++
			rep.Bytes += n
			continue
		}
		loc, max, ok := backupEntry(m.Tenant, h.Name)
		if loc.Kind == KindBayes && (m.Version < 3 || rep.Bayes > 0) { // only from version 3, and once
			ok = false
		}
		if !ok || h.Typeflag != tar.TypeReg || h.Size < 0 || h.Size > max {
			return rep, fmt.Errorf("store: the backup holds an entry that is not the store's: %q", printableName(h.Name))
		}
		if opts.Erased.Mailbox(loc.Mailbox) {
			n, err := io.Copy(io.Discard, io.LimitReader(tr, h.Size))
			if err != nil {
				return rep, fmt.Errorf("store: the backup cannot be read: %w", err)
			}
			skipped[loc.Mailbox.ID] = true
			rep.Files++
			rep.Bytes += n
			switch loc.Kind {
			case KindBlob:
				rep.Blobs++
			case KindQuarantined:
				rep.Quarantined++
			case KindHeldCopy:
				rep.Held++
			}
			continue
		}
		p, _ := Path(stage, loc)
		n, err := writeEntry(p, tr, h.Size, dirs)
		if err != nil {
			return rep, err
		}
		rep.Files++
		rep.Bytes += n
		switch loc.Kind {
		case KindFolderList:
			mailboxes[loc.Mailbox.ID] = true
		case KindSnapshot, KindLog, KindSetting:
			mailboxes[loc.Mailbox.ID] = true
		case KindBlob:
			mailboxes[loc.Mailbox.ID] = true
			rep.Blobs++
		case KindQuarantined:
			quarantines[loc.Mailbox.ID] = true
			rep.Quarantined++
		case KindHeldCopy:
			rep.Held++
		case KindBayes:
			rep.Bayes++
		}
	}
	for kind, d := range davStages {
		st := d.stats
		st.Accounts = len(d.mailboxes) // an account directory without files is not in the stream
		if kind == BackupCalendars {
			rep.Calendars = &st
		} else {
			rep.Contacts = &st
		}
	}
	read := func(kind string, restored *DAVStats) *DAVStats { // what the stream held: restored and left out
		s, ok := davSkipped[kind]
		if !ok {
			return restored
		}
		if restored != nil {
			s.Files += restored.Files
			s.Bytes += restored.Bytes
		}
		return &s
	}
	for id := range skipped {
		rep.SkippedErased = append(rep.SkippedErased, id)
	}
	slices.Sort(rep.SkippedErased)
	if end == nil || end.Files != rep.Files || end.Bytes != rep.Bytes || end.Blobs != rep.Blobs || end.Quarantined != rep.Quarantined || end.Held != rep.Held || end.Bayes != rep.Bayes ||
		!davMatches(end.Calendars, read(BackupCalendars, rep.Calendars)) || !davMatches(end.Contacts, read(BackupContacts, rep.Contacts)) {
		return rep, errors.New("store: the backup is incomplete: its end marker is missing or does not match")
	}
	rep.Mailboxes, rep.Unknown, rep.Vanished = len(mailboxes), 0, end.Vanished

	// The check: every restored mailbox opens, every folder loads, every indexed message has its file.
	st, err := New(stage, log)
	if err != nil {
		return rep, err
	}
	ids := make([]string, 0, len(mailboxes))
	for id := range mailboxes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		mb := Mailbox{Tenant: m.Tenant, ID: id}
		h, err := st.Open(mb)
		if err != nil {
			rep.Damaged = append(rep.Damaged, id+": "+err.Error())
			continue
		}
		indexed := map[string]bool{}
		for _, fi := range h.Folders() {
			msgs, err := h.Messages(fi.ID)
			if err != nil {
				rep.Damaged = append(rep.Damaged, id+"/"+fi.ID+": "+err.Error())
				continue
			}
			rep.Folders++
			for _, msg := range msgs {
				rep.Messages++
				indexed[msg.Blob] = true
				if have, err := st.Has(mb, msg.Blob); err != nil || !have {
					rep.Missing++
				}
			}
		}
		blobs, _, err := st.Blobs(mb)
		if err != nil {
			return rep, err
		}
		for _, b := range blobs {
			if !indexed[b] {
				rep.Orphans++
			}
		}
	}
	// The check of the calendars and contacts, by the caller's checker (the store does not know their formats).
	for _, kind := range []string{BackupCalendars, BackupContacts} {
		d := davStages[kind]
		if d == nil || opts.Check == nil {
			continue
		}
		c, err := opts.Check(kind, d.dir, m.Tenant, d.mailboxList())
		if err != nil {
			return rep, fmt.Errorf("store: checking the restored %s: %w", kind, err)
		}
		for _, dmg := range c.Damaged {
			rep.Damaged = append(rep.Damaged, kind+"/"+dmg)
		}
		if kind == BackupCalendars {
			rep.CalendarCheck = &c
		} else {
			rep.ContactCheck = &c
		}
	}
	for d := range dirs {
		if err := syncDir(d); err != nil {
			return rep, err
		}
	}
	// Into place: the calendars and contacts first, then the tenant's mail directory, each in one rename. When a
	// later rename fails, the earlier ones are moved back, so a failed restore leaves no part of the tenant.
	var moved []*davStage
	undo := func() {
		for _, d := range moved {
			d.back(m.Tenant)
		}
	}
	for _, kind := range []string{BackupCalendars, BackupContacts} {
		if d := davStages[kind]; d != nil {
			if err := d.into(m.Tenant); err != nil {
				undo()
				return rep, err
			}
			moved = append(moved, d)
		}
	}
	tenants, _ := Path(root, Loc{Kind: KindTenants})
	if err := os.MkdirAll(tenants, 0o700); err != nil {
		undo()
		return rep, fmt.Errorf("store: %w", err)
	}
	from, _ := Path(stage, Loc{Kind: KindTenant, Mailbox: tenant})
	if err := os.MkdirAll(from, 0o700); err != nil { // a backup of a tenant without mailboxes
		undo()
		return rep, fmt.Errorf("store: %w", err)
	}
	if err := syncDir(filepath.Dir(from)); err != nil {
		undo()
		return rep, err
	}
	if err := os.Rename(from, dest); err != nil {
		undo()
		if _, serr := os.Lstat(dest); serr == nil {
			return rep, ErrTenantExists
		}
		return rep, fmt.Errorf("store: %w", err)
	}
	return rep, syncDir(tenants)
}

// writeEntry writes one entry of a backup to p, a new file, and notes its directory for the fsync.
func writeEntry(p string, r io.Reader, size int64, dirs map[string]bool) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return 0, fmt.Errorf("store: %w", err)
	}
	dirs[filepath.Dir(p)] = true
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("store: an entry twice, or it cannot be written: %w", err)
	}
	n, err := io.Copy(f, io.LimitReader(r, size))
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, fmt.Errorf("store: %w", err)
	}
	return n, nil
}

// davMatches compares the files and bytes of one kind in the end marker with what a restore read.
func davMatches(end, read *DAVStats) bool {
	var e, r DAVStats
	if end != nil {
		e = *end
	}
	if read != nil {
		r = *read
	}
	return e.Files == r.Files && e.Bytes == r.Bytes
}

func syncDir(dir string) error {
	return osFS{}.SyncDir(dir)
}

// printableName cuts a name from a backup to 200 bytes of printable ASCII, for error texts.
func printableName(s string) string {
	b := []byte(s)
	if len(b) > 200 {
		b = b[:200]
	}
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}
