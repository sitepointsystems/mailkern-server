package smtpd

import (
	"crypto/tls"
	"fmt"
	"time"
)

// Config holds the SMTP server's settings. Every limit is a setting with a hard ceiling (Ceilings); Validate
// refuses a value of zero, a negative value or one above its ceiling. The defaults are the M1 values of
// docs/MAILSERVER.md, section 4, "Limits".
type Config struct {
	// Hostname is our name in the greeting and the EHLO reply.
	Hostname string
	// TLS, when set, makes STARTTLS available. Its certificate comes from the ACME client (M1.20); the tests
	// pass one they made. TLS below 1.2 is never offered, whatever this config says.
	TLS *tls.Config
	// TLSReady, when set, is asked before STARTTLS is offered or taken: false while the certificate is not there yet
	// (the ACME client's first order, M1.21), so a sender is never offered a handshake that would fail.
	TLSReady func() bool

	MaxConnections          int // at once, on this listener
	MaxConnectionsPerSource int // at once, from one IPv4 address or one IPv6 /64
	ConnectionsPerMinute    int // new connections per source per minute
	TrackedSources          int // sources remembered for the two limits above; when full, new ones are refused

	MaxCommands             int   // per session
	MaxMessages             int   // transactions (MAIL accepted) per session
	MaxRecipientsPerMessage int   // accepted recipients per message
	MaxRecipientsPerSession int   // RCPT commands per session
	MaxMessageSize          int64 // bytes, as received after dot-unstuffing; announced in SIZE

	GreetingDelay  time.Duration // a client that talks before the greeting is dropped; zero turns the check off
	IdleTimeout    time.Duration // waiting for a command
	DataTimeout    time.Duration // waiting for a line once DATA has begun
	SessionTimeout time.Duration // the whole session

	ErrorsBeforeTarpit int           // error replies before each further one is delayed
	TarpitDelay        time.Duration // the delay before each error reply after that
	MaxErrors          int           // error replies after which the session is closed with 421

	// Submission makes the listener a submission one (587 or 465, NewSubmission): AUTH is offered inside TLS
	// and required before MAIL. ImplicitTLS makes the connection TLS from its first byte (465); without it,
	// STARTTLS is offered (587). InsecureAuth lets AUTH work without TLS; only tests set it.
	Submission   bool
	ImplicitTLS  bool
	InsecureAuth bool

	MaxAuthFailures        int           // failed logins in one session before it is closed
	AuthFailuresPerSource  int           // failed logins from one source in AuthFailureWindow before logins are refused
	AuthFailureWindow      time.Duration // the window of the two counts
	AuthFailureDelay       time.Duration // the wait before a failed login is answered
	AuthFailuresPerAccount int           // failed logins for one user name before each attempt waits
	AccountFailureDelay    time.Duration // that wait: a slow-down, never a lock
}

// DefaultSubmissionConfig returns the M2 values for a submission listener: DefaultConfig with Submission set
// and no greeting delay (clients wait for the greeting; the early-talker check is for port 25).
func DefaultSubmissionConfig(hostname string, implicitTLS bool) Config {
	c := DefaultConfig(hostname)
	c.Submission, c.ImplicitTLS, c.GreetingDelay = true, implicitTLS, 0
	return c
}

// DefaultConfig returns the M1 values.
func DefaultConfig(hostname string) Config {
	return Config{
		Hostname:                hostname,
		MaxConnections:          200,
		MaxConnectionsPerSource: 10,
		ConnectionsPerMinute:    60,
		TrackedSources:          65536,
		MaxCommands:             1000,
		MaxMessages:             100,
		MaxRecipientsPerMessage: 100,
		MaxRecipientsPerSession: 1000,
		MaxMessageSize:          25 << 20,
		GreetingDelay:           time.Second,
		IdleTimeout:             5 * time.Minute,
		DataTimeout:             10 * time.Minute,
		SessionTimeout:          30 * time.Minute,
		ErrorsBeforeTarpit:      3,
		TarpitDelay:             time.Second,
		MaxErrors:               10,
		MaxAuthFailures:         3,
		AuthFailuresPerSource:   5,
		AuthFailureWindow:       15 * time.Minute,
		AuthFailureDelay:        time.Second,
		AuthFailuresPerAccount:  10,
		AccountFailureDelay:     5 * time.Second,
	}
}

// Ceilings are the hard upper limits of the settings.
var Ceilings = Config{
	MaxConnections:          2000,
	MaxConnectionsPerSource: 100,
	ConnectionsPerMinute:    600,
	TrackedSources:          1 << 20,
	MaxCommands:             10000,
	MaxMessages:             1000,
	MaxRecipientsPerMessage: 1000,
	MaxRecipientsPerSession: 10000,
	MaxMessageSize:          50 << 20,
	GreetingDelay:           30 * time.Second,
	IdleTimeout:             30 * time.Minute,
	DataTimeout:             30 * time.Minute,
	SessionTimeout:          2 * time.Hour,
	ErrorsBeforeTarpit:      100,
	TarpitDelay:             30 * time.Second,
	MaxErrors:               100,
	MaxAuthFailures:         10,
	AuthFailuresPerSource:   100,
	AuthFailureWindow:       24 * time.Hour,
	AuthFailureDelay:        10 * time.Second,
	AuthFailuresPerAccount:  1000,
	AccountFailureDelay:     time.Minute,
}

// Validate checks every setting against its ceiling.
func (c Config) Validate() error {
	if !validDomain(c.Hostname) {
		return fmt.Errorf("smtpd: the hostname %q is not a domain name", c.Hostname)
	}
	ints := []struct {
		name       string
		value, max int64
		zeroOK     bool
	}{
		{"MaxConnections", int64(c.MaxConnections), int64(Ceilings.MaxConnections), false},
		{"MaxConnectionsPerSource", int64(c.MaxConnectionsPerSource), int64(Ceilings.MaxConnectionsPerSource), false},
		{"ConnectionsPerMinute", int64(c.ConnectionsPerMinute), int64(Ceilings.ConnectionsPerMinute), false},
		{"TrackedSources", int64(c.TrackedSources), int64(Ceilings.TrackedSources), false},
		{"MaxCommands", int64(c.MaxCommands), int64(Ceilings.MaxCommands), false},
		{"MaxMessages", int64(c.MaxMessages), int64(Ceilings.MaxMessages), false},
		{"MaxRecipientsPerMessage", int64(c.MaxRecipientsPerMessage), int64(Ceilings.MaxRecipientsPerMessage), false},
		{"MaxRecipientsPerSession", int64(c.MaxRecipientsPerSession), int64(Ceilings.MaxRecipientsPerSession), false},
		{"MaxMessageSize", c.MaxMessageSize, Ceilings.MaxMessageSize, false},
		{"GreetingDelay", int64(c.GreetingDelay), int64(Ceilings.GreetingDelay), true},
		{"IdleTimeout", int64(c.IdleTimeout), int64(Ceilings.IdleTimeout), false},
		{"DataTimeout", int64(c.DataTimeout), int64(Ceilings.DataTimeout), false},
		{"SessionTimeout", int64(c.SessionTimeout), int64(Ceilings.SessionTimeout), false},
		{"ErrorsBeforeTarpit", int64(c.ErrorsBeforeTarpit), int64(Ceilings.ErrorsBeforeTarpit), true},
		{"TarpitDelay", int64(c.TarpitDelay), int64(Ceilings.TarpitDelay), true},
		{"MaxErrors", int64(c.MaxErrors), int64(Ceilings.MaxErrors), false},
		{"MaxAuthFailures", int64(c.MaxAuthFailures), int64(Ceilings.MaxAuthFailures), false},
		{"AuthFailuresPerSource", int64(c.AuthFailuresPerSource), int64(Ceilings.AuthFailuresPerSource), false},
		{"AuthFailureWindow", int64(c.AuthFailureWindow), int64(Ceilings.AuthFailureWindow), false},
		{"AuthFailureDelay", int64(c.AuthFailureDelay), int64(Ceilings.AuthFailureDelay), true},
		{"AuthFailuresPerAccount", int64(c.AuthFailuresPerAccount), int64(Ceilings.AuthFailuresPerAccount), false},
		{"AccountFailureDelay", int64(c.AccountFailureDelay), int64(Ceilings.AccountFailureDelay), true},
	}
	if c.ImplicitTLS && (c.TLS == nil || !c.Submission) {
		return fmt.Errorf("smtpd: implicit TLS is for a submission listener with a certificate")
	}
	for _, s := range ints {
		if s.value < 0 || s.value == 0 && !s.zeroOK || s.value > s.max {
			return fmt.Errorf("smtpd: %s is %d; it must be %s %d", s.name, s.value, map[bool]string{true: "0 to", false: "1 to"}[s.zeroOK], s.max)
		}
	}
	return nil
}
