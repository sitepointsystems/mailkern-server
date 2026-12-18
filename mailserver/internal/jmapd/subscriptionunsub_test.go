// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/unsubscribe"
)

// Subscription/unsubscribe (#1305, slice S2): the three ways, the guard of the one-click POST, the audit line and
// the sender's state. Every sender here is a fake on loopback: no request leaves the machine.

// fakeListServer is a sender's https server that records the requests it gets.
type fakeListServer struct {
	*httptest.Server
	mu   sync.Mutex
	got  []string // method, path and body
	code int
}

func newFakeListServer(t *testing.T) *fakeListServer {
	t.Helper()
	f := &fakeListServer{code: http.StatusOK}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		f.mu.Lock()
		f.got = append(f.got, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		code := f.code
		f.mu.Unlock()
		if code == http.StatusFound {
			http.Redirect(w, r, "https://10.0.0.1/leave", code)
			return
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeListServer) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

// unsubServer is a server whose one-click client reaches the fake sender on 127.0.0.1, and no other private address.
func unsubServer(t *testing.T) (*testServer, *fakeSubmitter, *fakeListServer) {
	t.Helper()
	ts, sub := submitServer(t)
	f := newFakeListServer(t)
	ts.SetOneClick(unsubscribe.New(unsubscribe.Config{
		Allow:   func(a netip.Addr) bool { return a == netip.MustParseAddr("127.0.0.1") },
		AnyPort: true, RootCAs: f.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
	}))
	return ts, sub, f
}

// newsletter is a listed message with the List-Unsubscribe value given and, when post, the one-click field.
func newsletter(from, to, list string, post bool, extra string) string {
	msg := "From: " + from + "\r\nTo: " + to + "\r\nSubject: The weekly issue\r\nDate: Tue, 01 Dec 2026 10:00:00 +0000\r\nList-Unsubscribe: " + list + "\r\n"
	if post {
		msg += "List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n"
	}
	return msg + extra + "\r\nThe newsletter text.\r\n"
}

func (ts *testServer) unsubscribe(t *testing.T, mb store.Mailbox, email, extra string) map[string]any {
	t.Helper()
	return args(t, ts.subscriptions(t, `["Subscription/unsubscribe",{"accountId":"`+acct(mb)+`","emailId":"`+email+`"`+extra+`},"u"]`), 0, "Subscription/unsubscribe")
}

func refusal(a map[string]any) string {
	n, _ := a["notUnsubscribed"].(map[string]any)
	if n == nil {
		return ""
	}
	if r, _ := n["reason"].(string); r != "" {
		return n["type"].(string) + "/" + r
	}
	return n["type"].(string)
}

// One-click: nothing is made until the person's call, then one POST to the right address with the fixed body; the
// sender is unsubscribed, and still sending when mail comes more than 14 days later. The audit line names the host,
// never the path or the mail.
func TestUnsubscribeOneClick(t *testing.T) {
	ts, sub, f := unsubServer(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	list := "<mailto:leave@example.com?subject=leave>, <" + f.URL + "/leave?list=7&token=secret-token>"
	id := put(t, h, h.Inbox(), newsletter("Shop <shop@example.com>", "one@example.com", list, true, ""), now.Add(-time.Hour), 0)
	ts.indexMessages(t, h, 1)

	_, by := ts.sendersOf(t, mbOne, "")
	if s := by["shop@example.com"]; s["state"] != "subscribed" || s["unsubscribedAt"] != nil {
		t.Fatalf("%v", s)
	}
	if n := len(f.requests()); n != 0 || len(sub.sent) != 0 {
		t.Fatalf("made before the call: %d requests, %d messages", n, len(sub.sent))
	}

	a := ts.unsubscribe(t, mbOne, id, "")
	if refusal(a) != "" || a["way"] != "oneClick" || a["sender"] != "shop@example.com" || a["unsubscribedAt"] != "2026-12-15T12:00:00Z" {
		t.Fatalf("%v", a)
	}
	got := f.requests()
	if len(got) != 1 || got[0] != "POST /leave?list=7&token=secret-token List-Unsubscribe=One-Click" {
		t.Fatalf("%q", got)
	}
	if len(sub.sent) != 0 {
		t.Errorf("a mail was sent too: %v", sub.sent)
	}
	logs := ts.logs.String()
	if !strings.Contains(logs, `"msg":"jmap subscription unsubscribe"`) || !strings.Contains(logs, `"host":"127.0.0.1"`) || !strings.Contains(logs, `"outcome":"done"`) {
		t.Errorf("no audit line: %s", logs)
	}
	if strings.Contains(logs, "secret-token") || strings.Contains(logs, "weekly issue") || strings.Contains(logs, "newsletter text") {
		t.Errorf("the audit line holds the path or the mail: %s", logs)
	}

	_, by = ts.sendersOf(t, mbOne, "")
	if s := by["shop@example.com"]; s["state"] != "unsubscribed" || s["unsubscribedAt"] != "2026-12-15T12:00:00Z" {
		t.Errorf("%v", s)
	}
	now = now.Add(20 * 24 * time.Hour)
	put(t, h, h.Inbox(), newsletter("Shop <shop@example.com>", "one@example.com", list, true, ""), now.Add(-time.Hour), 0)
	ts.indexMessages(t, h, 2)
	_, by = ts.sendersOf(t, mbOne, "")
	if s := by["shop@example.com"]; s["state"] != "stillSending" {
		t.Errorf("%v", s)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests after the list and a new mail", n)
	}
}

// A link to a private address and a redirect are refused through the call; the state stays, and a suspect sender
// never gets a POST.
func TestUnsubscribeRefused(t *testing.T) {
	ts, sub, f := unsubServer(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	junk, _ := h.FolderByName("Junk")
	private := put(t, h, h.Inbox(), newsletter("inside@example.com", "one@example.com", "<https://10.0.0.1/leave>", true, ""), now.Add(-time.Hour), 0)
	redirect := put(t, h, h.Inbox(), newsletter("moved@example.com", "one@example.com", "<"+f.URL+"/moved>", true, ""), now.Add(-time.Hour), 0)
	spam := put(t, h, junk.ID, newsletter("spam@example.com", "one@example.com", "<"+f.URL+"/spam>, <mailto:spam-leave@example.com>", true, ""), now.Add(-time.Hour), 0)
	forged := put(t, h, h.Inbox(), newsletter("forged@example.com", "one@example.com", "<"+f.URL+"/forged>", true,
		"Authentication-Results: mx.example.com; dmarc=fail header.from=example.com\r\n"), now.Add(-time.Hour), 0)
	plain := put(t, h, h.Inbox(), simple("person@example.org", "one@example.com", "hello", "Tue, 01 Dec 2026 10:00:00 +0000", "hi"), now.Add(-time.Hour), 0)
	ts.indexMessages(t, h, 5)

	if a := ts.unsubscribe(t, mbOne, private, ""); refusal(a) != "refused/privateAddress" || a["unsubscribedAt"] != nil {
		t.Errorf("a private address: %v", a)
	}
	f.mu.Lock()
	f.code = http.StatusFound
	f.mu.Unlock()
	if a := ts.unsubscribe(t, mbOne, redirect, ""); refusal(a) != "refused/redirect" {
		t.Errorf("a redirect: %v", a)
	}
	if got := f.requests(); len(got) != 1 || !strings.HasPrefix(got[0], "POST /moved ") {
		t.Errorf("%q", got)
	}
	_, by := ts.sendersOf(t, mbOne, "")
	for _, s := range []string{"inside@example.com", "moved@example.com"} {
		if by[s]["state"] != "subscribed" {
			t.Errorf("%s after a refusal: %v", s, by[s])
		}
	}

	if a := ts.unsubscribe(t, mbOne, spam, `,"way":"oneClick"`); refusal(a) != "suspectSender" {
		t.Errorf("a POST to a sender in Junk: %v", a)
	}
	if a := ts.unsubscribe(t, mbOne, forged, ""); refusal(a) != "" || a["way"] != "link" { // the sender's page, never a POST
		t.Errorf("a sender that failed the checks: %v", a)
	}
	a := ts.unsubscribe(t, mbOne, spam, "") // the default passes on to the mail
	if refusal(a) != "" || a["way"] != "mailto" || len(sub.sent) != 1 {
		t.Errorf("a sender in Junk, by default: %v", a)
	}
	if got := f.requests(); len(got) != 1 {
		t.Errorf("a suspect sender got a request: %q", got)
	}

	if a := ts.unsubscribe(t, mbOne, plain, ""); refusal(a) != "noWay" {
		t.Errorf("a plain mail: %v", a)
	}
	if a := ts.unsubscribe(t, mbOne, private, `,"way":"mailto"`); refusal(a) != "noWay" {
		t.Errorf("a way the mail does not offer: %v", a)
	}
	for extra, want := range map[string]string{`,"emailId":"enope"`: "invalidArguments", `,"emailId":"` + plain + `","way":"post"`: "invalidArguments", ``: "invalidArguments"} {
		if got := errType(t, ts.subscriptions(t, `["Subscription/unsubscribe",{"accountId":"`+acct(mbOne)+`"`+extra+`},"u"]`), 0); got != want {
			t.Errorf("%s: %s", extra, got)
		}
	}
}

// By mail: the message the mailto: asks for goes to its one address from the address the mail was sent to (an
// alias here), through the normal sending path, and is in Sent.
func TestUnsubscribeMailto(t *testing.T) {
	ts, sub, f := unsubServer(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbTwo)
	id := put(t, h, h.Inbox(), newsletter("News <news@example.com>", "hello@example.com", "<mailto:leave+7@example.com?subject=Leave%20list%207&cc=other@example.com>, <"+f.URL+"/page>", false, ""), now.Add(-time.Hour), 0)
	ts.indexMessages(t, h, 1)

	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","`+CapSubscriptions+`"],"methodCalls":[["Subscription/unsubscribe",{"accountId":"`+acct(mbTwo)+`","emailId":"`+id+`"},"u"]]}`, userTwo, passTwo, nil)
	a := args(t, responses(t, r.json(t)), 0, "Subscription/unsubscribe")
	if refusal(a) != "" || a["way"] != "mailto" || a["sentEmailId"] == nil {
		t.Fatalf("%v", a)
	}
	if len(sub.sent) != 1 {
		t.Fatalf("%d sent", len(sub.sent))
	}
	s := sub.sent[0]
	if s.from != "hello@example.com" || strings.Join(s.rcpts, ",") != "leave+7@example.com" || !strings.Contains(s.msg, "From: hello@example.com\r\n") ||
		!strings.Contains(s.msg, "Subject: Leave list 7\r\n") || !strings.Contains(s.msg, "To: leave+7@example.com\r\n") || strings.Contains(s.msg, "other@example.com") {
		t.Errorf("%+v", s)
	}
	sent, _ := h.FolderByName("Sent")
	msgs, err := h.Messages(sent.ID)
	if err != nil || len(msgs) != 1 || emailID(msgs[0].Blob) != a["sentEmailId"] || msgs[0].Flags&store.FlagSeen == 0 {
		t.Fatalf("Sent: %v %v", msgs, err)
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// A linked account's mailto: goes through its own server, which keeps the copy in its Sent.
func TestUnsubscribeLinkedMailto(t *testing.T) {
	ts, sub, sender, _ := linkedServer(t)
	linked := ts.handle(t, mbLinked)
	id := put(t, linked, linked.Inbox(), newsletter("deals@example.com", linkedAddr, "<mailto:leave@example.com>", false, ""), time.Now().Add(-time.Hour), 0)
	ts.indexMessages(t, linked, 1)
	a := ts.unsubscribe(t, mbLinked, id, "")
	if refusal(a) != "" || a["way"] != "mailto" || a["sentEmailId"] != nil {
		t.Fatalf("%v", a)
	}
	if len(sender.sent) != 1 || len(sub.sent) != 0 || sender.sent[0].id != linkedLnk || !strings.Contains(sender.sent[0].msg, "From: "+linkedAddr+"\r\n") {
		t.Errorf("%+v %+v", sender.sent, sub.sent)
	}
	if _, by := ts.sendersOf(t, mbLinked, ""); by["deals@example.com"]["state"] != "unsubscribed" {
		t.Errorf("%v", by)
	}
}

// A normal link is answered as it is and never fetched; it counts against no rate. The ways the server carries out
// are at most five a minute.
func TestUnsubscribeLinkAndRate(t *testing.T) {
	ts, sub, f := unsubServer(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	link := f.URL + "/page?u=1&amp;x=%20y"
	page := put(t, h, h.Inbox(), newsletter("page@example.com", "one@example.com", "<"+link+">", false, ""), now.Add(-time.Hour), 0)
	var mails []string
	for i := range 6 {
		mails = append(mails, put(t, h, h.Inbox(), newsletter("m"+string(rune('a'+i))+"@example.com", "one@example.com", "<mailto:leave@example.com>", false, ""), now.Add(-time.Hour), 0))
	}
	ts.indexMessages(t, h, 7)
	for range 7 {
		if a := ts.unsubscribe(t, mbOne, page, ""); refusal(a) != "" || a["way"] != "link" || a["link"] != link {
			t.Fatalf("%v", a)
		}
	}
	if n := len(f.requests()); n != 0 {
		t.Errorf("a link was fetched: %d", n)
	}
	for i, id := range mails {
		a := ts.unsubscribe(t, mbOne, id, "")
		if want := map[bool]string{true: "", false: "rateLimit"}[i < 5]; refusal(a) != want {
			t.Errorf("%d: %v", i, a)
		}
	}
	if len(sub.sent) != 5 {
		t.Errorf("%d sent", len(sub.sent))
	}
	now = now.Add(time.Minute)
	if a := ts.unsubscribe(t, mbOne, mails[5], ""); refusal(a) != "" {
		t.Errorf("a minute later: %v", a)
	}
}
