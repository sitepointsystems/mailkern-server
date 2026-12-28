package trace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultDir is the journal's directory in the container (section 2, "Layout on disk").
const DefaultDir = "/var/lib/mailkern-mail/spool/trace"

// Config is the journal's settings. Every value has a hard ceiling (Validate).
type Config struct {
	Dir string
	// FlushEvery is how often what was recorded is written and synced: one fsync for all of it.
	FlushEvery time.Duration
	// SegmentBytes and SegmentAge close a segment, so the shipper can take it.
	SegmentBytes int64
	SegmentAge   time.Duration
	// MaxBytes caps the segments on disk; past it new events are dropped and counted, never mail.
	MaxBytes int64
	// Queue is how many events wait for the writer; past it they are dropped and counted.
	Queue int
}

// DefaultConfig is the design's 200 ms with room for the shipper (M1.13) to be away for a while.
func DefaultConfig(dir string) Config {
	return Config{Dir: dir, FlushEvery: 200 * time.Millisecond, SegmentBytes: 4 << 20, SegmentAge: 30 * time.Second, MaxBytes: 256 << 20, Queue: 8192}
}

// Validate checks every setting against its floor and ceiling.
func (c Config) Validate() error {
	switch {
	case c.Dir == "" || !filepath.IsAbs(c.Dir) || filepath.Clean(c.Dir) != c.Dir:
		return errors.New("trace: the directory must be an absolute, clean path")
	case c.FlushEvery < 10*time.Millisecond || c.FlushEvery > 5*time.Second:
		return errors.New("trace: FlushEvery must be 10ms to 5s")
	case c.SegmentBytes < 64<<10 || c.SegmentBytes > maxSegmentBytes:
		return errors.New("trace: SegmentBytes must be 64 KiB to 64 MiB")
	case c.SegmentAge < time.Second || c.SegmentAge > time.Hour:
		return errors.New("trace: SegmentAge must be 1s to 1h")
	case c.MaxBytes < 2*c.SegmentBytes || c.MaxBytes > 16<<30:
		return errors.New("trace: MaxBytes must be at least two segments and at most 16 GiB")
	case c.Queue < 16 || c.Queue > 1<<20:
		return errors.New("trace: Queue must be 16 to 1048576")
	}
	return nil
}

const (
	maxSegmentBytes = 64 << 20
	segmentSuffix   = ".jsonl"
	segmentDigits   = 20
	maxBatchBytes   = 1 << 20 // written at once even before the tick
)

// Journal writes events to numbered segment files in Dir, one JSON object a line, appended and synced in
// batches every FlushEvery. Record is for every goroutine; Run is the one writer. Segments, Read and Remove
// are for the shipper: a segment is read only once it is closed.
type Journal struct {
	cfg      Config
	log      *slog.Logger
	ch       chan Event
	flushReq chan chan struct{}
	now      func() time.Time

	recorded, dropped, invalid, written atomic.Uint64

	mu        sync.Mutex
	bytes     int64 // in every segment on disk
	segments  int
	next      uint64
	curName   string // the open segment, "" when none
	lastError string
	lastWarn  time.Time

	// the writer's own
	cur       *os.File
	curSize   int64
	curOpened time.Time
	batch     []byte
	lines     int
}

// Open makes the directory (0700) when missing and counts the segments already there. It returns an error when
// the directory cannot be used; the daemon then runs without a trace and says so.
func Open(cfg Config, log *slog.Logger) (*Journal, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("trace: %w", err)
	}
	j := &Journal{cfg: cfg, log: log, ch: make(chan Event, cfg.Queue), flushReq: make(chan chan struct{}), now: time.Now, next: 1}
	entries, err := os.ReadDir(cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("trace: %w", err)
	}
	for _, e := range entries {
		n, ok := segmentNumber(e.Name())
		if !ok || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, fmt.Errorf("trace: %w", err)
		}
		j.bytes += info.Size()
		j.segments++
		j.next = max(j.next, n+1)
	}
	j.pruneAside()
	return j, nil
}

// segmentNumber reads a segment's name: 20 digits and ".jsonl".
func segmentNumber(name string) (uint64, bool) {
	digits, ok := strings.CutSuffix(name, segmentSuffix)
	if !ok || len(digits) != segmentDigits {
		return 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	return n, err == nil
}

// Record queues e for the writer, or drops and counts it when the queue is full.
func (j *Journal) Record(e Event) {
	j.recorded.Add(1)
	select {
	case j.ch <- e:
	default:
		j.dropped.Add(1)
	}
}

// Run writes until ctx ends; then it writes what is queued and closes the open segment.
func (j *Journal) Run(ctx context.Context) {
	tick := time.NewTicker(j.cfg.FlushEvery)
	defer tick.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-prune.C:
			j.pruneAside()
		case e := <-j.ch:
			j.add(e)
			if len(j.batch) >= maxBatchBytes {
				j.flush()
			}
		case <-tick.C:
			j.flush()
			j.rotateIfOld()
		case done := <-j.flushReq:
			j.drain()
			j.flush()
			close(done)
		case <-ctx.Done():
			j.drain()
			j.flush()
			j.closeSegment()
			return
		}
	}
}

// Flush has the writer write and sync everything recorded before it, and waits for that or ctx.
func (j *Journal) Flush(ctx context.Context) {
	done := make(chan struct{})
	select {
	case j.flushReq <- done:
	case <-ctx.Done():
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (j *Journal) drain() {
	for {
		select {
		case e := <-j.ch:
			j.add(e)
		default:
			return
		}
	}
}

// add encodes e into the batch, or counts it as invalid, or as dropped when the cap would be passed.
func (j *Journal) add(e Event) {
	line, err := encode(e)
	if err != nil {
		j.invalid.Add(1)
		return
	}
	j.mu.Lock()
	full := j.bytes+int64(len(j.batch))+int64(len(line)) > j.cfg.MaxBytes
	j.mu.Unlock()
	if full {
		j.dropped.Add(1)
		j.warn("trace journal full; events are dropped until the shipper takes segments", nil)
		return
	}
	j.batch = append(j.batch, line...)
	j.lines++
}

// flush appends the batch to the open segment, opening one when needed, and syncs it. On a failure the batch is
// dropped and counted, and the next batch goes to a new segment; a line cut short is skipped by the reader.
func (j *Journal) flush() {
	if len(j.batch) == 0 {
		return
	}
	lines := j.lines
	defer func() { j.batch, j.lines = j.batch[:0], 0 }()
	if j.cur != nil && j.curSize+int64(len(j.batch)) > j.cfg.SegmentBytes {
		j.closeSegment()
	}
	if j.cur == nil {
		if err := j.openSegment(); err != nil {
			j.dropped.Add(uint64(lines))
			j.warn("trace journal cannot open a segment", err)
			return
		}
	}
	n, err := j.cur.Write(j.batch)
	j.curSize += int64(n)
	j.mu.Lock()
	j.bytes += int64(n)
	j.mu.Unlock()
	if err == nil {
		err = j.cur.Sync()
	}
	if err != nil {
		j.dropped.Add(uint64(lines))
		j.warn("trace journal write failed", err)
		j.closeSegment()
		return
	}
	j.written.Add(uint64(lines))
	j.mu.Lock()
	j.lastError = ""
	j.mu.Unlock()
}

func (j *Journal) rotateIfOld() {
	if j.cur != nil && j.now().Sub(j.curOpened) >= j.cfg.SegmentAge {
		j.closeSegment()
	}
}

func (j *Journal) openSegment() error {
	j.mu.Lock()
	name := fmt.Sprintf("%0*d%s", segmentDigits, j.next, segmentSuffix)
	j.next++
	j.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(j.cfg.Dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if err := syncDir(j.cfg.Dir); err != nil {
		_ = f.Close()
		_ = os.Remove(filepath.Join(j.cfg.Dir, name))
		return err
	}
	j.cur, j.curSize, j.curOpened = f, 0, j.now()
	j.mu.Lock()
	j.curName = name
	j.segments++
	j.mu.Unlock()
	return nil
}

func (j *Journal) closeSegment() {
	if j.cur == nil {
		return
	}
	_ = j.cur.Close()
	j.cur = nil
	j.mu.Lock()
	j.curName = ""
	j.mu.Unlock()
}

// warn logs at most once a minute, and keeps the error for the status.
func (j *Journal) warn(msg string, err error) {
	j.mu.Lock()
	if err != nil {
		j.lastError = err.Error()
	} else {
		j.lastError = msg
	}
	now := j.now()
	quiet := now.Sub(j.lastWarn) < time.Minute
	if !quiet {
		j.lastWarn = now
	}
	j.mu.Unlock()
	if quiet || j.log == nil {
		return
	}
	if err != nil {
		j.log.Warn(msg, "error", err.Error())
	} else {
		j.log.Warn(msg)
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Segments are the closed segments' names, oldest first.
func (j *Journal) Segments() ([]string, error) {
	entries, err := os.ReadDir(j.cfg.Dir)
	if err != nil {
		return nil, fmt.Errorf("trace: %w", err)
	}
	j.mu.Lock()
	open := j.curName
	j.mu.Unlock()
	var names []string
	for _, e := range entries {
		if _, ok := segmentNumber(e.Name()); ok && e.Type().IsRegular() && e.Name() != open {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names) // the fixed width makes the names' order the numbers' order
	return names, nil
}

// Read reads a closed segment: its valid events in order, and how many lines it skipped.
func (j *Journal) Read(name string) ([]Entry, int, error) {
	if err := j.closed(name); err != nil {
		return nil, 0, err
	}
	f, err := os.Open(filepath.Join(j.cfg.Dir, name))
	if err != nil {
		return nil, 0, fmt.Errorf("trace: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, fmt.Errorf("trace: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxSegmentBytes+MaxEventBytes {
		return nil, 0, errors.New("trace: the segment is not a regular file of a segment's size")
	}
	return ReadSegment(io.LimitReader(f, maxSegmentBytes+MaxEventBytes))
}

// Remove deletes a closed segment once the shipper has posted it.
func (j *Journal) Remove(name string) error {
	if err := j.closed(name); err != nil {
		return err
	}
	p := filepath.Join(j.cfg.Dir, name)
	info, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("trace: the segment is not a regular file")
	}
	if err := os.Remove(p); err != nil {
		return fmt.Errorf("trace: %w", err)
	}
	j.mu.Lock()
	j.bytes = max(0, j.bytes-info.Size())
	j.segments = max(0, j.segments-1)
	j.mu.Unlock()
	return syncDir(j.cfg.Dir)
}

func (j *Journal) closed(name string) error {
	if _, ok := segmentNumber(name); !ok {
		return errors.New("trace: not a segment's name")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if name == j.curName {
		return errors.New("trace: the segment is still open")
	}
	return nil
}

// Status is the journal's state for /healthz.
type Status struct {
	State    string `json:"state"` // "ok", or "failing" while the last write failed or events are dropped
	Recorded uint64 `json:"recorded"`
	Written  uint64 `json:"written"`
	Dropped  uint64 `json:"dropped"`
	Invalid  uint64 `json:"invalid"`
	Segments int    `json:"segments"`
	Bytes    int64  `json:"bytes"`
	MaxBytes int64  `json:"max_bytes"`
	// Alarm is set above 80 % of MaxBytes (docs/MAILSERVER.md section 6, "Monitoring").
	Alarm     bool   `json:"alarm"`
	LastError string `json:"last_error,omitempty"`
}

// Status reports the counters.
func (j *Journal) Status() Status {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := Status{State: "ok", Recorded: j.recorded.Load(), Written: j.written.Load(), Dropped: j.dropped.Load(), Invalid: j.invalid.Load(),
		Segments: j.segments, Bytes: j.bytes, MaxBytes: j.cfg.MaxBytes, Alarm: j.bytes*5 > j.cfg.MaxBytes*4, LastError: j.lastError}
	if j.lastError != "" {
		st.State = "failing"
	}
	return st
}
