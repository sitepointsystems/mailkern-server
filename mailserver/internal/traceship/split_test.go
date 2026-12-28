// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package traceship

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

var errFailed = fmt.Errorf("%w: %w: status 500", controlplane.ErrUnavailable, controlplane.ErrTraceFailed)

// failSink is a control plane that fails on every batch holding a bad event, and keeps the others' once each.
type failSink struct {
	bad   map[eventKey]bool
	kept  map[eventKey]bool
	calls int
	// before each call, when set: an error is the answer
	answer func(call int, entries []trace.Entry) error
}

func (f *failSink) TraceEvents(_ context.Context, entries []trace.Entry) (controlplane.TraceResult, error) {
	f.calls++
	if f.answer != nil {
		if err := f.answer(f.calls, entries); err != nil {
			return controlplane.TraceResult{}, err
		}
	}
	for _, e := range entries {
		if f.bad[keyOf(e)] {
			return controlplane.TraceResult{}, errFailed
		}
	}
	if f.kept == nil {
		f.kept = map[eventKey]bool{}
	}
	for _, e := range entries {
		f.kept[keyOf(e)] = true
	}
	return controlplane.TraceResult{Accepted: len(entries)}, nil
}

const (
	seg1 = "00000000000000000001.jsonl"
	seg2 = "00000000000000000002.jsonl"
)

func ship(s *Shipper, rounds int) {
	for range rounds {
		_, _ = s.Ship(ctx)
	}
}

// The bad event is found and set aside; every other event of its batch goes in, and the log names it without content.
func TestTheOneBadEventIsSetAsideAndTheRestGoesOn(t *testing.T) {
	for _, seq := range []uint32{1, 250, 251, controlplane.MaxTraceEvents, controlplane.MaxTraceEvents + 3} {
		all := entries(conn+".1", controlplane.MaxTraceEvents+10, 10)
		for i := range all {
			all[i].Address = "marker@example.com"
		}
		bad := all[seq-1]
		src := &memSource{segs: map[string][]trace.Entry{seg1: all}}
		sink := &failSink{bad: map[eventKey]bool{keyOf(bad): true}}
		s, logs := newShipper(t, src, sink)
		ship(s, SplitAfter-1)
		if len(src.aside) != 0 || len(src.removed) != 0 || s.Status().State != "failing" {
			t.Fatalf("seq %d: split too early: %+v", seq, s.Status())
		}
		if n, err := s.Ship(ctx); err != nil || n != 1 {
			t.Fatalf("seq %d: %d %v", seq, n, err)
		}
		if len(src.aside) != 1 || keyOf(src.aside[0]) != keyOf(bad) || len(sink.kept) != len(all)-1 || len(src.removed) != 1 {
			t.Fatalf("seq %d: aside %d, kept %d, removed %v", seq, len(src.aside), len(sink.kept), src.removed)
		}
		st := s.Status()
		if st.State != "ok" || st.SetAside != 1 || st.Events != uint64(len(all)-1) || st.Refused != 0 || st.LateSince != nil || st.LateReason != "" {
			t.Fatalf("seq %d: %+v", seq, st)
		}
		if out := logs.String(); !strings.Contains(out, "set aside") || !strings.Contains(out, fmt.Sprintf(`"seq":%d,`, seq)) ||
			strings.Contains(out, "marker@") || strings.Contains(out, "aaaaaaaaaa") {
			t.Fatalf("seq %d: %s", seq, out)
		}
	}
}

// A segment the control plane fails on holds up no other, also before it is split, and the wait stays short.
func TestTheNextSegmentsDoNotWaitForABadOne(t *testing.T) {
	bad := entries(conn+".1", 1, 10)
	src := &memSource{segs: map[string][]trace.Entry{seg1: bad, seg2: entries(conn+".2", 5, 10)}}
	sink := &failSink{bad: map[eventKey]bool{keyOf(bad[0]): true}}
	s, _ := newShipper(t, src, sink)
	if n, err := s.Ship(ctx); err == nil || n != 1 || !slices.Equal(src.removed, []string{seg2}) || s.wait != Interval {
		t.Fatalf("%d %v %v %v", n, err, src.removed, s.wait)
	}
	st := s.Status()
	if st.State != "failing" || st.LateReason != LateFailing || st.LateSince == nil || !st.LateSince.Equal(bad[0].At) {
		t.Fatalf("%+v", st)
	}
	// Alone, it could be the control plane that fails: it waits, however long, but never over MaxFailedWait.
	ship(s, 20)
	if len(src.aside) != 0 || s.wait != MaxFailedWait {
		t.Fatalf("%d set aside, wait %v", len(src.aside), s.wait)
	}
	// Once others go in, it is known.
	src.segs["00000000000000000003.jsonl"] = entries(conn+".3", 2, 10)
	if n, err := s.Ship(ctx); err != nil || n != 2 || len(src.aside) != 1 {
		t.Fatalf("%d %v %d", n, err, len(src.aside))
	}
}

// Several bad events, next to each other and apart, all in one segment.
func TestSeveralBadEvents(t *testing.T) {
	all := entries(conn+".1", 300, 10)
	sink := &failSink{bad: map[eventKey]bool{}}
	for i := range 60 {
		sink.bad[keyOf(all[i])] = true
	}
	sink.bad[keyOf(all[299])] = true
	src := &memSource{segs: map[string][]trace.Entry{seg1: all, seg2: entries(conn+".2", 1, 10)}}
	s, _ := newShipper(t, src, sink)
	ship(s, SplitAfter-1)
	src.segs["00000000000000000003.jsonl"] = entries(conn+".3", 1, 10) // so that the control plane takes something this round
	if _, err := s.Ship(ctx); err != nil {
		t.Fatal(err)
	}
	if len(src.aside) != 61 || len(sink.kept) != 300-61+2 || len(src.segs) != 0 {
		t.Fatalf("aside %d, kept %d", len(src.aside), len(sink.kept))
	}
}

// While the control plane fails on everything, or is away, or denies the token, nothing is set aside or removed.
func TestNothingIsSetAsideWhileTheControlPlaneIsAway(t *testing.T) {
	for reason, answer := range map[string]error{
		LateFailing: errFailed,
		LateAway:    fmt.Errorf("%w: status 503", controlplane.ErrUnavailable),
		LateDenied:  fmt.Errorf("%w: %w: status 401", controlplane.ErrUnavailable, controlplane.ErrTraceDenied),
	} {
		src := &memSource{segs: map[string][]trace.Entry{seg1: entries(conn+".1", 400, 10), seg2: entries(conn+".2", 1, 10)}}
		sink := &failSink{answer: func(int, []trace.Entry) error { return answer }}
		s, _ := newShipper(t, src, sink)
		ship(s, 10)
		if st := s.Status(); len(src.aside) != 0 || len(src.removed) != 0 || st.State != "failing" || st.LateReason != reason || st.LateSince == nil {
			t.Fatalf("%s: aside %d, removed %v, %+v", reason, len(src.aside), src.removed, st)
		}
		if limit := 10 * (2 + MaxBlind); sink.calls > limit {
			t.Fatalf("%s: %d calls in 10 rounds, more than %d", reason, sink.calls, limit)
		}
		sink.answer = nil // back: everything goes in
		if n, err := s.Ship(ctx); err != nil || n != 2 || len(sink.kept) != 401 {
			t.Fatalf("%s: %d %v %d", reason, n, err, len(sink.kept))
		}
	}
}

// The control plane goes away in the middle of a split: at whatever call that is, no good event is set aside, and all
// of them are in once it is back.
func TestTheControlPlaneGoesAwayDuringASplit(t *testing.T) {
	for _, answer := range []error{errFailed, fmt.Errorf("%w: refused", controlplane.ErrUnavailable)} {
		for from := 1; from <= 40; from++ {
			all := entries(conn+".1", 64, 10)
			src := &memSource{segs: map[string][]trace.Entry{seg1: all}}
			sink := &failSink{bad: map[eventKey]bool{keyOf(all[20]): true}}
			sink.answer = func(call int, _ []trace.Entry) error {
				if call >= from {
					return answer
				}
				return nil
			}
			s, _ := newShipper(t, src, sink)
			ship(s, SplitAfter+5)
			for _, e := range src.aside {
				if keyOf(e) != keyOf(all[20]) {
					t.Fatalf("from call %d: seq %d set aside", from, e.Seq)
				}
			}
			sink.answer = nil
			ship(s, SplitAfter+1)
			if len(sink.kept) != 63 || len(src.aside) != 1 || len(src.segs) != 0 {
				t.Fatalf("from call %d: kept %d, aside %d, left %d", from, len(sink.kept), len(src.aside), len(src.segs))
			}
		}
	}
}

// An event that failed alone but then goes in was not bad.
func TestAFailureThatPassesSetsNothingAside(t *testing.T) {
	all := entries(conn+".1", 8, 10)
	src := &memSource{segs: map[string][]trace.Entry{seg1: all}}
	alone := 0
	sink := &failSink{}
	sink.answer = func(_ int, batch []trace.Entry) error {
		if !slices.ContainsFunc(batch, func(e trace.Entry) bool { return e.Seq == 5 }) {
			return nil
		}
		if len(batch) == 1 {
			if alone++; alone > 1 {
				return nil
			}
		}
		return errFailed
	}
	s, _ := newShipper(t, src, sink)
	ship(s, SplitAfter)
	if len(src.aside) != 0 || len(sink.kept) != 8 || s.Status().State != "ok" {
		t.Fatalf("aside %d, kept %d, %+v", len(src.aside), len(sink.kept), s.Status())
	}
}

// RUN-2: one round's splitting ends when its time is up, and the next goes on where it stopped.
func TestASplitIsBoundedInTime(t *testing.T) {
	all := entries(conn+".1", 100, 10)
	sink := &failSink{bad: map[eventKey]bool{}}
	for i := 0; i < 100; i += 2 {
		sink.bad[keyOf(all[i])] = true
	}
	src := &memSource{segs: map[string][]trace.Entry{seg1: all}}
	s, _ := newShipper(t, src, sink)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	sink.answer = func(int, []trace.Entry) error { now = now.Add(3 * time.Second); return nil } // each takes the client's whole time
	ship(s, SplitAfter-1)
	rounds := 0
	for ; len(src.segs) > 0 && rounds < 100; rounds++ {
		start := now
		ship(s, 1)
		if spent := now.Sub(start); spent > SplitTime+15*time.Second {
			t.Fatalf("round %d took %v", rounds, spent)
		}
	}
	if rounds < 2 || len(src.segs) != 0 || len(src.aside) != 50 || len(sink.kept) != 50 {
		t.Fatalf("%d rounds, aside %d, kept %d", rounds, len(src.aside), len(sink.kept))
	}
}

// When the event cannot be written to its place it is not lost: the segment waits, and says it is the journal.
func TestAnEventThatCannotBeSetAsideWaits(t *testing.T) {
	all := entries(conn+".1", 4, 10)
	src := &memSource{segs: map[string][]trace.Entry{seg1: all}, asideErr: errors.New("disk full")}
	sink := &failSink{bad: map[eventKey]bool{keyOf(all[1]): true}}
	s, _ := newShipper(t, src, sink)
	ship(s, SplitAfter+2)
	if st := s.Status(); len(src.segs) != 1 || st.LateReason != LateJournal || st.SetAside != 0 {
		t.Fatalf("%d %+v", len(src.segs), st)
	}
	src.asideErr = nil
	ship(s, 1)
	if len(src.segs) != 0 || len(src.aside) != 1 || len(sink.kept) != 3 {
		t.Fatalf("%d %d %d", len(src.segs), len(src.aside), len(sink.kept))
	}
}
