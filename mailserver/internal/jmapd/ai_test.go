// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// aiCanary is a text a test sends for AI assist: it may be in no log line.
const aiCanary = "Canary-text-7f3a91 never logged"

// fakeAI is the control plane's AI assist: it records each call and answers what the test set. one@ is offered the
// capability, two@ is not (its tenant has no key, say).
type fakeAI struct {
	mu     sync.Mutex
	asked  int
	down   error
	calls  []fakeAICall
	answer func(method string, args map[string]any) (LinkedAnswer, error)
}

type fakeAICall struct {
	acc    Account
	method string
	args   map[string]any
}

const fakeAICap = `{"model":"mistralai/mistral-small-2603","provider":"mistralai","statement":"When you use AI assist…","maxChars":{"translate":20000,"rewrite":20000,"summarize":60000,"draftReply":60000,"suggestSubject":20000},"maxInstructionChars":1000,"styles":["shorter","friendlier","formal","fix"],"languages":["en","da"],"settings":{"enabled":true,"noticeSeenAt":null,"language":null}}`

func (f *fakeAI) Capability(_ context.Context, acc Account) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.down != nil {
		return nil, f.down
	}
	if acc.Mailbox != mbOne {
		return nil, nil
	}
	return json.RawMessage(fakeAICap), nil
}

func (f *fakeAI) Call(_ context.Context, acc Account, method string, args json.RawMessage) (LinkedAnswer, error) {
	var m map[string]any
	if err := json.Unmarshal(args, &m); err != nil {
		return LinkedAnswer{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, fakeAICall{acc: acc, method: method, args: m})
	answer := f.answer
	f.mu.Unlock()
	if answer == nil {
		return LinkedAnswer{Response: json.RawMessage(`{"model":"mistralai/mistral-small-2603","text":"An answer.","charsIn":5,"charsOut":10}`)}, nil
	}
	return answer(method, m)
}

func (f *fakeAI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeAI) last(t *testing.T) fakeAICall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no call was handed on")
	}
	return f.calls[len(f.calls)-1]
}

func aiRequest(calls string) string {
	return `{"using":["urn:ietf:params:jmap:core","` + CapAI + `"],"methodCalls":[` + calls + `]}`
}

// aiCall makes one AI method call as one@ and gives its response name and arguments.
func aiCall(t *testing.T, ts *testServer, method, arguments string) (string, map[string]any) {
	t.Helper()
	status, v := ts.api(t, aiRequest(`["`+method+`",`+arguments+`,"0"]`))
	if status != 200 {
		t.Fatalf("%d %v", status, v)
	}
	rs := responses(t, v)
	return rs[0][0].(string), rs[0][1].(map[string]any)
}

// The capability is on the mailbox's own session, its own account and primaryAccounts, only when the server was
// given AI assist and the control plane offers it for that mailbox; it is kept a minute, and asked again at once
// after the user changes the setting it carries.
func TestAICapabilityInTheSession(t *testing.T) {
	plain := newTestServer(t, nil)
	s := sessionOf(t, plain, userOne, passOne)
	if s["capabilities"].(map[string]any)[CapAI] != nil || s["primaryAccounts"].(map[string]any)[CapAI] != nil {
		t.Fatalf("%v", s)
	}
	if status, v := plain.api(t, aiRequest(`["Ai/translate",{"accountId":"`+acct(mbOne)+`","text":"Hallo","toLanguage":"en"},"0"]`)); status != 400 || v["type"] != errUnknownCapability {
		t.Fatalf("%d %v", status, v)
	}

	ts := newTestServer(t, nil)
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	fake := &fakeAI{}
	ts.SetAI(fake)
	s = sessionOf(t, ts, userOne, passOne)
	own := acct(mbOne)
	if s["capabilities"].(map[string]any)[CapAI] == nil || s["primaryAccounts"].(map[string]any)[CapAI] != own {
		t.Fatalf("%v", s)
	}
	got := s["accounts"].(map[string]any)[own].(map[string]any)["accountCapabilities"].(map[string]any)[CapAI].(map[string]any)
	if got["model"] != "mistralai/mistral-small-2603" || got["settings"].(map[string]any)["enabled"] != true {
		t.Fatalf("%v", got)
	}
	asked := fake.asked
	sessionOf(t, ts, userOne, passOne)
	if fake.asked != asked {
		t.Fatalf("asked again within the minute: %d, %d", asked, fake.asked)
	}
	// two@'s tenant has no key: no capability, and a request naming it is refused
	s = sessionOf(t, ts, userTwo, passTwo)
	if s["capabilities"].(map[string]any)[CapAI] != nil {
		t.Fatalf("%v", s)
	}
	r := ts.call(t, http.MethodPost, "/jmap/api", aiRequest(`["AiSettings/get",{"accountId":"`+acct(mbTwo)+`"},"0"]`), userTwo, passTwo, nil)
	if r.status != 400 || !strings.Contains(string(r.body), errUnknownCapability) {
		t.Fatalf("%d %s", r.status, r.body)
	}
	if fake.count() != 0 {
		t.Fatal("a call was handed on for a mailbox without the capability")
	}

	// AiSettings/set: the capability is asked again at once; after a minute it is asked again anyway
	fake.answer = func(string, map[string]any) (LinkedAnswer, error) {
		return LinkedAnswer{Response: json.RawMessage(`{"enabled":false,"noticeSeenAt":null,"language":null}`)}, nil
	}
	asked = fake.asked
	if name, a := aiCall(t, ts, "AiSettings/set", `{"accountId":"`+own+`","enabled":false}`); name != "AiSettings/set" || a["enabled"] != false || a["accountId"] != own {
		t.Fatalf("%s %v", name, a)
	}
	if c := fake.last(t); c.method != "AiSettings/set" || c.args["enabled"] != false || c.args["accountId"] != nil {
		t.Fatalf("%+v", c)
	}
	// asked again at once: the answer's sessionState is already the new one's
	if fake.asked != asked+1 {
		t.Fatalf("not asked again after the setting changed: %d, %d", asked, fake.asked)
	}
	sessionOf(t, ts, userOne, passOne)
	if fake.asked != asked+1 {
		t.Fatalf("asked again within the minute: %d, %d", asked, fake.asked)
	}
	now = now.Add(2 * time.Minute)
	sessionOf(t, ts, userOne, passOne)
	if fake.asked != asked+2 {
		t.Fatalf("not asked again after a minute")
	}

	// the control plane cannot be asked: the one known is kept, none is offered before one is known
	fake.down = errors.New("control plane down")
	now = now.Add(2 * time.Minute)
	if sessionOf(t, ts, userOne, passOne)["capabilities"].(map[string]any)[CapAI] == nil {
		t.Fatal("the capability known was dropped at once")
	}
	fresh := newTestServer(t, nil)
	fresh.SetAI(&fakeAI{down: errors.New("control plane down")})
	if sessionOf(t, fresh, userOne, passOne)["capabilities"].(map[string]any)[CapAI] != nil {
		t.Fatal("offered before one was known")
	}
}

// Ai/translate, Ai/rewrite, Ai/suggestSubject and AiSettings/* go on with the arguments but the accountId, for the
// mailbox that signed in, and only for its own account; the control plane's method errors come back as they are; the
// text is never logged.
func TestAITextMethodsAreHandedOn(t *testing.T) {
	ts := newTestServer(t, nil)
	fake := &fakeAI{}
	ts.SetAI(fake)
	own := acct(mbOne)
	name, a := aiCall(t, ts, "Ai/translate", `{"accountId":"`+own+`","text":"`+aiCanary+`","toLanguage":"en"}`)
	if name != "Ai/translate" || a["text"] != "An answer." || a["accountId"] != own || a["truncated"] != nil {
		t.Fatalf("%s %v", name, a)
	}
	c := fake.last(t)
	if c.acc.Mailbox != mbOne || c.acc.Address != userOne || c.method != "Ai/translate" || c.args["text"] != aiCanary || c.args["toLanguage"] != "en" || len(c.args) != 2 {
		t.Fatalf("%+v", c)
	}
	for _, m := range []string{"Ai/rewrite", "Ai/suggestSubject", "AiSettings/get"} {
		if name, _ := aiCall(t, ts, m, `{"accountId":"`+own+`"}`); name != m {
			t.Fatalf("%s: %s", m, name)
		}
		if fake.last(t).method != m {
			t.Fatalf("%s was not handed on", m)
		}
	}

	n := fake.count()
	for _, bad := range []struct{ args, typ string }{
		{`{"text":"x"}`, "invalidArguments"},
		{`{"accountId":"` + acct(mbTwo) + `","text":"x"}`, "accountNotFound"},
		{`{"accountId":"nope","text":"x"}`, "accountNotFound"},
	} {
		if name, a := aiCall(t, ts, "Ai/translate", bad.args); name != "error" || a["type"] != bad.typ {
			t.Fatalf("%s: %s %v", bad.args, name, a)
		}
	}
	if fake.count() != n {
		t.Fatal("a refused call was handed on")
	}

	// the control plane's refusals, as it says them
	fake.answer = func(string, map[string]any) (LinkedAnswer, error) {
		return LinkedAnswer{Error: &LinkedError{Type: "rateLimit", Description: "Try again later.", RetryAfter: 300}}, nil
	}
	if name, a := aiCall(t, ts, "Ai/rewrite", `{"accountId":"`+own+`","text":"x","style":"formal"}`); name != "error" || a["type"] != "rateLimit" || a["retryAfter"] != float64(300) {
		t.Fatalf("%s %v", name, a)
	}
	fake.answer = func(string, map[string]any) (LinkedAnswer, error) {
		return LinkedAnswer{Error: &LinkedError{Type: "noticeRequired", Description: "Read what AI assist sends where first."}}, nil
	}
	if _, a := aiCall(t, ts, "Ai/translate", `{"accountId":"`+own+`","text":"x","toLanguage":"en"}`); a["type"] != "noticeRequired" {
		t.Fatalf("%v", a)
	}
	fake.answer = func(string, map[string]any) (LinkedAnswer, error) {
		return LinkedAnswer{}, &Refused{Reason: "may_not_use_ai"}
	}
	if _, a := aiCall(t, ts, "Ai/translate", `{"accountId":"`+own+`","text":"x","toLanguage":"en"}`); a["type"] != "forbidden" {
		t.Fatalf("%v", a)
	}
	fake.answer = func(string, map[string]any) (LinkedAnswer, error) {
		return LinkedAnswer{}, errors.New("connection refused")
	}
	if _, a := aiCall(t, ts, "Ai/translate", `{"accountId":"`+own+`","text":"`+aiCanary+`","toLanguage":"en"}`); a["type"] != "serverUnavailable" {
		t.Fatalf("%v", a)
	}
	if strings.Contains(ts.logs.String(), aiCanary) {
		t.Fatal("the text is in the log")
	}
}

const aiQuotedReply = "From: A Person <a.person@example.net>\r\nTo: one@example.com\r\nSubject: Re: Thursday\r\nDate: Tue, 02 Dec 2026 10:00:00 +0000\r\n\r\n" +
	"Yes, Thursday at 10 works. Could you bring the report?\r\n\r\nOn Mon, 1 Dec 2026 at 09:00, One <one@example.com> wrote:\r\n> Shall we meet on Thursday?\r\n> QUOTED-NEVER-SENT\r\n"

const aiHTMLMessage = "From: One <one@example.com>\r\nTo: a.person@example.net\r\nSubject: Thursday\r\nDate: Mon, 01 Dec 2026 09:00:00 +0000\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n\r\n<p>Shall we meet on <b>Thursday</b>?</p><p>Best, One</p>\r\n"

const aiWithAttachment = "From: B Other <b@example.org>\r\nTo: one@example.com\r\nSubject: Re: Thursday\r\nDate: Wed, 03 Dec 2026 08:00:00 +0000\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nThe report is attached.\r\n" +
	"--b1\r\nContent-Type: text/plain; name=\"report.txt\"\r\nContent-Disposition: attachment; filename=\"report.txt\"\r\n\r\nATTACHMENT-NEVER-SENT\r\n--b1--\r\n"

// Ai/summarize builds the text from the emails the session may read: oldest first, each with its sender, without the
// quotes, the attachments or any other header; an email it cannot read is notFound, and nothing is handed on.
func TestAISummarizeBuildsTheTextItself(t *testing.T) {
	ts := newTestServer(t, nil)
	fake := &fakeAI{}
	ts.SetAI(fake)
	h := ts.handle(t, mbOne)
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	reply := put(t, h, h.Inbox(), aiQuotedReply, at.Add(-24*time.Hour), 0)
	first := put(t, h, h.Inbox(), aiHTMLMessage, at.Add(-48*time.Hour), 0)
	third := put(t, h, h.Inbox(), aiWithAttachment, at, 0)
	own := acct(mbOne)

	name, a := aiCall(t, ts, "Ai/summarize", `{"accountId":"`+own+`","emailIds":["`+third+`","`+reply+`","`+first+`"]}`)
	if name != "Ai/summarize" || a["truncated"] != false || a["accountId"] != own {
		t.Fatalf("%s %v", name, a)
	}
	c := fake.last(t)
	text, _ := c.args["text"].(string)
	if len(c.args) != 1 || c.method != "Ai/summarize" {
		t.Fatalf("%+v", c)
	}
	for _, never := range []string{"QUOTED-NEVER-SENT", "ATTACHMENT-NEVER-SENT", "Subject", "Thursday at 10 works. Could you bring the report?\n\nOn Mon", "<b>", "one@example.com wrote", "Date:"} {
		if strings.Contains(text, never) {
			t.Fatalf("%q is in the text:\n%s", never, text)
		}
	}
	iFirst, iReply, iThird := strings.Index(text, "Shall we meet on"), strings.Index(text, "Yes, Thursday at 10 works."), strings.Index(text, "The report is attached.")
	if iFirst < 0 || iReply < iFirst || iThird < iReply {
		t.Fatalf("not oldest first:\n%s", text)
	}
	for _, sender := range []string{"From: One <one@example.com>", "From: A Person <a.person@example.net>", "From: B Other <b@example.org>"} {
		if !strings.Contains(text, sender) {
			t.Fatalf("%q is not in the text:\n%s", sender, text)
		}
	}

	// another mailbox's email, an unknown id, a bad one: notFound, and nothing goes
	h2 := ts.handle(t, mbTwo)
	theirs := put(t, h2, h2.Inbox(), simple("x@example.net", userTwo, "Private", "Mon, 01 Dec 2026 09:00:00 +0000", "PRIVATE-NEVER-SENT"), at, 0)
	n := fake.count()
	for _, ids := range []string{`["` + theirs + `"]`, `["` + first + `","` + theirs + `"]`, `["eNOPE"]`, `["not an id"]`} {
		if name, a := aiCall(t, ts, "Ai/summarize", `{"accountId":"`+own+`","emailIds":`+ids+`}`); name != "error" || a["type"] != "notFound" {
			t.Fatalf("%s: %s %v", ids, name, a)
		}
	}
	for _, bad := range []string{`{"accountId":"` + own + `","emailIds":[]}`, `{"accountId":"` + own + `"}`, `{"accountId":"` + own + `","emailIds":["` + first + `"],"text":"from the client"}`, `{"emailIds":["` + first + `"]}`} {
		if name, a := aiCall(t, ts, "Ai/summarize", bad); name != "error" || a["type"] != "invalidArguments" {
			t.Fatalf("%s: %s %v", bad, name, a)
		}
	}
	if name, a := aiCall(t, ts, "Ai/summarize", `{"accountId":"`+acct(mbTwo)+`","emailIds":["`+theirs+`"]}`); name != "error" || a["type"] != "accountNotFound" {
		t.Fatalf("%s %v", name, a)
	}
	if fake.count() != n {
		t.Fatal("a refused summary was handed on")
	}

	// Ai/draftReply: the email replied to, built the same way, and the instruction
	name, a = aiCall(t, ts, "Ai/draftReply", `{"accountId":"`+own+`","emailId":"`+reply+`","instruction":"say yes"}`)
	if name != "Ai/draftReply" || a["truncated"] != false {
		t.Fatalf("%s %v", name, a)
	}
	c = fake.last(t)
	if c.args["instruction"] != "say yes" || !strings.HasPrefix(c.args["text"].(string), "From: A Person <a.person@example.net>\n\nYes, Thursday") || strings.Contains(c.args["text"].(string), "QUOTED-NEVER-SENT") {
		t.Fatalf("%+v", c)
	}
	if name, a := aiCall(t, ts, "Ai/draftReply", `{"accountId":"`+own+`","emailId":"`+theirs+`","instruction":"say yes"}`); name != "error" || a["type"] != "notFound" {
		t.Fatalf("%s %v", name, a)
	}

	// over the limit: cut from the oldest, and said so
	long := put(t, h, h.Inbox(), simple("c@example.org", userOne, "Long", "Thu, 04 Dec 2026 08:00:00 +0000", strings.Repeat("word word word word word\r\n", maxAIThread/26+100)+"THE-NEWEST-END"), at.Add(time.Hour), 0)
	_, a = aiCall(t, ts, "Ai/summarize", `{"accountId":"`+own+`","emailIds":["`+first+`","`+long+`"]}`)
	text = fake.last(t).args["text"].(string)
	if a["truncated"] != true || utf8.RuneCountInString(text) != maxAIThread || !strings.HasSuffix(text, "THE-NEWEST-END") || strings.Contains(text, "Shall we meet") {
		t.Fatalf("truncated %v, %d characters", a["truncated"], utf8.RuneCountInString(text))
	}
	if strings.Contains(ts.logs.String(), "Shall we meet") {
		t.Fatal("the text is in the log")
	}
}

// The quotes of earlier messages are cut, in the languages the webmail offers, and the user's own words are kept.
func TestCutQuotes(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Yes.\n\nOn Mon, 1 Dec 2026 at 09:00, One <one@example.com> wrote:\n> Hi\n", "Yes."},
		{"Yes.\nOn Mon, 1 Dec 2026 at 09:00, One\n<one@example.com> wrote:\n> Hi", "Yes."},
		{"Ja.\n\nDen 1. dec. 2026 kl. 09.00 skrev One <one@example.com>:\nGammel tekst", "Ja."},
		{"Ja.\n\nAm 1. Dezember 2026 um 09:00 schrieb One <one@example.com>:\n> Alt", "Ja."},
		{"Note: on page 3 we wrote the plan.\nKeep", "Note: on page 3 we wrote the plan.\nKeep"},
		{"Ja.\n\nDen 1. dec. 2026 kl. 09.00 skrev one@example.com:\nGammel tekst", "Ja."},
		{"Ja.\n\nAm 01.12.2026 um 09:00 schrieb One <one@example.com>:\n> Alt", "Ja."},
		{"Oui.\n\nLe 1 déc. 2026 à 09:00, One <one@example.com> a écrit :\n> Vieux", "Oui."},
		{"Yes.\n\n-----Original Message-----\nFrom: One\nOld text", "Yes."},
		{"Yes.\n\n________________________________\nFrom: One <one@example.com>\nSent: Monday", "Yes."},
		{"Here is what I wrote:\nthe plan", "Here is what I wrote:\nthe plan"},
		{"Keep this\n> quoted\n  > also quoted\nand this", "Keep this\nand this"},
		{"Windows\r\nlines\r\n> q\r\n", "Windows\nlines"},
	} {
		if got := cutQuotes(tc.in); got != tc.want {
			t.Errorf("cutQuotes(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The whole is cut from the start to the limit, on a character, never in one; under it nothing is cut.
func TestBuildThread(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	msgs := []threadMessage{{From: "B <b@example.org>", At: at.Add(time.Hour), Body: "second"}, {From: "A\r\nInjected: header", At: at, Body: "first"}, {At: at.Add(2 * time.Hour), Body: "third"}}
	got, cut := buildThread(msgs, 1000)
	want := "From: A  Injected: header\n\nfirst\n\n---\n\nFrom: B <b@example.org>\n\nsecond\n\n---\n\nFrom: (unknown sender)\n\nthird"
	if cut || got != want {
		t.Fatalf("%v %q", cut, got)
	}
	got, cut = buildThread([]threadMessage{{From: "a@example.org", Body: strings.Repeat("ü", 50) + "END"}}, 10)
	if !cut || got != strings.Repeat("ü", 7)+"END" || !utf8.ValidString(got) {
		t.Fatalf("%v %q", cut, got)
	}
	if got, cut := buildThread(nil, 10); got != "" || cut {
		t.Fatalf("%q %v", got, cut)
	}
}
