package jmapd

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Account is a mailbox a login opened.
type Account struct {
	Address string
	// Aliases are the mailbox's other addresses (M5.2b): each is an Identity, a sender the account may use.
	Aliases []string
	Tenant  string // the tenant's public id or store id, for logs only
	Mailbox store.Mailbox
}

// Authenticator checks a login: the mailbox file or the control plane (protocol "jmap"), adapted by the daemon.
// It never logs the password.
type Authenticator interface {
	Authenticate(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// The answers an Authenticator gives besides an account. Any other error counts as ErrUnavailable.
var (
	// ErrBadLogin: the address or the password is wrong (401).
	ErrBadLogin = errors.New("jmapd: the address or the password is wrong")
	// ErrUnavailable: the login could not be checked now (503); it does not count as a failure.
	ErrUnavailable = errors.New("jmapd: logins cannot be checked now")
)

// Refused is a right password whose mailbox may not log in now: its tenant suspended, the mailbox paused or JMAP
// not allowed for it (403). Reason is for the log.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "jmapd: login refused: " + r.Reason }

// Limits of a login's parts.
const (
	maxUsername   = 254
	maxPassword   = 1024
	maxAuthHeader = 8 + (maxUsername+1+maxPassword+2)/3*4 // "Basic " and the base64 of "user:password"
	authTimeout   = 10 * time.Second
)

// basicAuth reads "Authorization: Basic …" (RFC 7617). ok is false when it is missing or not in that form.
func basicAuth(r *http.Request) (user, pass string, ok bool) {
	h := r.Header.Values("Authorization")
	if len(h) != 1 || len(h[0]) > maxAuthHeader {
		return "", "", false
	}
	scheme, enc, found := strings.Cut(h[0], " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil || !utf8.Valid(raw) {
		return "", "", false
	}
	user, pass, found = strings.Cut(string(raw), ":")
	if !found || user == "" || pass == "" || len(user) > maxUsername || len(pass) > maxPassword {
		return "", "", false
	}
	for _, c := range user {
		if c <= ' ' || c == 0x7f {
			return "", "", false
		}
	}
	return user, pass, true
}

// clientAddr is the client's address: the last address in X-Forwarded-For, which the proxy appends, or the
// connection's. The proxy is the only way in from outside, so the last entry is the one it saw.
func clientAddr(r *http.Request) netip.Addr {
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		last := xff[len(xff)-1]
		if i := strings.LastIndexByte(last, ','); i >= 0 {
			last = last[i+1:]
		}
		if a, err := netip.ParseAddr(strings.TrimSpace(last)); err == nil {
			return a.Unmap()
		}
	}
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().Unmap()
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if a, err := netip.ParseAddr(host); err == nil {
			return a.Unmap()
		}
	}
	return netip.Addr{}
}

// sourceKey is the unit the per-source limit counts: an IPv4 address or an IPv6 /64.
func sourceKey(a netip.Addr) (netip.Prefix, bool) {
	if !a.IsValid() {
		return netip.Prefix{}, false
	}
	if a.Is4() {
		return netip.PrefixFrom(a, 32), true
	}
	p, err := a.WithZone("").Prefix(64)
	return p, err == nil
}

// failures counts failed logins per key in a window, bounded by max keys: when full, ended windows are dropped;
// if it is still full, a new key's failure is not counted (each failure still waits AuthFailureDelay).
type failures[K comparable] struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	max    int
	m      map[K]*failureState
}

type failureState struct {
	start time.Time
	n     int
}

func newFailures[K comparable](limit int, window time.Duration, max int) *failures[K] {
	return &failures[K]{limit: limit, window: window, max: max, m: map[K]*failureState{}}
}

// over reports whether key has used up its failed logins.
func (f *failures[K]) over(key K, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.m[key]
	if !ok {
		return false
	}
	if now.Sub(st.start) >= f.window {
		delete(f.m, key)
		return false
	}
	return st.n >= f.limit
}

func (f *failures[K]) fail(key K, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.m[key]
	if ok && now.Sub(st.start) >= f.window {
		st.start, st.n = now, 0
	}
	if !ok {
		if len(f.m) >= f.max {
			for k, v := range f.m {
				if now.Sub(v.start) >= f.window {
					delete(f.m, k)
				}
			}
		}
		if len(f.m) >= f.max {
			return
		}
		st = &failureState{start: now}
		f.m[key] = st
	}
	st.n++
}

// hmacKey keys user names and passwords under a key made at start, so neither is held in clear text.
type hmacKey []byte

func newHMACKey() hmacKey {
	k := make([]byte, 32)
	_, _ = rand.Read(k) // crypto/rand.Read does not fail (Go 1.24 and later)
	return k
}

func (k hmacKey) sum(parts ...string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, k)
	for _, p := range parts {
		mac.Write([]byte(p))
		mac.Write([]byte{0})
	}
	var out [sha256.Size]byte
	copy(out[:], mac.Sum(nil))
	return out
}

// loginCache remembers right logins for a while. A full cache drops expired entries, then any one.
type loginCache struct {
	mu   sync.Mutex
	ttl  time.Duration
	max  int
	m    map[[sha256.Size]byte]cachedLogin
	hkey hmacKey
}

type cachedLogin struct {
	acc Account
	at  time.Time
}

func newLoginCache(ttl time.Duration, max int) *loginCache {
	return &loginCache{ttl: ttl, max: max, m: map[[sha256.Size]byte]cachedLogin{}, hkey: newHMACKey()}
}

func (c *loginCache) key(user, pass string) [sha256.Size]byte {
	return c.hkey.sum(strings.ToLower(user), pass)
}

func (c *loginCache) get(user, pass string, now time.Time) (Account, bool) {
	if c.ttl <= 0 {
		return Account{}, false
	}
	k := c.key(user, pass)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok || now.Sub(e.at) >= c.ttl {
		delete(c.m, k)
		return Account{}, false
	}
	return e.acc, true
}

func (c *loginCache) put(user, pass string, acc Account, now time.Time) {
	if c.ttl <= 0 {
		return
	}
	k := c.key(user, pass)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= c.max {
		for key, e := range c.m {
			if now.Sub(e.at) >= c.ttl {
				delete(c.m, key)
			}
		}
		for key := range c.m {
			if len(c.m) < c.max {
				break
			}
			delete(c.m, key)
		}
	}
	c.m[k] = cachedLogin{acc: acc, at: now}
}

// forget drops the logins whose account matches (the change feed, #1548): the cache is small, so a walk will do.
func (c *loginCache) forget(match func(Account) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if match(e.acc) {
			delete(c.m, k)
		}
	}
}

// forgetLogins drops the matching logins of both caches: JMAP's and the mailbox over MCP's (mcp.go).
func (s *Server) forgetLogins(match func(Account) bool) {
	s.logins.forget(match)
	s.appLogins.forget(match)
}

// ForgetMailbox drops the cached logins of a mailbox, so its next request asks again (the change feed, #1548).
func (s *Server) ForgetMailbox(m store.Mailbox) {
	s.forgetLogins(func(a Account) bool { return a.Mailbox == m })
}

// ForgetTenant drops the cached logins of every mailbox of the tenant whose store id this is.
func (s *Server) ForgetTenant(tenant string) {
	s.forgetLogins(func(a Account) bool { return a.Mailbox.Tenant == tenant })
}

// ForgetAll drops every cached login (the change feed's reset).
func (s *Server) ForgetAll() {
	s.forgetLogins(func(Account) bool { return true })
}

// SetSessions makes the server keep its event-source streams in reg as open sessions, so the control plane's change
// feed can end the ones whose login it revoked (#1548 S5); a request after the revoke asks the login again and gets
// 401 or 403. Call it before serving.
func (s *Server) SetSessions(reg *sessions.Registry) { s.open = reg }
