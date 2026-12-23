// Package smtpd is mk-mail's SMTP receive server, port 25 (docs/MAILSERVER.md, sections 0, 4 and 6), and, in
// submission mode (NewSubmission, submission.go), its submission server on 587 and 465.
//
// It speaks EHLO/HELO, MAIL, RCPT, DATA, RSET, NOOP, QUIT, VRFY (252), HELP and STARTTLS (offered only when a
// TLS config is set), with the extensions PIPELINING, SIZE, 8BITMIME and ENHANCEDSTATUSCODES. Every parser is
// strict and every size and count has a limit with a hard ceiling (Config). It is no open relay: source routes,
// % routes, ! paths, quoted local parts and address literals are refused as recipients, and a recipient is
// accepted only when Recipients says it is local.
//
// Each connection gets a trace id when it is accepted, before its first byte is read. An accepted message is
// handed to a Deliverer; until the inbound spool exists (M1.2), the daemon's Deliverer stores nothing and
// answers 451 4.3.0.
package smtpd

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsbl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/rdns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// ShutdownTimeout is how long Serve waits for open sessions to say 421 and end after its context ends.
const ShutdownTimeout = 10 * time.Second

const (
	refusalWriteTimeout = 2 * time.Second
	maxRefusalWriters   = 32
)

// Server is one SMTP listener's server.
type Server struct {
	cfg        Config
	recipients Recipients
	deliverer  Deliverer
	log        *slog.Logger
	sources    *sources
	counts     counters
	slots      chan struct{} // one per open session: MaxConnections
	refusals   chan struct{} // writers of a refusal reply: maxRefusalWriters
	now        func() time.Time
	sleep      func(context.Context, time.Duration) // the waits after failed logins; tests record them
	auth       Authenticator                        // submission only (NewSubmission)
	authFails  *authFailures
	outbound   Outbound         // submission only (SetOutbound, M2.3): recipients on other domains
	spf        SPFChecker       // port 25 only (SetSPF, M1.8)
	dkim       DKIMVerifier     // port 25 only (SetDKIM, M1.9)
	dmarc      DMARCChecker     // port 25 only, with dkim (SetDMARC, M1.10)
	spam       *spam.Thresholds // port 25 only (SetSpam, M1.11)
	scanner    scan.Scanner     // port 25 with spam (V3) and submission (V4) (SetScan); nil scans nothing
	tracer     trace.Recorder   // the mail trace (SetTrace, M1.12); nil records nothing
	delegation Delegation       // submission only (SetDelegation, M8.2d): sending as another mailbox
	rdns       *rdns.Checker    // port 25 only (SetRDNS, #1554); nil looks nothing up
	rdnsPolicy RDNSPolicy
	dnsbl      *dnsbl.Checker // port 25 only (SetDNSBL, #1554); nil asks no list

	mu     sync.Mutex
	active map[*session]struct{}
	wg     sync.WaitGroup
}

// New returns a server, or an error when the config is not valid.
func New(cfg Config, recipients Recipients, deliverer Deliverer, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if recipients == nil || deliverer == nil || log == nil {
		return nil, errors.New("smtpd: recipients, deliverer and log are required")
	}
	if cfg.TLS != nil {
		t := cfg.TLS.Clone()
		if t.MinVersion < tls.VersionTLS12 {
			t.MinVersion = tls.VersionTLS12
		}
		cfg.TLS = t
	}
	return &Server{
		cfg:        cfg,
		recipients: recipients,
		deliverer:  deliverer,
		log:        log,
		sources:    newSources(cfg),
		slots:      make(chan struct{}, cfg.MaxConnections),
		refusals:   make(chan struct{}, maxRefusalWriters),
		now:        time.Now,
		sleep:      sleepCtx,
		authFails:  newAuthFailures(cfg),
		active:     make(map[*session]struct{}),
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

// Counters returns how often each refusal, drop and hand-over happened, by the Count… names.
func (s *Server) Counters() map[string]uint64 {
	return s.counts.snapshot()
}

// Serve accepts connections on ln until ctx ends. Then it closes ln, tells every open session 421 and waits
// for them, at most ShutdownTimeout, before it closes what is left. It returns nil after a shutdown through
// ctx and the listener's error otherwise.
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
			// Out of file descriptors and the like: wait a little and go on.
			backoff = min(max(2*backoff, 5*time.Millisecond), time.Second)
			s.log.Warn("smtp accept failed", "error", err.Error(), "retry_in_ms", backoff.Milliseconds())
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

// ServeConn runs one session on conn, with the same admission as Serve, and returns when it has ended. The
// tests use it with net.Pipe.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) {
	if sess := s.admit(ctx, conn); sess != nil {
		sess.serve()
	}
}

// admit makes the trace id, applies the connection limits and returns the session, or refuses the
// connection with 421 and returns nil.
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
	sess := newSession(ctx, s, conn, trace, remote)
	sess.key, sess.hasIP = key, hasIP
	s.mu.Lock()
	s.active[sess] = struct{}{}
	s.mu.Unlock()
	s.wg.Add(1)
	sess.release = func() {
		_ = conn.Close()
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

// refuse answers 421 and closes, from a bounded number of goroutines; when they are all busy it closes at
// once without an answer.
func (s *Server) refuse(conn net.Conn, trace string, remote netip.AddrPort, reason string) {
	s.counts.add(reason)
	s.log.Info("smtp connection refused", "trace_id", trace, "remote_ip", addrString(remote), "reason", reason)
	s.traceRefused(trace, conn, remote, Reply{421, "4.7.0", "Too many connections; try again later"}, reason)
	if s.cfg.ImplicitTLS {
		_ = conn.Close() // the client expects a TLS handshake, not a reply in clear text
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
		r := Reply{421, "4.7.0", s.cfg.Hostname + " Too many connections; try again later (trace " + trace + ")"}
		_, _ = conn.Write([]byte(r.String() + "\r\n"))
	}()
}

// shutdown wakes every open session, which then sees its context ended and says 421, and waits for them.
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

// wake ends every session's wait for input now. A session sets a new deadline before each read, so shutdown
// calls this again until all have ended.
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
