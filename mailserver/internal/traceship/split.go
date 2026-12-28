// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package traceship

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Finding the one bad event (#2358). A batch the control plane fails on (controlplane.ErrTraceFailed) leaves its
// segment waiting while the later ones go on. After SplitAfter rounds the batch is halved, and each failing half
// again, until the events that fail alone are found. Such an event is set aside only when the control plane takes
// others: after the event failed, a batch accepted before is posted again and accepted, and the event then fails once
// more. When everything fails the control plane is what is wrong, and nothing is set aside.
const (
	// SplitAfter is how many rounds a segment fails before its batches are split.
	SplitAfter = 3
	// MaxBlind is how many posts in a row may fail in a split before the control plane is checked with an accepted
	// batch; without one the split stops. It is over twice the halvings of a full batch.
	MaxBlind = 24
	// SplitTime bounds the splitting in one round; the next goes on where it stopped.
	SplitTime = time.Minute
)

// The first two are ErrTraceFailed: the segment waits.
var (
	errBlind   = fmt.Errorf("%w: it accepts nothing", controlplane.ErrTraceFailed)
	errNoTime  = fmt.Errorf("%w: still looking for the event it fails on", controlplane.ErrTraceFailed)
	errNoProof = errors.New("traceship: nothing was accepted yet")
)

type eventKey struct {
	id  string
	seq uint32
}

func keyOf(e trace.Entry) eventKey { return eventKey{e.TraceID, e.Seq} }

// pending is what is known of a segment that is not in yet.
type pending struct {
	tries, splits int
	done          map[eventKey]bool // in, refused or set aside
	since         time.Time         // its first event that still waits
	proof         []trace.Entry     // the smallest of its batches that went in, in whatever round
	// counted into the status once the segment is through
	events, skipped, refused uint64
}

func (p *pending) left(entries []trace.Entry) []trace.Entry {
	if len(p.done) == 0 {
		return entries
	}
	return slices.DeleteFunc(slices.Clone(entries), func(e trace.Entry) bool { return p.done[keyOf(e)] })
}

// round is one Ship.
type round struct {
	proof    []trace.Entry // the smallest batch the control plane accepted
	went     bool          // it accepted one this round
	fails    int           // posts that failed in a row, in a split
	deadline time.Time     // the splitting's
}

// post sends one batch and notes in p what became of it. A batch refused as a whole is dropped, counted and logged.
func (s *Shipper) post(ctx context.Context, r *round, p *pending, name string, batch []trace.Entry) error {
	res, err := s.sink.TraceEvents(ctx, batch)
	switch {
	case errors.Is(err, controlplane.ErrTraceRefused):
		p.refused += uint64(len(batch))
		s.log.Error("trace events refused by the control plane; dropped", "segment", name, "events", len(batch), "error", err.Error())
	case err != nil:
		return err
	default:
		p.events += uint64(res.Accepted)
		p.skipped += uint64(res.Skipped)
		if res.Accepted > 0 {
			r.went = true
			r.proof = smaller(r.proof, batch)
			p.proof = smaller(p.proof, batch)
		}
	}
	for _, e := range batch {
		p.done[keyOf(e)] = true
	}
	return nil
}

func smaller(a, b []trace.Entry) []trace.Entry {
	if a == nil || len(b) < len(a) {
		return b
	}
	return a
}

// check posts an accepted batch again, which adds nothing, to see that the control plane still takes events.
func (s *Shipper) check(ctx context.Context, r *round) error {
	if r.proof == nil {
		return errNoProof
	}
	_, err := s.sink.TraceEvents(ctx, r.proof)
	if errors.Is(err, controlplane.ErrTraceFailed) {
		return errBlind
	}
	return err
}

// split finds the events of a waiting segment that fail alone and sets them aside; the rest goes in.
func (s *Shipper) split(ctx context.Context, r *round, name string) error {
	entries, unreadable, err := s.src.Read(name)
	if err != nil {
		return err
	}
	p := s.pending[name]
	p.splits++
	r.fails = 0
	if r.proof == nil {
		r.proof = p.proof // from an earlier round, when only the bad events are left; check asks again whether it goes in
	}
	var suspects []trace.Entry
	for _, batch := range Batches(p.left(entries)) {
		if err := s.halve(ctx, r, p, name, batch, &suspects); err != nil {
			return err
		}
	}
	for _, e := range suspects { // found before anything was accepted
		if err := s.judge(ctx, r, p, name, e); err != nil {
			return err
		}
	}
	return s.finish(name, p, unreadable)
}

// halve takes a batch that failed as a whole.
func (s *Shipper) halve(ctx context.Context, r *round, p *pending, name string, batch []trace.Entry, suspects *[]trace.Entry) error {
	if len(batch) == 1 {
		if r.proof == nil {
			*suspects = append(*suspects, batch[0])
			return nil
		}
		return s.judge(ctx, r, p, name, batch[0])
	}
	for _, half := range [][]trace.Entry{batch[:len(batch)/2], batch[len(batch)/2:]} {
		if !s.now().Before(r.deadline) {
			return errNoTime
		}
		err := s.post(ctx, r, p, name, half)
		if err == nil {
			r.fails = 0
			continue
		}
		if !errors.Is(err, controlplane.ErrTraceFailed) {
			return err
		}
		if r.fails++; r.fails >= MaxBlind {
			if err := s.check(ctx, r); errors.Is(err, errNoProof) {
				return errBlind
			} else if err != nil {
				return err
			}
			r.fails = 0
		}
		if err := s.halve(ctx, r, p, name, half, suspects); err != nil {
			return err
		}
	}
	return nil
}

// judge sets aside an event that failed alone, when the control plane takes another batch and fails on this event
// again.
func (s *Shipper) judge(ctx context.Context, r *round, p *pending, name string, e trace.Entry) error {
	if !s.now().Before(r.deadline) {
		return errNoTime
	}
	if err := s.check(ctx, r); errors.Is(err, errNoProof) {
		return errBlind
	} else if err != nil {
		return err
	}
	err := s.post(ctx, r, p, name, []trace.Entry{e})
	if err == nil || !errors.Is(err, controlplane.ErrTraceFailed) {
		return err
	}
	if err := s.src.SetAside(e); err != nil {
		return err
	}
	p.done[keyOf(e)] = true
	r.fails = 0
	s.mu.Lock()
	s.st.SetAside++
	s.mu.Unlock()
	// which event it is, never what it holds
	s.log.Error("a trace event the control plane fails on is set aside", "segment", name, "trace_id", e.TraceID, "seq", e.Seq, "event", e.Name, "error", err.Error())
	return nil
}
