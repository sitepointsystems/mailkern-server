package quarantine

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	tenantID  = "11111111-1111-4111-8111-111111111111"
	mailboxID = "22222222-2222-4222-8222-222222222222"
	blobID    = "0123456789abcdef0123456789abcdef"
)

// testToken is made at run time, as every test secret is.
var testToken = strings.Repeat("t0", 20)

func body(tenant, mailbox, blob string) string {
	b, _ := json.Marshal(Request{Tenant: tenant, Mailbox: mailbox, Blob: blob})
	return string(b)
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func call(t *testing.T, h http.Handler, method, path, auth, payload string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestReleaseAndDelete(t *testing.T) {
	st := newStore(t)
	mb := store.Mailbox{Tenant: tenantID, ID: mailboxID}
	if _, err := st.Quarantine(mb, blobID, nil, strings.NewReader("Subject: held\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	h := Handler(st, testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	bearer := "Bearer " + testToken
	path := "/internal/v1/quarantine/"

	code, out := call(t, h, http.MethodPost, path+"release", bearer, body(tenantID, mailboxID, blobID))
	if code != http.StatusOK || out["uid"] != float64(1) || out["folder"] == "" {
		t.Fatalf("%d %v", code, out)
	}
	if held, _ := st.Quarantined(mb, blobID); held {
		t.Fatal("still held")
	}
	// a repeat answers the same copy
	if code, again := call(t, h, http.MethodPost, path+"release", bearer, body(tenantID, mailboxID, blobID)); code != http.StatusOK || again["uid"] != out["uid"] {
		t.Fatalf("%d %v", code, again)
	}
	other := "0123456789abcdef0123456789abcde0"
	if code, out := call(t, h, http.MethodPost, path+"release", bearer, body(tenantID, mailboxID, other)); code != http.StatusNotFound || out["error"] != "not_held" {
		t.Fatalf("%d %v", code, out)
	}
	if _, err := st.Quarantine(mb, other, nil, strings.NewReader("x\r\n")); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, h, http.MethodPost, path+"delete", bearer, body(tenantID, mailboxID, other)); code != http.StatusOK || out["deleted"] != true {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := call(t, h, http.MethodPost, path+"delete", bearer, body(tenantID, mailboxID, other)); code != http.StatusOK || out["deleted"] != false {
		t.Fatalf("%d %v", code, out)
	}
}

func TestTheGuard(t *testing.T) {
	h := Handler(newStore(t), testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ok := body(tenantID, mailboxID, blobID)
	path := "/internal/v1/quarantine/release"
	for _, auth := range []string{"", "Bearer", "Bearer " + testToken + "x", "Basic " + testToken, "bearer " + testToken} {
		if code, _ := call(t, h, http.MethodPost, path, auth, ok); code != http.StatusUnauthorized {
			t.Fatalf("%q: %d", auth, code)
		}
	}
	bearer := "Bearer " + testToken
	if code, _ := call(t, h, http.MethodGet, path, bearer, ""); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", code)
	}
	for _, payload := range []string{
		"", "{}", "[]", ok + ok, ok[:len(ok)-1] + `,"x":1}`,
		body("../"+tenantID[3:], mailboxID, blobID), body(tenantID, mailboxID, "../"+blobID[3:]),
		body(strings.Replace(tenantID, "1", "A", 1), mailboxID, blobID), body(tenantID, mailboxID, strings.ToUpper(blobID)), body(tenantID, mailboxID, blobID+"0"),
		`{"tenant":"` + tenantID + `","mailbox":"` + mailboxID + `","blob":"` + strings.Repeat("a", 2000) + `"}`,
	} {
		if code, _ := call(t, h, http.MethodPost, path, bearer, payload); code != http.StatusBadRequest {
			t.Fatalf("%q: %d", payload, code)
		}
	}
	if code, _ := call(t, Handler(nil, testToken, slog.New(slog.NewTextHandler(io.Discard, nil))), http.MethodPost, path, bearer, ok); code != http.StatusServiceUnavailable {
		t.Fatalf("no store: %d", code)
	}
	if code, _ := call(t, Handler(newStore(t), "", slog.New(slog.NewTextHandler(io.Discard, nil))), http.MethodPost, path, "Bearer ", ok); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
}

func TestOverQuota(t *testing.T) {
	st := newStore(t)
	mb := store.Mailbox{Tenant: tenantID, ID: mailboxID}
	st.SetQuotas(quotas{store.Quota{Bytes: 4}})
	if _, err := st.Quarantine(mb, blobID, nil, strings.NewReader("Subject: held\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	h := Handler(st, testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if code, out := call(t, h, http.MethodPost, "/internal/v1/quarantine/release", "Bearer "+testToken, body(tenantID, mailboxID, blobID)); code != http.StatusConflict || out["error"] != "over_quota" {
		t.Fatalf("%d %v", code, out)
	}
}

type quotas struct{ q store.Quota }

func (q quotas) Quota(store.Mailbox) store.Quota { return q.q }

func FuzzDecode(f *testing.F) {
	f.Add(body(tenantID, mailboxID, blobID))
	f.Add(`{"tenant":1}`)
	f.Add(`{"tenant":"` + tenantID + `","mailbox":"` + mailboxID + `","blob":"` + blobID + `"} {}`)
	f.Fuzz(func(t *testing.T, in string) {
		req, err := Decode(strings.NewReader(in))
		if err != nil {
			return
		}
		if !(store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}).Valid() || !store.ValidBlobID(req.Blob) || len(in) > MaxBody {
			t.Fatalf("accepted %q as %+v", in, req)
		}
	})
}
