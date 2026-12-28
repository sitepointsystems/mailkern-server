package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// exampleTraceEvents are the events of testdata/trace-events.json, the request the PHP contract test posts too.
func exampleTraceEvents(t *testing.T) []trace.Entry {
	t.Helper()
	var w struct {
		Events []trace.Entry `json:"events"`
	}
	if err := decodeStrict(fixture(t, "trace-events.json"), &w); err != nil || len(w.Events) != 9 {
		t.Fatalf("%d %v", len(w.Events), err)
	}
	return w.Events
}

type traceFake struct {
	mu     sync.Mutex
	status int
	answer string
	bodies [][]byte
	types  []string
}

func newTraceFake(t *testing.T) (*traceFake, *Client) {
	f := &traceFake{status: 200, answer: string(fixture(t, "trace-events-result.json"))}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != http.MethodPost || r.URL.Path != "/internal/v1/trace-events" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, body)
		f.types = append(f.types, r.Header.Get("Content-Type"))
		if f.status == 200 {
			w.Header().Set("Content-Type", "application/json")
		} else {
			w.Header().Set("Content-Type", "application/problem+json")
		}
		w.WriteHeader(f.status)
		io.WriteString(w, f.answer)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

// The body posted is the example request, event for event.
func TestTraceEventsPostsTheContractsBody(t *testing.T) {
	f, c := newTraceFake(t)
	events := exampleTraceEvents(t)
	res, err := c.TraceEvents(ctx, events)
	if err != nil || res != (TraceResult{Accepted: 9}) {
		t.Fatalf("%+v %v", res, err)
	}
	if len(f.bodies) != 1 || f.types[0] != "application/json" {
		t.Fatalf("%d %v", len(f.bodies), f.types)
	}
	var sent, example any
	if err := json.Unmarshal(f.bodies[0], &sent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(fixture(t, "trace-events.json"), &example); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, example) {
		t.Fatalf("sent %s", f.bodies[0])
	}
	if bytes.Contains(f.bodies[0], []byte(`<`)) || bytes.Contains(f.bodies[0], []byte(`&`)) {
		t.Fatal("HTML escaping")
	}
}

func TestTraceEventsAnswers(t *testing.T) {
	f, c := newTraceFake(t)
	events := exampleTraceEvents(t)
	for _, tc := range []struct {
		status int
		answer string
		want   error
	}{
		// Counts that do not add up, are negative or missing, unknown fields and trailing data are outside the
		// contract; a batch refused as a whole is ErrTraceRefused; a bad token is not the batch's fault; a 500 may be.
		{200, `{"accepted": 8, "skipped": 1}`, nil},
		{200, `{"accepted": 9, "skipped": 1}`, ErrUnavailable},
		{200, `{"accepted": -1, "skipped": 10}`, ErrUnavailable},
		{200, `{"accepted": 9}`, ErrUnavailable},
		{200, `{"accepted": 9, "skipped": 0, "x": 1}`, ErrUnavailable},
		{200, `{"accepted": 9, "skipped": 0} {}`, ErrUnavailable},
		{422, `{"type":"x","title":"x","status":422}`, ErrTraceRefused},
		{413, `{"type":"x","title":"x","status":413}`, ErrTraceRefused},
		{400, `{"type":"x","title":"x","status":400}`, ErrTraceRefused},
		{401, `{"type":"x","title":"x","status":401}`, ErrUnavailable},
		{503, `{"type":"x","title":"x","status":503}`, ErrUnavailable},
		{500, `{"type":"x","title":"x","status":500}`, ErrUnavailable},
	} {
		f.mu.Lock()
		f.status, f.answer = tc.status, tc.answer
		f.mu.Unlock()
		res, err := c.TraceEvents(ctx, events)
		if !errors.Is(err, tc.want) && !(tc.want == nil && err == nil) {
			t.Fatalf("%d %s: %+v %v", tc.status, tc.answer, res, err)
		}
		if tc.want == nil && res != (TraceResult{Accepted: 8, Skipped: 1}) {
			t.Fatalf("%+v", res)
		}
	}
}

// #2358: only a 500, with or without a JSON body, and an answer that does not come in time may be a batch's own fault;
// a control plane that is away (a proxy's 502 to 504, no connection) or does not take the token never is.
func TestTraceEventsTellsAFailingBatchFromAnAbsentControlPlane(t *testing.T) {
	wait := make(chan struct{})
	status, contentType, hang := 0, "", false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if hang {
			<-wait
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(wait) }) // before the server's Close, which waits for the handler
	c, err := New(Config{BaseURL: srv.URL, Token: token, Timeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	events := exampleTraceEvents(t)
	check := func(what string, c *Client, failed, denied bool) {
		t.Helper()
		_, err := c.TraceEvents(ctx, events)
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrTraceFailed) != failed || errors.Is(err, ErrTraceDenied) != denied {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, tc := range []struct {
		status         int
		contentType    string
		failed, denied bool
	}{
		{500, "application/problem+json", true, false},
		{500, "text/html", true, false},
		{502, "text/html", false, false},
		{503, "application/problem+json", false, false},
		{504, "text/html", false, false},
		{401, "application/problem+json", false, true},
		{403, "application/problem+json", false, true},
	} {
		status, contentType = tc.status, tc.contentType
		check(tc.contentType+" "+http.StatusText(tc.status), c, tc.failed, tc.denied)
	}
	hang = true
	check("no answer in time", c, true, false)

	gone := httptest.NewServer(http.NotFoundHandler())
	away, err := New(Config{BaseURL: gone.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	gone.Close()
	check("no connection", away, false, false)
}

func TestTraceEventsLimits(t *testing.T) {
	f, c := newTraceFake(t)
	if _, err := c.TraceEvents(ctx, nil); err == nil {
		t.Fatal("an empty batch")
	}
	e := trace.Entry{TraceID: "tr_ABCDEFGHIJKLMNOPQRSTUV2345", Seq: 1, At: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), Name: "helo", Data: json.RawMessage(`{}`)}
	many := make([]trace.Entry, MaxTraceEvents+1)
	for i := range many {
		many[i] = e
	}
	if _, err := c.TraceEvents(ctx, many); err == nil {
		t.Fatal("too many")
	}
	big := e
	big.Data = json.RawMessage(`{"x":"` + strings.Repeat("a", 3000) + `"}`)
	heavy := make([]trace.Entry, 400)
	for i := range heavy {
		heavy[i] = big
	}
	if _, err := c.TraceEvents(ctx, heavy); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("too large: %v", err)
	}
	if len(f.bodies) != 0 {
		t.Fatal("nothing should have been posted")
	}
}

func FuzzDecodeTraceResult(f *testing.F) {
	f.Add([]byte(`{"accepted": 9, "skipped": 0}`), 9)
	f.Add([]byte(`{"accepted": 1, "skipped": 2}`), 3)
	f.Add([]byte(`{"accepted": 9223372036854775807, "skipped": 1}`), 0)
	f.Fuzz(func(t *testing.T, data []byte, sent int) {
		res, err := DecodeTraceResult(data, sent)
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("an error outside the contract's: %v", err)
			}
			return
		}
		if res.Accepted < 0 || res.Skipped < 0 || res.Accepted+res.Skipped != sent {
			t.Fatalf("%+v for %d", res, sent)
		}
	})
}
