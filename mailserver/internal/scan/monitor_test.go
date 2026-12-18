// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package scan

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

// fickle is a scanner that is there or not, and names its engine only after a status question, as clamd's client does.
type fickle struct {
	mu     sync.Mutex
	up     bool
	st     Status
	engine string
	asked  int
}

func (*fickle) Name() string { return "fickle" }

func (f *fickle) Scan(context.Context, Message) Verdict {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.up {
		return Unscannable(ReasonUnavailable)
	}
	return Verdict{Result: Clean, Engine: f.engine}
}

func (f *fickle) Status(context.Context) Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if !f.up {
		return Status{}
	}
	f.engine = f.st.Engine
	st := f.st
	st.Reachable = true
	return st
}

func (f *fickle) set(up bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.up = up
}

func (f *fickle) questions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func TestTheMonitorReportsTheScannersState(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	f := &fickle{up: true, st: Status{Engine: "clamav 1.5.5", Signatures: "28196", SignaturesDate: now.Add(-time.Hour)}}
	m := Watch(f)
	m.now = func() time.Time { return now }
	ctx := context.Background()

	if r := m.Report(); r.State != "unknown" || r.Scanner != "fickle" || len(r.Warnings) != 0 || r.CheckedAt != "" {
		t.Fatalf("%+v", r)
	}
	m.Check(ctx)
	if r := m.Report(); r.State != "ok" || r.Engine != "clamav 1.5.5" || r.Signatures != "28196" || r.SignaturesAgeSeconds != 3600 || len(r.Warnings) != 0 {
		t.Fatalf("%+v", r)
	}
	now = now.Add(48 * time.Hour)
	m.Check(ctx)
	if r := m.Report(); r.State != "ok" || !slices.Equal(r.Warnings, []string{WarnStale}) {
		t.Fatalf("%+v", r)
	}

	// Away: no warning for 5 minutes, then one, counted from the first question without an answer.
	f.set(false)
	m.Check(ctx)
	if r := m.Report(); r.State != "unreachable" || r.Engine != "" || len(r.Warnings) != 0 {
		t.Fatalf("%+v", r)
	}
	now = now.Add(4 * time.Minute)
	m.Check(ctx)
	if r := m.Report(); r.UnreachableSeconds != 240 || len(r.Warnings) != 0 {
		t.Fatalf("%+v", r)
	}
	now = now.Add(2 * time.Minute)
	if r := m.Report(); r.UnreachableSeconds != 360 || !slices.Equal(r.Warnings, []string{WarnUnreachable}) {
		t.Fatalf("%+v", r)
	}
	f.set(true)
	f.st.SignaturesDate = time.Time{}
	m.Check(ctx)
	if r := m.Report(); r.State != "ok" || r.SignaturesDate != "" || len(r.Warnings) != 0 || r.UnreachableSeconds != 0 {
		t.Fatalf("%+v", r)
	}
}

// A scan that finds the scanner there before any question names the engine; one that does not find it any more has
// the state asked again at once, not after 5 minutes.
func TestAScanUpdatesTheMonitorsState(t *testing.T) {
	f := &fickle{up: true, st: Status{Engine: "clamav 1.5.5"}}
	m := Watch(f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if v := m.Scan(ctx, Message{}); v.Result != Clean || v.Engine != "clamav 1.5.5" {
		t.Fatalf("%+v", v)
	}
	if v := m.Scan(ctx, Message{}); v.Engine != "clamav 1.5.5" || f.questions() != 1 {
		t.Fatalf("%+v, asked %d times", v, f.questions())
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		m.Run(ctx)
	}()
	eventually(t, func() bool { return f.questions() == 2 })
	f.set(false)
	if v := m.Scan(ctx, Message{}); v.Reason != ReasonUnavailable {
		t.Fatalf("%+v", v)
	}
	eventually(t, func() bool { return m.Report().State == "unreachable" })
	cancel()
	<-done
}

// A caller that went away says nothing about the scanner.
func TestACancelledQuestionKeepsTheState(t *testing.T) {
	f := &fickle{up: true, st: Status{Engine: "clamav 1.5.5"}}
	m := Watch(f)
	m.Check(context.Background())
	f.set(false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.Check(ctx)
	if r := m.Report(); r.State != "ok" {
		t.Fatalf("%+v", r)
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("waited 5 seconds")
}
