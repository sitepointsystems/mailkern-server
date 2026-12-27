// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
)

// jmapCall makes a request to the JMAP listener as the proxy forwards it.
func jmapCall(t *testing.T, method, url, body, user, pass string) (int, http.Header, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "192.0.2.7")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v map[string]any
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &v)
	return resp.StatusCode, resp.Header, v
}

// The daemon serves JMAP on its own listener: 401 without credentials (the deploy check), the session with the
// mailbox file's login and the configured origin, the API, and nothing of the internal port.
func TestTheDaemonServesJMAP(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envJMAPAddr: "127.0.0.1:0", envJMAPURL: "https://mail.example.com",
	})
	if addrs.JMAP == "" {
		t.Fatalf("%+v", addrs)
	}
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, s, 220, "ESMTP")
	_ = s.Close()
	base := "http://" + addrs.JMAP
	if status, h, _ := jmapCall(t, http.MethodGet, base+"/.well-known/jmap", "", "", ""); status != 401 || h.Get("WWW-Authenticate") == "" {
		t.Fatalf("%d", status)
	}
	status, _, sess := jmapCall(t, http.MethodGet, base+"/.well-known/jmap", "", "One@example.com", "mailkern-test-pw")
	if status != 200 || sess["username"] != "one@example.com" || sess["apiUrl"] != "https://mail.example.com/jmap/api" {
		t.Fatalf("%d %v", status, sess)
	}
	if _, ok := sess["accounts"].(map[string]any)["m"+strings.ReplaceAll(mbOne.ID, "-", "")]; !ok {
		t.Fatalf("%v", sess["accounts"])
	}
	status, _, v := jmapCall(t, http.MethodPost, base+"/jmap/api", `{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Core/echo",{"ok":1},"c1"]]}`, "one@example.com", "mailkern-test-pw")
	if status != 200 || v["sessionState"] != sess["state"] {
		t.Fatalf("%d %v", status, v)
	}
	// The mail methods read the daemon's store: the new mailbox's default folders.
	acct := "m" + strings.ReplaceAll(mbOne.ID, "-", "")
	status, _, v = jmapCall(t, http.MethodPost, base+"/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[["Mailbox/query",{"accountId":"`+acct+`","filter":{"role":"inbox"}},"q"],["Mailbox/get",{"accountId":"`+acct+`","#ids":{"resultOf":"q","name":"Mailbox/query","path":"/ids"}},"g"]]}`, "one@example.com", "mailkern-test-pw")
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	if got := v["methodResponses"].([]any)[1].([]any)[1].(map[string]any)["list"].([]any); len(got) != 1 || got[0].(map[string]any)["name"] != "INBOX" {
		t.Fatalf("%v", v)
	}
	if status, _, _ := jmapCall(t, http.MethodGet, base+"/jmap/session", "", "one@example.com", "mailkern-wrong"); status != 401 {
		t.Fatalf("%d", status)
	}
	if status, _, _ := jmapCall(t, http.MethodGet, base+"/healthz", "", "", ""); status != 404 {
		t.Fatalf("healthz on the JMAP listener: %d", status)
	}
	if l := strings.Join(anyStrings(healthz(t, addrs.Internal)["listeners"]), ","); !strings.Contains(l, "jmap") {
		t.Fatalf("healthz listeners %v", l)
	}
}

// A message sent over JMAP goes down the SMTP submission path: two@ gets it through the spool and the
// delivery, with our Received field and without the Bcc, and one@'s draft moves to Sent. Without the control
// plane there is no outbound path, so an outside recipient is refused and nothing is sent.
func TestTheDaemonSendsJMAPSubmissions(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envJMAPAddr: "127.0.0.1:0",
	})
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, s, 220, "ESMTP")
	_ = s.Close()
	base := "http://" + addrs.JMAP
	acct := "m" + strings.ReplaceAll(mbOne.ID, "-", "")
	api := func(calls string) []any {
		t.Helper()
		status, _, v := jmapCall(t, http.MethodPost, base+"/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+calls+`]}`, "one@example.com", "mailkern-test-pw")
		if status != 200 {
			t.Fatalf("%d %v", status, v)
		}
		return v["methodResponses"].([]any)
	}
	resp := func(rs []any, i int) map[string]any { return rs[i].([]any)[1].(map[string]any) }
	rs := api(`["Mailbox/query",{"accountId":"` + acct + `","filter":{"role":"drafts"}},"d"],["Mailbox/query",{"accountId":"` + acct + `","filter":{"role":"sent"}},"s"]`)
	drafts := resp(rs, 0)["ids"].([]any)[0].(string)
	sent := resp(rs, 1)["ids"].([]any)[0].(string)
	draft := func(to string) string {
		return `"mailboxIds":{"` + drafts + `":true},"keywords":{"$draft":true},"from":[{"email":"one@example.com"}],"to":[{"email":"` + to + `"}],` +
			`"bcc":[{"email":"one@example.com"}],"subject":"over jmap","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"Sent over JMAP."}}`
	}
	rs = api(`["Email/set",{"accountId":"` + acct + `","create":{"d":{` + draft("two@example.com") + `}}},"e"],` +
		`["EmailSubmission/set",{"accountId":"` + acct + `","create":{"s":{"identityId":"i1","emailId":"#d"}},"onSuccessUpdateEmail":{"#s":{"mailboxIds":{"` + sent + `":true},"keywords/$draft":null}}},"s"],` +
		`["Email/get",{"accountId":"` + acct + `","ids":["#d"],"properties":["mailboxIds","keywords"]},"g"]`)
	if made := resp(rs, 1)["created"]; made == nil || len(rs) != 4 {
		t.Fatalf("%v", rs)
	}
	if got := resp(rs, 3)["list"].([]any)[0].(map[string]any); got["mailboxIds"].(map[string]any)[sent] != true || len(got["keywords"].(map[string]any)) != 0 {
		t.Fatalf("%v", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	var got []string
	for time.Now().Before(deadline) {
		if got = delivered(t, root, mbTwo); len(got) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// one@ was a Bcc recipient too: its copy is delivered beside the one in Sent
	if len(got) != 1 || !strings.Contains(got[0], "Subject: over jmap") || !strings.Contains(got[0], "by mx.example.com (Mailkern) with ESMTPSA") ||
		strings.Contains(strings.ToLower(got[0]), "\nbcc:") || !strings.Contains(got[0], "Sent over JMAP.") {
		t.Fatalf("%q", got)
	}

	rs = api(`["Email/set",{"accountId":"` + acct + `","create":{"d":{` + draft("friend@example.net") + `}}},"e"],` +
		`["EmailSubmission/set",{"accountId":"` + acct + `","create":{"s":{"identityId":"i1","emailId":"#d"}}},"s"]`)
	se := resp(rs, 1)["notCreated"].(map[string]any)["s"].(map[string]any)
	if se["type"] != "invalidRecipients" || anyStrings(se["invalidRecipients"])[0] != "friend@example.net" {
		t.Fatalf("%v", se)
	}
}

// On the daemon: an event stream is open, a message is uploaded and imported, the stream says the Email state
// changed and closes (closeafter=state), and the imported message downloads as it was uploaded.
func TestTheDaemonPushesAndServesBlobs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root, envJMAPAddr: "127.0.0.1:0",
	})
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, s, 220, "ESMTP")
	_ = s.Close()
	base := "http://" + addrs.JMAP
	acct := "m" + strings.ReplaceAll(mbOne.ID, "-", "")
	do := func(method, path, contentType string, body io.Reader) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, base+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-Proto", "https")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.SetBasicAuth("one@example.com", "mailkern-test-pw")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	stream := do(http.MethodGet, "/jmap/eventsource?types=Email&closeafter=state&ping=0", "", nil)
	defer stream.Body.Close()
	if stream.StatusCode != 200 || stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %v", stream.StatusCode, stream.Header)
	}
	events := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(stream.Body) // the whole stream: it closes after its state event
		events <- string(b)
	}()

	msg := "From: one@example.com\r\nTo: one@example.com\r\nSubject: uploaded\r\nMessage-ID: <up@example.com>\r\n\r\nUploaded over JMAP.\r\n"
	resp := do(http.MethodPost, "/jmap/upload/"+acct+"/", "message/rfc822", strings.NewReader(msg))
	var up map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&up)
	resp.Body.Close()
	if resp.StatusCode != 201 || up["size"] != float64(len(msg)) {
		t.Fatalf("%d %v", resp.StatusCode, up)
	}
	using := `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[`
	status, _, v := jmapCall(t, http.MethodPost, base+"/jmap/api", using+`["Mailbox/query",{"accountId":"`+acct+`","filter":{"role":"inbox"}},"q"]]}`, "one@example.com", "mailkern-test-pw")
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	inbox := v["methodResponses"].([]any)[0].([]any)[1].(map[string]any)["ids"].([]any)[0].(string)
	status, _, v = jmapCall(t, http.MethodPost, base+"/jmap/api", using+
		`["Email/import",{"accountId":"`+acct+`","emails":{"i":{"blobId":"`+up["blobId"].(string)+`","mailboxIds":{"`+inbox+`":true}}}},"i"]]}`, "one@example.com", "mailkern-test-pw")
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	imported := v["methodResponses"].([]any)[0].([]any)[1].(map[string]any)
	created, ok := imported["created"].(map[string]any)["i"].(map[string]any)
	if !ok {
		t.Fatalf("%v", imported)
	}
	select {
	case got := <-events:
		if !strings.Contains(got, "event: state\n") || !strings.Contains(got, `"Email":"`+imported["newState"].(string)+`"`) {
			t.Fatalf("%q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no state event")
	}
	dl := do(http.MethodGet, "/jmap/download/"+acct+"/"+created["blobId"].(string)+"/uploaded.eml?accept=message/rfc822", "", nil)
	body, _ := io.ReadAll(dl.Body)
	dl.Body.Close()
	if dl.StatusCode != 200 || string(body) != msg || dl.Header.Get("Content-Disposition") != "attachment; filename=uploaded.eml" {
		t.Fatalf("%d %q %v", dl.StatusCode, body, dl.Header)
	}
}

func TestBadJMAPSettingsStopTheDaemon(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no logins":      {envSMTPDomains: "example.com", envJMAPAddr: "127.0.0.1:0"},
		"not an address": {envMailboxes: mailboxFile(t), envJMAPAddr: "8443"},
		"an http origin": {envMailboxes: mailboxFile(t), envJMAPAddr: "127.0.0.1:0", envJMAPURL: "http://mail.example.com"},
	} {
		env[envSpoolDir] = t.TempDir()
		env[envStoreDir] = filepath.Join(t.TempDir(), "mailkern-mail")
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the JMAP settings are not valid") {
			t.Fatalf("%s: log %s", name, logs.String())
		}
	}
}

// JMAP asks the control plane with protocol "jmap".
func TestControlPlaneJMAPLogins(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case !strings.Contains(string(body), `"protocol":"jmap"`):
			w.WriteHeader(400)
		case strings.Contains(string(body), `"username":"one@example.com"`):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
				`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["jmap"],"state":"active","accepts_mail":true}`)
		case strings.Contains(string(body), `"username":"imaponly@example.com"`):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(403)
			io.WriteString(w, `{"type":"x","title":"x","status":403,"code":"protocol_not_allowed"}`)
		case strings.Contains(string(body), `"username":"down@example.com"`):
			w.WriteHeader(503)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(401)
			io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"bad_login"}`)
		}
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	logins := controlPlaneJMAPLogins{client}
	ip := netip.MustParseAddr("192.0.2.7")
	if acc, err := logins.Authenticate(context.Background(), "one@example.com", "mailkern-test-pw", ip); err != nil || acc.Mailbox != mbOne {
		t.Fatalf("%+v %v", acc, err)
	}
	var refused *jmapd.Refused
	if _, err := logins.Authenticate(context.Background(), "imaponly@example.com", "mailkern-test-pw", ip); !errors.As(err, &refused) || refused.Reason != "protocol_not_allowed" {
		t.Fatalf("JMAP off: %v", err)
	}
	if _, err := logins.Authenticate(context.Background(), "two@example.com", "mailkern-wrong", ip); !errors.Is(err, jmapd.ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := logins.Authenticate(context.Background(), "down@example.com", "mailkern-test-pw", ip); !errors.Is(err, jmapd.ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
}

// The mailbox over MCP (#2268) asks the control plane for an app password only; a mailbox file has none, so there the
// path does not exist.
func TestTheMailboxOverMCPTakesAppPasswordsOnly(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"app_password_only":true`) || !strings.Contains(string(body), `"protocol":"jmap"`) || !strings.Contains(string(body), `"password":"mailkern-app-pw"`) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(401)
			io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"unauthenticated"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
			`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["jmap"],"state":"active","accepts_mail":true}`)
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	var logins jmapd.Authenticator = controlPlaneJMAPLogins{client}
	app, ok := logins.(jmapd.AppPasswords)
	if !ok {
		t.Fatal("the control plane's logins take no app passwords")
	}
	ip := netip.MustParseAddr("192.0.2.7")
	if acc, err := app.AuthenticateAppPassword(context.Background(), "one@example.com", "mailkern-app-pw", ip); err != nil || acc.Mailbox != mbOne {
		t.Fatalf("%+v %v", acc, err)
	}
	if _, err := app.AuthenticateAppPassword(context.Background(), "one@example.com", "mailkern-own-pw", ip); !errors.Is(err, jmapd.ErrBadLogin) {
		t.Fatalf("own password: %v", err)
	}
	var file jmapd.Authenticator = fileJMAPLogins{}
	if _, ok := file.(jmapd.AppPasswords); ok {
		t.Fatal("a mailbox file takes app passwords")
	}
}
