package store

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// Handle is an open mailbox: its folder list and the indexes of the folders used so far. The store keeps one
// Handle per mailbox, so every session and the delivery share it; its methods are safe for concurrent use.
//
// Every change is durable before the method returns: a folder change is a record appended to the folder's
// index.log and fsynced (then applied in memory), a folder-list change is a new folders.json written to tmp,
// fsynced and renamed.
type Handle struct {
	s  *Store
	mb Mailbox

	mu      useMutex
	list    folderList
	folders map[string]*folder
	broken  map[string]error
	// the usage over every folder, for the quota: written under mu, read without it by the other mailboxes of a
	// pool (quota.go), so that a check never takes another mailbox's lock
	usedBytes    atomic.Int64
	usedMessages atomic.Int64
	// inTenant is set once the usage is in the tenant's storage counter (tenant_usage.go, #1550)
	inTenant atomic.Bool
	// changes counts every change, for the JMAP states (changes.go)
	changes changeLog
	// threads is the thread index, built on first use (threads.go)
	threads *threadIndex
}

// Errors of the mailbox operations.
var (
	ErrNoFolder       = errors.New("store: no such folder")
	ErrFolderExists   = errors.New("store: the folder exists")
	ErrNoMessage      = errors.New("store: no such message")
	ErrFolderFull     = errors.New("store: the folder holds the most messages it can")
	ErrNotAllowed     = errors.New("store: INBOX cannot be renamed or deleted, nor a folder with folders below it")
	ErrTooManyFolders = errors.New("store: the mailbox holds the most folders it can")
	ErrFolderNotEmpty = errors.New("store: the folder holds messages")
)

// Open returns the mailbox's handle, making the mailbox with its default folders (INBOX, Sent, Drafts, Trash,
// Junk, Archive) on first use.
func (s *Store) Open(mb Mailbox) (*Handle, error) {
	if !mb.Valid() {
		return nil, errBadID
	}
	if s.gone(mb) {
		return nil, ErrGone
	}
	s.handlesMu.Lock()
	defer s.handlesMu.Unlock()
	if h := s.handles[mb]; h != nil {
		return h, nil
	}
	h := &Handle{s: s, mb: mb, folders: map[string]*folder{}, broken: map[string]error{}, changes: newChangeLog()}
	h.mu.use = s.useOf(mb)
	h.changes.notify = func() { s.changed(mb) }
	for _, k := range []Kind{KindBlobs, KindFolders} {
		dir, _ := Path(s.root, Loc{Kind: k, Mailbox: mb})
		if err := s.realDirs(dir); err != nil {
			return nil, err
		}
	}
	listPath, _ := Path(s.root, Loc{Kind: KindFolderList, Mailbox: mb})
	if info, err := s.fs.Lstat(listPath); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("store: folders.json is not a regular file")
	}
	data, err := s.readFile(listPath, maxFolderList)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := h.create(); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		if h.list, err = parseFolderList(data); err != nil {
			return nil, err
		}
	}
	h.countUsage()
	if s.tenantCounter(mb.Tenant).counted.Load() {
		h.joinTenantLocked() // #1550: a mailbox opened after its tenant's count joins at once
	}
	s.handles[mb] = h
	return h, nil
}

func (s *Store) readFile(name string, max int64) ([]byte, error) {
	f, err := s.fs.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("store: %s is larger than %d bytes", name, max)
	}
	return data, nil
}

// create makes a new mailbox's default folders, then its folders.json.
func (h *Handle) create() error {
	h.list = folderList{Version: FolderListVersion}
	for _, d := range defaultFolders {
		fi, err := h.newFolder(d.name, d.role)
		if err != nil {
			return err
		}
		h.list.Folders = append(h.list.Folders, fi)
	}
	return h.writeList(h.list)
}

// nextUIDValidity is the creation time in seconds, or one more than the last given if that is not lower.
func (h *Handle) nextUIDValidity() (uint32, error) {
	v := uint32(h.s.now().Unix())
	if v <= h.list.LastUIDValidity {
		if h.list.LastUIDValidity == ^uint32(0) {
			return 0, errors.New("store: no UIDVALIDITY left in this mailbox")
		}
		v = h.list.LastUIDValidity + 1
	}
	return v, nil
}

// newFolder makes a folder's directory and its index.log with the header record. The folder is listed only
// once folders.json is written, so a crash in between leaves an unlisted directory and nothing else.
func (h *Handle) newFolder(name, role string) (FolderInfo, error) {
	if h.s.gone(h.mb) {
		return FolderInfo{}, ErrGone
	}
	v, err := h.nextUIDValidity()
	if err != nil {
		return FolderInfo{}, err
	}
	fi := FolderInfo{ID: newStoreID(), Name: name, Role: role, UIDValidity: v, Subscribed: true}
	dir, _ := Path(h.s.root, Loc{Kind: KindFolder, Mailbox: h.mb, Folder: fi.ID})
	if err := h.s.mkdirs(dir); err != nil {
		return FolderInfo{}, err
	}
	f := newFolder(fi.ID)
	f.header, f.uidValidity, f.uidNext = true, v, 1
	if err := h.writeRecords(f, []record{{T: recHeader, UIDValidity: v, UIDNext: 1}}); err != nil {
		return FolderInfo{}, err
	}
	h.list.LastUIDValidity = v
	h.folders[fi.ID] = f
	return fi, nil
}

// newStoreID is a random UUID (version 4), the form of a store id.
func newStoreID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	x := hex.EncodeToString(b[:])
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// newBlobID is a random blob id, for a message that does not come from the spool.
func newBlobID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// writeList makes l durable as folders.json, then makes it the handle's list.
func (h *Handle) writeList(l folderList) error {
	if h.s.gone(h.mb) {
		return ErrGone
	}
	if err := l.check(); err != nil {
		return err
	}
	data, err := jsonIndent(l)
	if err != nil {
		return err
	}
	final, _ := Path(h.s.root, Loc{Kind: KindFolderList, Mailbox: h.mb})
	err = h.s.writeAtomic(final, func(w io.Writer) error { _, err := w.Write(data); return err })
	if err != nil && !errors.Is(err, errUnsynced) {
		return err
	}
	// Unsynced, the new list is what the disk has now, so memory takes it too and the error is still told (#1231).
	// Before, memory kept the old list: a folder whose delete failed so stayed open and took mail that a restart
	// lost, and the next write of the list put back what the disk had dropped.
	h.changes.list(h.list.Folders, l.Folders)
	h.list = l
	return err
}

// errUnsynced is a write whose file is in place, but whose directory could not be synced afterwards (#1231): the
// store reads the new file from now on, and a power cut may still undo the rename.
var errUnsynced = errors.New("store: the file is in place, but its directory could not be synced")

// writeAtomic writes a file in tmp/, fsyncs it, renames it to final and fsyncs final's directory. When only that last
// fsync fails, the error is errUnsynced: the new file is what the disk has now.
func (s *Store) writeAtomic(final string, write func(io.Writer) error) error {
	tmp, _ := Path(s.root, Loc{Kind: KindTmp, Blob: newBlobID()})
	f, err := s.fs.Create(tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	bw := bufio.NewWriterSize(f, 64<<10)
	err = write(bw)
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
		dir := filepath.Dir(final)
		if err = s.mkdirs(dir); err == nil {
			if err = s.fs.Rename(tmp, final); err == nil {
				if err := s.fs.SyncDir(dir); err != nil {
					return fmt.Errorf("%w: %w", errUnsynced, err)
				}
				return nil
			}
		}
	}
	_ = s.fs.Remove(tmp)
	return fmt.Errorf("store: %w", err)
}

// writeRecords appends records to a folder's log and fsyncs it. On a failure the log is cut back to its length
// before, so a partial record never sits in front of later ones; if even that fails, the folder is reloaded
// from disk on its next use.
func (h *Handle) writeRecords(f *folder, recs []record) error {
	var buf []byte
	for _, r := range recs {
		frame, err := encodeFrame(r)
		if err != nil {
			return err
		}
		buf = append(buf, frame...)
	}
	logPath, _ := Path(h.s.root, Loc{Kind: KindLog, Mailbox: h.mb, Folder: f.id})
	w, err := h.s.fs.Append(logPath)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	_, err = w.Write(buf)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if terr := h.s.fs.Truncate(logPath, f.logBytes); terr != nil {
			delete(h.folders, f.id)
		}
		return fmt.Errorf("store: %w", err)
	}
	h.changes.records(f.id)
	f.logRecords += len(recs)
	f.logBytes += int64(len(buf))
	return nil
}

// folder returns a folder's index, loading it on first use: the snapshot, then the log. A torn last record of
// the log is dropped and cut off; any other damage stops this folder (the error says so) and no other.
func (h *Handle) folder(id string) (*folder, error) {
	if h.s.gone(h.mb) {
		return nil, ErrGone
	}
	if f := h.folders[id]; f != nil {
		return f, nil
	}
	if err := h.broken[id]; err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.ID == id }) {
		return nil, ErrNoFolder
	}
	f, err := h.load(id)
	if err != nil {
		if errors.Is(err, errCorrupt) {
			h.broken[id] = err
			h.s.log.Error("folder index damaged; the folder is stopped", "tenant", h.mb.Tenant, "mailbox", h.mb.ID, "folder", id, "error", err.Error())
		}
		return nil, err
	}
	h.folders[id] = f
	return f, nil
}

func (h *Handle) load(id string) (*folder, error) {
	f := newFolder(id)
	snap, _ := Path(h.s.root, Loc{Kind: KindSnapshot, Mailbox: h.mb, Folder: id})
	logPath, _ := Path(h.s.root, Loc{Kind: KindLog, Mailbox: h.mb, Folder: id})
	if err := h.s.realDirs(filepath.Dir(logPath)); err != nil {
		return nil, fmt.Errorf("%w: %v", errCorrupt, err)
	}
	for _, p := range []string{snap, logPath} {
		if info, err := h.s.fs.Lstat(p); err == nil && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: an index file is not a regular file", errCorrupt)
		}
	}
	if r, err := h.s.fs.Open(snap); err == nil {
		_, _, err = readFrames(r, false, func(rec record) error { return f.apply(rec, true) })
		r.Close()
		if err != nil {
			return nil, err
		}
		if !f.header {
			return nil, fmt.Errorf("%w: an empty snapshot", errCorrupt)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("store: %w", err)
	}
	r, err := h.s.fs.Open(logPath)
	switch {
	case errors.Is(err, fs.ErrNotExist) && f.header:
		return f, nil
	case err != nil:
		return nil, fmt.Errorf("%w: %v", errCorrupt, err)
	}
	count := 0
	good, torn, err := readFrames(r, true, func(rec record) error { count++; return f.apply(rec, false) })
	r.Close()
	if err != nil {
		return nil, err
	}
	if !f.header {
		return nil, fmt.Errorf("%w: no header", errCorrupt)
	}
	if torn {
		if err := h.s.fs.Truncate(logPath, good); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
		h.s.log.Warn("a torn last record of a folder index was dropped", "tenant", h.mb.Tenant, "mailbox", h.mb.ID, "folder", id, "kept_bytes", good)
	}
	f.logRecords, f.logBytes = count, good
	return f, nil
}

// maybeSnapshot folds the log into a new snapshot once it is long. A failure is logged; the log stays valid.
func (h *Handle) maybeSnapshot(f *folder) {
	if f.logRecords < snapshotRecords && f.logBytes < snapshotBytes {
		return
	}
	if err := h.snapshot(f); err != nil {
		h.s.log.Error("folder snapshot failed; the log stays", "tenant", h.mb.Tenant, "mailbox", h.mb.ID, "folder", f.id, "error", err.Error())
	}
}

// snapshot writes the folder's state as index.snap (tmp, fsync, rename, directory fsync) and then cuts the log.
// A crash between the two leaves records in the log that are already in the snapshot; the load skips them by
// their modseq. Expunged messages' spool references are forgotten here.
func (h *Handle) snapshot(f *folder) error {
	snap, _ := Path(h.s.root, Loc{Kind: KindSnapshot, Mailbox: h.mb, Folder: f.id})
	logPath, _ := Path(h.s.root, Loc{Kind: KindLog, Mailbox: h.mb, Folder: f.id})
	err := h.s.writeAtomic(snap, func(w io.Writer) error {
		return f.snapshot(func(r record) error {
			frame, err := encodeFrame(r)
			if err == nil {
				_, err = w.Write(frame)
			}
			return err
		})
	})
	if err != nil {
		return err
	}
	if err := h.s.fs.Truncate(logPath, 0); err != nil {
		delete(h.folders, f.id) // reloaded from the snapshot and the uncut log on next use
		return fmt.Errorf("store: %w", err)
	}
	f.logRecords, f.logBytes, f.fromSnap, f.snapModSeq = 0, 0, true, f.highest
	live := make(map[uint32]bool, len(f.msgs))
	for _, m := range f.msgs {
		live[m.UID] = true
	}
	for ref, uid := range f.spoolRefs {
		if !live[uid] {
			delete(f.spoolRefs, ref)
		}
	}
	return nil
}

// Folders returns the mailbox's folders, sorted by name with INBOX first.
func (h *Handle) Folders() []FolderInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := slices.Clone(h.list.Folders)
	slices.SortFunc(out, func(a, b FolderInfo) int {
		switch {
		case a.Name == inboxName:
			return -1
		case b.Name == inboxName:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// FolderByName finds a folder by its full name; any case of INBOX is INBOX.
func (h *Handle) FolderByName(name string) (FolderInfo, bool) {
	name, err := CheckFolderName(name)
	if err != nil {
		return FolderInfo{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.Name == name })
	if i < 0 {
		return FolderInfo{}, false
	}
	return h.list.Folders[i], true
}

// Inbox returns INBOX's folder id.
func (h *Handle) Inbox() string {
	fi, _ := h.FolderByName(inboxName)
	return fi.ID
}

// CreateFolder makes a folder, and any missing parent of it (RFC 9051, 6.3.4).
func (h *Handle) CreateFolder(name string) (FolderInfo, error) {
	name, err := CheckFolderName(name)
	if err != nil {
		return FolderInfo{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.indexOf(name) >= 0 {
		return FolderInfo{}, ErrFolderExists
	}
	parts := strings.Split(name, FolderDelimiter)
	var missing []string
	for i := 1; i <= len(parts); i++ {
		if n := strings.Join(parts[:i], FolderDelimiter); h.indexOf(n) < 0 {
			missing = append(missing, n)
		}
	}
	if len(h.list.Folders)+len(missing) > MaxFolders {
		return FolderInfo{}, fmt.Errorf("%w: at most %d", ErrTooManyFolders, MaxFolders)
	}
	l := h.list
	l.Folders = slices.Clone(l.Folders)
	var made FolderInfo
	for _, n := range missing {
		fi, err := h.newFolder(n, "")
		if err != nil {
			return FolderInfo{}, err
		}
		l.Folders, made = append(l.Folders, fi), fi
	}
	l.LastUIDValidity = h.list.LastUIDValidity
	if err := h.writeList(l); err != nil {
		return FolderInfo{}, err
	}
	return made, nil
}

func (h *Handle) indexOf(name string) int {
	return slices.IndexFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.Name == name })
}

// RenameFolder gives a folder, and every folder below it, a new name. Ids and UIDVALIDITY stay. INBOX is not
// renamed here (RFC 9051 makes that a move of its messages).
func (h *Handle) RenameFolder(id, newName string) error {
	newName, err := CheckFolderName(newName)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.ID == id })
	switch {
	case i < 0:
		return ErrNoFolder
	case h.list.Folders[i].Name == inboxName || newName == inboxName:
		return ErrNotAllowed
	case h.indexOf(newName) >= 0:
		return ErrFolderExists
	}
	old := h.list.Folders[i].Name
	if strings.HasPrefix(newName, old+FolderDelimiter) {
		return ErrNotAllowed // into itself
	}
	l := h.list
	l.Folders = slices.Clone(l.Folders)
	for j, fi := range l.Folders {
		if fi.Name == old || strings.HasPrefix(fi.Name, old+FolderDelimiter) {
			n := newName + strings.TrimPrefix(fi.Name, old)
			if _, err := CheckFolderName(n); err != nil {
				return err
			}
			if h.indexOf(n) >= 0 && fi.Name != old {
				return ErrFolderExists
			}
			l.Folders[j].Name = n
		}
	}
	return h.writeList(l)
}

// DeleteFolder removes a folder that has no folder below it, then its messages' files and its index. The list
// changes first; a crash after it leaves files that mk-admin check (a later slice) removes.
func (h *Handle) DeleteFolder(id string) error { return h.deleteFolder(id, false) }

// DeleteEmptyFolder is DeleteFolder for a folder without messages: one that holds any, or whose index cannot be
// read, stays and the answer is ErrFolderNotEmpty (JMAP's Mailbox/set destroy without onDestroyRemoveEmails).
func (h *Handle) DeleteEmptyFolder(id string) error { return h.deleteFolder(id, true) }

func (h *Handle) deleteFolder(id string, onlyEmpty bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	name := h.list.Folders[i].Name
	if name == inboxName || slices.ContainsFunc(h.list.Folders, func(fi FolderInfo) bool { return strings.HasPrefix(fi.Name, name+FolderDelimiter) }) {
		return ErrNotAllowed
	}
	f, ferr := h.folder(id)
	if onlyEmpty && (ferr != nil || len(f.msgs) > 0) {
		return ErrFolderNotEmpty
	}
	if ferr == nil {
		if err := h.keepLocked(f.msgs, name); err != nil { // a litigation hold (hold.go)
			return err
		}
	} else if h.s.onHold(h.mb) {
		return fmt.Errorf("%w: the folder's index cannot be read", ErrHoldFailed)
	}
	h.threadsLocked() // before the list changes: the index must still hold the folder's messages
	l := h.list
	l.Folders = slices.Delete(slices.Clone(l.Folders), i, i+1)
	listErr := h.writeList(l)
	if listErr != nil && !errors.Is(listErr, errUnsynced) {
		return listErr
	}
	delete(h.folders, id)
	delete(h.broken, id)
	if ferr == nil {
		blobs := make([]string, len(f.msgs))
		for i, m := range f.msgs {
			blobs[i] = m.Blob
		}
		inUse := h.blobsInUse(blobs) // a file shared after a move that a crash cut short (move.go)
		for _, m := range f.msgs {
			if !inUse[m.Blob] {
				h.removeBlob(m.Blob)
			}
			h.addUsage(-m.Size, 0)
		}
		h.addUsage(0, -int64(len(f.msgs)))
		h.noteRemoved(f.msgs, id, inUse)
	} else {
		// the folder's messages are not known, so neither are their changes: clients fetch again
		h.changes.forget()
		h.threads = nil
	}
	for _, k := range []Kind{KindSnapshot, KindLog, KindFolder} {
		p, _ := Path(h.s.root, Loc{Kind: k, Mailbox: h.mb, Folder: id})
		_ = h.s.fs.Remove(p)
	}
	return listErr // the folder is gone; an unsynced list is still told
}

// folderName is the name of folder id, or "" when it is not in the list. Call it with h.mu held.
func (h *Handle) folderName(id string) string {
	for _, fi := range h.list.Folders {
		if fi.ID == id {
			return fi.Name
		}
	}
	return ""
}

func (h *Handle) removeBlob(blob string) {
	p, err := Path(h.s.root, Loc{Kind: KindBlob, Mailbox: h.mb, Blob: blob})
	if err == nil {
		_ = h.s.fs.Remove(p)
	}
}

// Subscribe sets a folder's subscription (IMAP SUBSCRIBE and UNSUBSCRIBE).
func (h *Handle) Subscribe(id string, on bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.ID == id })
	if i < 0 {
		return ErrNoFolder
	}
	if h.list.Folders[i].Subscribed == on {
		return nil
	}
	l := h.list
	l.Folders = slices.Clone(l.Folders)
	l.Folders[i].Subscribed = on
	return h.writeList(l)
}

// TouchFolder counts a change of a folder kept outside the store's list, its rights (package acl), as a change
// of its properties, so JMAP's Mailbox/changes tells it. An unknown folder is ignored.
func (h *Handle) TouchFolder(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.ContainsFunc(h.list.Folders, func(fi FolderInfo) bool { return fi.ID == id }) {
		h.changes.bump()
		h.changes.props[id] = h.changes.seq
		h.changes.touch(id)
	}
}

// Status is a folder's counts and header values (IMAP STATUS and SELECT).
type Status struct {
	Messages, Unseen, Deleted int
	Size                      int64
	UIDNext, UIDValidity      uint32
	HighestModSeq             uint64
	// Keywords are the keywords used in the folder, sorted.
	Keywords []string
}

// Status returns a folder's status.
func (h *Handle) Status(id string) (Status, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return Status{}, err
	}
	st := Status{Messages: len(f.msgs), UIDNext: f.uidNext, UIDValidity: f.uidValidity, HighestModSeq: f.highest}
	for _, m := range f.msgs {
		st.Size += m.Size
		if m.Flags&FlagSeen == 0 {
			st.Unseen++
		}
		if m.Flags&FlagDeleted != 0 {
			st.Deleted++
		}
	}
	for k := range f.keywords {
		st.Keywords = append(st.Keywords, k)
	}
	slices.Sort(st.Keywords)
	return st, nil
}

// Messages returns a copy of a folder's messages, by UID.
func (h *Handle) Messages(id string) ([]Message, error) {
	if h.s.gone(h.mb) {
		return nil, ErrGone
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(f.msgs)
	for i := range out {
		out[i].Keywords = slices.Clone(out[i].Keywords)
	}
	return out, nil
}

// Expunged returns the UIDs expunged since the last snapshot and kept as ranges after it, for QRESYNC.
func (h *Handle) Expunged(id string) ([][2]uint32, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return nil, err
	}
	return toPairs(f.expunged), nil
}

// HasSpoolRef reports whether a folder holds the delivery of a spool entry, live or expunged since the last
// snapshot, so a delivery repeated after a crash is skipped.
func (h *Handle) HasSpoolRef(id, ref string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return false, err
	}
	_, ok := f.spoolRefs[ref]
	return ok, nil
}

// AddBlob adds a message file already in the mailbox to a folder, with the next UID: the delivery's last step.
func (h *Handle) AddBlob(id, blob string, date time.Time, flags Flag, keywords []string, spoolRef string) (Message, error) {
	info, err := h.blobInfo(blob)
	if err != nil {
		return Message{}, err
	}
	ti := h.messageThreadInfo(blob) // the file is read before the lock is taken
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return Message{}, err
	}
	if spoolRef != "" {
		if uid, ok := f.spoolRefs[spoolRef]; ok {
			if i, live := f.find(uid); live {
				return f.msgs[i], nil
			}
			return Message{}, ErrNoMessage
		}
	}
	return h.appendLocked(f, blob, info.Size(), date, flags, keywords, spoolRef, ti)
}

func (h *Handle) blobInfo(blob string) (fs.FileInfo, error) {
	p, err := Path(h.s.root, Loc{Kind: KindBlob, Mailbox: h.mb, Blob: blob})
	if err != nil {
		return nil, err
	}
	info, err := h.s.fs.Lstat(p)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("store: a blob's path is not a regular file")
	}
	return info, nil
}

func (h *Handle) appendLocked(f *folder, blob string, size int64, date time.Time, flags Flag, keywords []string, spoolRef string, ti threadInfo) (Message, error) {
	return h.appendWithin(h.s.quotaOf(h.mb), f, blob, size, date, flags, keywords, spoolRef, ti)
}

// appendWithin is appendLocked within the quota q: none for what is taken over from a removed mailbox (removal.go).
func (h *Handle) appendWithin(q Quota, f *folder, blob string, size int64, date time.Time, flags Flag, keywords []string, spoolRef string, ti threadInfo) (Message, error) {
	if len(f.msgs) >= MaxMessagesPerFolder || f.uidNext == ^uint32(0) {
		return Message{}, ErrFolderFull
	}
	if flags&^flagMask != 0 {
		return Message{}, errors.New("store: unknown flags")
	}
	kw, err := f.checkKeywords(keywords)
	if err != nil {
		return Message{}, err
	}
	if date.Unix() <= 0 {
		date = h.s.now()
	}
	if !h.fits(q, size) {
		if !h.withinTenant(Quota{Bytes: q.TenantBytes, Messages: q.TenantMessages}, size, 1) {
			return Message{}, ErrTenantStorageFull // #1550: also an ErrOverQuota
		}
		return Message{}, ErrOverQuota
	}
	threads := h.threadsLocked() // before the record: the index must not hold the message yet
	thread := threads.find(ti)
	if thread == "" {
		thread = blob
	}
	m := Message{Blob: blob, Thread: thread, threadID: ti.id, threadRefs: ti.refs, threadSubj: ti.subj}
	r := record{T: recAppend, UID: f.uidNext, Blob: blob, Size: size, Date: date.Unix(), Added: h.s.now().Unix(), Flags: flags, Keywords: kw, ModSeq: f.highest + 1, SpoolRef: spoolRef}
	m.threadFields(&r)
	if err := f.checkAppend(r, false); err != nil {
		return Message{}, fmt.Errorf("store: %v", err)
	}
	if err := h.writeRecords(f, []record{r}); err != nil {
		return Message{}, err
	}
	if err := f.apply(r, false); err != nil {
		delete(h.folders, f.id)
		return Message{}, err
	}
	m = f.msgs[len(f.msgs)-1]
	h.addUsage(m.Size, 1)
	h.noteAdded(m, f.id)
	h.maybeSnapshot(f)
	return m, nil
}

// Append writes a new message into a folder (IMAP APPEND, JMAP import): the file first, then its record.
func (h *Handle) Append(id string, body io.Reader, date time.Time, flags Flag, keywords []string) (Message, error) {
	h.mu.Lock()
	_, err := h.folder(id)
	h.mu.Unlock()
	if err != nil {
		return Message{}, err
	}
	blob := newBlobID()
	if _, err := h.s.Deliver(h.mb, blob, nil, body); err != nil {
		return Message{}, err
	}
	m, err := h.AddBlob(id, blob, date, flags, keywords, "")
	if err != nil {
		h.removeBlob(blob)
	}
	return m, err
}

// SetFlags replaces a message's flags and keywords and returns it with its new modseq. A message whose flags
// do not change keeps its modseq (RFC 7162).
func (h *Handle) SetFlags(id string, uid uint32, flags Flag, keywords []string) (Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return Message{}, err
	}
	return h.setFlagsLocked(f, uid, flags, keywords)
}

// AddFlags adds flags to a message and keeps its other flags and its keywords as they are now (POP3 RETR sets
// \Seen without undoing what an IMAP session changed meanwhile).
func (h *Handle) AddFlags(id string, uid uint32, add Flag) (Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return Message{}, err
	}
	i, ok := f.find(uid)
	if !ok {
		return Message{}, ErrNoMessage
	}
	return h.setFlagsLocked(f, uid, f.msgs[i].Flags|add, f.msgs[i].Keywords)
}

// ChangeFlags adds flags to a message and takes others, and keeps the rest and its keywords as they are now (a linked
// account's sync, package linked).
func (h *Handle) ChangeFlags(id string, uid uint32, add, remove Flag) (Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return Message{}, err
	}
	i, ok := f.find(uid)
	if !ok {
		return Message{}, ErrNoMessage
	}
	return h.setFlagsLocked(f, uid, f.msgs[i].Flags&^remove|add, f.msgs[i].Keywords)
}

// AddKeyword adds a keyword to a message and keeps its flags and other keywords as they are now (a label put on many
// messages in the background, #1157, without undoing a change made meanwhile). A message that has it already is left
// as it is, with its modseq.
func (h *Handle) AddKeyword(id string, uid uint32, keyword string) (Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return Message{}, err
	}
	i, ok := f.find(uid)
	if !ok {
		return Message{}, ErrNoMessage
	}
	m := f.msgs[i]
	if slices.Contains(m.Keywords, keyword) {
		return m, nil
	}
	return h.setFlagsLocked(f, uid, m.Flags, append(slices.Clone(m.Keywords), keyword))
}

// KeywordAdded is what AddKeywordMany did to the messages: added the keyword, found it there already, found no
// message by the UID (moved or removed meanwhile), or could not add it (over the keywords a message may have). The
// UIDs are in that order.
type KeywordAdded struct {
	Added, Had, Missing, Refused []uint32
}

// AddKeywordMany is AddKeyword for many messages of a folder at once (#1429): the records of the batch go into the
// log with one write and one fsync, under the folder's lock for the batch, so labelling a sender's 5,000 messages
// is not 5,000 fsyncs. Each message keeps its flags and other keywords as they are now. A keyword that is not an atom,
// or one over the folder's limit, refuses the whole batch with an error; so does a failed write, and then nothing of
// the batch has changed.
func (h *Handle) AddKeywordMany(id string, uids []uint32, keyword string) (KeywordAdded, error) {
	var out KeywordAdded
	if !validKeyword(keyword) {
		return out, errors.New("store: a keyword is not an IMAP atom of 1 to 64 characters")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return out, err
	}
	if f.keywords[keyword] == 0 && len(f.keywords)+1 > MaxKeywordsPerFolder {
		return out, fmt.Errorf("store: more than %d keywords in a folder", MaxKeywordsPerFolder)
	}
	var recs []record
	seen := map[uint32]bool{}
	modseq := f.highest
	for _, uid := range uids {
		i, ok := f.find(uid)
		switch {
		case !ok:
			out.Missing = append(out.Missing, uid)
			continue
		case seen[uid] || slices.Contains(f.msgs[i].Keywords, keyword):
			out.Had = append(out.Had, uid)
			continue
		}
		seen[uid] = true
		m := f.msgs[i]
		kw, err := f.checkKeywords(append(slices.Clone(m.Keywords), keyword))
		if err != nil {
			out.Refused = append(out.Refused, uid)
			continue
		}
		modseq++
		recs = append(recs, record{T: recFlags, UID: uid, Flags: m.Flags, Keywords: kw, ModSeq: modseq})
		out.Added = append(out.Added, uid)
	}
	if len(recs) == 0 {
		return out, nil
	}
	if err := h.writeRecords(f, recs); err != nil {
		return KeywordAdded{}, err
	}
	for _, r := range recs {
		if err := f.apply(r, false); err != nil {
			delete(h.folders, f.id)
			return KeywordAdded{}, err
		}
		i, _ := f.find(r.UID)
		h.changes.note(&h.changes.emails, f.msgs[i].Blob, evUpdated, f.id)
	}
	h.maybeSnapshot(f)
	return out, nil
}

func (h *Handle) setFlagsLocked(f *folder, uid uint32, flags Flag, keywords []string) (Message, error) {
	i, ok := f.find(uid)
	if !ok {
		return Message{}, ErrNoMessage
	}
	if flags&^flagMask != 0 {
		return Message{}, errors.New("store: unknown flags")
	}
	kw, err := f.checkKeywords(keywords)
	if err != nil {
		return Message{}, err
	}
	if f.msgs[i].Flags == flags && slices.Equal(f.msgs[i].Keywords, kw) {
		return f.msgs[i], nil
	}
	r := record{T: recFlags, UID: uid, Flags: flags, Keywords: kw, ModSeq: f.highest + 1}
	if err := h.writeRecords(f, []record{r}); err != nil {
		return Message{}, err
	}
	if err := f.apply(r, false); err != nil {
		delete(h.folders, f.id)
		return Message{}, err
	}
	i, _ = f.find(uid)
	m := f.msgs[i]
	h.changes.note(&h.changes.emails, m.Blob, evUpdated, f.id)
	h.maybeSnapshot(f)
	return m, nil
}

// Expunge removes messages from a folder: the records first, made durable, then the files, so an expunged
// message is gone at once (docs/MAILSERVER.md, section 2). UIDs not in the folder are skipped; the removed
// ones are returned.
func (h *Handle) Expunge(id string, uids []uint32) ([]uint32, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := h.folder(id)
	if err != nil {
		return nil, err
	}
	var recs []record
	var blobs []string
	var gone []Message
	var done []uint32
	seen := map[uint32]bool{}
	modseq := f.highest
	var freed int64
	for _, uid := range uids {
		i, ok := f.find(uid)
		if !ok || seen[uid] {
			continue
		}
		seen[uid] = true
		modseq++
		recs = append(recs, record{T: recExpunge, UID: uid, ModSeq: modseq})
		blobs = append(blobs, f.msgs[i].Blob)
		gone = append(gone, f.msgs[i])
		done = append(done, uid)
		freed += f.msgs[i].Size
	}
	if len(recs) == 0 {
		return nil, nil
	}
	if err := h.keepLocked(gone, h.folderName(id)); err != nil { // a litigation hold (hold.go)
		return nil, err
	}
	h.threadsLocked() // before the records: the index must still hold the messages
	if err := h.writeRecords(f, recs); err != nil {
		return nil, err
	}
	for _, r := range recs {
		if err := f.apply(r, false); err != nil {
			delete(h.folders, f.id)
			return nil, err
		}
	}
	h.addUsage(-freed, -int64(len(done)))
	inUse := h.blobsInUse(blobs) // a file shared after a move that a crash cut short (move.go)
	for _, b := range blobs {
		if !inUse[b] {
			h.removeBlob(b)
		}
	}
	h.noteRemoved(gone, f.id, inUse)
	h.maybeSnapshot(f)
	return done, nil
}

// OpenMessage opens a message's file for reading.
func (h *Handle) OpenMessage(m Message) (io.ReadCloser, error) {
	return h.s.OpenBlob(h.mb, m.Blob)
}
