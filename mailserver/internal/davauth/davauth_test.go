package davauth

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var mbA = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

// checker answers by the password: "right" opens mbA, "paused" is refused, "down" cannot be checked, "broken"
// gives an account without store ids, and anything else is wrong. It counts its calls.
type checker struct{ calls atomic.Int32 }

func (c *checker) Check(_ context.Context, user, pass string, _ netip.Addr) (Account, error) {
	c.calls.Add(1)
	switch pass {
	case "right":
		return Account{Address: user, Tenant: mbA.Tenant, Mailbox: mbA}, nil
	case "paused":
		return Account{}, &Refused{Reason: "mailbox_paused"}
	case "down":
		return Account{}, errors.New("the control plane does not answer")
	case "broken":
		return Account{Address: user}, nil
	}
	return Account{}, ErrBadLogin
}

func newGuard(t *testing.T) (*Guard, *checker, *int) {
	t.Helper()
	c := &checker{}
	g, err := New(DefaultConfig("Mailkern CalDAV"), c, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	slept := new(int)
	g.sleep = func(context.Context, time.Duration) { *slept++ }
	return g, c, slept
}

func login(g *Guard, from, user, pass string) (*httptest.ResponseRecorder, Account, bool) {
	r := httptest.NewRequest("PROPFIND", "/dav/", nil)
	r.Header.Set("X-Forwarded-For", from)
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	w := httptest.NewRecorder()
	acc, ok := g.Login(w, r)
	return w, acc, ok
}

func TestLoginAnswers(t *testing.T) {
	g, c, slept := newGuard(t)
	w, _, ok := login(g, "192.0.2.1", "", "")
	if ok || w.Code != 401 || w.Header().Get("WWW-Authenticate") != `Basic realm="Mailkern CalDAV", charset="UTF-8"` || c.calls.Load() != 0 {
		t.Fatalf("no credentials: %d %v", w.Code, w.Header())
	}
	w, acc, ok := login(g, "192.0.2.1", "One@Example.com", "right")
	if !ok || acc.Address != "one@example.com" || acc.Mailbox != mbA {
		t.Fatalf("right: %d %+v", w.Code, acc)
	}
	// a calendar client logs in on every request: the second costs no check
	if _, _, ok := login(g, "192.0.2.1", "one@example.com", "right"); !ok || c.calls.Load() != 1 {
		t.Fatalf("cached: %v, %d checks", ok, c.calls.Load())
	}
	for pass, code := range map[string]int{"wrong": 401, "paused": 403, "down": 503, "broken": 500} {
		w, _, ok := login(g, "192.0.2.2", "one@example.com", pass)
		if ok || w.Code != code {
			t.Fatalf("%s: %d, want %d", pass, w.Code, code)
		}
	}
	if *slept != 1 {
		t.Fatalf("only the wrong password waits: %d waits", *slept)
	}
	if w, _, _ := login(g, "192.0.2.2", "one@example.com", "down"); w.Header().Get("Retry-After") == "" {
		t.Fatal("503 without Retry-After")
	}
}

// Too many failures from one source block its logins (429), right ones too, while another source still logs in;
// a user name with many failures is slowed down, never locked.
func TestFailuresAreLimited(t *testing.T) {
	g, _, slept := newGuard(t)
	for range g.cfg.FailuresPerSource {
		if w, _, _ := login(g, "2001:db8:1:2::1", "one@example.com", "wrong"); w.Code != 401 {
			t.Fatalf("%d", w.Code)
		}
	}
	if w, _, ok := login(g, "2001:db8:1:2::99", "one@example.com", "right"); ok || w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("the same /64: %d", w.Code)
	}
	*slept = 0
	if _, _, ok := login(g, "192.0.2.3", "one@example.com", "right"); !ok || *slept != 1 {
		t.Fatalf("another source: %v, %d waits (the name's slow-down)", ok, *slept)
	}
	g.now = func() time.Time { return time.Now().Add(g.cfg.FailureWindow) }
	if _, _, ok := login(g, "2001:db8:1:2::1", "one@example.com", "right"); !ok {
		t.Fatal("the block outlasted its window")
	}
}

// Credentials not in the form of RFC 7617 are not checked.
func TestMalformedCredentials(t *testing.T) {
	g, c, _ := newGuard(t)
	for _, h := range []string{"Bearer x", "Basic !!!", "Basic " + b64("nocolon"), "Basic " + b64(":pw"), "Basic " + b64("a b:pw"), "Basic " + b64("u:"), "Basic " + strings.Repeat("A", maxAuthHeader)} {
		r := httptest.NewRequest("PROPFIND", "/dav/", nil)
		r.Header.Set("Authorization", h)
		w := httptest.NewRecorder()
		if _, ok := g.Login(w, r); ok || w.Code != http.StatusUnauthorized {
			t.Fatalf("%q: %d", h, w.Code)
		}
	}
	if c.calls.Load() != 0 {
		t.Fatalf("%d checks", c.calls.Load())
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestConfigIsChecked(t *testing.T) {
	good := DefaultConfig("Mailkern CalDAV")
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"empty realm":   func(c *Config) { c.Realm = "" },
		"quoted realm":  func(c *Config) { c.Realm = `a"b` },
		"zero delay":    func(c *Config) { c.FailureDelay = 0 },
		"over ceiling":  func(c *Config) { c.FailuresPerSource = Ceilings.FailuresPerSource + 1 },
		"no cache time": func(c *Config) { c.LoginCacheTime = 0 },
	} {
		c := good
		change(&c)
		if c.Validate() == nil {
			t.Fatalf("%s passed", name)
		}
	}
	if _, err := New(good, nil, slog.Default()); err == nil {
		t.Fatal("no checker")
	}
}
