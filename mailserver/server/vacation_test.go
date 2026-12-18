// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #836 on the daemon: one@ switches its vacation response on over JMAP; two@ (a mailbox of this server, so the
// reply never leaves it) writes to one@ twice; one@ gets both messages, and two@ gets exactly one reply, sent down
// the submission path with RFC 3834's fields, which itself gets no reply.
func TestTheDaemonSendsVacationReplies(t *testing.T) {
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
	acctOf := func(id string) string { return "m" + strings.ReplaceAll(id, "-", "") }
	api := func(user, using, calls string) []any {
		t.Helper()
		status, _, v := jmapCall(t, http.MethodPost, base+"/jmap/api", `{"using":["urn:ietf:params:jmap:core",`+using+`],"methodCalls":[`+calls+`]}`, user, "mailkern-test-pw")
		if status != 200 {
			t.Fatalf("%d %v", status, v)
		}
		return v["methodResponses"].([]any)
	}
	resp := func(rs []any, i int) map[string]any { return rs[i].([]any)[1].(map[string]any) }

	one := acctOf(mbOne.ID)
	rs := api("one@example.com", `"urn:ietf:params:jmap:vacationresponse"`, `["VacationResponse/set",{"accountId":"`+one+`","update":{"singleton":{"isEnabled":true,"subject":"Away until Monday","textBody":"I read mail on Monday."}}},"s"]`)
	if s := resp(rs, 0); s["newState"] != "1" {
		t.Fatalf("%v", rs)
	}

	two := acctOf(mbTwo.ID)
	send := func() {
		t.Helper()
		rs := api("two@example.com", `"urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"`, `["Mailbox/query",{"accountId":"`+two+`","filter":{"role":"drafts"}},"d"]`)
		drafts := resp(rs, 0)["ids"].([]any)[0].(string)
		rs = api("two@example.com", `"urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"`,
			`["Email/set",{"accountId":"`+two+`","create":{"d":{"mailboxIds":{"`+drafts+`":true},"from":[{"email":"two@example.com"}],"to":[{"email":"one@example.com"}],`+
				`"subject":"Lunch?","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"Lunch on Friday?"}}}}},"e"],`+
				`["EmailSubmission/set",{"accountId":"`+two+`","create":{"s":{"identityId":"i1","emailId":"#d"}}},"s"]`)
		if resp(rs, 1)["created"] == nil {
			t.Fatalf("%v", rs)
		}
	}
	replies := func() []string {
		var out []string
		for _, m := range delivered(t, root, mbTwo) {
			if strings.Contains(m, "Auto-Submitted: auto-replied") {
				out = append(out, m)
			}
		}
		return out
	}
	wait := func(cond func() bool) bool {
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if cond() {
				return true
			}
		}
		return false
	}

	send()
	if !wait(func() bool { return len(replies()) == 1 }) {
		t.Fatalf("no reply; one@ has %d messages", len(delivered(t, root, mbOne)))
	}
	r := replies()[0]
	for _, want := range []string{"From: <one@example.com>", "To: <two@example.com>", "Subject: Away until Monday", "In-Reply-To: <",
		"I read mail on Monday.", "by mx.example.com (Mailkern) with ESMTPSA"} {
		if !strings.Contains(r, want) {
			t.Fatalf("no %q in\n%s", want, r)
		}
	}

	send()
	if !wait(func() bool { return countLunch(delivered(t, root, mbOne)) == 2 }) {
		t.Fatal("one@ did not get the second message")
	}
	time.Sleep(300 * time.Millisecond) // a second reply, if one were made, has time to arrive
	if n := len(replies()); n != 1 {
		t.Fatalf("%d replies to one sender", n)
	}
	// the reply reached two@, and one@ got nothing back from it: two@ has no response, and it is automatic mail
	for _, m := range delivered(t, root, mbOne) {
		if strings.Contains(m, "Auto-Submitted") {
			t.Fatalf("one@ got automatic mail back:\n%s", m)
		}
	}
}

func countLunch(msgs []string) int {
	n := 0
	for _, m := range msgs {
		if strings.Contains(m, "Subject: Lunch?") {
			n++
		}
	}
	return n
}
