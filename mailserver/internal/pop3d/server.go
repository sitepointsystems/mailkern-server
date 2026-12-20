// Package pop3d is mk-mail's POP3 server (docs/MAILSERVER.md, sections 0 and 7, milestone M3): RFC 1939 over the
// store's INBOX.
//
// Part 1 (M3.1), the session: USER and PASS (only over TLS), STAT, LIST, UIDL (the store's blob ids, so they stay
// the same across sessions), RETR (byte-stuffed, bare LFs sent as CRLF), DELE, RSET, NOOP and QUIT; CAPA (RFC 2449).
// DELE marks a message; QUIT expunges the marked ones, the same as an IMAP expunge, and a session that ends any
// other way deletes nothing. One POP3 session per mailbox at a time (-ERR [IN-USE]).
//
// Part 2 (M3.2): the connection on 995 (implicit TLS) or 110 (STLS, RFC 2595, with USER refused until TLS), TOP,
// \Seen set by RETR, and IMAP's limits: connections per source and per minute, failed logins per source and per
// account, and the command rate.
//
// Every line has a limit, a control character or a bare LF ends the session, failed logins wait and end the
// session after MaxAuthFailures, and a password is never logged.
package pop3d

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// ShutdownTimeout is how long Serve waits for open sessions to end after its context ends.
const ShutdownTimeout = 10 * time.Second

const (
	refusalWriteTimeout = 2 * time.Second
	maxRefusalWriters   = 32
)

// The names under which refusals, drops and commands are counted (Server.Counters).
const (
	CountAccepted           = "connections_accepted"
	CountRefusedTotal       = "refused_connections_total"
	CountRefusedPerSource   = "refused_connections_per_source"
	CountRefusedRate        = "refused_rate_per_source"
	CountRefusedSourcesFull = "refused_sources_table_full"
	CountTLSHandshakeFailed = "dropped_tls_handshake_failed"
	CountPipelinedSTLS      = "dropped_pipelined_stls"
	CountLoggedIn           = "logins"
	CountLoginFailed        = "logins_failed"
	CountLoginRefused       = "logins_refused"
	CountLoginUnavailable   = "logins_unavailable"
	CountLoginInUse         = "logins_refused_in_use"
	CountLoginNeedsTLS      = "logins_refused_without_tls"
	CountLoginsBlocked      = "logins_blocked_per_source"
	CountLoginsSlowed       = "logins_slowed_per_account"
	CountTooManyAuthFails   = "dropped_too_many_failed_logins"
	CountBad                = "bad_commands"
	CountTooManyErrors      = "dropped_too_many_errors"
	CountTooLong            = "dropped_command_too_long"
	CountBareLF             = "dropped_bare_lf"
	CountIdleTimeout        = "dropped_idle_timeout"
	CountLoginTimeout       = "dropped_login_timeout"
	CountShutdown           = "dropped_shutdown"
	CountPanics             = "sessions_panicked"
	CountThrottled          = "commands_slowed_down"
	CountRetrieved          = "messages_retrieved"
	CountTop                = "top_commands"
	CountDeleted            = "messages_deleted"
	CountRetrieveFailed     = "retrieve_failed"
	CountSeenFailed         = "seen_flag_failed"
	CountUpdateFailed       = "update_failed"
	CountMailboxUnreadable  = "mailbox_unreadable"
)

// Server is one POP3 listener's server.
type Server struct {
	cfg          Config
	auth         Authenticator
	store        *store.Store
	log          *slog.Logger
	locks        *Locks
	sources      *sources
	failures     *failures
	accountFails *accountFailures
	counts       counters
	slots        chan struct{}
	refusals     chan struct{}
	now          func() time.Time
	sleep        func(context.Context, time.Duration)
	// open: the logged-in sessions, which the control plane's change feed may end (#1548 S5); nil keeps none
	open *sessions.Registry

	mu     sync.Mutex
	active map[*session]struct{}
	wg     sync.WaitGroup
}

// New returns a server, or an error when the config is not valid. st may be nil when the store cannot be opened:
// logins then answer -ERR [SYS/TEMP].
func New(cfg Config, auth Authenticator, st *store.Store, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if auth == nil || log == nil {
		return nil, errors.New("pop3d: an authenticator and a log are required")
	}
	if cfg.TLS != nil {
		t := cfg.TLS.Clone()
		if t.MinVersion < tls.VersionTLS12 {
			t.MinVersion = tls.VersionTLS12
		}
		cfg.TLS = t
	}
	locks := cfg.Locks
	if locks == nil {
		locks = NewLocks()
	}
	return &Server{
		cfg:          cfg,
		auth:         auth,
		store:        st,
		log:          log,
		locks:        locks,
		sources:      newSources(cfg),
		failures:     newFailures(cfg),
		accountFails: newAccountFailures(cfg),
		slots:        make(chan struct{}, cfg.MaxConnections),
		refusals:     make(chan struct{}, maxRefusalWriters),
		now:          time.Now,
		sleep:        sleepCtx,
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

// Serve accepts connections on ln until ctx ends. Then it closes ln, wakes every open session, which says it is
// shutting down without deleting anything, and waits for them, at most ShutdownTimeout. It returns nil after a
// shutdown through ctx and the listener's error otherwise.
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
			s.log.Warn("pop3 accept failed", "error", err.Error(), "retry_in_ms", backoff.Milliseconds())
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

// ServeConn runs one session on conn, with the same admission as Serve, and returns when it has ended. A
// *tls.Conn counts as TLS, so a password may be sent on it.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) {
	if sess := s.admit(ctx, conn); sess != nil {
		sess.serve()
	}
}

// admit makes the trace id, applies the connection limits and returns the session, or refuses the connection
// and returns nil.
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
		if sess.unregister != nil {
			sess.unregister()
		}
		sess.unlock() // before the close, which the client sees as the session's end
		_ = sess.conn.Close()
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

// refuse says -ERR and closes, from a bounded number of goroutines; when they are all busy it closes at once. On
// an implicit-TLS listener nothing is written, since the client expects a handshake.
func (s *Server) refuse(conn net.Conn, trace string, remote netip.AddrPort, reason string) {
	s.counts.add(reason)
	s.log.Info("pop3 connection refused", "trace_id", trace, "remote_ip", addrString(remote), "reason", reason)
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
		_, _ = conn.Write([]byte("-ERR [SYS/TEMP] Too many connections; try again later\r\n"))
	}()
}

// shutdown wakes every open session, which then sees its context ended and closes, and waits for them.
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
