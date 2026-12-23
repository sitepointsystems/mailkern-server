// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The forward spool (#1718): a mailbox's mail that is also sent to its outside address waits here until package
// forward has delivered it. It lives next to the inbound and the outbound spool, by default in
// /var/lib/mailkern-mail/spool/forward, and is written as the outbound spool is: message and envelope to tmp/, both
// fsynced, the message renamed into place, then the envelope, each with a directory fsync. The envelope's presence
// marks a complete entry.
//
// An entry never holds the outside address: package forward asks for the mailbox's saved address before every try and
// takes its recipient from nowhere else.
//
// A delivery repeated after a crash queues its forward again, under the same reference (Ref). An entry that is done
// therefore leaves a mark in done/, an empty file named by the reference's hash, written before the entry is removed:
// Put under a reference that waits or is done queues nothing. A mark is dropped after forwardDoneKept.

const (
	DefaultForwardDir = "/var/lib/mailkern-mail/spool/forward"
	ForwardEnvelopeV  = 1
	// MaxForwardMessage is the largest message, MaxForwardFields the largest set of header fields put in front of it.
	MaxForwardMessage = 25 << 20
	MaxForwardFields  = 64 << 10
	maxForwardEnv     = 64 << 10
	forwardDoneKept   = 14 * 24 * time.Hour
	forwardPruneEvery = time.Hour
)

// ForwardConfig holds the forward spool's settings.
type ForwardConfig struct {
	Dir      string
	MaxBytes int64
	MaxFiles int
}

// DefaultForwardConfig returns the defaults for dir: 1 GiB and 10,000 messages.
func DefaultForwardConfig(dir string) ForwardConfig {
	return ForwardConfig{Dir: dir, MaxBytes: 1 << 30, MaxFiles: 10000}
}

// ForwardCeilings are the hard upper limits.
var ForwardCeilings = ForwardConfig{MaxBytes: 64 << 30, MaxFiles: 1000000}

// Validate checks every setting.
func (c ForwardConfig) Validate() error {
	switch {
	case c.Dir == "" || !filepath.IsAbs(c.Dir):
		return errors.New("forward spool: the directory must be an absolute path")
	case c.MaxBytes <= 0 || c.MaxBytes > ForwardCeilings.MaxBytes:
		return fmt.Errorf("forward spool: MaxBytes is %d; it must be 1 to %d", c.MaxBytes, ForwardCeilings.MaxBytes)
	case c.MaxFiles <= 0 || c.MaxFiles > ForwardCeilings.MaxFiles:
		return fmt.Errorf("forward spool: MaxFiles is %d; it must be 1 to %d", c.MaxFiles, ForwardCeilings.MaxFiles)
	}
	return nil
}

// Errors of the forward spool.
var (
	ErrForwardFull        = errors.New("forward spool: full")
	ErrForwardUnavailable = errors.New("forward spool: unavailable")
	ErrForwardTooLarge    = errors.New("forward spool: the message is too large")
	ErrForwardDamaged     = errors.New("forward spool: the entry is damaged")
	// ErrForwardInvalid: the envelope can never be queued, so trying again does not help.
	ErrForwardInvalid = errors.New("forward spool: not a valid entry")
)

// ForwardTry is what the last try gave. It never holds an address or the other server's text.
type ForwardTry struct {
	Reason string `json:"reason,omitempty"` // package forward's reasons; "" for a forward that was sent
	Host   string `json:"host,omitempty"`   // the mail server
	TLS    string `json:"tls,omitempty"`    // the TLS version
	Code   int    `json:"code,omitempty"`   // the reply code, 0 without one
	Status string `json:"status,omitempty"` // the enhanced status code
}

// ForwardEntry is one waiting forward's envelope.
type ForwardEntry struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	// Ref names the copy this forward belongs to; the same delivery repeated gives the same Ref.
	Ref     string `json:"ref"`
	TraceID string `json:"trace_id"`
	// Rcpt is the recipient's place in the message's envelope, for the seqs of its trace events (trace.ForwardSeq).
	Rcpt int `json:"rcpt,omitempty"`
	// Tenant is the tenant's public id, Mailbox the forwarding mailbox's own address, StoreTenant and StoreMailbox its
	// store ids.
	Tenant       string `json:"tenant,omitempty"`
	Mailbox      string `json:"mailbox"`
	StoreTenant  string `json:"store_tenant"`
	StoreMailbox string `json:"store_mailbox"`
	// Domain is the outside address's domain when it was last looked up: for the limits and the log, never a recipient.
	Domain string `json:"domain"`
	// From is the envelope sender as received, "" for the null sender.
	From     string    `json:"from"`
	QueuedAt time.Time `json:"queued_at"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256"`

	Attempts int        `json:"attempts"`
	NextAt   time.Time  `json:"next_at"`
	Last     ForwardTry `json:"last"`
	// FailedAt is when the forward failed for good: it is not sent again, and waits only for the failure to be told.
	FailedAt *time.Time `json:"failed_at,omitempty"`
}

func (e ForwardEntry) check() error {
	switch {
	case e.Version != ForwardEnvelopeV:
		return errors.New("forward spool: an unknown envelope version")
	case !ValidID(e.ID):
		return errors.New("forward spool: a bad id")
	case e.Ref == "" || len(e.Ref) > 255 || !printable(e.Ref):
		return errors.New("forward spool: a bad reference")
	case e.TraceID == "" || len(e.TraceID) > 64 || !printable(e.TraceID):
		return errors.New("forward spool: a bad trace id")
	case !headerAddress(e.Mailbox) || e.StoreTenant == "" || e.StoreMailbox == "":
		return errors.New("forward spool: a bad mailbox")
	case e.From != "" && !validAddress(e.From):
		return errors.New("forward spool: a bad sender")
	case e.Domain == "" || len(e.Domain) > 253 || !printable(e.Domain) || strings.Contains(e.Domain, "@"):
		return errors.New("forward spool: a bad domain")
	case e.QueuedAt.IsZero() || e.Size <= 0 || e.Size > MaxForwardMessage+MaxForwardFields || len(e.SHA256) != 64 || !isLowerHex(e.SHA256) || e.Attempts < 0 || e.Rcpt < 0:
		return errors.New("forward spool: a bad envelope")
	}
	return nil
}

// Forward is the forward spool. It is safe for concurrent use.
type Forward struct {
	cfg ForwardConfig
	fs  fileSystem
	log *slog.Logger
	now func() time.Time

	// files is held while an entry on disk is changed or removed, so an erasure and the worker never do both at once.
	files sync.Mutex

	mu       sync.Mutex
	ready    bool
	lastErr  string
	entries  map[string]ForwardEntry
	refs     map[string]string // the reference of every entry, written or being written, and its id
	done     map[string]time.Time
	pruned   time.Time
	bytes    int64
	writing  int // entries being written, and their bytes in writingB, so the limits count them
	writingB int64
	damaged  int
	alarm    bool
	queued   uint64
	refused  uint64
	removed  uint64
	notify   chan struct{}
}

// NewForward opens the forward spool in cfg.Dir and replays it. A directory that cannot be used does not make it
// fail: Put then answers ErrForwardUnavailable, and Status says so.
func NewForward(cfg ForwardConfig, log *slog.Logger) (*Forward, error) {
	return newForward(cfg, osFS{}, log, time.Now)
}

func newForward(cfg ForwardConfig, fsys fileSystem, log *slog.Logger, now func() time.Time) (*Forward, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		return nil, errors.New("forward spool: a logger is required")
	}
	f := &Forward{cfg: cfg, fs: fsys, log: log, now: now, entries: map[string]ForwardEntry{}, refs: map[string]string{},
		done: map[string]time.Time{}, notify: make(chan struct{}, 1)}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.replay(); err != nil {
		f.lastErr = err.Error()
		log.Error("forward spool unavailable", "dir", cfg.Dir, "error", err.Error())
		return f, nil
	}
	f.ready = true
	f.checkAlarm()
	log.Info("forward spool ready", "dir", cfg.Dir, "files", len(f.entries), "bytes", f.bytes, "damaged", f.damaged)
	return f, nil
}

func (f *Forward) tmpDir() string              { return filepath.Join(f.cfg.Dir, "tmp") }
func (f *Forward) damagedDir() string          { return filepath.Join(f.cfg.Dir, "damaged") }
func (f *Forward) doneDir() string             { return filepath.Join(f.cfg.Dir, "done") }
func (f *Forward) envPath(id string) string    { return filepath.Join(f.cfg.Dir, id+".json") }
func (f *Forward) emlPath(id string) string    { return filepath.Join(f.cfg.Dir, id+".eml") }
func (f *Forward) tmpEnvPath(id string) string { return filepath.Join(f.tmpDir(), id+".json") }
func (f *Forward) tmpEmlPath(id string) string { return filepath.Join(f.tmpDir(), id+".eml") }

// refMark is the name of a reference's mark in done/.
func refMark(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return hex.EncodeToString(sum[:])
}

// replay empties tmp/, reads the marks, loads every complete entry, ends the removals a crash cut short and moves
// damaged entries aside. The caller holds f.mu.
func (f *Forward) replay() error {
	for _, d := range []string{f.cfg.Dir, f.tmpDir(), f.damagedDir(), f.doneDir()} {
		if err := f.fs.MkdirAll(d); err != nil {
			return err
		}
	}
	tmp, err := f.fs.ReadDir(f.tmpDir())
	if err != nil {
		return err
	}
	for _, e := range tmp {
		if !e.IsDir() {
			if err := f.fs.Remove(filepath.Join(f.tmpDir(), e.Name())); err != nil {
				return err
			}
		}
	}
	marks, err := f.fs.ReadDir(f.doneDir())
	if err != nil {
		return err
	}
	for _, e := range marks {
		if name := e.Name(); !e.IsDir() && len(name) == 64 && isLowerHex(name) {
			info, err := f.fs.Stat(filepath.Join(f.doneDir(), name))
			if err != nil {
				return err
			}
			f.done[name] = info.ModTime()
		}
	}
	damaged, err := f.fs.ReadDir(f.damagedDir())
	if err != nil {
		return err
	}
	for _, e := range damaged {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			f.damaged++
		}
	}
	all, err := f.fs.ReadDir(f.cfg.Dir)
	if err != nil {
		return err
	}
	envs, emls := map[string]bool{}, map[string]bool{}
	for _, e := range all {
		id, ext, _ := strings.Cut(e.Name(), ".")
		if e.IsDir() || !ValidID(id) {
			continue
		}
		switch ext {
		case "json":
			envs[id] = true
		case "eml":
			emls[id] = true
		}
	}
	changed := false
	for id := range emls {
		if !envs[id] { // the envelope comes last on writing and goes first on removal
			if err := f.fs.Remove(f.emlPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			changed = true
		}
	}
	for id := range envs {
		e, err := f.load(id, emls[id])
		if err != nil {
			f.log.Error("forward spool entry damaged; moved aside", "spool_id", id, "error", err.Error())
			if err := f.moveAside(id); err != nil {
				return err
			}
			changed = true
			continue
		}
		if _, done := f.done[refMark(e.Ref)]; done { // the removal was cut short after its mark
			if err := f.removeFiles(id); err != nil {
				return err
			}
			continue
		}
		f.entries[id], f.refs[e.Ref] = e, id
		f.bytes += e.Size
	}
	if changed {
		return f.fs.SyncDir(f.cfg.Dir)
	}
	return nil
}

// load reads and checks an entry: its envelope, and a message of the size it names (Read checks the hash).
func (f *Forward) load(id string, hasMessage bool) (ForwardEntry, error) {
	data, err := f.fs.ReadFile(f.envPath(id), maxForwardEnv)
	if err != nil {
		return ForwardEntry{}, err
	}
	var e ForwardEntry
	if json.Unmarshal(data, &e) != nil {
		return ForwardEntry{}, errors.New("forward spool: the envelope is not valid JSON")
	}
	if err := e.check(); err != nil {
		return ForwardEntry{}, err
	}
	if e.ID != id {
		return ForwardEntry{}, errors.New("forward spool: the envelope names another id")
	}
	if !hasMessage {
		return ForwardEntry{}, errors.New("forward spool: the message is missing")
	}
	info, err := f.fs.Stat(f.emlPath(id))
	if err != nil || !info.Mode().IsRegular() || info.Size() != e.Size {
		return ForwardEntry{}, errors.New("forward spool: the message is not the size the envelope names")
	}
	return e, nil
}

// moveAside moves an entry's files to damaged/. The caller holds f.mu.
func (f *Forward) moveAside(id string) error {
	for _, p := range [][2]string{{f.emlPath(id), id + ".eml"}, {f.envPath(id), id + ".json"}} {
		if err := f.fs.Rename(p[0], filepath.Join(f.damagedDir(), p[1])); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	f.damaged++
	f.checkAlarm()
	return f.fs.SyncDir(f.damagedDir())
}

// Put queues a forward durably: fields, the header fields we add, then msg, the message as received. It reports false,
// and writes nothing, when a forward under e.Ref already waits or is done. Over the cap it is ErrForwardFull.
func (f *Forward) Put(e ForwardEntry, fields, msg []byte) (bool, error) {
	if len(msg) > MaxForwardMessage || len(fields) > MaxForwardFields {
		return false, ErrForwardTooLarge
	}
	e.Version, e.ID = ForwardEnvelopeV, newID()
	e.Size = int64(len(fields)) + int64(len(msg))
	h := sha256.New()
	h.Write(fields)
	h.Write(msg)
	e.SHA256 = hex.EncodeToString(h.Sum(nil))
	if e.QueuedAt.IsZero() {
		e.QueuedAt = f.now()
	}
	e.QueuedAt = e.QueuedAt.UTC()
	e.NextAt, e.Attempts, e.Last, e.FailedAt = e.QueuedAt, 0, ForwardTry{}, nil
	if err := e.check(); err != nil {
		return false, fmt.Errorf("%w: %w", ErrForwardInvalid, err)
	}
	env, err := json.Marshal(e)
	if err != nil {
		return false, err
	}

	f.mu.Lock()
	if !f.ready {
		f.mu.Unlock()
		return false, ErrForwardUnavailable
	}
	if _, ok := f.done[refMark(e.Ref)]; ok {
		f.mu.Unlock()
		return false, nil
	}
	if id, ok := f.refs[e.Ref]; ok {
		_, written := f.entries[id]
		f.mu.Unlock()
		if !written { // another call is writing it, and may still fail
			return false, ErrForwardUnavailable
		}
		return false, nil
	}
	if len(f.entries)+f.writing+1 > f.cfg.MaxFiles || f.bytes+f.writingB+e.Size > f.cfg.MaxBytes {
		f.refused++
		f.mu.Unlock()
		return false, ErrForwardFull
	}
	f.refs[e.Ref] = e.ID
	f.writing, f.writingB = f.writing+1, f.writingB+e.Size
	f.mu.Unlock()

	step, err := f.write(e.ID, env, fields, msg)

	f.mu.Lock()
	f.writing, f.writingB = f.writing-1, f.writingB-e.Size
	if err != nil {
		delete(f.refs, e.Ref)
		f.mu.Unlock()
		f.log.Error("forward spool write failed", "message_trace_id", e.TraceID, "step", step, "error", err.Error())
		return false, err
	}
	f.entries[e.ID] = e
	f.bytes += e.Size
	f.queued++
	f.checkAlarm()
	f.mu.Unlock()
	select {
	case f.notify <- struct{}{}:
	default:
	}
	return true, nil
}

// write is the write discipline; on a failure it removes what it wrote and returns the step.
func (f *Forward) write(id string, env, fields, msg []byte) (string, error) {
	eml, envelope := f.tmpEmlPath(id), f.tmpEnvPath(id) // where each file is now
	fail := func(step string, err error) (string, error) {
		_ = f.fs.Remove(envelope)
		_ = f.fs.Remove(eml)
		_ = f.fs.SyncDir(f.cfg.Dir)
		return step, err
	}
	if step, err := writeSynced(f.fs, eml, fields, msg); err != nil {
		return fail(step+" message", err)
	}
	if step, err := writeSynced(f.fs, envelope, env); err != nil {
		return fail(step+" envelope", err)
	}
	if err := f.fs.Rename(eml, f.emlPath(id)); err != nil {
		return fail("rename message", err)
	}
	eml = f.emlPath(id)
	if err := f.fs.SyncDir(f.cfg.Dir); err != nil {
		return fail("sync directory", err)
	}
	if err := f.fs.Rename(envelope, f.envPath(id)); err != nil {
		return fail("rename envelope", err)
	}
	envelope = f.envPath(id)
	if err := f.fs.SyncDir(f.cfg.Dir); err != nil {
		return fail("sync directory", err)
	}
	return "", nil
}

// Get returns an entry as it is now.
func (f *Forward) Get(id string) (ForwardEntry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[id]
	return e, ok
}

// Update keeps e's domain, attempts, next time, last try and failure. They count from now on even when the disk does
// not take them (the error): only a restart then goes back to what was last written.
func (f *Forward) Update(e ForwardEntry) error {
	f.files.Lock()
	defer f.files.Unlock()
	f.mu.Lock()
	old, ok := f.entries[e.ID]
	if !ok {
		f.mu.Unlock()
		return ErrNoEntry
	}
	old.Domain, old.Attempts, old.NextAt, old.Last, old.FailedAt = e.Domain, e.Attempts, e.NextAt.UTC(), e.Last, e.FailedAt
	if err := old.check(); err != nil {
		f.mu.Unlock()
		return err
	}
	f.entries[e.ID] = old
	f.mu.Unlock()
	data, err := json.Marshal(old)
	if err != nil {
		return err
	}
	if _, err := writeSynced(f.fs, f.tmpEnvPath(e.ID), data); err != nil {
		_ = f.fs.Remove(f.tmpEnvPath(e.ID))
		return err
	}
	if err := f.fs.Rename(f.tmpEnvPath(e.ID), f.envPath(e.ID)); err != nil {
		_ = f.fs.Remove(f.tmpEnvPath(e.ID))
		return err
	}
	return f.fs.SyncDir(f.cfg.Dir)
}

// Read returns an entry's message, checked against its envelope. One that does not match is moved to damaged/ and is
// ErrForwardDamaged: it is never sent.
func (f *Forward) Read(id string) ([]byte, error) {
	f.files.Lock()
	defer f.files.Unlock()
	e, ok := f.Get(id)
	if !ok {
		return nil, ErrNoEntry
	}
	msg, err := f.fs.ReadFile(f.emlPath(id), MaxForwardMessage+MaxForwardFields)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errTooLarge) {
		return nil, fmt.Errorf("forward spool: %w", err) // the disk, not the entry: tried again
	}
	sum := sha256.Sum256(msg)
	if err == nil && int64(len(msg)) == e.Size && hex.EncodeToString(sum[:]) == e.SHA256 {
		return msg, nil
	}
	f.log.Error("forward spool entry damaged; moved aside", "spool_id", id, "message_trace_id", e.TraceID)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forget(e)
	if err := f.moveAside(id); err != nil {
		f.log.Error("forward spool damaged entry not moved", "spool_id", id, "error", err.Error())
	}
	return nil, ErrForwardDamaged
}

// forget takes an entry out of memory. The caller holds f.mu.
func (f *Forward) forget(e ForwardEntry) {
	delete(f.entries, e.ID)
	delete(f.refs, e.Ref)
	f.bytes -= e.Size
}

// Remove ends an entry: its mark first, so a crash from here on ends the removal at the next start and the same
// delivery repeated queues nothing, then the envelope, then the message.
func (f *Forward) Remove(id string) error {
	f.files.Lock()
	defer f.files.Unlock()
	e, ok := f.Get(id)
	if !ok {
		return ErrNoEntry
	}
	mark := refMark(e.Ref)
	if _, err := writeSynced(f.fs, filepath.Join(f.doneDir(), mark)); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("forward spool: %w", err)
	}
	if err := f.fs.SyncDir(f.doneDir()); err != nil {
		return fmt.Errorf("forward spool: %w", err)
	}
	f.mu.Lock()
	f.done[mark] = f.now()
	f.mu.Unlock()
	if err := f.removeFiles(id); err != nil {
		return fmt.Errorf("forward spool: %w", err)
	}
	f.mu.Lock()
	f.forget(e)
	f.removed++
	f.checkAlarm()
	f.mu.Unlock()
	f.prune()
	return nil
}

func (f *Forward) removeFiles(id string) error {
	for _, p := range []string{f.envPath(id), f.emlPath(id)} {
		if err := f.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return f.fs.SyncDir(f.cfg.Dir)
}

// prune drops the marks older than forwardDoneKept, at most once an hour. The caller holds f.files.
func (f *Forward) prune() {
	now := f.now()
	f.mu.Lock()
	if now.Sub(f.pruned) < forwardPruneEvery {
		f.mu.Unlock()
		return
	}
	f.pruned = now
	var old []string
	for mark, at := range f.done {
		if now.Sub(at) > forwardDoneKept {
			old = append(old, mark)
		}
	}
	f.mu.Unlock()
	for _, mark := range old {
		if err := f.fs.Remove(filepath.Join(f.doneDir(), mark)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			f.log.Error("forward spool: an old mark was not removed", "error", err.Error())
			return
		}
		f.mu.Lock()
		delete(f.done, mark)
		f.mu.Unlock()
	}
}

// RemoveStore removes every waiting forward of a mailbox, by its store ids, or of every mailbox of a tenant when
// mailbox is empty (their erasure, #1546), and returns how many it removed.
func (f *Forward) RemoveStore(tenant, mailbox string) (int, error) {
	if tenant == "" {
		return 0, nil
	}
	n := 0
	for _, e := range f.Entries() {
		if e.StoreTenant != tenant || mailbox != "" && e.StoreMailbox != mailbox {
			continue
		}
		switch err := f.Remove(e.ID); {
		case errors.Is(err, ErrNoEntry):
		case err != nil:
			return n, err
		default:
			n++
		}
	}
	return n, nil
}

// Entries returns the waiting entries, oldest first.
func (f *Forward) Entries() []ForwardEntry {
	f.mu.Lock()
	out := make([]ForwardEntry, 0, len(f.entries))
	for _, e := range f.entries {
		out = append(out, e)
	}
	f.mu.Unlock()
	slices.SortFunc(out, func(a, b ForwardEntry) int {
		return cmp.Or(a.QueuedAt.Compare(b.QueuedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Notify is signalled after every queued forward; it holds at most one signal.
func (f *Forward) Notify() <-chan struct{} { return f.notify }

// usedPercent is the larger of files and bytes used, in percent of the cap. The caller holds f.mu.
func (f *Forward) usedPercent() int {
	return max(len(f.entries)*100/f.cfg.MaxFiles, int(f.bytes*100/f.cfg.MaxBytes))
}

// checkAlarm logs once when the spool crosses AlarmPercent or holds a damaged entry. The caller holds f.mu.
func (f *Forward) checkAlarm() {
	on := f.usedPercent() >= AlarmPercent || f.damaged > 0
	if on && !f.alarm {
		f.log.Warn("forward spool alarm", "used_percent", f.usedPercent(), "files", len(f.entries), "bytes", f.bytes, "damaged", f.damaged)
	}
	f.alarm = on
}

// ForwardStatus is the forward spool's state.
type ForwardStatus struct {
	State            string `json:"state"`
	Error            string `json:"error,omitempty"`
	Files            int    `json:"files"`
	Bytes            int64  `json:"bytes"`
	MaxFiles         int    `json:"max_files"`
	MaxBytes         int64  `json:"max_bytes"`
	UsedPercent      int    `json:"used_percent"`
	OldestAgeSeconds int64  `json:"oldest_age_seconds"`
	Damaged          int    `json:"damaged"`
	Alarm            bool   `json:"alarm"`
	Queued           uint64 `json:"queued"`
	RefusedFull      uint64 `json:"refused_full"`
	Removed          uint64 `json:"removed"`
}

// Status reports the spool's depth.
func (f *Forward) Status() ForwardStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := ForwardStatus{State: "ok", Error: f.lastErr, Files: len(f.entries), Bytes: f.bytes, MaxFiles: f.cfg.MaxFiles, MaxBytes: f.cfg.MaxBytes,
		UsedPercent: f.usedPercent(), Damaged: f.damaged, Alarm: f.alarm, Queued: f.queued, RefusedFull: f.refused, Removed: f.removed}
	if !f.ready {
		st.State = "unavailable"
	}
	now := f.now()
	for _, e := range f.entries {
		st.OldestAgeSeconds = max(st.OldestAgeSeconds, int64(now.Sub(e.QueuedAt)/time.Second))
	}
	return st
}
