// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"fmt"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Subscription/query (#1156, slice S1): the senders of the mail that can be unsubscribed from, from the word index.

// subscriptions runs calls with the subscriptions capability.
func (ts *testServer) subscriptions(t *testing.T, calls string) [][]any {
	t.Helper()
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","`+CapSubscriptions+`"],"methodCalls":[`+calls+`]}`, userOne, passOne, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// listed is a message from a sender that offers an unsubscribe; extra goes into its header.
func listed(from, subject, extra string) string {
	return "From: " + from + "\r\nTo: one@example.com\r\nSubject: " + subject + "\r\nDate: Tue, 01 Dec 2026 10:00:00 +0000\r\n" +
		"List-Unsubscribe: <mailto:leave@example.com?subject=leave>, <https://example.com/leave>\r\n" + extra + "\r\nA newsletter.\r\n"
}

// sendersOf runs Subscription/query and gives its answer and senders by address.
func (ts *testServer) sendersOf(t *testing.T, mb store.Mailbox, extra string) (map[string]any, map[string]map[string]any) {
	t.Helper()
	a := args(t, ts.subscriptions(t, `["Subscription/query",{"accountId":"`+acct(mb)+`"`+extra+`},"s"]`), 0, "Subscription/query")
	by := map[string]map[string]any{}
	for _, s := range a["senders"].([]any) {
		obj := s.(map[string]any)
		by[obj["email"].(string)] = obj
	}
	return a, by
}

// The plan's fake mailbox: 5,000 mails, 300 of them from 40 listed senders, answered in under 300 ms once warm; a
// mail without the header is never counted, whoever sent it.
func TestSubscriptionQueryAtScale(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.now = func() time.Time { return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC) }
	h := ts.handle(t, mbOne)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	want := map[string]int{}
	for i := range 5000 {
		at := start.Add(time.Duration(i) * 20 * time.Minute)
		var msg string
		switch {
		case i%50 == 0 && i/50 < 100: // 100 plain mails from the listed senders too: not counted
			msg = simple(fmt.Sprintf("News %d <news%d@example.com>", i%40, i%40), "one@example.com", "a note", "Tue, 01 Dec 2026 10:00:00 +0000", "hello")
		case i%16 == 1 && len(want) <= 40 && sum(want) < 300:
			n := (i / 16) % 40
			sender := fmt.Sprintf("news%d@example.com", n)
			want[sender]++
			msg = listed(fmt.Sprintf("News %d <%s>", n, sender), "issue", "")
		default:
			msg = simple(fmt.Sprintf("person%d@example.org", i%300), "one@example.com", "hello", "Tue, 01 Dec 2026 10:00:00 +0000", "a plain mail")
		}
		put(t, h, h.Inbox(), msg, at, 0)
	}
	if sum(want) != 300 || len(want) != 40 {
		t.Fatalf("the fixture has %d listed mails from %d senders", sum(want), len(want))
	}
	ts.indexMessages(t, h, 5000)
	ts.sendersOf(t, mbOne, `,"since":"2026-01-01T00:00:00Z"`) // warm
	// the acceptance is the best of three, so one slow moment of a loaded runner does not fail it
	var a map[string]any
	var by map[string]map[string]any
	took := time.Duration(math.MaxInt64)
	var allocated uint64
	for range 3 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		began := time.Now()
		a, by = ts.sendersOf(t, mbOne, `,"since":"2026-01-01T00:00:00Z"`)
		took = min(took, time.Since(began))
		runtime.ReadMemStats(&after)
		allocated = after.TotalAlloc - before.TotalAlloc
	}
	t.Logf("5,000 mails, 300 listed from 40 senders: answered in %s at best of three, %d bytes allocated a call (%d a mail, the request and answer included)",
		took, allocated, allocated/5000)
	if took > 300*time.Millisecond {
		t.Errorf("took %s at best of three", took)
	}
	if len(by) != 40 || a["notIndexed"] != 0.0 || a["hidden"] != 0.0 {
		t.Fatalf("%d senders, %v not indexed, %v hidden", len(by), a["notIndexed"], a["hidden"])
	}
	for sender, n := range want {
		if got := by[sender]; got == nil || got["count"] != float64(n) || !strings.HasPrefix(got["name"].(string), "News ") {
			t.Errorf("%s: %v, want %d", sender, got, n)
		}
	}
	counts := []float64{}
	for _, s := range a["senders"].([]any) {
		counts = append(counts, s.(map[string]any)["count"].(float64))
	}
	if !slices.IsSortedFunc(counts, func(x, y float64) int { return int(y - x) }) {
		t.Errorf("not most mail first: %v", counts)
	}
}

func sum(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

// The period, the newest mail and name, what is not indexed yet, and the spam care of decision 5: a sender with mail
// in Junk, with $junk, or that failed the sender checks is hidden, and shown with its reasons on request.
func TestSubscriptionQuerySenders(t *testing.T) {
	ts := newTestServer(t, nil)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	junk, ok := h.FolderByName("Junk")
	if !ok || junk.Role != "junk" {
		t.Fatalf("no Junk: %v", junk)
	}
	day := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	put(t, h, h.Inbox(), listed("Old Name <shop@example.com>", "a", ""), day(10), 0)
	newest := put(t, h, h.Inbox(), listed("Shop <SHOP@example.com>", "b", ""), day(2), 0)
	put(t, h, h.Inbox(), listed("shop@example.com", "c", ""), day(120), 0) // before the period
	put(t, h, h.Inbox(), listed("old@example.com", "d", ""), day(200), 0)  // nothing in the period: not listed
	put(t, h, junk.ID, listed("spam@example.com", "e", ""), day(3), 0)
	put(t, h, h.Inbox(), listed("flagged@example.com", "f", ""), day(3), 0, "$junk")
	put(t, h, h.Inbox(), listed("forged@example.com", "g", "Authentication-Results: mx.example.com;\r\n\tdmarc=fail (p=none) header.from=example.com\r\n"), day(3), 0)
	put(t, h, h.Inbox(), listed("signed@example.com", "h", "Authentication-Results: mx.example.com; spf=fail smtp.mailfrom=example.com; dkim=pass header.d=example.com\r\n"), day(3), 0)
	put(t, h, h.Inbox(), "From: nolist@example.com\r\nList-Unsubscribe: none\r\nSubject: x\r\n\r\nx\r\n", day(3), 0)
	ts.indexMessages(t, h, 9)
	later := put(t, h, h.Inbox(), listed("late@example.com", "i", ""), day(1), 0) // not indexed yet

	a, by := ts.sendersOf(t, mbOne, "")
	if a["notIndexed"] != 1.0 || a["hidden"] != 3.0 || a["since"] != "2026-09-16T12:00:00Z" || a["accountId"] != acct(mbOne) {
		t.Errorf("%v", a)
	}
	got := []string{}
	for sender := range by {
		got = append(got, sender)
	}
	if slices.Sort(got); !slices.Equal(got, []string{"shop@example.com", "signed@example.com"}) {
		t.Fatalf("senders %v", got)
	}
	shop := by["shop@example.com"]
	if shop["count"] != 2.0 || shop["name"] != "Shop" || shop["lastEmailId"] != newest || shop["lastReceivedAt"] != "2026-12-13T12:00:00Z" || shop["suspect"] != nil {
		t.Errorf("%v", shop)
	}
	if by["signed@example.com"]["name"] != nil {
		t.Errorf("%v", by["signed@example.com"])
	}

	_, by = ts.sendersOf(t, mbOne, `,"includeSuspect":true,"since":"2026-01-01T00:00:00Z"`)
	for sender, reasons := range map[string]string{
		"shop@example.com": "[]", "signed@example.com": "[]", "spam@example.com": `["junk"]`, "flagged@example.com": `["junk"]`,
		"forged@example.com": `["failedChecks"]`, "old@example.com": "[]",
	} {
		if got := by[sender]; got == nil || asJSON(got["suspect"]) != reasons {
			t.Errorf("%s: %v, want %s", sender, got, reasons)
		}
	}
	if len(by) != 6 || by["shop@example.com"]["count"] != 3.0 {
		t.Errorf("%v", by)
	}

	ts.indexMessages(t, h, 10)
	if _, by = ts.sendersOf(t, mbOne, ""); by["late@example.com"]["lastEmailId"] != later {
		t.Errorf("%v", by)
	}
	if got := errType(t, ts.subscriptions(t, `["Subscription/query",{"accountId":"`+acct(mbOne)+`","since":"yesterday"},"s"]`), 0); got != "invalidArguments" {
		t.Errorf("a bad since: %s", got)
	}
}

// The capability is on the mailbox's own account and its linked accounts, which answer from their own mail; a shared
// mailbox has none and is refused; a request that does not name it has no method.
func TestSubscriptionQueryAccounts(t *testing.T) {
	ts, _ := newSharingServer(t)
	ts.handle(t, mbTeam)
	ts.SetLinkedMail(fakeLinkedMail{mbOne: {{ID: linkedLnk, Store: mbLinked, Address: linkedAddr, Name: "A Person", Active: true}}})
	linked := ts.handle(t, mbLinked)
	put(t, linked, linked.Inbox(), listed("deals@example.com", "x", ""), time.Now().Add(-time.Hour), 0)
	ts.indexMessages(t, linked, 1)

	session := sessionOf(t, ts, userOne, passOne)
	accounts := session["accounts"].(map[string]any)
	for id, want := range map[string]bool{acct(mbOne): true, acct(mbLinked): true, acct(mbTeam): false} {
		caps, ok := path(accounts, id, "accountCapabilities").(map[string]any)
		if !ok {
			t.Fatalf("%s is not an account of the session: %s", id, asJSON(accounts))
		}
		if _, has := caps[CapSubscriptions]; has != want {
			t.Errorf("%s: %v", id, caps)
		}
	}
	if path(session, "primaryAccounts", CapSubscriptions) != acct(mbOne) {
		t.Errorf("%v", session["primaryAccounts"])
	}

	if _, by := ts.sendersOf(t, mbLinked, ""); len(by) != 1 || by["deals@example.com"] == nil {
		t.Errorf("the linked account: %v", by)
	}
	if _, by := ts.sendersOf(t, mbOne, ""); len(by) != 0 {
		t.Errorf("the own account: %v", by)
	}
	for id, want := range map[string]string{acct(mbTeam): "accountNotSupportedByMethod", acct(mbTwo): "accountNotFound"} {
		if got := errType(t, ts.subscriptions(t, `["Subscription/query",{"accountId":"`+id+`"},"s"]`), 0); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	if got := errType(t, ts.mail(t, `["Subscription/query",{"accountId":"`+acct(mbOne)+`"},"s"]`), 0); got != "unknownMethod" {
		t.Errorf("without the capability: %s", got)
	}
}

// A mailbox of many senders (a spammer's random From addresses): an answer holds a page of them, 100 unless the
// call says, never more than 1,000, from position, with the total on request, in the order of the whole list.
func TestSubscriptionQueryPages(t *testing.T) {
	ts := newTestServer(t, nil)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	const senders = 1200
	for i := range senders {
		n := 1 // the first ten senders have more mail, so the order is not the address order alone
		if i < 10 {
			n = 12 - i
		}
		for range n {
			put(t, h, h.Inbox(), listed(fmt.Sprintf("r%04d@example.com", i), "x", ""), now.Add(-time.Duration(i+1)*time.Minute), 0)
		}
	}
	messages := senders - 10 + 75 // ten senders with 12 down to 3 mails
	ts.indexMessages(t, h, messages)

	page := func(extra string) (map[string]any, []string) {
		t.Helper()
		a := args(t, ts.subscriptions(t, `["Subscription/query",{"accountId":"`+acct(mbOne)+`"`+extra+`},"s"]`), 0, "Subscription/query")
		var emails []string
		for _, s := range a["senders"].([]any) {
			emails = append(emails, s.(map[string]any)["email"].(string))
		}
		return a, emails
	}
	a, first := page("")
	if len(first) != 100 || a["position"] != 0.0 || a["limit"] != 100.0 || a["total"] != nil {
		t.Fatalf("by default: %d senders, position %v, limit %v, total %v", len(first), a["position"], a["limit"], a["total"])
	}
	if first[0] != "r0000@example.com" || first[9] != "r0009@example.com" || first[10] != "r0010@example.com" {
		t.Errorf("not most mail first, then the newest: %v", first[:12])
	}
	a, all := page(`,"limit":5000,"calculateTotal":true`)
	if len(all) != 1000 || a["limit"] != 1000.0 || a["total"] != float64(senders) {
		t.Fatalf("over the maximum: %d senders, limit %v, total %v", len(all), a["limit"], a["total"])
	}
	if !slices.Equal(all[:100], first) {
		t.Error("the default page is not the start of the list")
	}
	a, rest := page(`,"position":1000,"limit":1000`)
	if len(rest) != senders-1000 || a["position"] != 1000.0 || a["limit"] != nil {
		t.Fatalf("the last page: %d senders, position %v, limit %v", len(rest), a["position"], a["limit"])
	}
	whole := append(slices.Clone(all), rest...)
	if unique := slices.Compact(slices.Sorted(slices.Values(whole))); len(unique) != senders {
		t.Errorf("the pages hold %d senders, %d different", len(whole), len(unique))
	}
	if a, tail := page(`,"position":-3,"limit":10`); a["position"] != float64(senders-3) || !slices.Equal(tail, whole[senders-3:]) {
		t.Errorf("a position from the end: %v %v", a["position"], tail)
	}
	if a, none := page(`,"position":5000,"limit":0`); a["position"] != float64(senders) || len(none) != 0 {
		t.Errorf("past the end: %v %v", a["position"], none)
	}
	if got := errType(t, ts.subscriptions(t, `["Subscription/query",{"accountId":"`+acct(mbOne)+`","limit":-1},"s"]`), 0); got != "invalidArguments" {
		t.Errorf("a negative limit: %s", got)
	}
}

// Mail in Sent, Drafts and Trash is not looked at: the mailbox's own mass mail lists no sender, and lastEmailId is
// never a message in the Trash.
func TestSubscriptionQueryFolders(t *testing.T) {
	ts := newTestServer(t, nil)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	folder := func(name string) string {
		f, ok := h.FolderByName(name)
		if !ok {
			t.Fatalf("no %s", name)
		}
		return f.ID
	}
	put(t, h, folder("Sent"), listed("one@example.com", "my own newsletter", ""), now.Add(-time.Hour), 0)
	put(t, h, folder("Drafts"), listed("one@example.com", "the next one", ""), now.Add(-time.Hour), 0)
	kept := put(t, h, h.Inbox(), listed("shop@example.com", "kept", ""), now.Add(-3*time.Hour), 0)
	put(t, h, folder("Trash"), listed("shop@example.com", "thrown away", ""), now.Add(-time.Hour), 0)
	put(t, h, folder("Trash"), listed("gone@example.com", "thrown away", ""), now.Add(-time.Hour), 0)
	put(t, h, folder("Archive"), listed("kept@example.com", "archived", ""), now.Add(-time.Hour), 0)
	ts.indexMessages(t, h, 6)

	a, by := ts.sendersOf(t, mbOne, "")
	if len(by) != 2 || by["shop@example.com"] == nil || by["kept@example.com"] == nil || a["notIndexed"] != 0.0 {
		t.Fatalf("%v", a)
	}
	if shop := by["shop@example.com"]; shop["count"] != 1.0 || shop["lastEmailId"] != kept {
		t.Errorf("%v", shop)
	}
}
