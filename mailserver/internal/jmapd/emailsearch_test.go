// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// utf8Mail is a message of one part with any characters in its body and subject.
func utf8Mail(from, subject, body string) string {
	return "From: " + from + "\r\nTo: ann@example.com\r\nSubject: " + subject + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n"
}

// The matching of docs/SEARCH-INDEX.md, 4.4 (decision D15): from the start of a word, the words anywhere, quotes ask
// for them together. It is the same without an index, with one that is half built, and with a whole one, which opens
// only the messages that have the words of a phrase.
func TestEmailQueryMatching(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	at := func(d int) time.Time { return time.Date(2026, 12, d, 12, 0, 0, 0, time.UTC) }
	report := put(t, h, h.Inbox(), utf8Mail("Ada Lovelace <ada@example.com>", "Kvartalsrapport", "The annual report on the budget: a example."), at(1), 0)
	lunch := put(t, h, h.Inbox(), utf8Mail("Bo <bo@example.net>", "Lunch", "Report back: annual lunch, økologisk. It's here."), at(2), 0)
	tower := put(t, h, h.Inbox(), utf8Mail("cy@example.org", "Plan B", "東京タワー is far."), at(3), 0)
	city := put(t, h, h.Inbox(), utf8Mail("cy@example.org", "Budget", "京都 and 東北"), at(4), 0)

	cases := []struct {
		filter  string
		want    []string
		phrases int // messages with the words of its phrase
	}{
		{`{"text":"kvart"}`, []string{report}, 0},
		{`{"text":"KVARTALSRAPPORT,"}`, []string{report}, 0},
		{`{"text":"rapport"}`, nil, 0}, // inside a word
		{`{"text":"ample"}`, nil, 0},
		{`{"text":"annual report"}`, []string{lunch, report}, 0}, // words apart, in any order
		{`{"text":"\"annual report\""}`, []string{report}, 2},
		{`{"text":"'annual report'"}`, []string{report}, 2},
		{`{"text":"\"annual rep\""}`, nil, 0}, // a phrase is of whole words
		{`{"text":"\"annual report\" kvart"}`, []string{report}, 1},
		{`{"text":"annual lunch bo"}`, []string{lunch}, 0}, // in three fields
		{`{"body":"annual bo"}`, nil, 0},
		{`{"text":"a"}`, []string{report}, 0}, // one letter is the whole word
		{`{"text":"b"}`, []string{tower}, 0},
		{`{"text":"it's"}`, []string{lunch}, 0},
		{`{"text":"økolog"}`, []string{lunch}, 0},
		{`{"text":"okolog"}`, nil, 0}, // accents are not folded
		{`{"text":"東京"}`, []string{tower}, 2},
		{`{"text":"京"}`, []string{city, tower}, 0},
		{`{"text":"京東"}`, nil, 2},
		{`{"text":"タワー far"}`, []string{tower}, 1},
		{`{"from":"ada@example"}`, []string{report}, 0},
		{`{"from":"\"ada lovelace\""}`, []string{report}, 1},
		{`{"subject":"budget"}`, []string{city}, 0},
		{`{"to":"ann"}`, []string{city, tower, lunch, report}, 0},
		{`{"text":"-- ?"}`, nil, 0}, // no word
		{operator("NOT", `{"text":"-- ?"}`), []string{city, tower, lunch, report}, 0},
		{operator("NOT", `{"text":"\"annual report\""}`), []string{city, tower, lunch}, 2},
		{operator("OR", `{"text":"kvart"}`, `{"text":"\"annual report\""}`), []string{report}, 1}, // the index settles one of the two
		{operator("AND", `{"text":"\"annual report\""}`, `{"text":"kvart"}`), []string{report}, 1},
		{`{"text":"\"annual report\"","before":"2026-12-02T00:00:00Z"}`, []string{report}, 1},
	}
	for _, n := range []int{0, 2, 4} {
		ts.indexMessages(t, h, n)
		for _, c := range cases {
			got, opens := ts.queryCounted(t, c.filter)
			if !slices.Equal(got, c.want) {
				t.Errorf("%d indexed, %s: %v, want %v", n, c.filter, got, c.want)
			}
			if n == 4 && opens != int64(c.phrases) {
				t.Errorf("%s: %d files opened, want %d", c.filter, opens, c.phrases)
			}
		}
	}
}

// A query with more words than one search may have is refused in the way that tells a client to suggest a simpler one.
func TestEmailQueryTooManyWords(t *testing.T) {
	ts := newTestServer(t, nil)
	for words, refused := range map[int]bool{16: false, 17: true} {
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","filter":{"text":"`+strings.Repeat("word ", words)+`"}},"q"]`)
		if (rs[0][0] == "error") != refused || refused && errType(t, rs, 0) != "unsupportedFilter" {
			t.Errorf("%d words: %v", words, rs)
		}
	}
}

// The sorts by address, subject and Date are the same from the summary rows and from the messages, mixed or not, also
// where a row's key is cut and for a message without the field. From the rows they open nothing.
func TestEmailQuerySortsFromTheIndex(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	long := strings.Repeat("long ", 15)
	for i, msg := range []string{
		simple("Zed <a@example.com>", "c@example.com", long+"b", "Thu, 03 Dec 2026 10:00:00 +0000", "x"),
		simple("b@example.com", "a@example.com", long+"a", "Tue, 01 Dec 2026 10:00:00 +0000", "x"),
		simple("Amy <c@example.com>", "b@example.com", "Re: cherry", "Wed, 03 Dec 1969 10:00:00 +0000", "x"),
		"Subject: apple\r\n\r\nno date\r\n",
		simple("=?utf-8?q?=C3=86ble?= <d@example.com>", "b@example.com", "[list] banana", "Thu, 01 Jan 1970 00:00:00 +0000", "x"),
		"\r\n",
	} {
		put(t, h, h.Inbox(), msg, time.Date(2026, 12, 1+i, 12, 0, 0, 0, time.UTC), 0)
	}
	query := func(property string) ([]string, int64) {
		before := ts.store.BlobOpens()
		rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","sort":[{"property":"`+property+`"},{"property":"receivedAt"}]},"q"]`)
		return ids(args(t, rs, 0, "Email/query")["ids"]), ts.store.BlobOpens() - before
	}
	want := map[string][]string{}
	for _, n := range []int{0, 3, 6} {
		ts.indexMessages(t, h, n)
		for _, property := range []string{"from", "to", "subject", "sentAt"} {
			got, opens := query(property)
			if want[property] == nil {
				want[property] = got
			}
			if !slices.Equal(got, want[property]) || opens != int64(6-n) {
				t.Errorf("%s with %d indexed: %v and %d files opened, want %v", property, n, got, opens, want[property])
			}
		}
	}
}

// A phrase is looked for in the newest messages only, when more have its words than one query reads. One that was not
// read is in no result, not in that of a NOT either.
func TestEmailQueryPhraseLimit(t *testing.T) {
	old := maxPhraseReads
	maxPhraseReads = 3
	t.Cleanup(func() { maxPhraseReads = old })
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	var all []string
	for i := range 6 {
		body := "annual report"
		if i%2 == 0 {
			body = "report annual"
		}
		// put in an order that is not that of the dates
		all = append(all, put(t, h, h.Inbox(), utf8Mail("bo@example.net", fmt.Sprintf("number%d", i), body), time.Date(2026, 12, 1+(i*5)%6, 12, 0, 0, 0, time.UTC), 0))
	}
	// by date, the newest first: 1 2 3 4 5 0
	phrase := `{"text":"\"annual report\""}`
	if got, _ := ts.queryCounted(t, phrase); len(got) != 3 {
		t.Fatalf("without an index every message is read: %v", got)
	}
	ts.indexMessages(t, h, 6)
	for filter, want := range map[string][]string{
		phrase:                  {all[1], all[3]},
		operator("NOT", phrase): {all[2]},
		operator("OR", phrase, `{"subject":"number"}`):   {all[1], all[2], all[3], all[4], all[5], all[0]},
		operator("AND", phrase, `{"subject":"number5"}`): {all[5]},
	} {
		if got, _ := ts.queryCounted(t, filter); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", filter, got, want)
		}
	}
	if logs := ts.logs.String(); strings.Count(logs, "in the newest messages only") != 2 || strings.Contains(logs, "annual") {
		t.Errorf("the log: %s", logs)
	}
}

// The webmail looks up the message a reply answers by its Message-ID. Only the messages that have it are read, with an
// index or without, and those whose Message-ID the store does not know.
func TestEmailQueryByMessageID(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	withID := func(field string) string {
		return put(t, h, h.Inbox(), field+"Subject: x\r\n\r\nx\r\n", time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), 0)
	}
	var first string
	for i := range 20 {
		if id := withID(fmt.Sprintf("Message-ID: <m%d@example.com>\r\n", i)); i == 1 {
			first = id
		}
	}
	arch, err := h.CreateFolder("Filed")
	if err != nil {
		t.Fatal(err)
	}
	copied := put(t, h, arch.ID, "Message-Id:\r\n <M1@example.com>\r\nSubject: copy\r\n\r\nx\r\n", time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), 0)
	for _, c := range []struct {
		filter string
		want   []string
		opens  int64
	}{
		{`{"header":["Message-ID","m1@example.com"]}`, []string{copied, first}, 2},
		{`{"header":["message-id","<M1@EXAMPLE.com>"]}`, []string{copied, first}, 2},
		{`{"header":["Message-ID","m1@example.com"],"inMailbox":"` + mailboxID(arch.ID) + `"}`, []string{copied}, 1},
		{`{"header":["Message-ID","nobody@example.com"]}`, nil, 0},
		{`{"header":["Message-ID","m1@example"]}`, nil, 0}, // taken for a whole one
		{`{"header":["Message-ID","<m1@"]}`, []string{copied, first}, 21},
		{`{"header":["Subject","m1@example.com"]}`, nil, 21},
	} {
		if got, opens := ts.queryCounted(t, c.filter); !slices.Equal(got, c.want) || opens != c.opens {
			t.Errorf("%s: %v and %d files opened, want %v and %d", c.filter, got, opens, c.want, c.opens)
		}
	}
	bare := withID("Message-ID: m1@example.com\r\n") // not in its form
	if got, opens := ts.queryCounted(t, `{"header":["Message-ID","m1@example.com"]}`); len(got) != 3 || !slices.Contains(got, bare) || opens != 3 {
		t.Errorf("%v and %d files opened", got, opens)
	}
}

// A removed message is not found although the index still has its words, and one that came since is.
func TestEmailQueryFollowsTheMailbox(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	var msgs []store.Message
	for i := range 3 {
		m, err := h.Append(h.Inbox(), strings.NewReader(utf8Mail("bo@example.net", "x", "budget")), time.Date(2026, 12, 1+i, 12, 0, 0, 0, time.UTC), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	ts.indexMessages(t, h, 3)
	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[1].UID}); err != nil {
		t.Fatal(err)
	}
	late := put(t, h, h.Inbox(), utf8Mail("bo@example.net", "x", "budgets"), time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), 0)
	got, opens := ts.queryCounted(t, `{"text":"budget"}`)
	if want := []string{late, emailID(msgs[2].Blob), emailID(msgs[0].Blob)}; !slices.Equal(got, want) || opens != 1 {
		t.Fatalf("%v and %d files opened, want %v", got, opens, want)
	}
}

// A shared account's search finds nothing in the folders the session may not read, although the owner's index holds
// their messages.
func TestSharedAccountSearchFromTheIndex(t *testing.T) {
	fx := newSharedFixture(t, "lr")
	ts := fx.ts
	ts.indexMessages(t, fx.h, 2)
	before := ts.store.BlobOpens()
	query := func(user, pass, rest string) map[string]any {
		t.Helper()
		return args(t, ts.mailAs(t, user, pass, `["Email/query",{"accountId":"`+fx.acc+`","calculateTotal":true`+rest+`},"q"]`), 0, "Email/query")
	}
	for rest, want := range map[string][2]int{ // what the owner finds, and the other
		`,"filter":{"text":"hidden"}`:       {1, 0},
		`,"filter":{"text":"two@example"}`:  {2, 1},
		`,"filter":{"subject":"plan"}`:      {2, 1},
		`,"filter":{"hasAttachment":false}`: {2, 1},
		`,"sort":[{"property":"subject"}]`:  {2, 1},
	} {
		owner, shared := query(userTwo, passTwo, rest), query(userOne, passOne, rest)
		if len(ids(owner["ids"])) != want[0] || len(ids(shared["ids"])) != want[1] || shared["total"] != float64(want[1]) {
			t.Errorf("%s: the owner finds %v and the other %v", rest, owner["ids"], shared)
		}
		if out, _ := json.Marshal(shared); strings.Contains(string(out), fx.privateEmail) {
			t.Errorf("%s: %s", rest, out)
		}
	}
	if n := ts.store.BlobOpens() - before; n != 0 {
		t.Errorf("%d files opened", n)
	}
}
