// Package traceship posts the mail trace's closed journal segments to the control plane (M1.13, docs/MAILSERVER.md
// section 3).
//
// Every Interval it lists the journal's closed segments, oldest first, reads each, posts its events in batches of
// at most controlplane.MaxTraceEvents events and BatchBytes bytes, and removes the segment once every batch is in.
// The control plane keeps each event once by its trace id and seq, so a segment posted twice (the removal failed,
// mk-mail stopped halfway) adds nothing.
//
// When the control plane cannot be reached, nothing is removed and the next round waits longer (Backoff, doubling
// to MaxBackoff); the journal keeps the segments meanwhile, up to its own cap. A batch the control plane refuses as
// a whole cannot succeed later: it is counted as refused, logged, and the segment goes on, so one bad batch never
// stops the trace.
package traceship

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Timing and sizes.
const (
	Interval   = 5 * time.Second
	Backoff    = 10 * time.Second
	MaxBackoff = 5 * time.Minute
	// BatchBytes leaves room under the contract's 1 MiB for the envelope around the events.
	BatchBytes = controlplane.MaxTraceBodyBytes - 4<<10
	// MaxSegmentsPerRound bounds one round, so a long backlog does not hold the shipper.
	MaxSegmentsPerRound = 20
)

// Source is the journal's side.
type Source interface {
	Segments() ([]string, error)
	Read(name string) ([]trace.Entry, int, error)
	Remove(name string) error
}

// Sink is the control plane's side.
type Sink interface {
	TraceEvents(ctx context.Context, entries []trace.Entry) (controlplane.TraceResult, error)
}

// Status is the shipper's state for /healthz.
type Status struct {
	State          string    `json:"state"` // "ok", or "failing" while the control plane cannot be reached
	Segments       uint64    `json:"segments"`
	Events         uint64    `json:"events"`
	Skipped        uint64    `json:"skipped"`         // events the control plane kept out as not valid
	Refused        uint64    `json:"refused"`         // events in batches the control plane refused as a whole
	Unreadable     uint64    `json:"unreadable"`      // lines of a segment that were not an event
	LastShippedAt  time.Time `json:"last_shipped_at"` // zero until a segment went
	LastError      string    `json:"last_error,omitempty"`
	ConsecutiveErr int       `json:"consecutive_errors"`
}

// Shipper moves the journal's segments to the control plane.
type Shipper struct {
	src  Source
	sink Sink
	log  *slog.Logger
	now  func() time.Time

	mu sync.Mutex
	st Status
}

// New makes the shipper.
func New(src Source, sink Sink, log *slog.Logger) (*Shipper, error) {
	if src == nil || sink == nil || log == nil {
		return nil, errors.New("traceship: the journal, the control plane and the log are required")
	}
	return &Shipper{src: src, sink: sink, log: log, now: time.Now, st: Status{State: "ok"}}, nil
}

// Status reports the counters.
func (s *Shipper) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// Run ships until ctx ends; a round that failed makes the next wait longer.
func (s *Shipper) Run(ctx context.Context) {
	for {
		wait := Interval
		if _, err := s.Ship(ctx); err != nil {
			wait = Delay(s.Status().ConsecutiveErr)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// Delay is the wait after n failed rounds in a row: Backoff, doubling, at most MaxBackoff.
func Delay(n int) time.Duration {
	d := Backoff
	for i := 1; i < n && d < MaxBackoff; i++ {
		d *= 2
	}
	return min(d, MaxBackoff)
}

// Ship does one round: it returns how many segments went. It stops at the first segment it cannot post or
// remove, so the order of the segments holds.
func (s *Shipper) Ship(ctx context.Context) (int, error) {
	names, err := s.src.Segments()
	if err != nil {
		s.failed(err)
		return 0, err
	}
	done := 0
	for _, name := range names[:min(len(names), MaxSegmentsPerRound)] {
		if err := s.segment(ctx, name); err != nil {
			if ctx.Err() == nil {
				s.failed(err)
			}
			return done, err
		}
		done++
	}
	s.mu.Lock()
	s.st.State, s.st.LastError, s.st.ConsecutiveErr = "ok", "", 0
	s.mu.Unlock()
	return done, nil
}

func (s *Shipper) segment(ctx context.Context, name string) error {
	entries, unreadable, err := s.src.Read(name)
	if err != nil {
		return err
	}
	var events, skipped, refused uint64
	for _, batch := range Batches(entries) {
		res, err := s.sink.TraceEvents(ctx, batch)
		switch {
		case errors.Is(err, controlplane.ErrTraceRefused):
			refused += uint64(len(batch))
			s.log.Error("trace events refused by the control plane; dropped", "segment", name, "events", len(batch), "error", err.Error())
		case err != nil:
			return err
		default:
			events += uint64(res.Accepted)
			skipped += uint64(res.Skipped)
		}
	}
	if err := s.src.Remove(name); err != nil {
		return err
	}
	s.mu.Lock()
	s.st.Segments++
	s.st.Events += events
	s.st.Skipped += skipped
	s.st.Refused += refused
	s.st.Unreadable += uint64(unreadable)
	s.st.LastShippedAt = s.now().UTC()
	s.mu.Unlock()
	if skipped > 0 || unreadable > 0 {
		s.log.Warn("trace segment shipped with events left out", "segment", name, "events", events, "skipped", skipped, "unreadable", unreadable)
	}
	return nil
}

func (s *Shipper) failed(err error) {
	s.mu.Lock()
	s.st.State, s.st.LastError = "failing", err.Error()
	s.st.ConsecutiveErr++
	n := s.st.ConsecutiveErr
	s.mu.Unlock()
	if n == 1 || n%10 == 0 {
		s.log.Warn("trace events not shipped; tried again later", "error", err.Error(), "consecutive_errors", n)
	}
}

// Batches splits entries in order into batches of at most controlplane.MaxTraceEvents events and BatchBytes
// encoded bytes. One entry of the journal is at most trace.MaxEventBytes, so each fits.
func Batches(entries []trace.Entry) [][]trace.Entry {
	var out [][]trace.Entry
	start, size := 0, 0
	for i, e := range entries {
		n := encodedSize(e) + 1 // and its comma
		if i > start && (i-start >= controlplane.MaxTraceEvents || size+n > BatchBytes) {
			out = append(out, entries[start:i])
			start, size = i, 0
		}
		size += n
	}
	if start < len(entries) {
		out = append(out, entries[start:])
	}
	return out
}

func encodedSize(e trace.Entry) int {
	b, err := json.Marshal(e)
	if err != nil {
		return BatchBytes // alone in its batch; the post will say what is wrong with it
	}
	return len(b)
}
