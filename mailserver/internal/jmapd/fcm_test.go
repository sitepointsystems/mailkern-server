// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/fcm"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The relay's FCM half (#1504) runs against fakeFCM: no test reaches Google.

const (
	fcmTokenA = "cAbC-123_x:APA91bExample-Token_One"
	fcmTokenB = "dEfG-456_y:APA91bExample-Token_Two"
)

type fakeFCM struct {
	mu   sync.Mutex
	err  error
	msgs chan fcm.Message
}

func newFakeFCM() *fakeFCM { return &fakeFCM{msgs: make(chan fcm.Message, 64)} }

func (f *fakeFCM) Send(_ context.Context, m fcm.Message) error {
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err == nil {
		f.msgs <- m
	}
	return err
}

func (f *fakeFCM) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

func (f *fakeFCM) next(t *testing.T) fcm.Message {
	t.Helper()
	select {
	case m := <-f.msgs:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no FCM message")
		return fcm.Message{}
	}
}

func (f *fakeFCM) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case m := <-f.msgs:
		t.Fatalf("unexpected FCM message %+v", m.Data)
	case <-time.After(d):
	}
}

// relaySetup is a server with the relay for FCM and, when both, APNs as well; its dispatcher runs.
func relaySetup(t *testing.T, both bool) (*testServer, *fakeFCM, *fakeSender) {
	t.Helper()
	ts := newTestServer(t, nil)
	f := newFakeFCM()
	ts.SetFCM(f)
	var a *fakeSender
	if both {
		a = newFakeSender()
		ts.SetAPNs(a, false)
	}
	ts.push.interval.Store(int64(100 * time.Millisecond))
	ts.push.backoff.Store(int64(6 * time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go ts.RunPush(ctx)
	return ts, f, a
}

func registerFCM(t *testing.T, ts *testServer, user, pass, token, clientID string) (int, registered) {
	t.Helper()
	body := fmt.Sprintf(`{"token":%q,"deviceClientId":%q}`, token, clientID)
	r := ts.call(t, http.MethodPost, "/push/fcm/devices", body, user, pass, nil)
	var d registered
	if r.status < 300 {
		if err := json.Unmarshal(r.body, &d); err != nil {
			t.Fatalf("%v: %s", err, r.body)
		}
	}
	return r.status, d
}

// fetchCodeAt asks for the verification code under a platform's prefix, until it has come.
func fetchCodeAt(t *testing.T, ts *testServer, prefix string, d registered) (string, string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := ts.call(t, http.MethodGet, prefix+d.ID+"/verification", "", "", "", bearer(d.Secret))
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

// subscribeVerified subscribes a device's url and verifies it through the relay.
func subscribeVerified(t *testing.T, ts *testServer, prefix string, d registered, clientID string) string {
	t.Helper()
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"`+clientID+`","url":"`+d.URL+`","types":["Email"]}}}`)
	created, ok := res["created"].(map[string]any)["a"].(map[string]any)
	if !ok {
		t.Fatalf("not created: %v", res)
	}
	id := created["id"].(string)
	sid, code := fetchCodeAt(t, ts, prefix, d)
	if sid != id {
		t.Fatalf("the code is for %q, not %q", sid, id)
	}
	res = pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	if _, ok := res["updated"].(map[string]any)[id]; !ok {
		t.Fatalf("verify: %v", res)
	}
	return id
}

func wantFCM(t *testing.T, m fcm.Message, token, typ, count, priority string) {
	t.Helper()
	if m.Token != token || len(m.Data) != 2 || m.Data["type"] != typ || m.Data["count"] != count || m.Priority != priority ||
		m.CollapseKey != "new-mail" || m.TTL != 24*time.Hour {
		t.Fatalf("message %+v, want %s %s %s to %s", m, typ, count, priority, token)
	}
}

// The contract end to end, with FCM alone: register, register again, subscribe, verify, the two message types, the
// same count, and sign-out.
func TestFCMRelayFlow(t *testing.T) {
	ts, f, _ := relaySetup(t, false)
	h := ts.handle(t, mbOne)

	status, first := registerFCM(t, ts, userOne, passOne, fcmTokenA, "android-1")
	if status != http.StatusCreated || len(first.ID) != 22 || len(first.Secret) != 43 || first.URL != "https://"+strings.TrimPrefix(ts.url, "http://")+"/push/fcm/d/"+first.ID {
		t.Fatalf("register: %d %+v", status, first)
	}
	status, d := registerFCM(t, ts, userOne, passOne, fcmTokenB, "android-1")
	if status != http.StatusOK || d.ID != first.ID || d.URL != first.URL || d.Secret == first.Secret {
		t.Fatalf("register again: %d %+v", status, d)
	}
	_, dev, err := ts.apns.device(d.ID)
	if err != nil || dev.Platform != "fcm" || dev.Token != fcmTokenB || dev.Environment != "" {
		t.Fatalf("the record: %v %+v", err, dev)
	}

	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"android-1","url":"`+d.URL+`","types":["Email"]}}}`)
	id := res["created"].(map[string]any)["a"].(map[string]any)["id"].(string)
	_, code := fetchCodeAt(t, ts, "/push/fcm/d/", d)
	if r := ts.call(t, http.MethodGet, "/push/fcm/d/"+d.ID+"/verification", "", "", "", bearer(d.Secret)); r.status != http.StatusNotFound || r.json(t)["type"] != "notYet" {
		t.Fatalf("the code is fetched once: %d %s", r.status, r.body)
	}
	f.quiet(t, 200*time.Millisecond) // the verification went to the relay, not to the phone
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)

	// New mail: new-mail at HIGH with the count, and nothing of the message.
	appendMsg(t, h, h.Inbox(), 0)
	wantFCM(t, f.next(t), fcmTokenB, "new-mail", "1", fcm.PriorityHigh)
	m, err := h.Append(h.Inbox(), strings.NewReader("From: someone@example.org\r\nSubject: Secret plans\r\n\r\nThe body.\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantFCM(t, f.next(t), fcmTokenB, "new-mail", "2", fcm.PriorityHigh)

	// Read: the count at NORMAL.
	if _, err := h.AddFlags(h.Inbox(), m.UID, store.FlagSeen); err != nil {
		t.Fatal(err)
	}
	wantFCM(t, f.next(t), fcmTokenB, "count", "1", fcm.PriorityNormal)

	// The same count: nothing.
	appendMsg(t, h, h.Inbox(), store.FlagSeen)
	f.quiet(t, 400*time.Millisecond)

	// Sign-out: 204 twice, and the subscription is gone.
	for range 2 {
		if r := ts.call(t, http.MethodDelete, "/push/fcm/d/"+d.ID, "", "", "", bearer(d.Secret)); r.status != http.StatusNoContent {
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
	for _, secret := range []string{fcmTokenA, fcmTokenB, first.Secret, d.Secret, code, d.ID} {
		if strings.Contains(logs, secret) {
			t.Fatalf("the logs hold %q", secret)
		}
	}
	for _, want := range []string{`"device":"` + d.ID[:8] + `"`, "fcm device registered", "fcm notification sent", `"kind":"new-mail","count":2`, `"kind":"count","count":1`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("the logs lack %s: %s", want, logs)
		}
	}
}

// An iOS and an Android device on one account each get their own kind of message; each is reached only under its
// own prefix.
func TestRelayMixedDevices(t *testing.T) {
	ts, f, a := relaySetup(t, true)
	h := ts.handle(t, mbOne)
	_, ios := register(t, ts, userOne, passOne, tokenA, "ios-1")
	_, android := registerFCM(t, ts, userOne, passOne, fcmTokenA, "android-1")
	if !strings.Contains(ios.URL, "/push/apns/d/") || !strings.Contains(android.URL, "/push/fcm/d/") {
		t.Fatalf("the urls: %s %s", ios.URL, android.URL)
	}

	// Each id under the other platform's prefix: no such device, and its secret does not help.
	for _, c := range []struct {
		prefix string
		d      registered
	}{{"/push/fcm/d/", ios}, {"/push/apns/d/", android}} {
		if r := ts.call(t, http.MethodGet, c.prefix+c.d.ID+"/verification", "", "", "", bearer(c.d.Secret)); r.status != http.StatusNotFound || r.json(t)["type"] != "notFound" {
			t.Fatalf("%s%s: %d %s", c.prefix, c.d.ID, r.status, r.body)
		}
		if r := ts.call(t, http.MethodDelete, c.prefix+c.d.ID, "", "", "", bearer(c.d.Secret)); r.status != http.StatusNoContent {
			t.Fatalf("DELETE %s%s: %d", c.prefix, c.d.ID, r.status)
		}
		if _, _, err := ts.apns.device(c.d.ID); err != nil {
			t.Fatalf("a DELETE under the other prefix removed the device: %v", err)
		}
		host := "https://" + strings.TrimPrefix(ts.url, "http://")
		res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"x","url":"`+host+c.prefix+c.d.ID+`","types":["Email"]}}}`)
		if se, ok := res["notCreated"].(map[string]any)["a"].(map[string]any); !ok || se["type"] != "invalidProperties" {
			t.Fatalf("a subscription to %s%s: %v", c.prefix, c.d.ID, res)
		}
	}

	subscribeVerified(t, ts, "/push/apns/d/", ios, "ios-1")
	subscribeVerified(t, ts, "/push/fcm/d/", android, "android-1")
	appendMsg(t, h, h.Inbox(), 0)
	n := a.next(t)
	if n.Token != tokenA || !strings.Contains(string(n.Payload), `"badge":1`) {
		t.Fatalf("the iOS device: %+v %s", n, n.Payload)
	}
	wantFCM(t, f.next(t), fcmTokenA, "new-mail", "1", fcm.PriorityHigh)
	a.quiet(t, 200*time.Millisecond)
	f.quiet(t, 50*time.Millisecond)
}

// The limits are shared: 16 devices an account, iOS and Android together.
func TestRelaySharedLimits(t *testing.T) {
	ts, _, _ := relaySetup(t, true)
	clk := time.Now()
	var mu sync.Mutex
	ts.push.setNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clk
	})
	for i := range 16 {
		if i == 10 {
			mu.Lock()
			clk = clk.Add(time.Hour) // past the 10 registrations an hour
			mu.Unlock()
		}
		var status int
		if i%2 == 0 {
			status, _ = register(t, ts, userOne, passOne, fmt.Sprintf("%064x", i+1), fmt.Sprint("ios-", i))
		} else {
			status, _ = registerFCM(t, ts, userOne, passOne, fmt.Sprint("fcm-token-", i), fmt.Sprint("android-", i))
		}
		if status != http.StatusCreated {
			t.Fatalf("device %d: %d", i, status)
		}
	}
	for _, r := range []reply{
		ts.call(t, http.MethodPost, "/push/fcm/devices", `{"token":"fcm-token-16","deviceClientId":"android-16"}`, userOne, passOne, nil),
		ts.call(t, http.MethodPost, "/push/apns/devices", `{"token":"`+fmt.Sprintf("%064x", 17)+`","environment":"production","deviceClientId":"ios-16"}`, userOne, passOne, nil),
	} {
		if r.status != http.StatusConflict || r.json(t)["type"] != "tooManyDevices" {
			t.Fatalf("the 17th device: %d %s", r.status, r.body)
		}
	}
}

// FCM calling a token gone removes the device and its subscription; a refusal leaves both.
func TestFCMGoneAndRefused(t *testing.T) {
	ts, f, _ := relaySetup(t, false)
	h := ts.handle(t, mbOne)
	_, d := registerFCM(t, ts, userOne, passOne, fcmTokenA, "android-1")
	sid := subscribeVerified(t, ts, "/push/fcm/d/", d, "android-1")

	f.setErr(fmt.Errorf("%w: %w", push.ErrRefused, &fcm.Error{Status: 400, Code: "INVALID_ARGUMENT"}))
	appendMsg(t, h, h.Inbox(), 0)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(ts.logs.String(), "fcm notification refused") {
		if time.Now().After(deadline) {
			t.Fatal("the refusal was not logged")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	if _, _, err := ts.apns.device(d.ID); err != nil {
		t.Fatalf("a refusal removed the device: %v", err)
	}
	if list := asJSON(pushCall(t, ts, "PushSubscription/get", `{}`)["list"]); !strings.Contains(list, sid) {
		t.Fatalf("a refusal removed the subscription: %s", list)
	}
	// Once FCM takes messages again, the device gets the count it missed.
	f.setErr(nil)
	appendMsg(t, h, h.Inbox(), 0)
	wantFCM(t, f.next(t), fcmTokenA, "new-mail", "2", fcm.PriorityHigh)
	if err := ts.call(t, http.MethodDelete, "/push/fcm/d/"+d.ID, "", "", "", bearer(d.Secret)); err.status != http.StatusNoContent {
		t.Fatalf("sign-out: %d", err.status)
	}

	f.setErr(fmt.Errorf("%w: %w", push.ErrGone, &fcm.Error{Status: 404, Code: "UNREGISTERED"}))
	_, d2 := registerFCM(t, ts, userOne, passOne, fcmTokenB, "android-2")
	sid2 := subscribeVerified(t, ts, "/push/fcm/d/", d2, "android-2")
	appendMsg(t, h, h.Inbox(), 0)
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, _, err := ts.apns.device(d2.ID)
		list := asJSON(pushCall(t, ts, "PushSubscription/get", `{}`)["list"])
		if err != nil && !strings.Contains(list, sid2) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after UNREGISTERED: device %v, subscriptions %s", err, list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if logs := ts.logs.String(); strings.Contains(logs, fcmTokenA) || strings.Contains(logs, fcmTokenB) || !strings.Contains(logs, "gone at FCM") {
		t.Fatalf("logs: %s", logs)
	}
}

// The relay with the real FCM client against a fake FCM endpoint (#1957): a message FCM does not take for now (503,
// 429, 401) is sent again until it arrives, the same each time and with a new access token after the 401; a dead
// token is tried once and removes the device and its subscription.
func TestFCMRetryEndToEnd(t *testing.T) {
	type post struct{ path, auth, body string }
	var (
		mu     sync.Mutex
		tokens int
		posts  []post
	)
	const unregistered = `{"error":{"code":404,"status":"NOT_FOUND","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/token" {
			tokens++
			_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","expires_in":3599,"token_type":"Bearer"}`, tokens)
			return
		}
		body, _ := io.ReadAll(r.Body)
		posts = append(posts, post{r.Method + " " + r.URL.Path, r.Header.Get("Authorization"), string(body)})
		switch len(posts) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		case 3:
			w.WriteHeader(http.StatusUnauthorized)
		case 4:
			_, _ = io.WriteString(w, `{"name":"projects/example-mail/messages/0:1"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, unregistered)
		}
	}))
	defer google.Close()
	sent := func() []post {
		mu.Lock()
		defer mu.Unlock()
		return append([]post(nil), posts...)
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	client, err := fcm.New(fcm.Config{Host: google.URL, TokenURL: google.URL + "/token", Account: &fcm.ServiceAccount{
		ProjectID: "example-mail", ClientEmail: "relay@example.com", TokenURI: fcm.TokenURI, Key: key}})
	if err != nil {
		t.Fatal(err)
	}
	ts, _, _ := relaySetup(t, false)
	ts.SetFCM(client)
	h := ts.handle(t, mbOne)
	_, d := registerFCM(t, ts, userOne, passOne, fcmTokenA, "android-1")
	sid := subscribeVerified(t, ts, "/push/fcm/d/", d, "android-1")

	appendMsg(t, h, h.Inbox(), 0)
	waitFor(t, func() bool { return strings.Contains(ts.logs.String(), "fcm notification sent") })
	time.Sleep(300 * time.Millisecond) // delivered: not sent again
	got := sent()
	if len(got) != 4 {
		t.Fatalf("%d posts, want 4 (503, 429, 401, 200)", len(got))
	}
	want := `{"message":{"token":"` + fcmTokenA + `","data":{"count":"1","type":"new-mail"},"android":{"priority":"HIGH","collapse_key":"new-mail","ttl":"86400s"}}}`
	for i, auth := range []string{"Bearer access-1", "Bearer access-1", "Bearer access-1", "Bearer access-2"} {
		if got[i] != (post{"POST /v1/projects/example-mail/messages:send", auth, want}) {
			t.Fatalf("post %d: %+v, want %s with %s", i+1, got[i], want, auth)
		}
	}
	if _, _, err := ts.apns.device(d.ID); err != nil {
		t.Fatalf("a temporary failure removed the device: %v", err)
	}
	if list := asJSON(pushCall(t, ts, "PushSubscription/get", `{}`)["list"]); !strings.Contains(list, sid) {
		t.Fatalf("a temporary failure removed the subscription: %s", list)
	}

	appendMsg(t, h, h.Inbox(), 0)
	waitFor(t, func() bool {
		_, _, err := ts.apns.device(d.ID)
		return err != nil && asJSON(pushCall(t, ts, "PushSubscription/get", `{}`)["list"]) == "[]"
	})
	appendMsg(t, h, h.Inbox(), 0)
	time.Sleep(300 * time.Millisecond)
	if n := len(sent()); n != 5 {
		t.Fatalf("%d posts, want 5: a dead token is tried once", n)
	}
}

func TestFCMRegistrationRefusals(t *testing.T) {
	ts, _, _ := relaySetup(t, false)
	post := func(body, user, pass string) reply {
		return ts.call(t, http.MethodPost, "/push/fcm/devices", body, user, pass, nil)
	}
	if r := post(`{"token":"`+fcmTokenA+`","deviceClientId":"x"}`, "", ""); r.status != http.StatusUnauthorized {
		t.Fatalf("no sign-in: %d", r.status)
	}
	for _, c := range [][2]string{
		{`{"token":"","deviceClientId":"x"}`, "invalidToken"},
		{`{"token":"has space","deviceClientId":"x"}`, "invalidToken"},
		{`{"token":"slash/no","deviceClientId":"x"}`, "invalidToken"},
		{`{"token":"` + strings.Repeat("A", 513) + `","deviceClientId":"x"}`, "invalidToken"},
		{`{"token":"` + fcmTokenA + `","deviceClientId":""}`, "invalidDeviceClientId"},
		{`[1]`, "invalidArguments"},
	} {
		if r := post(c[0], userOne, passOne); r.status != http.StatusBadRequest || r.json(t)["type"] != c[1] || r.json(t)["description"] == "" {
			t.Errorf("%s: %d %s, want 400 %s", c[0], r.status, r.body, c[1])
		}
	}
	// The token is kept as sent, not lower-cased; an environment, which FCM has none of, is ignored.
	if status, d := registerFCM(t, ts, userOne, passOne, "MiXeD:Case_Token-1", "x"); status != http.StatusCreated {
		t.Fatalf("a mixed-case token: %d", status)
	} else if _, dev, _ := ts.apns.device(d.ID); dev.Token != "MiXeD:Case_Token-1" {
		t.Fatalf("the token was changed: %q", dev.Token)
	}
	// With FCM alone, the APNs routes are off.
	if r := ts.call(t, http.MethodPost, "/push/apns/devices", `{"token":"`+tokenA+`","environment":"production","deviceClientId":"y"}`, userOne, passOne, nil); r.status != http.StatusNotFound {
		t.Fatalf("APNs register with FCM alone: %d", r.status)
	}
}

func TestFCMOff(t *testing.T) {
	ts, _ := apnsSetup(t) // APNs alone
	if r := ts.call(t, http.MethodPost, "/push/fcm/devices", `{"token":"`+fcmTokenA+`","deviceClientId":"x"}`, userOne, passOne, nil); r.status != http.StatusNotFound {
		t.Fatalf("register with FCM off: %d", r.status)
	}
	if r := ts.call(t, http.MethodGet, "/push/fcm/d/AAAAAAAAAAAAAAAAAAAAAA/verification", "", "", "", bearer(strings.Repeat("A", 43))); r.status != http.StatusNotFound {
		t.Fatalf("verification with FCM off: %d", r.status)
	}
	if r := ts.call(t, http.MethodDelete, "/push/fcm/d/AAAAAAAAAAAAAAAAAAAAAA", "", "", "", bearer(strings.Repeat("A", 43))); r.status != http.StatusNotFound {
		t.Fatalf("delete with FCM off: %d", r.status)
	}
	// An FCM relay address is the relay's, and refused, never web push's.
	host := "https://" + strings.TrimPrefix(ts.url, "http://")
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"x","url":"`+host+`/push/fcm/d/AAAAAAAAAAAAAAAAAAAAAA","types":["Email"]}}}`)
	if se, ok := res["notCreated"].(map[string]any)["a"].(map[string]any); !ok || se["type"] != "invalidProperties" {
		t.Fatalf("an FCM address with FCM off: %v", res)
	}
	none := newTestServer(t, nil)
	if r := none.call(t, http.MethodPost, "/push/fcm/devices", `{}`, userOne, passOne, nil); r.status != http.StatusNotFound {
		t.Fatalf("register without the relay: %d", r.status)
	}
}

// An iOS record stored before the platform field (none in the file) is still APNs, and gets APNs notifications.
func TestRelayOldIOSRecord(t *testing.T) {
	ts, f, a := relaySetup(t, true)
	h := ts.handle(t, mbOne)
	_, ios := register(t, ts, userOne, passOne, tokenA, "ios-1")
	// The record as the relay before #1504 wrote it: the same fields, and no platform.
	old := fmt.Sprintf(`{"version":1,"devices":[{"id":%q,"secret":%q,"token":%q,"environment":"production","deviceClientId":"ios-1","created":"2026-12-18T09:00:00Z"}]}`,
		ios.ID, secretHash(ios.Secret), tokenA)
	if err := ts.store.WriteSetting(mbOne, apnsSetting, []byte(old)); err != nil {
		t.Fatal(err)
	}
	subscribeVerified(t, ts, "/push/apns/d/", ios, "ios-1")
	appendMsg(t, h, h.Inbox(), 0)
	if n := a.next(t); n.Token != tokenA || !strings.Contains(string(n.Payload), `"New mail"`) {
		t.Fatalf("the old record: %+v %s", n, n.Payload)
	}
	f.quiet(t, 200*time.Millisecond)
	data, err := ts.store.ReadSetting(mbOne, apnsSetting)
	if err != nil || strings.Contains(string(data), `"platform"`) {
		t.Fatalf("an APNs record names a platform: %v %s", err, data)
	}
}
