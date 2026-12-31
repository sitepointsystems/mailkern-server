// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The diagnostics of the request log (#2620).

// colls are the collections of the one request line in b.
func colls(t *testing.T, b *bytes.Buffer) []collFacts {
	t.Helper()
	if s := strings.ToLower(b.String()); strings.Contains(s, "marker") {
		t.Errorf("something of the mail is in the log: %s", s) // DATA-4
	}
	lines := requestLines(t, b)
	if len(lines) != 1 {
		t.Fatalf("%d lines", len(lines))
	}
	raw, _ := json.Marshal(lines[0]["collections"])
	var out []collFacts
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if n, _ := lines[0]["state_bytes"].(float64); lines[0]["command"] == "Sync" && n < 100 {
		t.Errorf("state_bytes: %v", lines[0]["state_bytes"])
	}
	return out
}

// The line of a Sync says, for each collection, which filter the phone asked for, which was stored and which was
// used, the body forms, the window and the sync keys: what is needed to tell a phone that names no window from a
// server that loses it.
func TestRequestLogTellsTheOptionsOfASync(t *testing.T) {
	c := newMailClient(t)
	c.add("INBOX", plainMessage("Marker-old", "Marker"), time.Now().AddDate(0, 0, -10), 0)
	m := c.add("INBOX", plainMessage("Marker-new", "Marker"), time.Now(), 0)
	id := c.ids["INBOX"]
	b := logOf(c.h)
	want := func(w collFacts) {
		t.Helper()
		got := colls(t, b)
		if len(got) != 1 || fmt.Sprintf("%+v", got[0]) != fmt.Sprintf("%+v", w) {
			t.Errorf("got  %+v\nwant %+v", got, w)
		}
	}
	key := c.prime("INBOX", plainWeek())
	want(collFacts{Type: typeInbox, KeyIn: 0, KeyOut: 1, Asked: "3", Stored: 3, Used: 3, Body: "1:500", BodyKept: "1:500", Window: 100})
	c.syncOne(collection(id, key, T("AirSync:WindowSize", "25")))
	want(collFacts{Type: typeInbox, KeyIn: 1, KeyOut: 2, Asked: "no options", Stored: 3, Used: 3, BodyKept: "1:500", Window: 25, Known: 1})
	c.syncOne(collection(id, "2", mimeFetch(), T("AirSync:GetChanges", "0"), E("AirSync:Commands", E("AirSync:Fetch", T("AirSync:ServerId", itemID(id, m.UID))))))
	want(collFacts{Type: typeInbox, KeyIn: 2, KeyOut: 2, Asked: "no filter", Stored: 3, Used: 3, Body: "4:100000", BodyKept: "1:500", Window: 100, FetchOnly: true, Known: 1})
	c.syncOne(collection(id, "2", mimeFetch()))
	want(collFacts{Type: typeInbox, KeyIn: 2, KeyOut: 3, Asked: "no filter", Stored: 0, Used: 5, Body: "4:100000", BodyKept: "4:100000", MIME: 2, Window: 100, Known: 2})
	c.post("Sync", nil)
	want(collFacts{Type: typeInbox, KeyIn: 3, KeyOut: 3, Asked: "repeat", Stored: 0, Used: 5, BodyKept: "4:100000", MIME: 2, Window: 100, Known: 2})
	c.syncOne(collection(id, "3", E("AirSync:Options", T("AirSync:FilterType", "marker"))))
	want(collFacts{Type: typeInbox, KeyIn: 3, KeyOut: 3, Asked: "not valid", Used: 5, Window: 100, Known: 2})
	c.post("Sync", E("AirSync:Sync", E("AirSync:Collections", collection("marker-folder", "marker-key"))))
	want(collFacts{Asked: "no options", Window: 100})

	// a folder the owner made is not named, only its type is logged
	if _, err := c.mh.CreateFolder("Marker-folder"); err != nil {
		t.Fatal(err)
	}
	made, calendar := "", ""
	for _, e := range adds(folderClient{t, c.h, c.key}.sync("0"), "Add") {
		if e.name == "Marker-folder" {
			made = e.id
		}
		if e.typ == "8" {
			calendar = e.id
		}
	}
	if made == "" || calendar == "" {
		t.Fatalf("folders %q %q", made, calendar)
	}
	b.Reset()
	c.post("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(made, "0"), collection(calendar, "0"))))
	if got := colls(t, b); len(got) != 2 || got[0].Type != 12 || got[1].Type != typeCalendar {
		t.Errorf("%+v", got)
	}
}

// A held Sync is one line with each collection once: the key and the items of its last answer.
func TestRequestLogOfAHeldSync(t *testing.T) {
	c := newMailClient(t)
	id := c.ids["INBOX"]
	key := c.prime("INBOX", plainWeek())
	b := logOf(c.h)
	ch := c.heldAsync("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(id, key)), T("AirSync:Wait", "10")))
	waitHeld(t, c.h, 1)
	c.add("INBOX", plainMessage("Marker", "Marker"), time.Now(), 0)
	a := awaitHeld(t, ch)
	out := a.out.Child("AirSync:Collections").Child("AirSync:Collection").ChildText("AirSync:SyncKey")
	got := colls(t, b)
	if len(got) != 1 || out == key || fmt.Sprint(got[0].KeyIn) != key || fmt.Sprint(got[0].KeyOut) != out || got[0].Known != 1 {
		t.Errorf("key %s, answer %s: %+v", key, out, got)
	}
}

// The line says in which form each body went: as text or opaque, whole or cut.
func TestRequestLogTellsTheFormOfBodies(t *testing.T) {
	c := newMailClient(t)
	c.add("INBOX", plainMessage("One", strings.Repeat("Marker ", 100)), time.Now(), 0)
	c.add("INBOX", "Subject: Two\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: 8bit\r\n\r\ncaf\xe9\r\n", time.Now(), 0)
	b := logOf(c.h)
	for _, tc := range []struct{ kind, cut, want string }{
		{"4", "0", "4:opaque=1,4:text=1"}, {"4", "60", "4:text:cut=2"}, {"1", "0", "1:text=2"}, {"2", "300", "2:text=1,2:text:cut=1"},
	} {
		key := c.prime("INBOX", E("AirSync:Options", T("AirSync:MIMESupport", "2"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", tc.kind), T("AirSyncBase:TruncationSize", tc.cut))))
		b.Reset()
		c.syncOne(collection(c.ids["INBOX"], key))
		got, _ := requestLines(t, b)[0]["body_forms"].(string)
		have, want := map[string]bool{}, map[string]bool{}
		for _, p := range strings.Split(got, ",") {
			have[p] = true
		}
		for _, p := range strings.Split(tc.want, ",") {
			want[p] = true
		}
		if !maps.Equal(have, want) {
			t.Errorf("type %s cut at %s: %q, want %q", tc.kind, tc.cut, got, tc.want)
		}
	}
}

// A Ping's line says why it ended.
func TestRequestLogTellsWhyAPingEnded(t *testing.T) {
	c := newMailClient(t)
	inbox := [2]string{c.ids["INBOX"], "Email"}
	key, _ := c.drain("INBOX", c.prime("INBOX", plainWeek()))
	b := logOf(c.h)
	want := func(why string, beat float64) {
		t.Helper()
		lines := requestLines(t, b)
		if len(lines) == 0 || lines[0]["ping"] != why || lines[0]["heartbeat"] != beat {
			t.Errorf("%v, want %q after %v", lines, why, beat)
		}
		if n, _ := lines[0]["state_bytes"].(float64); beat > 0 && n < 100 {
			t.Errorf("state_bytes %v", n)
		}
	}
	ch := c.pingAsync(pingReq(600, inbox))
	waitHeld(t, c.h, 1)
	c.add("INBOX", plainMessage("One", "1"), time.Now(), 0)
	await(t, ch, 10*time.Second)
	want("changes", 600)
	c.post("Ping", pingReq(600, inbox))
	want("changes waiting", 600)
	c.drain("INBOX", key)
	b.Reset()
	c.h.pingUnit = time.Millisecond
	c.post("Ping", pingReq(60, inbox))
	want("heartbeat", 60)
	c.h.pingUnit = time.Second
	ch = c.pingAsync(pingReq(600, inbox))
	waitHeld(t, c.h, 1)
	c.h.pings.end(testAccount().Mailbox, strings.ToLower(deviceID), endSuperseded)
	await(t, ch, 10*time.Second)
	want("newer ping", 600)
	ch = c.pingAsync(pingReq(600, inbox))
	waitHeld(t, c.h, 1)
	if _, err := c.h.RemoveDevice(testAccount().Mailbox, deviceID); err != nil {
		t.Fatal(err)
	}
	await(t, ch, 10*time.Second)
	want("device removed", 600)
	c.post("Ping", pingReq(600, inbox)) // the device is gone: refused
	want("refused", 0)
}

// A device state over the setting's limit loses sync state, so phones start over: the log says so.
func TestDroppedSyncStateIsLogged(t *testing.T) {
	c := newMailClient(t)
	c.drain("INBOX", c.prime("INBOX", nil))
	err := c.h.withState(testAccount(), func(s *easState) (bool, error) {
		items := map[string]string{}
		for i := 0; i < 40000; i++ {
			items[fmt.Sprintf("%036d", i)] = strings.Repeat("e", 32)
		}
		s.Devices["old"] = &deviceState{Type: "iPhone", Mail: map[string]*collState{"v:x": {Key: 1, Counter: 1, Items: items}}}
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b := logOf(c.h)
	if err := c.h.withState(testAccount(), func(s *easState) (bool, error) { return true, nil }); err != nil || b.Len() != 0 {
		t.Fatalf("a state that fits: %v %s", err, b)
	}
	err = c.h.withState(testAccount(), func(s *easState) (bool, error) {
		old := s.Devices["old"].Mail["v:x"]
		old.Prev = &collSnap{Key: 9, Items: old.Items}
		return true, nil
	})
	if s := b.String(); err != nil || !strings.Contains(s, "sync state was dropped") || !strings.Contains(s, `"parts":1`) {
		t.Fatalf("%v %s", err, s)
	}
	if s, err := readState(c.h.host, testAccount().Mailbox); err != nil || s.bytes() < 1<<20 || s.bytes() > ext.MaxSetting {
		t.Fatalf("%v, %d bytes", err, s.bytes())
	}
}
