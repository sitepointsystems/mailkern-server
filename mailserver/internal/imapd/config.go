package imapd

import (
	"crypto/tls"
	"errors"
	"fmt"
	"time"
)

// Config holds one IMAP listener's settings. Every limit is a setting with a hard ceiling (Ceilings); Validate
// refuses a value of zero, a negative value or one above its ceiling. The defaults are the M1 values of
// docs/MAILSERVER.md, section 4, "Limits".
type Config struct {
	// Hostname is our name in the greeting.
	Hostname string
	// TLS is the certificate. With ImplicitTLS the connection is TLS from its first byte (993); without it,
	// STARTTLS is offered (143) when TLS is set. TLS below 1.2 is never offered, whatever this config says.
	TLS         *tls.Config
	ImplicitTLS bool
	// InsecureAuth lets LOGIN and AUTHENTICATE work without TLS. Only tests set it; the daemon never does, so a
	// password is never sent in clear text to mk-mail (LOGINDISABLED until STARTTLS).
	InsecureAuth bool

	MaxConnections          int // at once, on this listener
	MaxConnectionsPerSource int // at once, from one IPv4 address or one IPv6 /64
	ConnectionsPerMinute    int // new connections per source per minute
	TrackedSources          int // sources remembered for the limits per source; when full, new ones are refused

	MaxCommandBytes   int // one command line with its literals (64 KiB), APPEND's message literal apart
	MaxNonSyncLiteral int // a non-synchronising literal, {n+} (LITERAL-, RFC 7888): 4 KiB
	MaxAppendBytes    int // APPEND's message literal, streamed into the store (25 MiB, the SMTP size)

	MaxConnectionsPerAccount int // sessions logged in to one mailbox at once, over every listener that shares limits

	MaxAuthFailures        int           // failed logins in one session before it is closed
	AuthFailuresPerSource  int           // failed logins from one source in AuthFailureWindow before logins are refused
	AuthFailureWindow      time.Duration // the window of AuthFailuresPerSource and AuthFailuresPerAccount
	AuthFailureDelay       time.Duration // the wait before a failed login is answered
	AuthFailuresPerAccount int           // failed logins for one user name, from any source, before each attempt waits
	AccountFailureDelay    time.Duration // that wait: a slow-down, never a lock an attacker could use against the user

	CommandsPerSecond int // the commands a session may send per second on average; faster ones wait
	CommandBurst      int // the commands a session may send at once before the rate applies

	MaxErrors int // BAD replies in one session before it is closed

	LoginTimeout     time.Duration // a session that has not logged in within this time is closed
	IdleTimeout      time.Duration // waiting for a command once logged in (RFC 9051: at least 30 minutes)
	IdleKeepalive    time.Duration // under IDLE, "* OK Still here" this often, so NAT and firewalls keep the line open
	HandshakeTimeout time.Duration // the TLS handshake
	WriteTimeout     time.Duration // writing one reply
}

// DefaultConfig returns the M1 values.
func DefaultConfig(hostname string) Config {
	return Config{
		Hostname:                 hostname,
		MaxConnections:           1000,
		MaxConnectionsPerSource:  20,
		ConnectionsPerMinute:     60,
		TrackedSources:           65536,
		MaxCommandBytes:          64 << 10,
		MaxNonSyncLiteral:        4 << 10,
		MaxAppendBytes:           25 << 20,
		MaxConnectionsPerAccount: 20,
		MaxAuthFailures:          3,
		AuthFailuresPerSource:    10,
		AuthFailureWindow:        10 * time.Minute,
		AuthFailureDelay:         time.Second,
		AuthFailuresPerAccount:   10,
		AccountFailureDelay:      5 * time.Second,
		CommandsPerSecond:        50,
		CommandBurst:             500,
		MaxErrors:                20,
		LoginTimeout:             2 * time.Minute,
		IdleTimeout:              30 * time.Minute,
		IdleKeepalive:            2 * time.Minute,
		HandshakeTimeout:         30 * time.Second,
		WriteTimeout:             time.Minute,
	}
}

// Ceilings are the hard upper limits of the settings.
var Ceilings = Config{
	MaxConnections:           10000,
	MaxConnectionsPerSource:  200,
	ConnectionsPerMinute:     600,
	TrackedSources:           1 << 20,
	MaxCommandBytes:          1 << 20,
	MaxNonSyncLiteral:        4 << 10,
	MaxAppendBytes:           50 << 20, // below the store's largest message file
	MaxConnectionsPerAccount: 200,
	AuthFailuresPerAccount:   1000,
	AccountFailureDelay:      time.Minute,
	CommandsPerSecond:        1000,
	CommandBurst:             10000,
	IdleKeepalive:            29 * time.Minute,
	MaxAuthFailures:          10,
	AuthFailuresPerSource:    100,
	AuthFailureWindow:        24 * time.Hour,
	AuthFailureDelay:         10 * time.Second,
	MaxErrors:                100,
	LoginTimeout:             10 * time.Minute,
	IdleTimeout:              2 * time.Hour,
	HandshakeTimeout:         2 * time.Minute,
	WriteTimeout:             10 * time.Minute,
}

// Validate checks every setting against its ceiling.
func (c Config) Validate() error {
	if !validHostname(c.Hostname) {
		return fmt.Errorf("imapd: the hostname %q is not a domain name", c.Hostname)
	}
	if c.ImplicitTLS && c.TLS == nil {
		return errors.New("imapd: implicit TLS needs a certificate")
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
		{"MaxCommandBytes", int64(c.MaxCommandBytes), int64(Ceilings.MaxCommandBytes), false},
		{"MaxNonSyncLiteral", int64(c.MaxNonSyncLiteral), int64(Ceilings.MaxNonSyncLiteral), false},
		{"MaxAppendBytes", int64(c.MaxAppendBytes), int64(Ceilings.MaxAppendBytes), false},
		{"MaxConnectionsPerAccount", int64(c.MaxConnectionsPerAccount), int64(Ceilings.MaxConnectionsPerAccount), false},
		{"AuthFailuresPerAccount", int64(c.AuthFailuresPerAccount), int64(Ceilings.AuthFailuresPerAccount), false},
		{"AccountFailureDelay", int64(c.AccountFailureDelay), int64(Ceilings.AccountFailureDelay), true},
		{"CommandsPerSecond", int64(c.CommandsPerSecond), int64(Ceilings.CommandsPerSecond), false},
		{"CommandBurst", int64(c.CommandBurst), int64(Ceilings.CommandBurst), false},
		{"IdleKeepalive", int64(c.IdleKeepalive), int64(Ceilings.IdleKeepalive), false},
		{"MaxAuthFailures", int64(c.MaxAuthFailures), int64(Ceilings.MaxAuthFailures), false},
		{"AuthFailuresPerSource", int64(c.AuthFailuresPerSource), int64(Ceilings.AuthFailuresPerSource), false},
		{"AuthFailureWindow", int64(c.AuthFailureWindow), int64(Ceilings.AuthFailureWindow), false},
		{"AuthFailureDelay", int64(c.AuthFailureDelay), int64(Ceilings.AuthFailureDelay), true},
		{"MaxErrors", int64(c.MaxErrors), int64(Ceilings.MaxErrors), false},
		{"LoginTimeout", int64(c.LoginTimeout), int64(Ceilings.LoginTimeout), false},
		{"IdleTimeout", int64(c.IdleTimeout), int64(Ceilings.IdleTimeout), false},
		{"HandshakeTimeout", int64(c.HandshakeTimeout), int64(Ceilings.HandshakeTimeout), false},
		{"WriteTimeout", int64(c.WriteTimeout), int64(Ceilings.WriteTimeout), false},
	}
	for _, s := range ints {
		if s.value < 0 || s.value == 0 && !s.zeroOK || s.value > s.max {
			return fmt.Errorf("imapd: %s is %d; it must be %s %d", s.name, s.value, map[bool]string{true: "0 to", false: "1 to"}[s.zeroOK], s.max)
		}
	}
	if c.MaxNonSyncLiteral > c.MaxCommandBytes {
		return errors.New("imapd: MaxNonSyncLiteral cannot be above MaxCommandBytes")
	}
	return nil
}

// validHostname: letters, digits, hyphens and dots, 253 bytes at most, labels of 1 to 63.
func validHostname(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	label := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '.':
			if label == 0 {
				return false
			}
			label = 0
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-':
			label++
			if label > 63 {
				return false
			}
		default:
			return false
		}
	}
	return label > 0
}
