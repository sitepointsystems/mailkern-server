package smtpd

import (
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// Reply is an SMTP reply: the code, the enhanced status code (RFC 3463; empty for the greeting) and the text.
// It is also an error, so a Deliverer can answer with one.
type Reply struct {
	Code   int
	Status string
	Text   string
}

func (r Reply) Error() string { return r.String() }

// String is the reply line without its CRLF.
func (r Reply) String() string {
	s := strconv.Itoa(r.Code) + " "
	if r.Status != "" {
		s += r.Status + " "
	}
	return s + r.Text
}

// The names under which refusals and closes are counted (Server.Counters).
const (
	CountAccepted           = "connections_accepted"
	CountRefusedTotal       = "refused_connections_total"
	CountRefusedPerSource   = "refused_connections_per_source"
	CountRefusedRate        = "refused_rate_per_source"
	CountRefusedSourcesFull = "refused_sources_table_full"
	CountEarlyTalker        = "dropped_early_talker"
	CountLineTooLong        = "refused_line_too_long"
	CountBareLineEnding     = "dropped_bare_cr_or_lf"
	CountSyntax             = "refused_syntax"
	CountBadSequence        = "refused_bad_sequence"
	CountNotSupported       = "refused_not_supported"
	CountHTTPCommand        = "dropped_http_command"
	CountTooManyCommands    = "dropped_too_many_commands"
	CountTooManyErrors      = "dropped_too_many_errors"
	CountTooManyMessages    = "refused_too_many_messages"
	CountTooManyRecipients  = "refused_too_many_recipients"
	CountRelayDenied        = "refused_relay"
	CountUnknownRecipient   = "refused_unknown_recipient"
	CountRecipientTempFail  = "deferred_recipient"
	CountRecipientOverQuota = "deferred_over_quota"
	CountTenantStorageFull  = "deferred_tenant_storage_full" // #1550
	CountMessageTooLarge    = "refused_message_too_large"
	CountTextLineTooLong    = "refused_text_line_too_long"
	CountDeliveryRefused    = "deferred_or_refused_delivery"
	CountDelivered          = "messages_handed_over"
	CountIdleTimeout        = "dropped_idle_timeout"
	CountSessionTimeout     = "dropped_session_timeout"
	CountShutdown           = "dropped_shutdown"
	CountPipelinedStartTLS  = "dropped_pipelined_starttls"
	CountTLSHandshakeFailed = "dropped_tls_handshake_failed"
	CountTarpitted          = "tarpitted_replies"
	CountPanics             = "sessions_panicked"
)

// counters is a set of named counts, safe for concurrent use.
type counters struct {
	mu sync.Mutex
	n  map[string]uint64
}

func (c *counters) add(name string) { c.addN(name, 1) }

func (c *counters) addN(name string, n uint64) {
	c.mu.Lock()
	if c.n == nil {
		c.n = make(map[string]uint64)
	}
	c.n[name] += n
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

// sourceKey is the unit the per-source limits count: an IPv4 address, or the /64 of an IPv6 address (one
// host usually has a whole /64, so counting single IPv6 addresses would limit nothing). ok is false when the
// address has no IP, as with net.Pipe in the tests.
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
	window    time.Duration
	m         map[netip.Prefix]*sourceState
}

type sourceState struct {
	active      int
	windowStart time.Time
	opened      int
}

func newSources(cfg Config) *sources {
	return &sources{
		perSource: cfg.MaxConnectionsPerSource,
		perMinute: cfg.ConnectionsPerMinute,
		max:       cfg.TrackedSources,
		window:    time.Minute,
		m:         make(map[netip.Prefix]*sourceState),
	}
}

// admit counts a new connection from key, or returns the name of the limit it is over.
func (s *sources) admit(key netip.Prefix, now time.Time) (refusal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, known := s.m[key]
	if !known {
		if len(s.m) >= s.max {
			s.sweep(now)
		}
		if len(s.m) >= s.max {
			return CountRefusedSourcesFull
		}
		st = &sourceState{windowStart: now}
		s.m[key] = st
	}
	if now.Sub(st.windowStart) >= s.window {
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

// release counts a connection from key as closed.
func (s *sources) release(key netip.Prefix) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.m[key]; ok && st.active > 0 {
		st.active--
	}
}

// sweep forgets the sources with no open connection whose minute is over. The caller holds the lock.
func (s *sources) sweep(now time.Time) {
	for k, st := range s.m {
		if st.active == 0 && now.Sub(st.windowStart) >= s.window {
			delete(s.m, k)
		}
	}
}

func (s *sources) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}
