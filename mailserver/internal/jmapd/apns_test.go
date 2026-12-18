// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/apns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/webpush"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The relay's tests run against fakeSender, a fake APNs: no test reaches Apple.

const (
	tokenA = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
	tokenB = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
)

type fakeSender struct {
	mu    sync.Mutex
	err   error
	notes chan apns.Notification
}

func newFakeSender() *fakeSender { return &fakeSender{notes: make(chan apns.Notification, 64)} }

func (f *fakeSender) Send(_ context.Context, n apns.Notification) error {
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err == nil {
		f.notes <- n
	}
	return err
}

func (f *fakeSender) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeSender) next(t *testing.T) apns.Notification {
	t.Helper()
	select {
	case n := <-f.notes:
		return n
	case <-time.After(5 * time.Second):
		t.Fatal("no APNs notification")
		return apns.Notification{}
	}
}

func (f *fakeSender) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case n := <-f.notes:
		t.Fatalf("unexpected APNs notification %s", n.Payload)
	case <-time.After(d):
	}
}

// apnsSetup is a server with the relay alone (no web push key), and its dispatcher running.
func apnsSetup(t *testing.T) (*testServer, *fakeSender) {
	t.Helper()
	ts := newTestServer(t, nil)
	f := newFakeSender()
	ts.SetAPNs(f, false)
	ts.push.interval.Store(int64(100 * time.Millisecond))
	ts.push.backoff.Store(int64(6 * time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go ts.RunPush(ctx)
	return ts, f
}

type registered struct {
	ID     string `json:"deviceId"`
	Secret string `json:"deviceSecret"`
	URL    string `json:"url"`
}

func register(t *testing.T, ts *testServer, user, pass, token, clientID string) (int, registered) {
	t.Helper()
	body := fmt.Sprintf(`{"token":%q,"environment":"production","deviceClientId":%q}`, token, clientID)
	r := ts.call(t, http.MethodPost, "/push/apns/devices", body, user, pass, nil)
	var d registered
	if r.status < 300 {
		if err := json.Unmarshal(r.body, &d); err != nil {
			t.Fatalf("%v: %s", err, r.body)
		}
	}
	return r.status, d
}

func bearer(secret string) map[string]string { return map[string]string{"Authorization": "Bearer " + secret} }

// fetchCode asks the relay for the verification code as the app does, until it has come.
func fetchCode(t *testing.T, ts *testServer, d registered) (string, string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := ts.call(t, http.MethodGet, "/push/apns/d/"+d.ID+"/verification", "", "", "", bearer(d.Secret))
		if r.status == http.StatusOK {
			v := r.json(t)
			return v["pushSubscriptionId"].(string), v["verificationCode"].(string)
		}
		if r.status != http.StatusNotFound || r.json(t)["type"] != "notYet" {
			t.Fatalf("verification: %d %s", r.status, r.body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no verification code came")
	return "", ""
}

func subscribe(t *testing.T, ts *testServer, url string) map[string]any {
	t.Helper()
	return pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"install-1","url":"`+url+`","types":["Email"]}}}`)
}

// The contract end to end: register, subscribe, verify through the relay, the two payloads, and sign-out.
func TestAPNsRelayFlow(t *testing.T) {
	ts, f := apnsSetup(t)
	h := ts.handle(t, mbOne)

	status, first := register(t, ts, userOne, passOne, tokenA, "install-1")
	if status != http.StatusCreated || len(first.ID) != 22 || len(first.Secret) != 43 || first.URL != "https://"+strings.TrimPrefix(ts.url, "http://")+"/push/apns/d/"+first.ID {
		t.Fatalf("register: %d %+v", status, first)
	}
	// Registering again keeps the id and url, takes the new token and gives a new secret.
	status, d := register(t, ts, userOne, passOne, tokenB, "install-1")
	if status != http.StatusOK || d.ID != first.ID || d.URL != first.URL || d.Secret == first.Secret {
		t.Fatalf("register again: %d %+v", status, d)
	}
	if r := ts.call(t, http.MethodGet, "/push/apns/d/"+d.ID+"/verification", "", "", "", bearer(first.Secret)); r.status != http.StatusUnauthorized {
		t.Fatalf("the old secret: %d", r.status)
	}

	res := subscribe(t, ts, d.URL)
	created, ok := res["created"].(map[string]any)["a"].(map[string]any)
	if !ok {
		t.Fatalf("not created: %v", res)
	}
	id := created["id"].(string)
	sid, code := fetchCode(t, ts, d)
	if sid != id || len(code) < 20 {
		t.Fatalf("the code is for %q: %q", sid, code)
	}
	if r := ts.call(t, http.MethodGet, "/push/apns/d/"+d.ID+"/verification", "", "", "", bearer(d.Secret)); r.status != http.StatusNotFound || r.json(t)["type"] != "notYet" {
		t.Fatalf("the code is fetched once: %d %s", r.status, r.body)
	}
	f.quiet(t, 200*time.Millisecond) // the verification went to the relay, not to the phone
	res = pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	if _, ok := res["updated"].(map[string]any)[id]; !ok {
		t.Fatalf("verify: %v", res)
	}

	// New mail: an alert with the count, and nothing but "New mail".
	appendMsg(t, h, h.Inbox(), 0)
	n := f.next(t)
	want := `{"aps":{"alert":{"title":"Mailkern","body":"New mail"},"badge":1,"sound":"default","thread-id":"new-mail"}}`
	if string(n.Payload) != want || n.Token != tokenB || n.Environment != apns.Production || n.PushType != "alert" || n.Priority != 10 || n.CollapseID != "" {
		t.Fatalf("alert: %+v %s", n, n.Payload)
	}
	m, err := h.Append(h.Inbox(), strings.NewReader("From: someone@example.org\r\nSubject: Secret plans\r\n\r\nThe body.\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	n = f.next(t)
	if !strings.Contains(string(n.Payload), `"badge":2`) || strings.Contains(string(n.Payload), "Secret") || strings.Contains(string(n.Payload), "example.org") {
		t.Fatalf("second alert: %s", n.Payload)
	}

	// Fewer unread: the badge alone, at the lower priority.
	if _, err := h.AddFlags(h.Inbox(), m.UID, store.FlagSeen); err != nil {
		t.Fatal(err)
	}
	n = f.next(t)
	if string(n.Payload) != `{"aps":{"badge":1}}` || n.Priority != 5 || n.CollapseID != "" {
		t.Fatalf("badge: %+v %s", n, n.Payload)
	}

	// The same count: nothing.
	appendMsg(t, h, h.Inbox(), store.FlagSeen)
	f.quiet(t, 400*time.Millisecond)

	// Sign-out: the device and its subscription go; the second DELETE is 204 too.
	for range 2 {
		if r := ts.call(t, http.MethodDelete, "/push/apns/d/"+d.ID, "", "", "", bearer(d.Secret)); r.status != http.StatusNoContent {
			t.Fatalf("delete: %d %s", r.status, r.body)
		}
	}
	if got := pushCall(t, ts, "PushSubscription/get", `{}`); asJSON(got["list"]) != "[]" {
		t.Fatalf("the subscription stayed: %v", got)
	}
	appendMsg(t, h, h.Inbox(), 0)
	f.quiet(t, 400*time.Millisecond)

	// The logs name the device by 8 characters, never the token, the secret or the code.
	logs := ts.logs.String()
	for _, secret := range []string{tokenA, tokenB, first.Secret, d.Secret, code, d.ID} {
		if strings.Contains(logs, secret) {
			t.Fatalf("the logs hold %q", secret)
		}
	}
	if !strings.Contains(logs, `"device":"`+d.ID[:8]+`"`) || !strings.Contains(logs, "apns notification sent") {
		t.Fatalf("the logs do not name the device: %s", logs)
	}
}

func TestAPNsRegistrationRefusals(t *testing.T) {
	ts, _ := apnsSetup(t)
	clk := time.Now()
	var mu sync.Mutex
	ts.push.setNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clk
	})
	advance := func(d time.Duration) {
		mu.Lock()
		clk = clk.Add(d)
		mu.Unlock()
	}

	post := func(body, user, pass string) reply {
		return ts.call(t, http.MethodPost, "/push/apns/devices", body, user, pass, nil)
	}
	if r := post(`{"token":"`+tokenA+`","environment":"production","deviceClientId":"x"}`, "", ""); r.status != http.StatusUnauthorized {
		t.Fatalf("no sign-in: %d", r.status)
	}
	for _, c := range [][2]string{
		{`{"token":"xyz","environment":"production","deviceClientId":"x"}`, "invalidToken"},
		{`{"token":"` + strings.Repeat("ab", 101) + `","environment":"production","deviceClientId":"x"}`, "invalidToken"},
		{`{"token":"` + tokenA + `","environment":"staging","deviceClientId":"x"}`, "invalidEnvironment"},
		{`{"token":"` + tokenA + `","environment":"sandbox","deviceClientId":"x"}`, "invalidEnvironment"},
		{`{"token":"` + tokenA + `","environment":"production","deviceClientId":""}`, "invalidDeviceClientId"},
		{`[1]`, "invalidArguments"},
	} {
		if r := post(c[0], userOne, passOne); r.status != http.StatusBadRequest || r.json(t)["type"] != c[1] || r.json(t)["description"] == "" {
			t.Errorf("%s: %d %s, want 400 %s", c[0], r.status, r.body, c[1])
		}
	}

	// 10 registrations an hour, 16 devices.
	token := func(i int) string { return fmt.Sprintf("%064x", i+1) }
	for i := range 10 {
		if status, _ := register(t, ts, userOne, passOne, token(i), fmt.Sprint("install-", i)); status != http.StatusCreated {
			t.Fatalf("registration %d: %d", i, status)
		}
	}
	if r := post(`{"token":"`+token(10)+`","environment":"production","deviceClientId":"install-10"}`, userOne, passOne); r.status != http.StatusTooManyRequests || r.json(t)["type"] != "rateLimit" {
		t.Fatalf("the 11th registration in an hour: %d %s", r.status, r.body)
	}
	advance(time.Hour)
	for i := 10; i < 16; i++ {
		if status, _ := register(t, ts, userOne, passOne, token(i), fmt.Sprint("install-", i)); status != http.StatusCreated {
			t.Fatalf("registration %d: %d", i, status)
		}
	}
	if r := post(`{"token":"`+token(16)+`","environment":"production","deviceClientId":"install-16"}`, userOne, passOne); r.status != http.StatusConflict || r.json(t)["type"] != "tooManyDevices" {
		t.Fatalf("the 17th device: %d %s", r.status, r.body)
	}
	// The same token under a new install id replaces the old record instead of adding one.
	if status, _ := register(t, ts, userOne, passOne, token(0), "install-new"); status != http.StatusCreated {
		t.Fatalf("a reinstall: %d", status)
	}
	ts.apns.fileMu.Lock()
	file, _ := ts.apns.load(mbOne)
	ts.apns.fileMu.Unlock()
	if len(file.Devices) != 16 {
		t.Fatalf("%d devices after a reinstall, want 16", len(file.Devices))
	}
	for _, dev := range file.Devices {
		if dev.Secret == "" || len(dev.Secret) != 64 || strings.Contains(string(apnsJSON(t, file)), `"deviceSecret"`) {
			t.Fatalf("the secret is not kept as its hash: %+v", dev)
		}
	}
}

func apnsJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAPNsSubscriptionAndDeviceRefusals(t *testing.T) {
	ts, f := apnsSetup(t)
	_, two := register(t, ts, userTwo, passTwo, tokenB, "install-two")
	_, one := register(t, ts, userOne, passOne, tokenA, "install-one")

	invalidURL := func(res map[string]any) bool {
		se, ok := res["notCreated"].(map[string]any)["a"].(map[string]any)
		return ok && se["type"] == "invalidProperties"
	}
	// Another account's device, a device id that was never given, and keys on a relay address.
	if res := subscribe(t, ts, two.URL); !invalidURL(res) {
		t.Fatalf("another account's device: %v", res)
	}
	if res := subscribe(t, ts, strings.TrimSuffix(one.URL, one.ID)+"AAAAAAAAAAAAAAAAAAAAAA"); !invalidURL(res) {
		t.Fatalf("an unknown device: %v", res)
	}
	if res := subscribe(t, ts, one.URL+"/verification"); !invalidURL(res) {
		t.Fatalf("a longer relay path: %v", res)
	}
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"x","url":"`+one.URL+`","keys":{"p256dh":"BAAA","auth":"AAAA"}}}}`)
	if !invalidURL(res) {
		t.Fatalf("keys on a relay address: %v", res)
	}
	// With the relay alone, an address that is not the relay's is refused (no web push key).
	if res := subscribe(t, ts, "https://push.example.com/x"); !invalidURL(res) {
		t.Fatalf("a web push address without web push: %v", res)
	}

	// The device routes: a wrong secret, no bearer, an unknown device.
	wrong := strings.Repeat("A", 43)
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		path := "/push/apns/d/" + one.ID
		if method == http.MethodGet {
			path += "/verification"
		}
		if r := ts.call(t, method, path, "", "", "", bearer(wrong)); r.status != http.StatusUnauthorized {
			t.Errorf("%s with a wrong secret: %d", method, r.status)
		}
		if r := ts.call(t, method, path, "", userOne, passOne, nil); r.status != http.StatusUnauthorized {
			t.Errorf("%s with HTTP Basic: %d", method, r.status)
		}
		if r := ts.call(t, method, path, "", "", "", map[string]string{"Authorization": "Bearer " + one.Secret, "X-Forwarded-Proto": ""}); r.status != http.StatusForbidden {
			t.Errorf("%s over plain http: %d", method, r.status)
		}
	}
	if r := ts.call(t, http.MethodDelete, "/push/apns/d/AAAAAAAAAAAAAAAAAAAAAA", "", "", "", bearer(wrong)); r.status != http.StatusNoContent {
		t.Errorf("DELETE of an unknown device: %d", r.status)
	}
	if _, _, err := ts.apns.device(one.ID); err != nil {
		t.Fatalf("a refused DELETE removed the device: %v", err)
	}
	f.quiet(t, 100*time.Millisecond)
}

// APNs calling a token gone removes the device, and the dispatcher drops the subscription.
func TestAPNsGoneRemovesTheDevice(t *testing.T) {
	ts, f := apnsSetup(t)
	h := ts.handle(t, mbOne)
	_, d := register(t, ts, userOne, passOne, tokenA, "install-1")
	id := subscribe(t, ts, d.URL)["created"].(map[string]any)["a"].(map[string]any)["id"].(string)
	_, code := fetchCode(t, ts, d)
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)

	f.setErr(fmt.Errorf("%w: %w", push.ErrGone, &apns.Error{Status: 410, Reason: "Unregistered"}))
	appendMsg(t, h, h.Inbox(), 0)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, err := ts.apns.device(d.ID)
		list := pushCall(t, ts, "PushSubscription/get", `{}`)["list"]
		if err != nil && asJSON(list) == "[]" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 410: device %v, subscriptions %v", err, list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if logs := ts.logs.String(); strings.Contains(logs, tokenA) || !strings.Contains(logs, "gone at APNs") {
		t.Fatalf("logs: %s", logs)
	}
}

// Every unseen mail that comes is an alert with the Inbox's count now, even when the count the relay last sent is
// higher (a stale badge); mail read is the badge alone; mail that came in seen is never "New mail" later.
func TestAPNsAlertForEveryNewMail(t *testing.T) {
	ts, f := apnsSetup(t)
	h := ts.handle(t, mbOne)
	_, d := register(t, ts, userOne, passOne, tokenA, "install-1")
	id := subscribe(t, ts, d.URL)["created"].(map[string]any)["a"].(map[string]any)["id"].(string)
	_, code := fetchCode(t, ts, d)
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	isAlert := func(n apns.Notification, badge int) bool {
		want := fmt.Sprintf(`{"aps":{"alert":{"title":"Mailkern","body":"New mail"},"badge":%d,"sound":"default","thread-id":"new-mail"}}`, badge)
		return string(n.Payload) == want && n.PushType == "alert" && n.Priority == 10 && n.CollapseID == ""
	}

	appendMsg(t, h, h.Inbox(), 0)
	if n := f.next(t); !isAlert(n, 1) {
		t.Fatalf("first mail: %+v %s", n, n.Payload)
	}

	// The relay last said 5 (the phone's badge went stale): a new mail is still an alert, with the count now.
	in, err := ts.apns.inbox(mbOne)
	if err != nil {
		t.Fatal(err)
	}
	five := 5
	ts.apns.keep(mbOne, d.ID, &five, apnsMark{UIDValidity: in.UIDValidity, UIDNext: in.UIDNext})
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := f.next(t); !isAlert(n, 2) {
		t.Fatalf("a mail under a stale badge: %+v %s", n, n.Payload)
	}

	// Read: the badge alone, at the lower priority.
	if _, err := h.AddFlags(h.Inbox(), m.UID, store.FlagSeen); err != nil {
		t.Fatal(err)
	}
	if n := f.next(t); string(n.Payload) != `{"aps":{"badge":1}}` || n.Priority != 5 || n.CollapseID != "" {
		t.Fatalf("read: %+v %s", n, n.Payload)
	}

	// Mail that comes in seen: nothing; made unseen later it is a count, not new mail.
	seen, err := h.Append(h.Inbox(), strings.NewReader("Subject: y\r\n\r\ny\r\n"), time.Now(), store.FlagSeen, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.quiet(t, 400*time.Millisecond)
	if _, err := h.SetFlags(h.Inbox(), seen.UID, 0, nil); err != nil {
		t.Fatal(err)
	}
	if n := f.next(t); string(n.Payload) != `{"aps":{"badge":2}}` || n.Priority != 5 {
		t.Fatalf("made unseen: %+v %s", n, n.Payload)
	}

	// The device record keeps the count and the mark, and the log says the badge it sent.
	_, dev, err := ts.apns.device(d.ID)
	if err != nil || dev.Badge == nil || *dev.Badge != 2 || dev.Inbox == nil || dev.Inbox.UIDNext != seen.UID+1 {
		t.Fatalf("the device record: %v %+v %+v", err, dev.Badge, dev.Inbox)
	}
	if logs := ts.logs.String(); !strings.Contains(logs, `"kind":"alert","badge":2`) || !strings.Contains(logs, `"kind":"badge","badge":1`) {
		t.Fatalf("logs: %s", logs)
	}
}

// With web push on as well, a relay address goes to the relay and a browser's address to web push; a relay address
// the relay refuses never falls through to web push.
func TestAPNsRelayBeforeWebPush(t *testing.T) {
	ts := newTestServer(t, nil)
	priv, pub, err := webpush.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	e := newPushEndpoint(t, pub)
	key, _ := webpush.ParsePrivateKey(priv)
	pool := x509.NewCertPool()
	pool.AddCert(e.srv.Certificate())
	wp, err := webpush.New(webpush.Config{PrivateKey: key, Subject: "mailto:postmaster@example.com", AllowPrivateAddresses: true, RootCAs: pool})
	if err != nil {
		t.Fatal(err)
	}
	ts.SetPush(push.Mux{wp}, wp.PublicKey())
	f := newFakeSender()
	ts.SetAPNs(f, false)
	ts.push.interval.Store(int64(100 * time.Millisecond))
	ts.push.backoff.Store(int64(6 * time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go ts.RunPush(ctx)

	_, d := register(t, ts, userOne, passOne, tokenA, "install-1")
	if res := subscribe(t, ts, d.URL); res["created"] == nil {
		t.Fatalf("relay address: %v", res)
	}
	fetchCode(t, ts, d)
	createSub(t, ts, e, "") // a browser's subscription still goes to web push

	_, two := register(t, ts, userTwo, passTwo, tokenB, "install-two")
	if res := subscribe(t, ts, two.URL); res["created"] != nil {
		t.Fatalf("another account's relay address was taken: %v", res)
	}
	e.mu.Lock()
	posts := e.posts
	e.mu.Unlock()
	if posts != 1 {
		t.Fatalf("%d posts at the web push service, want 1 (the browser's verification)", posts)
	}
	if r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil); !strings.Contains(string(r.body), pub) {
		t.Fatalf("the web push key is gone from the session: %s", r.body)
	}
}

// After a restart the relay finds its devices in the store.
func TestAPNsDevicesFoundAfterRestart(t *testing.T) {
	ts, _ := apnsSetup(t)
	_, d := register(t, ts, userOne, passOne, tokenA, "install-1")
	fresh := &apnsRelay{s: ts.Server, index: map[string]store.Mailbox{}, codes: map[string]apnsCode{},
		regs: map[store.Mailbox][]time.Time{}, buckets: map[string]*apnsBucket{}}
	mb, dev, err := fresh.device(d.ID)
	if err != nil || mb != mbOne || dev.Token != tokenA || dev.Secret != secretHash(d.Secret) {
		t.Fatalf("after a restart: %v %v %+v", err, mb, dev)
	}
}

func TestAPNsRateLimitPerDevice(t *testing.T) {
	ts, _ := apnsSetup(t)
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	ts.push.setNow(func() time.Time { return now })
	for i := range apnsBurst {
		if _, ok := ts.apns.allow("dev-a"); !ok {
			t.Fatalf("notification %d refused within the burst", i)
		}
	}
	wait, ok := ts.apns.allow("dev-a")
	if ok || wait != apnsRefill {
		t.Fatalf("past the burst: %v %v, want a wait of %v", ok, wait, apnsRefill)
	}
	if _, ok := ts.apns.allow("dev-b"); !ok {
		t.Fatal("another device was limited")
	}
	now = now.Add(apnsRefill)
	if _, ok := ts.apns.allow("dev-a"); !ok {
		t.Fatal("no notification after the refill")
	}
	if _, ok := ts.apns.allow("dev-a"); ok {
		t.Fatal("two notifications after one refill")
	}
}

func TestAPNsOff(t *testing.T) {
	ts := newTestServer(t, nil)
	if r := ts.call(t, http.MethodPost, "/push/apns/devices", `{}`, userOne, passOne, nil); r.status != http.StatusNotFound {
		t.Fatalf("register without the relay: %d", r.status)
	}
	if r := ts.call(t, http.MethodDelete, "/push/apns/d/AAAAAAAAAAAAAAAAAAAAAA", "", "", "", bearer(strings.Repeat("A", 43))); r.status != http.StatusNotFound {
		t.Fatalf("delete without the relay: %d", r.status)
	}
}
