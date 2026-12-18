// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package scan

import (
	"context"
	"sync"
	"time"
)

// The monitor's times (docs/VIRUS-SCANNING.md, section 5).
const (
	StatusEvery     = 5 * time.Minute  // between two status questions while the scanner answers
	StatusRetry     = 30 * time.Second // between two while it does not, so its return is seen soon
	StatusTimeout   = 10 * time.Second // one status question
	UnreachableWarn = 5 * time.Minute  // away for longer than this is a warning
	StaleAfter      = 48 * time.Hour   // signatures older than this are a warning
)

// The warnings of a Report. Neither makes mk-mail unhealthy: taking it out of service would stop all mail.
const (
	WarnUnreachable = "scan_unreachable"
	WarnStale       = "scan_signatures_stale"
)

// Monitor is a scanner whose state is known: it asks the scanner's Status at start and every StatusEvery, for the
// health answer, and so that the engine and signatures are in the verdicts. It is a Scanner itself.
type Monitor struct {
	Scanner
	now  func() time.Time
	wake chan struct{}

	mu        sync.Mutex
	last      Status
	awaySince time.Time // the first question without an answer since the last one with; zero while reachable
}

// Watch makes the monitor of s. Its Run asks; without it Report says "unknown" until a scan finds the scanner there.
func Watch(s Scanner) *Monitor {
	return &Monitor{Scanner: s, now: time.Now, wake: make(chan struct{}, 1)}
}

// Run asks the scanner's status until ctx ends.
func (m *Monitor) Run(ctx context.Context) {
	for {
		pause := StatusEvery
		if !m.Check(ctx).Reachable {
			pause = StatusRetry
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-m.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// Check asks the status now and keeps it.
func (m *Monitor) Check(ctx context.Context) Status {
	ask, cancel := context.WithTimeout(ctx, StatusTimeout)
	defer cancel()
	st := m.Scanner.Status(ask)
	st.CheckedAt = m.now()
	if ctx.Err() != nil && !st.Reachable {
		return st // the caller went away: that says nothing about the scanner
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case st.Reachable:
		m.awaySince = time.Time{}
	case m.awaySince.IsZero():
		m.awaySince = st.CheckedAt
	}
	m.last = st
	return st
}

// Scan is the scanner's Scan. When a scan shows that the kept state is out of date (the scanner answers again, or
// cannot be connected to any more), the status is asked: at once when it answers, so the verdict names the engine.
func (m *Monitor) Scan(ctx context.Context, msg Message) Verdict {
	v := m.Scanner.Scan(ctx, msg)
	m.mu.Lock()
	reachable := m.last.Reachable
	m.mu.Unlock()
	switch {
	case v.Result != Unscanned && !reachable:
		if st := m.Check(ctx); st.Reachable && v.Engine == "" {
			v.Engine, v.Signatures = st.Engine, st.Signatures
		}
	case v.Result == Unscanned && v.Reason == ReasonUnavailable && reachable:
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}
	return v
}

// Report is the scanner's part of /healthz.
type Report struct {
	Scanner    string `json:"scanner"`
	State      string `json:"state"` // "ok", "unreachable", or "unknown" before the first question
	Engine     string `json:"engine,omitempty"`
	Signatures string `json:"signatures,omitempty"`
	// SignaturesDate and SignaturesAgeSeconds are absent when the scanner names no date.
	SignaturesDate       string   `json:"signatures_date,omitempty"`
	SignaturesAgeSeconds int64    `json:"signatures_age_seconds,omitempty"`
	CheckedAt            string   `json:"checked_at,omitempty"`
	UnreachableSeconds   int64    `json:"unreachable_seconds,omitempty"`
	Warnings             []string `json:"warnings"`
}

// Report says the state as last asked. While the scanner is away it has no engine or signatures.
func (m *Monitor) Report() Report {
	m.mu.Lock()
	st, since := m.last, m.awaySince
	m.mu.Unlock()
	now := m.now()
	r := Report{Scanner: m.Name(), State: "unknown", Warnings: []string{}}
	if st.CheckedAt.IsZero() {
		return r
	}
	r.CheckedAt = st.CheckedAt.UTC().Format(time.RFC3339)
	if !st.Reachable {
		r.State = "unreachable"
		away := now.Sub(since)
		r.UnreachableSeconds = int64(away / time.Second)
		if away > UnreachableWarn {
			r.Warnings = append(r.Warnings, WarnUnreachable)
		}
		return r
	}
	r.State, r.Engine, r.Signatures = "ok", st.Engine, st.Signatures
	if !st.SignaturesDate.IsZero() {
		r.SignaturesDate = st.SignaturesDate.UTC().Format(time.RFC3339)
		age := now.Sub(st.SignaturesDate)
		r.SignaturesAgeSeconds = max(0, int64(age/time.Second))
		if age > StaleAfter {
			r.Warnings = append(r.Warnings, WarnStale)
		}
	}
	return r
}
