// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext/exttest"
)

// A redeploy (#2624): what a phone is told when mk-mail stops.

type held struct {
	code  int
	retry string
	out   *Node
}

func (c *mailClient) heldAsync(cmd string, body *Node) <-chan held {
	ch := make(chan held, 1)
	go func() {
		w, out := do(c.t, c.h, call{query: query(cmd), user: testUser, pass: testPW, version: c.version, policyKey: c.key, body: body})
		ch <- held{w.Code, w.Header().Get("Retry-After"), out}
	}()
	return ch
}

func awaitHeld(t *testing.T, ch <-chan held) held {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("the request was held on")
		return held{}
	}
}

// Held requests end at once with 503 and Retry-After, and the log takes it for what it is: no warning.
func TestShutdownTellsHeldPhonesToComeBack(t *testing.T) {
	c := newMailClient(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	c.h.stop = ctx
	key, _ := c.drain("INBOX", c.prime("INBOX", plainWeek()))
	b := logOf(c.h)
	ping := c.heldAsync("Ping", pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
	sync := c.heldAsync("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], key)), T("AirSync:Wait", "10")))
	waitHeld(t, c.h, 2)
	stop()
	for name, ch := range map[string]<-chan held{"Ping": ping, "Sync": sync} {
		if a := awaitHeld(t, ch); a.code != http.StatusServiceUnavailable || a.retry != "60" || a.out != nil {
			t.Errorf("%s: %+v", name, a)
		}
	}
	lines := requestLines(t, b)
	if len(lines) != 2 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, l := range lines {
		if l["level"] != "INFO" || l["command"] == "Ping" && l["ping"] != "stopping" {
			t.Errorf("%v", l)
		}
	}
	// nothing was lost: the key the phone has is still good for the next process
	c.h.stop = nil
	c.add("INBOX", plainMessage("After", "after"), time.Now(), 0)
	if got := c.syncOne(collection(c.ids["INBOX"], key)); got.ChildText("AirSync:Status") != "1" || got.Child("AirSync:Commands").Child("AirSync:Add") == nil {
		t.Errorf("%+v", got)
	}
}

// A Sync that brings a change of the phone's is answered at once, never held: a shutdown cannot lose its answer.
func TestShutdownFindsNoSyncWithChangesHeld(t *testing.T) {
	c := newMailClient(t)
	m := c.add("INBOX", plainMessage("One", "1"), time.Now(), 0)
	id := c.ids["INBOX"]
	key, _ := c.drain("INBOX", c.prime("INBOX", plainWeek()))
	ch := c.heldAsync("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(id, key, E("AirSync:Commands",
		E("AirSync:Change", T("AirSync:ServerId", itemID(id, m.UID)), E("AirSync:ApplicationData", T("Email:Read", "1")))))), T("AirSync:Wait", "10")))
	if a := awaitHeld(t, ch); a.code != http.StatusOK || a.retry != "" || a.out.Name != "AirSync:Sync" {
		t.Errorf("%+v", a)
	}
}

// A phone that hangs up is not mk-mail stopping.
func TestAPhoneThatHangsUpIsNotAShutdown(t *testing.T) {
	c := newMailClient(t)
	c.h.stop = context.Background()
	c.drain("INBOX", c.prime("INBOX", plainWeek()))
	b := logOf(c.h)
	body, err := Encode(pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, hangUp := context.WithCancel(context.Background())
	defer hangUp()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, Path+"?"+query("Ping"), bytes.NewReader(body))
	r.RemoteAddr = "192.0.2.10:5000"
	r.SetBasicAuth(testUser, testPW)
	r.Header.Set("MS-ASProtocolVersion", c.version)
	r.Header.Set("X-MS-PolicyKey", c.key)
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("X-Forwarded-Proto", "https")
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() { c.h.ServeHTTP(w, r); close(done) }()
	waitHeld(t, c.h, 1)
	hangUp()
	<-done
	if lines := requestLines(t, b); w.Code != http.StatusOK || len(lines) != 1 || lines[0]["ping"] != "phone gone" {
		t.Errorf("%d %v", w.Code, lines)
	}
}

// Over a real connection, as the core serves it: the server shuts down with a Ping held, and the 503 still reaches
// the phone.
func TestShutdownReachesThePhone(t *testing.T) {
	c := newMailClient(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	c.h.stop = ctx
	c.drain("INBOX", c.prime("INBOX", plainWeek()))
	srv := httptest.NewUnstartedServer(c.h)
	srv.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	srv.Start()
	defer srv.Close()
	body, err := Encode(pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest(http.MethodPost, srv.URL+Path+"?"+query("Ping"), bytes.NewReader(body))
	r.SetBasicAuth(testUser, testPW)
	r.Header.Set("MS-ASProtocolVersion", c.version)
	r.Header.Set("X-MS-PolicyKey", c.key)
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("X-Forwarded-Proto", "https")
	down := make(chan error, 1)
	go func() {
		waitHeld(t, c.h, 1)
		stop()
		limit, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		down <- srv.Config.Shutdown(limit)
	}()
	res, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "60" {
		t.Errorf("%d %v", res.StatusCode, res.Header)
	}
	if err := <-down; err != nil {
		t.Errorf("the shutdown waited for a phone: %v", err)
	}
}

// The extension takes mk-mail's own context: the one Start gets.
func TestTheExtensionKnowsWhenMkMailStops(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	e := NewExtension()
	if err := e.Start(ctx, exttest.NewHost(e.Manifest(), nil)); err != nil {
		t.Fatal(err)
	}
	if e.Handler().stopping() {
		t.Fatal("stopping from the start")
	}
	if stop(); !e.Handler().stopping() {
		t.Fatal("mk-mail stops, and the handler does not know")
	}
}
