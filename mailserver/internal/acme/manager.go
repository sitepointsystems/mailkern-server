package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// The manager (M1.21): it keeps one certificate for the mail host names, serves it to every TLS listener through
// GetCertificate, and renews it in time (docs/MAILSERVER.md section 6, "Certificates"):
//
//   - At start it loads the stored certificate when it is still valid for the names; otherwise the first round
//     orders one. Until a certificate is there, GetCertificate fails and SMTP does not offer STARTTLS (Ready).
//   - It renews RenewBefore (30 days) before expiry, or a third of the lifetime before for a short-lived
//     certificate, with a new key each time. The new certificate is stored first, then served: the listeners
//     take it at their next handshake, without a restart.
//   - A failed round waits Backoff, doubling to MaxBackoff, so the CA's limits on failed validations are kept.
//   - Status has an alarm AlarmBefore (14 days) before expiry, or a sixth of the lifetime, and while there is none.

// Timing.
const (
	RenewBefore = 30 * 24 * time.Hour
	AlarmBefore = 14 * 24 * time.Hour
	Backoff     = 15 * time.Minute
	MaxBackoff  = 12 * time.Hour
	MaxSleep    = 12 * time.Hour // a healthy manager still looks every 12 hours
	MinSleep    = time.Minute
	OrderBudget = 10 * time.Minute // one order, from newOrder to the chain
)

// ManagerConfig is the manager's settings.
type ManagerConfig struct {
	Store     *Store
	Names     []string
	Client    Config // AccountKey is filled in from the store
	Responder *Responder
	Log       *slog.Logger
	// Now and the waits are set by tests only.
	Now     func() time.Time
	Backoff time.Duration
	MinWait time.Duration
}

// CertStatus is the certificate's state for /healthz.
type CertStatus struct {
	State     string    `json:"state"` // "ok", "none" (none yet), "failing" (the last round failed)
	Names     []string  `json:"names"`
	NotAfter  time.Time `json:"not_after,omitzero"`
	RenewAt   time.Time `json:"renew_at,omitzero"`
	DaysLeft  int       `json:"days_left"`
	Alarm     bool      `json:"alarm"` // close to expiry, or no certificate
	Renewals  uint64    `json:"renewals"`
	Failures  uint64    `json:"failures"`
	LastError string    `json:"last_error,omitempty"`
}

// Manager keeps the certificate.
type Manager struct {
	cfg    ManagerConfig
	client *Client
	now    func() time.Time

	current atomic.Pointer[tls.Certificate]
	mu      sync.Mutex
	leaf    *Certificate
	st      CertStatus
	fails   int
}

// NewManager opens the account key (made on first use) and loads the stored certificate. It does not call the CA.
func NewManager(cfg ManagerConfig) (*Manager, error) {
	if cfg.Store == nil || cfg.Responder == nil || cfg.Log == nil {
		return nil, errors.New("acme: the store, the responder and the log are required")
	}
	if len(cfg.Names) == 0 || len(cfg.Names) > MaxNames {
		return nil, fmt.Errorf("acme: 1 to %d names", MaxNames)
	}
	for i, n := range cfg.Names {
		if !ValidName(n) || slices.Contains(cfg.Names[:i], n) {
			return nil, fmt.Errorf("acme: a bad or repeated name %q", printable(n, 80))
		}
	}
	key, made, err := cfg.Store.AccountKey()
	if err != nil {
		return nil, err
	}
	if made {
		cfg.Log.Info("acme account key made", "dir", cfg.Store.Dir)
	}
	cfg.Client.AccountKey = key
	if cfg.Client.Log == nil {
		cfg.Client.Log = cfg.Log
	}
	client, err := New(cfg.Client)
	if err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, client: client, now: cfg.Now, st: CertStatus{State: "none", Names: slices.Clone(cfg.Names), Alarm: true}}
	if m.now == nil {
		m.now = time.Now
	}
	b, err := cfg.Store.LoadBundle(cfg.Names, m.now())
	switch {
	case err == nil:
		if err := m.use(b); err != nil {
			return nil, err
		}
		cfg.Log.Info("acme certificate loaded", "names", cfg.Names, "not_after", b.Cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	case errors.Is(err, os.ErrNotExist):
		cfg.Log.Info("acme no certificate yet; the first round orders one", "names", cfg.Names)
	default:
		// A stored certificate that is expired, for other names or damaged is replaced, not served.
		cfg.Log.Warn("acme stored certificate not usable; the first round orders a new one", "error", err.Error())
	}
	return m, nil
}

// use makes b the certificate served.
func (m *Manager) use(b *Bundle) error {
	tc := &tls.Certificate{Certificate: b.Cert.Chain, PrivateKey: b.Key, Leaf: b.Cert.Leaf}
	m.current.Store(tc)
	m.mu.Lock()
	m.leaf = b.Cert
	m.mu.Unlock()
	return nil
}

// GetCertificate is tls.Config.GetCertificate: the current certificate, for any name the client asks.
func (m *Manager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c := m.current.Load(); c != nil {
		return c, nil
	}
	return nil, errors.New("acme: no certificate yet")
}

// Ready reports whether there is a certificate to serve.
func (m *Manager) Ready() bool { return m.current.Load() != nil }

// TLSConfig is the config every mail listener uses: the current certificate, TLS 1.2 at least.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{GetCertificate: m.GetCertificate, MinVersion: tls.VersionTLS12}
}

// windows are when to renew and when to raise the alarm for a certificate valid from notBefore to notAfter.
func windows(notBefore, notAfter time.Time) (renewAt, alarmAt time.Time) {
	life := notAfter.Sub(notBefore)
	return notAfter.Add(-min(RenewBefore, life/3)), notAfter.Add(-min(AlarmBefore, life/6))
}

// Status reports the certificate.
func (m *Manager) Status() CertStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.st
	st.Names = slices.Clone(st.Names)
	if m.leaf == nil {
		st.Alarm = true
		return st
	}
	now := m.now()
	renewAt, alarmAt := windows(m.leaf.Leaf.NotBefore, m.leaf.Leaf.NotAfter)
	st.NotAfter, st.RenewAt = m.leaf.Leaf.NotAfter.UTC(), renewAt.UTC()
	st.DaysLeft = int(m.leaf.Leaf.NotAfter.Sub(now) / (24 * time.Hour))
	st.Alarm = !now.Before(alarmAt)
	if st.State == "none" {
		st.State = "ok"
	}
	return st
}

// due reports whether a round should order a certificate now, and otherwise how long to wait.
func (m *Manager) due() (bool, time.Duration) {
	m.mu.Lock()
	leaf := m.leaf
	m.mu.Unlock()
	if leaf == nil {
		return true, 0
	}
	now := m.now()
	renewAt, _ := windows(leaf.Leaf.NotBefore, leaf.Leaf.NotAfter)
	if !now.Before(renewAt) {
		return true, 0
	}
	return false, min(renewAt.Sub(now), MaxSleep)
}

// Renew does one round: it orders a certificate when one is due and returns what to wait before the next round.
func (m *Manager) Renew(ctx context.Context) (time.Duration, error) {
	due, wait := m.due()
	if !due {
		return max(wait, m.minWait()), nil
	}
	err := m.order(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		m.fails++
		m.st.Failures++
		m.st.State, m.st.LastError = "failing", err.Error()
		backoff := m.cfg.Backoff
		if backoff <= 0 {
			backoff = Backoff
		}
		for i := 1; i < m.fails && backoff < MaxBackoff; i++ {
			backoff *= 2
		}
		backoff = min(backoff, MaxBackoff)
		m.cfg.Log.Error("acme certificate not renewed; tried again later", "error", err.Error(), "consecutive_failures", m.fails, "next_in", backoff.String())
		return backoff, err
	}
	m.fails = 0
	m.st.Renewals++
	m.st.State, m.st.LastError = "ok", ""
	return m.minWait(), nil
}

func (m *Manager) minWait() time.Duration {
	if m.cfg.MinWait > 0 {
		return m.cfg.MinWait
	}
	return MinSleep
}

func (m *Manager) order(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, OrderBudget)
	defer cancel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("acme: %w", err)
	}
	cert, err := m.client.Obtain(ctx, m.cfg.Names, key, m.cfg.Responder)
	if err != nil {
		return err
	}
	// Stored first: a certificate served but not stored would be ordered again at the next start.
	if err := m.cfg.Store.SaveBundle(key, cert); err != nil {
		return err
	}
	if err := m.use(&Bundle{Key: key, Cert: cert}); err != nil {
		return err
	}
	m.cfg.Log.Info("acme certificate in use", "names", m.cfg.Names, "not_after", cert.Leaf.NotAfter.UTC().Format(time.RFC3339))
	return nil
}

// Run renews until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	for {
		wait, _ := m.Renew(ctx)
		if ctx.Err() != nil {
			return
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
