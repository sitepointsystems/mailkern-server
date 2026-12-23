// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// catchAllControlPlane answers as the PHP side does (#1704): inbox@example.com is mailbox one and the catch-all of
// post.example.com while on; full.example.com's catch-all is mailbox two, with room for one message. Turning off writes
// domain.changed into the change feed.
type catchAllControlPlane struct {
	off    atomic.Bool
	polled atomic.Bool // the feed was read from its head, so a change after it is seen
}

func (cp *catchAllControlPlane) serve(t *testing.T) *httptest.Server {
	t.Helper()
	answer := func(w http.ResponseWriter, address, own, via string, mb store.Mailbox, messages int) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"address": address, "tenant_id": "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA", "mailbox_id": "mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",
			"store": map[string]any{"tenant": mb.Tenant, "mailbox": mb.ID}, "quota": map[string]any{"bytes": 0, "messages": messages},
			"protocols": []string{"imap", "smtp"}, "state": "active", "accepts_mail": true, "mailbox_address": own, "via": via,
		})
	}
	problem := func(w http.ResponseWriter, status int, code string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "x", "title": "x", "status": status, "code": code})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testServiceToken {
			problem(w, 401, "unauthenticated")
			return
		}
		addr, recipient := strings.CutPrefix(r.URL.Path, "/internal/v1/recipients/")
		switch {
		case r.URL.Path == "/internal/v1/auth":
			var req map[string]string
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["username"] != "inbox@example.com" || req["password"] != "mailkern-test-pw" {
				problem(w, 401, "bad_login")
				return
			}
			answer(w, "inbox@example.com", "inbox@example.com", "mailbox", mbOne, 0)
		case r.URL.Path == "/internal/v1/changes":
			w.Header().Set("Content-Type", "application/json")
			after := r.URL.Query().Get("after")
			if after == "latest" {
				cp.polled.Store(true)
			}
			if cp.off.Load() && after == "0" {
				io.WriteString(w, `{"changes":[{"id":1,"kind":"domain.changed","tenant_store_id":"`+mbOne.Tenant+`","mailbox_store_id":null,"domain":"post.example.com","address":null}],"next_cursor":1,"more":false,"reset":false}`)
				return
			}
			head := "0"
			if cp.off.Load() {
				head = "1"
			}
			io.WriteString(w, `{"changes":[],"next_cursor":`+head+`,"more":false,"reset":false}`)
		case recipient && addr == "inbox@example.com":
			answer(w, addr, addr, "mailbox", mbOne, 0)
		case recipient && strings.HasSuffix(addr, "@post.example.com") && !cp.off.Load():
			answer(w, addr, "inbox@example.com", "catch_all", mbOne, 0)
		case recipient && strings.HasSuffix(addr, "@full.example.com"):
			answer(w, addr, "two@full.example.com", "catch_all", mbTwo, 1)
		case recipient && (strings.HasSuffix(addr, "@post.example.com") || strings.HasSuffix(addr, "@example.com")):
			problem(w, 404, "unknown_recipient")
		default:
			problem(w, 404, "not_local")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// #1705, plan #1695 slice S3, acceptance tests 1, 2, 5 and 6 over real SMTP and IMAP: mail to addresses that are no
// mailbox lands in the catch-all mailbox, one copy per address, with X-Original-To first; a full catch-all mailbox
// answers 452 4.2.2; and once the catch-all is off, the change feed makes the next RCPT 550 5.1.1.
func TestTheDaemonDeliversToACatchAll(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	cp := &catchAllControlPlane{}
	addrs := startIMAP(t, map[string]string{
		envHostname: imapHost, envControlPlane: cp.serve(t).URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
	})
	s, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect(t, s, 220, "ESMTP")
	say := func(code int, contains, cmd string) {
		t.Helper()
		_ = s.PrintfLine("%s", cmd)
		expect(t, s, code, contains)
	}
	say(250, "", "EHLO client.example.org")
	entries := 0.0
	send := func(rcpts ...string) {
		t.Helper()
		say(250, "", "MAIL FROM:<sender@example.org>")
		for _, r := range rcpts {
			say(250, "", "RCPT TO:<"+r+">")
		}
		say(354, "", "DATA")
		w := s.DotWriter()
		_, _ = io.WriteString(w, "From: sender@example.org\r\nTo: "+strings.Join(rcpts, ", ")+"\r\nCc: other@post.example.com\r\nSubject: for the catch-all\r\n\r\nHello.\r\n")
		_ = w.Close()
		expect(t, s, 250, "queued")
		entries++
		deadline := time.Now().Add(5 * time.Second)
		for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != entries {
			if time.Now().After(deadline) {
				t.Fatal("not delivered")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	send("abc123@post.example.com")
	send("aaa@post.example.com", "bbb@post.example.com")

	tc, err := tls.Dial("tcp", addrs.IMAPS, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	c := &imapConn{t: t, conn: tc, r: bufio.NewReader(tc)}
	c.line()
	c.want("LOGIN inbox@example.com mailkern-test-pw", "OK")
	if u := c.want("SELECT INBOX", "OK [READ-WRITE]"); !contains(u, "* 3 EXISTS") {
		t.Fatalf("%q", u)
	}
	got := map[string]bool{}
	for _, n := range []string{"1", "2", "3"} {
		header := strings.Join(c.want("FETCH "+n+" BODY.PEEK[HEADER]", "OK"), "\r\n")
		// the first address of the receiving domain in the header is the original recipient
		at := strings.Index(header, "@post.example.com")
		if at < 0 {
			t.Fatalf("%q", header)
		}
		line := header[strings.LastIndex(header[:at], "\r\n")+2 : at]
		to, ok := strings.CutPrefix(line, "X-Original-To: ")
		if !ok || !strings.Contains(header, "\r\nX-Original-To: "+to+"@post.example.com\r\nDelivered-To: inbox@example.com\r\n") {
			t.Fatalf("%q", header)
		}
		got[to] = true
	}
	if len(got) != 3 || !got["abc123"] || !got["aaa"] || !got["bbb"] {
		t.Fatalf("%v", got)
	}
	c.want("LOGOUT", "OK")

	// the other domain's catch-all mailbox has room for one message
	send("first@full.example.com")
	say(250, "", "MAIL FROM:<sender@example.org>")
	say(452, "4.2.2", "RCPT TO:<second@full.example.com>")
	say(250, "", "RCPT TO:<abc123@post.example.com>")

	// turned off: its cached answers go with the change feed, long before their 60 s
	deadline := time.Now().Add(20 * time.Second)
	for !cp.polled.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the change feed is not read")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cp.off.Store(true)
	for {
		_ = s.PrintfLine("RCPT TO:<abc123@post.example.com>")
		code, text, _ := s.ReadResponse(0)
		if code == 550 && strings.Contains(text, "5.1.1") {
			break
		}
		if code != 250 || time.Now().After(deadline) {
			t.Fatalf("%d %s", code, text)
		}
		time.Sleep(200 * time.Millisecond)
	}
	say(250, "", "RCPT TO:<inbox@example.com>")
}
