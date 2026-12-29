package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const token = "mailkern-test-service-token-0123456789abcdef"

var (
	storeOne = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	ctx      = context.Background()
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fake is the control plane: answers by path, a switch to be down, and counts of calls.
type fake struct {
	t      *testing.T
	mu     sync.Mutex
	down   bool
	calls  map[string]int
	bodies []string // the auth bodies received
	srv    *httptest.Server
	now    time.Time
}

func newFake(t *testing.T) (*fake, *Client) {
	f := &fake{t: t, calls: map[string]int{}, now: time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)}
	mailbox, domain, auth := fixture(t, "mailbox.json"), fixture(t, "domain.json"), fixture(t, "auth-ok.json")
	unknown, notLocal, unauth := fixture(t, "unknown-recipient.json"), fixture(t, "not-local.json"), fixture(t, "unauthenticated.json")
	dkimKeys, keyAuth := fixture(t, "dkim-keys.json"), fixture(t, "auth-key.json")
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls[r.Method+" "+r.URL.Path]++
		down := f.down
		f.mu.Unlock()
		if down {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, "<html>bad gateway</html>")
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"unauthenticated"}`)
			return
		}
		answer := func(status int, body []byte) {
			ct := "application/json"
			if status >= 400 {
				ct = "application/problem+json"
			}
			w.Header().Set("Content-Type", ct)
			w.WriteHeader(status)
			w.Write(body)
		}
		switch {
		case r.URL.Path == "/internal/v1/recipients/one@mail.example.com":
			answer(200, mailbox)
		case r.URL.Path == "/internal/v1/recipients/suspended@mail.example.com":
			answer(200, []byte(strings.Replace(strings.Replace(string(mailbox), "one@", "suspended@", 1), `"accepts_mail": true`, `"accepts_mail": false`, 1)))
		case r.URL.Path == "/internal/v1/recipients/caught@mail.example.com": // the domain's catch-all took it (#1704)
			answer(200, []byte(strings.Replace(strings.Replace(string(mailbox), `"address": "one@`, `"address": "caught@`, 1), `"via": "mailbox"`, `"via": "catch_all"`, 1)))
		case strings.HasPrefix(r.URL.Path, "/internal/v1/recipients/") && strings.HasSuffix(r.URL.Path, "@mail.example.com"):
			answer(404, unknown)
		case strings.HasPrefix(r.URL.Path, "/internal/v1/recipients/"):
			answer(404, notLocal)
		case r.URL.Path == "/internal/v1/domains/mail.example.com":
			answer(200, domain)
		case strings.HasPrefix(r.URL.Path, "/internal/v1/domains/"):
			answer(404, notLocal)
		case r.URL.Path == "/internal/v1/dkim-keys/mail.example.com":
			answer(200, dkimKeys)
		case strings.HasPrefix(r.URL.Path, "/internal/v1/dkim-keys/"):
			answer(404, notLocal)
		case r.URL.Path == "/internal/v1/auth" && r.Method == http.MethodPost:
			var req map[string]string
			raw, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.bodies = append(f.bodies, string(raw))
			f.mu.Unlock()
			json.Unmarshal(raw, &req)
			switch {
			case req["password"] == "mailkern-test-key" && req["protocol"] == "smtp":
				answer(200, keyAuth)
			case req["password"] == "mailkern-test-key-no-scope" && req["protocol"] == "smtp":
				answer(403, []byte(`{"type":"x","title":"Forbidden","status":403,"code":"missing_scope"}`))
			case req["username"] == "one@mail.example.com" && req["password"] == "mailkern-right-password" && req["protocol"] == "imap":
				answer(200, auth)
			case req["username"] == "one@mail.example.com" && req["password"] == "mailkern-right-password":
				answer(403, []byte(`{"type":"x","title":"Forbidden","status":403,"code":"protocol_not_allowed"}`))
			default:
				answer(401, unauth)
			}
		default:
			answer(404, []byte(`{"type":"x","title":"x","status":404,"code":"not_found"}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	c, err := New(Config{BaseURL: f.srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	return f, c
}

func (f *fake) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fake) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *fake) setDown(down bool) {
	f.mu.Lock()
	f.down = down
	f.mu.Unlock()
}

func TestNewRefusesBadSettings(t *testing.T) {
	for _, base := range []string{"", "web:8081", "ftp://web:8081", "http://", "http://web:8081/internal", "http://user:pw@web:8081", "http://web:8081?x=1"} {
		if _, err := New(Config{BaseURL: base, Token: token}); err == nil {
			t.Fatalf("%q accepted", base)
		}
	}
	for _, tok := range []string{"", "short", strings.Repeat("a", 31), strings.Repeat("a", 20) + " " + strings.Repeat("b", 20)} {
		_, err := New(Config{BaseURL: "http://web:8081", Token: tok})
		if err == nil {
			t.Fatalf("token %q accepted", tok)
		}
		if tok != "" && strings.Contains(err.Error(), tok) {
			t.Fatal("the error shows the token")
		}
	}
	if _, err := New(Config{BaseURL: "http://web:8081/", Token: token}); err != nil {
		t.Fatal(err)
	}
}

func TestRecipientAndItsCache(t *testing.T) {
	f, c := newFake(t)
	m, err := c.Recipient(ctx, "One@Mail.Example.com")
	if err != nil {
		t.Fatal(err)
	}
	want := Mailbox{Address: "one@mail.example.com", TenantID: "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA", MailboxID: "mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB", Store: storeOne,
		Quota: store.Quota{Bytes: 5000000}, Protocols: []string{"imap", "smtp"}, AcceptsMail: true}
	if m.Address != want.Address || m.Store != want.Store || !reflect.DeepEqual(m.Quota, want.Quota) || !m.Allows("smtp") || m.Allows("pop3") || !m.AcceptsMail || m.TenantID != want.TenantID || m.MailboxID != want.MailboxID {
		t.Fatalf("%+v", m)
	}
	const path = "GET /internal/v1/recipients/one@mail.example.com"
	c.Recipient(ctx, "one@mail.example.com")
	if f.count(path) != 1 {
		t.Fatal("not cached")
	}
	f.advance(61 * time.Second)
	c.Recipient(ctx, "one@mail.example.com")
	if f.count(path) != 2 {
		t.Fatal("cached past 60 s")
	}

	// unknown and not local, cached for 30 s
	if _, err := c.Recipient(ctx, "nobody@mail.example.com"); !errors.Is(err, ErrUnknownRecipient) {
		t.Fatal(err)
	}
	if _, err := c.Recipient(ctx, "one@other.example.org"); !errors.Is(err, ErrNotLocal) {
		t.Fatal(err)
	}
	c.Recipient(ctx, "nobody@mail.example.com")
	f.advance(31 * time.Second)
	c.Recipient(ctx, "nobody@mail.example.com")
	if n := f.count("GET /internal/v1/recipients/nobody@mail.example.com"); n != 2 {
		t.Fatalf("%d calls for an unknown address", n)
	}

	// the control plane down: a mailbox seen in the last hour still resolves, an unknown address waits
	f.setDown(true)
	f.advance(10 * time.Minute)
	if m, err := c.Recipient(ctx, "one@mail.example.com"); err != nil || m.Store != storeOne {
		t.Fatalf("stale answer: %v", err)
	}
	if _, err := c.Recipient(ctx, "nobody@mail.example.com"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an unknown address while down: %v", err)
	}
	if _, err := c.Recipient(ctx, "never@mail.example.com"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a new address while down: %v", err)
	}
	f.advance(60 * time.Minute)
	if _, err := c.Recipient(ctx, "one@mail.example.com"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale past an hour: %v", err)
	}
	f.setDown(false)
	if _, err := c.Recipient(ctx, "one@mail.example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestDomain(t *testing.T) {
	f, c := newFake(t)
	d, err := c.Domain(ctx, "MAIL.example.com")
	if err != nil || d.Name != "mail.example.com" || d.TenantStoreID != storeOne.Tenant || !d.AcceptsMail || d.MailDomainID != "mdm_01KBQ8ZJ1K3T6S9D8VV4X2M5Q9" {
		t.Fatalf("%+v %v", d, err)
	}
	c.Domain(ctx, "mail.example.com")
	f.advance(4 * time.Minute)
	c.Domain(ctx, "mail.example.com")
	if f.count("GET /internal/v1/domains/mail.example.com") != 1 {
		t.Fatal("not cached for 5 minutes")
	}
	if _, err := c.Domain(ctx, "other.example.org"); !errors.Is(err, ErrNotLocal) {
		t.Fatal(err)
	}
	f.setDown(true)
	f.advance(2 * time.Minute)
	if _, err := c.Domain(ctx, "mail.example.com"); err != nil {
		t.Fatal("no stale answer while down")
	}
}

func TestAuth(t *testing.T) {
	f, c := newFake(t)
	m, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", "192.0.2.7")
	if err != nil || m.Store != storeOne {
		t.Fatalf("%+v %v", m, err)
	}
	if !strings.Contains(f.bodies[0], `"remote_ip":"192.0.2.7"`) {
		t.Fatal(f.bodies[0])
	}
	// cached for 5 minutes, by an HMAC: no key holds the password or the address
	c.Auth(ctx, "ONE@mail.example.com", "mailkern-right-password", "imap", "")
	if f.count("POST /internal/v1/auth") != 1 {
		t.Fatal("not cached")
	}
	for k := range c.auth.m {
		if strings.Contains(k, "mailkern") || strings.Contains(k, "one@") || len(k) != 64 {
			t.Fatalf("cache key %q", k)
		}
	}
	// another password, another protocol: asked, never served from the cache
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-wrong-password", "imap", ""); !errors.Is(err, ErrBadLogin) {
		t.Fatal(err)
	}
	var refused *Refused
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "pop3", ""); !errors.As(err, &refused) || refused.Code != "protocol_not_allowed" {
		t.Fatal(err)
	}
	if _, err := c.Auth(ctx, "nobody@mail.example.com", "mailkern-right-password", "imap", ""); !errors.Is(err, ErrBadLogin) {
		t.Fatal(err)
	}
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "nntp", ""); err == nil {
		t.Fatal("an unknown protocol was asked")
	}
	if _, err := c.Auth(ctx, "one@mail.example.com", "", "imap", ""); !errors.Is(err, ErrBadLogin) {
		t.Fatal("an empty password was asked")
	}
	calls := f.count("POST /internal/v1/auth")
	if calls != 4 {
		t.Fatalf("%d calls", calls)
	}

	// down: a login that was right within the hour still works, a wrong one is never let in
	f.setDown(true)
	f.advance(30 * time.Minute)
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); err != nil {
		t.Fatalf("stale login: %v", err)
	}
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-wrong-password", "imap", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a wrong password while down: %v", err)
	}
	f.advance(31 * time.Minute)
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale past an hour: %v", err)
	}
}

// AppPasswordAuth (#2268) asks for an app password only, and a login that Auth cached with the same password is not
// taken for one, nor the other way round.
func TestAppPasswordAuthHasItsOwnCache(t *testing.T) {
	f, c := newFake(t)
	for _, step := range []struct {
		auth  func(context.Context, string, string, string, string) (Mailbox, error)
		calls int
	}{{c.Auth, 1}, {c.AppPasswordAuth, 2}, {c.Auth, 2}, {c.AppPasswordAuth, 2}} {
		if _, err := step.auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); err != nil {
			t.Fatal(err)
		}
		if got := f.count("POST /internal/v1/auth"); got != step.calls {
			t.Fatalf("%d calls, want %d", got, step.calls)
		}
	}
	if strings.Contains(f.bodies[0], "app_password_only") || !strings.Contains(f.bodies[1], `"app_password_only":true`) {
		t.Fatalf("%q", f.bodies)
	}
}

// A right login that is refused later (a password changed) drops its cache entry.
func TestARefusedLoginDropsItsCacheEntry(t *testing.T) {
	f, c := newFake(t)
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); err != nil {
		t.Fatal(err)
	}
	if c.auth.len() != 1 {
		t.Fatal("not cached")
	}
	// the password changes on the control plane: the fake now refuses everything
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(401)
		w.Write(fixture(t, "unauthenticated.json"))
	})
	f.advance(6 * time.Minute)
	if _, err := c.Auth(ctx, "one@mail.example.com", "mailkern-right-password", "imap", ""); !errors.Is(err, ErrBadLogin) {
		t.Fatal(err)
	}
	if c.auth.len() != 0 {
		t.Fatal("the refused login stayed in the cache")
	}
}

func TestCallsCarryTheTokenAndFollowNoRedirect(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer target.Close()
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Recipient(ctx, "one@mail.example.com"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+token || hits.Load() != 0 {
		t.Fatalf("auth %q, redirect followed %d times", gotAuth, hits.Load())
	}
}

func TestAnswersOutsideTheContractAreUnavailable(t *testing.T) {
	mailbox := string(fixture(t, "mailbox.json"))
	for name, c := range map[string]struct {
		ct   string
		body string
	}{
		"another address": {"application/json", strings.Replace(mailbox, "one@", "two@", 1)},
		"an extra field":  {"application/json", strings.Replace(mailbox, `"state"`, `"extra": 1, "state"`, 1)},
		"a bad store id":  {"application/json", strings.Replace(mailbox, "aaaaaaaa-aaaa", "../../../etc", 1)},
		"a huge quota":    {"application/json", strings.Replace(mailbox, "5000000", "9999999999999999", 1)},
		"not json":        {"text/html", "<html></html>"},
		"too large":       {"application/json", `{"address":"` + strings.Repeat("a", MaxAnswerBytes) + `"}`},
		"two objects":     {"application/json", mailbox + mailbox},
		"no accepts_mail": {"application/json", strings.Replace(mailbox, `,
  "accepts_mail": true`, "", 1)},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", c.ct)
			io.WriteString(w, c.body)
		}))
		cl, _ := New(Config{BaseURL: srv.URL, Token: token})
		if _, err := cl.Recipient(ctx, "one@mail.example.com"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", name, err)
		}
		srv.Close()
	}
}

func TestTheTimeBudgetHolds(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	c, _ := New(Config{BaseURL: srv.URL, Token: token, Timeout: 200 * time.Millisecond})
	start := time.Now()
	if _, err := c.Recipient(ctx, "one@mail.example.com"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the call outlived its budget")
	}
}

func TestDirectory(t *testing.T) {
	f, c := newFake(t)
	d := NewDirectory(c)
	for _, tc := range []struct {
		p    smtpd.Path
		want smtpd.RecipientVerdict
	}{
		{smtpd.Path{Local: "One", Domain: "mail.example.com"}, smtpd.RecipientAccept},
		{smtpd.Path{Local: "suspended", Domain: "mail.example.com"}, smtpd.RecipientTempFail},
		{smtpd.Path{Local: "nobody", Domain: "mail.example.com"}, smtpd.RecipientUnknown},
		{smtpd.Path{Local: "one", Domain: "other.example.org"}, smtpd.RecipientNotLocal},
		{smtpd.Path{Local: "one", Domain: "[192.0.2.1]", Literal: true}, smtpd.RecipientNotLocal},
		{smtpd.Path{Local: "Postmaster", Postmaster: true}, smtpd.RecipientTempFail},
	} {
		if got := d.Lookup(ctx, tc.p); got != tc.want {
			t.Fatalf("%v: %v, want %v", tc.p, got, tc.want)
		}
	}
	if mb, ok := d.Resolve("one@mail.example.com"); !ok || mb != storeOne {
		t.Fatal("not resolved")
	}
	// #1705: the same answer says whether the domain's catch-all took the recipient
	if mb, caught, ok, err := d.ResolveCatchAll("caught@mail.example.com"); err != nil || !ok || !caught || mb != storeOne || d.MailboxAddress("caught@mail.example.com") != "one@mail.example.com" {
		t.Fatal("not resolved through the catch-all")
	}
	if mb, caught, ok, err := d.ResolveCatchAll("one@mail.example.com"); err != nil || !ok || caught || mb != storeOne {
		t.Fatal("the mailbox's own address counts as caught")
	}
	// #1773: an address the control plane does not know, another domain's and a suspended tenant's are answers, no error
	for _, address := range []string{"nobody@mail.example.com", "one@other.example.org", "suspended@mail.example.com"} {
		if _, _, ok, err := d.ResolveCatchAll(address); ok || err != nil {
			t.Fatalf("%s: %v %v", address, ok, err)
		}
	}
	if mb, ok := d.Resolve("suspended@mail.example.com"); ok || mb != (store.Mailbox{}) {
		t.Fatal("a suspended tenant's mailbox resolved")
	}
	// #1776: a suspended tenant's mailbox is named, an unknown address has none
	if mb, _, _, _ := d.ResolveCatchAll("suspended@mail.example.com"); mb != storeOne {
		t.Fatalf("suspended: %+v", mb)
	}
	if mb, _, _, _ := d.ResolveCatchAll("nobody@mail.example.com"); mb != (store.Mailbox{}) {
		t.Fatalf("unknown: %+v", mb)
	}
	if q := d.Quota(storeOne); q.Bytes != 5000000 {
		t.Fatalf("quota %+v", q)
	}
	// the tenant's spam policy, from the same answer (M1.11 part 2); none for an address that is not a mailbox
	if th, ok := d.SpamPolicy(ctx, smtpd.Path{Local: "one", Domain: "mail.example.com"}); !ok || th != (spam.Thresholds{Tag: 40, Quarantine: spam.Off, Reject: 200}) {
		t.Fatalf("%+v %v", th, ok)
	}
	for _, p := range []smtpd.Path{{Local: "nobody", Domain: "mail.example.com"}, {Local: "Postmaster", Postmaster: true}, {Local: "one", Domain: "[192.0.2.1]", Literal: true}} {
		if _, ok := d.SpamPolicy(ctx, p); ok {
			t.Fatalf("%v has a policy", p)
		}
	}
	// the control plane down for a new address: 451, never 550
	f.setDown(true)
	if got := d.Lookup(ctx, smtpd.Path{Local: "new", Domain: "mail.example.com"}); got != smtpd.RecipientTempFail {
		t.Fatal(got)
	}
	if _, ok := d.Resolve("new@mail.example.com"); ok {
		t.Fatal("resolved while down")
	}
	// #1773: no answer is an error, told apart from an unknown address
	if _, _, ok, err := d.ResolveCatchAll("new@mail.example.com"); ok || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("while down: %v %v", ok, err)
	}
}

// #1553: while the control plane is down, a domain it said is ours in the last hour stays 451 (RecipientTempFail);
// any other domain is RecipientUnreachable, which a mailbox's submission with the outbound spool takes as outside.
func TestDirectoryUnreachableDomains(t *testing.T) {
	f, c := newFake(t)
	d := NewDirectory(c)
	// mail.example.com is seen as ours through an unknown recipient (the domain is local), other.example.org is not
	if got := d.Lookup(ctx, smtpd.Path{Local: "nobody", Domain: "mail.example.com"}); got != smtpd.RecipientUnknown {
		t.Fatal(got)
	}
	if got := d.Lookup(ctx, smtpd.Path{Local: "one", Domain: "other.example.org"}); got != smtpd.RecipientNotLocal {
		t.Fatal(got)
	}
	f.setDown(true)
	f.advance(negativeFresh) // the cached "not local" answer for one@other.example.org is no longer fresh
	for _, tc := range []struct {
		p    smtpd.Path
		want smtpd.RecipientVerdict
	}{
		{smtpd.Path{Local: "new", Domain: "Mail.Example.com"}, smtpd.RecipientTempFail},
		{smtpd.Path{Local: "one", Domain: "other.example.org"}, smtpd.RecipientUnreachable},
		{smtpd.Path{Local: "one", Domain: "never.example.net"}, smtpd.RecipientUnreachable},
		{smtpd.Path{Local: "Postmaster", Postmaster: true}, smtpd.RecipientTempFail},
	} {
		if got := d.Lookup(ctx, tc.p); got != tc.want {
			t.Fatalf("%v: %v, want %v", tc.p, got, tc.want)
		}
	}
	// an hour later the domain is no longer known as ours: unreachable too
	f.advance(staleMax)
	if got := d.Lookup(ctx, smtpd.Path{Local: "new", Domain: "mail.example.com"}); got != smtpd.RecipientUnreachable {
		t.Fatal(got)
	}
	// a mailbox's answer and a domain's answer mark the domain as well
	f.setDown(false)
	c.Recipient(ctx, "one@mail.example.com")
	f.setDown(true)
	f.advance(recipientFresh)
	if !c.SeenLocal("MAIL.example.com") {
		t.Fatal("a mailbox's answer did not mark its domain")
	}
	if c.SeenLocal("other.example.org") || c.SeenLocal("") {
		t.Fatal("a domain that is not ours counts as seen")
	}
}

func TestSeenDomainsCap(t *testing.T) {
	var s seenDomains
	at := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	for i := 0; i < MaxEntries; i++ {
		s.mark("d"+strconv.Itoa(i)+".example", at)
	}
	s.mark("new.example", at.Add(time.Minute))
	if !s.seen("new.example", at.Add(time.Minute)) || len(s.at) != 1 {
		t.Fatalf("a full map was not emptied for the new domain: %d", len(s.at))
	}
	s.mark("again.example", at.Add(time.Minute))
	s.forget("again.example")
	if s.seen("again.example", at.Add(time.Minute)) {
		t.Fatal("forgotten domain still seen")
	}
}

func TestCacheCap(t *testing.T) {
	c := newCache[int](3)
	at := time.Date(2026, 12, 5, 20, 0, 0, 0, time.UTC)
	for i, k := range []string{"a", "b", "c"} {
		c.put(k, entry[int]{val: i, at: at.Add(time.Duration(i) * time.Second)})
	}
	c.put("d", entry[int]{val: 3, at: at.Add(time.Minute)})
	if _, ok := c.get("a"); ok || c.len() != 3 {
		t.Fatal("the oldest was not pushed out")
	}
	// entries past the stale limit go first, all of them
	c.put("e", entry[int]{val: 4, at: at.Add(2 * time.Hour)})
	if c.len() != 1 {
		t.Fatalf("%d entries", c.len())
	}
}

func TestTheExampleAnswersDecode(t *testing.T) {
	for _, name := range []string{"mailbox.json", "auth-ok.json"} {
		if _, err := DecodeMailbox(fixture(t, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := DecodeDomain(fixture(t, "domain.json")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"unknown-recipient.json", "not-local.json", "unauthenticated.json"} {
		if _, err := problemCode(fixture(t, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// #1695: the mailbox's own address and how the answer was found. Absent, as from a control plane before it: the
// address and mailbox. A malformed address or a via outside the list is a bad answer (451), never trusted; catch_all is
// read already, before the control plane sends it.
func TestTheMailboxAddressAndViaDecode(t *testing.T) {
	m, err := DecodeMailbox(fixture(t, "mailbox.json"))
	if err != nil || m.MailboxAddress != "one@mail.example.com" || m.Via != ViaMailbox {
		t.Fatalf("%q %q %v", m.MailboxAddress, m.Via, err)
	}
	base := string(fixture(t, "mailbox.json"))
	fields := `,
  "mailbox_address": "one@mail.example.com",
  "via": "mailbox"`
	if !strings.Contains(base, fields) {
		t.Fatal("the fixture has no mailbox_address and via")
	}
	if m, err := DecodeMailbox([]byte(strings.Replace(base, fields, "", 1))); err != nil || m.MailboxAddress != "one@mail.example.com" || m.Via != ViaMailbox {
		t.Fatalf("without the fields: %q %q %v", m.MailboxAddress, m.Via, err)
	}
	// an alias's answer: the asked address, and the mailbox's own
	alias := strings.Replace(strings.Replace(base, `"address": "one@mail.example.com"`, `"address": "hello@mail.example.com"`, 1), `"via": "mailbox"`, `"via": "alias"`, 1)
	if m, err := DecodeMailbox([]byte(alias)); err != nil || m.Address != "hello@mail.example.com" || m.MailboxAddress != "one@mail.example.com" || m.Via != ViaAlias {
		t.Fatalf("alias: %+v %v", m, err)
	}
	catchAll := strings.Replace(base, `"via": "mailbox"`, `"via": "catch_all"`, 1)
	if m, err := DecodeMailbox([]byte(catchAll)); err != nil || m.Via != ViaCatchAll {
		t.Fatalf("catch_all: %q %v", m.Via, err)
	}
	for _, bad := range []string{
		`"mailbox_address": "One@mail.example.com"`,
		`"mailbox_address": "one"`,
		`"mailbox_address": "@mail.example.com"`,
		`"mailbox_address": "one@"`,
		`"mailbox_address": "one@a@mail.example.com"`,
		`"mailbox_address": "one @mail.example.com"`,
		`"mailbox_address": "one@mail.example.com\r\nX-Evil: 1"`,
		`"mailbox_address": ""`,
		`"mailbox_address": 1`,
		`"mailbox_address": "` + strings.Repeat("a", 250) + `@example.com"`,
	} {
		data := strings.Replace(base, `"mailbox_address": "one@mail.example.com"`, bad, 1)
		if _, err := DecodeMailbox([]byte(data)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	for _, bad := range []string{`"via": "forward"`, `"via": ""`, `"via": "Mailbox"`, `"via": 1`} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, `"via": "mailbox"`, bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

// The outside address a mailbox forwards to (#1754): absent for none, its local part as saved, and a malformed one makes
// the whole answer a bad one (451), so nothing is ever sent to it.
func TestTheForwardAddressDecodes(t *testing.T) {
	base := string(fixture(t, "mailbox.json"))
	if m, err := DecodeMailbox([]byte(base)); err != nil || m.ForwardTo != "" {
		t.Fatalf("without the field: %q %v", m.ForwardTo, err)
	}
	with := func(value string) []byte {
		return []byte(strings.Replace(base, `"via": "mailbox"`, `"via": "mailbox", "forward_to": `+value, 1))
	}
	if m, err := DecodeMailbox(with(`"Ticket+7@in.example.com"`)); err != nil || m.ForwardTo != "Ticket+7@in.example.com" {
		t.Fatalf("%q %v", m.ForwardTo, err)
	}
	for _, bad := range []string{
		`""`, `"in.example.com"`, `"@in.example.com"`, `"a@"`, `"a@b@in.example.com"`, `"a@IN.example.com"`,
		`"a b@in.example.com"`, `"a@in.example.com\r\nRCPT TO:<b@example.com>"`, `7`, `["a@in.example.com"]`,
		`"` + strings.Repeat("a", 250) + `@example.com"`,
	} {
		if _, err := DecodeMailbox(with(bad)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

// Where a mailbox forwards its mail, for the delivery (#1755): its own address first, then its aliases; nowhere for an
// address only the catch-all takes, and not known while the control plane has never answered about it.
func TestForwardOf(t *testing.T) {
	f, c := newFake(t)
	d := NewDirectory(c)
	if to, own, ok := d.ForwardOf("One@mail.example.com"); !ok || to != "" || strings.Join(own, " ") != "one@mail.example.com hello@mail.example.com sales@shop.example" {
		t.Fatalf("%q %q %v", to, own, ok)
	}
	if to, own, ok := d.ForwardOf("caught@mail.example.com"); !ok || to != "" || own != nil {
		t.Fatalf("%q %q %v", to, own, ok)
	}
	// the mailbox's addresses for the calendar (#2509), also for an address only the catch-all takes
	for _, rcpt := range []string{"One@mail.example.com", "caught@mail.example.com"} {
		if own, ok := d.OwnAddresses(rcpt); !ok || strings.Join(own, " ") != "one@mail.example.com hello@mail.example.com sales@shop.example" {
			t.Fatalf("%s: %q %v", rcpt, own, ok)
		}
	}
	f.setDown(true)
	if _, _, ok := d.ForwardOf("new@mail.example.com"); ok {
		t.Fatal("known while the control plane is down")
	}
	if _, ok := d.OwnAddresses("new@mail.example.com"); ok {
		t.Fatal("addresses known while the control plane is down")
	}
}

// The tenant's spam policy in the recipients answer (M1.11 part 2): tenths of a point, null for off, all three
// required, rising; absent from an older control plane gives the defaults.
func TestTheSpamPolicyDecodes(t *testing.T) {
	m, err := DecodeMailbox(fixture(t, "mailbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (spam.Thresholds{Tag: 40, Quarantine: spam.Off, Reject: 200}); m.Spam != want {
		t.Fatalf("%+v", m.Spam)
	}
	base := string(fixture(t, "mailbox.json"))
	at := strings.Index(base, `,
  "spam_policy"`)
	if at < 0 {
		t.Fatal("the fixture has no spam_policy")
	}
	without := base[:at] + "\n}\n"
	if m, err := DecodeMailbox([]byte(without)); err != nil || m.Spam != spam.DefaultThresholds {
		t.Fatalf("%+v %v", m.Spam, err)
	}
	for _, bad := range []string{
		`{"tag": 40, "quarantine": null}`,
		`{"tag": 40, "quarantine": null, "reject": 200, "subject": 1}`,
		`{"tag": -1, "quarantine": null, "reject": 200}`,
		`{"tag": 0, "quarantine": null, "reject": 200}`,
		`{"tag": 40, "quarantine": null, "reject": 10000}`,
		`{"tag": 40, "quarantine": 30, "reject": 200}`,
		`{"tag": 40, "quarantine": 40, "reject": 200}`,
		`{"tag": "40", "quarantine": null, "reject": 200}`,
		`{"tag": 4.5, "quarantine": null, "reject": 200}`,
		`null`,
	} {
		data := strings.Replace(base, `{"tag": 40, "quarantine": null, "reject": 200}`, bad, 1)
		m, err := DecodeMailbox([]byte(data))
		if bad == `null` {
			// JSON null reads as absent: the defaults, as from an older control plane
			if err != nil || m.Spam != spam.DefaultThresholds {
				t.Fatalf("null: %+v %v", m.Spam, err)
			}
			continue
		}
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

// The tenant's quarantine cap in the recipients answer (#1549): 1 MiB to 1 TiB; absent from an older control plane
// is no cap; the backstop is 1.5 times it.
func TestTheQuarantineCapDecodes(t *testing.T) {
	m, err := DecodeMailbox(fixture(t, "mailbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m.QuarantineCapBytes != 1<<30 || m.QuarantineBackstop() != 3<<29 {
		t.Fatalf("%d %d", m.QuarantineCapBytes, m.QuarantineBackstop())
	}
	base := string(fixture(t, "mailbox.json"))
	field := `,
  "quarantine_cap_bytes": 1073741824`
	if !strings.Contains(base, field) {
		t.Fatal("the fixture has no quarantine_cap_bytes")
	}
	if m, err := DecodeMailbox([]byte(strings.Replace(base, field, "", 1))); err != nil || m.QuarantineCapBytes != 0 || m.QuarantineBackstop() != 0 {
		t.Fatalf("without the field: %d %v", m.QuarantineCapBytes, err)
	}
	for _, bad := range []string{"0", "1048575", "1099511627777", `"1073741824"`, "1.5"} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, "1073741824", bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

// #1553: the mailbox's own hourly send limit, for the outbound spool's local cap; absent (an older control plane) is
// 0, none known, and a value out of range makes the answer unusable.
func TestTheSendLimitHourDecodes(t *testing.T) {
	base := string(fixture(t, "mailbox.json"))
	field := `,
  "send_limit_hour": 500`
	if !strings.Contains(base, field) {
		t.Fatal("the fixture has no send_limit_hour")
	}
	if m, err := DecodeMailbox([]byte(base)); err != nil || m.SendLimitHour != 500 {
		t.Fatalf("%d %v", m.SendLimitHour, err)
	}
	if m, err := DecodeMailbox([]byte(strings.Replace(base, field, "", 1))); err != nil || m.SendLimitHour != 0 {
		t.Fatalf("without the field: %d %v", m.SendLimitHour, err)
	}
	for _, bad := range []string{"0", "10001", `"500"`, "1.5", "-1"} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, `"send_limit_hour": 500`, `"send_limit_hour": `+bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

// #1550: the tenant's storage cap in the recipients answer; absent (an older control plane) or 0 is no cap, and a
// value out of range makes the answer unusable.
func TestTheTenantStorageCapDecodes(t *testing.T) {
	base := string(fixture(t, "mailbox.json"))
	field := `"tenant_storage": {"bytes": 0, "messages": 0}`
	if !strings.Contains(base, field) {
		t.Fatal("the fixture has no tenant_storage")
	}
	m, err := DecodeMailbox([]byte(strings.Replace(base, field, `"tenant_storage": {"bytes": 52428800, "messages": 1000}`, 1)))
	if err != nil || m.TenantStorage.Bytes != 50<<20 || m.TenantStorage.Messages != 1000 {
		t.Fatalf("%+v %v", m.TenantStorage, err)
	}
	absent := strings.Replace(base, ",\n  "+field, "", 1)
	if absent == base {
		t.Fatal("tenant_storage is not the fixture's last field")
	}
	for name, doc := range map[string]string{"zero": base, "absent": absent, "null": strings.Replace(base, field, `"tenant_storage": null`, 1)} {
		if m, err := DecodeMailbox([]byte(doc)); err != nil || m.TenantStorage.Bytes != 0 || m.TenantStorage.Messages != 0 {
			t.Fatalf("%s: %+v %v", name, m.TenantStorage, err)
		}
	}
	for _, bad := range []string{`{"bytes": -1, "messages": 0}`, `{"bytes": 1125899906842625, "messages": 0}`, `{"bytes": 0, "messages": 1000000001}`, `{"bytes": "1", "messages": 0}`} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, field, `"tenant_storage": `+bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
}

// The allow and block lists in the recipients answer (M1.11 part 3): both levels with both lists, each entry an
// address or a domain in lower case, at most spam.MaxListEntries in all; absent from an older control plane: none.
func TestTheSenderRulesDecode(t *testing.T) {
	m, err := DecodeMailbox(fixture(t, "mailbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Lists.Mailbox.Allow[0] != "friend@news.example" || m.Lists.Tenant.Block[0] != "spam.example" || len(m.Lists.Mailbox.Block) != 0 {
		t.Fatalf("%+v", m.Lists)
	}
	base := string(fixture(t, "mailbox.json"))
	rules := `{"mailbox": {"allow": ["friend@news.example"], "block": []}, "tenant": {"allow": [], "block": ["spam.example"]}}`
	if !strings.Contains(base, rules) {
		t.Fatal("the fixture's sender_rules changed")
	}
	if m, err := DecodeMailbox([]byte(strings.Replace(base, rules, "null", 1))); err != nil || !m.Lists.Empty() {
		t.Fatalf("null: %+v %v", m.Lists, err)
	}
	many := make([]string, spam.MaxListEntries+1)
	for i := range many {
		many[i] = `"d` + strconv.Itoa(i) + `.example"`
	}
	for _, bad := range []string{
		`{"mailbox": {"allow": [], "block": []}}`,
		`{"mailbox": {"allow": []}, "tenant": {"allow": [], "block": []}}`,
		`{"mailbox": {"allow": [], "block": []}, "tenant": {"allow": [], "block": []}, "domain": {}}`,
		`{"mailbox": {"allow": ["Friend@news.example"], "block": []}, "tenant": {"allow": [], "block": []}}`,
		`{"mailbox": {"allow": ["news"], "block": []}, "tenant": {"allow": [], "block": []}}`,
		`{"mailbox": {"allow": ["a.example"], "block": ["a.example"]}, "tenant": {"allow": [], "block": []}}`,
		`{"mailbox": {"allow": [1], "block": []}, "tenant": {"allow": [], "block": []}}`,
		`{"mailbox": {"allow": [` + strings.Join(many, ",") + `], "block": []}, "tenant": {"allow": [], "block": []}}`,
	} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, rules, bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%.80s: %v", bad, err)
		}
	}
}

// The tenant's subject tag in the answer (#1555): null or absent is none; one mk-mail could not put in a Subject
// makes the answer unusable.
func TestTheSubjectTagDecodes(t *testing.T) {
	base := string(fixture(t, "mailbox.json"))
	const field = `"subject_tag": "[SPAM]",`
	if !strings.Contains(base, field) {
		t.Fatal("the fixture's subject_tag changed")
	}
	if m, err := DecodeMailbox([]byte(base)); err != nil || m.SubjectTag != "[SPAM]" {
		t.Fatalf("%q %v", m.SubjectTag, err)
	}
	for _, none := range []string{`"subject_tag": null,`, ``} {
		if m, err := DecodeMailbox([]byte(strings.Replace(base, field, none, 1))); err != nil || m.SubjectTag != "" {
			t.Fatalf("%q: %q %v", none, m.SubjectTag, err)
		}
	}
	for _, bad := range []string{`""`, `" [SPAM]"`, `"[SPAM] "`, `"` + strings.Repeat("x", 33) + `"`, `"[SP\nAM]"`, `"[SPÄM]"`, `5`, `["[SPAM]"]`} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, field, `"subject_tag": `+bad+`,`, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	for tag, ok := range map[string]bool{"[SPAM]": true, "x": true, strings.Repeat("x", 32): true, "a b": true, "": false, " a": false, "a\t": false} {
		if spam.ValidSubjectTag(tag) != ok {
			t.Errorf("%q", tag)
		}
	}
}

// The mailbox's aliases in the answer (M5.2b): at most MaxAliases distinct lower-case addresses; absent or null from
// an older control plane: none.
func TestTheAliasesDecode(t *testing.T) {
	m, err := DecodeMailbox(fixture(t, "mailbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.Aliases, []string{"hello@mail.example.com", "sales@shop.example"}) {
		t.Fatalf("%v", m.Aliases)
	}
	base := string(fixture(t, "mailbox.json"))
	aliases := `["hello@mail.example.com", "sales@shop.example"]`
	at := strings.Index(base, `,
  "aliases"`)
	if at < 0 || !strings.Contains(base, aliases) {
		t.Fatal("the fixture's aliases changed")
	}
	if m, err := DecodeMailbox([]byte(base[:at] + "\n}\n")); err != nil || m.Aliases != nil {
		t.Fatalf("absent: %v %v", m.Aliases, err)
	}
	if m, err := DecodeMailbox([]byte(strings.Replace(base, aliases, "null", 1))); err != nil || len(m.Aliases) != 0 {
		t.Fatalf("null: %v %v", m.Aliases, err)
	}
	many := make([]string, MaxAliases+1)
	for i := range many {
		many[i] = `"a` + strconv.Itoa(i) + `@mail.example.com"`
	}
	for _, bad := range []string{
		`["Hello@mail.example.com"]`,
		`["hello"]`,
		`["@mail.example.com"]`,
		`["hello@"]`,
		`["a@b@c.example"]`,
		`["hello@mail.example.com", "hello@mail.example.com"]`,
		`["hello\u0000@mail.example.com"]`,
		`[1]`,
		`"hello@mail.example.com"`,
		`[` + strings.Join(many, ",") + `]`,
	} {
		if _, err := DecodeMailbox([]byte(strings.Replace(base, aliases, bad, 1))); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%.80s: %v", bad, err)
		}
	}
}

// FuzzDecodeMailbox feeds answers: never a panic, and what decodes is within the contract.
func FuzzDecodeMailbox(f *testing.F) {
	f.Add(fixture(f, "mailbox.json"))
	f.Add(fixture(f, "auth-ok.json"))
	f.Add([]byte(`{"address":"a@b"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := DecodeMailbox(data)
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("an error that is not ErrUnavailable: %v", err)
			}
			return
		}
		if !m.Store.Valid() || m.Quota.Bytes < 0 || m.Quota.Bytes > maxQuotaBytes || m.Quota.Messages < 0 || m.Quota.Messages > maxQuotaMessages ||
			!strings.Contains(m.Address, "@") || len(m.Address) > maxAddress || m.Spam.Validate() != nil || spam.CheckLists(m.Lists) != nil ||
			checkAliases(m.Aliases) != nil || !validSent(m.VirusSent) || m.VirusSent.Scan && m.Virus.Action == "" ||
			m.TenantStorage.Bytes < 0 || m.TenantStorage.Bytes > maxStorageCapBytes || m.TenantStorage.Messages < 0 || m.TenantStorage.Messages > maxStorageCapMessages {
			t.Fatalf("%+v", m)
		}
		for _, p := range m.Protocols {
			if known, _ := knownProtocol(p); !known {
				t.Fatalf("protocol %q", p)
			}
		}
	})
}

// M2.8: an API key with smtp:send logs in on submission. Its answer is never cached, right or refused, so a key
// deleted in the API stops at the next login, and while the control plane is down a key gets "try again later".
func TestSubmissionAuthWithAnApiKey(t *testing.T) {
	f, c := newFake(t)
	m, k, err := c.SubmissionAuth(ctx, "apikey", "mailkern-test-key", "192.0.2.7")
	if err != nil || k == nil || m.Address != "" {
		t.Fatalf("%+v %+v %v", m, k, err)
	}
	if k.KeyID != "key_01KC0Q3W5Z9N7RB4XAV2D6HJTM" || k.TenantID != "tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN" || k.AnyDomain ||
		strings.Join(k.Domains, ",") != "mail.example.com,news.example.com" {
		t.Fatalf("%+v", k)
	}
	if !strings.Contains(f.bodies[0], `"protocol":"smtp"`) {
		t.Fatal(f.bodies[0])
	}
	if _, _, err := c.SubmissionAuth(ctx, "apikey", "mailkern-test-key", ""); err != nil {
		t.Fatal(err)
	}
	if f.count("POST /internal/v1/auth") != 2 || c.auth.len() != 0 {
		t.Fatalf("a key's login was cached: %d calls, %d entries", f.count("POST /internal/v1/auth"), c.auth.len())
	}
	var refused *Refused
	if _, _, err := c.SubmissionAuth(ctx, "apikey", "mailkern-test-key-no-scope", ""); !errors.As(err, &refused) || refused.Code != "missing_scope" {
		t.Fatal(err)
	}
	// a mailbox's answer goes the mailbox's way: this one may not use smtp
	if m, k, err := c.SubmissionAuth(ctx, "one@mail.example.com", "mailkern-right-password", ""); !errors.As(err, &refused) || k != nil || m.Address != "" {
		t.Fatalf("%+v %+v %v", m, k, err)
	}
	// the other protocols never take a key's answer
	if _, err := c.Auth(ctx, "apikey", "mailkern-test-key", "smtp", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Auth took a key's answer: %v", err)
	}
	f.setDown(true)
	if _, _, err := c.SubmissionAuth(ctx, "apikey", "mailkern-test-key", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a key while down: %v", err)
	}
}

func TestDecodeKeyLogin(t *testing.T) {
	k, err := DecodeKeyLogin([]byte(`{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":null}`))
	if err != nil || !k.AnyDomain || k.Domains != nil {
		t.Fatalf("%+v %v", k, err)
	}
	k, err = DecodeKeyLogin([]byte(`{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":[]}`))
	if err != nil || k.AnyDomain || len(k.Domains) != 0 {
		t.Fatalf("a key with no live domain: %+v %v", k, err)
	}
	for name, bad := range map[string]string{
		"no domains":       `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN"}`,
		"a bad key id":     `{"api_key_id":"key_1","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":null}`,
		"a bad tenant":     `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"mbx_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":null}`,
		"an upper case":    `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":["Mail.example.com"]}`,
		"an address":       `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":["a@mail.example.com"]}`,
		"an empty domain":  `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":[""]}`,
		"a domain object":  `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":{}}`,
		"an unknown field": `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":null,"scopes":[]}`,
		"too many":         `{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":["a.example"` + strings.Repeat(`,"a.example"`, MaxKeyDomains) + `]}`,
	} {
		if _, err := DecodeKeyLogin([]byte(bad)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := DecodeKeyLogin(fixture(t, "auth-key.json")); err != nil {
		t.Fatal(err)
	}
}

// FuzzDecodeKeyLogin feeds key login answers: a decoded one always has valid ids and plain lower-case domains.
func FuzzDecodeKeyLogin(f *testing.F) {
	f.Add(fixture(f, "auth-key.json"))
	f.Add([]byte(`{"api_key_id":"key_01KC0Q3W5Z9N7RB4XAV2D6HJTM","tenant_id":"tnt_01KC0Q3W5Z9N7RB4XAV2D6HJTN","domains":null}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		k, err := DecodeKeyLogin(data)
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("an error that is not ErrUnavailable: %v", err)
			}
			return
		}
		if !validID(k.KeyID, "key") || !validID(k.TenantID, "tnt") || k.AnyDomain && k.Domains != nil || len(k.Domains) > MaxKeyDomains || !validSent(k.VirusSent) {
			t.Fatalf("%+v", k)
		}
		for _, d := range k.Domains {
			if d == "" || d != strings.ToLower(d) || strings.Contains(d, "@") || !printable(d) {
				t.Fatalf("domain %q", d)
			}
		}
	})
}

// FuzzDecodeDomain feeds domain answers.
func FuzzDecodeDomain(f *testing.F) {
	f.Add(fixture(f, "domain.json"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := DecodeDomain(data)
		if err != nil {
			return
		}
		if !store.ValidStoreID(d.TenantStoreID) || d.Name == "" || strings.Contains(d.Name, "@") {
			t.Fatalf("%+v", d)
		}
	})
}
