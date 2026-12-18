package carddav

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
)

func TestConfigValidate(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Ceilings.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mod := range []func(*Config){
		func(c *Config) { c.MaxResourceSize = 0 },
		func(c *Config) { c.MaxResourceSize = Ceilings.MaxResourceSize + 1 },
		func(c *Config) { c.MaxAddressBooks = -1 },
		func(c *Config) { c.MaxCards = Ceilings.MaxCards + 1 },
		func(c *Config) { c.MaxAccountBytes = Ceilings.MaxAccountBytes + 1 },
		func(c *Config) { c.MaxMultigetHrefs = 0 },
		func(c *Config) { c.MaxConcurrentRequests = 33 },
	} {
		c := DefaultConfig()
		mod(&c)
		if c.Validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := New(DefaultConfig(), nil, nil, log); err == nil {
		t.Error("New took no authenticator and no storage")
	}
	if _, err := OpenStorage("relative/path", log); err == nil {
		t.Error("OpenStorage took a relative root")
	}
}

func TestOwns(t *testing.T) {
	for p, want := range map[string]bool{
		"/.well-known/carddav": true, "/.well-known/carddav/": true, "/dav/addressbooks": true, home: true, defBook + "x.vcf": true,
		"/.well-known/caldav": false, "/dav/": false, "/dav/principals/" + accA.Mailbox.ID + "/": false, "/dav/calendars/x/": false, "/dav/addressbooksx": false,
	} {
		if Owns(p) != want {
			t.Errorf("Owns(%q) = %v", p, !want)
		}
	}
}

// caldavAuth opens the same account for the CalDAV server, as the daemon's adapter will.
type caldavAuth struct{}

func (caldavAuth) Authenticate(w http.ResponseWriter, r *http.Request) (caldav.Account, bool) {
	if u, p, ok := r.BasicAuth(); ok && u == "a" && p == "pw" {
		return caldav.Account{Address: accA.Address, Mailbox: accA.Mailbox}, true
	}
	http.Error(w, "Log in.", http.StatusUnauthorized)
	return caldav.Account{}, false
}

// TestDiscovery follows a contacts client from the well-known URL to its address book, through the principal the
// CalDAV server serves, with the two servers routed as the daemon will route them (Owns).
func TestDiscovery(t *testing.T) {
	ts := newTestServer(t, nil)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cst, err := caldav.OpenStorage(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	ccfg := caldav.DefaultConfig()
	ccfg.InsecureHTTP = true
	cal, err := caldav.New(ccfg, caldavAuth{}, nil, cst, log)
	if err != nil {
		t.Fatal(err)
	}
	cal.SetAddressBookHome(HomeHref)
	calH, cardH := cal.Handler(), ts.srv.Handler()
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Owns(r.URL.EscapedPath()) {
			cardH.ServeHTTP(w, r)
			return
		}
		calH.ServeHTTP(w, r)
	})
	do := func(method, path, body string, hdr ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://dav.example.com"+path, strings.NewReader(body))
		r.SetBasicAuth("a", "pw")
		for _, h := range hdr {
			k, v, _ := strings.Cut(h, ": ")
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	w := do(http.MethodGet, "/.well-known/carddav", "")
	expect(t, w, http.StatusMovedPermanently)
	if w.Header().Get("Location") != "/dav/" {
		t.Fatalf("Location %q", w.Header().Get("Location"))
	}
	body := expect(t, do("PROPFIND", "/dav/", `<D:propfind xmlns:D="DAV:"><D:prop><D:current-user-principal/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	principal := regexp.MustCompile(`<D:current-user-principal><D:href>([^<]+)</D:href>`).FindStringSubmatch(body)[1]
	body = expect(t, do("PROPFIND", principal, `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><C:addressbook-home-set/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, `<x:addressbook-home-set xmlns:x="urn:ietf:params:xml:ns:carddav"><D:href>`+home+`</D:href></x:addressbook-home-set>`)

	w = do(http.MethodOptions, home, "")
	expect(t, w, http.StatusOK)
	mustContain(t, w.Header().Get("DAV"), "addressbook")
	body = expect(t, do("PROPFIND", home, `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:CS="http://calendarserver.org/ns/"><D:prop><D:resourcetype/><D:displayname/><CS:getctag/><C:supported-address-data/><D:current-user-privilege-set/><D:current-user-principal/></D:prop></D:propfind>`, "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defBook+"</D:href>", "<D:collection/><C:addressbook/>", "<D:displayname>Contacts</D:displayname>",
		`<C:address-data-type content-type="text/vcard" version="3.0"/>`, "<CS:getctag>", "<D:write-content/>", "<D:href>"+principal+"</D:href>")

	// Without SetAddressBookHome, the principal says nothing of address books.
	cal2, err := caldav.New(ccfg, caldavAuth{}, nil, cst, log)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("PROPFIND", "http://dav.example.com"+principal, strings.NewReader(`<D:propfind xmlns:D="DAV:"><D:propname/></D:propfind>`))
	r.SetBasicAuth("a", "pw")
	r.Header.Set("Depth", "0")
	w = httptest.NewRecorder()
	cal2.Handler().ServeHTTP(w, r)
	mustNotContain(t, expect(t, w, http.StatusMultiStatus), "addressbook-home-set")
}

func TestAuthAndIsolation(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.do("PROPFIND", home, "", "user: ", "Depth: 0"), http.StatusUnauthorized)
	expect(t, ts.put(defBook+"c1.vcf", card4("c1@example.com", "One")), http.StatusCreated)

	// Account b sees nothing of a, by any method; the answer is the one for a URL that does not exist.
	for _, m := range []string{"PROPFIND", "GET", "PUT", "DELETE", "REPORT", "PROPPATCH", "MKCOL"} {
		for _, p := range []string{home, defBook, defBook + "c1.vcf"} {
			expect(t, ts.do(m, p, "", "user: b", "Depth: 0", ctCard), http.StatusNotFound)
		}
	}
	// b's own home has its own default address book, without a's card.
	body := expect(t, ts.do("PROPFIND", HomeHref(accB.Mailbox.ID)+DefaultBookName+"/", "", "user: b", "Depth: 1"), http.StatusMultiStatus)
	mustNotContain(t, body, "c1.vcf")

	// Without TLS and without the proxy's header, nothing is served.
	strict := newTestServer(t, func(c *Config) { c.InsecureHTTP = false })
	expect(t, strict.do("PROPFIND", home, "", "Depth: 0"), http.StatusForbidden)
	expect(t, strict.do("PROPFIND", home, "", "Depth: 0", "X-Forwarded-Proto: https"), http.StatusMultiStatus)

	for _, p := range []string{"/other", "/dav/", "/dav/addressbooks", "/dav/addressbooks/", "/dav/addressbooks/x/", defBook + "a/b", home + "%2e%2e/", defBook + "%00", home + "bad%20name/"} {
		expect(t, ts.do("PROPFIND", p, "", "Depth: 0"), http.StatusNotFound)
	}
}

func TestPutGetDelete(t *testing.T) {
	ts := newTestServer(t, nil)
	c := card3("c1@example.com", "Ann Example", "Example;Ann;;;", "EMAIL;TYPE=INTERNET:ann@example.com", "item1.TEL;TYPE=CELL:+1 555 0100")
	w := ts.put(defBook+"c1.vcf", c, "If-None-Match: *")
	expect(t, w, http.StatusCreated)
	etag := w.Header().Get("ETag")
	if !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(etag) || w.Header().Get("Location") != defBook+"c1.vcf" {
		t.Fatalf("ETag %q, Location %q", etag, w.Header().Get("Location"))
	}
	w = ts.do(http.MethodGet, defBook+"c1.vcf", "")
	if expect(t, w, http.StatusOK) != c {
		t.Fatal("GET does not return the card as it was put")
	}
	if w.Header().Get("ETag") != etag || w.Header().Get("Content-Type") != "text/vcard; charset=utf-8" {
		t.Fatalf("headers %v", w.Header())
	}
	expect(t, ts.do(http.MethodGet, defBook+"c1.vcf", "", "If-None-Match: "+etag), http.StatusNotModified)
	expect(t, ts.do(http.MethodGet, defBook+"c1.vcf", "", `If-Match: "00"`), http.StatusPreconditionFailed)
	w = ts.do(http.MethodHead, defBook+"c1.vcf", "")
	if expect(t, w, http.StatusOK) != "" || w.Header().Get("Content-Length") != strconv.Itoa(len(c)) {
		t.Fatalf("HEAD: %v", w.Header())
	}

	ctag := func() string {
		b := expect(t, ts.do("PROPFIND", defBook, `<D:propfind xmlns:D="DAV:" xmlns:CS="http://calendarserver.org/ns/"><D:prop><CS:getctag/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
		return regexp.MustCompile(`<CS:getctag>([^<]*)</CS:getctag>`).FindStringSubmatch(b)[1]
	}
	before := ctag()

	changed := card4("c1@example.com", "Ann Example-Smith", "EMAIL:ann@example.com")
	expect(t, ts.put(defBook+"c1.vcf", changed, "If-None-Match: *"), http.StatusPreconditionFailed)
	expect(t, ts.put(defBook+"c1.vcf", changed, `If-Match: "00000000000000000000000000000000"`), http.StatusPreconditionFailed)
	expect(t, ts.put(defBook+"new.vcf", changed, "If-Match: *"), http.StatusPreconditionFailed)
	w = ts.put(defBook+"c1.vcf", changed, "If-Match: "+etag)
	expect(t, w, http.StatusNoContent)
	if w.Header().Get("ETag") == etag || w.Header().Get("ETag") == "" {
		t.Fatalf("ETag after the change %q", w.Header().Get("ETag"))
	}
	if ctag() == before {
		t.Fatal("the CTag did not change")
	}
	if expect(t, ts.do(http.MethodGet, defBook+"c1.vcf", ""), http.StatusOK) != changed {
		t.Fatal("GET does not return the new card")
	}
	if n := countVCF(t, ts); n != 1 {
		t.Fatalf("%d card files, want 1", n)
	}

	body := expect(t, ts.do("PROPFIND", defBook, propfindAll, "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defBook+"c1.vcf</D:href>", "<D:getetag>", "<D:getcontentlength>"+strconv.Itoa(len(changed))+"</D:getcontentlength>", "<D:getcontenttype>text/vcard; charset=utf-8</D:getcontenttype>")

	expect(t, ts.do(http.MethodDelete, defBook+"c1.vcf", "", "If-Match: "+etag), http.StatusPreconditionFailed)
	expect(t, ts.do(http.MethodDelete, defBook+"c1.vcf", ""), http.StatusNoContent)
	expect(t, ts.do(http.MethodGet, defBook+"c1.vcf", ""), http.StatusNotFound)
	expect(t, ts.do(http.MethodDelete, defBook+"c1.vcf", ""), http.StatusNotFound)
	if n := countVCF(t, ts); n != 0 {
		t.Fatalf("%d card files, want 0", n)
	}

	// A name made from a UID with characters a path must escape, and the older content type.
	expect(t, ts.do(http.MethodPut, defBook+"a%20b@example.com%3Bx.vcf", card4("a b", "AB"), "Content-Type: text/x-vcard"), http.StatusCreated)
	body = expect(t, ts.do("PROPFIND", defBook, "", "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defBook+"a%20b@example.com%3Bx.vcf</D:href>")
}

func countVCF(t *testing.T, ts *testServer) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(accountDir(t, ts, accA), "*", "*.vcf"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func TestPutChecks(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxResourceSize = 4096; c.MaxCards = 3; c.MaxAccountBytes = 1000 })
	ok := card4("ok@example.com", "OK")
	cases := []struct {
		name, ct, body, cond string
	}{
		{"content type", "Content-Type: text/plain", ok, "<C:supported-address-data/>"},
		{"no content type", "X-None: 1", ok, "<C:supported-address-data/>"},
		{"charset", "Content-Type: text/vcard; charset=iso-8859-1", ok, "<C:supported-address-data/>"},
		{"not a vCard", ctCard, "hello", "<C:valid-address-data/>"},
		{"no FN", ctCard, crlf("BEGIN:VCARD\nVERSION:4.0\nUID:x\nEND:VCARD\n"), "<C:valid-address-data/>"},
		{"no UID", ctCard, crlf("BEGIN:VCARD\nVERSION:4.0\nFN:x\nEND:VCARD\n"), "<C:valid-address-data/>"},
		{"two cards", ctCard, ok + card4("two@example.com", "Two"), "<C:valid-address-data/>"},
		{"version 2.1", ctCard, crlf("BEGIN:VCARD\nVERSION:2.1\nN:A;B\nFN:B A\nUID:x\nEND:VCARD\n"), "<C:valid-address-data/>"},
		{"UID too long", ctCard, card4(strings.Repeat("u", MaxUIDBytes+1), "Long"), "<C:valid-address-data/>"},
		{"too large", ctCard, card4("big", "Big", "NOTE:"+strings.Repeat("x", 70)+strings.Repeat("\n "+strings.Repeat("y", 70), 60)), "<C:max-resource-size/>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts.t = t
			mustContain(t, expect(t, ts.do(http.MethodPut, defBook+"x.vcf", c.body, c.ct), http.StatusForbidden), c.cond)
		})
	}
	ts.t = t
	expect(t, ts.do(http.MethodGet, defBook+"x.vcf", ""), http.StatusNotFound)

	expect(t, ts.put(defBook+"ok.vcf", ok), http.StatusCreated)
	body := expect(t, ts.put(defBook+"other.vcf", ok), http.StatusForbidden)
	mustContain(t, body, "<C:no-uid-conflict><D:href>"+defBook+"ok.vcf</D:href></C:no-uid-conflict>")
	expect(t, ts.put(defBook+"ok.vcf", ok), http.StatusNoContent) // the same resource may be written again
	expect(t, ts.put(home+"missing/x.vcf", ok), http.StatusConflict)
	expect(t, ts.put(defBook, ok), http.StatusMethodNotAllowed)
	expect(t, ts.put(home, ok), http.StatusMethodNotAllowed)

	// The address book holds 3, its most.
	expect(t, ts.put(defBook+"t1.vcf", card4("t1", "T1")), http.StatusCreated)
	expect(t, ts.put(defBook+"t2.vcf", card4("t2", "T2")), http.StatusCreated)
	expect(t, ts.put(defBook+"t3.vcf", card4("t3", "T3")), http.StatusInsufficientStorage)
	// The account's bytes (1000).
	big := card4("t1", "T1", "NOTE:"+strings.Repeat("z", 70)+strings.Repeat("\n "+strings.Repeat("z", 70), 12))
	mustContain(t, expect(t, ts.put(defBook+"t1.vcf", big), http.StatusInsufficientStorage), "<D:quota-not-exceeded/>")
}

func TestMkcol(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxAddressBooks = 3 })
	mk := `<?xml version="1.0" encoding="utf-8"?>
<D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav">
  <D:set><D:prop>
    <D:resourcetype><D:collection/><C:addressbook/></D:resourcetype>
    <D:displayname>Work &amp; more</D:displayname>
    <C:addressbook-description>Colleagues</C:addressbook-description>
  </D:prop></D:set>
</D:mkcol>`
	w := ts.do("MKCOL", home+"work/", mk)
	expect(t, w, http.StatusCreated)
	if w.Header().Get("Location") != home+"work/" {
		t.Fatalf("Location %q", w.Header().Get("Location"))
	}
	body := expect(t, ts.do("PROPFIND", home+"work/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:displayname/><C:addressbook-description/><C:max-resource-size/><C:supported-collation-set/><D:supported-report-set/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:displayname>Work &amp; more</D:displayname>", "<C:addressbook-description>Colleagues</C:addressbook-description>",
		"<C:max-resource-size>1048576</C:max-resource-size>", "<C:supported-collation>i;unicode-casemap</C:supported-collation>", "<C:addressbook-query/>", "<C:addressbook-multiget/>")
	mustNotContain(t, body, "404 Not Found")
	expect(t, ts.put(home+"work/c.vcf", card4("c", "C")), http.StatusCreated)

	expect(t, ts.do("MKCOL", home+"work/", mk), http.StatusMethodNotAllowed)
	// A plain MKCOL, or one of another resource type, is refused: the home holds address books only.
	mustContain(t, expect(t, ts.do("MKCOL", home+"plain/", ""), http.StatusForbidden), "<D:valid-resourcetype/>")
	mustContain(t, expect(t, ts.do("MKCOL", home+"cal/", `<D:mkcol xmlns:D="DAV:"><D:set><D:prop><D:displayname>x</D:displayname></D:prop></D:set></D:mkcol>`), http.StatusForbidden), "<D:valid-resourcetype/>")
	body = expect(t, ts.do("MKCOL", home+"cal/", `<D:mkcol xmlns:D="DAV:" xmlns:K="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><D:resourcetype><D:collection/><K:calendar/></D:resourcetype></D:prop></D:set></D:mkcol>`), http.StatusForbidden)
	mustContain(t, body, "<D:mkcol-response ", "HTTP/1.1 403 Forbidden")
	// A bad value fails the request, and the other properties get 424.
	body = expect(t, ts.do("MKCOL", home+"bad/", strings.Replace(mk, "Colleagues", "a\x01b", 1)), http.StatusBadRequest)
	body = expect(t, ts.do("MKCOL", home+"bad/", strings.Replace(mk, "<D:displayname>Work &amp; more</D:displayname>", "<D:displayname><D:x/></D:displayname>", 1)), http.StatusForbidden)
	mustContain(t, body, "HTTP/1.1 409 Conflict", "HTTP/1.1 424 Failed Dependency")
	expect(t, ts.do("PROPFIND", home+"bad/", "", "Depth: 0"), http.StatusNotFound)
	expect(t, ts.do("MKCOL", home+"x/", `<D:propfind xmlns:D="DAV:"/>`), http.StatusBadRequest)

	// Three address books is the most.
	expect(t, ts.do("MKCOL", home+"third/", mk), http.StatusCreated)
	expect(t, ts.do("MKCOL", home+"fourth/", mk), http.StatusInsufficientStorage)

	// DELETE removes the address book and its files.
	dir := accountDir(t, ts, accA)
	before, _ := os.ReadDir(dir)
	expect(t, ts.do(http.MethodDelete, home+"work/", ""), http.StatusNoContent)
	after, _ := os.ReadDir(dir)
	if len(after) != len(before)-1 {
		t.Fatalf("%d entries before, %d after", len(before), len(after))
	}
	expect(t, ts.do(http.MethodGet, home+"work/c.vcf", ""), http.StatusNotFound)
	expect(t, ts.do(http.MethodDelete, home+"work/", ""), http.StatusNotFound)
	expect(t, ts.do("MKCOL", home+"work/", mk), http.StatusCreated)
	mustNotContain(t, expect(t, ts.do("PROPFIND", home+"work/", "", "Depth: 1"), http.StatusMultiStatus), "c.vcf")
}

func TestProppatch(t *testing.T) {
	ts := newTestServer(t, nil)
	patch := func(path, inner string) string {
		return expect(t, ts.do("PROPPATCH", path, `<D:propertyupdate xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav" xmlns:X="urn:example:x">`+inner+`</D:propertyupdate>`), http.StatusMultiStatus)
	}
	body := patch(defBook, `<D:set><D:prop><D:displayname>Friends</D:displayname><C:addressbook-description>Line one
line two</C:addressbook-description></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 200 OK")
	mustNotContain(t, body, "403", "424")

	// One refused property and nothing changes.
	body = patch(defBook, `<D:set><D:prop><D:displayname>Changed</D:displayname><X:custom>v</X:custom></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 403 Forbidden", "HTTP/1.1 424 Failed Dependency", `<x:custom xmlns:x="urn:example:x"/>`)
	body = patch(defBook, `<D:set><D:prop><C:supported-address-data/></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 403 Forbidden", "<D:cannot-modify-protected-property/>")
	body = expect(t, ts.do("PROPFIND", defBook, "", "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:displayname>Friends</D:displayname>")

	body = patch(defBook, `<D:remove><D:prop><D:displayname/><X:never-set/></D:prop></D:remove>`)
	mustNotContain(t, body, "403", "424")
	body = expect(t, ts.do("PROPFIND", defBook, "", "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:displayname>contacts</D:displayname>")

	mustContain(t, patch(home, `<D:set><D:prop><D:displayname>x</D:displayname></D:prop></D:set>`), "HTTP/1.1 403 Forbidden")
	expect(t, ts.put(defBook+"c.vcf", card4("c", "C")), http.StatusCreated)
	mustContain(t, patch(defBook+"c.vcf", `<D:set><D:prop><D:displayname>x</D:displayname></D:prop></D:set>`), "HTTP/1.1 403 Forbidden", "<D:href>"+defBook+"c.vcf</D:href>")
	expect(t, ts.do("PROPPATCH", defBook, `<D:propfind xmlns:D="DAV:"/>`), http.StatusBadRequest)
	expect(t, ts.do("PROPPATCH", defBook+"none.vcf", `<D:propertyupdate xmlns:D="DAV:"/>`), http.StatusNotFound)
}

func TestPropfind(t *testing.T) {
	ts := newTestServer(t, nil)
	mustContain(t, expect(t, ts.do("PROPFIND", defBook, ""), http.StatusForbidden), "<D:propfind-finite-depth/>")
	expect(t, ts.do("PROPFIND", defBook, "", "Depth: infinity"), http.StatusForbidden)
	expect(t, ts.do("PROPFIND", defBook, "", "Depth: 2"), http.StatusBadRequest)
	expect(t, ts.do("PROPFIND", defBook, "<D:propfind xmlns:D='DAV:'>", "Depth: 0"), http.StatusBadRequest)
	expect(t, ts.do("PROPFIND", defBook, `<!DOCTYPE a [<!ENTITY e "x">]><D:propfind xmlns:D="DAV:">&e;</D:propfind>`, "Depth: 0"), http.StatusBadRequest)

	body := expect(t, ts.do("PROPFIND", defBook, `<D:propfind xmlns:D="DAV:"><D:propname/></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:resourcetype/>", "<CS:getctag/>", "<C:supported-address-data/>")
	mustNotContain(t, body, "<D:getetag/>")

	body = expect(t, ts.do("PROPFIND", defBook, `<D:propfind xmlns:D="DAV:" xmlns:Z="urn:example:z"><D:prop><D:resourcetype/><Z:unknown/><D:getetag/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:collection/><C:addressbook/>", `<x:unknown xmlns:x="urn:example:z"/>`, "<D:getetag/>", "HTTP/1.1 404 Not Found")

	expect(t, ts.put(defBook+"c.vcf", card4("c", "C")), http.StatusCreated)
	body = expect(t, ts.do("PROPFIND", defBook+"c.vcf", propfindAll, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:getetag>", "<D:resourcetype></D:resourcetype>")
	expect(t, ts.do("PROPFIND", defBook+"none.vcf", "", "Depth: 0"), http.StatusNotFound)
	expect(t, ts.do("PROPFIND", home+"none/", "", "Depth: 0"), http.StatusNotFound)
	w := ts.do(http.MethodPost, defBook, "")
	expect(t, w, http.StatusMethodNotAllowed)
	if w.Header().Get("Allow") != allowBook {
		t.Fatalf("Allow %q", w.Header().Get("Allow"))
	}
}

func TestConcurrencyLimit(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxConcurrentRequests = 1 })
	if !ts.srv.take(accA.Mailbox) {
		t.Fatal("the first request was refused")
	}
	expect(t, ts.do("PROPFIND", home, "", "Depth: 0"), http.StatusTooManyRequests)
	expect(t, ts.do("PROPFIND", HomeHref(accB.Mailbox.ID), "", "Depth: 0", "user: b"), http.StatusMultiStatus)
	ts.srv.release(accA.Mailbox)
	expect(t, ts.do("PROPFIND", home, "", "Depth: 0"), http.StatusMultiStatus)
	if len(ts.srv.busy) != 0 {
		t.Fatalf("busy: %v", ts.srv.busy)
	}
}

func TestBodyLimit(t *testing.T) {
	ts := newTestServer(t, nil)
	huge := `<D:propfind xmlns:D="DAV:"><D:prop>` + strings.Repeat("<D:displayname/>", MaxXMLBytes/16) + `</D:prop></D:propfind>`
	expect(t, ts.do("PROPFIND", defBook, huge, "Depth: 0"), http.StatusRequestEntityTooLarge)
	r := httptest.NewRequest(http.MethodPut, "http://dav.example.com"+defBook+"big.vcf", strings.NewReader(strings.Repeat("x", DefaultConfig().MaxResourceSize+1)))
	r.ContentLength = -1
	r.Header.Set("Content-Type", "text/vcard")
	r.SetBasicAuth("a", "pw")
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	mustContain(t, expect(t, w, http.StatusForbidden), "<C:max-resource-size/>")
}

func TestStorageRefusesLinks(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.do("PROPFIND", defBook, "", "Depth: 0"), http.StatusMultiStatus)
	// A link put in place of the account's directory is refused, never followed.
	dir := accountDir(t, ts, accB)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(accountDir(t, ts, accA), dir); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	expect(t, ts.do("PROPFIND", HomeHref(accB.Mailbox.ID)+DefaultBookName+"/", "", "Depth: 1", "user: b"), http.StatusInternalServerError)
}

// TestIndexEntryBound checks what Storage.index relies on: a card's entry in index.json, with the longest resource
// name and UID made only of bytes JSON escapes to six, stays within 4 KiB, so no card makes the index unreadable.
func TestIndexEntryBound(t *testing.T) {
	const n = 3
	idx := &cardIndex{Version: indexVersion, Seq: ^uint64(0), Cards: map[string]*Card{}}
	for i := 0; i < n; i++ {
		name := strings.Repeat("<", 254) + strconv.Itoa(i)
		idx.Cards[name] = &Card{Blob: newBlobID(), ETag: etagOf([]byte(name)), UID: strings.Repeat("<", MaxUIDBytes),
			Version: "4.0", Size: 1 << 62, Modified: 1 << 62}
	}
	data, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > n*4096 {
		t.Fatalf("index of %d worst-case cards is %d bytes, more than 4 KiB a card", n, len(data))
	}
	// And a card with such a name and UID is stored and read back through the server.
	ts := newTestServer(t, func(c *Config) { c.MaxCards = 1 })
	name := strings.Repeat("%3C", 255)
	expect(t, ts.put(defBook+name, card4(strings.Repeat("<", MaxUIDBytes), "Escaped")), http.StatusCreated)
	expect(t, ts.do(http.MethodGet, defBook+name, ""), http.StatusOK)
}

func TestOpenStorageCleansTmp(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	root := t.TempDir()
	st, err := OpenStorage(root, log)
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(st.tmpDir(), newBlobID()+".tmp")
	gone := filepath.Join(st.tmpDir(), "gone-"+newBlobID())
	other := filepath.Join(st.tmpDir(), "keep")
	for _, f := range []string{leftover, other} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(gone, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(root, log); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]bool{leftover: false, gone: false, other: true} {
		if _, err := os.Stat(f); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", filepath.Base(f), err == nil, want)
		}
	}
}
