// Package davauth is the login of mk-mail's DAV listener (CalDAV, M7.5c, work item #657): HTTP Basic (RFC 7617)
// with the mailbox's address and password, over the proxy's TLS. It holds the same limits as JMAP's login (package
// jmapd): a wait before every failed login is answered, a block of a source (an IPv4 address or an IPv6 /64) after
// too many failures, a slow-down (never a lock) of a user name after too many, and a cache of right logins, kept
// as an HMAC of name and password under a key made at start, so a calendar client's many requests do not each cost
// a password hash. The password is never logged, nor a user name that failed.
//
// A Checker, which the daemon adapts from the mailbox file or the control plane, says whether a login is right.
package davauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Account is the mailbox a login opened.
type Account struct {
	Address string
	// Aliases are the mailbox's other addresses: it may send as them.
	Aliases []string
	Tenant  string // the tenant's public id or store id, for logs only
	Mailbox store.Mailbox
}

// Checker checks a login. It never logs the password.
type Checker interface {
	Check(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// The answers a Checker gives besides an account. Any other error counts as ErrUnavailable.
var (
	// ErrBadLogin: the address or the password is wrong (401).
	ErrBadLogin = errors.New("davauth: the address or the password is wrong")
	// ErrUnavailable: the login could not be checked now (503); it does not count as a failure.
	ErrUnavailable = errors.New("davauth: logins cannot be checked now")
)

// Refused is a right password whose mailbox may not log in now: its tenant suspended, the mailbox paused or the
// protocol not allowed for it (403). Reason is for the log.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return "davauth: login refused: " + r.Reason }

// Config holds the login's settings. Validate refuses a value of zero, a negative one or one above its ceiling.
type Config struct {
	Realm               string        // the realm of WWW-Authenticate
	FailureDelay        time.Duration // the wait before a failed login is answered
	FailuresPerSource   int           // failed logins from one source in FailureWindow before its logins are refused
	FailureWindow       time.Duration // the window of both failure counts
	FailuresPerAccount  int           // failed logins for one user name before each attempt waits
	AccountFailureDelay time.Duration // that wait
	TrackedSources      int           // sources and names remembered for the failure counts
	LoginCacheTime      time.Duration // how long a right login is remembered; a password change takes effect within it
	LoginCacheEntries   int
}

// DefaultConfig returns the values of JMAP's login.
func DefaultConfig(realm string) Config {
	return Config{
		Realm:               realm,
		FailureDelay:        time.Second,
		FailuresPerSource:   10,
		FailureWindow:       10 * time.Minute,
		FailuresPerAccount:  10,
		AccountFailureDelay: 5 * time.Second,
		TrackedSources:      65536,
		LoginCacheTime:      5 * time.Minute,
		LoginCacheEntries:   10000,
	}
}

// Ceilings are the hard upper limits of the settings.
var Ceilings = Config{
	FailureDelay:        10 * time.Second,
	FailuresPerSource:   100,
	FailureWindow:       24 * time.Hour,
	FailuresPerAccount:  1000,
	AccountFailureDelay: 30 * time.Second,
	TrackedSources:      1 << 20,
	LoginCacheTime:      time.Hour,
	LoginCacheEntries:   1 << 20,
}

// Validate checks every setting against its ceiling.
func (c Config) Validate() error {
	if c.Realm == "" || len(c.Realm) > 64 || strings.ContainsAny(c.Realm, "\"\\\r\n") {
		return errors.New("davauth: the realm must be 1 to 64 characters without quotes, backslashes or line ends")
	}
	for _, s := range []struct {
		name       string
		value, max int64
	}{
		{"FailureDelay", int64(c.FailureDelay), int64(Ceilings.FailureDelay)},
		{"FailuresPerSource", int64(c.FailuresPerSource), int64(Ceilings.FailuresPerSource)},
		{"FailureWindow", int64(c.FailureWindow), int64(Ceilings.FailureWindow)},
		{"FailuresPerAccount", int64(c.FailuresPerAccount), int64(Ceilings.FailuresPerAccount)},
		{"AccountFailureDelay", int64(c.AccountFailureDelay), int64(Ceilings.AccountFailureDelay)},
		{"TrackedSources", int64(c.TrackedSources), int64(Ceilings.TrackedSources)},
		{"LoginCacheTime", int64(c.LoginCacheTime), int64(Ceilings.LoginCacheTime)},
		{"LoginCacheEntries", int64(c.LoginCacheEntries), int64(Ceilings.LoginCacheEntries)},
	} {
		if s.value < 1 || s.value > s.max {
			return fmt.Errorf("davauth: %s is %d; it must be 1 to %d", s.name, s.value, s.max)
		}
	}
	return nil
}

// Limits of a login's parts.
const (
	maxUsername   = 254
	maxPassword   = 1024
	maxAuthHeader = 8 + (maxUsername+1+maxPassword+2)/3*4 // "Basic " and the base64 of "user:password"
	checkTimeout  = 10 * time.Second
)

// Guard checks the credentials of DAV requests.
type Guard struct {
	cfg      Config
	check    Checker
	log      *slog.Logger
	now      func() time.Time
	sleep    func(context.Context, time.Duration)
	sources  *failures[netip.Prefix]
	accounts *failures[[sha256.Size]byte]
	names    hmacKey
	cache    *loginCache
}

// New returns a guard, or an error when the config is not valid.
func New(cfg Config, check Checker, log *slog.Logger) (*Guard, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if check == nil || log == nil {
		return nil, errors.New("davauth: a checker and a log are required")
	}
	return &Guard{
		cfg: cfg, check: check, log: log, now: time.Now, sleep: sleepCtx,
		sources:  newFailures[netip.Prefix](cfg.FailuresPerSource, cfg.FailureWindow, cfg.TrackedSources),
		accounts: newFailures[[sha256.Size]byte](cfg.FailuresPerAccount, cfg.FailureWindow, cfg.TrackedSources),
		names:    newHMACKey(),
		cache:    newLoginCache(cfg.LoginCacheTime, cfg.LoginCacheEntries),
	}, nil
}

// ForgetMailbox drops the cached logins of a mailbox, so its next request asks again (the change feed, #1548).
func (g *Guard) ForgetMailbox(m store.Mailbox) {
	g.cache.forget(func(a Account) bool { return a.Mailbox == m })
}

// ForgetTenant drops the cached logins of every mailbox of the tenant whose store id this is.
func (g *Guard) ForgetTenant(tenant string) {
	g.cache.forget(func(a Account) bool { return a.Mailbox.Tenant == tenant })
}

// ForgetAll drops every cached login (the change feed's reset).
func (g *Guard) ForgetAll() {
	g.cache.forget(func(Account) bool { return true })
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Login checks the request's credentials. When they do not open an account it answers the request itself (401,
// 403, 429 or 503) and returns false.
func (g *Guard) Login(w http.ResponseWriter, r *http.Request) (Account, bool) {
	user, pass, ok := basicAuth(r)
	if !ok {
		g.unauthorized(w)
		return Account{}, false
	}
	now := g.now()
	if acc, ok := g.cache.get(user, pass, now); ok {
		return acc, true
	}
	remote := clientAddr(r)
	key, hasKey := sourceKey(remote)
	if hasKey && g.sources.over(key, now) {
		g.sleep(r.Context(), g.cfg.FailureDelay)
		w.Header().Set("Retry-After", strconv.Itoa(int(g.cfg.FailureWindow.Seconds())))
		http.Error(w, "Too many failed logins from your address; try again later.", http.StatusTooManyRequests)
		return Account{}, false
	}
	name := g.names.sum(strings.ToLower(user))
	if g.accounts.over(name, now) {
		g.sleep(r.Context(), g.cfg.AccountFailureDelay)
	}
	ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
	acc, err := g.check.Check(ctx, user, pass, remote)
	cancel()
	attrs := []any{"realm", g.cfg.Realm, "remote_ip", addrString(remote)}
	var refused *Refused
	switch {
	case err == nil && !acc.Mailbox.Valid():
		g.log.Error("dav login gave an account without valid store ids", attrs...)
		http.Error(w, "The account cannot be opened.", http.StatusInternalServerError)
	case err == nil:
		acc.Address = strings.ToLower(acc.Address)
		g.cache.put(user, pass, acc, g.now())
		g.log.Info("dav login", append(attrs, "account", acc.Address, "tenant", acc.Tenant)...)
		return acc, true
	case errors.Is(err, ErrBadLogin):
		g.log.Info("dav login failed", attrs...)
		if hasKey {
			g.sources.fail(key, g.now())
		}
		g.accounts.fail(name, g.now())
		g.sleep(r.Context(), g.cfg.FailureDelay)
		g.unauthorized(w)
	case errors.As(err, &refused):
		g.log.Info("dav login refused", append(attrs, "reason", refused.Reason)...)
		http.Error(w, "This mailbox may not log in now.", http.StatusForbidden)
	default:
		g.log.Warn("dav login could not be checked", append(attrs, "error", err.Error())...)
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Logins cannot be checked now; try again later.", http.StatusServiceUnavailable)
	}
	return Account{}, false
}

func (g *Guard) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="`+g.cfg.Realm+`", charset="UTF-8"`)
	http.Error(w, "Log in with the mailbox address and its password.", http.StatusUnauthorized)
}

// basicAuth reads "Authorization: Basic …". ok is false when it is missing or not in that form.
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

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// failures counts failed logins per key in a window, bounded by max keys: when full, ended windows are dropped;
// if it is still full, a new key's failure is not counted (each failure still waits FailureDelay).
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

func (c *loginCache) get(user, pass string, now time.Time) (Account, bool) {
	k := c.hkey.sum(strings.ToLower(user), pass)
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
	k := c.hkey.sum(strings.ToLower(user), pass)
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
