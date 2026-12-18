package reportin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	tenantID  = "11111111-1111-4111-8111-111111111111"
	mailboxID = "22222222-2222-4222-8222-222222222222"
)

type fakeSink struct {
	bodies [][]byte
	answer Answer
	err    error
}

func (f *fakeSink) InboundReport(_ context.Context, body []byte) (Answer, error) {
	f.bodies = append(f.bodies, body)
	return f.answer, f.err
}

func item(t *testing.T, blob string) Item {
	t.Helper()
	rep, err := Parse([]byte(dmarcXML))
	if err != nil {
		t.Fatal(err)
	}
	return Item{Tenant: tenantID, Mailbox: mailboxID, Blob: blob, TraceID: "tr_x", ReceivedAt: time.Unix(1796688000, 0).UTC(), Report: rep}
}

func shipper(t *testing.T, sink Sink) (*Shipper, string) {
	t.Helper()
	dir := t.TempDir()
	q, err := OpenQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewShipper(q, sink, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func files(t *testing.T, dir string) int {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "*"+suffix))
	return len(m)
}

// A report offered twice for the same copy (a delivery repeated after a crash) is one file and one post; the file
// goes once the control plane answered.
func TestOfferAndShip(t *testing.T) {
	sink := &fakeSink{answer: Answer{Kept: true}}
	s, dir := shipper(t, sink)
	s.Offer(item(t, "blob1"), nil)
	s.Offer(item(t, "blob1"), nil)
	s.Offer(item(t, "blob2"), nil)
	if n := files(t, dir); n != 2 {
		t.Fatalf("%d files", n)
	}
	s.Ship(context.Background())
	if len(sink.bodies) != 2 || files(t, dir) != 0 {
		t.Fatalf("%d posts, %d files left", len(sink.bodies), files(t, dir))
	}
	if it, err := DecodeItem(sink.bodies[0]); err != nil || it.Report.Domain != "example.com" || it.Mailbox != mailboxID {
		t.Fatalf("%+v %v", it, err)
	}
	if st := s.Status(); st.Read != 3 || st.Kept != 2 || st.Queued != 0 || st.State != "ok" {
		t.Fatalf("%+v", st)
	}
}

// While the control plane is down the files wait; a refused one is removed and counted.
func TestShipWaitsAndRefuses(t *testing.T) {
	sink := &fakeSink{err: errors.New("down")}
	s, dir := shipper(t, sink)
	s.Offer(item(t, "blob1"), nil)
	s.Ship(context.Background())
	if files(t, dir) != 1 || s.Status().State != "failing" {
		t.Fatalf("%+v", s.Status())
	}
	sink.err = ErrRefused
	s.Ship(context.Background())
	if files(t, dir) != 0 || s.Status().Refused != 1 {
		t.Fatalf("%+v", s.Status())
	}
	s.Offer(Item{Tenant: tenantID}, &Refusal{Reason: "too big"})
	s.Offer(Item{Tenant: tenantID}, ErrNotAReport)
	if st := s.Status(); st.Refused != 2 || st.Read != 1 {
		t.Fatalf("%+v", st)
	}
}

// A file older than MaxAge is given up, and one that is not an item is removed.
func TestShipExpiresAndDropsJunk(t *testing.T) {
	sink := &fakeSink{answer: Answer{Kept: false, Reason: "not_own_domain"}}
	s, dir := shipper(t, sink)
	s.Offer(item(t, "old"), nil)
	old := filepath.Join(dir, name(item(t, "old")))
	past := time.Now().Add(-MaxAge - time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "junk"+suffix), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Offer(item(t, "new"), nil)
	s.Ship(context.Background())
	st := s.Status()
	if files(t, dir) != 0 || st.Expired != 1 || st.Refused != 1 || st.NotKept != 1 || len(sink.bodies) != 1 {
		t.Fatalf("%+v, %d posts", st, len(sink.bodies))
	}
}

// Past MaxFiles a new report is dropped and counted; a copy already queued is still written again.
func TestQueueCap(t *testing.T) {
	s, dir := shipper(t, nil)
	for i := range MaxFiles {
		if err := os.WriteFile(filepath.Join(dir, "f"+string(rune('a'+i%26))+time.Now().Format("150405.000000000")+suffix), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.Offer(item(t, "one"), nil)
	if st := s.Status(); st.Dropped != 1 || st.Read != 0 {
		t.Fatalf("%+v", st)
	}
	if err := s.q.Add(item(t, "one")); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
}

// The control plane's example body (internal/controlplane/testdata, checked against openapi/internal.yaml by the PHP
// contract test) is what this package writes for the sample report.
func TestTheContractExampleIsWhatWeWrite(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "controlplane", "testdata", "inbound-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Report json.RawMessage `json:"report"`
	}
	if err := json.Unmarshal(data, &example); err != nil {
		t.Fatal(err)
	}
	rep, err := Parse([]byte(dmarcXML))
	if err != nil {
		t.Fatal(err)
	}
	ours, _ := json.Marshal(rep)
	var a, b any
	_ = json.Unmarshal(example.Report, &a)
	_ = json.Unmarshal(ours, &b)
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatalf("example %s\nours    %s", example.Report, ours)
	}
}

func TestOpenQueueNeedsAnAbsolutePath(t *testing.T) {
	if _, err := OpenQueue("relative"); err == nil {
		t.Fatal("a relative path")
	}
}

func FuzzDecodeItem(f *testing.F) {
	f.Add([]byte(`{"tenant":"` + tenantID + `","mailbox":"` + mailboxID + `","blob":"b","report":{"kind":"dmarc"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		it, err := DecodeItem(data)
		if err == nil && (it.Report == nil || it.Blob == "") {
			t.Fatal("an invalid item passed")
		}
	})
}
