// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/hosttest"
)

const (
	testUser = "phone@mail.example.com"
	testPW   = "mailkern-test-app-password"
	offUser  = "noeas@mail.example.com" // the right password, ActiveSync not turned on
)

type fakeLogins struct{ down bool }

func (f fakeLogins) Authenticate(_ context.Context, user, pass string, _ netip.Addr) (Account, error) {
	switch {
	case f.down:
		return Account{}, ErrUnavailable
	case pass != testPW:
		return Account{}, ErrBadLogin
	case user == offUser:
		return Account{}, ErrNotOn
	case user == testUser:
		return Account{Address: testUser, Aliases: []string{"alias@mail.example.com"}, Tenant: "t1", Mailbox: ext.Mailbox{Tenant: "0b0e6a52-0000-4000-8000-0000000000aa", ID: "0b0e6a52-0000-4000-8000-000000000001"}}, nil
	}
	return Account{}, ErrBadLogin
}

func newTestHandler(t *testing.T, logins Authenticator) *Handler {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Secret = "test-secret-made-for-this-test-only"
	cfg.InsecureHTTP = true
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	host := hosttest.NewFor(t, NewExtension(), nil)
	h, err := New(cfg, logins, host, log)
	if err != nil {
		t.Fatal(err)
	}
	host.Started()
	h.sleep = func(context.Context, time.Duration) {}
	return h
}

// testHost is the Host a test handler was made with: the core's stores (package ext/hosttest).
func testHost(h *Handler) *hosttest.Host { return h.host.(*hosttest.Host) }

type call struct {
	method, query, user, pass, version, policyKey string
	body                                          *Node
}

func do(t *testing.T, h http.Handler, c call) (*httptest.ResponseRecorder, *Node) {
	t.Helper()
	var body io.Reader
	if c.body != nil {
		b, err := Encode(c.body)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	method := c.method
	if method == "" {
		method = http.MethodPost
	}
	r := httptest.NewRequest(method, Path+"?"+c.query, body)
	r.RemoteAddr = "192.0.2.10:5000"
	if c.user != "" {
		r.SetBasicAuth(c.user, c.pass)
	}
	if c.version != "" {
		r.Header.Set("MS-ASProtocolVersion", c.version)
	}
	if c.policyKey != "" {
		r.Header.Set("X-MS-PolicyKey", c.policyKey)
	}
	if c.body != nil {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var n *Node
	if w.Body.Len() > 0 && w.Header().Get("Content-Type") == contentType {
		var err error
		if n, err = Decode(w.Body.Bytes()); err != nil {
			t.Fatalf("response is not WBXML: %v", err)
		}
	}
	return w, n
}

const plain = "Cmd=Provision&User=phone%40mail.example.com&DeviceId=ABCDEF0123456789&DeviceType=iPhone"

func TestOffForMailboxesWithoutActiveSync(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	for _, method := range []string{http.MethodOptions, http.MethodPost} {
		w, _ := do(t, h, call{method: method, query: plain, user: offUser, pass: testPW, version: "14.1"})
		if w.Code != http.StatusNotFound || w.Header().Get("MS-ASProtocolVersions") != "" || w.Header().Get("MS-Server-ActiveSync") != "" {
			t.Fatalf("%s: %d %v", method, w.Code, w.Header())
		}
	}
}

func TestLoginAnswers(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	if w, _ := do(t, h, call{method: http.MethodOptions}); w.Code != http.StatusUnauthorized || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("no credentials: %d", w.Code)
	}
	if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: "wrong"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w, _ := do(t, newTestHandler(t, fakeLogins{down: true}), call{method: http.MethodOptions, user: testUser, pass: testPW}); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("control plane down: %d", w.Code)
	}
	if w, _ := do(t, h, call{method: http.MethodOptions, user: `EXAMPLE\` + testUser, pass: testPW}); w.Code != http.StatusOK {
		t.Fatalf("domain prefix: %d", w.Code)
	}
	if w, _ := do(t, h, call{method: http.MethodGet, user: testUser, pass: testPW}); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
}

func TestPlainHTTPRefused(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	h.cfg.InsecureHTTP = false
	if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: testPW}); w.Code != http.StatusForbidden {
		t.Fatalf("plain HTTP: %d", w.Code)
	}
}

func TestFailedLoginsBlockTheSource(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	for i := 0; i < h.cfg.FailuresPerSource; i++ {
		do(t, h, call{method: http.MethodOptions, user: testUser, pass: "wrong"})
	}
	if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: testPW}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: %d", h.cfg.FailuresPerSource, w.Code)
	}
	h.now = func() time.Time { return time.Now().Add(h.cfg.FailureWindow) }
	if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: testPW}); w.Code != http.StatusOK {
		t.Fatalf("after the window: %d", w.Code)
	}
}

// The failed logins count against the address the proxy appended, the last in X-Forwarded-For: a client that forges
// the ones before it, a new one each time, is stopped all the same, and does not block the address it names.
func TestAForgedForwardedForDoesNotMoveTheSource(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	options := func(forwarded, pass string) int {
		r := httptest.NewRequest(http.MethodOptions, Path, nil)
		r.RemoteAddr = "192.0.2.10:5000"
		r.Header.Set("X-Forwarded-For", forwarded)
		r.SetBasicAuth(testUser, pass)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < h.cfg.FailuresPerSource; i++ {
		options("198.51.100."+strconv.Itoa(i+1)+", 203.0.113.7", "wrong")
	}
	if c := options("198.51.100.200, 203.0.113.7", testPW); c != http.StatusTooManyRequests {
		t.Fatalf("a forged address moved the source: %d", c)
	}
	if c := options("203.0.113.7, 198.51.100.1", testPW); c != http.StatusOK {
		t.Fatalf("the address named was blocked: %d", c)
	}
}

func TestOptions(t *testing.T) {
	w, _ := do(t, newTestHandler(t, fakeLogins{}), call{method: http.MethodOptions, user: testUser, pass: testPW})
	if w.Code != http.StatusOK || w.Header().Get("MS-ASProtocolVersions") != "14.0,14.1,16.0,16.1" ||
		w.Header().Get("MS-ASProtocolCommands") != "Provision,Settings,FolderSync,FolderCreate,FolderUpdate,FolderDelete,"+
			"Sync,GetItemEstimate,ItemOperations,MoveItems,SendMail,SmartReply,SmartForward,Search,Find,MeetingResponse,ResolveRecipients,Ping" || w.Header().Get("MS-Server-ActiveSync") == "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

func TestRequestChecks(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	for name, c := range map[string]call{
		"no query":         {},
		"unknown command":  {query: "Cmd=Frobnicate&User=x&DeviceId=A1&DeviceType=iPhone", version: "14.1"},
		"bad device id":    {query: "Cmd=Provision&User=x&DeviceId=A-1&DeviceType=iPhone", version: "14.1"},
		"long device id":   {query: "Cmd=Provision&User=x&DeviceId=" + strings.Repeat("A", 33) + "&DeviceType=iPhone", version: "14.1"},
		"no version":       {query: plain},
		"old version":      {query: plain, version: "12.1"},
		"bad policy key":   {query: plain, version: "14.1", policyKey: "x"},
		"base64 garbage":   {query: "%%%%", version: "14.1"},
		"base64 truncated": {query: base64.StdEncoding.EncodeToString([]byte{141, 20, 9, 4, 16}), version: "14.1"},
	} {
		c.user, c.pass = testUser, testPW
		if w, _ := do(t, h, c); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if w, _ := do(t, h, call{query: strings.Replace(plain, "Provision", "ValidateCert", 1), user: testUser, pass: testPW, version: "14.1"}); w.Code != http.StatusNotImplemented {
		t.Errorf("ValidateCert: %d", w.Code) // not served
	}
}

// base64Query builds the base64 form of [MS-ASHTTP] 2.2.1.1.1.1.
func base64Query(version, cmd byte, deviceID string, policyKey uint32, deviceType string) string {
	b := []byte{version, cmd, 0x09, 0x04, byte(len(deviceID))}
	b = append(b, deviceID...)
	if policyKey != 0 {
		b = append(b, 4)
		b = binary.LittleEndian.AppendUint32(b, policyKey)
	} else {
		b = append(b, 0)
	}
	b = append(b, byte(len(deviceType)))
	b = append(b, deviceType...)
	return base64.StdEncoding.EncodeToString(b)
}

func TestParseQueryForms(t *testing.T) {
	// a '+' in the base64 form, sent as it is or escaped, is a '+' (policy key 0xFBFFFFFF gives "+///")
	for _, q := range []string{base64Query(161, 17, "ABC123", 0xFBFFFFFF, "iPhone"), url.QueryEscape(base64Query(161, 17, "ABC123", 0xFBFFFFFF, "iPhone"))} {
		if r, err := parseQuery(q, "", ""); err != nil || r.PolicyKey != 0xFBFFFFFF {
			t.Fatalf("%q: %+v %v", q, r, err)
		}
	}
	r, err := parseQuery(base64Query(161, 17, "ABC123", 77, "iPhone"), "", "")
	if err != nil || r.Cmd != "Settings" || r.Version != "16.1" || r.DeviceID != "ABC123" || r.DeviceType != "iPhone" || r.PolicyKey != 77 || !r.HasKey {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = parseQuery(plain, "14.0", "4131")
	if err != nil || r.Cmd != "Provision" || r.User != testUser || r.Version != "14.0" || r.PolicyKey != 4131 {
		t.Fatalf("%+v %v", r, err)
	}
}

// TestProvisionHandshake walks [MS-ASPROV] 4.1: the policy with a temporary key, the acknowledgement for the final
// key, and Settings, which needs the final key.
func TestProvisionHandshake(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	step1 := E("Provision:Provision",
		E("Settings:DeviceInformation", E("Settings:Set", T("Settings:Model", "iPhone"), T("Settings:OS", "iOS 16.1"))),
		E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType))))
	w, out := do(t, h, call{query: plain, user: testUser, pass: testPW, version: "16.1", body: step1})
	if w.Code != http.StatusOK || out.ChildText("Provision:Status") != "1" ||
		out.Child("Settings:DeviceInformation").ChildText("Settings:Status") != "1" {
		t.Fatalf("step 1: %d %+v", w.Code, out)
	}
	policy := out.Child("Provision:Policies").Child("Provision:Policy")
	temp := policy.ChildText("Provision:PolicyKey")
	if policy.ChildText("Provision:Status") != "1" || temp == "" || policy.Child("Provision:Data").Child("Provision:EASProvisionDoc").ChildText("Provision:DevicePasswordEnabled") != "0" {
		t.Fatalf("step 1 policy: %+v", policy)
	}

	settings := E("Settings:Settings", E("Settings:UserInformation", E("Settings:Get")))
	settingsQuery := strings.Replace(plain, "Provision", "Settings", 1)
	if _, out := do(t, h, call{query: settingsQuery, user: testUser, pass: testPW, version: "16.1", body: settings}); out.ChildText("Settings:Status") != statusDeviceNotProvisioned {
		t.Fatalf("Settings before Provision: %+v", out)
	}
	if _, out := do(t, h, call{query: settingsQuery, user: testUser, pass: testPW, version: "16.1", policyKey: temp, body: settings}); out.ChildText("Settings:Status") != statusInvalidPolicyKey {
		t.Fatalf("Settings with the temporary key: %+v", out)
	}

	ack := func(key, status string) *Node {
		return E("Provision:Provision", E("Provision:Policies", E("Provision:Policy",
			T("Provision:PolicyType", policyType), T("Provision:PolicyKey", key), T("Provision:Status", status))))
	}
	if _, out := do(t, h, call{query: plain, user: testUser, pass: testPW, version: "16.1", body: ack("12345", "1")}); out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:Status") != "5" {
		t.Fatalf("wrong temporary key: %+v", out)
	}
	_, out = do(t, h, call{query: plain, user: testUser, pass: testPW, version: "16.1", body: ack(temp, "1")})
	final := out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:PolicyKey")
	if final == "" || final == temp || out.Child("Provision:Policies").Child("Provision:Policy").Child("Provision:Data") != nil {
		t.Fatalf("step 2: %+v", out)
	}

	// The base64 form carries the key in its bytes.
	key, _ := strconv.ParseUint(final, 10, 32)
	_, out = do(t, h, call{query: base64Query(161, 17, "ABCDEF0123456789", uint32(key), "iPhone"), user: testUser, pass: testPW, body: settings})
	info := out.Child("Settings:UserInformation")
	if out.ChildText("Settings:Status") != "1" || info.ChildText("Settings:Status") != "1" ||
		info.Child("Settings:Get").Child("Settings:Accounts").Child("Settings:Account").Child("Settings:EmailAddresses").ChildText("Settings:PrimarySmtpAddress") != testUser {
		t.Fatalf("Settings: %+v", out)
	}
	// Another device does not share the key.
	_, out = do(t, h, call{query: base64Query(161, 17, "OTHERDEVICE", uint32(key), "iPhone"), user: testUser, pass: testPW, body: settings})
	if out.ChildText("Settings:Status") != statusInvalidPolicyKey {
		t.Fatalf("another device: %+v", out)
	}
	// 14.0 lists the address directly.
	_, out = do(t, h, call{query: settingsQuery, user: testUser, pass: testPW, version: "14.0", policyKey: final, body: settings})
	if out.Child("Settings:UserInformation").Child("Settings:Get").Child("Settings:EmailAddresses").ChildText("Settings:SmtpAddress") != testUser {
		t.Fatalf("Settings 14.0: %+v", out)
	}
}

func TestProvisionRefusals(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	post := func(body *Node) *Node {
		_, out := do(t, h, call{query: plain, user: testUser, pass: testPW, version: "14.1", body: body})
		return out
	}
	if out := post(E("Provision:Provision", E("Provision:RemoteWipe", T("Provision:Status", "1")))); out.ChildText("Provision:Status") != "2" {
		t.Fatalf("remote wipe: %+v", out)
	}
	if out := post(E("Settings:Settings")); out.ChildText("Provision:Status") != "2" {
		t.Fatalf("wrong root: %+v", out)
	}
	if out := post(E("Provision:Provision", E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", "MS-WAP-Provisioning-XML"))))); out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:Status") != "3" {
		t.Fatalf("old policy type: %+v", out)
	}
	r := httptest.NewRequest(http.MethodPost, Path+"?"+plain, strings.NewReader("<xml/>"))
	r.SetBasicAuth(testUser, testPW)
	r.Header.Set("MS-ASProtocolVersion", "14.1")
	r.Header.Set("Content-Type", "text/xml")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("XML body: %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodPost, Path+"?"+plain, bytes.NewReader(make([]byte, maxBody+1)))
	r.SetBasicAuth(testUser, testPW)
	r.Header.Set("MS-ASProtocolVersion", "14.1")
	r.Header.Set("Content-Type", contentType)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("large body: %d", w.Code)
	}
}

// FuzzParseQuery: no query panics, and what parses names a known command and a clean device id.
func FuzzParseQuery(f *testing.F) {
	f.Add(plain, "14.1", "")
	f.Add(base64Query(141, 20, "ABC", 0, "iPhone"), "", "")
	f.Add(base64Query(160, 9, "ABC", 99, "Android"), "", "")
	f.Add(base64.StdEncoding.EncodeToString([]byte{141, 20, 9, 4, 1, 'A', 4, 1}), "", "") // a policy key cut short (found by fuzzing)
	f.Fuzz(func(t *testing.T, q, v, k string) {
		r, err := parseQuery(q, v, k)
		if err == nil && (!knownCommands[r.Cmd] || !token(r.DeviceID, 32) || !token(r.DeviceType, 64)) {
			t.Fatalf("accepted %+v", r)
		}
	})
}
