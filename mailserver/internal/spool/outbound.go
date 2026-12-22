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

// The outbound spool (#1553, docs/MAILSERVER.md section 5, "When the control plane is down"): a message a mailbox
// submitted for recipients on other domains waits here while the control plane's sending path does not answer, and
// the relay's worker hands it over once it does. It lives next to the inbound spool, by default in
// /var/lib/mailkern-mail/spool/outbound, and uses the same write discipline: the message goes to tmp/<id>.eml, its
// envelope to tmp/<id>.json, both are fsynced, the message is renamed into place and the directory fsynced, then
// the envelope, and the directory again. The envelope's presence marks a complete entry; only then does the client
// get 250. An entry is removed envelope first, then message, then a directory fsync.
//
// On start tmp/ is emptied, a message without its envelope (an interrupted write or removal) is dropped, and an
// entry whose envelope cannot be read, or whose message is missing or not the one the envelope names, is moved to
// damaged/: never handed over, never deleted by the daemon, and counted in Status with an alarm.

// The outbound spool's limits (decision O3 of the plan) and the age past which a message is not handed over (O2).
const (
	DefaultOutboundDir = "/var/lib/mailkern-mail/spool/outbound"
	OutboundEnvelopeV  = 1
	maxOutboundEnv     = 64 << 10
	maxOutboundMessage = 10 << 20
)

// OutboundConfig holds the outbound spool's settings. Every number has a hard ceiling (OutboundCeilings).
type OutboundConfig struct {
	Dir string
	// MaxBytes and MaxFiles are the cap overall, MailboxBytes and MailboxFiles a mailbox's share of it.
	MaxBytes     int64
	MaxFiles     int
	MailboxBytes int64
	MailboxFiles int
	// MaxAge: a message not handed over within it expires, and its sender gets a report.
	MaxAge time.Duration
}

// DefaultOutboundConfig returns the defaults for dir: 1 GiB and 10,000 messages in all, 100 MiB and 200 messages a
// mailbox, 24 hours.
func DefaultOutboundConfig(dir string) OutboundConfig {
	return OutboundConfig{Dir: dir, MaxBytes: 1 << 30, MaxFiles: 10000, MailboxBytes: 100 << 20, MailboxFiles: 200, MaxAge: 24 * time.Hour}
}

// OutboundCeilings are the hard upper limits.
var OutboundCeilings = OutboundConfig{MaxBytes: 64 << 30, MaxFiles: 1000000, MailboxBytes: 4 << 30, MailboxFiles: 100000, MaxAge: 7 * 24 * time.Hour}

// Validate checks every setting.
func (c OutboundConfig) Validate() error {
	if c.Dir == "" || !filepath.IsAbs(c.Dir) {
		return errors.New("outbound spool: the directory must be an absolute path")
	}
	for _, s := range []struct {
		name       string
		value, max int64
	}{
		{"MaxBytes", c.MaxBytes, OutboundCeilings.MaxBytes},
		{"MaxFiles", int64(c.MaxFiles), int64(OutboundCeilings.MaxFiles)},
		{"MailboxBytes", c.MailboxBytes, OutboundCeilings.MailboxBytes},
		{"MailboxFiles", int64(c.MailboxFiles), int64(OutboundCeilings.MailboxFiles)},
		{"MaxAge", int64(c.MaxAge), int64(OutboundCeilings.MaxAge)},
	} {
		if s.value <= 0 || s.value > s.max {
			return fmt.Errorf("outbound spool: %s is %d; it must be 1 to %d", s.name, s.value, s.max)
		}
	}
	if c.MailboxBytes > c.MaxBytes || c.MailboxFiles > c.MaxFiles {
		return errors.New("outbound spool: a mailbox's share is larger than the whole")
	}
	return nil
}

// Errors of the outbound spool.
var (
	// ErrOutboundFull: the message does not fit overall; ErrOutboundMailboxFull: not in its mailbox's share.
	ErrOutboundFull        = errors.New("outbound spool: full")
	ErrOutboundMailboxFull = errors.New("outbound spool: the mailbox's share is full")
	ErrOutboundUnavailable = errors.New("outbound spool: unavailable")
)

// OutboundEntry is one waiting message's envelope.
type OutboundEntry struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	TraceID string `json:"trace_id"`
	// Account is the mailbox that logged in and Tenant its tenant's public id; From is MAIL FROM, SentAs as on the
	// outbound call, To the recipients on other domains.
	Account   string    `json:"account"`
	Tenant    string    `json:"tenant,omitempty"`
	// StoreTenant and StoreMailbox are the mailbox's store ids: its erasure removes its waiting entries (#1546).
	StoreTenant  string `json:"store_tenant,omitempty"`
	StoreMailbox string `json:"store_mailbox,omitempty"`
	From      string    `json:"from"`
	SentAs    string    `json:"sent_as,omitempty"`
	To        []string  `json:"to"`
	SpooledAt time.Time `json:"spooled_at"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	Attempts  int       `json:"attempts"`
	NextAt    time.Time `json:"next_at"`
	LastError string    `json:"last_error,omitempty"`
}

func (e OutboundEntry) check() error {
	switch {
	case e.Version != OutboundEnvelopeV:
		return errors.New("outbound spool: an unknown envelope version")
	case !ValidID(e.ID):
		return errors.New("outbound spool: a bad id")
	case e.TraceID == "" || len(e.TraceID) > 64 || strings.ContainsAny(e.TraceID, " \r\n\t/\\"):
		return errors.New("outbound spool: a bad trace id")
	case !headerAddress(e.Account) || !headerAddress(e.From) || e.SentAs != "" && !headerAddress(e.SentAs):
		return errors.New("outbound spool: a bad sender")
	case len(e.To) == 0 || len(e.To) > 50:
		return errors.New("outbound spool: no recipients or too many")
	case e.SpooledAt.IsZero() || e.Size <= 0 || e.Size > maxOutboundMessage || len(e.SHA256) != 64 || !isLowerHex(e.SHA256) || e.Attempts < 0:
		return errors.New("outbound spool: a bad envelope")
	}
	for _, to := range e.To {
		if !headerAddress(to) {
			return errors.New("outbound spool: a bad recipient")
		}
	}
	return nil
}

// headerAddress: printable ASCII without spaces or commas, with an @, at most 254 bytes.
func headerAddress(s string) bool {
	if s == "" || len(s) > 254 || !strings.Contains(s, "@") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x21 || c > 0x7e || c == ',' {
			return false
		}
	}
	return true
}

// Outbound is the outbound spool. It is safe for concurrent use.
type Outbound struct {
	cfg OutboundConfig
	fs  fileSystem
	log *slog.Logger
	now func() time.Time

	mu       sync.Mutex
	ready    bool
	lastErr  string
	entries  map[string]OutboundEntry
	bytes    int64
	damaged  int
	alarm    bool
	spooled  uint64
	refused  uint64
	removed  uint64
	tmpGone  int
	dropped  int
	notify   chan struct{}
	inflight map[string]int64 // ids being written, and their sizes, so the limits count them
	owners   map[string]string
}

// NewOutbound opens the outbound spool in cfg.Dir and replays it. A directory that cannot be used does not make it
// fail: the spool is then unavailable (nothing is spooled; the client gets today's 451) and says so in Status.
func NewOutbound(cfg OutboundConfig, log *slog.Logger) (*Outbound, error) {
	return newOutbound(cfg, osFS{}, log, time.Now)
}

func newOutbound(cfg OutboundConfig, fsys fileSystem, log *slog.Logger, now func() time.Time) (*Outbound, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		return nil, errors.New("outbound spool: a logger is required")
	}
	o := &Outbound{cfg: cfg, fs: fsys, log: log, now: now, entries: map[string]OutboundEntry{}, notify: make(chan struct{}, 1),
		inflight: map[string]int64{}, owners: map[string]string{}}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.replay(); err != nil {
		o.ready, o.lastErr = false, err.Error()
		log.Error("outbound spool unavailable", "dir", cfg.Dir, "error", err.Error())
		return o, nil
	}
	o.ready = true
	o.checkAlarm()
	log.Info("outbound spool ready", "dir", cfg.Dir, "files", len(o.entries), "bytes", o.bytes, "damaged", o.damaged,
		"tmp_removed", o.tmpGone, "dropped", o.dropped)
	return o, nil
}

// Config is the spool's settings.
func (o *Outbound) Config() OutboundConfig { return o.cfg }

func (o *Outbound) tmpDir() string     { return filepath.Join(o.cfg.Dir, "tmp") }
func (o *Outbound) damagedDir() string { return filepath.Join(o.cfg.Dir, "damaged") }
func (o *Outbound) envPath(id string) string {
	return filepath.Join(o.cfg.Dir, id+".json")
}
func (o *Outbound) emlPath(id string) string    { return filepath.Join(o.cfg.Dir, id+".eml") }
func (o *Outbound) tmpEnvPath(id string) string { return filepath.Join(o.tmpDir(), id+".json") }
func (o *Outbound) tmpEmlPath(id string) string { return filepath.Join(o.tmpDir(), id+".eml") }

// replay empties tmp/, loads every complete entry and moves the damaged ones aside. The caller holds o.mu.
func (o *Outbound) replay() error {
	for _, d := range []string{o.cfg.Dir, o.tmpDir(), o.damagedDir()} {
		if err := o.fs.MkdirAll(d); err != nil {
			return err
		}
	}
	tmp, err := o.fs.ReadDir(o.tmpDir())
	if err != nil {
		return err
	}
	for _, e := range tmp {
		if !e.IsDir() {
			if err := o.fs.Remove(filepath.Join(o.tmpDir(), e.Name())); err != nil {
				return err
			}
			o.tmpGone++
		}
	}
	if o.tmpGone > 0 {
		if err := o.fs.SyncDir(o.tmpDir()); err != nil {
			return err
		}
	}
	damaged, err := o.fs.ReadDir(o.damagedDir())
	if err != nil {
		return err
	}
	for _, e := range damaged {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") { // one envelope per damaged entry
			o.damaged++
		}
	}
	all, err := o.fs.ReadDir(o.cfg.Dir)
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
		if !envs[id] {
			// the envelope comes last on writing and goes first on removal: a message alone is not an entry
			if err := o.fs.Remove(o.emlPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			o.dropped++
			changed = true
		}
	}
	for id := range envs {
		e, err := o.load(id, emls[id])
		if err != nil {
			o.log.Error("outbound spool entry damaged; moved aside", "spool_id", id, "error", err.Error())
			if err := o.moveAside(id, emls[id]); err != nil {
				return err
			}
			changed = true
			continue
		}
		o.entries[id] = e
		o.owners[id] = e.Account
		o.bytes += e.Size
	}
	if changed {
		return o.fs.SyncDir(o.cfg.Dir)
	}
	return nil
}

// load reads and checks an entry: its envelope, and a message of the size and hash it names.
func (o *Outbound) load(id string, hasMessage bool) (OutboundEntry, error) {
	data, err := o.fs.ReadFile(o.envPath(id), maxOutboundEnv)
	if err != nil {
		return OutboundEntry{}, err
	}
	var e OutboundEntry
	if err := json.Unmarshal(data, &e); err != nil {
		return OutboundEntry{}, err
	}
	if err := e.check(); err != nil {
		return OutboundEntry{}, err
	}
	if e.ID != id {
		return OutboundEntry{}, errors.New("outbound spool: the envelope names another id")
	}
	if !hasMessage {
		return OutboundEntry{}, errors.New("outbound spool: the message is missing")
	}
	info, err := o.fs.Stat(o.emlPath(id))
	if err != nil || !info.Mode().IsRegular() || info.Size() != e.Size {
		return OutboundEntry{}, errors.New("outbound spool: the message is not the size the envelope names")
	}
	return e, nil
}

// moveAside moves an entry's files to damaged/. The caller holds o.mu.
func (o *Outbound) moveAside(id string, hasMessage bool) error {
	if hasMessage {
		if err := o.fs.Rename(o.emlPath(id), filepath.Join(o.damagedDir(), id+".eml")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := o.fs.Rename(o.envPath(id), filepath.Join(o.damagedDir(), id+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	o.damaged++
	if err := o.fs.SyncDir(o.damagedDir()); err != nil {
		return err
	}
	o.checkAlarm()
	return nil
}

// Put writes a message for e.Account and its envelope durably, as the package comment says, and returns the
// entry. Over a limit nothing is written: ErrOutboundFull or ErrOutboundMailboxFull.
func (o *Outbound) Put(e OutboundEntry, msg []byte) (OutboundEntry, error) {
	e.Version, e.ID = OutboundEnvelopeV, newID()
	e.Size = int64(len(msg))
	sum := sha256.Sum256(msg)
	e.SHA256 = hex.EncodeToString(sum[:])
	if e.SpooledAt.IsZero() {
		e.SpooledAt = o.now().UTC()
	}
	if e.NextAt.IsZero() {
		e.NextAt = e.SpooledAt
	}
	if err := e.check(); err != nil {
		return OutboundEntry{}, err
	}
	o.mu.Lock()
	if !o.ready {
		o.mu.Unlock()
		return OutboundEntry{}, ErrOutboundUnavailable
	}
	files, bytes := o.usedBy(e.Account)
	switch {
	case len(o.entries)+len(o.inflight)+1 > o.cfg.MaxFiles || o.bytes+o.inflightBytes()+e.Size > o.cfg.MaxBytes:
		o.refused++
		o.mu.Unlock()
		return OutboundEntry{}, ErrOutboundFull
	case files+1 > o.cfg.MailboxFiles || bytes+e.Size > o.cfg.MailboxBytes:
		o.refused++
		o.mu.Unlock()
		return OutboundEntry{}, ErrOutboundMailboxFull
	}
	o.inflight[e.ID] = e.Size
	o.owners[e.ID] = e.Account
	o.mu.Unlock()

	if step, err := o.write(e, msg); err != nil {
		o.mu.Lock()
		delete(o.inflight, e.ID)
		delete(o.owners, e.ID)
		o.mu.Unlock()
		o.log.Error("outbound spool write failed", "message_trace_id", e.TraceID, "step", step, "error", err.Error())
		return OutboundEntry{}, err
	}
	o.mu.Lock()
	delete(o.inflight, e.ID)
	o.entries[e.ID] = e
	o.bytes += e.Size
	o.spooled++
	o.checkAlarm()
	o.mu.Unlock()
	o.signal()
	return e, nil
}

// usedBy counts an account's entries, written and being written. The caller holds o.mu.
func (o *Outbound) usedBy(account string) (files int, bytes int64) {
	for _, e := range o.entries {
		if e.Account == account {
			files, bytes = files+1, bytes+e.Size
		}
	}
	for id, size := range o.inflight {
		if o.owners[id] == account {
			files, bytes = files+1, bytes+size
		}
	}
	return files, bytes
}

func (o *Outbound) inflightBytes() (n int64) {
	for _, size := range o.inflight {
		n += size
	}
	return n
}

// write is the write discipline; on any failure it removes what it wrote and returns the step.
func (o *Outbound) write(e OutboundEntry, msg []byte) (string, error) {
	env, err := json.Marshal(e)
	if err != nil {
		return "envelope", err
	}
	var emlRenamed, envRenamed bool
	cleanup := func() {
		if envRenamed {
			_ = o.fs.Remove(o.envPath(e.ID))
		} else {
			_ = o.fs.Remove(o.tmpEnvPath(e.ID))
		}
		if emlRenamed {
			_ = o.fs.Remove(o.emlPath(e.ID))
		} else {
			_ = o.fs.Remove(o.tmpEmlPath(e.ID))
		}
		if emlRenamed || envRenamed {
			_ = o.fs.SyncDir(o.cfg.Dir)
		}
	}
	for _, f := range []struct {
		path, step string
		data       []byte
	}{{o.tmpEmlPath(e.ID), "message", msg}, {o.tmpEnvPath(e.ID), "envelope", env}} {
		if step, err := writeSynced(o.fs, f.path, f.data); err != nil {
			cleanup()
			return step + " " + f.step, err
		}
	}
	if err := o.fs.Rename(o.tmpEmlPath(e.ID), o.emlPath(e.ID)); err != nil {
		cleanup()
		return "rename message", err
	}
	emlRenamed = true
	if err := o.fs.SyncDir(o.cfg.Dir); err != nil {
		cleanup()
		return "sync directory", err
	}
	if err := o.fs.Rename(o.tmpEnvPath(e.ID), o.envPath(e.ID)); err != nil {
		cleanup()
		return "rename envelope", err
	}
	envRenamed = true
	if err := o.fs.SyncDir(o.cfg.Dir); err != nil {
		cleanup()
		return "sync directory", err
	}
	return "", nil
}

// writeSynced creates path, writes the parts of data one after the other and fsyncs it.
func writeSynced(fsys fileSystem, path string, data ...[]byte) (string, error) {
	f, err := fsys.Create(path)
	if err != nil {
		return "create", err
	}
	for _, part := range data {
		if _, err := f.Write(part); err != nil {
			_ = f.Close()
			return "write", err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "sync", err
	}
	if err := f.Close(); err != nil {
		return "close", err
	}
	return "", nil
}

// Update writes an entry's attempts, next time and last error, through tmp/ and a rename, so the envelope is
// always whole.
func (o *Outbound) Update(e OutboundEntry) error {
	o.mu.Lock()
	old, ok := o.entries[e.ID]
	o.mu.Unlock()
	if !ok {
		return ErrNoEntry
	}
	old.Attempts, old.NextAt, old.LastError = e.Attempts, e.NextAt.UTC(), cutText(e.LastError, 200)
	data, err := json.Marshal(old)
	if err != nil {
		return err
	}
	if _, err := writeSynced(o.fs, o.tmpEnvPath(e.ID), data); err != nil {
		_ = o.fs.Remove(o.tmpEnvPath(e.ID))
		return err
	}
	if err := o.fs.Rename(o.tmpEnvPath(e.ID), o.envPath(e.ID)); err != nil {
		_ = o.fs.Remove(o.tmpEnvPath(e.ID))
		return err
	}
	if err := o.fs.SyncDir(o.cfg.Dir); err != nil {
		return err
	}
	o.mu.Lock()
	if _, ok := o.entries[e.ID]; ok {
		o.entries[e.ID] = old
	}
	o.mu.Unlock()
	return nil
}

func cutText(s string, n int) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < n; i++ {
		if c := s[i]; c >= 0x20 && c <= 0x7e {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// Read returns an entry's message, checked against the envelope's size and hash. A message that does not match is
// moved to damaged/ and ErrOutboundDamaged returned: it is never handed over.
func (o *Outbound) Read(id string) ([]byte, error) {
	o.mu.Lock()
	e, ok := o.entries[id]
	o.mu.Unlock()
	if !ok {
		return nil, ErrNoEntry
	}
	msg, err := o.fs.ReadFile(o.emlPath(id), maxOutboundMessage)
	if err == nil {
		sum := sha256.Sum256(msg)
		if int64(len(msg)) != e.Size || hex.EncodeToString(sum[:]) != e.SHA256 {
			err = errors.New("the message does not match its envelope")
		}
	}
	if err != nil {
		o.log.Error("outbound spool entry damaged; moved aside", "spool_id", id, "error", err.Error())
		o.mu.Lock()
		if _, ok := o.entries[id]; ok {
			delete(o.entries, id)
			delete(o.owners, id)
			o.bytes -= e.Size
			if merr := o.moveAside(id, true); merr != nil {
				o.log.Error("outbound spool damaged entry not moved", "spool_id", id, "error", merr.Error())
			}
		}
		o.mu.Unlock()
		return nil, ErrOutboundDamaged
	}
	return msg, nil
}

// ErrOutboundDamaged: an entry's message does not match its envelope; it was moved to damaged/.
var ErrOutboundDamaged = errors.New("outbound spool: the entry is damaged")

// Remove removes an entry: the envelope first, then the message, then a directory fsync.
func (o *Outbound) Remove(id string) error {
	o.mu.Lock()
	e, ok := o.entries[id]
	o.mu.Unlock()
	if !ok {
		return ErrNoEntry
	}
	for _, p := range []string{o.envPath(id), o.emlPath(id)} {
		if err := o.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("outbound spool: %w", err)
		}
	}
	if err := o.fs.SyncDir(o.cfg.Dir); err != nil {
		return fmt.Errorf("outbound spool: %w", err)
	}
	o.mu.Lock()
	if _, ok := o.entries[id]; ok {
		delete(o.entries, id)
		delete(o.owners, id)
		o.bytes -= e.Size
		o.removed++
		o.checkAlarm()
	}
	o.mu.Unlock()
	return nil
}

// RemoveStore removes every waiting entry of a mailbox, by its store ids, or of every mailbox of a tenant when mailbox
// is empty (their erasure, #1546), and returns how many it removed.
func (o *Outbound) RemoveStore(tenant, mailbox string) (int, error) {
	if tenant == "" {
		return 0, nil
	}
	n := 0
	for _, e := range o.Entries() {
		if e.StoreTenant == tenant && (mailbox == "" || e.StoreMailbox == mailbox) {
			if err := o.Remove(e.ID); err != nil && !errors.Is(err, ErrNoEntry) {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// Entries returns the waiting entries, each mailbox's in the order they were spooled, the mailboxes by their
// oldest entry.
func (o *Outbound) Entries() []OutboundEntry {
	o.mu.Lock()
	out := make([]OutboundEntry, 0, len(o.entries))
	for _, e := range o.entries {
		out = append(out, e)
	}
	o.mu.Unlock()
	slices.SortFunc(out, func(a, b OutboundEntry) int {
		if c := a.SpooledAt.Compare(b.SpooledAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// Notify is signalled after every spooled message; it holds at most one signal.
func (o *Outbound) Notify() <-chan struct{} { return o.notify }

func (o *Outbound) signal() {
	select {
	case o.notify <- struct{}{}:
	default:
	}
}

// usedPercent is the larger of files and bytes used, in percent of the cap. The caller holds o.mu.
func (o *Outbound) usedPercent() int {
	return max(len(o.entries)*100/o.cfg.MaxFiles, int(o.bytes*100/o.cfg.MaxBytes))
}

// checkAlarm logs once when the spool crosses AlarmPercent; a damaged entry is an alarm too. The caller holds o.mu.
func (o *Outbound) checkAlarm() {
	on := o.usedPercent() >= AlarmPercent || o.damaged > 0
	if on && !o.alarm {
		o.log.Warn("outbound spool alarm", "used_percent", o.usedPercent(), "files", len(o.entries), "bytes", o.bytes, "damaged", o.damaged)
	}
	o.alarm = on
}

// OutboundStatus is the outbound spool's part of /healthz (spool.outbound).
type OutboundStatus struct {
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
	Spooled          uint64 `json:"spooled"`
	RefusedFull      uint64 `json:"refused_full"`
	Removed          uint64 `json:"removed"`
}

// Status reports the spool's depth.
func (o *Outbound) Status() OutboundStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := OutboundStatus{State: "ok", Error: o.lastErr, Files: len(o.entries), Bytes: o.bytes, MaxFiles: o.cfg.MaxFiles, MaxBytes: o.cfg.MaxBytes,
		UsedPercent: o.usedPercent(), Damaged: o.damaged, Alarm: o.alarm, Spooled: o.spooled, RefusedFull: o.refused, Removed: o.removed}
	if !o.ready {
		st.State = "unavailable"
	}
	now := o.now()
	for _, e := range o.entries {
		if secs := int64(now.Sub(e.SpooledAt) / time.Second); secs > st.OldestAgeSeconds {
			st.OldestAgeSeconds = secs
		}
	}
	return st
}
