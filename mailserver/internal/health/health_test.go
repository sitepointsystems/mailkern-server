package health

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthzListsTheMailListenersThatAreOn(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler("v", "smtp").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var s Status
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Listeners) != 1 || s.Listeners[0] != "smtp" {
		t.Fatalf("unexpected body %s", rec.Body.String())
	}
}

func TestHealthzReportsTheSpoolWhenThereIsOne(t *testing.T) {
	calls := 0
	h := HandlerFor(Info{Version: "v", Listeners: []string{"smtp"}, Spool: func() any {
		calls++
		return map[string]int{"files": calls}
	}})
	for want := 1; want <= 2; want++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if !strings.Contains(rec.Body.String(), `"spool":{"files":`+string(rune('0'+want))+`}`) {
			t.Fatalf("request %d: %s", want, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	Handler("v").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if strings.Contains(rec.Body.String(), "spool") {
		t.Fatalf("a daemon without a spool reports one: %s", rec.Body.String())
	}
}

func TestHealthzReportsTheSearchIndexing(t *testing.T) {
	rec := httptest.NewRecorder()
	HandlerFor(Info{Version: "v", SearchIndexing: func() any { return map[string]int{"waiting": 3} }}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if !strings.Contains(rec.Body.String(), `"search_indexing":{"waiting":3}`) {
		t.Fatalf("%s", rec.Body.String())
	}
}

// The scanner's state is reported, and its warnings never make mk-mail itself unhealthy.
func TestHealthzReportsTheVirusScanning(t *testing.T) {
	rec := httptest.NewRecorder()
	HandlerFor(Info{Version: "v", VirusScanning: func() any { return map[string][]string{"warnings": {"scan_unreachable"}} }}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"status":"ok"`) ||
		!strings.Contains(body, `"virus_scanning":{"warnings":["scan_unreachable"]}`) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

// The backups are reported, and never make mk-mail itself unhealthy.
func TestHealthzReportsTheBackups(t *testing.T) {
	rec := httptest.NewRecorder()
	HandlerFor(Info{Version: "v", Backups: func() any { return map[string]string{"state": "none"} }}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"status":"ok"`) ||
		!strings.Contains(body, `"backups":{"state":"none"}`) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

// The erasure sweep's alarm is reported, and never makes mk-mail itself unhealthy.
func TestHealthzReportsTheErasureSweep(t *testing.T) {
	rec := httptest.NewRecorder()
	HandlerFor(Info{Version: "v", ErasureSweep: func() any { return map[string]string{"alarm": "too_much_unknown"} }}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `"status":"ok"`) ||
		!strings.Contains(body, `"erasure_sweep":{"alarm":"too_much_unknown"}`) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

func TestHealthzAnswersOkWithTheVersionAndNoListenersWhenNoneIsOn(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler("v-test").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	var s Status
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Status != "ok" || s.Version != "v-test" || s.Listeners == nil || len(s.Listeners) != 0 {
		t.Fatalf("unexpected body %s", rec.Body.String())
	}
}

func TestHeadAnswersWithoutABody(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler("v").ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
	}
}

func TestOtherMethodsAndPathsAreRefused(t *testing.T) {
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		Handler("v").ServeHTTP(rec, httptest.NewRequest(m, "/healthz", strings.NewReader("x")))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s: status %d, Allow %q", m, rec.Code, rec.Header().Get("Allow"))
		}
	}
	for _, p := range []string{"/", "/healthz/", "/metrics", "/internal/v1/auth", "/../healthz"} {
		rec := httptest.NewRecorder()
		Handler("v").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code == http.StatusOK {
			t.Fatalf("%s answered 200", p)
		}
	}
}

func TestTheServerHasItsLimitsSet(t *testing.T) {
	srv := NewServer("v")
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 || srv.MaxHeaderBytes != MaxHeaderBytes {
		t.Fatalf("a limit is missing: %+v", srv)
	}
}

func TestServeAnswersTheProbeAndStopsCleanlyWhenCancelled(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, NewServer("v"), ln) }()

	if err := Probe(context.Background(), ln.Addr().String()); err != nil {
		t.Fatalf("probe of a running server: %v", err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("clean shutdown expected, got %v", err)
		}
	case <-time.After(ShutdownTimeout + time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	if err := Probe(context.Background(), ln.Addr().String()); err == nil {
		t.Fatal("probe passed after the server stopped")
	}
}

func TestTheProbeFailsOnAnythingButAnOkBody(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"503":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"not json":  func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) },
		"not ok":    func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"failing"}`)) },
		"redirects": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) },
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			if err := Probe(context.Background(), strings.TrimPrefix(srv.URL, "http://")); err == nil {
				t.Fatal("expected the probe to fail")
			}
		})
	}
}

func TestServeReturnsTheErrorOfAClosedListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = ln.Close()
	err = Serve(context.Background(), NewServer("v"), ln)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("expected the listener's error, got %v", err)
	}
}

// The ACME challenge path goes to the responder when there is one (M1.20); otherwise it is our own plain 404, which
// is what the deploy check after a proxy change expects for /.well-known/acme-challenge/mailkern-probe.
func TestTheChallengePath(t *testing.T) {
	probe := "/.well-known/acme-challenge/mailkern-probe"
	rec := httptest.NewRecorder()
	Handler("v").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
	answered := ""
	h := HandlerFor(Info{Version: "v", Challenges: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered = r.URL.Path
		http.NotFound(w, r)
	})})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
	if rec.Code != http.StatusNotFound || answered != probe {
		t.Fatalf("%d %q", rec.Code, answered)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
}
