// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// logOf makes the handler log into the buffer returned.
func logOf(h *Handler) *bytes.Buffer {
	var b bytes.Buffer
	h.log = slog.New(slog.NewJSONHandler(&b, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &b
}

// requestLines are the "activesync request" lines logged since the last call.
func requestLines(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%v in %q", err, l)
		}
		if m["msg"] == "activesync request" {
			out = append(out, m)
		}
	}
	b.Reset()
	return out
}

func wantLine(t *testing.T, b *bytes.Buffer, want map[string]any) {
	t.Helper()
	lines := requestLines(t, b)
	if len(lines) != 1 {
		t.Fatalf("%d lines, want one: %v", len(lines), lines)
	}
	for k, v := range want {
		if lines[0][k] != v {
			t.Errorf("%s is %v, want %v, in %v", k, lines[0][k], v, lines[0])
		}
	}
}

// Every request of a signed-in device is one line that says which command, how it ended and how much it carried.
func TestRequestLog(t *testing.T) {
	c := newMailClient(t)
	c.add("INBOX", plainMessage("With a text", "Text"), time.Now(), 0)
	empty := c.add("INBOX", structured("Nothing in it", "text/html", "<p> </p>"), time.Now().Add(-time.Hour), 0)
	key := c.prime("INBOX", bodyOptions("2"))
	b := logOf(c.h)

	w, _ := do(t, c.h, call{query: query("Sync"), user: testUser, pass: testPW, version: c.version, policyKey: c.key,
		body: E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], key, T("AirSync:WindowSize", "1"))))})
	acc := testAccount()
	lines := requestLines(t, b)
	if len(lines) != 1 {
		t.Fatalf("%d lines", len(lines))
	}
	l := lines[0]
	if in, _ := l["bytes_in"].(float64); in == 0 {
		t.Errorf("bytes_in: %v", l)
	}
	if ms, ok := l["duration_ms"].(float64); !ok || ms < 0 {
		t.Errorf("duration_ms: %v", l)
	}
	for k, v := range map[string]any{"level": "INFO", "tenant": acc.Tenant, "mailbox": acc.Mailbox.ID, "device": deviceID[len(deviceID)-6:], "device_type": "iPhone",
		"version": "16.1", "command": "Sync", "http_status": 200.0, "statuses": "Collection:1", "bytes_out": float64(w.Body.Len()),
		"items": 1.0, "more": true, "bodies": 1.0, "empty_bodies": 0.0, "cut": false} {
		if l[k] != v {
			t.Errorf("%s is %v, want %v, in %v", k, l[k], v, l)
		}
	}

	// a body that shows nothing is counted, a mail that is not there has its status
	fetch := func(id string) {
		c.post("ItemOperations", E("ItemOperations:ItemOperations", E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"),
			T("AirSync:CollectionId", c.ids["INBOX"]), T("AirSync:ServerId", id))))
	}
	fetch(itemID(c.ids["INBOX"], empty.UID))
	wantLine(t, b, map[string]any{"command": "ItemOperations", "bodies": 1.0, "empty_bodies": 1.0})
	fetch(itemID(c.ids["INBOX"], 9999))
	wantLine(t, b, map[string]any{"command": "ItemOperations", "http_status": 200.0, "bodies": 0.0, "statuses": "ItemOperations:1,Fetch:6"})

	// refused requests: nothing a client made up is logged
	do(t, c.h, call{query: "Cmd=Sync&User=x&DeviceId=marker%20id&DeviceType=iPhone", user: testUser, pass: testPW, version: "16.1"})
	wantLine(t, b, map[string]any{"http_status": 400.0, "command": "", "device": ""})
	do(t, c.h, call{query: query("Sync"), user: testUser, pass: testPW, version: "marker-version"})
	wantLine(t, b, map[string]any{"http_status": 400.0, "command": "Sync", "version": ""})

	// the reading of a message's text that fails is a line of its own, with the message's number
	render := renderHook
	renderHook = func(mm *mailMsg, colID string, opts syncOptions, version string, drafts bool) *Node {
		n := render(mm, colID, opts, version, drafts)
		mm.failed = errTest
		return n
	}
	t.Cleanup(func() { renderHook = render })
	fetch(itemID(c.ids["INBOX"], empty.UID))
	if s := b.String(); !strings.Contains(s, "activesync message text could not be read") || !strings.Contains(s, errTest.Error()) || strings.Contains(s, "Nothing in it") {
		t.Fatalf("a failed read: %s", s)
	}
}

// The line of a Sync says which classes it was for and what went each way (#2551), so a phone that sent no answer to a
// meeting can be told from one whose answer was not understood. DATA-4: nothing of the meeting is in it.
func TestRequestLogTellsTheClassesOfASync(t *testing.T) {
	c := invite(t, "16.1", testUser, true)
	b := logOf(c.h)
	want := func(classes, received, sent, meetings string) {
		t.Helper()
		if s := strings.ToLower(b.String()); strings.Contains(s, "marker") || strings.Contains(s, "boss") || strings.Contains(s, "invite-1") {
			t.Errorf("the meeting is in the log: %s", s)
		}
		wantLine(t, b, map[string]any{"command": "Sync", "classes": classes, "received": received, "sent": sent, "meetings": meetings})
	}

	// the first Sync of the calendar sends the invitation: received, not answered, no answer asked for (it has no RSVP)
	key := c.prime("type:8", nil)
	want("calendar", "", "", "")
	c.key = c.syncOne(collection(c.coll, key)).ChildText("AirSync:SyncKey")
	want("calendar", "", "calendar:Add=1", "3/5/0")
	c.syncEvent(E("AirSync:Fetch", T("AirSync:ServerId", c.event)))
	want("calendar", "calendar:Fetch=1", "", "3/5/0")

	// a change that says nothing new leaves no other trace
	c.syncEvent(E("AirSync:Change", T("AirSync:ServerId", c.event), onPhone(testUser, "5")))
	want("calendar", "calendar:Change=1", "", "")

	// more than one collection, and a folder the device does not have
	inbox := c.prime("INBOX", nil)
	b.Reset()
	c.post("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(c.coll, c.key), collection(c.ids["INBOX"], inbox), collection("marker-folder", "1"))))
	want("calendar,mail,unknown", "", "mail:Add=1", "")

	// a command that is no Sync has none of it
	c.post("Ping", pingReq(1, [2]string{"marker-folder", "Email"}))
	wantLine(t, b, map[string]any{"command": "Ping", "classes": "", "received": "", "sent": "", "meetings": ""})
}

// gone is a connection the phone has left.
type gone struct{ *httptest.ResponseRecorder }

func (gone) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// An answer that did not reach the phone is a warning.
func TestRequestLogTellsOfACutAnswer(t *testing.T) {
	c := newMailClient(t)
	b := logOf(c.h)
	body, err := Encode(E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0")))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, Path+"?"+query("FolderSync"), bytes.NewReader(body))
	r.SetBasicAuth(testUser, testPW)
	r.Header.Set("MS-ASProtocolVersion", c.version)
	r.Header.Set("X-MS-PolicyKey", c.key)
	r.Header.Set("Content-Type", contentType)
	c.h.ServeHTTP(gone{httptest.NewRecorder()}, r)
	wantLine(t, b, map[string]any{"level": "WARN", "command": "FolderSync", "cut": true, "bytes_out": 0.0})
}

// DATA-4: nothing of the mail, no password, no key and no folder name reaches the log, at any level, and no address the
// request lines. (Other lines name the mailbox they are about, docs/ACTIVESYNC.md, "Logs".)
func TestRequestLogHoldsNoMail(t *testing.T) {
	c := newMailClient(t)
	sub := &fakeSubmitter{}
	c.h.SetSubmitter(sub)
	b := logOf(c.h)
	folderClient{t, c.h, c.key}.sync("0")
	m := c.add("INBOX", strings.ReplaceAll(htmlMessage("Marker-subject", "marker-id@example.com"), "The numbers", "Marker-body"), time.Now(), 0)
	c.drain("INBOX", c.prime("INBOX", bodyOptions("2")))
	id := itemID(c.ids["INBOX"], m.UID)
	c.post("ItemOperations", E("ItemOperations:ItemOperations", E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"),
		T("AirSync:CollectionId", c.ids["INBOX"]), T("AirSync:ServerId", id))))
	c.search("Marker-body", "0-9")
	c.find("Marker-subject", "0-9")
	c.post("SendMail", sendMail("marker-client-id", strings.Replace(plainMessage("Marker-sent", "Marker-text"), "carol@example.com", testUser, 1), true))
	c.post("Ping", pingReq(1, [2]string{"marker-folder", "Email"}))
	if sub.msg == nil {
		t.Fatal("nothing was sent")
	}
	log := b.String()
	if n := strings.Count(log, `"activesync request"`); n < 8 {
		t.Fatalf("%d request lines:\n%s", n, log)
	}
	for _, line := range strings.Split(strings.ToLower(log), "\n") {
		secrets := []string{"marker", testPW, "alice", "carol", "bob@", "report.pdf", "inbox", `"` + c.key + `"`}
		if strings.Contains(line, `"activesync request"`) {
			secrets = append(secrets, "@", "%40", "example")
		}
		for _, secret := range secrets {
			if strings.Contains(line, secret) {
				t.Errorf("%q is in the log: %s", secret, line)
			}
		}
	}
}
