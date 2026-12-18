package pop3d

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// The limits of M3.2, the same as IMAP's (docs/MAILSERVER.md section 4): connections per source, failed logins per
// source and per account, and the command rate of a session. The failed logins and the mailbox locks are shared by
// the listeners of one daemon (ShareLimits), so 110 and 995 are one budget.

// ShareLimits makes o count failed logins (per source and per account) and hold mailboxes together with s. Call it
// before either serves.
func (s *Server) ShareLimits(o *Server) {
	o.failures, o.accountFails, o.locks = s.failures, s.accountFails, s.locks
}

// sourceKey is the unit the per-source limits count: an IPv4 address, or the /64 of an IPv6 address. ok is false
// when the address has no IP.
func sourceKey(addr net.Addr) (key netip.Prefix, ip netip.AddrPort, ok bool) {
	tcp, isTCP := addr.(*net.TCPAddr)
	if !isTCP {
		return netip.Prefix{}, netip.AddrPort{}, false
	}
	ap := tcp.AddrPort()
	a := ap.Addr().Unmap()
	ap = netip.AddrPortFrom(a, ap.Port())
	if a.Is4() {
		return netip.PrefixFrom(a, 32), ap, true
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return netip.Prefix{}, ap, false
	}
	return p, ap, true
}

// sources counts, per source, the connections open now and those opened in the current minute.
type sources struct {
	mu        sync.Mutex
	perSource int
	perMinute int
	max       int
	m         map[netip.Prefix]*sourceState
}

type sourceState struct {
	active      int
	windowStart time.Time
	opened      int
}

func newSources(cfg Config) *sources {
	return &sources{perSource: cfg.MaxConnectionsPerSource, perMinute: cfg.ConnectionsPerMinute, max: cfg.TrackedSources, m: map[netip.Prefix]*sourceState{}}
}

// admit counts a new connection from key, or returns the Count… name of the limit it is over.
func (s *sources) admit(key netip.Prefix, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, known := s.m[key]
	if !known {
		if len(s.m) >= s.max {
			for k, v := range s.m {
				if v.active == 0 && now.Sub(v.windowStart) >= time.Minute {
					delete(s.m, k)
				}
			}
		}
		if len(s.m) >= s.max {
			return CountRefusedSourcesFull
		}
		st = &sourceState{windowStart: now}
		s.m[key] = st
	}
	if now.Sub(st.windowStart) >= time.Minute {
		st.windowStart, st.opened = now, 0
	}
	if st.active >= s.perSource {
		return CountRefusedPerSource
	}
	if st.opened >= s.perMinute {
		return CountRefusedRate
	}
	st.active++
	st.opened++
	return ""
}

func (s *sources) release(key netip.Prefix) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.m[key]; ok && st.active > 0 {
		st.active--
	}
}

// failures counts failed logins per source in a window; past the limit, logins from that source are refused
// without being checked until the window ends. Bounded by TrackedSources: when the table is full, ended windows
// are dropped; if it is still full, a new source's failure is not counted (each session still ends after
// MaxAuthFailures, and every failure waits AuthFailureDelay).
type failures struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	max    int
	m      map[netip.Prefix]*failureState
}

type failureState struct {
	start time.Time
	n     int
}

func newFailures(cfg Config) *failures {
	return &failures{limit: cfg.AuthFailuresPerSource, window: cfg.AuthFailureWindow, max: cfg.TrackedSources, m: map[netip.Prefix]*failureState{}}
}

// blocked reports whether the source has used up its failed logins.
func (f *failures) blocked(key netip.Prefix, now time.Time) bool {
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

// fail counts a failed login from the source.
func (f *failures) fail(key netip.Prefix, now time.Time) {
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

// accountFailures counts failed logins per user name, from any source, in a window. Past the limit each attempt
// for that name waits before it is checked: a slow-down for a password guesser that spreads over many addresses,
// never a lock, which anyone could use to lock the user out. The names are kept only as HMACs under a key made
// when the server starts, since a failed user name may be a password typed into the wrong field.
type accountFailures struct {
	mu     sync.Mutex
	key    []byte
	limit  int
	window time.Duration
	max    int
	m      map[[sha256.Size]byte]*failureState
}

func newAccountFailures(cfg Config) *accountFailures {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // crypto/rand.Read does not fail (Go 1.24 and later)
	return &accountFailures{key: key, limit: cfg.AuthFailuresPerAccount, window: cfg.AuthFailureWindow,
		max: cfg.TrackedSources, m: map[[sha256.Size]byte]*failureState{}}
}

func (f *accountFailures) id(user string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, f.key)
	mac.Write([]byte(strings.ToLower(user)))
	var out [sha256.Size]byte
	copy(out[:], mac.Sum(nil))
	return out
}

// slow reports whether logins for user have failed often enough to wait first.
func (f *accountFailures) slow(user string, now time.Time) bool {
	k := f.id(user)
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.m[k]
	if !ok {
		return false
	}
	if now.Sub(st.start) >= f.window {
		delete(f.m, k)
		return false
	}
	return st.n >= f.limit
}

// fail counts a failed login for user.
func (f *accountFailures) fail(user string, now time.Time) {
	k := f.id(user)
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.m[k]
	if ok && now.Sub(st.start) >= f.window {
		st.start, st.n = now, 0
	}
	if !ok {
		if len(f.m) >= f.max {
			for key, v := range f.m {
				if now.Sub(v.start) >= f.window {
					delete(f.m, key)
				}
			}
		}
		if len(f.m) >= f.max {
			return
		}
		st = &failureState{start: now}
		f.m[k] = st
	}
	st.n++
}

// throttle spends one command from the session's bucket: CommandBurst at once, refilled at CommandsPerSecond.
// When it is empty the session waits for the next one instead of being refused, so a client that sends a burst
// of commands (a UIDL then a RETR for each message) is slowed down, never broken.
func (s *session) throttle() {
	cfg := s.srv.cfg
	now := s.srv.now()
	if s.rateLast.IsZero() {
		s.tokens = float64(cfg.CommandBurst)
	} else if now.After(s.rateLast) {
		s.tokens = min(float64(cfg.CommandBurst), s.tokens+now.Sub(s.rateLast).Seconds()*float64(cfg.CommandsPerSecond))
	}
	s.rateLast = now
	if s.tokens >= 1 {
		s.tokens--
		return
	}
	wait := time.Duration((1 - s.tokens) / float64(cfg.CommandsPerSecond) * float64(time.Second))
	s.srv.counts.add(CountThrottled)
	if !s.throttled {
		s.throttled = true
		s.srv.log.Info("pop3 session slowed down", s.logAttrs("account", s.account.Address, "commands_per_second", cfg.CommandsPerSecond)...)
	}
	s.srv.sleep(s.ctx, wait)
	s.tokens, s.rateLast = 0, now.Add(wait)
}
