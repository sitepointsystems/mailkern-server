package jmapd

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Config holds the JMAP server's settings. Every limit has a hard ceiling (Ceilings); Validate refuses a value of
// zero, a negative value or one above its ceiling. The defaults are the limits of docs/MAILSERVER.md section 4:
// maxSizeRequest 10 MB, maxCallsInRequest 16, maxObjectsInGet 500, JSON depth 32.
type Config struct {
	// PublicURL is the https origin clients reach the server at, such as "https://mail.example.com"; the session's
	// URLs are built on it. Empty: the request's Host, with https.
	PublicURL string
	// InsecureHTTP lets credentials be sent without TLS. Only tests set it. Otherwise a request must come over TLS,
	// or from the proxy with "X-Forwarded-Proto: https" (the proxy ends TLS; the container network is trusted, as
	// it is for the service token).
	InsecureHTTP bool

	MaxSizeRequest        int // bytes of one API request (RFC 8620 maxSizeRequest)
	MaxCallsInRequest     int // method calls in one request
	MaxObjectsInGet       int // ids in one /get
	MaxObjectsInSet       int // creates, updates and destroys in one /set
	MaxConcurrentRequests int // API requests at once per account
	MaxSizeUpload         int // bytes of one upload
	MaxConcurrentUpload   int // uploads at once per account
	MaxDepth              int // nesting of arrays and objects in a request

	AuthFailureDelay       time.Duration // the wait before a failed login is answered
	AuthFailuresPerSource  int           // failed logins from one source in AuthFailureWindow before logins are refused
	AuthFailureWindow      time.Duration // the window of both failure counts
	AuthFailuresPerAccount int           // failed logins for one user name before each attempt waits
	AccountFailureDelay    time.Duration // that wait: a slow-down, never a lock
	TrackedSources         int           // sources and names remembered for the failure counts

	// A right login is remembered (as an HMAC of name and password, never the password) for LoginCacheTime, so
	// that the password hash is not computed on every request; a password change takes effect within that time.
	LoginCacheTime    time.Duration
	LoginCacheEntries int
}

// DefaultConfig returns the M4 values.
func DefaultConfig() Config {
	return Config{
		MaxSizeRequest:         10_000_000,
		MaxCallsInRequest:      16,
		MaxObjectsInGet:        500,
		MaxObjectsInSet:        500,
		MaxConcurrentRequests:  4,
		MaxSizeUpload:          25 << 20,
		MaxConcurrentUpload:    4,
		MaxDepth:               32,
		AuthFailureDelay:       time.Second,
		AuthFailuresPerSource:  10,
		AuthFailureWindow:      10 * time.Minute,
		AuthFailuresPerAccount: 10,
		AccountFailureDelay:    5 * time.Second,
		TrackedSources:         65536,
		LoginCacheTime:         5 * time.Minute,
		LoginCacheEntries:      10000,
	}
}

// Ceilings are the hard upper limits of the settings.
var Ceilings = Config{
	MaxSizeRequest:         50_000_000,
	MaxCallsInRequest:      64,
	MaxObjectsInGet:        5000,
	MaxObjectsInSet:        5000,
	MaxConcurrentRequests:  32,
	MaxSizeUpload:          50 << 20,
	MaxConcurrentUpload:    32,
	MaxDepth:               64,
	AuthFailureDelay:       10 * time.Second,
	AuthFailuresPerSource:  100,
	AuthFailureWindow:      24 * time.Hour,
	AuthFailuresPerAccount: 1000,
	AccountFailureDelay:    time.Minute,
	TrackedSources:         1 << 20,
	LoginCacheTime:         time.Hour,
	LoginCacheEntries:      1 << 20,
}

// Validate checks every setting against its ceiling, and the public URL.
func (c Config) Validate() error {
	if c.PublicURL != "" {
		u, err := url.Parse(c.PublicURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("jmapd: the public URL must be an https origin, such as https://mail.example.com")
		}
	}
	ints := []struct {
		name       string
		value, max int64
		zeroOK     bool
	}{
		{"MaxSizeRequest", int64(c.MaxSizeRequest), int64(Ceilings.MaxSizeRequest), false},
		{"MaxCallsInRequest", int64(c.MaxCallsInRequest), int64(Ceilings.MaxCallsInRequest), false},
		{"MaxObjectsInGet", int64(c.MaxObjectsInGet), int64(Ceilings.MaxObjectsInGet), false},
		{"MaxObjectsInSet", int64(c.MaxObjectsInSet), int64(Ceilings.MaxObjectsInSet), false},
		{"MaxConcurrentRequests", int64(c.MaxConcurrentRequests), int64(Ceilings.MaxConcurrentRequests), false},
		{"MaxSizeUpload", int64(c.MaxSizeUpload), int64(Ceilings.MaxSizeUpload), false},
		{"MaxConcurrentUpload", int64(c.MaxConcurrentUpload), int64(Ceilings.MaxConcurrentUpload), false},
		{"MaxDepth", int64(c.MaxDepth), int64(Ceilings.MaxDepth), false},
		{"AuthFailureDelay", int64(c.AuthFailureDelay), int64(Ceilings.AuthFailureDelay), true},
		{"AuthFailuresPerSource", int64(c.AuthFailuresPerSource), int64(Ceilings.AuthFailuresPerSource), false},
		{"AuthFailureWindow", int64(c.AuthFailureWindow), int64(Ceilings.AuthFailureWindow), false},
		{"AuthFailuresPerAccount", int64(c.AuthFailuresPerAccount), int64(Ceilings.AuthFailuresPerAccount), false},
		{"AccountFailureDelay", int64(c.AccountFailureDelay), int64(Ceilings.AccountFailureDelay), true},
		{"TrackedSources", int64(c.TrackedSources), int64(Ceilings.TrackedSources), false},
		{"LoginCacheTime", int64(c.LoginCacheTime), int64(Ceilings.LoginCacheTime), true},
		{"LoginCacheEntries", int64(c.LoginCacheEntries), int64(Ceilings.LoginCacheEntries), false},
	}
	for _, s := range ints {
		if s.value < 0 || s.value == 0 && !s.zeroOK || s.value > s.max {
			return fmt.Errorf("jmapd: %s is %d; it must be %s %d", s.name, s.value, map[bool]string{true: "0 to", false: "1 to"}[s.zeroOK], s.max)
		}
	}
	return nil
}
