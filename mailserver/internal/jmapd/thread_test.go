package jmapd

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func threaded(msgID, subject, inReplyTo string) string {
	s := "From: bo@example.net\r\nTo: ann@example.com\r\nMessage-ID: <" + msgID + ">\r\n"
	if inReplyTo != "" {
		s += "In-Reply-To: <" + inReplyTo + ">\r\nReferences: <" + inReplyTo + ">\r\n"
	}
	return s + "Subject: " + subject + "\r\nDate: Tue, 01 Dec 2026 10:00:00 +0000\r\n\r\nText.\r\n"
}

func threadOfEmail(id string) string { return "t" + strings.TrimPrefix(id, "e") }

// Threads: threadId, Thread/get, the thread counts of Mailbox, and the thread conditions, sorts and
// collapseThreads of Email/query.
func TestThreadsOverJMAP(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	arch, err := h.CreateFolder("Archive/2026")
	if err != nil {
		t.Fatal(err)
	}
	day := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.UTC) }
	root := put(t, h, h.Inbox(), threaded("root@example.com", "Plans", ""), day(1), store.FlagSeen)
	reply := put(t, h, arch.ID, threaded("reply@example.com", "Re: Plans", "root@example.com"), day(3), 0)
	early := put(t, h, h.Inbox(), threaded("early@example.com", "Re: Plans", "root@example.com"), day(2), store.FlagSeen)
	alone := put(t, h, h.Inbox(), threaded("alone@example.com", "Other", ""), day(4), 0)
	plans, other := threadOfEmail(root), threadOfEmail(alone)
	a := acct(mbOne)

	rs := ts.mail(t, `["Email/get",{"accountId":"`+a+`","ids":["`+root+`","`+reply+`","`+early+`","`+alone+`"],"properties":["threadId"]},"g"]`)
	for i, o := range args(t, rs, 0, "Email/get")["list"].([]any) {
		want := plans
		if i == 3 {
			want = other
		}
		if got := o.(map[string]any)["threadId"]; got != want {
			t.Fatalf("message %d: threadId %v, want %s", i, got, want)
		}
	}

	rs = ts.mail(t, `["Thread/get",{"accountId":"`+a+`","ids":["`+plans+`","`+other+`","tnope","`+plans+`"]},"t"]`)
	g := args(t, rs, 0, "Thread/get")
	list := g["list"].([]any)
	if len(list) != 2 || g["state"] != h.State() || !slices.Equal(ids(g["notFound"]), []string{"tnope"}) {
		t.Fatalf("%v", g)
	}
	if got := ids(list[0].(map[string]any)["emailIds"]); !slices.Equal(got, []string{root, early, reply}) {
		t.Fatalf("oldest first: %v", got)
	}
	rs = ts.mail(t, `["Thread/get",{"accountId":"`+a+`","ids":null,"properties":["id"]},"t"]`)
	list = args(t, rs, 0, "Thread/get")["list"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["emailIds"] != nil {
		t.Fatalf("all threads, only ids: %v", list)
	}
	rs = ts.mail(t, `["Thread/get",{"accountId":"`+a+`","ids":[],"properties":["subject"]},"t"]`)
	if errType(t, rs, 0) != "invalidArguments" {
		t.Fatalf("%v", rs)
	}

	// the client's usual way in: a collapsed query, the threads of its results, their emails
	rs = ts.mail(t, `["Email/query",{"accountId":"`+a+`","collapseThreads":true,"sort":[{"property":"receivedAt","isAscending":false}]},"q"],`+
		`["Email/get",{"accountId":"`+a+`","#ids":{"resultOf":"q","name":"Email/query","path":"/ids"},"properties":["threadId"]},"g"],`+
		`["Thread/get",{"accountId":"`+a+`","#ids":{"resultOf":"g","name":"Email/get","path":"/list/*/threadId"}},"t"]`)
	q := args(t, rs, 0, "Email/query")
	if !slices.Equal(ids(q["ids"]), []string{alone, reply}) || q["collapseThreads"] != true {
		t.Fatalf("one message a thread, the newest: %v", q)
	}
	threads := args(t, rs, 2, "Thread/get")["list"].([]any)
	if len(threads) != 2 || len(threads[1].(map[string]any)["emailIds"].([]any)) != 3 {
		t.Fatalf("%v", threads)
	}

	for name, c := range map[string]struct {
		filter string
		want   []string
	}{
		"allInThread":  {`{"allInThreadHaveKeyword":"$seen"}`, nil},
		"someInThread": {`{"someInThreadHaveKeyword":"$SEEN"}`, []string{reply, early, root}},
		"noneInThread": {`{"noneInThreadHaveKeyword":"$seen"}`, []string{alone}},
		"inThreadOnly": {`{"operator":"AND","conditions":[{"inMailbox":"` + mailboxID(arch.ID) + `"},{"someInThreadHaveKeyword":"$seen"}]}`, []string{reply}},
	} {
		rs := ts.mail(t, `["Email/query",{"accountId":"`+a+`","filter":`+c.filter+`},"q"]`)
		if got := ids(args(t, rs, 0, "Email/query")["ids"]); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if _, err := h.SetFlags(arch.ID, 1, store.FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	rs = ts.mail(t, `["Email/query",{"accountId":"`+a+`","filter":{"allInThreadHaveKeyword":"$seen"}},"q"]`)
	if got := ids(args(t, rs, 0, "Email/query")["ids"]); !slices.Equal(got, []string{reply, early, root}) {
		t.Fatalf("every message of the thread seen: %v", got)
	}
	rs = ts.mail(t, `["Email/query",{"accountId":"`+a+`","sort":[{"property":"allInThreadHaveKeyword","keyword":"$seen"},{"property":"receivedAt"}]},"q"]`)
	if got := ids(args(t, rs, 0, "Email/query")["ids"]); !slices.Equal(got, []string{alone, root, early, reply}) {
		t.Fatalf("without the keyword first: %v", got)
	}

	rs = ts.mail(t, `["Mailbox/get",{"accountId":"`+a+`","ids":["`+mailboxID(h.Inbox())+`"]},"m"]`)
	inbox := args(t, rs, 0, "Mailbox/get")["list"].([]any)[0].(map[string]any)
	if inbox["totalEmails"] != 3.0 || inbox["totalThreads"] != 2.0 || inbox["unreadEmails"] != 1.0 || inbox["unreadThreads"] != 1.0 {
		t.Fatalf("%v", inbox)
	}
}

// Email/changes and Thread/changes.
func TestEmailAndThreadChangesOverJMAP(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	day := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	a := acct(mbOne)
	root := put(t, h, h.Inbox(), threaded("root@example.com", "Plans", ""), day, 0)
	gone := put(t, h, h.Inbox(), threaded("gone@example.com", "Gone", ""), day, 0)
	rs := ts.mail(t, `["Email/get",{"accountId":"`+a+`","ids":[],"properties":["id"]},"g"]`)
	s0 := args(t, rs, 0, "Email/get")["state"].(string)

	reply := put(t, h, h.Inbox(), threaded("reply@example.com", "Re: Plans", "root@example.com"), day, 0)
	rs = ts.mail(t, `["Email/set",{"accountId":"`+a+`","update":{"`+root+`":{"keywords/$seen":true}},"destroy":["`+gone+`"]},"s"]`)
	if set := args(t, rs, 0, "Email/set"); set["notUpdated"] != nil || set["notDestroyed"] != nil {
		t.Fatalf("%v", set)
	}

	rs = ts.mail(t, `["Email/changes",{"accountId":"`+a+`","sinceState":"`+s0+`"},"c"],`+
		`["Thread/changes",{"accountId":"`+a+`","sinceState":"`+s0+`"},"t"]`)
	ec, tc := args(t, rs, 0, "Email/changes"), args(t, rs, 1, "Thread/changes")
	if !slices.Equal(ids(ec["created"]), []string{reply}) || !slices.Equal(ids(ec["updated"]), []string{root}) ||
		!slices.Equal(ids(ec["destroyed"]), []string{gone}) || ec["hasMoreChanges"] != false || ec["oldState"] != s0 || ec["newState"] != h.State() {
		t.Fatalf("emails: %v", ec)
	}
	if len(ids(tc["created"])) != 0 || !slices.Equal(ids(tc["updated"]), []string{threadOfEmail(root)}) || !slices.Equal(ids(tc["destroyed"]), []string{threadOfEmail(gone)}) {
		t.Fatalf("threads: %v", tc)
	}

	rs = ts.mail(t, `["Email/changes",{"accountId":"`+a+`","sinceState":"`+s0+`","maxChanges":1},"c"]`)
	ec = args(t, rs, 0, "Email/changes")
	if len(ids(ec["created"]))+len(ids(ec["updated"]))+len(ids(ec["destroyed"])) != 1 || ec["hasMoreChanges"] != true || ec["newState"] == h.State() {
		t.Fatalf("one at a time: %v", ec)
	}

	for name, c := range map[string]struct{ call, want string }{
		"oldState":       {`["Email/changes",{"accountId":"` + a + `","sinceState":"0123456789abcdef-1"},"c"]`, "cannotCalculateChanges"},
		"threadOldState": {`["Thread/changes",{"accountId":"` + a + `","sinceState":"nope"},"c"]`, "cannotCalculateChanges"},
		"noState":        {`["Email/changes",{"accountId":"` + a + `"},"c"]`, "invalidArguments"},
		"zero":           {`["Thread/changes",{"accountId":"` + a + `","sinceState":"` + s0 + `","maxChanges":0},"c"]`, "invalidArguments"},
		"otherAccount":   {`["Email/changes",{"accountId":"` + acct(mbTwo) + `","sinceState":"` + s0 + `"},"c"]`, "accountNotFound"},
	} {
		if got := errType(t, ts.mail(t, c.call), 0); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}
