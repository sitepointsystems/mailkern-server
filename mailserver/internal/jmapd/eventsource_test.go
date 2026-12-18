package jmapd

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type event struct {
	name string
	data map[string]any
}

type stream struct {
	resp   *http.Response
	br     *bufio.Reader
	cancel context.CancelFunc
	events chan event
	closed chan struct{}
}

// openStream opens the event source with query q as user and reads its events in the background.
func openStream(t *testing.T, base, q, user, pass string) *stream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/jmap/eventsource?"+q, nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.SetBasicAuth(user, pass)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	s := &stream{resp: resp, br: bufio.NewReader(resp.Body), cancel: cancel, events: make(chan event, 16), closed: make(chan struct{})}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	if resp.StatusCode != 200 {
		return s
	}
	go func() {
		defer close(s.closed)
		var e event
		for {
			line, err := s.br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				e.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e.data)
			case line == "":
				s.events <- e
				e = event{}
			}
		}
	}()
	return s
}

func (s *stream) next(t *testing.T, within time.Duration) event {
	t.Helper()
	select {
	case e := <-s.events:
		return e
	case <-time.After(within):
		t.Fatal("no event")
	}
	return event{}
}

func (s *stream) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case e := <-s.events:
		t.Fatalf("an event: %+v", e)
	case <-time.After(d):
	}
}

func (s *stream) ends(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream is still open")
	}
}

// A change of the mailbox sends one state event with the states of the types asked for; another account's
// changes and unasked types send nothing; closeafter=state ends the stream after its event.
func TestEventSourceStates(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	other := ts.handle(t, mbTwo)
	a := acct(mbOne)
	s := openStream(t, ts.url, "types=Email,Mailbox,Nope&closeafter=no&ping=0", userOne, passOne)
	if s.resp.StatusCode != 200 || s.resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %v", s.resp.StatusCode, s.resp.Header)
	}
	only := openStream(t, ts.url, "types=Identity&closeafter=no&ping=0", userOne, passOne)
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.conns[mbOne]) == 2
	})
	s.quiet(t, 100*time.Millisecond) // nothing on connect

	appendMsg(t, other, other.Inbox(), 0)
	s.quiet(t, 100*time.Millisecond)

	appendMsg(t, h, h.Inbox(), 0)
	e := s.next(t, 5*time.Second)
	want := map[string]any{a: map[string]any{"Email": h.State(), "Mailbox": h.State()}}
	if e.name != "state" || e.data["@type"] != "StateChange" || asJSON(e.data["changed"]) != asJSON(want) {
		t.Fatalf("%+v, want %v", e, want)
	}
	only.quiet(t, 100*time.Millisecond)

	poll := openStream(t, ts.url, "types=*&closeafter=state&ping=0", userOne, passOne)
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.conns[mbOne]) == 3
	})
	if _, err := h.CreateFolder("Projects"); err != nil {
		t.Fatal(err)
	}
	e = poll.next(t, 5*time.Second)
	changed := e.data["changed"].(map[string]any)[a].(map[string]any)
	if e.name != "state" || changed["Thread"] != h.State() || changed["EmailSubmission"] != nil || changed["Identity"] != nil {
		t.Fatalf("only what changed: %+v", e)
	}
	poll.ends(t)
	if e := s.next(t, 5*time.Second); e.name != "state" {
		t.Fatalf("%+v", e)
	}
	s.cancel()
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.conns[mbOne]) == 1
	})
}

// Pings come at the interval asked for, clamped to the server's least; they are not sent when ping is 0.
func TestEventSourcePing(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.minPing = 1
	s := openStream(t, ts.url, "types=*&ping=0", userOne, passOne)
	p := openStream(t, ts.url, "types=*&ping=-0", userOne, passOne)
	if p.resp.StatusCode != 200 {
		t.Fatalf("%d", p.resp.StatusCode)
	}
	q := openStream(t, ts.url, "ping=1", userOne, passOne)
	e := q.next(t, 5*time.Second)
	if e.name != "ping" || e.data["interval"] != 1.0 {
		t.Fatalf("%+v", e)
	}
	s.quiet(t, 1500*time.Millisecond)

	ts.minPing = minPing
	r := openStream(t, ts.url, "ping=1", userOne, passOne)
	r.quiet(t, 1500*time.Millisecond) // clamped to minPing
}

// Bad parameters, the streams per account, and the end of a stream at shutdown.
func TestEventSourceLimits(t *testing.T) {
	ts := newTestServer(t, nil)
	for _, q := range []string{"closeafter=maybe", "ping=x", "ping=-1"} {
		if r := ts.call(t, http.MethodGet, "/jmap/eventsource?"+q, "", userOne, passOne, nil); r.status != 400 {
			t.Fatalf("%s: %d", q, r.status)
		}
	}
	for i := 0; i < maxEventSourcesPerAccount; i++ {
		if s := openStream(t, ts.url, "types=*", userOne, passOne); s.resp.StatusCode != 200 {
			t.Fatalf("%d: %d", i, s.resp.StatusCode)
		}
	}
	if s := openStream(t, ts.url, "types=*", userOne, passOne); s.resp.StatusCode != 429 {
		t.Fatalf("one more: %d", s.resp.StatusCode)
	}
	if s := openStream(t, ts.url, "types=*", userTwo, passTwo); s.resp.StatusCode != 200 {
		t.Fatalf("another account: %d", s.resp.StatusCode)
	}

	// a server shut down through its context ends its streams
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- ts.Serve(ctx, ln) }()
	s := openStream(t, "http://"+ln.Addr().String(), "types=*", userOne, passOne)
	if s.resp.StatusCode != 429 { // the eight of above are still open on the same server
		t.Fatalf("%d", s.resp.StatusCode)
	}
	s = openStream(t, "http://"+ln.Addr().String(), "types=*", userTwo, passTwo)
	if s.resp.StatusCode != 200 {
		t.Fatalf("%d", s.resp.StatusCode)
	}
	cancel()
	s.ends(t)
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(ShutdownTimeout + 5*time.Second):
		t.Fatal("Serve did not return")
	}
}
