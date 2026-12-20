// Package imapd is mk-mail's IMAP server (docs/MAILSERVER.md, sections 0, 4 and 6): IMAP4rev1 (RFC 3501) with
// the parts of IMAP4rev2 (RFC 9051) that clients use.
//
// Part 1 of 4 (M1.16): the connection on 993 (implicit TLS) or 143 (STARTTLS, with LOGINDISABLED until TLS),
// CAPABILITY, NOOP, LOGOUT, STARTTLS, LOGIN and AUTHENTICATE PLAIN (SASL-IR), ID, ENABLE, NAMESPACE, and the
// folders: LIST and LSUB with the special-use attributes (RFC 6154), STATUS, SELECT, EXAMINE, CLOSE, UNSELECT,
// CHECK, CREATE, DELETE, RENAME, SUBSCRIBE and UNSUBSCRIBE. Folder names are UTF-8 in the store and modified
// UTF-7 on the wire. Part 2 (M1.17) reads messages: FETCH, SEARCH and STORE. Part 3 (M1.18) changes folders:
// APPEND, COPY, MOVE, EXPUNGE, and IDLE. Part 4 (M1.19) adds the rate limits and the client-quirks regression set
// (quirks_test.go).
//
// Every parser is strict and every size and count has a limit with a hard ceiling (Config): the command with
// its literals (64 KiB), non-synchronising literals (4 KiB), APPEND's message (25 MiB), connections in all, per
// source and per mailbox, failed logins per session, per source and per account, the command rate, errors, and
// the timeouts. A password is never logged.
package imapd

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
)

// ShutdownTimeout is how long Serve waits for open sessions to say BYE and end after its context ends.
const ShutdownTimeout = 10 * time.Second

const (
	refusalWriteTimeout = 2 * time.Second
	maxRefusalWriters   = 32
)

// The names under which refusals and closes are counted (Server.Counters).
const (
	CountAccepted           = "connections_accepted"
	CountRefusedTotal       = "refused_connections_total"
	CountRefusedPerSource   = "refused_connections_per_source"
	CountRefusedRate        = "refused_rate_per_source"
	CountRefusedSourcesFull = "refused_sources_table_full"
	CountTLSHandshakeFailed = "dropped_tls_handshake_failed"
	CountLoggedIn           = "logins"
	CountLoginFailed        = "logins_failed"
	CountLoginRefused       = "logins_refused"
	CountLoginUnavailable   = "logins_unavailable"
	CountLoginsBlocked      = "logins_blocked_per_source"
	CountTooManyAuthFails   = "dropped_too_many_failed_logins"
	CountBad                = "bad_commands"
	CountTooManyErrors      = "dropped_too_many_errors"
	CountTooLong            = "dropped_command_too_long"
	CountBareLF             = "dropped_bare_lf"
	CountLiteralTooLarge    = "refused_literal_too_large"
	CountPipelinedStartTLS  = "dropped_pipelined_starttls"
	CountIdleTimeout        = "dropped_idle_timeout"
	CountLoginTimeout       = "dropped_login_timeout"
	CountShutdown           = "dropped_shutdown"
	CountPanics             = "sessions_panicked"
	CountFetch              = "fetch_commands"
	CountStore              = "store_commands"
	CountSearch             = "search_commands"
	CountAppend             = "append_commands"
	CountCopy               = "copy_commands"
	CountMove               = "move_commands"
	CountExpunge            = "expunge_commands"
	CountAccountFull        = "logins_refused_too_many_sessions"
	CountLoginsSlowed       = "logins_slowed_per_account"
	CountThrottled          = "commands_slowed_down"
)

// Server is one IMAP listener's server.
type Server struct {
	cfg      Config
	auth     Authenticator
	store    *store.Store
	log      *slog.Logger
	sources  *sources
	failures *failures
	// accountFails and accounts: failed logins per user name and sessions per mailbox (limits.go).
	accountFails *accountFailures
	accounts     *accountConns
	counts       counters
	slots        chan struct{}
	refusals     chan struct{}
	now          func() time.Time
	sleep        func(context.Context, time.Duration)
	idlePoll     time.Duration // how often IDLE looks for changes; tests shorten it
	// trainer and traceRec: SetTraining (junk.go)
	trainer  *training.Trainer
	traceRec trace.Recorder
	// sharing: SetSharing (shared.go); nil without shared mailboxes
	sharing *acl.Service
	// open: the logged-in sessions, which the control plane's change feed may end (#1548 S5); nil keeps none
	open *sessions.Registry

	mu     sync.Mutex
	active map[*session]struct{}
	wg     sync.WaitGroup
}

// New returns a server, or an error when the config is not valid. st may be nil when the store cannot be opened:
// logins then answer NO [UNAVAILABLE].
func New(cfg Config, auth Authenticator, st *store.Store, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if auth == nil || log == nil {
		return nil, errors.New("imapd: an authenticator and a log are required")
	}
	if cfg.TLS != nil {
		t := cfg.TLS.Clone()
		if t.MinVersion < tls.VersionTLS12 {
			t.MinVersion = tls.VersionTLS12
		}
		cfg.TLS = t
	}
	return &Server{
		cfg:          cfg,
		auth:         auth,
		store:        st,
		log:          log,
		sources:      newSources(cfg),
		failures:     newFailures(cfg),
		accountFails: newAccountFailures(cfg),
		accounts:     newAccountConns(cfg),
		slots:        make(chan struct{}, cfg.MaxConnections),
		refusals:     make(chan struct{}, maxRefusalWriters),
		now:          time.Now,
		sleep:        sleepCtx,
		idlePoll:     idlePoll,
		active:       make(map[*session]struct{}),
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// Counters returns how often each refusal, drop and login happened, by the Count… names.
func (s *Server) Counters() map[string]uint64 { return s.counts.snapshot() }

// Serve accepts connections on ln until ctx ends. Then it closes ln, tells every open session BYE and waits for
// them, at most ShutdownTimeout. It returns nil after a shutdown through ctx and the listener's error otherwise.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var backoff time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.shutdown()
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				s.shutdown()
				return err
			}
			backoff = min(max(2*backoff, 5*time.Millisecond), time.Second)
			s.log.Warn("imap accept failed", "error", err.Error(), "retry_in_ms", backoff.Milliseconds())
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
			}
			continue
		}
		backoff = 0
		if sess := s.admit(ctx, conn); sess != nil {
			go sess.serve()
		}
	}
}

// ServeConn runs one session on conn, with the same admission as Serve, and returns when it has ended.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) {
	if sess := s.admit(ctx, conn); sess != nil {
		sess.serve()
	}
}

// admit makes the trace id, applies the connection limits and returns the session, or refuses the connection
// with BYE and returns nil.
func (s *Server) admit(ctx context.Context, conn net.Conn) *session {
	trace := traceid.New()
	key, remote, hasIP := sourceKey(conn.RemoteAddr())
	select {
	case s.slots <- struct{}{}:
	default:
		s.refuse(conn, trace, remote, CountRefusedTotal)
		return nil
	}
	if hasIP {
		if refusal := s.sources.admit(key, s.now()); refusal != "" {
			<-s.slots
			s.refuse(conn, trace, remote, refusal)
			return nil
		}
	}
	s.counts.add(CountAccepted)
	sess := newSession(ctx, s, conn, trace, remote, key, hasIP)
	s.mu.Lock()
	s.active[sess] = struct{}{}
	s.mu.Unlock()
	s.wg.Add(1)
	sess.release = func() {
		_ = sess.conn.Close()
		if sess.unregister != nil {
			sess.unregister()
		}
		if sess.accountTaken {
			s.accounts.release(sess.account.Mailbox)
		}
		if hasIP {
			s.sources.release(key)
		}
		<-s.slots
		s.mu.Lock()
		delete(s.active, sess)
		s.mu.Unlock()
		s.wg.Done()
	}
	return sess
}

// refuse says BYE and closes, from a bounded number of goroutines; when they are all busy it closes at once. On
// an implicit-TLS listener nothing is written, since the client expects a handshake.
func (s *Server) refuse(conn net.Conn, trace string, remote netip.AddrPort, reason string) {
	s.counts.add(reason)
	s.log.Info("imap connection refused", "trace_id", trace, "remote_ip", addrString(remote), "reason", reason)
	if s.cfg.ImplicitTLS {
		_ = conn.Close()
		return
	}
	select {
	case s.refusals <- struct{}{}:
	default:
		_ = conn.Close()
		return
	}
	go func() {
		defer func() { <-s.refusals }()
		defer conn.Close()
		_ = conn.SetWriteDeadline(time.Now().Add(refusalWriteTimeout))
		_, _ = conn.Write([]byte("* BYE [UNAVAILABLE] Too many connections; try again later\r\n"))
	}()
}

// shutdown wakes every open session, which then sees its context ended and says BYE, and waits for them.
func (s *Server) shutdown() {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	deadline := time.After(ShutdownTimeout)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		s.wake()
		select {
		case <-done:
			return
		case <-deadline:
			s.mu.Lock()
			for sess := range s.active {
				_ = sess.raw.Close()
			}
			s.mu.Unlock()
			<-done
			return
		case <-tick.C:
		}
	}
}

// wake ends every session's wait for input now.
func (s *Server) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sess := range s.active {
		_ = sess.raw.SetReadDeadline(time.Now())
	}
}

func addrString(ap netip.AddrPort) string {
	if !ap.IsValid() {
		return ""
	}
	return ap.Addr().String()
}

// counters is a set of named counts, safe for concurrent use.
type counters struct {
	mu sync.Mutex
	n  map[string]uint64
}

func (c *counters) add(name string) {
	c.mu.Lock()
	if c.n == nil {
		c.n = make(map[string]uint64)
	}
	c.n[name]++
	c.mu.Unlock()
}

func (c *counters) snapshot() map[string]uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]uint64, len(c.n))
	for k, v := range c.n {
		out[k] = v
	}
	return out
}

// sourceKey is the unit the per-source limits count: an IPv4 address, or the /64 of an IPv6 address. ok is false
// when the address has no IP, as with net.Pipe in the tests.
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
