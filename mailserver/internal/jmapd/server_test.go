package jmapd

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The session resource: 401 with a Basic challenge without credentials (what the deploy check expects), the
// session with credentials at both URLs, its URLs on the public origin, and the same account id every time.
func TestSession(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.PublicURL = "https://mail.example.com/" })
	r := ts.call(t, http.MethodGet, "/.well-known/jmap", "", "", "", nil)
	if r.status != 401 || !strings.HasPrefix(r.header.Get("WWW-Authenticate"), "Basic realm=") || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", r.status, r.header)
	}
	for _, path := range []string{"/.well-known/jmap", "/jmap/session"} {
		r = ts.call(t, http.MethodGet, path, "", userOne, passOne, nil)
		if r.status != 200 || r.header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %s", path, r.status, r.body)
		}
		s := r.json(t)
		id := accountID(mbOne)
		acc, ok := s["accounts"].(map[string]any)[id].(map[string]any)
		if !ok || acc["name"] != userOne || acc["isPersonal"] != true || acc["isReadOnly"] != false {
			t.Fatalf("%s", r.body)
		}
		core := s["capabilities"].(map[string]any)[CapCore].(map[string]any)
		if core["maxSizeRequest"] != 10_000_000.0 || core["maxCallsInRequest"] != 16.0 || core["maxObjectsInGet"] != 500.0 {
			t.Fatalf("%v", core)
		}
		if s["username"] != userOne || s["apiUrl"] != "https://mail.example.com/jmap/api" ||
			s["downloadUrl"] != "https://mail.example.com/jmap/download/{accountId}/{blobId}/{name}?accept={type}" ||
			s["uploadUrl"] != "https://mail.example.com/jmap/upload/{accountId}/" || !strings.Contains(s["eventSourceUrl"].(string), "{types}") ||
			len(s["state"].(string)) != 16 {
			t.Fatalf("%s", r.body)
		}
	}
	// Two accounts, two ids and two states; the same account, the same state.
	a := ts.call(t, http.MethodGet, "/jmap/session", "", userTwo, passTwo, nil).json(t)
	b := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if _, ok := a["accounts"].(map[string]any)[accountID(mbTwo)]; !ok || a["state"] == b["state"] {
		t.Fatalf("%v %v", a, b)
	}
}

// Without a configured origin the URLs use the request's Host, with https.
func TestSessionURLsFromTheHost(t *testing.T) {
	ts := newTestServer(t, nil)
	s := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if !strings.HasPrefix(s["apiUrl"].(string), "https://127.0.0.1:") {
		t.Fatalf("%v", s["apiUrl"])
	}
	if accountID(mbOne) != "m"+strings.ReplaceAll(mbOne.ID, "-", "") || !validID(accountID(mbOne)) {
		t.Fatal(accountID(mbOne))
	}
}

// A password is taken over TLS only: a plain request (no X-Forwarded-Proto: https) is refused before its
// credentials are checked.
func TestHTTPSOnly(t *testing.T) {
	ts := newTestServer(t, nil)
	for _, proto := range []string{"", "http"} {
		r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, map[string]string{"X-Forwarded-Proto": proto})
		if r.status != 403 || !strings.Contains(string(r.body), "https only") {
			t.Fatalf("%d %s", r.status, r.body)
		}
	}
	if ts.auth.count() != 0 || ts.Counters()[CountInsecure] != 2 {
		t.Fatalf("%d %v", ts.auth.count(), ts.Counters())
	}
}

// Wrong, refused and unavailable logins; credentials that are not Basic; a right login is checked once and then
// taken from the cache; the password and failed names are not logged.
func TestLogins(t *testing.T) {
	ts := newTestServer(t, nil)
	for name, c := range map[string]struct {
		user, pass string
		header     string
		status     int
	}{
		"wrong password":  {userOne, "wrong-password-x", "", 401},
		"unknown":         {"nobody@example.com", "wrong-password-y", "", 401},
		"paused":          {userPaused, passOne, "", 403},
		"down":            {userDown, passOne, "", 503},
		"bearer":          {"", "", "Bearer abc", 401},
		"not base64":      {"", "", "Basic !!!", 401},
		"no colon":        {"", "", "Basic b25l", 401},
		"empty password":  {"", "", "Basic b25lOg==", 401},
		"space in a name": {"o ne@example.com", passOne, "", 401},
		"long password":   {userOne, strings.Repeat("p", maxPassword+1), "", 401},
	} {
		var h map[string]string
		if c.header != "" {
			h = map[string]string{"Authorization": c.header}
		}
		r := ts.call(t, http.MethodGet, "/jmap/session", "", c.user, c.pass, h)
		if r.status != c.status {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	if r := ts.call(t, http.MethodGet, "/jmap/session", "", userDown, passOne, nil); r.header.Get("Retry-After") != "30" {
		t.Fatalf("%v", r.header)
	}
	before := ts.auth.count()
	for range 3 {
		if r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil); r.status != 200 {
			t.Fatal(r.status)
		}
	}
	if got := ts.auth.count() - before; got != 1 {
		t.Fatalf("checked %d times", got)
	}
	cs := ts.Counters()
	if cs[CountLoginFailed] != 2 || cs[CountLoginRefused] != 1 || cs[CountLoginUnavailable] != 2 || cs[CountLoginCached] != 2 || cs[CountNoCredentials] < 5 {
		t.Fatalf("%v", cs)
	}
	logs := ts.logs.String()
	if strings.Contains(logs, "wrong-password") || strings.Contains(logs, passOne) || strings.Contains(logs, "nobody@") || !strings.Contains(logs, `"msg":"jmap login"`) {
		t.Fatal(logs)
	}
}

// Failed logins per source (the proxy's X-Forwarded-For, its last entry) refuse that source; past the limit per
// account, each attempt for the name waits, from any source, and the right password still works.
func TestLoginLimits(t *testing.T) {
	ts := newTestServer(t, func(c *Config) {
		c.AuthFailuresPerSource, c.AuthFailuresPerAccount, c.AccountFailureDelay = 2, 3, 30*time.Second
	})
	from := func(ip string) map[string]string { return map[string]string{"X-Forwarded-For": "203.0.113.9, " + ip} }
	for range 2 {
		ts.call(t, http.MethodGet, "/jmap/session", "", userOne, "wrong-one", from("192.0.2.1"))
	}
	r := ts.call(t, http.MethodGet, "/jmap/session", "", userTwo, passTwo, from("192.0.2.1"))
	if r.status != 429 || r.header.Get("Retry-After") == "" {
		t.Fatalf("%d", r.status)
	}
	// The first entry is the client's claim; the last is the proxy's: another last address is another source.
	if r := ts.call(t, http.MethodGet, "/jmap/session", "", userTwo, passTwo, from("192.0.2.2")); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	ts.call(t, http.MethodGet, "/jmap/session", "", userOne, "wrong-one", from("192.0.2.3"))
	if r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, from("192.0.2.4")); r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	if cs := ts.Counters(); cs[CountLoginsBlocked] != 1 || cs[CountLoginsSlowed] != 1 {
		t.Fatalf("%v", cs)
	}
	if w := *ts.waits; w[len(w)-1] != 30*time.Second {
		t.Fatalf("%v", w)
	}
	ts.auth.mu.Lock()
	defer ts.auth.mu.Unlock()
	if ts.auth.seen[len(ts.auth.seen)-1].String() != "192.0.2.4" {
		t.Fatalf("%v", ts.auth.seen)
	}
}

// Paths and methods: the API takes POST only, unknown paths are 404 without a login, and upload, download and
// the event source want a login, then their method and their path's parts.
func TestRoutes(t *testing.T) {
	ts := newTestServer(t, nil)
	if r := ts.call(t, http.MethodGet, "/jmap/api", "", userOne, passOne, nil); r.status != 405 {
		t.Fatalf("%d", r.status)
	}
	if r := ts.call(t, http.MethodPost, "/jmap/session", "{}", userOne, passOne, nil); r.status != 405 {
		t.Fatalf("%d", r.status)
	}
	if r := ts.call(t, http.MethodGet, "/healthz", "", "", "", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/jmap/upload/m1/", 405},
		{http.MethodPost, "/jmap/upload/m1/x", 404},
		{http.MethodPost, "/jmap/upload/m1/", 404}, // another account
		{http.MethodPost, "/jmap/download/m1/b1/x", 405},
		{http.MethodGet, "/jmap/download/m1/b1", 404},
		{http.MethodGet, "/jmap/download/m1/b1/x", 404},
		{http.MethodPost, "/jmap/eventsource", 405},
	} {
		if r := ts.call(t, c.method, c.path, "", "", "", nil); r.status != 401 {
			t.Fatalf("%s %s without a login: %d", c.method, c.path, r.status)
		}
		if r := ts.call(t, c.method, c.path, "", userOne, passOne, nil); r.status != c.want {
			t.Fatalf("%s %s: %d, want %d", c.method, c.path, r.status, c.want)
		}
	}
}

func TestConfig(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"http origin":     func(c *Config) { c.PublicURL = "http://mail.example.com" },
		"a path":          func(c *Config) { c.PublicURL = "https://mail.example.com/jmap" },
		"user info":       func(c *Config) { c.PublicURL = "https://u@mail.example.com" },
		"no host":         func(c *Config) { c.PublicURL = "https://" },
		"no calls":        func(c *Config) { c.MaxCallsInRequest = 0 },
		"too large":       func(c *Config) { c.MaxSizeRequest = Ceilings.MaxSizeRequest + 1 },
		"negative delay":  func(c *Config) { c.AuthFailureDelay = -1 },
		"deep":            func(c *Config) { c.MaxDepth = 65 },
		"no cache places": func(c *Config) { c.LoginCacheEntries = 0 },
	} {
		cfg := DefaultConfig()
		change(&cfg)
		if cfg.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidHost(t *testing.T) {
	for _, h := range []string{"mail.example.com", "mail.example.com:8443", "127.0.0.1:80", "[::1]:443", "localhost"} {
		if !validHost(h) {
			t.Errorf("%q refused", h)
		}
	}
	for _, h := range []string{"", "a b", "mail.example.com:0", "mail..example.com", "x/y", "mail.example.com:99999", strings.Repeat("a", 64) + ".com"} {
		if validHost(h) {
			t.Errorf("%q accepted", h)
		}
	}
}
