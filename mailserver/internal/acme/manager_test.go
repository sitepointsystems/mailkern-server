package acme

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "acme"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newManager(t *testing.T, s *setup, store *Store, now *clock) (*Manager, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	m, err := NewManager(ManagerConfig{Store: store, Names: names, Responder: s.responder, Log: slog.New(slog.NewJSONHandler(logs, nil)),
		Client: Config{DirectoryURL: s.ca.url("/dir"), AgreeTerms: true, HTTPClient: s.ca.srv.Client(), PollInterval: 5 * time.Millisecond},
		Now:    now.Now, Backoff: time.Second, MinWait: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return m, logs
}

func TestStoreKeepsTheAccountKey(t *testing.T) {
	store := newStore(t)
	k1, made, err := store.AccountKey()
	if err != nil || !made {
		t.Fatalf("%v %v", made, err)
	}
	k2, made, err := store.AccountKey()
	if err != nil || made || !k1.Equal(k2) {
		t.Fatalf("%v %v", made, err)
	}
	info, _ := os.Stat(filepath.Join(store.Dir, accountFile))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("%v", info.Mode())
	}
	// A key others can read is refused, not used.
	if err := os.Chmod(filepath.Join(store.Dir, accountFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AccountKey(); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("%v", err)
	}
	// So is a link in its place.
	if err := os.Remove(filepath.Join(store.Dir, accountFile)); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(store.Dir, accountFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AccountKey(); err == nil {
		t.Fatal("followed a link")
	}
	// Nothing but our files is left behind.
	entries, _ := os.ReadDir(store.Dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("left %s", e.Name())
		}
	}
}

func TestOpenRefusesABadDirectory(t *testing.T) {
	for _, dir := range []string{"", "relative/acme", "/tmp/../tmp/acme"} {
		if _, err := Open(dir); err == nil {
			t.Fatalf("%q", dir)
		}
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(open); err == nil {
		t.Fatal("a directory others can read")
	}
}

// The manager orders the first certificate, serves it through GetCertificate, keeps it across a restart and
// renews it with a new key once it is due.
func TestManagerOrdersServesAndRenews(t *testing.T) {
	s := newSetup(t)
	store := newStore(t)
	now := &clock{now: time.Now()}
	m, logs := newManager(t, s, store, now)
	if m.Ready() {
		t.Fatal("ready without a certificate")
	}
	if _, err := m.GetCertificate(nil); err == nil {
		t.Fatal("a certificate before the first order")
	}
	if st := m.Status(); st.State != "none" || !st.Alarm {
		t.Fatalf("%+v", st)
	}
	if _, err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := m.GetCertificate(nil)
	if err != nil || !m.Ready() {
		t.Fatal(err)
	}
	st := m.Status()
	if st.State != "ok" || st.Alarm || st.DaysLeft < 88 || st.Renewals != 1 || !st.RenewAt.Before(st.NotAfter) {
		t.Fatalf("%+v", st)
	}
	// Not due: the next round only says when to look again, and the CA is not asked.
	posts := len(s.ca.posts)
	if wait, err := m.Renew(ctx); err != nil || wait <= 0 || len(s.ca.posts) != posts {
		t.Fatalf("%v %v %d", wait, err, len(s.ca.posts)-posts)
	}

	// A restart loads it from the store without the CA.
	m2, _ := newManager(t, s, store, now)
	again, err := m2.GetCertificate(nil)
	if err != nil || !bytes.Equal(again.Certificate[0], first.Certificate[0]) || len(s.ca.posts) != posts {
		t.Fatalf("%v", err)
	}

	// 61 days on, 29 left: due.
	now.add(61 * 24 * time.Hour)
	if _, err := m2.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	renewed, _ := m2.GetCertificate(nil)
	if bytes.Equal(renewed.Certificate[0], first.Certificate[0]) || renewed.PrivateKey.(*ecdsa.PrivateKey).Equal(first.PrivateKey) {
		t.Fatal("not renewed with a new key")
	}
	if !strings.Contains(logs.String(), "acme account key made") {
		t.Fatal(logs.String())
	}
	// The status never holds key material.
	data, _ := json.Marshal(m2.Status())
	if bytes.Contains(data, []byte("PRIVATE")) || bytes.Contains(data, []byte("BEGIN")) {
		t.Fatalf("%s", data)
	}
}

// A failed round keeps the certificate in use, says so, and waits longer each time.
func TestManagerBacksOffAndKeepsServing(t *testing.T) {
	s := newSetup(t)
	store := newStore(t)
	now := &clock{now: time.Now()}
	m, logs := newManager(t, s, store, now)
	if _, err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	served, _ := m.GetCertificate(nil)
	now.add(80 * 24 * time.Hour) // 10 days left: due, and past the alarm
	s.ca.wrongKeyAuth = true
	var waits []time.Duration
	for range 3 {
		wait, err := m.Renew(ctx)
		if err == nil {
			t.Fatal("the challenge should fail")
		}
		waits = append(waits, wait)
	}
	if waits[0] != time.Second || waits[1] != 2*time.Second || waits[2] != 4*time.Second {
		t.Fatalf("%v", waits)
	}
	still, err := m.GetCertificate(nil)
	if err != nil || still != served {
		t.Fatal("the certificate in use was dropped")
	}
	st := m.Status()
	if st.State != "failing" || !st.Alarm || st.Failures != 3 || !strings.Contains(st.LastError, "not proved") || st.DaysLeft > 10 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(logs.String(), "acme certificate not renewed") {
		t.Fatal(logs.String())
	}
	s.ca.wrongKeyAuth = false
	if _, err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	// Proved again: the new certificate is served and the failure is over. (The test CA issues by the real clock, so the
	// days left are measured against the moved one here and say nothing.)
	if st := m.Status(); st.State != "ok" || st.LastError != "" || st.Renewals != 2 {
		t.Fatalf("%+v", st)
	}
	if now, _ := m.GetCertificate(nil); now == served {
		t.Fatal("the renewed certificate is not served")
	}
}

// A stored certificate for other names or past its end is not served; the first round replaces it.
func TestManagerReplacesAStoredCertificateItCannotUse(t *testing.T) {
	s := newSetup(t)
	store := newStore(t)
	now := &clock{now: time.Now()}
	m, _ := newManager(t, s, store, now)
	if _, err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	other, err := NewManager(ManagerConfig{Store: store, Names: []string{"other.mailkern.example"}, Responder: s.responder,
		Log: slog.New(slog.NewJSONHandler(logs, nil)), Client: Config{DirectoryURL: s.ca.url("/dir"), AgreeTerms: true, HTTPClient: s.ca.srv.Client()}})
	if err != nil || other.Ready() || !strings.Contains(logs.String(), "not usable") {
		t.Fatalf("%v %s", err, logs.String())
	}
	if err := os.WriteFile(filepath.Join(store.Dir, bundleFile), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	m3, _ := newManager(t, s, store, now)
	if m3.Ready() {
		t.Fatal("a damaged file is served")
	}
}

// Every listener that uses TLSConfig gets the current certificate at its next handshake, without a restart.
func TestTLSConfigServesTheCurrentCertificate(t *testing.T) {
	s := newSetup(t)
	now := &clock{now: time.Now()}
	m, _ := newManager(t, s, newStore(t), now)
	roots := x509.NewCertPool()
	roots.AddCert(s.ca.caCert)
	handshake := func() (*x509.Certificate, error) {
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		srv := tls.Server(a, m.TLSConfig())
		go func() { _ = srv.Handshake() }()
		c := tls.Client(b, &tls.Config{RootCAs: roots, ServerName: "mail.mailkern.example", MinVersion: tls.VersionTLS12})
		if err := c.Handshake(); err != nil {
			return nil, err
		}
		return c.ConnectionState().PeerCertificates[0], nil
	}
	if _, err := handshake(); err == nil {
		t.Fatal("a handshake without a certificate")
	}
	if _, err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	c1, err := handshake()
	if err != nil {
		t.Fatal(err)
	}
	now.add(61 * 24 * time.Hour)
	if _, err := m.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	c2, err := handshake()
	if err != nil || c2.SerialNumber.Cmp(c1.SerialNumber) == 0 {
		t.Fatalf("the renewed certificate is not served: %v", err)
	}
}

func TestWindows(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		life         time.Duration
		renew, alarm time.Duration // before the end
	}{
		{90 * 24 * time.Hour, RenewBefore, AlarmBefore},
		{45 * 24 * time.Hour, 15 * 24 * time.Hour, 7*24*time.Hour + 12*time.Hour},
		{6 * 24 * time.Hour, 2 * 24 * time.Hour, 24 * time.Hour},
	} {
		renewAt, alarmAt := windows(start, start.Add(tc.life))
		if start.Add(tc.life).Sub(renewAt) != tc.renew || start.Add(tc.life).Sub(alarmAt) != tc.alarm {
			t.Fatalf("%v: %v %v", tc.life, start.Add(tc.life).Sub(renewAt), start.Add(tc.life).Sub(alarmAt))
		}
	}
}

func TestNewManagerRefusesBadSettings(t *testing.T) {
	store := newStore(t)
	good := ManagerConfig{Store: store, Names: names, Responder: NewResponder(), Log: slog.Default(),
		Client: Config{DirectoryURL: "https://acme.example/dir", AgreeTerms: true}}
	for name, change := range map[string]func(*ManagerConfig){
		"no store":     func(c *ManagerConfig) { c.Store = nil },
		"no responder": func(c *ManagerConfig) { c.Responder = nil },
		"no names":     func(c *ManagerConfig) { c.Names = nil },
		"bad name":     func(c *ManagerConfig) { c.Names = []string{"*.mailkern.example"} },
		"repeated":     func(c *ManagerConfig) { c.Names = []string{"mx.mailkern.example", "mx.mailkern.example"} },
		"terms":        func(c *ManagerConfig) { c.Client.AgreeTerms = false },
	} {
		c := good
		change(&c)
		if _, err := NewManager(c); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := NewManager(good); err != nil {
		t.Fatal(err)
	}
}

func FuzzParseBundle(f *testing.F) {
	key := newKey(f)
	caKey := newKey(f)
	ca := selfSigned(f, caKey, caKey, nil, nil, time.Now().Add(48*time.Hour))
	leaf := selfSigned(f, key, caKey, ca, names, time.Now().Add(24*time.Hour))
	cert, err := ParseChain(pemOf(leaf, ca), &key.PublicKey, names, time.Now())
	if err != nil {
		f.Fatal(err)
	}
	good, err := EncodeBundle(key, cert)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add(pemOf(leaf, ca))
	now := time.Now()
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := ParseBundle(data, names, now)
		if err != nil {
			return
		}
		if !b.Cert.Leaf.PublicKey.(*ecdsa.PublicKey).Equal(b.Key.Public()) {
			t.Fatal("a bundle whose key is not the certificate's")
		}
	})
}
