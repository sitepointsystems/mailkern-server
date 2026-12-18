// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/webpush"
)

// pushEndpoint is a local push service with a browser behind it: it checks the VAPID token, decrypts each message
// and hands it on. status, when set, answers instead.
type pushEndpoint struct {
	srv   *httptest.Server
	ua    *ecdh.PrivateKey
	auth  []byte
	vapid []byte
	msgs  chan map[string]any
	mu    sync.Mutex
	posts int
	// status answers a message with a status other than 201 (by the message's @type); nil or 0: 201.
	status func(typ string) int
}

func newPushEndpoint(t *testing.T, vapidPub string) *pushEndpoint {
	t.Helper()
	e := &pushEndpoint{auth: make([]byte, 16), msgs: make(chan map[string]any, 64)}
	e.vapid, _ = base64.RawURLEncoding.DecodeString(vapidPub)
	e.ua, _ = ecdh.P256().GenerateKey(rand.Reader)
	_, _ = rand.Read(e.auth)
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.posts++
		status := e.status
		e.mu.Unlock()
		tok := strings.TrimPrefix(strings.SplitN(r.Header.Get("Authorization"), ",", 2)[0], "vapid t=")
		if _, err := webpush.VerifyJWT(tok, e.vapid); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		plain, err := webpush.Decrypt(e.ua, e.auth, body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var msg map[string]any
		if json.Unmarshal(plain, &msg) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if status != nil {
			if c := status(fmt.Sprint(msg["@type"])); c != 0 && c != http.StatusCreated {
				w.WriteHeader(c)
				return
			}
		}
		msg["_ttl"] = r.Header.Get("TTL")
		e.msgs <- msg
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *pushEndpoint) setStatus(f func(string) int) {
	e.mu.Lock()
	e.status = f
	e.mu.Unlock()
}

func (e *pushEndpoint) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case m := <-e.msgs:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no push message")
		return nil
	}
}

func (e *pushEndpoint) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case m := <-e.msgs:
		t.Fatalf("unexpected push message %v", m)
	case <-time.After(d):
	}
}

// createJSON is a PushSubscription create for this endpoint's browser.
func (e *pushEndpoint) createJSON(extra string) string {
	enc := base64.RawURLEncoding
	return `{"deviceClientId":"browser-1","url":"` + e.srv.URL + `/push/abc","keys":{"p256dh":"` + enc.EncodeToString(e.ua.PublicKey().Bytes()) +
		`","auth":"` + enc.EncodeToString(e.auth) + `"}` + extra + `}`
}

// startPush gives the server a web push sender that trusts the endpoint's certificate, and runs the dispatcher.
func startPush(t *testing.T, ts *testServer, e *pushEndpoint, priv string) {
	t.Helper()
	key, err := webpush.ParsePrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(e.srv.Certificate())
	s, err := webpush.New(webpush.Config{PrivateKey: key, Subject: "mailto:postmaster@example.com", AllowPrivateAddresses: true, RootCAs: pool})
	if err != nil {
		t.Fatal(err)
	}
	ts.SetPush(s, s.PublicKey())
	ts.push.interval.Store(int64(200 * time.Millisecond))
	ts.push.backoff.Store(int64(6 * time.Millisecond))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go ts.RunPush(ctx)
}

// pushSetup is a server with push on and an endpoint for one@'s browser.
func pushSetup(t *testing.T) (*testServer, *pushEndpoint) {
	t.Helper()
	ts := newTestServer(t, nil)
	priv, pub, err := webpush.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	e := newPushEndpoint(t, pub)
	startPush(t, ts, e, priv)
	return ts, e
}

func pushCall(t *testing.T, ts *testServer, method, args string) map[string]any {
	t.Helper()
	status, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["`+method+`",`+args+`,"c"]]}`)
	r := responses(t, v)
	if status != 200 || len(r) != 1 {
		t.Fatalf("%d %v", status, v)
	}
	if r[0][0] == "error" {
		return map[string]any{"error": r[0][1]}
	}
	return r[0][1].(map[string]any)
}

// createSub creates a subscription and returns its id and the verification code the browser got.
func createSub(t *testing.T, ts *testServer, e *pushEndpoint, extra string) (string, string) {
	t.Helper()
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":`+e.createJSON(extra)+`}}`)
	created, ok := res["created"].(map[string]any)["a"].(map[string]any)
	if !ok {
		t.Fatalf("not created: %v", res)
	}
	id := created["id"].(string)
	v := e.next(t)
	if v["@type"] != "PushVerification" || v["pushSubscriptionId"] != id || v["verificationCode"] == "" || v["_ttl"] == "" {
		t.Fatalf("verification %v", v)
	}
	return id, v["verificationCode"].(string)
}

func TestPushOff(t *testing.T) {
	ts := newTestServer(t, nil)
	if got := pushCall(t, ts, "PushSubscription/get", `{}`); asJSON(got["list"]) != "[]" {
		t.Fatalf("%v", got)
	}
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":{"deviceClientId":"x","url":"https://push.example.com/x"}}}`)
	if res["notCreated"].(map[string]any)["a"].(map[string]any)["type"] != "forbidden" {
		t.Fatalf("%v", res)
	}
	r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil)
	if strings.Contains(string(r.body), CapPush) {
		t.Fatalf("push capability without push: %s", r.body)
	}
	if res := pushCall(t, ts, "PushSubscription/get", `{"accountId":"x"}`); res["error"].(map[string]any)["type"] != "invalidArguments" {
		t.Fatalf("accountId taken: %v", res)
	}
}

// The whole handshake, then StateChanges for what changed, merged within the interval, for the types asked for.
func TestPushSubscriptionFlow(t *testing.T) {
	ts, e := pushSetup(t)
	h := ts.handle(t, mbOne)
	a := acct(mbOne)

	r := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if key := r["capabilities"].(map[string]any)[CapPush].(map[string]any)["applicationServerKey"]; key != ts.push.appKey || key == "" {
		t.Fatalf("session capability %v", r["capabilities"])
	}

	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":`+e.createJSON(`,"expires":"2999-01-01T00:00:00Z"`)+`}}`)
	created := res["created"].(map[string]any)["a"].(map[string]any)
	id := created["id"].(string)
	exp, _ := time.Parse(time.RFC3339, created["expires"].(string))
	if d := time.Until(exp); d > maxPushExpiry || d < maxPushExpiry-time.Minute {
		t.Fatalf("expires %v not cut to the limit", exp)
	}
	v := e.next(t)
	code, _ := v["verificationCode"].(string)
	if v["@type"] != "PushVerification" || v["pushSubscriptionId"] != id || len(code) < 20 {
		t.Fatalf("verification %v", v)
	}

	got := pushCall(t, ts, "PushSubscription/get", `{"ids":null}`)
	obj := got["list"].([]any)[0].(map[string]any)
	if obj["id"] != id || obj["verificationCode"] != nil || obj["deviceClientId"] != "browser-1" || obj["types"] != nil || obj["url"] != nil || obj["keys"] != nil {
		t.Fatalf("get before verifying: %v", obj)
	}
	if res := pushCall(t, ts, "PushSubscription/get", `{"properties":["url"]}`); res["error"] == nil {
		t.Fatalf("url readable: %v", res)
	}

	// nothing is pushed before the handshake
	appendMsg(t, h, h.Inbox(), 0)
	e.quiet(t, 300*time.Millisecond)

	res = pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"wrong"}}}`)
	if se := res["notUpdated"].(map[string]any)[id].(map[string]any); se["type"] != "invalidProperties" {
		t.Fatalf("wrong code: %v", res)
	}
	res = pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	if _, ok := res["updated"].(map[string]any)[id]; !ok {
		t.Fatalf("right code: %v", res)
	}
	got = pushCall(t, ts, "PushSubscription/get", `{"ids":["`+id+`","nope"]}`)
	if got["list"].([]any)[0].(map[string]any)["verificationCode"] != code || asJSON(got["notFound"]) != `["nope"]` {
		t.Fatalf("get after verifying: %v", got)
	}

	// a change is pushed with the states that changed
	appendMsg(t, h, h.Inbox(), 0)
	m := e.next(t)
	changed := m["changed"].(map[string]any)[a].(map[string]any)
	if m["@type"] != "StateChange" || changed["Email"] != h.State() || changed["Identity"] != nil || m["_ttl"] != "86400" {
		t.Fatalf("state change %v", m)
	}

	// three quick changes become one message with the newest state, sent after the interval
	for range 3 {
		appendMsg(t, h, h.Inbox(), 0)
	}
	m = e.next(t)
	if m["changed"].(map[string]any)[a].(map[string]any)["Email"] != h.State() {
		// on a slow machine the interval since the last push may be over before the second append: the first
		// change then goes alone, and the other two are merged into the next message
		m = e.next(t)
	}
	if m["changed"].(map[string]any)[a].(map[string]any)["Email"] != h.State() {
		t.Fatalf("merged change %v, want state %s", m, h.State())
	}
	e.quiet(t, 400*time.Millisecond)

	// another mailbox's change is not pushed here
	other := ts.handle(t, mbTwo)
	appendMsg(t, other, other.Inbox(), 0)
	e.quiet(t, 300*time.Millisecond)

	// types: only Identity
	res = pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"types":["Identity","SomethingElse"],"expires":null}}}`)
	if up := res["updated"].(map[string]any)[id].(map[string]any); up["expires"] == nil {
		t.Fatalf("expires null not answered with the server's value: %v", res)
	}
	time.Sleep(250 * time.Millisecond)
	appendMsg(t, h, h.Inbox(), 0)
	e.quiet(t, 400*time.Millisecond)

	// url, keys and deviceClientId stay as made; null does not unverify
	for _, patch := range []string{`{"url":"https://push.example.com/other"}`, `{"keys":null}`, `{"deviceClientId":"x"}`, `{"verificationCode":null}`, `{"id":"x"}`, `{"nope":1}`} {
		res = pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":`+patch+`}}`)
		if se, _ := res["notUpdated"].(map[string]any)[id].(map[string]any); se == nil || se["type"] != "invalidProperties" {
			t.Errorf("%s: %v", patch, res)
		}
	}

	res = pushCall(t, ts, "PushSubscription/set", `{"destroy":["`+id+`","nope"]}`)
	if asJSON(res["destroyed"]) != `["`+id+`"]` || res["notDestroyed"].(map[string]any)["nope"] == nil {
		t.Fatalf("destroy %v", res)
	}
	if got := pushCall(t, ts, "PushSubscription/get", `{}`); asJSON(got["list"]) != "[]" {
		t.Fatalf("after destroy %v", got)
	}
	logs := ts.logs.String()
	if !strings.Contains(logs, "jmap push subscription verified") || strings.Contains(logs, e.srv.URL) || strings.Contains(logs, code) {
		t.Fatalf("logs: %s", logs)
	}
}

// After a restart the dispatcher has no states in memory: the first change sends every state watched.
func TestPushAfterRestart(t *testing.T) {
	ts, e := pushSetup(t)
	h := ts.handle(t, mbOne)
	id, code := createSub(t, ts, e, `,"types":["Email","Mailbox"]`)
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	ts.push.mu.Lock()
	clear(ts.push.subs)
	clear(ts.push.accounts)
	ts.push.mu.Unlock()
	appendMsg(t, h, h.Inbox(), 0)
	m := e.next(t)
	if got := asJSON(m["changed"]); got != asJSON(map[string]any{acct(mbOne): map[string]any{"Email": h.State(), "Mailbox": h.State()}}) {
		t.Fatalf("%s", got)
	}
}

func TestPushCreateRefusals(t *testing.T) {
	ts, e := pushSetup(t)
	enc := base64.RawURLEncoding
	keys := `"keys":{"p256dh":"` + enc.EncodeToString(e.ua.PublicKey().Bytes()) + `","auth":"` + enc.EncodeToString(e.auth) + `"}`
	for name, obj := range map[string]string{
		"no deviceClientId": `{"url":"` + e.srv.URL + `/x",` + keys + `}`,
		"no url":            `{"deviceClientId":"d",` + keys + `}`,
		"http url":          `{"deviceClientId":"d","url":"http://push.example.com/x",` + keys + `}`,
		"no keys":           `{"deviceClientId":"d","url":"` + e.srv.URL + `/x"}`,
		"short auth":        `{"deviceClientId":"d","url":"` + e.srv.URL + `/x","keys":{"p256dh":"` + enc.EncodeToString(e.ua.PublicKey().Bytes()) + `","auth":"AAAA"}}`,
		"bad p256dh":        `{"deviceClientId":"d","url":"` + e.srv.URL + `/x","keys":{"p256dh":"BAAA","auth":"` + enc.EncodeToString(e.auth) + `"}}`,
		"a code":            e.createJSON(`,"verificationCode":"x"`),
		"an id":             e.createJSON(`,"id":"x"`),
		"past expires":      e.createJSON(`,"expires":"2020-01-01T00:00:00Z"`),
		"bad expires":       e.createJSON(`,"expires":"tomorrow"`),
		"bad types":         e.createJSON(`,"types":"Email"`),
		"unknown property":  e.createJSON(`,"colour":"red"`),
	} {
		res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":`+obj+`}}`)
		se, _ := res["notCreated"].(map[string]any)["a"].(map[string]any)
		if se == nil || se["type"] != "invalidProperties" {
			t.Errorf("%s: %v", name, res)
		}
	}
	e.mu.Lock()
	posts := e.posts
	e.mu.Unlock()
	if posts != 0 {
		t.Fatalf("a refused create posted %d times", posts)
	}
}

// At most maxPushCreatesPerHour creates an hour, and maxPushSubscriptions at once.
func TestPushLimits(t *testing.T) {
	ts, e := pushSetup(t)
	var ids []string
	for range maxPushCreatesPerHour {
		id, _ := createSub(t, ts, e, "")
		ids = append(ids, id)
	}
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":`+e.createJSON("")+`}}`)
	if res["notCreated"].(map[string]any)["a"].(map[string]any)["type"] != "rateLimit" {
		t.Fatalf("%v", res)
	}
	if got := pushCall(t, ts, "PushSubscription/get", `{}`); len(got["list"].([]any)) != len(ids) {
		t.Fatalf("%v", got)
	}
	// unverified subscriptions are dropped after pushVerifyTime
	start := time.Now()
	ts.push.setNow(func() time.Time { return start.Add(pushVerifyTime + time.Minute) })
	if got := pushCall(t, ts, "PushSubscription/get", `{}`); len(got["list"].([]any)) != 0 {
		t.Fatalf("unverified subscriptions kept after an hour: %v", got)
	}
	// an hour later creates are allowed again, up to the most subscriptions at once
	ts.push.setNow(time.Now)
	ts.push.mu.Lock()
	clear(ts.push.creates)
	ts.push.mu.Unlock()
	f := pushFile{}
	for i := range maxPushSubscriptions {
		f.Subscriptions = append(f.Subscriptions, pushSub{ID: fmt.Sprintf("P%d", i), DeviceClientID: "d", URL: e.srv.URL, Code: "c", Verified: true,
			Expires: time.Now().Add(time.Hour), Created: time.Now()})
	}
	ts.push.fileMu.Lock()
	if err := ts.push.save(mbOne, f, nil); err != nil {
		t.Fatal(err)
	}
	ts.push.fileMu.Unlock()
	res = pushCall(t, ts, "PushSubscription/set", `{"create":{"a":`+e.createJSON("")+`}}`)
	if res["notCreated"].(map[string]any)["a"].(map[string]any)["type"] != "overQuota" {
		t.Fatalf("%v", res)
	}
	// an expired subscription is dropped when the account's subscriptions are read
	ts.push.setNow(func() time.Time { return start.Add(2 * time.Hour) })
	if got := pushCall(t, ts, "PushSubscription/get", `{}`); len(got["list"].([]any)) != 0 {
		t.Fatalf("expired subscriptions kept: %v", got)
	}
	if !strings.Contains(ts.logs.String(), `"reason":"expired"`) {
		t.Fatal("the drop is not logged")
	}
}

// A push service that says the subscription is gone gets no more: the subscription is dropped.
func TestPushGoneAndFailing(t *testing.T) {
	ts, e := pushSetup(t)
	h := ts.handle(t, mbOne)
	id, code := createSub(t, ts, e, "")
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	e.setStatus(func(string) int { return http.StatusGone })
	appendMsg(t, h, h.Inbox(), 0)
	waitFor(t, func() bool { return len(pushCall(t, ts, "PushSubscription/get", `{}`)["list"].([]any)) == 0 })

	// one that keeps failing is tried again with waits, then dropped
	e.setStatus(nil)
	id, code = createSub(t, ts, e, "")
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	ts.push.interval.Store(int64(time.Millisecond))
	e.setStatus(func(string) int { return http.StatusServiceUnavailable })
	e.mu.Lock()
	before := e.posts
	e.mu.Unlock()
	appendMsg(t, h, h.Inbox(), 0)
	waitFor(t, func() bool { return len(pushCall(t, ts, "PushSubscription/get", `{}`)["list"].([]any)) == 0 })
	e.mu.Lock()
	tries := e.posts - before
	e.mu.Unlock()
	if tries != maxPushFailures {
		t.Fatalf("%d tries, want %d", tries, maxPushFailures)
	}
	if !strings.Contains(ts.logs.String(), `"reason":"failing"`) || !strings.Contains(ts.logs.String(), `"reason":"gone"`) {
		t.Fatalf("logs %s", ts.logs.String())
	}
}

// A verification the push service will not take drops the new subscription.
func TestPushVerificationRefused(t *testing.T) {
	ts, e := pushSetup(t)
	e.setStatus(func(typ string) int {
		if typ == "PushVerification" {
			return http.StatusNotFound
		}
		return 0
	})
	res := pushCall(t, ts, "PushSubscription/set", `{"create":{"a":`+e.createJSON("")+`}}`)
	if res["created"] == nil {
		t.Fatalf("%v", res)
	}
	waitFor(t, func() bool { return len(pushCall(t, ts, "PushSubscription/get", `{}`)["list"].([]any)) == 0 })
}

// The event source is unchanged with push on: both get the change.
func TestPushAndEventSource(t *testing.T) {
	ts, e := pushSetup(t)
	h := ts.handle(t, mbOne)
	id, code := createSub(t, ts, e, "")
	pushCall(t, ts, "PushSubscription/set", `{"update":{"`+id+`":{"verificationCode":"`+code+`"}}}`)
	s := openStream(t, ts.url, "types=Email&closeafter=state&ping=0", userOne, passOne)
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.conns[mbOne]) == 1
	})
	appendMsg(t, h, h.Inbox(), 0)
	if ev := s.next(t, 5*time.Second); ev.name != "state" {
		t.Fatalf("%+v", ev)
	}
	if m := e.next(t); m["@type"] != "StateChange" {
		t.Fatalf("%v", m)
	}
}
