// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testServiceToken = "mailkern-test-service-token-0123456789abcdef"

// fakeControlPlane answers /internal/v1/recipients/ as the PHP side does: one@example.com is mailbox one, any other
// address in example.com is unknown, other domains are not local.
func fakeControlPlane(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testServiceToken {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(401)
			io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"unauthenticated"}`)
			return
		}
		addr, ok := strings.CutPrefix(r.URL.Path, "/internal/v1/recipients/")
		switch {
		case ok && addr == "one@example.com":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
				`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["imap","smtp"],"state":"active","accepts_mail":true}`)
		case ok && strings.HasSuffix(addr, "@example.com"):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"unknown_recipient"}`)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"not_local"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// With MK_MAIL_CONTROL_PLANE_URL the control plane says which addresses are mailboxes, and mail reaches them.
func TestTheDaemonDeliversFromTheControlPlane(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	cp := fakeControlPlane(t)
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envControlPlane: cp.URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	for _, s := range []struct {
		cmd      string
		code     int
		contains string
	}{
		{"EHLO client.example.org", 250, "SIZE"},
		{"MAIL FROM:<sender@example.org>", 250, "Ok"},
		{"RCPT TO:<One@example.com>", 250, "Ok"},
		{"RCPT TO:<nobody@example.com>", 550, "5.1.1"},
		{"RCPT TO:<one@example.org>", 550, "Relaying denied"},
		{"RCPT TO:<Postmaster>", 451, "4.3.0"},
		{"DATA", 354, ""},
	} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, s.contains)
	}
	w := c.DotWriter()
	_, _ = w.Write([]byte("Subject: from the control plane\r\n\r\nHello.\r\n"))
	_ = w.Close()
	expect(t, c, 250, "queued")
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")

	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != 1.0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	one := delivered(t, root, mbOne)
	if len(one) != 1 || !strings.HasSuffix(one[0], "Subject: from the control plane\r\n\r\nHello.\r\n") {
		t.Fatalf("%d messages: %q", len(one), one)
	}
	// #1695: an answer without mailbox_address (a control plane before it) decodes, and Delivered-To is the recipient
	if !strings.HasPrefix(one[0], "Return-Path: <sender@example.org>\r\nX-Original-To: one@example.com\r\nDelivered-To: one@example.com\r\n") {
		t.Fatalf("%q", one[0])
	}
	// With the control plane the trace is shipped to it (M1.13): /healthz shows the shipper beside the journal.
	tr := healthz(t, addrs.Internal)["trace"].(map[string]any)
	if ship, ok := tr["shipping"].(map[string]any); !ok || ship["state"] != "ok" || tr["state"] != "ok" || tr["written"].(float64) < 1 {
		t.Fatalf("%v", tr)
	}
	// With the control plane the outbound spool (#1553) is open next to the inbound one, and /healthz shows it.
	sp := healthz(t, addrs.Internal)["spool"].(map[string]any)
	out, ok := sp["outbound"].(map[string]any)
	if !ok || out["state"] != "ok" || out["files"] != 0.0 || out["damaged"] != 0.0 || out["max_files"] != 10000.0 || sp["state"] != "ok" {
		t.Fatalf("spool %v", sp)
	}
	if info, err := os.Stat(filepath.Join(root, "spool", "outbound", "damaged")); err != nil || !info.IsDir() {
		t.Fatalf("no outbound spool directory: %v", err)
	}
	// With the control plane the sweep of leftovers runs, and /healthz shows it (#1772).
	if sweep, ok := healthz(t, addrs.Internal)["erasure_sweep"].(map[string]any); !ok || sweep["unknown"] == nil {
		t.Fatalf("erasure sweep %v", sweep)
	}
}

// A delivery report waiting in the control plane reaches the sending mailbox's INBOX as a multipart/report from
// the null sender, and is confirmed (M2.5).
func TestADeliveryReportReachesTheSendersInbox(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	confirmed := make(chan string, 2)
	mailbox := `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",` +
		`"store":{"tenant":"` + mbOne.Tenant + `","mailbox":"` + mbOne.ID + `"},"quota":{"bytes":0,"messages":0},"protocols":["imap","smtp"],"state":"active","accepts_mail":true}`
	report := `{"reports":[{"id":"rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM","kind":"failed","mailbox":"one@example.com","recipient":"friend@example.net",` +
		`"status":"5.1.1","diagnostic":"smtp; 550 5.1.1 user unknown","occurred_at":"2026-12-06T11:59:00.000Z",` +
		`"message":{"id":"msg_01KC0Q3W5Z9N7RB4XAV2D6HJTN","message_id":"<a1@example.com>","subject":"mailkern hello","sent_at":"2026-12-06T11:00:00.000Z"},` +
		`"headers":"From: one@example.com\r\nSubject: mailkern hello\r\n"}]}`
	var sent bool
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testServiceToken {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.URL.Path == "/internal/v1/recipients/one@example.com":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, mailbox)
		case r.URL.Path == "/internal/v1/reports":
			w.Header().Set("Content-Type", "application/json")
			if sent {
				io.WriteString(w, `{"reports":[]}`)
				return
			}
			io.WriteString(w, report)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/done"):
			sent = true
			confirmed <- r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"not_local"}`)
		}
	}))
	t.Cleanup(cp.Close)
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envControlPlane: cp.URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	select {
	case p := <-confirmed:
		if p != "/internal/v1/reports/rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM/done" {
			t.Fatal(p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the report was not confirmed")
	}
	var got []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = delivered(t, root, mbOne); len(got) == 1 {
			break
		}
	}
	if len(got) != 1 {
		t.Fatalf("%d messages in mailbox one", len(got))
	}
	m := got[0]
	if !strings.HasPrefix(m, "Return-Path: <>\r\n") || !strings.Contains(m, "From: Mail Delivery System <MAILER-DAEMON@mx.example.com>\r\n") ||
		!strings.Contains(m, "report-type=delivery-status") || !strings.Contains(m, "Final-Recipient: rfc822; friend@example.net\r\nAction: failed\r\nStatus: 5.1.1\r\n") ||
		!strings.Contains(m, "Content-Type: text/rfc822-headers\r\n\r\nFrom: one@example.com\r\nSubject: mailkern hello\r\n") {
		t.Fatalf("%q", m)
	}
	// startDaemon's check wants an SMTP connection in the log.
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")
	_ = c.Close()
}

func TestBadControlPlaneSettingsStopTheDaemon(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no token":         {envControlPlane: "http://127.0.0.1:1"},
		"short token":      {envControlPlane: "http://127.0.0.1:1", envServiceToken: "mailkern-short"},
		"bad url":          {envControlPlane: "web:8081", envServiceToken: testServiceToken},
		"with a file":      {envControlPlane: "http://127.0.0.1:1", envServiceToken: testServiceToken, envMailboxes: mailboxFile(t)},
		"with the domains": {envControlPlane: "http://127.0.0.1:1", envServiceToken: testServiceToken, envSMTPDomains: "example.com"},
	} {
		env[envHostname] = "mx.example.com"
		env[envSpoolDir] = t.TempDir()
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the mailbox settings are not valid") || strings.Contains(logs.String(), "mailkern-short") || strings.Contains(logs.String(), testServiceToken) {
			t.Fatalf("%s: log %s", name, logs.String())
		}
	}
}
