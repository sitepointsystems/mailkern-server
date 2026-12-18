package reportin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The queue: each report read is written to a file of its own in Dir, named after the mailbox and the stored copy,
// so a delivery repeated after a crash writes the same file again. The shipper posts each to the control plane
// (POST /internal/v1/inbound-reports) and removes it once it is answered: kept, or not kept with a reason. While
// the control plane cannot be reached the files wait, up to MaxFiles and MaxBytes; past those a new report is
// dropped and counted, never the mail. A file older than MaxAge is given up.

// DefaultDir is the queue's directory in the container.
const DefaultDir = "/var/lib/mailkern-mail/spool/reports-in"

// Queue limits and timing.
const (
	MaxFiles     = 1000
	MaxBytes     = 64 << 20
	MaxItemBytes = 512 << 10
	MaxAge       = 7 * 24 * time.Hour
	Interval     = 30 * time.Second
	// MaxPerRound bounds one round of the shipper.
	MaxPerRound = 50
	suffix      = ".json"
)

// Item is one report as queued and posted: whose mailbox (store ids), which stored copy, and the report.
type Item struct {
	Tenant     string    `json:"tenant"`
	Mailbox    string    `json:"mailbox"`
	Blob       string    `json:"blob"`
	TraceID    string    `json:"trace_id,omitempty"`
	ReceivedAt time.Time `json:"received_at"`
	Report     *Report   `json:"report"`
}

// Encode is the item as posted, or an error past MaxItemBytes.
func (it Item) Encode() ([]byte, error) {
	data, err := json.Marshal(it)
	if err != nil {
		return nil, fmt.Errorf("reportin: %w", err)
	}
	if len(data) > MaxItemBytes {
		return nil, refuse("the summary is larger than %d bytes", MaxItemBytes)
	}
	return data, nil
}

// DecodeItem reads a queued item back and checks the fields the queue relies on.
func DecodeItem(data []byte) (Item, error) {
	var it Item
	if len(data) > MaxItemBytes {
		return it, errors.New("reportin: a queued item is too large")
	}
	if err := json.Unmarshal(data, &it); err != nil {
		return it, fmt.Errorf("reportin: %w", err)
	}
	if !store.ValidStoreID(it.Tenant) || !store.ValidStoreID(it.Mailbox) || it.Blob == "" || len(it.Blob) > 128 || it.Report == nil {
		return it, errors.New("reportin: a queued item is not valid")
	}
	return it, nil
}

// ErrFull is a report dropped because the queue is at its cap.
var ErrFull = errors.New("reportin: the queue is full")

// Queue is the directory of reports waiting for the control plane. It is safe for concurrent use.
type Queue struct {
	dir    string
	notify chan struct{}
}

// OpenQueue makes the directory (0700) if it is not there.
func OpenQueue(dir string) (*Queue, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, errors.New("reportin: the queue directory must be an absolute path")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("reportin: %w", err)
	}
	return &Queue{dir: dir, notify: make(chan struct{}, 1)}, nil
}

// name is the file of a mailbox's copy.
func name(it Item) string {
	h := sha256.Sum256([]byte(it.Tenant + "/" + it.Mailbox + "/" + it.Blob))
	return hex.EncodeToString(h[:16]) + suffix
}

// Add writes the item, synced, through a temporary file and a rename. An item already there is written again.
func (q *Queue) Add(it Item) error {
	data, err := it.Encode()
	if err != nil {
		return err
	}
	files, bytes, err := q.usage()
	if err != nil {
		return err
	}
	final := filepath.Join(q.dir, name(it))
	if _, err := os.Stat(final); err != nil && (files >= MaxFiles || bytes+int64(len(data)) > MaxBytes) {
		return ErrFull
	}
	tmp, err := os.CreateTemp(q.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("reportin: %w", err)
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), final)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("reportin: %w", err)
	}
	select {
	case q.notify <- struct{}{}:
	default:
	}
	return nil
}

func (q *Queue) usage() (int, int64, error) {
	entries, err := os.ReadDir(q.dir)
	if err != nil {
		return 0, 0, fmt.Errorf("reportin: %w", err)
	}
	n, size := 0, int64(0)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		if info, err := e.Info(); err == nil {
			n++
			size += info.Size()
		}
	}
	return n, size, nil
}

type queued struct {
	name string
	mod  time.Time
}

// pending lists the queued files, oldest first; temporary files a crash left are removed.
func (q *Queue) pending(now time.Time) ([]queued, error) {
	entries, err := os.ReadDir(q.dir)
	if err != nil {
		return nil, fmt.Errorf("reportin: %w", err)
	}
	var out []queued
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		switch {
		case strings.HasPrefix(e.Name(), ".tmp-"):
			if now.Sub(info.ModTime()) > time.Minute {
				_ = os.Remove(filepath.Join(q.dir, e.Name()))
			}
		case strings.HasSuffix(e.Name(), suffix):
			out = append(out, queued{e.Name(), info.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].mod.Equal(out[j].mod) {
			return out[i].mod.Before(out[j].mod)
		}
		return out[i].name < out[j].name
	})
	return out, nil
}

func (q *Queue) read(name string) ([]byte, error) {
	f, err := os.Open(filepath.Join(q.dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, MaxItemBytes+1))
}

func (q *Queue) remove(name string) error { return os.Remove(filepath.Join(q.dir, name)) }

// Answer is the control plane's answer to one report: kept, or not and why.
type Answer struct {
	Kept   bool
	Reason string
}

// Sink is the control plane's side. ErrRefused (wrapped) is an item it will never take; any other error is
// "try again later".
type Sink interface {
	InboundReport(ctx context.Context, body []byte) (Answer, error)
}

// ErrRefused marks an item the control plane refused as a whole.
var ErrRefused = errors.New("reportin: the control plane refused the report")

// Status is the queue's and the shipper's state for /healthz.
type Status struct {
	State     string `json:"state"` // "ok", or "failing" while the control plane cannot be reached
	Queued    int    `json:"queued"`
	Read      uint64 `json:"read"`    // reports read from delivered mail
	Refused   uint64 `json:"refused"` // reports beyond a limit or out of their format, and those the control plane refused
	Kept      uint64 `json:"kept"`
	NotKept   uint64 `json:"not_kept"` // answered, but not kept (not one of the tenant's domains, a repeat)
	Dropped   uint64 `json:"dropped"`  // the queue was full
	Expired   uint64 `json:"expired"`
	LastError string `json:"last_error,omitempty"`
}

// Shipper reads reports from delivered mail into the queue and posts them.
type Shipper struct {
	q    *Queue
	sink Sink
	log  *slog.Logger
	now  func() time.Time

	mu sync.Mutex
	st Status
}

// NewShipper makes the shipper. sink may be nil: reports are then read and counted, and wait in the queue.
func NewShipper(q *Queue, sink Sink, log *slog.Logger) (*Shipper, error) {
	if q == nil || log == nil {
		return nil, errors.New("reportin: the queue and the log are required")
	}
	return &Shipper{q: q, sink: sink, log: log, now: time.Now, st: Status{State: "ok"}}, nil
}

// Offer is the delivery's call for a stored copy of a message that Looks like a report: rep is what Read made of it
// (nil with err when it is no report or refused). It never fails the delivery.
func (s *Shipper) Offer(it Item, err error) {
	if err != nil {
		var ref *Refusal
		if errors.As(err, &ref) {
			s.mu.Lock()
			s.st.Refused++
			s.mu.Unlock()
			s.log.Info("report refused", "tenant", it.Tenant, "mailbox", it.Mailbox, "blob", it.Blob, "reason", ref.Reason)
		}
		return
	}
	if it.Report == nil {
		return
	}
	if err := s.q.Add(it); err != nil {
		s.mu.Lock()
		if errors.Is(err, ErrFull) {
			s.st.Dropped++
		} else {
			s.st.LastError = err.Error()
		}
		s.mu.Unlock()
		s.log.Warn("report not queued", "tenant", it.Tenant, "mailbox", it.Mailbox, "blob", it.Blob, "error", err.Error())
		return
	}
	s.mu.Lock()
	s.st.Read++
	s.mu.Unlock()
	s.log.Info("report read", "tenant", it.Tenant, "mailbox", it.Mailbox, "blob", it.Blob, "kind", it.Report.Kind,
		"domain", it.Report.Domain, "rows", len(it.Report.Rows))
}

// Run ships until ctx ends: every Interval and whenever a report is queued.
func (s *Shipper) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		s.Ship(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.q.notify:
		case <-t.C:
		}
	}
}

// Ship posts up to MaxPerRound queued reports, oldest first, and stops at the first that cannot be posted now.
func (s *Shipper) Ship(ctx context.Context) {
	now := s.now()
	list, err := s.q.pending(now)
	if err != nil {
		s.fail(err)
		return
	}
	if s.sink == nil {
		return
	}
	for i, f := range list {
		if i >= MaxPerRound || ctx.Err() != nil {
			return
		}
		if now.Sub(f.mod) > MaxAge {
			if s.q.remove(f.name) == nil {
				s.count(func(st *Status) { st.Expired++ })
				s.log.Warn("report given up after a week in the queue", "file", f.name)
			}
			continue
		}
		data, err := s.q.read(f.name)
		if err == nil {
			_, err = DecodeItem(data)
		}
		if err != nil {
			if s.q.remove(f.name) == nil {
				s.count(func(st *Status) { st.Refused++ })
				s.log.Warn("a queued report cannot be read; removed", "file", f.name, "error", err.Error())
			}
			continue
		}
		ans, err := s.sink.InboundReport(ctx, data)
		switch {
		case errors.Is(err, ErrRefused):
			s.count(func(st *Status) { st.Refused++ })
			s.log.Warn("the control plane refused a report", "file", f.name, "error", err.Error())
		case err != nil:
			s.fail(err)
			return
		case ans.Kept:
			s.count(func(st *Status) { st.Kept++ })
		default:
			s.count(func(st *Status) { st.NotKept++ })
			s.log.Info("report not kept", "file", f.name, "reason", ans.Reason)
		}
		if err := s.q.remove(f.name); err != nil {
			s.fail(err)
			return
		}
	}
	s.mu.Lock()
	s.st.State = "ok"
	s.mu.Unlock()
}

func (s *Shipper) count(f func(*Status)) {
	s.mu.Lock()
	f(&s.st)
	s.st.State = "ok"
	s.mu.Unlock()
}

func (s *Shipper) fail(err error) {
	s.mu.Lock()
	s.st.State, s.st.LastError = "failing", err.Error()
	s.mu.Unlock()
}

// Status reports the counters and the files waiting.
func (s *Shipper) Status() Status {
	n, _, _ := s.q.usage()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.st
	st.Queued = n
	return st
}
