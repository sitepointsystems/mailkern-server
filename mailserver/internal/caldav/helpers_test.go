package caldav

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The accounts of the tests: four mailboxes of one tenant (a, b, d, e) and one of another tenant (c).
var (
	accA = Account{Address: "a@example.com", Mailbox: store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}}
	accB = Account{Address: "b@example.com", Mailbox: store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}}
	accC = Account{Address: "c@example.net", Mailbox: store.Mailbox{Tenant: "22222222-2222-4222-8222-222222222222", ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}}
	accD = Account{Address: "d@example.com", Mailbox: store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd"}}
	// accE, of a's tenant, also has the address e.alias@example.com (#1229).
	accE = Account{Address: "e@example.com", Aliases: []string{"e.alias@example.com"}, Mailbox: store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}}
)

// fakeAuth opens accA for user "a", accB for "b", accC for "c", accD for "d" and accE for "e", each with the password "pw";
// anything else gets 401.
type fakeAuth struct{}

func (fakeAuth) Authenticate(w http.ResponseWriter, r *http.Request) (Account, bool) {
	u, p, ok := r.BasicAuth()
	if ok && p == "pw" {
		switch u {
		case "a":
			return accA, true
		case "b":
			return accB, true
		case "c":
			return accC, true
		case "d":
			return accD, true
		case "e":
			return accE, true
		}
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
	http.Error(w, "Log in.", http.StatusUnauthorized)
	return Account{}, false
}

// fakeDir knows the five accounts, accE also by its alias; any other address at example.com or example.net is no such user, and every
// other domain is elsewhere.
type fakeDir struct{}

func (fakeDir) Lookup(addr string) (Account, Locality, error) {
	for _, a := range []Account{accA, accB, accC, accD} {
		if a.Address == addr {
			return a, Here, nil
		}
	}
	if addr == accE.Address || addr == accE.Aliases[0] {
		return Account{Address: addr, Mailbox: accE.Mailbox}, Here, nil // as mk-mail's directory: the address asked
	}
	if strings.HasSuffix(addr, "@example.com") || strings.HasSuffix(addr, "@example.net") {
		return Account{}, NoSuchUser, nil
	}
	return Account{}, Elsewhere, nil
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
	srv, err := New(cfg, fakeAuth{}, fakeDir{}, st, log)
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

// event is a VEVENT object with uid, starting at start (UTC, YYYYMMDDTHHMMSSZ) for an hour, with extra lines.
func event(uid, start, end string, extra ...string) string {
	s := "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nBEGIN:VEVENT\nUID:" + uid + "\nDTSTAMP:20261201T000000Z\nDTSTART:" + start + "\nDTEND:" + end + "\n"
	for _, e := range extra {
		s += e + "\n"
	}
	return crlf(s + "END:VEVENT\nEND:VCALENDAR\n")
}

func todo(uid, due string) string {
	return crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Test//EN\nBEGIN:VTODO\nUID:" + uid + "\nDTSTAMP:20261201T000000Z\nDUE:" + due + "\nSUMMARY:Task\nEND:VTODO\nEND:VCALENDAR\n")
}

var (
	home   = "/dav/calendars/" + accA.Mailbox.ID + "/"
	defCal = home + "calendar/"
	ctCal  = "Content-Type: text/calendar; charset=utf-8"
)

func (ts *testServer) put(path, body string, hdr ...string) *httptest.ResponseRecorder {
	ts.t.Helper()
	return ts.do(http.MethodPut, path, body, append([]string{ctCal}, hdr...)...)
}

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
