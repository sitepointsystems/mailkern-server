// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package scan

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// funcScanner is a scanner made of a function, for Limit's tests.
type funcScanner struct {
	scan  func(ctx context.Context, m Message) Verdict
	calls atomic.Int32
}

func (*funcScanner) Name() string { return "func" }

func (f *funcScanner) Scan(ctx context.Context, m Message) Verdict {
	f.calls.Add(1)
	return f.scan(ctx, m)
}

func (*funcScanner) Status(context.Context) Status {
	return Status{Reachable: true, Engine: "test\r\nX: y", Signatures: "1"}
}

func msg(s string) Message { return Message{R: strings.NewReader(s), Size: int64(len(s))} }

func TestLimitRefusesTooLargeWithoutCallingTheScanner(t *testing.T) {
	f := &funcScanner{scan: func(context.Context, Message) Verdict { return Verdict{Result: Clean} }}
	s := Limit(f, Limits{MaxBytes: 4})
	if v := s.Scan(context.Background(), msg("hello")); v.Result != Unscanned || v.Reason != ReasonTooLarge {
		t.Fatalf("verdict %+v", v)
	}
	if v := s.Scan(context.Background(), msg("hell")); v.Result != Clean {
		t.Fatalf("at the limit: %+v", v)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("%d calls, want 1", f.calls.Load())
	}
	for _, m := range []Message{{Size: 3}, {R: strings.NewReader(""), Size: -1}} {
		if v := s.Scan(context.Background(), m); v.Reason != ReasonError {
			t.Fatalf("%+v: verdict %+v, want error", m, v)
		}
	}
	if f.calls.Load() != 1 {
		t.Fatal("a message with no reader or a negative size reached the scanner")
	}
}

func TestLimitTimesOutAScannerThatDoesNotReturn(t *testing.T) {
	release := make(chan struct{})
	f := &funcScanner{scan: func(context.Context, Message) Verdict { <-release; return Verdict{Result: Clean} }}
	s := Limit(f, Limits{Timeout: 100 * time.Millisecond, Concurrency: 1})
	start := time.Now()
	v := s.Scan(context.Background(), msg("x"))
	if v.Result != Unscanned || v.Reason != ReasonTimeout {
		t.Fatalf("verdict %+v, want timeout", v)
	}
	if v.Took < 100*time.Millisecond || time.Since(start) > 2*time.Second {
		t.Fatalf("took %s", v.Took)
	}
	// The scanner still holds its slot until it returns: the next scan is busy.
	if v := s.Scan(context.Background(), msg("x")); v.Reason != ReasonBusy {
		t.Fatalf("while the first still runs: %+v, want busy", v)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if v := s.Scan(context.Background(), msg("x")); v.Result == Clean {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the slot was never freed")
		}
	}
}

func TestLimitCallsAnUnscannedVerdictAfterTheDeadlineATimeout(t *testing.T) {
	f := &funcScanner{scan: func(ctx context.Context, _ Message) Verdict {
		<-ctx.Done()
		return Unscannable(ReasonError)
	}}
	if v := Limit(f, Limits{Timeout: 50 * time.Millisecond}).Scan(context.Background(), msg("x")); v.Reason != ReasonTimeout {
		t.Fatalf("verdict %+v, want timeout", v)
	}
}

func TestLimitKeepsTheCallersSoonerDeadline(t *testing.T) {
	f := &funcScanner{scan: func(ctx context.Context, _ Message) Verdict {
		d, ok := ctx.Deadline()
		if !ok || time.Until(d) > time.Second {
			return Verdict{Result: Infected, Names: []string{"wrong deadline"}}
		}
		return Verdict{Result: Clean}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if v := Limit(f, Limits{Timeout: time.Minute}).Scan(ctx, msg("x")); v.Result != Clean {
		t.Fatalf("verdict %+v", v)
	}
}

func TestLimitBoundsConcurrencyAndTookCountsTheWait(t *testing.T) {
	var running, most atomic.Int32
	f := &funcScanner{scan: func(context.Context, Message) Verdict {
		n := running.Add(1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(50 * time.Millisecond)
		running.Add(-1)
		return Verdict{Result: Clean}
	}}
	s := Limit(f, Limits{Concurrency: 3, Timeout: 5 * time.Second})
	var wg sync.WaitGroup
	var longest atomic.Int64
	for range 9 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := s.Scan(context.Background(), msg("x"))
			if v.Result != Clean {
				t.Errorf("verdict %+v", v)
			}
			if int64(v.Took) > longest.Load() {
				longest.Store(int64(v.Took))
			}
		}()
	}
	wg.Wait()
	if most.Load() != 3 {
		t.Fatalf("at most %d at once, want 3", most.Load())
	}
	if time.Duration(longest.Load()) < 140*time.Millisecond {
		t.Fatalf("the longest Took is %s: the wait for a slot is not counted", time.Duration(longest.Load()))
	}
}

func TestLimitBoundsTheVerdict(t *testing.T) {
	names := []string{"", "  one  ", "two\r\nX-Injected: 1", strings.Repeat("n", 300), "\xff\x00", "5", "6", "7", "8", "9", "10"}
	f := &funcScanner{scan: func(context.Context, Message) Verdict {
		return Verdict{Result: Infected, Names: names, Reason: "busy", Engine: "clamav\n1"}
	}}
	v := Limit(f, Limits{}).Scan(context.Background(), msg("x"))
	if v.Result != Infected || v.Reason != "" || v.Engine != "clamav?1" {
		t.Fatalf("verdict %+v", v)
	}
	if len(v.Names) != MaxNames || v.Names[0] != "one" || v.Names[1] != "two??X-Injected: 1" || len(v.Names[2]) != MaxNameBytes || v.Names[3] != "??" {
		t.Fatalf("names %q", v.Names)
	}

	for _, in := range []Verdict{{Result: "maybe"}, {Result: Unscanned, Reason: "gremlins"}, {}} {
		f.scan = func(context.Context, Message) Verdict { return in }
		if v := Limit(f, Limits{}).Scan(context.Background(), msg("x")); v.Result != Unscanned || v.Reason != ReasonError {
			t.Fatalf("%+v became %+v, want unscanned, error", in, v)
		}
	}
	f.scan = func(context.Context, Message) Verdict {
		return Verdict{Result: Clean, Names: []string{"x"}, Reason: "busy"}
	}
	if v := Limit(f, Limits{}).Scan(context.Background(), msg("x")); v.Names != nil || v.Reason != "" {
		t.Fatalf("clean kept %+v", v)
	}
}

func TestLimitPassesNameAndStatus(t *testing.T) {
	s := Limit(&funcScanner{}, Limits{})
	if s.Name() != "func" {
		t.Fatal(s.Name())
	}
	st := s.Status(context.Background())
	if !st.Reachable || st.Engine != "test??X: y" || st.Signatures != "1" || st.CheckedAt.IsZero() {
		t.Fatalf("status %+v", st)
	}
}

func TestLimitsValidate(t *testing.T) {
	if err := (Limits{}).Validate(); err != nil {
		t.Fatalf("the defaults: %v", err)
	}
	if err := (Limits{Timeout: 300 * time.Second, MaxBytes: CeilingBytes, Concurrency: 32}).Validate(); err != nil {
		t.Fatalf("the bounds: %v", err)
	}
	for _, l := range []Limits{
		{Timeout: 4 * time.Second}, {Timeout: 301 * time.Second}, {MaxBytes: CeilingBytes + 1}, {MaxBytes: -1},
		{Concurrency: 33}, {Concurrency: -1},
	} {
		if err := l.Validate(); err == nil {
			t.Errorf("%+v passed", l)
		}
	}
}

func TestFixed(t *testing.T) {
	s := Fixed(Verdict{Result: Infected, Names: []string{"Test.Name"}, Engine: "clamav 1.5.5", Signatures: "28196"})
	v := s.Scan(context.Background(), Message{})
	if s.Name() != "fixed" || v.Result != Infected || v.Names[0] != "Test.Name" {
		t.Fatalf("%s %+v", s.Name(), v)
	}
	v.Names[0] = "changed"
	if s.Scan(context.Background(), Message{}).Names[0] != "Test.Name" {
		t.Fatal("a caller changed Fixed's verdict")
	}
	if st := s.Status(context.Background()); !st.Reachable || st.Engine != "clamav 1.5.5" || st.Signatures != "28196" {
		t.Fatalf("status %+v", st)
	}
	if v := Fixed(Verdict{Result: Unscanned, Reason: ReasonUnavailable}).Scan(context.Background(), Message{}); v.Reason != ReasonUnavailable {
		t.Fatalf("%+v", v)
	}
}

func TestHeader(t *testing.T) {
	cases := []struct {
		v    Verdict
		want string
	}{
		{Verdict{Result: Clean, Engine: "clamav 1.5.5", Signatures: "28196"}, "clean (clamav 1.5.5/28196)"},
		{Verdict{Result: Clean, Engine: "clamav 1.5.5"}, "clean (clamav 1.5.5)"},
		{Verdict{Result: Clean}, "clean"},
		{Verdict{Result: Infected, Names: []string{"Eicar-Test-Signature"}}, "infected (Eicar-Test-Signature)"},
		{Verdict{Result: Infected, Names: []string{"A", "B"}}, "infected (A, B)"},
		{Verdict{Result: Infected}, "infected"},
		{Verdict{Result: Infected, Names: []string{"x\r\nBcc: someone@example.com"}}, "infected (x??Bcc: someone@example.com)"},
		{Unscannable(ReasonUnavailable), "unscanned (scanner unavailable)"},
		{Unscannable(ReasonTimeout), "unscanned (scan timed out)"},
		{Unscannable(ReasonBusy), "unscanned (scanner busy)"},
		{Unscannable(ReasonTooLarge), "unscanned (message too large to scan)"},
		{Unscannable(ReasonError), "unscanned (scanner error)"},
		{Unscannable("whatever"), "unscanned (scanner error)"},
		{Verdict{Result: "odd"}, "unscanned (scanner error)"},
		{Verdict{Result: Clean, Engine: "a\nb"}, "clean (a?b)"},
	}
	for _, c := range cases {
		if got := Header(c.v); got != c.want {
			t.Errorf("Header(%+v) = %q, want %q", c.v, got, c.want)
		}
	}
}

func TestHeaderFitsOnALine(t *testing.T) {
	var names []string
	for range MaxNames {
		names = append(names, strings.Repeat("n", MaxNameBytes))
	}
	got := Header(Verdict{Result: Infected, Names: names})
	if len(got) > MaxHeaderBytes || !strings.HasSuffix(got, "n)") || strings.Count(got, ", ") != 5 {
		t.Fatalf("%d bytes, want at most %d with the first six names whole: %q", len(got), MaxHeaderBytes, got)
	}
}

func TestCleanName(t *testing.T) {
	if got := CleanName(" Win.Trojan\tX \x7f"); got != "Win.Trojan?X ?" {
		t.Fatalf("%q", got)
	}
	if got := CleanName(strings.Repeat("é", 100)); len(got) != MaxNameBytes {
		t.Fatalf("%d bytes", len(got))
	}
}
