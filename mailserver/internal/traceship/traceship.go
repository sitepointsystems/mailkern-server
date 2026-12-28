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
// stops the trace. Nor does one it fails on: the later segments go on, and the event that is the cause is found and
// set aside (split.go).
package traceship

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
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
	// MaxFailedWait is the longest wait while the control plane answers but fails on what it is sent: new events may
	// be fine, and must not wait long for that to show.
	MaxFailedWait = 30 * time.Second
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
	SetAside(e trace.Entry) error
}

// Sink is the control plane's side.
type Sink interface {
	TraceEvents(ctx context.Context, entries []trace.Entry) (controlplane.TraceResult, error)
}

// Why events are late, for the control plane's page, which has words for each.
const (
	LateAway    = "control_plane_away"    // not reached, or its answer is not the contract's
	LateDenied  = "control_plane_denied"  // it does not accept the service token
	LateFailing = "control_plane_failing" // it fails on what it is sent
	LateJournal = "journal"               // the journal on the mail server cannot be read or written
)

// Status is the shipper's state for /healthz.
type Status struct {
	State          string    `json:"state"` // "ok", or "failing" while events wait that should have gone
	Segments       uint64    `json:"segments"`
	Events         uint64    `json:"events"`
	Skipped        uint64    `json:"skipped"`         // events the control plane kept out as not valid
	Refused        uint64    `json:"refused"`         // events in batches the control plane refused as a whole
	SetAside       uint64    `json:"set_aside"`       // events the control plane fails on, kept apart
	Unreadable     uint64    `json:"unreadable"`      // lines of a segment that were not an event
	LastShippedAt  time.Time `json:"last_shipped_at"` // zero until a segment went
	LastError      string    `json:"last_error,omitempty"`
	ConsecutiveErr int       `json:"consecutive_errors"`
	// While failing: the time of the oldest event known to wait (of the first failure when none is known), and why.
	LateSince  *time.Time `json:"late_since,omitempty"`
	LateReason string     `json:"late_reason,omitempty"`
}

// Shipper moves the journal's segments to the control plane.
type Shipper struct {
	src  Source
	sink Sink
	log  *slog.Logger
	now  func() time.Time

	// Ship's own: the segments that are not in, and the wait before the next round
	pending map[string]*pending
	wait    time.Duration

	mu sync.Mutex
	st Status
}

// New makes the shipper.
func New(src Source, sink Sink, log *slog.Logger) (*Shipper, error) {
	if src == nil || sink == nil || log == nil {
		return nil, errors.New("traceship: the journal, the control plane and the log are required")
	}
	return &Shipper{src: src, sink: sink, log: log, now: time.Now, pending: map[string]*pending{}, wait: Interval, st: Status{State: "ok"}}, nil
}

// Status reports the counters.
func (s *Shipper) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// Run ships until ctx ends; a round in which nothing could go makes the next wait longer.
func (s *Shipper) Run(ctx context.Context) {
	for {
		_, _ = s.Ship(ctx)
		t := time.NewTimer(s.wait)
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

// Ship does one round: it returns how many segments went. It stops at the first segment it cannot post because the
// control plane is away, or cannot remove. One the control plane fails on waits and the next ones go on: the control
// plane orders events by their own times and numbers, not by when they came.
func (s *Shipper) Ship(ctx context.Context) (int, error) {
	s.wait = Interval
	names, err := s.src.Segments()
	if err != nil {
		return 0, s.failed(ctx, err, false)
	}
	for name := range s.pending {
		if !slices.Contains(names, name) {
			delete(s.pending, name)
		}
	}
	r := &round{}
	done := 0
	var waiting []string
	var failure error
	for _, name := range names[:min(len(names), MaxSegmentsPerRound)] {
		err := s.segment(ctx, r, name)
		switch {
		case err == nil:
			done++
		case errors.Is(err, controlplane.ErrTraceFailed):
			failure = err
			waiting = append(waiting, name)
		default:
			return done, s.failed(ctx, err, false)
		}
	}
	// The least split first, so one segment that cannot be settled yet does not keep the others from their turn.
	split := slices.DeleteFunc(slices.Clone(waiting), func(n string) bool { return s.pending[n].tries < SplitAfter })
	slices.SortStableFunc(split, func(a, b string) int { return s.pending[a].splits - s.pending[b].splits })
	r.deadline = s.now().Add(SplitTime)
	left := len(waiting)
	for _, name := range split {
		err := s.split(ctx, r, name)
		if err == nil {
			done++
			left--
			continue
		}
		if !errors.Is(err, controlplane.ErrTraceFailed) {
			return done, s.failed(ctx, err, false)
		}
		failure = err
		break // the control plane accepts nothing, or the time is up
	}
	if left > 0 {
		return done, s.failed(ctx, failure, r.went)
	}
	s.mu.Lock()
	s.st.State, s.st.LastError, s.st.ConsecutiveErr, s.st.LateSince, s.st.LateReason = "ok", "", 0, nil, ""
	s.mu.Unlock()
	return done, nil
}

// segment posts what is left of one segment, and removes it once all of it is in.
func (s *Shipper) segment(ctx context.Context, r *round, name string) error {
	p := s.pending[name]
	if p == nil {
		p = &pending{done: map[eventKey]bool{}}
		s.pending[name] = p
	}
	entries, unreadable, err := s.src.Read(name)
	if err != nil {
		return err
	}
	left := p.left(entries)
	if len(left) > 0 {
		p.since = left[0].At
	}
	var failure error
	for _, batch := range Batches(left) {
		err := s.post(ctx, r, p, name, batch)
		if errors.Is(err, controlplane.ErrTraceFailed) {
			failure = err // the segment's other batches go on
		} else if err != nil {
			return err
		}
	}
	if failure != nil {
		p.tries++
		return failure
	}
	return s.finish(name, p, unreadable)
}

// finish removes a segment whose events are all in, refused or set aside, and counts it.
func (s *Shipper) finish(name string, p *pending, unreadable int) error {
	delete(s.pending, name) // a removal that fails posts it all again, which adds nothing
	if err := s.src.Remove(name); err != nil {
		return err
	}
	s.mu.Lock()
	s.st.Segments++
	s.st.Events += p.events
	s.st.Skipped += p.skipped
	s.st.Refused += p.refused
	s.st.Unreadable += uint64(unreadable)
	s.st.LastShippedAt = s.now().UTC()
	s.mu.Unlock()
	if p.skipped > 0 || unreadable > 0 {
		s.log.Warn("trace segment shipped with events left out", "segment", name, "events", p.events, "skipped", p.skipped, "unreadable", unreadable)
	}
	return nil
}

// failed notes a round that left events waiting and sets the wait before the next: the usual one when others went in.
func (s *Shipper) failed(ctx context.Context, err error, othersWent bool) error {
	if ctx.Err() != nil {
		return err
	}
	reason := LateJournal
	switch {
	case errors.Is(err, controlplane.ErrTraceFailed):
		reason = LateFailing
	case errors.Is(err, controlplane.ErrTraceDenied):
		reason = LateDenied
	case errors.Is(err, controlplane.ErrUnavailable):
		reason = LateAway
	}
	var since time.Time
	for _, p := range s.pending {
		if !p.since.IsZero() && (since.IsZero() || p.since.Before(since)) {
			since = p.since
		}
	}
	s.mu.Lock()
	s.st.State, s.st.LastError, s.st.LateReason = "failing", err.Error(), reason
	s.st.ConsecutiveErr++
	n := s.st.ConsecutiveErr
	if !since.IsZero() {
		since = since.UTC()
		s.st.LateSince = &since
	} else if s.st.LateSince == nil {
		now := s.now().UTC()
		s.st.LateSince = &now
	}
	s.mu.Unlock()
	switch {
	case othersWent:
		s.wait = Interval
	case reason == LateFailing:
		s.wait = min(Delay(n), MaxFailedWait)
	default:
		s.wait = Delay(n)
	}
	if n == 1 || n%10 == 0 {
		s.log.Warn("trace events not shipped; tried again later", "error", err.Error(), "consecutive_errors", n)
	}
	return err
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
