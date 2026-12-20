// Package spool is mk-mail's inbound spool (docs/MAILSERVER.md, section 2, "Delivery and atomicity").
//
// It is the SMTP server's Deliverer. During DATA a message streams into tmp/<id>.eml; at the end the message
// is fsynced, its envelope is written to tmp/<id>.env and fsynced, the message is renamed to <id>.eml and the
// directory fsynced, then the envelope is renamed to <id>.env and the directory fsynced again. Only then does
// Commit return, and only then does the server answer 250. The envelope's presence marks a complete entry.
//
// The delivery into mailboxes (package delivery) reads the entries with Pending and Read, and removes an entry
// with Remove once every recipient has its copy in the store.
//
// On start the spool is replayed: tmp/ is emptied (interrupted writes), an entry with a complete, valid
// envelope and a message of the size it names is kept, and everything else of ours is dropped. Entries older
// than the age alarm are reported in Status, never deleted here.
package spool

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

// The spool's answers to the SMTP server.
var (
	// ReplyFull is the answer at the cap, given before DATA.
	ReplyFull = smtpd.Reply{Code: 452, Status: "4.3.1", Text: "Insufficient system storage; try again later"}
	// ReplyUnavailable is the answer when the spool directory cannot be used.
	ReplyUnavailable = smtpd.Reply{Code: 451, Status: "4.3.0", Text: "Mail cannot be spooled now; try again later"}
)

var errFull = errors.New("spool: the cap is reached")

// retryEvery is how often an unavailable spool tries its directory again, at most.
const retryEvery = 10 * time.Second

const idLength = 26

// Spool is the inbound spool.
type Spool struct {
	cfg        Config
	fs         fileSystem
	log        *slog.Logger
	now        func() time.Time
	retryEvery time.Duration

	mu            sync.Mutex
	ready         bool
	lastErr       string
	lastTry       time.Time
	entries       map[string]entry
	bytes         int64
	reservedFiles int
	reservedBytes int64
	alarm         bool
	replay        ReplayReport
	spooled       uint64
	refusedFull   uint64
	failed        uint64
	removed       uint64
	notify        chan struct{}
	since         time.Time // the bounce's grace marker (bounce.go)
}

type entry struct {
	size       int64
	received   time.Time
	recipients int
}

// ReplayReport is what the replay on start found.
type ReplayReport struct {
	Kept       int `json:"kept"`
	Dropped    int `json:"dropped"`
	TmpRemoved int `json:"tmp_removed"`
	// Unknown counts files and directories that are not the spool's; they are left alone.
	Unknown int `json:"unknown"`
}

// New opens the spool in cfg.Dir and replays it. A directory that cannot be used does not make New fail: the
// spool is then unavailable, answers 451 4.3.0, says so in Status, and tries again at most every 10 s.
func New(cfg Config, log *slog.Logger) (*Spool, error) {
	return newSpool(cfg, osFS{}, log, time.Now)
}

func newSpool(cfg Config, fsys fileSystem, log *slog.Logger, now func() time.Time) (*Spool, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if log == nil {
		return nil, errors.New("spool: a logger is required")
	}
	s := &Spool{cfg: cfg, fs: fsys, log: log, now: now, retryEvery: retryEvery, entries: map[string]entry{}, notify: make(chan struct{}, 1)}
	s.mu.Lock()
	s.tryInit()
	s.mu.Unlock()
	return s, nil
}

// ValidID reports whether s has the form of a spool id: 26 characters of the RFC 4648 base32 alphabet.
func ValidID(s string) bool {
	if len(s) != idLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// newID returns 128 random bits from crypto/rand: ids cannot be guessed and do not collide (and the file is
// created with O_EXCL besides).
func newID() string { return rand.Text() }

func (s *Spool) tmpDir() string { return filepath.Join(s.cfg.Dir, "tmp") }

// tryInit makes the directories and replays the spool. The caller holds s.mu.
func (s *Spool) tryInit() {
	s.lastTry = s.now()
	entries, report, err := s.replayDir()
	if err != nil {
		s.ready, s.lastErr = false, err.Error()
		s.log.Error("inbound spool unavailable", "dir", s.cfg.Dir, "error", err.Error())
		return
	}
	since, err := s.readSince()
	if err != nil {
		s.ready, s.lastErr = false, err.Error()
		s.log.Error("inbound spool unavailable", "dir", s.cfg.Dir, "error", err.Error())
		return
	}
	s.ready, s.lastErr, s.entries, s.replay, s.since = true, "", entries, report, since
	s.bytes = 0
	for _, e := range entries {
		s.bytes += e.size
	}
	s.checkAlarm()
	s.log.Info("inbound spool ready", "dir", s.cfg.Dir, "kept", report.Kept, "dropped", report.Dropped,
		"tmp_removed", report.TmpRemoved, "unknown", report.Unknown, "files", len(entries), "bytes", s.bytes)
}

func (s *Spool) replayDir() (map[string]entry, ReplayReport, error) {
	var rep ReplayReport
	dir, tmp := s.cfg.Dir, s.tmpDir()
	if err := s.fs.MkdirAll(dir); err != nil {
		return nil, rep, err
	}
	if err := s.fs.MkdirAll(tmp); err != nil {
		return nil, rep, err
	}
	tmpEntries, err := s.fs.ReadDir(tmp)
	if err != nil {
		return nil, rep, err
	}
	for _, e := range tmpEntries {
		if e.IsDir() {
			rep.Unknown++
			continue
		}
		if err := s.fs.Remove(filepath.Join(tmp, e.Name())); err != nil {
			return nil, rep, err
		}
		rep.TmpRemoved++
	}
	if rep.TmpRemoved > 0 {
		if err := s.fs.SyncDir(tmp); err != nil {
			return nil, rep, err
		}
	}

	all, err := s.fs.ReadDir(dir)
	if err != nil {
		return nil, rep, err
	}
	envs, emls, bounces := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range all {
		name := e.Name()
		if name == sinceName && !e.IsDir() {
			continue
		}
		if e.IsDir() {
			if name != "tmp" {
				rep.Unknown++
			}
			continue
		}
		id, ext, _ := strings.Cut(name, ".")
		switch {
		case !ValidID(id) || !e.Type().IsRegular():
			rep.Unknown++
		case ext == "env":
			envs[id] = true
		case ext == "eml":
			emls[id] = true
		case ext == "bounce":
			bounces[id] = true
		default:
			rep.Unknown++
		}
	}
	kept := map[string]entry{}
	for id := range envs {
		if e, ok := s.complete(id, emls[id]); ok {
			kept[id] = e
		}
	}
	dropped := false
	for id := range envs {
		if _, ok := kept[id]; !ok {
			if err := s.drop(id); err != nil {
				return nil, rep, err
			}
			rep.Dropped++
			dropped = true
		}
	}
	for id := range emls {
		if _, ok := kept[id]; !ok && !envs[id] {
			if err := s.drop(id); err != nil {
				return nil, rep, err
			}
			rep.Dropped++
			dropped = true
		}
	}
	for id := range bounces {
		e, ok := kept[id]
		if ok && s.validBounce(id, e) {
			continue
		}
		// an orphan, or a record its entry cannot have: removed (the entry stays and is decided again)
		if err := s.fs.Remove(s.bouncePath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, rep, err
		}
		if !envs[id] && !emls[id] {
			rep.Dropped++
		}
		dropped = true
	}
	if dropped {
		if err := s.fs.SyncDir(dir); err != nil {
			return nil, rep, err
		}
	}
	rep.Kept = len(kept)
	return kept, rep, nil
}

// complete reports whether id has a valid envelope for itself and a message of the size the envelope names.
func (s *Spool) complete(id string, hasMessage bool) (entry, bool) {
	if !hasMessage {
		return entry{}, false
	}
	data, err := s.fs.ReadFile(s.envPath(id), MaxEnvelopeBytes)
	if err != nil {
		return entry{}, false
	}
	env, err := ReadEnvelope(data)
	if err != nil || env.ID != id {
		return entry{}, false
	}
	info, err := s.fs.Stat(s.emlPath(id))
	if err != nil || !info.Mode().IsRegular() || info.Size() != env.Size {
		return entry{}, false
	}
	return entry{size: env.Size, received: env.ReceivedAt, recipients: len(env.Recipients)}, true
}

// validBounce reports whether an entry's bounce record can be read and names only its own recipients.
func (s *Spool) validBounce(id string, e entry) bool {
	data, err := s.fs.ReadFile(s.bouncePath(id), maxBounceBytes)
	if err != nil {
		return false
	}
	var b Bounce
	if json.Unmarshal(data, &b) != nil {
		return false
	}
	return b.check(e.recipients) == nil
}

// drop removes an entry's envelope first, then its message, then its bounce record.
func (s *Spool) drop(id string) error {
	for _, p := range []string{s.envPath(id), s.emlPath(id), s.bouncePath(id)} {
		if err := s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Spool) envPath(id string) string    { return filepath.Join(s.cfg.Dir, id+".env") }
func (s *Spool) emlPath(id string) string    { return filepath.Join(s.cfg.Dir, id+".eml") }
func (s *Spool) tmpEnvPath(id string) string { return filepath.Join(s.tmpDir(), id+".env") }
func (s *Spool) tmpEmlPath(id string) string { return filepath.Join(s.tmpDir(), id+".eml") }

// Open starts a message. It reserves room for it first, the declared SIZE or else the largest message, so a
// message the cap cannot hold is refused here, before DATA, with 452 4.3.1.
func (s *Spool) Open(_ context.Context, env *smtpd.Envelope) (smtpd.Delivery, error) {
	s.mu.Lock()
	if !s.ready && s.now().Sub(s.lastTry) >= s.retryEvery {
		s.tryInit()
	}
	if !s.ready {
		s.mu.Unlock()
		return nil, ReplyUnavailable
	}
	need := env.DeclaredSize
	if need <= 0 || need > s.cfg.MaxMessageSize {
		need = s.cfg.MaxMessageSize
	}
	if len(s.entries)+s.reservedFiles+1 > s.cfg.MaxFiles || s.bytes+s.reservedBytes+need > s.cfg.MaxBytes {
		s.refusedFull++
		s.mu.Unlock()
		s.log.Warn("inbound spool full; message refused before DATA", "trace_id", env.TraceID)
		return nil, ReplyFull
	}
	s.reservedFiles++
	s.reservedBytes += need
	s.mu.Unlock()

	id := newID()
	f, err := s.fs.Create(s.tmpEmlPath(id))
	if err != nil {
		s.release(need)
		s.fail(env.TraceID, "create", err)
		return nil, err
	}
	return &delivery{s: s, id: id, env: env, f: f, h: sha256.New(), reserved: need}, nil
}

// release gives back one file and bytes of reservation. A failure counts.
func (s *Spool) release(bytes int64) {
	s.mu.Lock()
	s.reservedFiles--
	s.reservedBytes -= bytes
	s.mu.Unlock()
}

func (s *Spool) fail(trace, step string, err error) {
	s.mu.Lock()
	s.failed++
	s.mu.Unlock()
	s.log.Error("inbound spool write failed", "trace_id", trace, "step", step, "error", err.Error())
}

// grow raises a delivery's reservation to at least need, if the cap allows.
func (s *Spool) grow(reserved *int64, need int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	target := min(need+1<<20, max(need, s.cfg.MaxMessageSize))
	extra := target - *reserved
	if s.bytes+s.reservedBytes+extra > s.cfg.MaxBytes {
		s.refusedFull++
		return false
	}
	s.reservedBytes += extra
	*reserved = target
	return true
}

func (s *Spool) committed(id string, size, reserved int64, received time.Time, recipients int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries[id] = entry{size: size, received: received, recipients: recipients}
	s.bytes += size
	s.reservedFiles--
	s.reservedBytes -= reserved
	s.spooled++
	s.checkAlarm()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// usedPercent is the larger of the files and bytes used, in percent of the cap. The caller holds s.mu.
func (s *Spool) usedPercent() int {
	files := len(s.entries) * 100 / s.cfg.MaxFiles
	bytes := int(s.bytes * 100 / s.cfg.MaxBytes)
	return max(files, bytes)
}

// checkAlarm logs once when the spool crosses AlarmPercent. The caller holds s.mu.
func (s *Spool) checkAlarm() {
	used := s.usedPercent()
	switch {
	case used >= AlarmPercent && !s.alarm:
		s.alarm = true
		s.log.Warn("inbound spool above its alarm figure", "used_percent", used, "files", len(s.entries), "bytes", s.bytes)
	case used < AlarmPercent:
		s.alarm = false
	}
}

// Status is the spool's part of /healthz.
type Status struct {
	State            string       `json:"state"` // "ok" or "unavailable"
	Error            string       `json:"error,omitempty"`
	Files            int          `json:"files"`
	Bytes            int64        `json:"bytes"`
	MaxFiles         int          `json:"max_files"`
	MaxBytes         int64        `json:"max_bytes"`
	UsedPercent      int          `json:"used_percent"`
	Alarm            bool         `json:"alarm"`
	OldestAgeSeconds int64        `json:"oldest_age_seconds"`
	AgeAlarmSeconds  int64        `json:"age_alarm_seconds"`
	OlderThanAlarm   int          `json:"older_than_alarm"`
	Spooled          uint64       `json:"spooled"`
	RefusedFull      uint64       `json:"refused_full"`
	Failed           uint64       `json:"failed"`
	Removed          uint64       `json:"removed"` // entries delivered and removed
	Replay           ReplayReport `json:"replay"`
}

// Status reports the spool's depth: files, bytes, the oldest entry's age, and how many are older than the
// age alarm.
func (s *Spool) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{
		State: "ok", Error: s.lastErr, Files: len(s.entries), Bytes: s.bytes,
		MaxFiles: s.cfg.MaxFiles, MaxBytes: s.cfg.MaxBytes, UsedPercent: s.usedPercent(), Alarm: s.alarm,
		AgeAlarmSeconds: int64(s.cfg.AgeAlarm / time.Second),
		Spooled:         s.spooled, RefusedFull: s.refusedFull, Failed: s.failed, Removed: s.removed, Replay: s.replay,
	}
	if !s.ready {
		st.State = "unavailable"
	}
	now := s.now()
	for _, e := range s.entries {
		age := now.Sub(e.received)
		if secs := int64(age / time.Second); secs > st.OldestAgeSeconds {
			st.OldestAgeSeconds = secs
		}
		if age > s.cfg.AgeAlarm {
			st.OlderThanAlarm++
		}
	}
	return st
}

// delivery is one message being written. Only its session's goroutine uses it.
type delivery struct {
	s        *Spool
	id       string
	env      *smtpd.Envelope
	f        file
	h        hash.Hash
	size     int64
	reserved int64
	err      error
	done     bool

	fileClosed, envCreated, emlRenamed, envRenamed bool
}

func (d *delivery) Write(p []byte) (int, error) {
	if d.err != nil {
		return 0, d.err
	}
	if need := d.size + int64(len(p)); need > d.reserved && !d.s.grow(&d.reserved, need) {
		d.err = errFull
		return 0, d.err
	}
	n, err := d.f.Write(p)
	d.size += int64(n)
	d.h.Write(p[:n])
	if err != nil {
		d.err = err
		d.s.fail(d.env.TraceID, "write message", err)
	}
	return n, err
}

// Contents opens the message as written so far for reading (smtpd.Contents), for the verdict before Commit.
func (d *delivery) Contents() (io.ReaderAt, int64, io.Closer, error) {
	if d.err != nil || d.done {
		return nil, 0, nil, errors.New("spool: the delivery cannot be read")
	}
	rc, err := d.s.fs.Open(d.s.tmpEmlPath(d.id))
	if err != nil {
		return nil, 0, nil, err
	}
	ra, ok := rc.(io.ReaderAt)
	if !ok {
		_ = rc.Close()
		return nil, 0, nil, errors.New("spool: the message file cannot be read at offsets")
	}
	return ra, d.size, rc, nil
}

// Commit makes the message durable as the package comment says, or removes every trace of it and returns the
// error, which the server answers with 451 4.3.0.
func (d *delivery) Commit(context.Context) error {
	if d.done {
		return errors.New("spool: the delivery has ended")
	}
	d.done = true
	if step, err := d.commit(); err != nil {
		d.cleanup()
		d.s.release(d.reserved)
		d.s.fail(d.env.TraceID, step, err)
		return err
	}
	d.s.committed(d.id, d.size, d.reserved, d.receivedAt(), len(d.env.Recipients))
	d.s.log.Info("message spooled", "trace_id", d.env.TraceID, "spool_id", d.id, "size", d.size, "recipients", len(d.env.Recipients))
	return nil
}

func (d *delivery) receivedAt() time.Time {
	if d.env.ReceivedAt.IsZero() {
		return d.s.now().UTC()
	}
	return d.env.ReceivedAt.UTC()
}

func (d *delivery) commit() (step string, err error) {
	if d.err != nil {
		return "write", d.err
	}
	if err := d.f.Sync(); err != nil {
		return "sync message", err
	}
	d.fileClosed = true
	if err := d.f.Close(); err != nil {
		return "close message", err
	}
	data, err := d.envelope()
	if err != nil {
		return "envelope", err
	}
	ef, err := d.s.fs.Create(d.s.tmpEnvPath(d.id))
	if err != nil {
		return "create envelope", err
	}
	d.envCreated = true
	if _, err := ef.Write(data); err != nil {
		_ = ef.Close()
		return "write envelope", err
	}
	if err := ef.Sync(); err != nil {
		_ = ef.Close()
		return "sync envelope", err
	}
	if err := ef.Close(); err != nil {
		return "close envelope", err
	}
	if err := d.s.fs.Rename(d.s.tmpEmlPath(d.id), d.s.emlPath(d.id)); err != nil {
		return "rename message", err
	}
	d.emlRenamed = true
	if err := d.s.fs.SyncDir(d.s.cfg.Dir); err != nil {
		return "sync directory", err
	}
	if err := d.s.fs.Rename(d.s.tmpEnvPath(d.id), d.s.envPath(d.id)); err != nil {
		return "rename envelope", err
	}
	d.envRenamed = true
	if err := d.s.fs.SyncDir(d.s.cfg.Dir); err != nil {
		return "sync directory", err
	}
	return "", nil
}

// envelope builds the envelope file and checks it with the reader, so the replay accepts what was written.
func (d *delivery) envelope() ([]byte, error) {
	e := Envelope{
		Version:        EnvelopeVersion,
		ID:             d.id,
		TraceID:        d.env.TraceID,
		SessionTraceID: d.env.SessionTraceID,
		ReceivedAt:     d.receivedAt(),
		Helo:           d.env.Helo,
		TLS:            d.env.TLS,
		Auth:           d.env.Auth,
		MailFrom:       d.env.From.Address(),
		Body:           d.env.Body,
		Size:           d.size,
		SHA256:         hex.EncodeToString(d.h.Sum(nil)),
		Verdict:        VerdictAccept,
	}
	if d.env.Remote.IsValid() {
		e.RemoteIP = d.env.Remote.Addr().String()
	}
	if o := d.env.SPF; o != nil {
		e.SPF = &SPF{Result: string(o.Result), Identity: o.Identity, Domain: o.Domain, Mechanism: o.Mechanism, Lookups: o.Lookups, VoidLookups: o.VoidLookups}
	}
	if o := d.env.DKIM; o != nil {
		e.DKIM = &DKIM{Signatures: []DKIMSignature{}}
		for _, r := range o.Results {
			e.DKIM.Signatures = append(e.DKIM.Signatures, DKIMSignature{Result: r.Status, Reason: r.Reason, Domain: r.Domain,
				Selector: r.Selector, Algorithm: r.Algorithm, BodyLength: r.BodyLength})
		}
	}
	if o := d.env.Spam; o != nil {
		e.Verdict = string(o.Outcome) // accept, tag or quarantine: a reject is never committed
		if len(o.Recipients) == len(d.env.Recipients) && slices.ContainsFunc(o.Recipients, func(v spam.Outcome) bool { return v != o.Outcome }) {
			e.Verdicts = make([]string, len(o.Recipients))
			for i, v := range o.Recipients {
				e.Verdicts[i] = string(v)
			}
		}
		if len(o.Learned) == len(d.env.Recipients) {
			e.Learned = slices.Clone(o.Learned)
		}
		e.Spam = &Spam{Score: int(o.Score), Rules: []SpamHit{}}
		for _, h := range o.Hits {
			e.Spam.Rules = append(e.Spam.Rules, SpamHit{Rule: h.Rule, Score: int(h.Score)})
		}
	}
	e.Virus = newVirus(d.env.Virus)
	if o := d.env.DMARC; o != nil {
		e.DMARC = &DMARC{Lookups: o.Lookups}
		for _, r := range o.Results {
			e.DMARC.Results = append(e.DMARC.Results, DMARCResult{Result: string(r.Result), FromDomain: r.Author, PolicyDomain: r.PolicyDomain,
				OrgDomain: r.OrgDomain, Policy: string(r.Policy), Disposition: string(r.Disposition), SPFAligned: r.SPFAligned,
				DKIMAligned: r.DKIMAligned, Reason: r.Reason})
		}
	}
	for _, r := range d.env.Recipients {
		e.Recipients = append(e.Recipients, r.Address())
	}
	if err := e.check(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

// cleanup removes what a failed commit left: the envelope before the message, wherever each is.
func (d *delivery) cleanup() {
	if !d.fileClosed {
		_ = d.f.Close()
	}
	fsys := d.s.fs
	if d.envRenamed {
		_ = fsys.Remove(d.s.envPath(d.id))
	} else if d.envCreated {
		_ = fsys.Remove(d.s.tmpEnvPath(d.id))
	}
	if d.emlRenamed {
		_ = fsys.Remove(d.s.emlPath(d.id))
	} else {
		_ = fsys.Remove(d.s.tmpEmlPath(d.id))
	}
	if d.emlRenamed || d.envRenamed {
		_ = fsys.SyncDir(d.s.cfg.Dir)
	}
}

// Abort drops a message that will not be committed.
func (d *delivery) Abort() {
	if d.done {
		return
	}
	d.done = true
	_ = d.f.Close()
	_ = d.s.fs.Remove(d.s.tmpEmlPath(d.id))
	d.s.release(d.reserved)
}
