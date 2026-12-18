// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// indexMessages indexes messages of a mailbox, the newest first, until its word index holds n.
func (ts *testServer) indexMessages(t *testing.T, h *store.Handle, n int) {
	t.Helper()
	x, err := ts.store.OpenSearch(h.Mailbox())
	if err != nil {
		t.Fatal(err)
	}
	live, all := h.LiveBlobs()
	missing, err := x.Reconcile(live, all)
	if err != nil {
		t.Fatal(err)
	}
	for _, blob := range missing[:max(0, n-len(live)+len(missing))] {
		if err := x.Index(blob); err != nil {
			t.Fatal(err)
		}
	}
}

// queryCounted runs an Email/query with a filter and gives the ids and how many message files it opened.
func (ts *testServer) queryCounted(t *testing.T, filter string) ([]string, int64) {
	t.Helper()
	before := ts.store.BlobOpens()
	rs := ts.mail(t, `["Email/query",{"accountId":"`+acct(mbOne)+`","filter":`+filter+`},"q"]`)
	return ids(args(t, rs, 0, "Email/query")["ids"]), ts.store.BlobOpens() - before
}

func operator(op string, conditions ...string) string {
	return `{"operator":"` + op + `","conditions":[` + strings.Join(conditions, ",") + `]}`
}

// Email/query opens only the messages whose answer the conditions answered from memory leave open, whatever the
// order the filter is written in (docs/SEARCH-INDEX.md, slice 5.0).
func TestEmailQueryOpensOnlyWhatMemoryLeavesOpen(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	arch, err := h.CreateFolder("Filed")
	if err != nil {
		t.Fatal(err)
	}
	// Two messages a month over 2026, one in the Inbox and one in Filed; both of December have a keyword.
	for month := 1; month <= 12; month++ {
		for day, folder := range []string{h.Inbox(), arch.ID} {
			var kws []string
			if month == 12 {
				kws = []string{"todo"}
			}
			put(t, h, folder, simple("bo@example.net", "ann@example.com", "Status", "Tue, 01 Dec 2026 10:00:00 +0000", "The projektplan."),
				time.Date(2026, time.Month(month), 10+day, 12, 0, 0, 0, time.UTC), 0, kws...)
		}
	}
	const (
		text     = `{"text":"projektplan"}`
		noText   = `{"text":"absent"}`
		after    = `{"after":"2026-06-01T00:00:00Z"}`
		before   = `{"before":"2026-07-01T00:00:00Z"}`
		june     = `{"after":"2026-06-01T00:00:00Z","before":"2026-07-01T00:00:00Z"}`
		todo     = `{"hasKeyword":"todo"}`
		noneBig  = `{"minSize":100000}`
		todoTalk = `{"someInThreadHaveKeyword":"todo"}`
	)
	inbox := `{"inMailbox":"` + mailboxID(h.Inbox()) + `"}`

	cases := map[string]struct {
		filter         string
		matches, opens int
	}{
		"text alone":                {text, 24, 24},
		"text and a month":          {operator("AND", text, after, before), 2, 2},
		"a month and text":          {operator("AND", after, before, text), 2, 2},
		"in one condition":          {`{"text":"projektplan","after":"2026-06-01T00:00:00Z","before":"2026-07-01T00:00:00Z"}`, 2, 2},
		"a folder":                  {operator("AND", text, inbox), 12, 12},
		"a keyword":                 {operator("AND", text, todo), 2, 2},
		"a thread keyword":          {operator("AND", text, todoTalk), 2, 2},
		"a size":                    {operator("AND", text, noneBig), 0, 0},
		"an address and a month":    {operator("AND", `{"from":"bo@"}`, june), 2, 2},
		"a header and a month":      {operator("AND", `{"header":["Subject"]}`, june), 2, 2},
		"an attachment and a month": {operator("AND", `{"hasAttachment":false}`, june), 2, 2},
		"both in every condition":   {operator("AND", `{"from":"bo@","after":"2026-06-01T00:00:00Z"}`, `{"text":"projektplan","before":"2026-07-01T00:00:00Z"}`), 2, 2},
		"an OR inside":              {operator("AND", operator("OR", noText, text), june), 2, 2},
		"a NOT inside":              {operator("AND", operator("NOT", noText), june), 2, 2},
		"an AND inside":             {operator("AND", operator("AND", text, inbox), june), 1, 1},
		"an OR settled by memory":   {operator("OR", text, inbox), 24, 12},
		"a NOT settled by memory":   {operator("NOT", noText, inbox), 12, 12},
	}
	for name, c := range cases {
		if got, opens := ts.queryCounted(t, c.filter); len(got) != c.matches || opens != int64(c.opens) {
			t.Errorf("%s: %d matches and %d files opened, want %d and %d", name, len(got), opens, c.matches, c.opens)
		}
	}

	// With the messages in the word index only a header condition opens any.
	ts.indexMessages(t, h, 24)
	for name, c := range cases {
		want := 0
		if strings.Contains(c.filter, "header") {
			want = c.opens
		}
		if got, opens := ts.queryCounted(t, c.filter); len(got) != c.matches || opens != int64(want) {
			t.Errorf("%s, indexed: %d matches and %d files opened, want %d and %d", name, len(got), opens, c.matches, want)
		}
	}
}

// A message whose HTML or structure once made the reading panic answers like any other: one such message failed
// every text search of its mailbox.
func TestEmailQueryCraftedMessages(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	const header = "From: bo@example.net\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: "
	for _, rest := range []string{
		// Kelvin signs, 3 bytes each and 1 in lower case
		"text/html; charset=utf-8\r\n\r\n" + strings.Repeat("K", 20) + "<p>projektplan</p>\r\n",
		// an alternative in the text branch of another one
		"multipart/alternative; boundary=a\r\n\r\n--a\r\nContent-Type: multipart/mixed; boundary=m\r\n\r\n" +
			"--m\r\n\r\nprojektplan\r\n--m\r\nContent-Type: multipart/alternative; boundary=n\r\n\r\n" +
			"--n\r\nContent-Type: text/html\r\n\r\n<p>two</p>\r\n--n--\r\n--m--\r\n--a--\r\n",
	} {
		put(t, h, h.Inbox(), header+rest, time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), 0)
	}
	got, _ := ts.queryCounted(t, `{"text":"projektplan"}`)
	if len(got) != 2 {
		t.Fatalf("%d matches, want 2", len(got))
	}
	for _, id := range got {
		if e := emailGetOne(t, ts, id, `,"properties":["preview","hasAttachment","textBody","htmlBody","attachments"]`); !strings.Contains(e["preview"].(string), "projektplan") {
			t.Errorf("preview %q", e["preview"])
		}
	}
}

// The order of evaluation never changes what matches: a generated filter gives what its conditions give one at a
// time, put together as sets, and opens a message at most once; without an index, with one of half the messages, and
// with one of all of them, which then opens none but for a header or a phrase.
func TestEmailQueryCombinesConditions(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	arch, err := h.CreateFolder("Filed")
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for i := range 16 { // each bit of i is one property of the message
		pick := func(bit int, set, clear string) string {
			if i>>bit&1 == 1 {
				return set
			}
			return clear
		}
		flags := store.Flag(0)
		if i%3 == 0 {
			flags = store.FlagSeen
		}
		folder := pick(0, arch.ID, h.Inbox())
		msg := simple(pick(1, "bo@example.net", "cy@example.org"), "ann@example.com", pick(2, "Budget", "Lunch"), "Tue, 01 Dec 2026 10:00:00 +0000", pick(3, "The projektplan.", "Soup."))
		all = append(all, put(t, h, folder, msg, time.Date(2026, 12, 1+i, 12, 0, 0, 0, time.UTC), flags))
	}
	all = append(all, put(t, h, h.Inbox(), richMessage, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), 0))

	properties := []string{
		`"inMailbox":"` + mailboxID(arch.ID) + `"`, `"after":"2026-12-06T00:00:00Z"`, `"before":"2026-12-12T00:00:00Z"`, `"hasKeyword":"$seen"`,
		`"minSize":1000`, `"noneInThreadHaveKeyword":"$seen"`, `"from":"bo@"`, `"subject":"budget"`, `"hasAttachment":true`,
		`"body":"projektplan"`, `"text":"budget"`, `"text":"projektplan"`, `"header":["X-Note"]`, `"header":["Subject","lunch"]`,
		`"text":"\"the projektplan\""`, `"text":"lun ann"`,
	}
	alone := make([]map[string]bool, len(properties))
	for i, p := range properties {
		alone[i] = map[string]bool{}
		got, _ := ts.queryCounted(t, "{"+p+"}")
		if len(got) == 0 || len(got) == len(all) {
			t.Fatalf("%s matches %d of %d messages: it tells nothing", p, len(got), len(all))
		}
		for _, id := range got {
			alone[i][id] = true
		}
	}

	rnd := rand.New(rand.NewPCG(981, 50))
	// generate gives a filter and what it must match.
	var generate func(depth int) (string, func(id string) bool)
	generate = func(depth int) (string, func(id string) bool) {
		if depth == 0 || rnd.IntN(3) == 0 {
			a, b := rnd.IntN(len(properties)), rnd.IntN(len(properties))
			nameOf := func(i int) string { return strings.SplitN(properties[i], ":", 2)[0] }
			if nameOf(a) == nameOf(b) {
				return "{" + properties[a] + "}", func(id string) bool { return alone[a][id] }
			}
			return "{" + properties[a] + "," + properties[b] + "}", func(id string) bool { return alone[a][id] && alone[b][id] }
		}
		op := []string{"AND", "OR", "NOT"}[rnd.IntN(3)]
		var filters []string
		var wants []func(string) bool
		for range rnd.IntN(4) {
			f, want := generate(depth - 1)
			filters, wants = append(filters, f), append(wants, want)
		}
		return operator(op, filters...), func(id string) bool {
			matches := func(want func(string) bool) bool { return want(id) }
			switch op {
			case "AND":
				return !slices.ContainsFunc(wants, func(w func(string) bool) bool { return !w(id) })
			case "OR":
				return slices.ContainsFunc(wants, matches)
			}
			return !slices.ContainsFunc(wants, matches)
		}
	}
	for i := range 400 {
		filter, matches := generate(3)
		var want []string
		for _, id := range all {
			if matches(id) {
				want = append(want, id)
			}
		}
		slices.Reverse(want) // the newest first
		if i == 100 {
			ts.indexMessages(t, h, len(all)/2)
		} else if i == 250 {
			ts.indexMessages(t, h, len(all))
		}
		got, opens := ts.queryCounted(t, filter)
		most := len(all)
		if i >= 250 && !strings.Contains(filter, "header") && !strings.Contains(filter, `\"`) {
			most = 0
		}
		if !slices.Equal(got, want) || opens > int64(most) {
			t.Fatalf("query %d, %d files opened, %s: %v, want %v", i, opens, filter, got, want)
		}
	}
}
