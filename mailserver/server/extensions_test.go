// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/example"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/exttest"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// lockedLog is the daemon's log, read while it writes.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// startWithExtensions runs the daemon with the control plane, JMAP and the extensions, until the test ends.
func startWithExtensions(t *testing.T, root string, exts ...ext.Extension) (listening, *lockedLog) {
	t.Helper()
	cp := fakeControlPlane(t)
	env := map[string]string{
		envHostname: "mx.example.com", envControlPlane: cp.URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTraceDir: off, envJMAPAddr: "127.0.0.1:0",
		"MK_EXT_EXAMPLE_GREETING": "Have a good day.",
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan listening, 1)
	done := make(chan int, 1)
	logs := &lockedLog{}
	go func() {
		done <- run(ctx, []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, func(k string) string { return env[k] }, io.Discard, logs, ready, exts...)
	}()
	var addrs listening
	select {
	case addrs = <-ready:
	case code := <-done:
		cancel()
		t.Fatalf("serve ended with %d: %s", code, logs.String())
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("serve did not start")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("serve exit %d: %s", code, logs.String())
			}
		case <-time.After(20 * time.Second):
			t.Error("serve did not stop")
		}
	})
	return addrs, logs
}

func httpGet(t *testing.T, url, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// broken mounts its path and then does not start: nothing of it may be served.
type broken struct{ stopped *bool }

func (broken) Manifest() ext.Manifest {
	return ext.Manifest{Name: "broken", Version: "0.1.0", API: ext.API, Paths: []string{"/broken/"}, Protocols: []ext.Protocol{{Name: "brokenproto", Label: "Broken"}}}
}
func (broken) Start(_ context.Context, h ext.Host) error {
	if err := h.MountHTTP("/broken/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "served") })); err != nil {
		return err
	}
	return errors.New("the broken extension cannot start")
}
func (b broken) Stop(context.Context) error { *b.stopped = true; return nil }

// The example extension in mk-mail (#1427 S2): it mounts a path on the JMAP listener, reads its environment, declares
// a protocol, answers an internal call and keeps its note in its settings namespace of the mailbox. mk-mail lists it
// at /internal/v1/extensions. An extension that does not start, and a second one of the same name, are left out.
func TestTheExampleExtensionInTheDaemon(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	stopped := false
	addrs, logs := startWithExtensions(t, root, example.New(), broken{&stopped}, example.New())
	smtpHello(t, addrs)

	if code, body := httpGet(t, "http://"+addrs.JMAP+"/example/hello", ""); code != 200 || body != "Hello from the example extension. Have a good day.\n" {
		t.Errorf("the example's path: %d %q", code, body)
	}
	if code, body := httpGet(t, "http://"+addrs.JMAP+"/broken/", ""); code != 404 || strings.Contains(body, "served") {
		t.Errorf("the path of an extension that did not start: %d %q", code, body)
	}
	if stopped {
		t.Error("Stop was called after a Start that failed")
	}

	code, body := httpGet(t, "http://"+addrs.Internal+"/internal/v1/extensions", testServiceToken)
	var list struct {
		API        string `json:"api"`
		Extensions []struct {
			Name      string `json:"name"`
			Version   string `json:"version"`
			API       string `json:"api"`
			Protocols []struct {
				Name, Label, Statement string
			} `json:"protocols"`
			Paths    []string `json:"paths"`
			Internal []string `json:"internal"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != 200 {
		t.Fatalf("%d %s %v", code, body, err)
	}
	if list.API != "1.2" || len(list.Extensions) != 1 {
		t.Fatalf("%s", body)
	}
	e := list.Extensions[0]
	if e.Name != "example" || e.Version != "1.0.0" || e.API != "1.2" || len(e.Protocols) != 1 || e.Protocols[0].Name != "example" ||
		e.Protocols[0].Label != "Example protocol" || e.Protocols[0].Statement == "" || len(e.Paths) != 1 || e.Paths[0] != "/example/" ||
		len(e.Internal) != 1 || e.Internal[0] != "note" {
		t.Errorf("%s", body)
	}
	if code, _ := httpGet(t, "http://"+addrs.Internal+"/internal/v1/extensions", "wrong"); code != 401 {
		t.Errorf("a wrong token: %d", code)
	}

	ids := `"tenant":"` + mbOne.Tenant + `","mailbox":"` + mbOne.ID + `"`
	if status, out := internalPost(t, addrs.Internal, "/internal/v1/ext/example/note", testServiceToken, "{"+ids+`,"text":"Remember the milk"}`); status != 200 || out["text"] != "Remember the milk" {
		t.Fatalf("the internal call: %d %v", status, out)
	}
	if status, out := internalPost(t, addrs.Internal, "/internal/v1/ext/example/note", testServiceToken, "{"+ids+"}"); status != 200 || out["text"] != "Remember the milk" {
		t.Fatalf("read back: %d %v", status, out)
	}
	// the note is the mailbox's setting ext-example-note, next to the core's settings
	p, err := store.Path(root, store.Loc{Kind: store.KindSetting, Mailbox: mbOne, Setting: "ext-example-note"})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(p); err != nil || string(data) != `{"text":"Remember the milk"}` {
		t.Errorf("the setting on disk: %q %v", data, err)
	}
	for _, path := range []string{"/internal/v1/ext/example/other", "/internal/v1/ext/broken/x", "/internal/v1/ext/nobody/note"} {
		if status, _ := internalPost(t, addrs.Internal, path, testServiceToken, "{}"); status != 404 {
			t.Errorf("%s: %d", path, status)
		}
	}
	if status, _ := internalPost(t, addrs.Internal, "/internal/v1/ext/example/note", "wrong", "{"+ids+"}"); status != 401 {
		t.Errorf("an internal call with a wrong token: %d", status)
	}

	l := logs.String()
	for _, want := range []string{`"msg":"an extension started","extension":"example"`, `"msg":"an extension is refused and not started","extension":"broken"`,
		"the broken extension cannot start", `"extensions":1`, "an extension of this name is registered already"} {
		if !strings.Contains(l, want) {
			t.Errorf("the log lacks %s:\n%s", want, l)
		}
	}
}

// An extension built for API 2.x is refused at start with a log line that says so; the daemon runs without it, and
// nothing of it is served or listed.
func TestAnExtensionBuiltForAPI2IsRefused(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs, logs := startWithExtensions(t, root, example.BuiltFor(ext.APIVersion{Major: 2, Minor: 1}))
	smtpHello(t, addrs)
	l := logs.String()
	for _, want := range []string{`"level":"ERROR","msg":"an extension is refused and not started","extension":"example"`, `"built_for_api":"2.1","api":"1.2"`,
		"built for API 2.1, this core serves API 1.2", `"extensions":0`} {
		if !strings.Contains(l, want) {
			t.Errorf("the log lacks %s:\n%s", want, l)
		}
	}
	if strings.Contains(l, "the example extension started") {
		t.Error("the refused extension's Start ran")
	}
	if code, _ := httpGet(t, "http://"+addrs.JMAP+"/example/hello", ""); code != 404 {
		t.Errorf("the refused extension's path: %d", code)
	}
	if code, body := httpGet(t, "http://"+addrs.Internal+"/internal/v1/extensions", testServiceToken); code != 200 || !strings.Contains(body, `"extensions":[]`) {
		t.Errorf("%d %s", code, body)
	}
}

func discardLog() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

type noDAVLogins struct{}

func (noDAVLogins) Authenticate(http.ResponseWriter, *http.Request) (caldav.Account, bool) {
	return caldav.Account{}, false
}

// The core's Host keeps the contract (package exttest), over today's mail store, calendars and address books, with
// the service token for the keys; and without the calendars, which then answer ErrUnavailable.
func TestTheCoreHostKeepsTheContract(t *testing.T) {
	st, err := store.New(t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	cst, err := caldav.OpenStorage(t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	cal, err := caldav.New(caldav.DefaultConfig(), noDAVLogins{}, nil, cst, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	bst, err := carddav.OpenStorage(t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	cards, err := carddav.NewDirect(bst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	mb := ext.Mailbox{Tenant: mbOne.Tenant, ID: mbOne.ID}
	t.Run("all parts", func(t *testing.T) {
		exttest.HostContract(t, func(m ext.Manifest, env map[string]string) ext.Host {
			h := &extHost{m: m, log: discardLog(), p: extParts{getenv: func(k string) string { return env[k] }, log: discardLog(), internal: true,
				store: st, cal: cal, cards: cards, secret: testServiceToken}}
			h.starting.Store(true)
			return h
		}, mb)
	})
	t.Run("without the calendars and the control plane", func(t *testing.T) {
		h := &extHost{m: ext.Manifest{Name: "bare"}, log: discardLog(), p: extParts{getenv: func(string) string { return "" }, log: discardLog(), store: st}}
		h.starting.Store(true)
		if _, err := h.Calendars(); !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("calendars: %v", err)
		}
		if _, err := h.Contacts(); !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("contacts: %v", err)
		}
		if _, err := h.Key(); !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("a key without the service token: %v", err)
		}
		h.starting.Store(false)
		if err := h.OnChange(func(ext.Mailbox) {}); !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("change notifications asked for after Start: %v", err)
		}
	})
}

// legacyExt claims settings and the key the core kept for it before it was an extension (ext.Legacy, API 1.2).
type legacyExt struct {
	name     string
	settings map[string]string
	key      bool
}

func (l legacyExt) Manifest() ext.Manifest {
	return ext.Manifest{Name: l.name, Version: "1.0.0", API: ext.API}
}
func (legacyExt) Start(context.Context, ext.Host) error { return nil }
func (legacyExt) Stop(context.Context) error            { return nil }
func (l legacyExt) LegacySettings() map[string]string   { return l.settings }
func (l legacyExt) LegacyKey() bool                     { return l.key }

// An extension that claims the key the core kept for it (ext.Legacy) gets the service token itself, which keyed what
// the core handed out for it before, so what it handed out stays good; every other extension's key is its own,
// derived from the token, and none is the token.
func TestALegacyKeyIsTheServiceToken(t *testing.T) {
	key := func(name string) []byte {
		t.Helper()
		h := &extHost{m: ext.Manifest{Name: name}, p: extParts{secret: testServiceToken}}
		k, err := h.Key()
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if string(key("oldkey")) == testServiceToken {
		t.Fatal("an extension had the service token before it claimed it (the test would not bite)")
	}
	knowLegacy([]ext.Extension{legacyExt{name: "oldkey", key: true}}, discardLog())
	if string(key("oldkey")) != testServiceToken {
		t.Fatal("the claiming extension's key is not the service token")
	}
	a, b := key("example"), key("other")
	if len(a) < 32 || string(a) == testServiceToken || string(a) == string(b) || string(a) != string(key("example")) {
		t.Fatalf("the derived keys: %x %x", a, b)
	}
}

// An extension's calls are served at /internal/v1/ext/<name>/ only: the core keeps no alias of its own for any, and a
// path outside it is 404 whether or not the extension is there.
func TestOnlyTheExtensionsPathServesItsCalls(t *testing.T) {
	call := func(x *extensions, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+testServiceToken)
		x.handler(testServiceToken).ServeHTTP(w, r)
		return w
	}
	var seen []string
	internal := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = append(seen, r.URL.Path) })
	x := &extensions{started: []*startedExt{{m: ext.Manifest{Name: "sample", Internal: []string{"devices", "remove"}}, internal: internal}}}
	if w := call(x, "/internal/v1/ext/sample/devices"); w.Code != http.StatusOK {
		t.Fatalf("the extension's path: %d", w.Code)
	}
	for _, p := range []string{"/internal/v1/sample/devices", "/internal/v1/ext/sample/other", "/internal/v1/ext/other/devices"} {
		if w := call(x, p); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if strings.Join(seen, " ") != "/internal/v1/ext/sample/devices" {
		t.Fatalf("%v", seen)
	}
	w := httptest.NewRecorder()
	x.handler(testServiceToken).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/internal/v1/ext/sample/devices", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("without the token: %d", w.Code)
	}
}

// A built-in extension's protocol is known to the control plane's client from the start, before any login and
// whether or not the extension starts, so a mailbox that has it on logs in over it. Before (since #1427 S4) the
// mailbox is read without that protocol: its logins over the core's protocols go on, one over the extension's is
// refused.
func TestAnExtensionsProtocolIsKnownBeforeTheFirstLogin(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
			`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["imap","knownproto"],"state":"active","accepts_mail":true,"aliases":[]}`)
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	login := func(protocol string) (controlplane.Mailbox, error) {
		return client.Auth(context.Background(), "one@example.com", "mailkern-test-pw", protocol, "192.0.2.7")
	}
	if m, err := login("imap"); err != nil || m.Allows("knownproto") {
		t.Fatalf("before the extension was registered, over IMAP: %+v %v", m, err)
	}
	if _, err := login("knownproto"); err == nil {
		t.Fatal("a login over a protocol nobody declared was taken (the test would not bite)")
	}
	knowProtocols([]ext.Extension{knownExt{}})
	if m, err := login("knownproto"); err != nil || !m.Allows("knownproto") {
		t.Fatalf("after the extension was registered: %+v %v", m, err)
	}
}

// knownExt declares a protocol and never starts.
type knownExt struct{}

func (knownExt) Manifest() ext.Manifest {
	return ext.Manifest{Name: "known", Version: "1.0.0", API: ext.API, Protocols: []ext.Protocol{{Name: "knownproto", Label: "Known"}}}
}
func (knownExt) Start(context.Context, ext.Host) error { return errors.New("it never starts") }
func (knownExt) Stop(context.Context) error             { return nil }

// A setting the core kept for an extension before it was one, claimed through ext.Legacy, is the extension's key, so
// what devices set up before keep (section 6 of the plan). A claim of one of the core's own settings is refused with
// a log line, and the key stays in the extension's own namespace.
func TestALegacySettingIsTheExtensionsKey(t *testing.T) {
	st, err := store.New(t.TempDir(), discardLog())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSetting(mbOne, "oldstate", []byte(`{}`)); err == nil {
		t.Fatal("a setting no extension claimed was written (the test would not bite)")
	}
	var logs strings.Builder
	knowLegacy([]ext.Extension{
		legacyExt{name: "oldstate", settings: map[string]string{"state": "oldstate"}},
		legacyExt{name: "grabber", settings: map[string]string{"state": "vacation"}},
	}, slog.New(slog.NewJSONHandler(&logs, nil)))
	if !strings.Contains(logs.String(), `"extension":"grabber"`) {
		t.Fatalf("the claim of a core setting was not refused: %s", logs.String())
	}
	if err := st.WriteSetting(mbOne, "oldstate", []byte(`{"devices":{"d1":{}}}`)); err != nil {
		t.Fatal(err)
	}
	mb := ext.Mailbox{Tenant: mbOne.Tenant, ID: mbOne.ID}
	if err := st.WriteSetting(mbOne, "vacation", []byte(`{"on":false}`)); err != nil {
		t.Fatal(err)
	}
	g, _ := (&extHost{m: ext.Manifest{Name: "grabber"}, p: extParts{store: st}}).Settings(mb, "state")
	if _, err := g.Read(); !errors.Is(err, ext.ErrNoSetting) {
		t.Fatalf("an extension reads a core setting it claimed: %v", err)
	}
	as := &extHost{m: ext.Manifest{Name: "oldstate"}, p: extParts{store: st}}
	s, err := as.Settings(mb, "state")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := s.Read(); err != nil || string(data) != `{"devices":{"d1":{}}}` {
		t.Fatalf("the device state written before: %q %v", data, err)
	}
	// another extension's "state" is its own
	other := &extHost{m: ext.Manifest{Name: "example"}, p: extParts{store: st}}
	s, _ = other.Settings(mb, "state")
	if _, err := s.Read(); !errors.Is(err, ext.ErrNoSetting) {
		t.Fatalf("another extension reads the device state: %v", err)
	}
}

// An extension's logins ask the control plane with its own protocol, once the daemon allowed it; the answers map to
// the ext errors. Without the control plane no mailbox has the protocol on.
func TestExtensionLoginsAskTheControlPlane(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case !strings.Contains(string(body), `"protocol":"loginsproto"`):
			w.WriteHeader(400)
		case strings.Contains(string(body), `"username":"one@example.com"`):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
				`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["loginsproto"],"state":"active","accepts_mail":true,"aliases":["alias@example.com"]}`)
		case strings.Contains(string(body), `"username":"off@example.com"`):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"type":"x","title":"x","status":403,"code":"protocol_not_allowed"}`)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"bad_login"}`)
		}
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	h := &extHost{m: ext.Manifest{Name: "logins", Protocols: []ext.Protocol{{Name: "loginsproto", Label: "L"}}}, p: extParts{client: client}}
	l, err := h.Logins("loginsproto")
	if err != nil {
		t.Fatal(err)
	}
	ctx, ip := context.Background(), netip.MustParseAddr("192.0.2.7")
	if _, err := l.Check(ctx, "one@example.com", "mailkern-test-pw", ip); !errors.Is(err, ext.ErrUnavailable) {
		t.Fatalf("a protocol the daemon did not allow: %v", err)
	}
	controlplane.AllowProtocol("loginsproto")
	acc, err := l.Check(ctx, "one@example.com", "mailkern-test-pw", ip)
	if err != nil || acc.Address != "one@example.com" || acc.Mailbox != (ext.Mailbox{Tenant: mbOne.Tenant, ID: mbOne.ID}) || len(acc.Aliases) != 1 {
		t.Fatalf("%+v %v", acc, err)
	}
	for user, want := range map[string]error{"off@example.com": ext.ErrNotOn, "two@example.com": ext.ErrBadLogin} {
		if _, err := l.Check(ctx, user, "mailkern-test-pw", ip); !errors.Is(err, want) {
			t.Errorf("%s: %v", user, err)
		}
	}
	if _, err := h.Logins("imap"); !errors.Is(err, ext.ErrNotDeclared) {
		t.Errorf("a protocol not declared: %v", err)
	}
	none := &extHost{m: h.m}
	l, _ = none.Logins("loginsproto")
	if _, err := l.Check(ctx, "one@example.com", "mailkern-test-pw", ip); !errors.Is(err, ext.ErrNotOn) {
		t.Errorf("without the control plane: %v", err)
	}
}
