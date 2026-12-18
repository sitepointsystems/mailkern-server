// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package unsubscribe

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSender is a sender's https server on loopback that records each request it gets.
type fakeSender struct {
	*httptest.Server
	mu   sync.Mutex
	got  []request
	stop chan struct{}
}

type request struct {
	method, path, contentType, body, cookie string
}

func newFakeSender(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, stop <-chan struct{})) *fakeSender {
	t.Helper()
	f := &fakeSender{stop: make(chan struct{})}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		f.mu.Lock()
		f.got = append(f.got, request{r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), string(body), r.Header.Get("Cookie")})
		f.mu.Unlock()
		answer(w, r, f.stop)
	}))
	t.Cleanup(func() { close(f.stop); f.Close() })
	return f
}

func (f *fakeSender) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.got...)
}

func ok(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) { w.WriteHeader(http.StatusOK) }

// loopbackOnly is the test client: it reaches 127.0.0.1 on any port, and nothing else, so every other private
// address is still refused.
func loopbackOnly(f *fakeSender, change func(*Config)) *Client {
	pool := f.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	cfg := Config{Allow: func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") }, AnyPort: true, RootCAs: pool}
	if change != nil {
		change(&cfg)
	}
	return New(cfg)
}

func reason(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Reason
	}
	if err == nil {
		return ""
	}
	return "not a refusal: " + err.Error()
}

// A one-click POST is made once, to the address given, with the fixed body and nothing of the mail.
func TestPostOnce(t *testing.T) {
	f := newFakeSender(t, ok)
	c := loopbackOnly(f, nil)
	if err := c.Post(context.Background(), f.URL+"/leave?list=7&token=abc"); err != nil {
		t.Fatal(err)
	}
	got := f.requests()
	if len(got) != 1 {
		t.Fatalf("%d requests", len(got))
	}
	want := request{http.MethodPost, "/leave?list=7&token=abc", "application/x-www-form-urlencoded", "List-Unsubscribe=One-Click", ""}
	if got[0] != want {
		t.Errorf("%+v, want %+v", got[0], want)
	}
}

// A link to a private address, a redirect (to one or anywhere), a slow reply and a huge reply are all refused; the
// production rules refuse plain http, another port and a local name before any connection.
func TestPostRefused(t *testing.T) {
	f := newFakeSender(t, ok)
	elsewhere := newFakeSender(t, ok)
	c := loopbackOnly(f, nil)
	for uri, want := range map[string]string{
		"https://10.0.0.1/leave":         Private,
		"https://127.0.0.2/leave":        Private,
		"https://[::1]/leave":            Private,
		"https://169.254.169.254/leave":  Private,
		"https://localhost/leave":        Private,
		"https://intranet/leave":         Private,
		"http://example.com/leave":       NotHTTPS,
		"https://user@example.com/leave": NotHTTPS,
		"mailto:leave@example.com":       NotHTTPS,
	} {
		if got := reason(c.Post(context.Background(), uri)); got != want {
			t.Errorf("%s: %s, want %s", uri, got, want)
		}
	}
	if got := reason(New(Config{}).Check("https://example.com:8443/leave")); got != NotHTTPS {
		t.Errorf("another port: %s", got)
	}
	if got := reason(New(Config{AnyPort: true}).Check(f.URL + "/leave")); got != Private {
		t.Errorf("loopback with the production rules: %s", got)
	}

	for name, location := range map[string]string{"private": "https://10.0.0.1/leave", "loopback": "https://127.0.0.2/leave", "another sender": elsewhere.URL + "/leave"} {
		r := newFakeSender(t, func(w http.ResponseWriter, req *http.Request, _ <-chan struct{}) {
			http.Redirect(w, req, location, http.StatusFound)
		})
		if got := reason(loopbackOnly(r, nil).Post(context.Background(), r.URL+"/leave")); got != Redirect {
			t.Errorf("a redirect to %s: %s", name, got)
		}
	}
	if n := len(elsewhere.requests()); n != 0 {
		t.Errorf("a redirect was followed: %d requests", n)
	}

	slow := newFakeSender(t, func(w http.ResponseWriter, _ *http.Request, stop <-chan struct{}) {
		select {
		case <-stop:
		case <-time.After(5 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	})
	began := time.Now()
	if got := reason(loopbackOnly(slow, func(c *Config) { c.Timeout = 200 * time.Millisecond }).Post(context.Background(), slow.URL+"/leave")); got != TimedOut {
		t.Errorf("a slow reply: %s", got)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("a slow reply held the request %s", took)
	}

	trickle := newFakeSender(t, func(w http.ResponseWriter, _ *http.Request, stop <-chan struct{}) {
		w.WriteHeader(http.StatusOK)
		for range 50 {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	if got := reason(loopbackOnly(trickle, func(c *Config) { c.Timeout = 300 * time.Millisecond }).Post(context.Background(), trickle.URL+"/leave")); got != TimedOut {
		t.Errorf("a reply that trickles: %s", got)
	}

	huge := strings.Repeat("x", 1<<20)
	for name, answer := range map[string]func(http.ResponseWriter, *http.Request, <-chan struct{}){
		"with a length": func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) { _, _ = io.WriteString(w, huge) },
		"chunked": func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
			for range 64 {
				_, _ = io.WriteString(w, huge[:16<<10])
				w.(http.Flusher).Flush()
			}
		},
	} {
		h := newFakeSender(t, answer)
		if got := reason(loopbackOnly(h, nil).Post(context.Background(), h.URL+"/leave")); got != TooLarge {
			t.Errorf("a huge reply %s: %s", name, got)
		}
	}

	for code, want := range map[int]string{http.StatusNotFound: Status, http.StatusInternalServerError: Status, http.StatusAccepted: ""} {
		s := newFakeSender(t, func(w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) { w.WriteHeader(code) })
		if got := reason(loopbackOnly(s, nil).Post(context.Background(), s.URL+"/leave")); got != want {
			t.Errorf("HTTP %d: %q, want %q", code, got, want)
		}
	}
}

func TestWaysOf(t *testing.T) {
	for _, c := range []struct {
		list, post string
		want       Ways
	}{
		{"<mailto:leave@example.com?subject=leave>, <https://example.com/u/1>", "List-Unsubscribe=One-Click",
			Ways{OneClick: "https://example.com/u/1", Mailto: "mailto:leave@example.com?subject=leave", Link: "https://example.com/u/1"}},
		{"<https://example.com/u/1>", "", Ways{Link: "https://example.com/u/1"}},
		{"<http://example.com/u/1>", "List-Unsubscribe=One-Click", Ways{Link: "http://example.com/u/1"}},
		{"<http://example.com/a>, <https://example.com/b>", " list-unsubscribe=one-click ", Ways{OneClick: "https://example.com/b", Link: "http://example.com/a"}},
		{"<https://example.com/u/\r\n 1>", "List-Unsubscribe=One-Click", Ways{OneClick: "https://example.com/u/1", Link: "https://example.com/u/1"}},
		{"<ftp://example.com/x>, <mailto:>, no brackets https://example.com", "List-Unsubscribe=One-Click", Ways{}},
		{"<https://example.com/u", "List-Unsubscribe=One-Click", Ways{}},
	} {
		if got := WaysOf(c.list, c.post); got != c.want {
			t.Errorf("%q %q: %+v, want %+v", c.list, c.post, got, c.want)
		}
	}
}

func TestParseMailto(t *testing.T) {
	for raw, want := range map[string]Mailto{
		"mailto:leave@example.com":                                                       {To: "leave@example.com", Subject: "unsubscribe", Body: "unsubscribe"},
		"mailto:leave+list7@example.com?subject=Leave%20list%207":                        {To: "leave+list7@example.com", Subject: "Leave list 7", Body: "unsubscribe"},
		"MAILTO:?to=leave@example.com&body=stop&cc=x@example.com":                        {To: "leave@example.com", Subject: "unsubscribe", Body: "stop"},
		"mailto:leave@example.com?subject=a%0D%0ABcc:%20x@example.com&bcc=y@example.com": {To: "leave@example.com", Subject: "a Bcc: x@example.com", Body: "unsubscribe"},
	} {
		got, err := ParseMailto(raw)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v, want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"mailto:", "mailto:a@example.com,b@example.com", "mailto:a@example.com?to=b@example.com", "mailto:nobody",
		"mailto:A%20Person%20<a@example.com>", "https://example.com", "mailto:a@example.com?subject=%zz"} {
		if got, err := ParseMailto(raw); err == nil {
			t.Errorf("%s: %+v", raw, got)
		}
	}
	long, _ := ParseMailto("mailto:a@example.com?subject=" + strings.Repeat("é", 150))
	if len(long.Subject) > maxMailtoSubject || !strings.HasSuffix(long.Subject, "é") {
		t.Errorf("a long subject is %d bytes", len(long.Subject))
	}
}
