package carddav

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The accounts of the tests: two mailboxes of one tenant.
var (
	accA = Account{Address: "a@example.com", Mailbox: store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}}
	accB = Account{Address: "b@example.com", Mailbox: store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}}
)

// fakeAuth opens accA for user "a" and accB for "b", each with the password "pw"; anything else gets 401.
type fakeAuth struct{}

func (fakeAuth) Authenticate(w http.ResponseWriter, r *http.Request) (Account, bool) {
	u, p, ok := r.BasicAuth()
	if ok && p == "pw" {
		switch u {
		case "a":
			return accA, true
		case "b":
			return accB, true
		}
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
	http.Error(w, "Log in.", http.StatusUnauthorized)
	return Account{}, false
}

type testServer struct {
	t   testing.TB
	srv *Server
	st  *Storage
	h   http.Handler
}

func newTestServer(t testing.TB, mod func(*Config)) *testServer {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := OpenStorage(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.InsecureHTTP = true
	if mod != nil {
		mod(&cfg)
	}
	srv, err := New(cfg, fakeAuth{}, st, log)
	if err != nil {
		t.Fatal(err)
	}
	return &testServer{t: t, srv: srv, st: st, h: srv.Handler()}
}

// do sends a request as user "a" (or the user in hdr "user"), with the headers in hdr ("K: V" lines).
func (ts *testServer) do(method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	ts.t.Helper()
	r := httptest.NewRequest(method, "http://dav.example.com"+path, strings.NewReader(body))
	user := "a"
	for _, h := range hdr {
		k, v, _ := strings.Cut(h, ": ")
		if k == "user" {
			user = v
			continue
		}
		r.Header.Set(k, v)
	}
	if user != "" {
		r.SetBasicAuth(user, "pw")
	}
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	return w
}

func (ts *testServer) put(path, body string, hdr ...string) *httptest.ResponseRecorder {
	ts.t.Helper()
	return ts.do(http.MethodPut, path, body, append([]string{ctCard}, hdr...)...)
}

func expect(t testing.TB, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d; body:\n%s", w.Code, status, w.Body.String())
	}
	return w.Body.String()
}

func mustContain(t testing.TB, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Fatalf("missing %q in:\n%s", p, s)
		}
	}
}

func mustNotContain(t testing.TB, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(s, p) {
			t.Fatalf("unexpected %q in:\n%s", p, s)
		}
	}
}

func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

// card4 is a version 4.0 card with uid and full name fn, with extra lines.
func card4(uid, fn string, extra ...string) string {
	s := "BEGIN:VCARD\nVERSION:4.0\nUID:" + uid + "\nFN:" + fn + "\n"
	for _, e := range extra {
		s += e + "\n"
	}
	return crlf(s + "END:VCARD\n")
}

// card3 is a version 3.0 card, as most contact clients write it.
func card3(uid, fn, n string, extra ...string) string {
	s := "BEGIN:VCARD\nVERSION:3.0\nPRODID:-//Example//Test//EN\nN:" + n + "\nFN:" + fn + "\nUID:" + uid + "\n"
	for _, e := range extra {
		s += e + "\n"
	}
	return crlf(s + "END:VCARD\n")
}

var (
	home    = HomeHref(accA.Mailbox.ID)
	defBook = home + DefaultBookName + "/"
	ctCard  = "Content-Type: text/vcard; charset=utf-8"
)

// accountDir is the account's directory in the test server's storage.
func accountDir(t testing.TB, ts *testServer, acc Account) string {
	t.Helper()
	dir, err := ts.st.accountDir(acc.Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

const propfindAll = `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>`

// query is an addressbook-query asking for the ETag and the card, with the filter's inside.
func query(filterAttrs, inner string) string {
	return `<?xml version="1.0" encoding="utf-8"?><C:addressbook-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop><C:filter` + filterAttrs + `>` + inner + `</C:filter></C:addressbook-query>`
}
