// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/exttest"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/hosttest"
)

// startOn starts the extension on host as the core does (Start, then no more mounts), with plain HTTP allowed.
func startOn(t *testing.T, host interface {
	ext.Host
	Started()
}) *Extension {
	t.Helper()
	e := NewExtension()
	e.configure = func(c *Config) { c.InsecureHTTP = true }
	if err := e.Start(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	host.Started()
	e.h.sleep = func(context.Context, time.Duration) {}
	return e
}

func serve(h http.Handler, method, path string, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

// The extension keeps the API's contract: its manifest, its path and its internal calls mounted at Start.
func TestTheExtensionKeepsTheContract(t *testing.T) {
	m := NewExtension().Manifest()
	if m.Name != "activesync" || len(m.Protocols) != 1 || m.Protocols[0].Name != "activesync" || len(m.Paths) != 1 || m.Paths[0] != "/Microsoft-Server-ActiveSync" {
		t.Fatalf("%+v", m)
	}
	h := exttest.Run(t, NewExtension(), nil)
	if p := h.Paths(); len(p) != 1 || p[0] != Path {
		t.Fatalf("mounted %v", p)
	}
	registered := false
	for _, e := range ext.Registered() {
		registered = registered || e.Manifest().Name == Name
	}
	if !registered {
		t.Fatal("the package does not register the extension")
	}
}

// A device set up before ActiveSync became an extension keeps working after it (#1427 S3, section 6): its state, as
// the endpoint of the release before wrote it (testdata/before-s3, from that release's code), is read through the
// Host, and its policy key and its FolderSync key are still good, so the phone need not be set up again.
func TestTheDeviceStateFromBeforeTheExtensionIsRead(t *testing.T) {
	state, err := os.ReadFile("testdata/before-s3/activesync.json")
	if err != nil {
		t.Fatal(err)
	}
	var keys struct {
		Device, PolicyKey, FolderSyncKey string
	}
	raw, err := os.ReadFile("testdata/before-s3/keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var k map[string]string
	if err := json.Unmarshal(raw, &k); err != nil {
		t.Fatal(err)
	}
	keys.Device, keys.PolicyKey, keys.FolderSyncKey = k["device"], k["policy_key"], k["folder_sync_key"]

	host := hosttest.NewFor(t, NewExtension(), nil)
	acc := testAccount()
	host.Accounts[testUser] = exttest.Login{Password: testPW, Account: ext.Account{Address: acc.Address, Aliases: acc.Aliases, Tenant: acc.Tenant, Mailbox: acc.Mailbox}}
	// the core kept the document as the mailbox setting "activesync" (settings/activesync.json)
	if err := host.SetCoreSetting(acc.Mailbox, "activesync", state); err != nil {
		t.Fatal(err)
	}
	e := startOn(t, host)

	// the device list reads it
	w := serve(http.HandlerFunc(host.ServeInternal), http.MethodPost, "/internal/v1/ext/activesync/devices",
		`{"tenant":"`+acc.Mailbox.Tenant+`","mailbox":"`+acc.Mailbox.ID+`"}`)
	var list struct {
		Devices []device `json:"devices"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Devices) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if d := list.Devices[0]; d.ID != keys.Device || d.Model != "iPhone16,1" || d.FriendlyName != "Work phone" || !d.Provisioned {
		t.Fatalf("%+v", d)
	}

	// the phone goes on with the policy key and the FolderSync key it has
	_, out := do(t, host, call{query: query("FolderSync"), user: testUser, pass: testPW, version: "16.1", policyKey: keys.PolicyKey,
		body: E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", keys.FolderSyncKey))})
	if out == nil || out.ChildText("FolderHierarchy:Status") != "1" {
		t.Fatalf("FolderSync with the keys from before: %+v", out)
	}
	// and what it writes now goes back to the same document
	data, err := host.CoreSetting(acc.Mailbox, "activesync")
	if err != nil || !strings.Contains(string(data), `"abcdef0123456789"`) {
		t.Fatalf("%v %.200s", err, data)
	}
	if _, err := host.CoreSetting(acc.Mailbox, "ext-activesync-state"); err == nil {
		t.Fatal("the state was written to a new document")
	}
	_ = e
}

// keyless is a Host that has no secret: the core runs without the control plane.
type keyless struct{ *exttest.Host }

func (keyless) Key() ([]byte, error) { return nil, ext.ErrUnavailable }

// Without the core's secret (no control plane, so no mailbox can have ActiveSync on) or the JMAP listener, the
// extension does not start and serves nothing.
func TestTheExtensionNeedsTheKeyAndTheJMAPListener(t *testing.T) {
	m := NewExtension().Manifest()
	h := keyless{exttest.NewHost(m, nil)}
	if err := NewExtension().Start(context.Background(), h); !errors.Is(err, ext.ErrUnavailable) || len(h.Paths()) != 0 {
		t.Fatalf("without a key: %v, %v", err, h.Paths())
	}
	off := exttest.NewHost(m, nil)
	off.NoJMAP = true
	if err := NewExtension().Start(context.Background(), off); !errors.Is(err, ext.ErrUnavailable) {
		t.Fatalf("without JMAP: %v", err)
	}
}

// Logins are the Host's, for the protocol "activesync": a mailbox without it is a 404 (as if not built), a wrong
// password 401, a paused one 403, and the control plane down 503.
func TestTheLoginsAreTheHosts(t *testing.T) {
	host := hosttest.NewFor(t, NewExtension(), nil)
	acc := testAccount()
	host.Accounts[testUser] = exttest.Login{Password: testPW, Account: ext.Account{Address: acc.Address, Tenant: acc.Tenant, Mailbox: acc.Mailbox}}
	host.Accounts["off@mail.example.com"] = exttest.Login{Err: ext.ErrNotOn}
	host.Accounts["paused@mail.example.com"] = exttest.Login{Err: ext.ErrRefused}
	host.Accounts["down@mail.example.com"] = exttest.Login{Err: ext.ErrUnavailable}
	startOn(t, host)
	for user, want := range map[string]int{testUser: 200, "off@mail.example.com": 404, "paused@mail.example.com": 403, "down@mail.example.com": 503} {
		w, _ := do(t, host, call{method: http.MethodOptions, query: plain, user: user, pass: testPW, version: "14.1"})
		if w.Code != want {
			t.Errorf("%s: %d, want %d", user, w.Code, want)
		}
	}
	if w, _ := do(t, host, call{method: http.MethodOptions, query: plain, user: testUser, pass: "wrong", version: "14.1"}); w.Code != 401 {
		t.Errorf("a wrong password: %d", w.Code)
	}
}

// What the submission path refuses comes back as the endpoint's refusal, recipient by recipient.
func TestSendingGoesDownTheHostsSubmissionPath(t *testing.T) {
	host := exttest.NewHost(NewExtension().Manifest(), nil)
	acc := testAccount()
	s := hostSubmitter{host}
	if err := s.Submit(context.Background(), acc, acc.Address, []string{"a@example.com"}, []byte("Subject: x\r\n\r\nx\r\n")); err != nil {
		t.Fatal(err)
	}
	if len(host.Sent) != 1 || host.Sent[0].Account.Mailbox != acc.Mailbox || host.Sent[0].From != acc.Address {
		t.Fatalf("%+v", host.Sent)
	}
	host.SubmitErr = &ext.SubmitRefusal{Recipients: map[string]string{"a@example.com": "550 5.1.1 no such user"}}
	var refused *SubmitRefusal
	if err := s.Submit(context.Background(), acc, acc.Address, []string{"a@example.com"}, []byte("x")); !errors.As(err, &refused) || refused.Recipients["a@example.com"] == "" {
		t.Fatalf("%v", err)
	}
}

// The device calls (#782), now the extension's internal calls: the list with Unix times and without the IMEI or the
// phone number, remove by id (404 for one the mailbox does not have), and requests of the wrong form refused.
func TestTheDeviceCalls(t *testing.T) {
	host := hosttest.NewFor(t, NewExtension(), nil)
	acc := testAccount()
	host.Accounts[testUser] = exttest.Login{Password: testPW, Account: ext.Account{Address: acc.Address, Tenant: acc.Tenant, Mailbox: acc.Mailbox}}
	e := startOn(t, host)
	provisionDevice(t, e.h, E("Settings:Set", T("Settings:Model", "iPhone16,1"), T("Settings:IMEI", "35-209900-176148-1")))
	internal := http.HandlerFunc(host.ServeInternal)
	ids := `"tenant":"` + acc.Mailbox.Tenant + `","mailbox":"` + acc.Mailbox.ID + `"`
	w := serve(internal, http.MethodPost, "/internal/v1/ext/activesync/devices", "{"+ids+"}")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"model":"iPhone16,1"`) || strings.Contains(w.Body.String(), "35-209900") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for body, want := range map[string]int{
		"{" + ids + `,"device":"0000000000000000"}`: 404,
		"{" + ids + "}": 400,
		"{" + ids + `,"device":"` + strings.Repeat("a", 33) + `"}`:   400,
		`{"tenant":"x","mailbox":"y","device":"abcdef0123456789"}`:   400,
		"{" + ids + `,"device":"abcdef0123456789","other":"x"}`:      400,
		"{" + ids + `,"device":"` + strings.ToUpper(deviceID) + `"}`: 200,
	} {
		if w := serve(internal, http.MethodPost, "/internal/v1/ext/activesync/remove", body); w.Code != want {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	if w := serve(internal, http.MethodGet, "/internal/v1/ext/activesync/devices", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
	if w := serve(internal, http.MethodPost, "/internal/v1/ext/activesync/devices", "{"+ids+"}"); !strings.Contains(w.Body.String(), `"devices":[]`) {
		t.Errorf("after the removal: %s", w.Body.String())
	}
}

// The set-up calls (ext API 1.2): Autodiscover answers with the endpoint on the host the control plane names, for the
// mobilesync schema over XML and the protocol over JSON only; the profile payload is the one Exchange account without
// a password or the identifiers the control plane sets; requests of the wrong form are refused.
func TestTheSetUpCalls(t *testing.T) {
	host := hosttest.NewFor(t, NewExtension(), nil)
	acc := testAccount()
	startOn(t, host)
	internal := http.HandlerFunc(host.ServeInternal)
	ids := `"tenant":"` + acc.Mailbox.Tenant + `","mailbox":"` + acc.Mailbox.ID + `"`
	answer := func(call, body string, want int) map[string]any {
		t.Helper()
		w := serve(internal, http.MethodPost, "/internal/v1/ext/activesync/"+call, "{"+ids+body+"}")
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", call, body, w.Code, w.Body.String())
		}
		var v map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return v
	}
	a := answer("autodiscover", `,"address":"one@example.com","host":"mail.example.com","schema":"`+autodiscoverMobileSync+`"`, 200)
	body, _ := a["body"].(string)
	if a["content_type"] != "application/xml" || !strings.Contains(body, "<Url>https://mail.example.com"+Path+"</Url>") || !strings.Contains(body, "<EMailAddress>one@example.com</EMailAddress>") {
		t.Fatalf("the XML answer: %v", a)
	}
	a = answer("autodiscover", `,"address":"o&ne@example.com","host":"mail.example.com","schema":"`+autodiscoverMobileSync+`"`, 200)
	if body, _ := a["body"].(string); !strings.Contains(body, "o&amp;ne@example.com") {
		t.Fatalf("the address is not escaped: %v", a)
	}
	a = answer("autodiscover", `,"address":"one@example.com","host":"mail.example.com","protocol":"ActiveSync"`, 200)
	if a["content_type"] != "application/json" || a["body"] != `{"Protocol":"ActiveSync","Url":"https://mail.example.com`+Path+`"}` {
		t.Fatalf("the JSON answer: %v", a)
	}
	answer("autodiscover", `,"address":"one@example.com","host":"mail.example.com","protocol":"Ews"`, 404)
	answer("autodiscover", `,"address":"one@example.com","host":"mail.example.com","schema":"http://example.com/other"`, 404)
	answer("autodiscover", `,"address":"one@example.com","host":"mail.example.com/evil","protocol":"ActiveSync"`, 400)
	answer("autodiscover", `,"address":"one@example.com","host":"mail.example.com","schema":"x","protocol":"ActiveSync"`, 404)

	p := answer("profile", `,"address":"one@example.com","host":"mail.example.com","username":"one@example.com","kind":"exchange"`, 200)
	payload, _ := p["payload"].(map[string]any)
	if payload["PayloadType"] != "com.apple.eas.account" || payload["Host"] != "mail.example.com" || payload["UserName"] != "one@example.com" || payload["SSL"] != true {
		t.Fatalf("the payload: %v", p)
	}
	for _, k := range []string{"Password", "PayloadUUID", "PayloadIdentifier", "PayloadVersion"} {
		if _, ok := payload[k]; ok {
			t.Errorf("the payload sets %s", k)
		}
	}
	answer("profile", `,"address":"one@example.com","host":"mail.example.com","username":"one@example.com","kind":"separate"`, 400)
	answer("profile", `,"address":"one@example.com","host":"mail.example.com","kind":"exchange"`, 400)

	// The manifest's set-up parts are what the calls answer, and the legacy claims are the state and the key.
	s := NewExtension().Manifest().Setup
	if s == nil || s.Devices == nil || s.Autodiscover == nil || len(s.Profiles) != 1 || s.Profiles[0].Kind != profileKind || s.Profiles[0].Protocol != Protocol ||
		!slices.Contains(s.Autodiscover.Schemas, autodiscoverMobileSync) || !slices.Contains(s.Autodiscover.Protocols, autodiscoverProtocol) {
		t.Fatalf("the manifest's setup: %+v", s)
	}
	if got := NewExtension().LegacySettings(); len(got) != 1 || got["state"] != Name || !NewExtension().LegacyKey() {
		t.Fatalf("the legacy claims: %v", got)
	}
}
