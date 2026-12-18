// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package exttest is the contract suite of the extension API (package ext, #1427 S2), which every extension can
// run, and an in-memory Host for an extension's own tests.
//
// Run checks an extension against the contract: its manifest is valid and built for this API's major version, it
// starts on a Host that holds it to the rules (only declared paths, protocols and calls; its own environment and
// settings namespace), it mounts its internal calls when it declares some, and it stops. It returns the started Host,
// whose ServeHTTP and ServeInternal reach what the extension mounted.
//
// HostContract checks a Host against the contract, call by call: the core runs it on its own Host and on this
// package's, so both keep the same rules.
package exttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Login is an account the Host's Logins know: the password that opens it, or the error every login for the name gets.
type Login struct {
	Password string
	Account  ext.Account
	Err      error
}

// Host is an in-memory ext.Host with the core's rules. Its fields set what the parts answer; set them before the
// extension starts.
type Host struct {
	// EnvVars is the environment Host.Env reads, by the full variable name (MK_EXT_<NAME>_<KEY>).
	EnvVars map[string]string
	// Accounts are the logins every declared protocol knows, by username.
	Accounts map[string]Login
	// SubmitErr is what Submit answers; Sent records each message it was given.
	SubmitErr error
	Sent      []ext.Submission
	// SendAs are the addresses each mailbox may send as.
	SendAs map[ext.Mailbox][]string
	// Dir are the directory's mailboxes, by tenant.
	Dir map[string][]ext.DirEntry
	// NoJMAP and NoInternal turn those parts off: their mounts answer ext.ErrUnavailable.
	NoJMAP, NoInternal bool

	// The stores (API 1.1): each part left nil answers ext.ErrUnavailable. Package ext/hosttest sets them to the
	// core's own stores in a temporary directory.
	MailStore     func(ext.Mailbox) (ext.Mail, error)
	CalendarStore ext.Calendars
	ContactStore  ext.Contacts
	VacationStore func(ext.Mailbox) (ext.Vacation, error)
	// SettingsStore, when not nil, keeps the settings in place of the Host's memory.
	SettingsStore func(mb ext.Mailbox, key string) (ext.Setting, error)
	// KeyBytes is what Key answers; nil is a key made for the Host.
	KeyBytes []byte

	m        ext.Manifest
	log      *slog.Logger
	logs     bytes.Buffer
	logMu    sync.Mutex
	mu       sync.Mutex
	starting bool
	paths    map[string]http.Handler
	internal http.Handler
	settings map[ext.Mailbox]map[string][]byte
	changes  []func(ext.Mailbox)
}

var _ ext.Host = (*Host)(nil)

// NewHost is a Host for an extension with manifest m, whose environment is env (full variable names), ready for its
// Start: mounts are taken until Started is called.
func NewHost(m ext.Manifest, env map[string]string) *Host {
	h := &Host{EnvVars: env, Accounts: map[string]Login{}, SendAs: map[ext.Mailbox][]string{}, Dir: map[string][]ext.DirEntry{},
		m: m, starting: true, paths: map[string]http.Handler{}, settings: map[ext.Mailbox]map[string][]byte{}}
	h.log = slog.New(slog.NewJSONHandler(&lockedWriter{w: &h.logs, mu: &h.logMu}, nil)).With("extension", m.Name)
	return h
}

// Started ends the Start: no mount is taken after it, as in the core.
func (h *Host) Started() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.starting = false
}

// Logs is what the extension logged, as JSON lines.
func (h *Host) Logs() string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return h.logs.String()
}

func (h *Host) hasInternal() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.internal != nil
}

// Paths are the mounted paths, sorted.
func (h *Host) Paths() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for p := range h.paths {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// ServeHTTP serves a request as the JMAP listener would: by the mounted paths, 404 for any other.
func (h *Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	h.mu.Lock()
	for p, handler := range h.paths {
		mux.Handle(p, handler)
	}
	h.mu.Unlock()
	mux.HandleFunc("/", http.NotFound)
	mux.ServeHTTP(w, r)
}

// ServeInternal serves a request as the internal port would for a request with the service token: a declared call at
// /internal/v1/ext/<name>/<call> reaches the mounted handler, anything else is 404.
func (h *Host) ServeInternal(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/internal/v1/ext/"+h.m.Name+"/")
	call, _, _ := strings.Cut(rest, "/")
	h.mu.Lock()
	handler := h.internal
	h.mu.Unlock()
	if !ok || handler == nil || !slices.Contains(h.m.Internal, call) {
		http.NotFound(w, r)
		return
	}
	handler.ServeHTTP(w, r)
}

func (h *Host) Logger() *slog.Logger { return h.log }

func (h *Host) Env(key string) string {
	name, ok := ext.EnvName(h.m.Name, key)
	if !ok {
		return ""
	}
	return h.EnvVars[name]
}

func (h *Host) MountHTTP(path string, handler http.Handler) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.starting:
		return ext.ErrUnavailable
	case handler == nil || !ext.ValidPath(path):
		return ext.ErrInvalid
	case !slices.Contains(h.m.Paths, path):
		return ext.ErrNotDeclared
	case h.NoJMAP:
		return ext.ErrUnavailable
	case h.paths[path] != nil:
		return ext.ErrInvalid
	}
	h.paths[path] = handler
	return nil
}

func (h *Host) MountInternal(handler http.Handler) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.starting:
		return ext.ErrUnavailable
	case handler == nil:
		return ext.ErrInvalid
	case len(h.m.Internal) == 0:
		return ext.ErrNotDeclared
	case h.NoInternal:
		return ext.ErrUnavailable
	case h.internal != nil:
		return ext.ErrInvalid
	}
	h.internal = handler
	return nil
}

func (h *Host) Logins(protocol string) (ext.Logins, error) {
	for _, p := range h.m.Protocols {
		if p.Name == protocol {
			return logins{h}, nil
		}
	}
	return nil, ext.ErrNotDeclared
}

type logins struct{ h *Host }

func (l logins) Check(_ context.Context, username, password string, _ netip.Addr) (ext.Account, error) {
	l.h.mu.Lock()
	login, ok := l.h.Accounts[username]
	l.h.mu.Unlock()
	switch {
	case !ok:
		return ext.Account{}, ext.ErrBadLogin
	case login.Err != nil:
		return ext.Account{}, login.Err
	case password != login.Password:
		return ext.Account{}, ext.ErrBadLogin
	}
	return login.Account, nil
}

func (h *Host) Settings(mb ext.Mailbox, key string) (ext.Setting, error) {
	if !validID(mb.Tenant) || !validID(mb.ID) || !ext.ValidKey(key) {
		return nil, ext.ErrInvalid
	}
	if h.SettingsStore != nil {
		return h.SettingsStore(mb, key)
	}
	return setting{h: h, mb: mb, key: key}, nil
}

func (h *Host) Mail(mb ext.Mailbox) (ext.Mail, error) {
	if !validID(mb.Tenant) || !validID(mb.ID) {
		return nil, ext.ErrInvalid
	}
	if h.MailStore == nil {
		return nil, ext.ErrUnavailable
	}
	return h.MailStore(mb)
}

func (h *Host) Calendars() (ext.Calendars, error) {
	if h.CalendarStore == nil {
		return nil, ext.ErrUnavailable
	}
	return h.CalendarStore, nil
}

func (h *Host) Contacts() (ext.Contacts, error) {
	if h.ContactStore == nil {
		return nil, ext.ErrUnavailable
	}
	return h.ContactStore, nil
}

func (h *Host) Vacation(mb ext.Mailbox) (ext.Vacation, error) {
	if !validID(mb.Tenant) || !validID(mb.ID) {
		return nil, ext.ErrInvalid
	}
	if h.VacationStore == nil {
		return nil, ext.ErrUnavailable
	}
	return h.VacationStore(mb)
}

func (h *Host) OnChange(f func(ext.Mailbox)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case !h.starting:
		return ext.ErrUnavailable
	case f == nil:
		return ext.ErrInvalid
	}
	h.changes = append(h.changes, f)
	return nil
}

// Changed tells the extension of a change of mb, as the core's stores do: every function OnChange was given is
// called.
func (h *Host) Changed(mb ext.Mailbox) {
	h.mu.Lock()
	fs := slices.Clone(h.changes)
	h.mu.Unlock()
	for _, f := range fs {
		f(mb)
	}
}

func (h *Host) Key() ([]byte, error) {
	if h.KeyBytes != nil {
		return bytes.Clone(h.KeyBytes), nil
	}
	return []byte("exttest-key-of-" + h.m.Name + "-for-tests-only-0123456789"), nil
}

type setting struct {
	h   *Host
	mb  ext.Mailbox
	key string
}

func (s setting) Read() ([]byte, error) {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	data, ok := s.h.settings[s.mb][s.key]
	if !ok {
		return nil, ext.ErrNoSetting
	}
	return bytes.Clone(data), nil
}

func (s setting) Write(data []byte) error {
	if len(data) > ext.MaxSetting {
		return ext.ErrInvalid
	}
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	if s.h.settings[s.mb] == nil {
		s.h.settings[s.mb] = map[string][]byte{}
	}
	s.h.settings[s.mb][s.key] = bytes.Clone(data)
	return nil
}

func (h *Host) Submit(_ context.Context, s ext.Submission) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(s.To) == 0 {
		return &ext.SubmitRefusal{Reply: "554 5.5.1 no recipients", Code: 554}
	}
	if h.SubmitErr != nil {
		return h.SubmitErr
	}
	h.Sent = append(h.Sent, s)
	return nil
}

func (h *Host) MaySendAs(viewer ext.Mailbox, address string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, a := range h.SendAs[viewer] {
		if strings.EqualFold(a, address) {
			return true
		}
	}
	return false
}

func (h *Host) Directory(tenant string) ext.Directory { return directory{h: h, tenant: tenant} }

type directory struct {
	h      *Host
	tenant string
}

func (d directory) Search(_ context.Context, query string, max int) ([]ext.DirEntry, error) {
	d.h.mu.Lock()
	defer d.h.mu.Unlock()
	var out []ext.DirEntry
	for _, e := range d.h.Dir[d.tenant] {
		if len(out) < max && strings.Contains(strings.ToLower(e.Address), strings.ToLower(query)) {
			out = append(out, e)
		}
	}
	return out, nil
}

// validID: a store id, a UUID in lower-case hex with its four hyphens, as the core's mailboxes have.
func validID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Run checks e against the contract and returns it started on a Host whose environment is env; it is stopped when the
// test ends, and Stop must succeed.
func Run(t testing.TB, e ext.Extension, env map[string]string) *Host {
	t.Helper()
	m := e.Manifest()
	if err := ext.CheckManifest(m); err != nil {
		t.Fatalf("the manifest: %v", err)
	}
	if err := ext.Compatible(m.API); err != nil {
		t.Fatalf("the API version: %v", err)
	}
	h := NewHost(m, env)
	ctx, cancel := context.WithCancel(context.Background())
	if err := e.Start(ctx, h); err != nil {
		cancel()
		t.Fatalf("Start: %v", err)
	}
	h.Started()
	t.Cleanup(func() {
		cancel()
		if err := e.Stop(context.Background()); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	if len(m.Internal) > 0 && !h.hasInternal() {
		t.Errorf("the manifest declares the internal calls %v, but Start mounted no internal handler", m.Internal)
	}
	for _, p := range m.Paths {
		if !slices.Contains(h.Paths(), p) {
			t.Errorf("the manifest declares the path %q, but Start did not mount it", p)
		}
	}
	// what was mounted is a handler that answers; a declared call that is not served would be a 404 from the host
	for _, p := range h.Paths() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code >= 500 {
			t.Errorf("the path %q answers %d to a GET", p, rec.Code)
		}
	}
	if h.MountHTTP("/exttest-undeclared", http.NotFoundHandler()) == nil {
		t.Error("a mount after Start was taken")
	}
	return h
}

// contractManifest is the manifest HostContract's Host is made for.
var contractManifest = ext.Manifest{
	Name: "contract", Version: "1.0.0", API: ext.API,
	Protocols: []ext.Protocol{{Name: "contractproto", Label: "Contract protocol"}},
	Paths:     []string{"/contract/"},
	Internal:  []string{"call"},
}

// HostContract checks a Host against the contract, call by call. newHost makes a Host, during its extension's Start,
// for an extension with manifest m and the environment env (full variable names). mb is a mailbox whose settings
// may be written.
func HostContract(t *testing.T, newHost func(m ext.Manifest, env map[string]string) ext.Host, mb ext.Mailbox) {
	env := map[string]string{"MK_EXT_CONTRACT_GREETING": "hello", "MK_MAIL_HOSTNAME": "core-only", "MK_EXT_OTHER_GREETING": "not-yours"}
	h := newHost(contractManifest, env)
	ok := func(name string, err error) {
		t.Helper()
		if err != nil && !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	is := func(name string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}

	t.Run("Logger", func(t *testing.T) {
		if h.Logger() == nil {
			t.Fatal("no logger")
		}
		h.Logger().Info("the contract suite logs a line")
	})
	t.Run("Env", func(t *testing.T) {
		if got := h.Env("GREETING"); got != "hello" {
			t.Errorf("GREETING: %q", got)
		}
		for _, key := range []string{"MAIL_HOSTNAME", "greeting", "", "../MK_MAIL_HOSTNAME", "A-B"} {
			if got := h.Env(key); got != "" {
				t.Errorf("%q reads %q outside the namespace", key, got)
			}
		}
	})
	t.Run("MountHTTP", func(t *testing.T) {
		is("an undeclared path", h.MountHTTP("/other/", http.NotFoundHandler()), ext.ErrNotDeclared)
		is("a path not of the form", h.MountHTTP("/../x", http.NotFoundHandler()), ext.ErrInvalid)
		is("a nil handler", h.MountHTTP("/contract/", nil), ext.ErrInvalid)
		ok("the declared path", h.MountHTTP("/contract/", http.NotFoundHandler()))
	})
	t.Run("MountInternal", func(t *testing.T) {
		is("a nil handler", h.MountInternal(nil), ext.ErrInvalid)
		ok("the internal calls", h.MountInternal(http.NotFoundHandler()))
	})
	t.Run("Logins", func(t *testing.T) {
		if _, err := h.Logins("imap"); !errors.Is(err, ext.ErrNotDeclared) {
			t.Errorf("a core protocol: %v", err)
		}
		l, err := h.Logins("contractproto")
		if err != nil || l == nil {
			t.Fatalf("the declared protocol: %v", err)
		}
		if _, err := l.Check(context.Background(), "nobody@example.com", "wrong", netip.Addr{}); err == nil {
			t.Error("an unknown login opened an account")
		}
	})
	t.Run("Settings", func(t *testing.T) {
		if _, err := h.Settings(mb, "../x"); !errors.Is(err, ext.ErrInvalid) {
			t.Errorf("a key not of the form: %v", err)
		}
		if _, err := h.Settings(ext.Mailbox{Tenant: "x", ID: "y"}, "state"); !errors.Is(err, ext.ErrInvalid) {
			t.Errorf("a mailbox not of the form: %v", err)
		}
		s, err := h.Settings(mb, "contract-state")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Read(); !errors.Is(err, ext.ErrNoSetting) {
			t.Errorf("a setting never written: %v", err)
		}
		if err := s.Write([]byte(`{"n":1}`)); err != nil {
			t.Fatal(err)
		}
		if data, err := s.Read(); err != nil || string(data) != `{"n":1}` {
			t.Errorf("read back: %q %v", data, err)
		}
		other, err := h.Settings(mb, "contract-other")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.Read(); !errors.Is(err, ext.ErrNoSetting) {
			t.Errorf("another key shares the document: %v", err)
		}
		if err := s.Write(make([]byte, ext.MaxSetting+1)); err == nil {
			t.Error("a setting over the limit was written")
		}
	})
	t.Run("Submit", func(t *testing.T) {
		err := h.Submit(context.Background(), ext.Submission{Account: ext.Account{Address: "nobody@example.com", Mailbox: mb}, From: "nobody@example.com"})
		var refusal *ext.SubmitRefusal
		if err == nil || !errors.As(err, &refusal) && !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("a message without recipients: %v", err)
		}
	})
	t.Run("MaySendAs", func(t *testing.T) {
		if h.MaySendAs(mb, "someone-else@example.com") {
			t.Error("a mailbox may send as one that granted nothing")
		}
	})
	t.Run("Directory", func(t *testing.T) {
		d := h.Directory(mb.Tenant)
		if d == nil {
			t.Fatal("no directory")
		}
		if _, err := d.Search(context.Background(), "x", 5); err != nil && !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("search: %v", err)
		}
	})
	// API 1.1: the stores
	bad := ext.Mailbox{Tenant: "x", ID: "y"}
	t.Run("Mail", func(t *testing.T) {
		if _, err := h.Mail(bad); !errors.Is(err, ext.ErrInvalid) {
			t.Errorf("a mailbox not of the form: %v", err)
		}
		m, err := h.Mail(mb)
		if errors.Is(err, ext.ErrUnavailable) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if m.Mailbox() != mb || m.Inbox() == "" {
			t.Errorf("the mailbox %v, its inbox %q", m.Mailbox(), m.Inbox())
		}
		if _, err := m.Messages("no-such-folder"); !errors.Is(err, ext.ErrNoFolder) {
			t.Errorf("a folder that is not there: %v", err)
		}
		if _, err := m.CheckFolderName("a*b"); !errors.Is(err, ext.ErrFolderName) {
			t.Errorf("a folder name outside the rules: %v", err)
		}
		msg, err := m.Append(m.Inbox(), strings.NewReader("Subject: contract\r\n\r\nhello\r\n"), time.Now(), ext.FlagSeen, nil)
		if err != nil {
			t.Fatal(err)
		}
		list, err := m.Messages(m.Inbox())
		if err != nil || len(list) != 1 || list[0].UID != msg.UID || list[0].Flags != ext.FlagSeen {
			t.Errorf("read back: %+v %v", list, err)
		}
		if _, err := m.SetFlags(m.Inbox(), msg.UID+1000, 0, nil); !errors.Is(err, ext.ErrNoMessage) {
			t.Errorf("a message that is not there: %v", err)
		}
	})
	t.Run("Calendars", func(t *testing.T) {
		c, err := h.Calendars()
		if errors.Is(err, ext.ErrUnavailable) {
			return
		}
		if err != nil || c == nil {
			t.Fatal(err)
		}
		acc := ext.Account{Address: "contract@example.com", Mailbox: mb}
		if _, err := c.Snapshot(acc); err != nil {
			t.Errorf("snapshot: %v", err)
		}
		if err := c.DestroyEvent(acc, "no-such-event", ext.PutOptions{}); !errors.Is(err, ext.ErrNotFound) {
			t.Errorf("an event that is not there: %v", err)
		}
	})
	t.Run("Contacts", func(t *testing.T) {
		c, err := h.Contacts()
		if errors.Is(err, ext.ErrUnavailable) {
			return
		}
		if err != nil || c == nil {
			t.Fatal(err)
		}
		if _, err := c.Snapshot(mb); err != nil {
			t.Errorf("snapshot: %v", err)
		}
		if err := c.DestroyCard(mb, "no-such-card"); !errors.Is(err, ext.ErrNotFound) {
			t.Errorf("a card that is not there: %v", err)
		}
	})
	t.Run("Vacation", func(t *testing.T) {
		if _, err := h.Vacation(bad); !errors.Is(err, ext.ErrInvalid) {
			t.Errorf("a mailbox not of the form: %v", err)
		}
		v, err := h.Vacation(mb)
		if errors.Is(err, ext.ErrUnavailable) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if r, err := v.Read(); err != nil || r.IsEnabled {
			t.Errorf("a reply never written: %+v %v", r, err)
		}
		text := "Back soon."
		if err := v.Write(ext.VacationReply{IsEnabled: true, TextBody: &text}); err != nil {
			t.Fatal(err)
		}
		if r, err := v.Read(); err != nil || !r.IsEnabled || r.TextBody == nil || *r.TextBody != text {
			t.Errorf("read back: %+v %v", r, err)
		}
	})
	t.Run("OnChange", func(t *testing.T) {
		if err := h.OnChange(nil); !errors.Is(err, ext.ErrInvalid) && !errors.Is(err, ext.ErrUnavailable) {
			t.Errorf("a nil function: %v", err)
		}
	})
	t.Run("Key", func(t *testing.T) {
		k, err := h.Key()
		if errors.Is(err, ext.ErrUnavailable) {
			return
		}
		again, err2 := h.Key()
		if err != nil || err2 != nil || len(k) < 32 || !bytes.Equal(k, again) {
			t.Errorf("the key: %d bytes, %v %v", len(k), err, err2)
		}
	})
}
