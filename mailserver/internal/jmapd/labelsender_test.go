// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// senderSetup makes a label in mailbox one and returns its id and keyword, the handle and the folders by role
// ("" for the Inbox's name INBOX, and any folder made by name).
func senderSetup(t *testing.T, ts *testServer) (id, keyword string, h *store.Handle, folders map[string]string) {
	t.Helper()
	a := acct(mbOne)
	s := args(t, labelCall(t, ts, userOne, passOne, `["Label/set",{"accountId":"`+a+`","create":{"c":{"name":"Customers/Example Net"}}},"s"]`), 0, "Label/set")
	c := path(s, "created", "c").(map[string]any)
	h = ts.handle(t, mbOne)
	folders = map[string]string{}
	for _, f := range h.Folders() {
		switch {
		case f.Name == "INBOX":
			folders["inbox"] = f.ID
		case f.Role != "":
			folders[f.Role] = f.ID
		}
	}
	for _, role := range []string{"junk", "trash"} {
		if folders[role] == "" {
			t.Fatalf("no %s folder: %v", role, folders)
		}
	}
	return c["id"].(string), c["keyword"].(string), h, folders
}

func appendFrom(t *testing.T, h *store.Handle, folder, from string, keywords ...string) {
	t.Helper()
	if _, err := h.Append(folder, strings.NewReader("From: "+from+"\r\nTo: one@example.com\r\nSubject: Hello\r\n\r\nHello\r\n"), time.Now(), 0, keywords); err != nil {
		t.Fatal(err)
	}
}

// waitRun asks Label/applyToSenderStatus until the account's run has ended, and returns it. It waits until shortly
// before the test's own deadline (go test -timeout), not a fixed time (#1429): a slow disk makes the test slow, not
// failed, and a run that hangs still fails, with this message rather than the timeout's panic. Without a deadline
// (-timeout 0) it waits as long as it takes.
func waitRun(t *testing.T, ts *testServer) map[string]any {
	t.Helper()
	a := acct(mbOne)
	deadline, ok := t.Deadline()
	if ok {
		deadline = deadline.Add(-waitRunMargin(time.Until(deadline)))
	}
	for ; !ok || time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		st := args(t, labelCall(t, ts, userOne, passOne, `["Label/applyToSenderStatus",{"accountId":"`+a+`"},"r"]`), 0, "Label/applyToSenderStatus")
		run, _ := st["run"].(map[string]any)
		if run != nil && run["running"] == false {
			return run
		}
	}
	t.Fatal("the run did not end before the test's deadline")
	return nil
}

// waitRunMargin is the time waitRun leaves before the test's deadline, for the failure to be reported: a tenth of the
// time left, at least a second and at most half a minute.
func waitRunMargin(left time.Duration) time.Duration {
	return min(max(left/10, time.Second), 30*time.Second)
}

// #1157 S5: the mail from an address, or a domain, is counted and labelled in every folder but Junk and Trash: the
// From field's address exactly, without case, or its domain exactly. A message that has the label is left alone, so
// a second run changes nothing; the log names no address.
func TestLabelSenderCountsAndLabels(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	id, kw, h, folders := senderSetup(t, ts)
	work, err := h.CreateFolder("Work")
	if err != nil {
		t.Fatal(err)
	}
	appendFrom(t, h, folders["inbox"], `"Billing" <Billing@Example.NET>`)
	appendFrom(t, h, folders["inbox"], `billing@example.net`)
	appendFrom(t, h, folders["inbox"], `billing@example.net`, kw) // labelled already
	appendFrom(t, h, work.ID, `Someone <someone@example.org>, billing@example.net`)
	appendFrom(t, h, folders["inbox"], `billing@mail.example.net`)              // another domain
	appendFrom(t, h, folders["inbox"], `"billing@example.net" <x@example.org>`) // the name is not the address
	appendFrom(t, h, folders["inbox"], `other@example.net`)
	appendFrom(t, h, folders["junk"], `billing@example.net`)
	appendFrom(t, h, folders["trash"], `billing@example.net`)

	count := func(sender string) map[string]any {
		return args(t, labelCall(t, ts, userOne, passOne, `["Label/applyToSender",{"accountId":"`+a+`","labelId":"`+id+`",`+sender+`,"onlyCount":true},"c"]`), 0, "Label/applyToSender")
	}
	if c := count(`"from":"BILLING@example.net"`); c["found"] != float64(4) || c["toLabel"] != float64(3) {
		t.Fatalf("from: %v", c)
	}
	if c := count(`"domain":"example.net"`); c["found"] != float64(5) || c["toLabel"] != float64(4) {
		t.Fatalf("domain: %v", c)
	}
	if c := count(`"domain":"example.com"`); c["found"] != float64(0) {
		t.Fatalf("no mail: %v", c)
	}

	s := args(t, labelCall(t, ts, userOne, passOne, `["Label/applyToSender",{"accountId":"`+a+`","labelId":"`+id+`","from":"billing@example.net"},"r"]`), 0, "Label/applyToSender")
	if run := s["run"].(map[string]any); run["labelId"] != id || run["from"] != "billing@example.net" {
		t.Fatalf("%v", s)
	}
	run := waitRun(t, ts)
	if run["found"] != float64(4) || run["labelled"] != float64(3) || run["alreadyLabelled"] != float64(1) || run["failed"] != float64(0) || run["ended"] == nil {
		t.Fatalf("%v", run)
	}
	q := args(t, labelCall(t, ts, userOne, passOne, `["Email/query",{"accountId":"`+a+`","filter":{"hasKeyword":"`+kw+`"},"calculateTotal":true},"q"]`), 0, "Email/query")
	if q["total"] != float64(4) {
		t.Fatalf("%v", q)
	}
	for _, role := range []string{"junk", "trash"} {
		msgs, _ := h.Messages(folders[role])
		if len(msgs) != 1 || len(msgs[0].Keywords) != 0 {
			t.Fatalf("%s: %+v", role, msgs)
		}
	}

	// again: nothing changes
	state := h.State()
	labelCall(t, ts, userOne, passOne, `["Label/applyToSender",{"accountId":"`+a+`","labelId":"`+id+`","from":"billing@example.net"},"r"]`)
	if run := waitRun(t, ts); run["labelled"] != float64(0) || run["alreadyLabelled"] != float64(4) {
		t.Fatalf("%v", run)
	}
	if h.State() != state {
		t.Fatal("a second run changed the mailbox")
	}
	if logs := ts.logs.String(); strings.Contains(strings.ToLower(logs), "billing") || strings.Contains(logs, "example.net") || !strings.Contains(logs, "a sender's mail labelled") {
		t.Fatalf("%s", logs)
	}
}

// Arguments that are refused: from and domain both or neither, an address or domain that is not one, a label that
// is not on the list; and a linked or unknown account.
func TestLabelSenderRefuses(t *testing.T) {
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	id, _, _, _ := senderSetup(t, ts)
	for _, tc := range []struct{ argsJSON, want string }{
		{`"labelId":"` + id + `"`, "invalidArguments"},
		{`"labelId":"` + id + `","from":"a@example.net","domain":"example.net"`, "invalidArguments"},
		{`"labelId":"` + id + `","from":"example.net"`, "invalidArguments"},
		{`"labelId":"` + id + `","from":"a b@example.net"`, "invalidArguments"},
		{`"labelId":"` + id + `","domain":"@example.net"`, "invalidArguments"},
		{`"labelId":"` + id + `","domain":".example.net"`, "invalidArguments"},
		{`"labelId":"nope0000","from":"a@example.net"`, "invalidArguments"},
		{`"from":"a@example.net"`, "invalidArguments"},
	} {
		rs := labelCall(t, ts, userOne, passOne, `["Label/applyToSender",{"accountId":"`+a+`",`+tc.argsJSON+`},"r"]`)
		if rs[0][0] != "error" || rs[0][1].(map[string]any)["type"] != tc.want {
			t.Fatalf("%s: %v", tc.argsJSON, rs[0])
		}
	}
	rs := labelCall(t, ts, userOne, passOne, `["Label/applyToSenderStatus",{"accountId":"`+a+`"},"r"],["Label/applyToSender",{"accountId":"nope","labelId":"`+id+`","from":"a@example.net"},"x"]`)
	if st := args(t, rs, 0, "Label/applyToSenderStatus"); st["run"] != nil {
		t.Fatalf("%v", st)
	}
	if rs[1][0] != "error" || rs[1][1].(map[string]any)["type"] != "accountNotFound" {
		t.Fatalf("%v", rs[1])
	}
}

// The plan's acceptance: 5,000 messages from the address are labelled in the background, and the mailbox answers
// while the run goes; a second run labels none.
func TestLabelSenderFiveThousand(t *testing.T) {
	if testing.Short() {
		t.Skip("5,000 messages")
	}
	ts := newTestServer(t, nil)
	a := acct(mbOne)
	id, kw, h, folders := senderSetup(t, ts)
	const n = 5000
	for i := range n {
		appendFrom(t, h, folders["inbox"], "Customer "+strconv.Itoa(i%7)+" <orders@example.net>")
	}
	appendFrom(t, h, folders["inbox"], "someone@example.org")
	start := time.Now()
	labelCall(t, ts, userOne, passOne, `["Label/applyToSender",{"accountId":"`+a+`","labelId":"`+id+`","domain":"example.net"},"r"]`)
	// the mailbox answers meanwhile
	if q := args(t, labelCall(t, ts, userOne, passOne, `["Mailbox/get",{"accountId":"`+a+`","ids":null},"m"]`), 0, "Mailbox/get"); q["list"] == nil {
		t.Fatalf("%v", q)
	}
	run := waitRun(t, ts)
	if run["found"] != float64(n) || run["labelled"] != float64(n) || run["failed"] != float64(0) {
		t.Fatalf("%v", run)
	}
	t.Logf("%d messages labelled in %v", n, time.Since(start))
	q := args(t, labelCall(t, ts, userOne, passOne, `["Email/query",{"accountId":"`+a+`","filter":{"hasKeyword":"`+kw+`"},"calculateTotal":true,"limit":1},"q"]`), 0, "Email/query")
	if q["total"] != float64(n) {
		t.Fatalf("%v", q)
	}
	labelCall(t, ts, userOne, passOne, `["Label/applyToSender",{"accountId":"`+a+`","labelId":"`+id+`","domain":"example.net"},"r"]`)
	if run := waitRun(t, ts); run["labelled"] != float64(0) || run["alreadyLabelled"] != float64(n) {
		t.Fatalf("%v", run)
	}
}
