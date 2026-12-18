package trace

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

var (
	conn = traceid.New()
	msg1 = traceid.Message(conn, 1)
	at   = time.Date(2026, 12, 6, 12, 0, 0, 123456789, time.UTC)
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestATraceNumbersItsEvents(t *testing.T) {
	m := &Memory{}
	tr := Start(m, msg1)
	tr.Add(MailFrom, "", "sender@example.org", map[string]any{"null": false})
	tr.Add(Rcpt, "", "known@example.com", map[string]any{"code": 250})
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() { defer wg.Done(); tr.Add(Rcpt, "", "", nil) }()
	}
	wg.Wait()
	got := m.Events(msg1)
	if len(got) != 12 || got[0].Seq != 1 || got[1].Seq != 2 || got[0].Address != "sender@example.org" || tr.ID() != msg1 {
		t.Fatalf("%+v", got)
	}
	seen := map[uint32]bool{}
	for _, e := range got {
		if seen[e.Seq] || e.Seq == 0 || e.Seq > 12 {
			t.Fatalf("seq %d twice or out of range", e.Seq)
		}
		seen[e.Seq] = true
	}
	// nothing to record into: no panic
	var none *Trace
	none.Add(Connected, "", "", nil)
	Start(nil, conn).Add(Connected, "", "", nil)
	Discard{}.Record(Event{})
	if none.ID() != "" || len(m.Names(conn)) != 0 {
		t.Fatal("recorded")
	}
}

func TestEncodeAndReadBack(t *testing.T) {
	events := []Event{
		{TraceID: conn, Seq: 1, At: at, Name: Connected, Data: map[string]any{"remote_ip": "192.0.2.1", "tls": false}},
		{TraceID: msg1, Seq: 1, At: at, Name: MailFrom, Address: "sender@example.org"},
		{TraceID: msg1, Seq: DeliverySeq, At: at.In(time.FixedZone("x", 3600)), Name: Stored, Tenant: "11111111-1111-4111-8111-111111111111",
			Data: map[string]any{"uid": 7, "folder": "inbox"}},
	}
	var seg bytes.Buffer
	for _, e := range events {
		line, err := encode(e)
		if err != nil {
			t.Fatal(err)
		}
		seg.Write(line)
	}
	got, skipped, err := ReadSegment(&seg)
	if err != nil || skipped != 0 || len(got) != 3 {
		t.Fatalf("%+v %d %v", got, skipped, err)
	}
	if got[1].Address != "sender@example.org" || string(got[1].Data) != "{}" || got[2].Tenant != events[2].Tenant ||
		!got[2].At.Equal(at) || got[2].At.Location() != time.UTC || string(got[2].Data) != `{"folder":"inbox","uid":7}` {
		t.Fatalf("%+v", got)
	}

	// too big: the data is replaced, the event keeps its place
	big := Event{TraceID: msg1, Seq: 2, At: at, Name: SpamVerdict, Data: map[string]any{"x": strings.Repeat("a", MaxEventBytes)}}
	line, err := encode(big)
	if err != nil || len(line) > MaxEventBytes || !bytes.Contains(line, []byte(`"data":{"bytes":`)) || !bytes.Contains(line, []byte(`"truncated":true`)) {
		t.Fatalf("%s %v", line, err)
	}

	for name, bad := range map[string]Event{
		"a bad trace id":          {TraceID: "tr_x", Seq: 1, At: at, Name: Connected},
		"no seq":                  {TraceID: conn, At: at, Name: Connected},
		"no time":                 {TraceID: conn, Seq: 1, Name: Connected},
		"an unknown event":        {TraceID: conn, Seq: 1, At: at, Name: "body"},
		"an address with a space": {TraceID: msg1, Seq: 1, At: at, Name: Rcpt, Address: "a b@example.com"},
		"an address with CRLF":    {TraceID: msg1, Seq: 1, At: at, Name: Rcpt, Address: "a@example.com\r\nX: y"},
		"a long address":          {TraceID: msg1, Seq: 1, At: at, Name: Rcpt, Address: strings.Repeat("a", 321)},
		"a tenant with a quote":   {TraceID: msg1, Seq: 1, At: at, Name: Stored, Tenant: `t"`},
		"data that is no JSON":    {TraceID: msg1, Seq: 1, At: at, Name: Stored, Data: map[string]any{"f": func() {}}},
	} {
		if _, err := encode(bad); err == nil {
			t.Fatalf("%s: encoded", name)
		}
	}
}

func TestReadSegmentSkipsWhatIsNotAnEvent(t *testing.T) {
	good := func(seq int) string {
		return `{"trace_id":"` + conn + `","seq":` + string(rune('0'+seq)) + `,"at":"2026-12-06T12:00:00Z","event":"helo","data":{"name":"client.example.org"}}`
	}
	seg := strings.Join([]string{
		good(1),
		"",
		"not json",
		strings.Replace(good(2), `"data"`, `"extra":1,"data"`, 1),
		strings.Replace(good(2), `{"name":"client.example.org"}`, `["x"]`, 1),
		strings.Replace(good(2), `{"name":"client.example.org"}`, `null`, 1),
		good(2) + ` {"a":1}`,
		good(2) + `}`,
		strings.Replace(good(2), `"helo"`, `"body"`, 1),
		strings.Replace(good(2), conn, "tr_short", 1),
		strings.Replace(good(2), `"seq":2`, `"seq":0`, 1),
		strings.Replace(good(2), `"seq":2`, `"seq":-1`, 1),
		strings.Replace(good(2), `"seq":2`, `"seq":4294967296`, 1),
		strings.Replace(good(2), `"data"`, `"address":"a\r\nb","data"`, 1),
		strings.Replace(good(2), "2026-12-06T12:00:00Z", "0001-01-01T00:00:00Z", 1),
		strings.Replace(good(2), `"name":"client.example.org"`, `"pad":"`+strings.Repeat("p", MaxEventBytes)+`"`, 1),
		good(3),
		good(4)[:40], // cut short by a crash
	}, "\n")
	got, skipped, err := ReadSegment(strings.NewReader(seg))
	if err != nil || len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 3 || skipped != 15 {
		t.Fatalf("%d events %+v, skipped %d, %v", len(got), got, skipped, err)
	}
}

func testJournal(t *testing.T, change func(*Config)) (*Journal, context.CancelFunc, chan struct{}) {
	t.Helper()
	cfg := DefaultConfig(filepath.Join(t.TempDir(), "trace"))
	cfg.FlushEvery = 10 * time.Millisecond
	cfg.SegmentBytes = 64 << 10
	cfg.MaxBytes = 1 << 20
	if change != nil {
		change(&cfg)
	}
	j, err := Open(cfg, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); j.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return j, cancel, done
}

func helo(seq int, pad int) Event {
	return Event{TraceID: conn, Seq: uint32(seq), At: at, Name: Helo, Data: map[string]any{"name": "client.example.org", "pad": strings.Repeat("p", pad)}}
}

func TestTheJournalWritesSegmentsTheShipperCanTake(t *testing.T) {
	j, cancel, done := testJournal(t, nil)
	for i := 1; i <= 3; i++ {
		j.Record(helo(i, 0))
	}
	j.Record(Event{TraceID: "bad", Seq: 1, At: at, Name: Helo})
	j.Flush(context.Background())
	// written and synced, but the segment is open: not offered yet
	if names, err := j.Segments(); err != nil || len(names) != 0 {
		t.Fatalf("%v %v", names, err)
	}
	if st := j.Status(); st.Recorded != 4 || st.Written != 3 || st.Invalid != 1 || st.Segments != 1 || st.Bytes == 0 || st.State != "ok" {
		t.Fatalf("%+v", st)
	}
	open := filepath.Join(j.cfg.Dir, "00000000000000000001.jsonl")
	if info, err := os.Stat(open); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	if _, _, err := j.Read("00000000000000000001.jsonl"); err == nil {
		t.Fatal("read the open segment")
	}
	// past SegmentBytes the next batch goes to a new segment, and the full one is offered
	for i := 4; i <= 40; i++ {
		j.Record(helo(i, 2000))
	}
	j.Flush(context.Background())
	names, _ := j.Segments()
	if len(names) != 1 || names[0] != "00000000000000000001.jsonl" {
		t.Fatalf("%v", names)
	}
	got, skipped, err := j.Read(names[0])
	if err != nil || skipped != 0 || len(got) < 3 || got[0].Seq != 1 || got[2].Seq != 3 {
		t.Fatalf("%d %d %v", len(got), skipped, err)
	}
	// the end closes the open one too: everything is offered, in order, and nothing was lost
	cancel()
	<-done
	names, _ = j.Segments()
	total := 0
	for _, n := range names {
		got, _, err := j.Read(n)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got {
			total++
			if int(e.Seq) != total {
				t.Fatalf("seq %d at %d", e.Seq, total)
			}
		}
	}
	if total != 40 || len(names) < 2 {
		t.Fatalf("%d events in %v", total, names)
	}
	before := j.Status().Bytes
	if err := j.Remove(names[0]); err != nil {
		t.Fatal(err)
	}
	if st := j.Status(); st.Bytes >= before || st.Segments != len(names)-1 {
		t.Fatalf("%+v", st)
	}
	for _, bad := range []string{"../trace/00000000000000000002.jsonl", "x.jsonl", "00000000000000000002.json", names[0]} {
		if err := j.Remove(bad); err == nil {
			t.Fatalf("removed %q", bad)
		}
	}
}

func TestAnOldSegmentIsClosed(t *testing.T) {
	j, _, _ := testJournal(t, func(c *Config) { c.SegmentAge = time.Second })
	j.Record(helo(1, 0))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if names, _ := j.Segments(); len(names) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the segment stayed open")
}

func TestTheCapDropsEventsNotMail(t *testing.T) {
	j, _, _ := testJournal(t, func(c *Config) { c.MaxBytes = 128 << 10 })
	for i := 1; i <= 200; i++ {
		j.Record(helo(i, 2000))
		if i%20 == 0 {
			j.Flush(context.Background())
		}
	}
	j.Flush(context.Background())
	st := j.Status()
	if st.Dropped == 0 || st.Bytes > 128<<10 || st.Written+st.Dropped != 200 || st.State != "failing" || !strings.Contains(st.LastError, "full") ||
		!st.Alarm || st.MaxBytes != 128<<10 {
		t.Fatalf("%+v", st)
	}
	// once the shipper takes a segment, events are written again
	names, _ := j.Segments()
	if err := j.Remove(names[0]); err != nil {
		t.Fatal(err)
	}
	j.Record(helo(201, 0))
	j.Flush(context.Background())
	if st2 := j.Status(); st2.Written != st.Written+1 || st2.State != "ok" || st2.Alarm {
		t.Fatalf("%+v", st2)
	}
}

func TestAFullQueueDropsAndCounts(t *testing.T) {
	cfg := DefaultConfig(filepath.Join(t.TempDir(), "trace"))
	cfg.Queue = 16
	j, err := Open(cfg, quiet())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		j.Record(helo(i, 0)) // no writer runs
	}
	if st := j.Status(); st.Recorded != 20 || st.Dropped != 4 {
		t.Fatalf("%+v", st)
	}
}

func TestARestartContinuesTheNumbers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// a segment from before, cut short by a crash, and files that are not segments
	line, _ := encode(helo(1, 0))
	for name, body := range map[string][]byte{
		"00000000000000000007.jsonl": append(line, line[:20]...),
		"notes.txt":                  []byte("x"),
		"7.jsonl":                    []byte("x"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := DefaultConfig(dir)
	cfg.FlushEvery = 10 * time.Millisecond
	j, err := Open(cfg, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if st := j.Status(); st.Segments != 1 || st.Bytes != int64(len(line)+20) {
		t.Fatalf("%+v", st)
	}
	got, skipped, err := j.Read("00000000000000000007.jsonl")
	if err != nil || len(got) != 1 || skipped != 1 {
		t.Fatalf("%v %d %v", got, skipped, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); j.Run(ctx) }()
	j.Record(helo(2, 0))
	cancel()
	<-done
	if names, _ := j.Segments(); len(names) != 2 || names[1] != "00000000000000000008.jsonl" {
		t.Fatalf("%v", names)
	}
}

func TestConfigHasCeilings(t *testing.T) {
	if err := DefaultConfig(DefaultDir).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"a relative dir":      func(c *Config) { c.Dir = "spool/trace" },
		"an unclean dir":      func(c *Config) { c.Dir = "/var/lib/../trace" },
		"a fast flush":        func(c *Config) { c.FlushEvery = time.Millisecond },
		"a slow flush":        func(c *Config) { c.FlushEvery = time.Minute },
		"a huge segment":      func(c *Config) { c.SegmentBytes = 1 << 30 },
		"a tiny segment":      func(c *Config) { c.SegmentBytes = 1 },
		"a long segment age":  func(c *Config) { c.SegmentAge = 2 * time.Hour },
		"a cap below two":     func(c *Config) { c.MaxBytes = c.SegmentBytes },
		"a cap over 16 GiB":   func(c *Config) { c.MaxBytes = 17 << 30 },
		"a huge queue":        func(c *Config) { c.Queue = 1 << 21 },
		"a queue of one only": func(c *Config) { c.Queue = 1 },
	} {
		c := DefaultConfig(DefaultDir)
		change(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

// FuzzReadSegment: whatever the bytes, the reader never panics, and what it accepts passes the writer's rules
// and reads back the same when written again.
func FuzzReadSegment(f *testing.F) {
	line, _ := encode(Event{TraceID: msg1, Seq: 3, At: at, Name: Rcpt, Address: "known@example.com", Data: map[string]any{"code": 250, "status": "2.1.5"}})
	f.Add(line)
	f.Add(append(append([]byte{}, line...), line[:30]...))
	f.Add([]byte("{}\n\n{\"trace_id\":1}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, _, err := ReadSegment(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range got {
			if checkFields(e.TraceID, e.Seq, e.At, e.Name, e.Tenant, e.Address) != nil {
				t.Fatalf("%+v", e)
			}
			var d map[string]any
			if err := json.Unmarshal(e.Data, &d); err != nil {
				t.Fatalf("data %s: %v", e.Data, err)
			}
			again, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			back, skipped, _ := ReadSegment(bytes.NewReader(append(again, '\n')))
			if len(back) != 1 || skipped != 0 || back[0].Seq != e.Seq || back[0].TraceID != e.TraceID || !back[0].At.Equal(e.At) {
				t.Fatalf("written again: %s", again)
			}
		}
	})
}
