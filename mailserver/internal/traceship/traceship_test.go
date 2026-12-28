package traceship

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

type memSource struct {
	mu        sync.Mutex
	segs      map[string][]trace.Entry
	skipped   map[string]int
	removed   []string
	removeErr error
	aside     []trace.Entry
	asideErr  error
}

func (m *memSource) Segments() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for n := range m.segs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

func (m *memSource) Read(name string) ([]trace.Entry, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.segs[name]
	if !ok {
		return nil, 0, errors.New("no such segment")
	}
	return e, m.skipped[name], nil
}

func (m *memSource) Remove(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.removeErr != nil {
		return m.removeErr
	}
	delete(m.segs, name)
	m.removed = append(m.removed, name)
	return nil
}

func (m *memSource) SetAside(e trace.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.asideErr != nil {
		return m.asideErr
	}
	m.aside = append(m.aside, e)
	return nil
}

type memSink struct {
	mu      sync.Mutex
	batches [][]trace.Entry
	err     error           // every call fails with it
	refuse  map[uint32]bool // a batch holding an event with this seq is refused
	skip    int             // events each batch reports as skipped
}

func (m *memSink) TraceEvents(_ context.Context, entries []trace.Entry) (controlplane.TraceResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return controlplane.TraceResult{}, m.err
	}
	for _, e := range entries {
		if m.refuse[e.Seq] {
			return controlplane.TraceResult{}, fmt.Errorf("%w: status 422", controlplane.ErrTraceRefused)
		}
	}
	m.batches = append(m.batches, entries)
	s := min(m.skip, len(entries))
	return controlplane.TraceResult{Accepted: len(entries) - s, Skipped: s}, nil
}

func entries(id string, n int, dataBytes int) []trace.Entry {
	out := make([]trace.Entry, n)
	for i := range out {
		out[i] = trace.Entry{TraceID: id, Seq: uint32(i + 1), At: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), Name: "helo",
			Data: json.RawMessage(`{"name":"` + strings.Repeat("a", dataBytes) + `"}`)}
	}
	return out
}

func newShipper(t *testing.T, src Source, sink Sink) (*Shipper, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	s, err := New(src, sink, slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s, &logs
}

const conn = "tr_ABCDEFGHIJKLMNOPQRSTUV2345"

func TestNewNeedsItsParts(t *testing.T) {
	if _, err := New(nil, &memSink{}, slog.Default()); err == nil {
		t.Fatal("no source")
	}
	if _, err := New(&memSource{}, nil, slog.Default()); err == nil {
		t.Fatal("no sink")
	}
	if _, err := New(&memSource{}, &memSink{}, nil); err == nil {
		t.Fatal("no log")
	}
}

// Segments go oldest first, each removed once all its events are in.
func TestShipPostsAndRemovesInOrder(t *testing.T) {
	src := &memSource{segs: map[string][]trace.Entry{
		"00000000000000000002.jsonl": entries(conn+".2", 3, 10),
		"00000000000000000001.jsonl": entries(conn+".1", 2, 10),
		"00000000000000000003.jsonl": nil, // nothing readable in it
	}, skipped: map[string]int{"00000000000000000003.jsonl": 4}}
	sink := &memSink{skip: 1}
	s, logs := newShipper(t, src, sink)
	n, err := s.Ship(ctx)
	if err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	if !slices.Equal(src.removed, []string{"00000000000000000001.jsonl", "00000000000000000002.jsonl", "00000000000000000003.jsonl"}) {
		t.Fatalf("%v", src.removed)
	}
	if len(sink.batches) != 2 || sink.batches[0][0].TraceID != conn+".1" || sink.batches[1][0].TraceID != conn+".2" {
		t.Fatalf("%v", sink.batches)
	}
	st := s.Status()
	if st.State != "ok" || st.Segments != 3 || st.Events != 3 || st.Skipped != 2 || st.Unreadable != 4 || st.LastShippedAt.IsZero() {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(logs.String(), "left out") {
		t.Fatalf("%s", logs.String())
	}
	// A second round has nothing to do.
	if n, err := s.Ship(ctx); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

// While the control plane is down nothing is removed, the status says so, and the wait grows.
func TestTheControlPlaneDown(t *testing.T) {
	src := &memSource{segs: map[string][]trace.Entry{"00000000000000000001.jsonl": entries(conn+".1", 2, 10)}}
	sink := &memSink{err: fmt.Errorf("%w: status 503", controlplane.ErrUnavailable)}
	s, _ := newShipper(t, src, sink)
	for i := 1; i <= 3; i++ {
		if n, err := s.Ship(ctx); err == nil || n != 0 {
			t.Fatalf("%d %v", n, err)
		}
	}
	st := s.Status()
	if st.State != "failing" || st.ConsecutiveErr != 3 || !strings.Contains(st.LastError, "503") || len(src.removed) != 0 {
		t.Fatalf("%+v %v", st, src.removed)
	}
	// Back up: the segment goes and the status is ok again.
	sink.mu.Lock()
	sink.err = nil
	sink.mu.Unlock()
	if n, err := s.Ship(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if st := s.Status(); st.State != "ok" || st.LastError != "" || st.ConsecutiveErr != 0 || st.Events != 2 {
		t.Fatalf("%+v", st)
	}
}

// A segment that cannot be removed is posted again next round; the control plane keeps each event once.
func TestARemovalThatFailsPostsAgain(t *testing.T) {
	src := &memSource{segs: map[string][]trace.Entry{"00000000000000000001.jsonl": entries(conn+".1", 2, 10)}, removeErr: errors.New("read-only")}
	sink := &memSink{}
	s, _ := newShipper(t, src, sink)
	if _, err := s.Ship(ctx); err == nil {
		t.Fatal("the removal failed")
	}
	src.mu.Lock()
	src.removeErr = nil
	src.mu.Unlock()
	if n, err := s.Ship(ctx); err != nil || n != 1 || len(sink.batches) != 2 {
		t.Fatalf("%d %v %d", n, err, len(sink.batches))
	}
}

// A batch refused as a whole is dropped and counted; the rest of the segment and the next segments go on.
func TestARefusedBatchDoesNotStopTheTrace(t *testing.T) {
	many := entries(conn+".1", controlplane.MaxTraceEvents+10, 10) // two batches; the second holds seq 505
	src := &memSource{segs: map[string][]trace.Entry{
		"00000000000000000001.jsonl": many,
		"00000000000000000002.jsonl": entries(conn+".2", 1, 10),
	}}
	sink := &memSink{refuse: map[uint32]bool{505: true}}
	s, logs := newShipper(t, src, sink)
	if n, err := s.Ship(ctx); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	st := s.Status()
	if st.Refused != 10 || st.Events != uint64(controlplane.MaxTraceEvents)+1 || len(src.removed) != 2 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(logs.String(), "refused") {
		t.Fatal(logs.String())
	}
}

func TestOneRoundIsBounded(t *testing.T) {
	src := &memSource{segs: map[string][]trace.Entry{}}
	for i := range MaxSegmentsPerRound + 5 {
		src.segs[fmt.Sprintf("%020d.jsonl", i+1)] = entries(conn+".1", 1, 10)
	}
	s, _ := newShipper(t, src, &memSink{})
	if n, _ := s.Ship(ctx); n != MaxSegmentsPerRound {
		t.Fatalf("%d", n)
	}
	if n, _ := s.Ship(ctx); n != 5 {
		t.Fatalf("%d", n)
	}
}

func TestBatches(t *testing.T) {
	if b := Batches(nil); len(b) != 0 {
		t.Fatalf("%v", b)
	}
	// by count
	b := Batches(entries(conn, 2*controlplane.MaxTraceEvents+1, 10))
	if len(b) != 3 || len(b[0]) != controlplane.MaxTraceEvents || len(b[2]) != 1 {
		t.Fatalf("%d", len(b))
	}
	// by size: events of about 15 KiB, about 69 to a batch; each batch encodes within the contract
	big := entries(conn, 150, 15000)
	b = Batches(big)
	total := 0
	for _, batch := range b {
		total += len(batch)
		body, err := controlplane.EncodeTraceEvents(batch)
		if err != nil || len(body) > controlplane.MaxTraceBodyBytes {
			t.Fatalf("%d bytes: %v", len(body), err)
		}
	}
	if total != 150 || len(b) != 3 || b[1][0].Seq != uint32(len(b[0])+1) {
		t.Fatalf("%d %d", total, len(b))
	}
}

func TestDelay(t *testing.T) {
	for n, want := range map[int]time.Duration{0: Backoff, 1: Backoff, 2: 2 * Backoff, 3: 4 * Backoff, 6: 32 * Backoff, 100: MaxBackoff} {
		if got := Delay(n); got != min(want, MaxBackoff) {
			t.Fatalf("%d: %v", n, got)
		}
	}
}

// Run ships at once and stops with its context.
func TestRun(t *testing.T) {
	src := &memSource{segs: map[string][]trace.Entry{"00000000000000000001.jsonl": entries(conn+".1", 1, 10)}}
	s, _ := newShipper(t, src, &memSink{})
	c, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(c)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for s.Status().Segments == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if s.Status().Segments != 1 {
		t.Fatalf("%+v", s.Status())
	}
}

// With the real journal: what it wrote and closed is posted with the events as recorded, and the segment goes.
func TestShipFromTheJournal(t *testing.T) {
	j, err := trace.Open(trace.DefaultConfig(t.TempDir()), slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		j.Run(c)
	}()
	tr := trace.Start(j, conn)
	tr.Add(trace.Helo, "", "", map[string]any{"name": "client.example.net", "esmtp": true})
	msg := trace.Start(j, conn+".1")
	msg.Add(trace.Rcpt, "", "one@mail.example.com", map[string]any{"code": 250, "status": "2.1.5", "reason": "OK"})
	cancel() // the journal writes what is queued and closes its segment
	<-ran
	sink := &memSink{}
	s, _ := newShipper(t, j, sink)
	if n, err := s.Ship(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if len(sink.batches) != 1 || len(sink.batches[0]) != 2 {
		t.Fatalf("%v", sink.batches)
	}
	got := sink.batches[0]
	if got[0].TraceID != conn || got[0].Name != trace.Helo || got[1].TraceID != conn+".1" || got[1].Address != "one@mail.example.com" || got[1].Seq != 1 {
		t.Fatalf("%+v", got)
	}
	if names, err := j.Segments(); err != nil || len(names) != 0 {
		t.Fatalf("%v %v", names, err)
	}
	if st := j.Status(); st.Segments != 0 || st.Bytes != 0 {
		t.Fatalf("%+v", st)
	}
}

var ctx = context.Background()
