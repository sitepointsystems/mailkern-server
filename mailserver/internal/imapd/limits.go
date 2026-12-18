package imapd

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The limits of part 4 (M1.19, docs/MAILSERVER.md section 4): sessions per mailbox, failed logins per account,
// and the command rate of a session. The first two are shared by the listeners of one daemon (ShareLimits), so
// 143 and 993 are one budget.

// ShareLimits makes o count failed logins (per source and per account) and sessions per mailbox together with s.
// Call it before either serves.
func (s *Server) ShareLimits(o *Server) {
	o.failures, o.accountFails, o.accounts = s.failures, s.accountFails, s.accounts
}

// accountConns counts the sessions logged in to each mailbox.
type accountConns struct {
	mu  sync.Mutex
	max int
	m   map[store.Mailbox]int
}

func newAccountConns(cfg Config) *accountConns {
	return &accountConns{max: cfg.MaxConnectionsPerAccount, m: map[store.Mailbox]int{}}
}

// take counts one more session for mb, or reports false when it has its maximum.
func (a *accountConns) take(mb store.Mailbox) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m[mb] >= a.max {
		return false
	}
	a.m[mb]++
	return true
}

func (a *accountConns) release(mb store.Mailbox) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m[mb] <= 1 {
		delete(a.m, mb)
		return
	}
	a.m[mb]--
}

// accountFailures counts failed logins per user name, from any source, in a window. Past the limit each attempt
// for that name waits before it is checked: a slow-down for a password guesser that spreads over many addresses,
// never a lock, which anyone could use to lock the user out.
//
// The names are kept only as HMACs under a key made when the server starts: a failed user name may be a password
// typed into the wrong field, and is never held in clear text. The table is bounded by TrackedSources, as the
// per-source one is.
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
// of commands at login (as many do) is slowed down, never broken.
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
		s.srv.log.Info("imap session slowed down", s.logAttrs("account", s.account.Address, "commands_per_second", cfg.CommandsPerSecond)...)
	}
	s.srv.sleep(s.ctx, wait)
	s.tokens, s.rateLast = 0, now.Add(wait)
}
