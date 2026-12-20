// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The lookups against a fake logo.dev on the loopback (httptest, TLS) and a fake control plane, on a clock of
// their own: nothing waits and nothing reaches logo.dev.

const (
	tenantID   = "tnt_01HZY3T5N6K8M9P0Q1R2S3T4V5"
	tenantSt   = "11111111-1111-4111-8111-111111111111"
	mailboxID  = "22222222-2222-4222-8222-222222222222"
	secretKey  = "sk_canary_secret_0123456789"
	publishKey = "pk_canary_publish_0123456789"
)

var start = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

type clock struct {
	mu    sync.Mutex
	t     time.Time
	slept []time.Duration
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
	c.slept = append(c.slept, d)
	return ctx.Err()
}
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type control struct {
	mu      sync.Mutex
	tenants []Tenant
	key     string // "" answers ErrNoKey
	keyAsks int
	reports []Report
	// byTenant are the reports by tenant id; the operator key's (#1498) are opKey, opAsks and opReports
	byTenant  map[string][]Report
	opKey     string
	opAsks    int
	opReports []Report
	afterList func()
}

func (c *control) OperatorKey(context.Context) (Key, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opAsks++
	if c.opKey == "" {
		return Key{}, ErrNoKey
	}
	return NewKey(c.opKey), nil
}

func (c *control) OperatorReport(_ context.Context, r Report) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opReports = append(c.opReports, r)
	return nil
}

func (c *control) Tenants(context.Context) ([]Tenant, error) {
	c.mu.Lock()
	list, after := append([]Tenant(nil), c.tenants...), c.afterList
	c.mu.Unlock()
	if after != nil {
		after() // something that happens once the list is answered (#1495: a removal)
	}
	return list, nil
}

func (c *control) Key(context.Context, string) (Key, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keyAsks++
	if c.key == "" {
		return Key{}, ErrNoKey
	}
	return NewKey(c.key), nil
}

func (c *control) Report(_ context.Context, tenant string, r Report) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, r)
	if c.byTenant == nil {
		c.byTenant = map[string][]Report{}
	}
	c.byTenant[tenant] = append(c.byTenant[tenant], r)
	return nil
}

func (c *control) last(t *testing.T) Report {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reports) == 0 {
		t.Fatal("no report")
	}
	return c.reports[len(c.reports)-1]
}

// logoDev is the fake: the API's account and logo calls, the downloads, and the CDN.
type logoDev struct {
	mu       sync.Mutex
	srv      *httptest.Server
	host     string
	requests []string // method path?query, as received
	auth     []string
	// account answers /v2/account: status, credits remaining and renews_at
	accountStatus int
	remaining     int
	renewsAt      string
	// logo answers /v2/brands/logo for a domain; nil is a 200 with a download
	logo func(w http.ResponseWriter, domain string)
	// asset answers a download; nil is a 16x16 PNG
	asset func(w http.ResponseWriter)
	// cdn answers the CDN; nil is a 16x16 JPEG
	cdn func(w http.ResponseWriter, domain string)
}

func newLogoDev(t *testing.T) *logoDev {
	f := &logoDev{accountStatus: 200, remaining: 500, renewsAt: "2027-01-01T00:00:00Z"}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	u, _ := url.Parse(f.srv.URL)
	f.host = u.Host
	return f
}

func (f *logoDev) client() *Client {
	pool := f.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	return NewTestClient(f.srv.URL, f.host, pool)
}

func (f *logoDev) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	logo, asset, cdn := f.logo, f.asset, f.cdn
	status, remaining, renews := f.accountStatus, f.remaining, f.renewsAt
	f.mu.Unlock()
	switch {
	case r.URL.Path == "/v2/account":
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"data":{"object":"account","plan":"community","credits":{"remaining":%d,"monthly_allowance":500,"purchased":0,"renews_at":%q,"can_buy_credits":false}},"metadata":{}}`, remaining, renews)
	case r.URL.Path == "/v2/brands/logo":
		d := r.URL.Query().Get("domain")
		if logo != nil {
			logo(w, d)
			return
		}
		w.Header().Set("Credits-Charged", "2")
		fmt.Fprintf(w, `{"data":{"object":"image","status":"ready","url":"https://%s/assets/%s","etag":"etag-%s"},"metadata":{}}`, f.host, d, d)
	case strings.HasPrefix(r.URL.Path, "/assets/"):
		if r.URL.Query().Get("format") != "png" || r.URL.Query().Get("size") != "128" {
			w.WriteHeader(400)
			return
		}
		if asset != nil {
			asset(w)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngOf(16))
	default:
		d := strings.TrimPrefix(r.URL.Path, "/")
		if cdn != nil {
			cdn(w, d)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegOf(16))
	}
}

func (f *logoDev) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *logoDev) reset() { f.mu.Lock(); f.requests = nil; f.auth = nil; f.mu.Unlock() }

// lookups are the domains asked of the API's logo call or the CDN.
func (f *logoDev) lookups() []string {
	var out []string
	for _, r := range f.sent() {
		switch {
		case strings.HasPrefix(r, "GET /v2/brands/logo?domain="):
			out = append(out, strings.TrimPrefix(r, "GET /v2/brands/logo?domain="))
		case !strings.HasPrefix(r, "GET /v2/") && !strings.HasPrefix(r, "GET /assets/"):
			p, _, _ := strings.Cut(strings.TrimPrefix(r, "GET /"), "?")
			out = append(out, p)
		}
	}
	return out
}

func pngOf(side int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func jpegOf(side int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, nil)
	return b.Bytes()
}

type harness struct {
	t     *testing.T
	st    *store.Store
	h     *store.Handle
	fake  *logoDev
	ctl   *control
	clock *clock
	r     *Runner
	log   *bytes.Buffer
	n     int
}

func newHarness(t *testing.T, source string) *harness {
	t.Helper()
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(store.Mailbox{Tenant: tenantSt, ID: mailboxID})
	if err != nil {
		t.Fatal(err)
	}
	key := secretKey
	if source == SourceCDN {
		key = publishKey
	}
	ctl := &control{key: key, tenants: []Tenant{{ID: tenantID, Store: tenantSt, Source: source, Own: []string{"tenant-example.net"}}}}
	fake := newLogoDev(t)
	r, err := NewRunner(ctl, st, nil, fake.client(), log)
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: start}
	r.Now, r.Sleep = c.Now, c.Sleep
	return &harness{t: t, st: st, h: h, fake: fake, ctl: ctl, clock: c, r: r, log: logs}
}

// deliver puts a message from addr into the folder with the role, received age ago.
func (x *harness) deliver(role, from string, age time.Duration) {
	x.t.Helper()
	folder := ""
	for _, f := range x.h.Folders() {
		if f.Role == role {
			folder = f.ID
		}
	}
	if folder == "" {
		x.t.Fatalf("no folder %s", role)
	}
	x.n++
	msg := fmt.Sprintf("From: Someone <%s>\r\nTo: user@tenant-example.net\r\nSubject: m%d\r\nMessage-ID: <m%d@example.com>\r\n\r\nHello.\r\n", from, x.n, x.n)
	if _, err := x.h.Append(folder, strings.NewReader(msg), x.clock.Now().Add(-age), 0, nil); err != nil {
		x.t.Fatal(err)
	}
}

func (x *harness) tick() { x.r.Tick(context.Background()) }

func (x *harness) hasIcon(domain string) bool {
	_, err := x.st.ReadIcon(tenantSt, domain)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		x.t.Fatal(err)
	}
	return err == nil
}

func same(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestOnlyMissingDomainsAreAsked(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.deliver("inbox", "a@news.example.com", time.Hour)
	x.deliver("inbox", "b@shop.example.org", 2*time.Hour)
	x.tick()
	// the account first (not billed), then the newest seen first, each downloaded as a PNG of 128
	sent := x.fake.sent()
	if len(sent) != 5 || sent[0] != "GET /v2/account" || !same(x.fake.lookups(), []string{"example.com", "example.org"}) ||
		sent[2] != "GET /assets/example.com?format=png&size=128" {
		t.Fatalf("%q", sent)
	}
	for _, a := range x.fake.auth {
		if a != "" && a != "Bearer "+secretKey {
			t.Fatalf("auth %q", a)
		}
	}
	if !x.hasIcon("example.com") || !x.hasIcon("example.org") {
		t.Fatal("the icons are not stored")
	}
	if r := x.ctl.last(t); r.IconsFound != 2 || r.Spent != 4 || r.KeyRefused || !r.PausedUntil.IsZero() || r.Account == nil || *r.Account.Remaining != 500 {
		t.Fatalf("%+v", r)
	}
	// the next run has nothing missing: no key is asked for and nothing is sent
	x.fake.reset()
	asks := x.ctl.keyAsks
	x.clock.add(15 * time.Minute)
	x.tick()
	if len(x.fake.sent()) != 0 || x.ctl.keyAsks != asks {
		t.Fatalf("%q %d", x.fake.sent(), x.ctl.keyAsks)
	}
	// new mail from a third domain: only that one is asked
	x.deliver("inbox", "c@example.net", 0)
	x.clock.add(15 * time.Minute)
	x.tick()
	if !same(x.fake.lookups(), []string{"example.net"}) {
		t.Fatalf("%q", x.fake.sent())
	}
	// the pace: 2 s between two requests of the tenant (30 a minute)
	for _, d := range x.clock.slept {
		if d > 2*time.Second {
			t.Fatalf("slept %v", d)
		}
	}
}

func TestNotFoundIsRememberedFor90Days(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.fake.logo = func(w http.ResponseWriter, d string) {
		w.WriteHeader(404)
		fmt.Fprint(w, `{"data":{"object":"image","status":"not_found"},"metadata":{}}`)
	}
	x.deliver("inbox", "a@unknown-brand.example", time.Hour) // .example is never sent
	x.deliver("inbox", "a@unknownbrand.com", time.Hour)
	x.tick()
	if !same(x.fake.lookups(), []string{"unknownbrand.com"}) || x.ctl.last(t).WithoutLogo != 1 || x.ctl.last(t).Spent != 0 {
		t.Fatalf("%q %+v", x.fake.sent(), x.ctl.last(t))
	}
	for _, d := range []time.Duration{24 * time.Hour, 88 * 24 * time.Hour} {
		x.fake.reset()
		x.deliver("inbox", "b@unknownbrand.com", 0) // still getting mail from it
		x.clock.add(d)
		x.tick()
		if len(x.fake.lookups()) != 0 {
			t.Fatalf("asked again after %v: %q", d, x.fake.sent())
		}
	}
	x.fake.reset()
	x.deliver("inbox", "b@unknownbrand.com", 0)
	x.clock.add(2 * 24 * time.Hour) // past 90 days
	x.tick()
	if !same(x.fake.lookups(), []string{"unknownbrand.com"}) {
		t.Fatalf("not asked again after 90 days: %q", x.fake.sent())
	}
}

func TestCreditsUsedUpStopTheTenant(t *testing.T) {
	x := newHarness(t, SourceAPI)
	calls := 0
	x.fake.logo = func(w http.ResponseWriter, d string) {
		calls++
		if calls > 1 {
			w.WriteHeader(402)
			fmt.Fprint(w, `{"error":{"code":"insufficient_credits","message":"no credits"}}`)
			return
		}
		fmt.Fprintf(w, `{"data":{"status":"ready","url":"https://%s/assets/%s","etag":"e"},"metadata":{}}`, x.fake.host, d)
	}
	for i := range 5 {
		x.deliver("inbox", fmt.Sprintf("a@brand%d.com", i), time.Duration(i)*time.Hour)
	}
	x.tick()
	r := x.ctl.last(t)
	if len(x.fake.lookups()) != 2 || r.PausedReason != PauseCredits || !r.PausedUntil.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%q %+v", x.fake.sent(), r)
	}
	// the control plane lists it paused: nothing more is sent until then
	x.ctl.tenants[0].PausedUntil, x.ctl.tenants[0].PausedReason = r.PausedUntil, r.PausedReason
	x.fake.reset()
	x.clock.add(time.Hour)
	x.tick()
	if len(x.fake.sent()) != 0 {
		t.Fatalf("%q", x.fake.sent())
	}
	// the account says too few credits: no lookup is sent at all
	x.ctl.tenants[0].PausedUntil = time.Time{}
	x.fake.remaining = 1
	x.tick()
	if !same(x.fake.sent(), []string{"GET /v2/account"}) || x.ctl.last(t).PausedReason != PauseCredits {
		t.Fatalf("%q %+v", x.fake.sent(), x.ctl.last(t))
	}
}

func TestTheMonthlyCapStopsIt(t *testing.T) {
	x := newHarness(t, SourceAPI)
	limit := 400
	x.ctl.tenants[0].Cap, x.ctl.tenants[0].Spent = &limit, 396
	for i := range 5 {
		x.deliver("inbox", fmt.Sprintf("a@brand%d.com", i), time.Duration(i)*time.Hour)
	}
	x.tick()
	r := x.ctl.last(t)
	if len(x.fake.lookups()) != 2 || r.Spent != 4 || r.PausedReason != PauseCap || !r.PausedUntil.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%q %+v", x.fake.sent(), r)
	}
	// with the cap spent, nothing is sent, not even the account
	x.fake.reset()
	x.ctl.tenants[0].Spent = 400
	x.tick()
	if len(x.fake.sent()) != 0 || x.ctl.last(t).PausedReason != PauseCap {
		t.Fatalf("%q", x.fake.sent())
	}
}

func TestRateLimitWaitsTheReset(t *testing.T) {
	x := newHarness(t, SourceAPI)
	calls := 0
	x.fake.logo = func(w http.ResponseWriter, d string) {
		calls++
		if calls == 1 {
			w.Header().Set("RateLimit-Remaining", "0")
			w.Header().Set("RateLimit-Reset", "42")
			w.WriteHeader(429)
			return
		}
		fmt.Fprintf(w, `{"data":{"status":"ready","url":"https://%s/assets/%s","etag":"e"},"metadata":{}}`, x.fake.host, d)
	}
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.tick()
	waited := false
	for _, d := range x.clock.slept {
		waited = waited || d == 42*time.Second
	}
	if !waited || !same(x.fake.lookups(), []string{"brand.com", "brand.com"}) || !x.hasIcon("brand.com") || !x.ctl.last(t).PausedUntil.IsZero() {
		t.Fatalf("%v %q", x.clock.slept, x.fake.sent())
	}
	// a reset longer than a minute pauses the tenant instead, at most an hour
	x.fake.logo = func(w http.ResponseWriter, d string) {
		w.Header().Set("RateLimit-Remaining", "0")
		w.Header().Set("RateLimit-Reset", "86400")
		w.WriteHeader(429)
	}
	x.deliver("inbox", "a@other.com", 0)
	x.tick()
	r := x.ctl.last(t)
	if r.PausedReason != PauseRate || r.PausedUntil.Sub(x.clock.Now()) > time.Hour || r.PausedUntil.Sub(x.clock.Now()) < 59*time.Minute {
		t.Fatalf("%+v at %v", r, x.clock.Now())
	}
}

func TestStillIndexingIsRetriedAndNotRemembered(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.fake.logo = func(w http.ResponseWriter, d string) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(202)
		fmt.Fprint(w, `{"data":{"object":"image","status":"not_indexed"},"metadata":{}}`)
	}
	x.deliver("inbox", "a@newbrand.com", time.Hour)
	x.tick()
	asked := len(x.fake.lookups())
	if asked < 5 || asked > 12 || x.ctl.last(t).WithoutLogo != 0 || x.ctl.last(t).Spent != 0 {
		t.Fatalf("%d %q %+v", asked, x.fake.sent(), x.ctl.last(t))
	}
	// asked again at the next run, and then found
	x.fake.logo = nil
	x.fake.reset()
	x.clock.add(15 * time.Minute)
	x.tick()
	if !same(x.fake.lookups(), []string{"newbrand.com"}) || !x.hasIcon("newbrand.com") {
		t.Fatalf("%q", x.fake.sent())
	}
}

func TestARefusedKeyIsReported(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.fake.accountStatus = 401
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.tick()
	if r := x.ctl.last(t); !r.KeyRefused || len(x.fake.lookups()) != 0 {
		t.Fatalf("%+v %q", r, x.fake.sent())
	}
	// a 403 on a lookup does the same
	x.fake.accountStatus = 200
	x.fake.logo = func(w http.ResponseWriter, _ string) { w.WriteHeader(403) }
	x.tick()
	if r := x.ctl.last(t); !r.KeyRefused || len(x.fake.lookups()) != 1 {
		t.Fatalf("%+v %q", r, x.fake.sent())
	}
	if strings.Contains(x.log.String(), secretKey) {
		t.Fatal("the key is in the log")
	}
}

func TestNoKeyOrNotListedSendsNothing(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.ctl.key = "" // the switch turned off, or the key removed, since the list
	x.tick()
	x.ctl.tenants = nil // not listed: off, no key, or a refused key
	x.tick()
	if len(x.fake.sent()) != 0 {
		t.Fatalf("%q", x.fake.sent())
	}
}

func TestADownloadIsOnlyTakenFromTheCDNAsAPNG(t *testing.T) {
	for name, c := range map[string]struct {
		url   string
		asset func(w http.ResponseWriter)
	}{
		"another host": {url: "https://example.com/assets/x"},
		"plain http":   {url: "http://HOST/assets/x"},
		"a user part":  {url: "https://user@HOST/assets/x"},
		"not an asset": {url: "https://HOST/other/x"},
		"too large": {asset: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(append(pngOf(16), make([]byte, MaxDownload)...))
		}},
		"not a PNG": {asset: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("<svg onload=alert(1)>"))
		}},
		"an SVG": {asset: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = w.Write(pngOf(16))
		}},
		"too many pixels": {asset: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngOf(MaxPixels + 1))
		}},
		"a redirect": {asset: func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://example.com/x.png")
			w.WriteHeader(302)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newHarness(t, SourceAPI)
			if c.url != "" {
				x.fake.logo = func(w http.ResponseWriter, d string) {
					fmt.Fprintf(w, `{"data":{"status":"ready","url":%q,"etag":"e"},"metadata":{}}`, strings.ReplaceAll(c.url, "HOST", x.fake.host))
				}
			}
			x.fake.asset = c.asset
			x.deliver("inbox", "a@brand.com", time.Hour)
			x.tick()
			if x.hasIcon("brand.com") || x.ctl.last(t).IconsFound != 0 {
				t.Fatalf("stored: %q", x.fake.sent())
			}
			for _, s := range x.fake.sent() {
				if strings.Contains(s, "example.com") {
					t.Fatalf("followed: %q", x.fake.sent())
				}
			}
		})
	}
}

func TestJunkQuarantineAndOwnDomainsAreNeverSent(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.deliver("junk", "a@spammy.com", time.Hour)
	x.deliver("sent", "me@elsewhere.com", time.Hour)
	x.deliver("inbox", "colleague@tenant-example.net", time.Hour)
	x.deliver("inbox", "colleague@mail.tenant-example.net", time.Hour)
	x.deliver("inbox", "a@old.com", 91*24*time.Hour) // older than 90 days
	held := "From: a@held.com\r\nSubject: x\r\n\r\nx\r\n"
	if _, err := x.st.Quarantine(store.Mailbox{Tenant: tenantSt, ID: mailboxID}, "0123456789abcdef0123456789abcdef", nil, strings.NewReader(held)); err != nil {
		t.Fatal(err)
	}
	x.deliver("inbox", "a@wanted.com", time.Hour)
	x.tick()
	if !same(x.fake.lookups(), []string{"wanted.com"}) {
		t.Fatalf("%q", x.fake.sent())
	}
}

// #1492: the tenant's own "never look up" list, in both sources, from mail and from the contacts, as the domain and
// the one it is registered under; taken off the list, a domain is asked at the next run.
func TestTheNeverLookUpListIsNeverSent(t *testing.T) {
	for _, source := range []string{SourceAPI, SourceCDN} {
		t.Run(source, func(t *testing.T) {
			x := newHarness(t, source)
			x.ctl.tenants[0].Never = []string{"partner.com", "mail.supplier.co.uk", "Bank.Example.ORG."}
			x.r.SetContacts(contacts{mailboxID: {"friend@partner.com", "buddy@friendly.com"}})
			x.deliver("inbox", "a@news.partner.com", time.Hour)
			x.deliver("inbox", "a@supplier.co.uk", time.Hour)
			x.deliver("inbox", "a@bank.example.org", time.Hour)
			x.deliver("inbox", "a@wanted.com", 2*time.Hour)
			x.tick()
			if !same(x.fake.lookups(), []string{"wanted.com", "friendly.com"}) {
				t.Fatalf("%q", x.fake.sent())
			}
			// later runs, and after the 90 and 30 days that ask a domain again: still never sent
			for _, d := range []time.Duration{15 * time.Minute, 91 * 24 * time.Hour} {
				x.fake.reset()
				x.clock.add(d)
				x.deliver("inbox", "b@partner.com", 0)
				x.tick()
				for _, l := range x.fake.lookups() {
					if l == "partner.com" || l == "supplier.co.uk" || l == "example.org" {
						t.Fatalf("after %v: %q", d, x.fake.sent())
					}
				}
			}
			// taken off the list: asked at the next run, without new mail from it
			x.fake.reset()
			x.ctl.tenants[0].Never = []string{"mail.supplier.co.uk", "bank.example.org"}
			x.clock.add(15 * time.Minute)
			x.tick()
			if !same(x.fake.lookups(), []string{"partner.com"}) {
				t.Fatalf("%q", x.fake.sent())
			}
		})
	}
}

func TestTheRegistrableDomainIsAsked(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.deliver("inbox", "a@mail.shop.example.co.uk", time.Hour)
	x.deliver("inbox", "a@news.example.com", 2*time.Hour)
	x.deliver("inbox", "a@example.com", 3*time.Hour)
	x.deliver("inbox", "a@[192.0.2.1]", 3*time.Hour)
	x.deliver("inbox", "a@printer.local", 3*time.Hour)
	x.tick()
	if !same(x.fake.lookups(), []string{"example.co.uk", "example.com"}) {
		t.Fatalf("%q", x.fake.sent())
	}
}

type contacts map[string][]string

func (c contacts) Emails(mb store.Mailbox) ([]string, error) { return c[mb.ID], nil }

func TestContactsDomainsAreAskedAfterMail(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.r.SetContacts(contacts{mailboxID: {"friend@partner.com", "me@tenant-example.net", "not an address"}})
	x.deliver("inbox", "a@brand.com", 30*24*time.Hour)
	x.tick()
	if !same(x.fake.lookups(), []string{"brand.com", "partner.com"}) {
		t.Fatalf("%q", x.fake.sent())
	}
}

func TestFailuresBackOff(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.fake.accountStatus = 503
	x.deliver("inbox", "a@brand.com", time.Hour)
	var waits []time.Duration
	for range 5 {
		x.tick()
		r := x.ctl.last(t)
		if r.PausedReason != PauseBackoff {
			t.Fatalf("%+v", r)
		}
		waits = append(waits, r.PausedUntil.Sub(x.clock.Now()))
		x.clock.add(r.PausedUntil.Sub(x.clock.Now()))
	}
	if fmt.Sprint(waits) != "[1h0m0s 2h0m0s 4h0m0s 6h0m0s 6h0m0s]" || len(x.fake.lookups()) != 0 {
		t.Fatalf("%v %q", waits, x.fake.sent())
	}
}

func TestFoundIconsAreRefreshedAfterAYearByEtag(t *testing.T) {
	x := newHarness(t, SourceAPI)
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.tick()
	x.fake.reset()
	x.clock.add(366 * 24 * time.Hour)
	x.deliver("inbox", "a@brand.com", 0)
	x.tick()
	// the same etag: asked, not downloaded again
	sent := x.fake.sent()
	if !same(x.fake.lookups(), []string{"brand.com"}) || strings.Contains(strings.Join(sent, " "), "/assets/") || !x.hasIcon("brand.com") {
		t.Fatalf("%q", sent)
	}
}

// The CDN test mode (the owner's order of 2026-12-18).

func TestCDNTheURLIsBuiltExactly(t *testing.T) {
	x := newHarness(t, SourceCDN)
	x.deliver("inbox", "a@mail.brand.com", time.Hour)
	x.tick()
	sent := x.fake.sent()
	want := "GET /brand.com?format=jpg&fallback=monogram&redirect=follow&token=" + publishKey
	if !same(sent, []string{want}) {
		t.Fatalf("%q", sent)
	}
	if x.fake.auth[0] != "" {
		t.Fatal("an Authorization header on the CDN")
	}
	// stored as a PNG, the JPEG converted
	data, err := x.st.ReadIcon(tenantSt, "brand.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		t.Fatalf("not a PNG: %v", err)
	}
	if r := x.ctl.last(t); r.Spent != 1 || r.IconsFound != 1 || r.Account != nil {
		t.Fatalf("%+v", r)
	}
	if got := x.fake.client().CDNURL("brand.com", NewKey(publishKey)); got != "https://"+x.fake.host+"/brand.com?format=jpg&fallback=monogram&redirect=follow&token="+publishKey {
		t.Fatal(got)
	}
	if NewClient().CDNURL("brand.com", NewKey("pk_x")) != "https://img.logo.dev/brand.com?format=jpg&fallback=monogram&redirect=follow&token=pk_x" {
		t.Fatal("the CDN's host is not img.logo.dev")
	}
}

func TestCDNFetchesOnceIn30Days(t *testing.T) {
	x := newHarness(t, SourceCDN)
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.tick()
	for _, d := range []time.Duration{time.Hour, 28 * 24 * time.Hour} {
		x.fake.reset()
		x.clock.add(d)
		x.deliver("inbox", "a@brand.com", 0)
		x.tick()
		if len(x.fake.sent()) != 0 {
			t.Fatalf("fetched again after %v", d)
		}
	}
	x.fake.reset()
	x.clock.add(2 * 24 * time.Hour)
	x.deliver("inbox", "a@brand.com", 0)
	x.tick()
	if !same(x.fake.lookups(), []string{"brand.com"}) {
		t.Fatalf("%q", x.fake.sent())
	}
}

func TestCDNLimitsTheAnswer(t *testing.T) {
	for name, cdn := range map[string]func(w http.ResponseWriter, d string){
		"a PNG": func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngOf(16))
		},
		"another type": func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(jpegOf(16))
		},
		"too large": func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(append(jpegOf(16), make([]byte, MaxDownload)...))
		},
		"not a JPEG": func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("<html>"))
		},
		"a redirect": func(w http.ResponseWriter, _ string) {
			w.Header().Set("Location", "https://example.com/")
			w.WriteHeader(302)
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newHarness(t, SourceCDN)
			x.fake.cdn = cdn
			x.deliver("inbox", "a@brand.com", time.Hour)
			x.tick()
			if x.hasIcon("brand.com") || len(x.fake.sent()) != 1 {
				t.Fatalf("%q", x.fake.sent())
			}
		})
	}
}

func TestCDNRefusedKeyAndRateLimit(t *testing.T) {
	x := newHarness(t, SourceCDN)
	x.fake.cdn = func(w http.ResponseWriter, _ string) { w.WriteHeader(401) }
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.deliver("inbox", "a@other.com", 2*time.Hour)
	x.tick()
	if r := x.ctl.last(t); !r.KeyRefused || len(x.fake.sent()) != 1 || r.Spent != 1 {
		t.Fatalf("%+v %q", r, x.fake.sent())
	}
	x = newHarness(t, SourceCDN)
	calls := 0
	x.fake.cdn = func(w http.ResponseWriter, _ string) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "20")
			w.WriteHeader(429)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpegOf(16))
	}
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.tick()
	if !x.hasIcon("brand.com") || len(x.fake.sent()) != 2 || x.ctl.last(t).Spent != 2 {
		t.Fatalf("%q %+v", x.fake.sent(), x.ctl.last(t))
	}
}

func TestCDNCapCountsRequests(t *testing.T) {
	x := newHarness(t, SourceCDN)
	limit := 5000
	x.ctl.tenants[0].Cap, x.ctl.tenants[0].Spent = &limit, 4998
	for i := range 4 {
		x.deliver("inbox", fmt.Sprintf("a@brand%d.com", i), time.Duration(i)*time.Hour)
	}
	x.tick()
	if r := x.ctl.last(t); len(x.fake.sent()) != 2 || r.Spent != 2 || r.PausedReason != PauseCap {
		t.Fatalf("%q %+v", x.fake.sent(), r)
	}
}

func TestTheKeyIsNeverLoggedOrInAnError(t *testing.T) {
	x := newHarness(t, SourceCDN)
	x.deliver("inbox", "a@brand.com", time.Hour)
	x.fake.srv.Close() // logo.dev cannot be reached: the HTTP client's error names the URL, with the key
	x.tick()
	if r := x.ctl.last(t); r.PausedReason != PauseBackoff {
		t.Fatalf("%+v", r)
	}
	res := x.fake.client().CDN(context.Background(), NewKey(publishKey), "brand.com")
	if res.Outcome != Failed || strings.Contains(fmt.Sprintf("%+v", res), publishKey) || strings.Contains(x.log.String(), publishKey) {
		t.Fatalf("%+v\n%s", res, x.log.String())
	}
}

func TestPlainRefusesAnythingButAHostName(t *testing.T) {
	for _, bad := range []string{
		"", "com", "example.com/path", "example.com?q=1", "example.com#x", "user@example.com", "user:pw@example.com",
		"example.com:443", "https://example.com", "127.0.0.1", "[::1]", "::1", "192.0.2.1", "printer.local", "host.internal",
		"1.0.0.127.in-addr.arpa", "-bad.com", "bad-.com", "a..com", "ex ample.com", "exämple.com", strings.Repeat("a", 64) + ".com",
		strings.Repeat("abcdefghi.", 26) + "com", "localhost", "example.test", "x.onion",
	} {
		if d, ok := Plain(bad); ok {
			t.Errorf("%q is taken as %q", bad, d)
		}
	}
	for in, want := range map[string]string{
		"Example.COM.": "example.com", "xn--bcher-kva.example": "", "xn--bcher-kva.de": "xn--bcher-kva.de", "a-b.example.org": "a-b.example.org",
	} {
		d, ok := Plain(in)
		if want == "" && ok || want != "" && d != want {
			t.Errorf("%q: %q %v", in, d, ok)
		}
	}
	for in, want := range map[string]string{
		"mail.example.com": "example.com", "www.example.co.uk": "example.co.uk", "a.b.example.com.au": "example.com.au",
		"example.co.jp": "example.co.jp", "shop.example.de": "example.de", "co.uk": "",
	} {
		got, ok := Lookup(in)
		if want == "" && ok || want != "" && got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}
