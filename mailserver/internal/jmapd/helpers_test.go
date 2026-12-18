package jmapd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	userOne    = "one@example.com"
	passOne    = "mailkern test password: one"
	userTwo    = "two@example.com"
	passTwo    = "mailkern-test-password-two"
	userPaused = "paused@example.com"
	userDown   = "down@example.com"
)

var (
	mbOne = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}
	mbTwo = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"}
)

// aliasesTwo are two@'s aliases (M5.2b): its identities besides its own address.
var aliasesTwo = []string{"sales@example.org", "hello@example.com"}

// fakeAuth knows one@ and two@ (with aliases); paused@ has a right password but may not log in; down@ cannot be checked.
type fakeAuth struct {
	mu    sync.Mutex
	calls int
	seen  []netip.Addr
}

func (f *fakeAuth) Authenticate(_ context.Context, username, password string, remote netip.Addr) (Account, error) {
	f.mu.Lock()
	f.calls++
	f.seen = append(f.seen, remote)
	f.mu.Unlock()
	switch strings.ToLower(username) {
	case userOne:
		if password == passOne {
			return Account{Address: userOne, Tenant: "tnt_test", Mailbox: mbOne}, nil
		}
	case userTwo:
		if password == passTwo {
			return Account{Address: userTwo, Aliases: aliasesTwo, Tenant: "tnt_test", Mailbox: mbTwo}, nil
		}
	case userPaused:
		if password == passOne {
			return Account{}, &Refused{Reason: "mailbox_paused"}
		}
	case userDown:
		return Account{}, ErrUnavailable
	}
	return Account{}, ErrBadLogin
}

func (f *fakeAuth) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type testServer struct {
	*Server
	url   string
	auth  *fakeAuth
	logs  *syncBuffer
	waits *[]time.Duration
}

// newTestServer serves the handler on loopback. Waits are recorded, not slept.
func newTestServer(t *testing.T, change func(*Config)) *testServer {
	t.Helper()
	cfg := DefaultConfig()
	if change != nil {
		change(&cfg)
	}
	logs := &syncBuffer{}
	auth := &fakeAuth{}
	st, err := store.New(t.TempDir(), slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(cfg, auth, st, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	waits := &[]time.Duration{}
	srv.sleep = func(_ context.Context, d time.Duration) {
		mu.Lock()
		*waits = append(*waits, d)
		mu.Unlock()
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return &testServer{Server: srv, url: hs.URL, auth: auth, logs: logs, waits: waits}
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (r reply) json(t *testing.T) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(r.body, &v); err != nil {
		t.Fatalf("%v: %s", err, r.body)
	}
	return v
}

// call makes a request as the proxy would forward it (X-Forwarded-Proto: https) unless headers say otherwise; an
// empty user sends no credentials.
func (ts *testServer) call(t *testing.T, method, path, body, user, pass string, headers map[string]string) reply {
	t.Helper()
	req, err := http.NewRequest(method, ts.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: b}
}

// api posts a request as one@ and returns the decoded answer.
func (ts *testServer) api(t *testing.T, body string) (int, map[string]any) {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", body, userOne, passOne, nil)
	return r.status, r.json(t)
}

// responses are the methodResponses of an API answer.
func responses(t *testing.T, v map[string]any) [][]any {
	t.Helper()
	list, ok := v["methodResponses"].([]any)
	if !ok {
		t.Fatalf("%v", v)
	}
	var out [][]any
	for _, r := range list {
		out = append(out, r.([]any))
	}
	return out
}
