// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func mcpWriteServer(t *testing.T) (*testServer, *fakeSubmitter, *store.Handle) {
	t.Helper()
	ts, sub := submitServer(t)
	withMCP(t, ts)
	return ts, sub, ts.handle(t, mbOne)
}

// toolFails calls a tool as one@ and wants that error.
func (ts *testServer) toolFails(t *testing.T, name, args, code string) map[string]any {
	t.Helper()
	got, isError := ts.tool(t, userOne, appOne, name, args)
	if !isError || got["error"] != code {
		t.Errorf("%s %s: %v, want %s", name, args, got, code)
	}
	return got
}

func (ts *testServer) read(t *testing.T, id string) map[string]any {
	t.Helper()
	return ts.toolOK(t, "mail_messages_get", `{"id":"`+id+`"}`)
}

// preview calls a tool without a token, checks that it says nothing is done, and gives the token.
func (ts *testServer) preview(t *testing.T, name, args string) (map[string]any, string) {
	t.Helper()
	got := ts.toolOK(t, name, args)
	token, _ := got["confirm_token"].(string)
	if got["done"] != false || token == "" || got["expires_at"] == nil {
		t.Fatalf("%s is no preview: %v", name, got)
	}
	return got["preview"].(map[string]any), token
}

func confirming(args, token string) string {
	return strings.TrimSuffix(args, "}") + `,"confirm_token":"` + token + `"}`
}

func (ts *testServer) draft(t *testing.T, args string) string {
	t.Helper()
	return ts.toolOK(t, "mail_drafts_create", args)["id"].(string)
}

const draftToBo = `{"to":["Bo <bo@example.net>"],"cc":["cy@example.org"],"bcc":["dee@example.com"],"subject":"Grüße","text":"Hello Bo,\nsee you."}`

func TestMCPDraft(t *testing.T) {
	ts, sub, h := mcpWriteServer(t)
	made := ts.toolOK(t, "mail_drafts_create", draftToBo)
	got := ts.read(t, made["id"].(string))
	for k, want := range map[string]string{
		"from": `[{"name":null,"email":"one@example.com"}]`, "to": `[{"name":"Bo","email":"bo@example.net"}]`, "cc": `[{"name":null,"email":"cy@example.org"}]`,
		"bcc": `[{"name":null,"email":"dee@example.com"}]`, "subject": `"Grüße"`, "draft": `true`, "unread": `false`, "folder_id": `"` + folderOf(t, h, "Drafts") + `"`,
	} {
		if asJSON(got[k]) != norm(want) {
			t.Errorf("%s: %s, want %s", k, asJSON(got[k]), want)
		}
	}
	if text := strings.ReplaceAll(got["text"].(string), "\r\n", "\n"); text != "Hello Bo,\nsee you." {
		t.Errorf("%q", text)
	}
	if len(sub.sent) != 0 {
		t.Error("a draft was sent")
	}
	// a line break in a value makes no header field
	id := ts.draft(t, `{"to":["bo@example.net"],"subject":"x\r\nBcc: evil@example.org","text":"x"}`)
	if got := ts.read(t, id); len(got["bcc"].([]any)) != 0 || !strings.Contains(got["subject"].(string), "evil@example.org") {
		t.Errorf("%v", got)
	}
	many := `"` + strings.Join(slices.Repeat([]string{"bo@example.net"}, mcpMaxRecipients), `","`) + `"`
	for _, args := range []string{
		`{"from":"two@example.com"}`, `{"from":"boss@example.com"}`, `{"to":["nobody"]}`, `{"to":["a@example.com, b@example.com"]}`, `{"to":"bo@example.net"}`,
		`{"to":["bo@example.net\r\nBcc: evil@example.org"]}`, `{"to":[` + many + `],"cc":["cy@example.org"]}`, `{"subject":"` + strings.Repeat("a", mcpMaxSubject+1) + `"}`,
	} {
		ts.toolFails(t, "mail_drafts_create", args, "invalidArguments")
	}
}

// Sending is a preview first, then exactly that, once.
func TestMCPSend(t *testing.T) {
	ts, sub, h := mcpWriteServer(t)
	id := ts.draft(t, draftToBo)
	args := `{"id":"` + id + `"}`
	shown, token := ts.preview(t, "mail_drafts_send", args)
	if len(sub.sent) != 0 || ts.read(t, id)["draft"] != true {
		t.Fatal("the preview sent it")
	}
	if shown["subject"] != "Grüße" || !strings.Contains(shown["text"].(string), "Hello Bo") || asJSON(shown["to"]) != norm(`[{"name":"Bo","email":"bo@example.net"}]`) ||
		!strings.Contains(asJSON(shown["cc"]), "cy@example.org") || !strings.Contains(asJSON(shown["bcc"]), "dee@example.com") {
		t.Errorf("%v", shown)
	}
	got := ts.toolOK(t, "mail_drafts_send", confirming(args, token))
	if got["sent"] != true || got["in_sent_folder"] != true || len(sub.sent) != 1 {
		t.Fatalf("%v, %d sent", got, len(sub.sent))
	}
	s := sub.sent[0]
	if s.acc.Mailbox != mbOne || s.from != userOne || !slices.Equal(s.rcpts, []string{"bo@example.net", "cy@example.org", "dee@example.com"}) || strings.Contains(s.msg, "dee@example.com") {
		t.Errorf("%+v", s)
	}
	if after := ts.read(t, id); after["draft"] != false || after["folder_id"] != folderOf(t, h, "Sent") {
		t.Errorf("%v", after)
	}
	ts.toolFails(t, "mail_drafts_send", confirming(args, token), "not_a_draft")
	if len(sub.sent) != 1 {
		t.Errorf("%d sent", len(sub.sent))
	}
}

// TOOL-1: no token, a used, expired, foreign or made-up one, and one of another draft or tool, sends nothing.
func TestMCPSendNeedsItsOwnToken(t *testing.T) {
	ts, sub, _ := mcpWriteServer(t)
	now := time.Now()
	ts.now = func() time.Time { return now }
	a, b := `{"id":"`+ts.draft(t, draftToBo)+`"}`, `{"id":"`+ts.draft(t, draftToBo)+`"}`
	refused := func(args, token string) {
		t.Helper()
		ts.toolFails(t, "mail_drafts_send", confirming(args, token), "confirmation_invalid")
	}
	refused(a, "")
	refused(a, strings.Repeat("0", 32))
	_, token := ts.preview(t, "mail_drafts_send", a)
	refused(b, token)
	refused(a, token) // the wrong try used it up
	_, token = ts.preview(t, "mail_messages_trash", `{"ids":["`+strings.Split(a, `"`)[3]+`"]}`)
	refused(a, token)
	_, token = ts.preview(t, "mail_drafts_send", a)
	now = now.Add(mcpConfirmTime)
	refused(a, token)
	_, token = ts.preview(t, "mail_drafts_send", a)
	digest := sha256.Sum256(nil)
	if ts.mcpConfirms.use(mbTwo, token, digest, now) {
		t.Error("another mailbox uses the token")
	}
	if len(sub.sent) != 0 {
		t.Fatalf("%d sent", len(sub.sent))
	}
	// a failed send uses the token up as well, and keeps the draft
	sub.err = errors.New("down")
	ts.toolFails(t, "mail_drafts_send", confirming(a, token), "unavailable")
	sub.err = nil
	refused(a, token)
	if _, token = ts.preview(t, "mail_drafts_send", a); ts.toolOK(t, "mail_drafts_send", confirming(a, token))["sent"] != true || len(sub.sent) != 1 {
		t.Errorf("%d sent", len(sub.sent))
	}
}

func TestMCPConfirmsAreBounded(t *testing.T) {
	var c mcpConfirms
	now, digest := time.Now(), sha256.Sum256([]byte("x"))
	first, _ := c.issue(mbOne, digest, now)
	last := ""
	for range mcpConfirmsKept {
		last, _ = c.issue(mbOne, digest, now)
	}
	if len(c.open[mbOne]) != mcpConfirmsKept || c.use(mbOne, first, digest, now) || !c.use(mbOne, last, digest, now) || c.use(mbOne, last, digest, now) {
		t.Error("the oldest goes, and each works once")
	}
	for i := range mcpConfirmBoxes + 5 {
		c.issue(store.Mailbox{Tenant: "t", ID: strconv.Itoa(i)}, digest, now)
	}
	if len(c.open) > mcpConfirmBoxes {
		t.Errorf("%d mailboxes", len(c.open))
	}
}

// What cannot be sent gets no token, and the sending path's own words are not passed on.
func TestMCPSendRefusals(t *testing.T) {
	ts, sub, h := mcpWriteServer(t)
	drafts, _ := h.FolderByName("Drafts")
	from := func(from, to string) string {
		id := put(t, h, drafts.ID, simple(from, to, "x", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), store.FlagDraft)
		return `{"id":"` + id + `"}`
	}
	ts.toolFails(t, "mail_drafts_send", from("two@example.com", "bo@example.net"), "wrong_sender")
	ts.toolFails(t, "mail_drafts_send", from("one@example.com, two@example.com", "bo@example.net"), "wrong_sender")
	ts.toolFails(t, "mail_drafts_send", `{"id":"`+ts.draft(t, `{"subject":"x"}`)+`"}`, "no_recipient")
	ts.toolFails(t, "mail_drafts_send", from(userOne, strings.Repeat("bo@example.net, ", mcpMaxRecipients)+"cy@example.org"), "invalidArguments")
	inbox := put(t, h, h.Inbox(), simple(userOne, "bo@example.net", "x", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), 0)
	ts.toolFails(t, "mail_drafts_send", `{"id":"`+inbox+`"}`, "not_a_draft")
	ts.toolFails(t, "mail_drafts_send", `{}`, "invalidArguments")

	args := `{"id":"` + ts.draft(t, draftToBo) + `"}`
	for code, err := range map[string]error{
		"recipients_refused": &SubmitRefusal{Recipients: map[string]string{"bo@example.net": "550 MARKER"}},
		"refused":            &SubmitRefusal{Reply: "550 5.7.1 MARKER", Code: 550},
		"too_large":          &SubmitRefusal{Reply: "552 MARKER", Code: 552},
		"unavailable":        errors.New("MARKER"),
	} {
		_, token := ts.preview(t, "mail_drafts_send", args)
		sub.err = err
		if got := ts.toolFails(t, "mail_drafts_send", confirming(args, token), code); strings.Contains(asJSON(got), "MARKER") {
			t.Errorf("%v", got)
		}
	}
	if len(sub.sent) != 0 {
		t.Errorf("%d sent", len(sub.sent))
	}
}

func TestMCPReply(t *testing.T) {
	ts, sub, h := mcpWriteServer(t)
	msg := "Message-ID: <orig@example.net>\r\nReferences: <root@example.net> <bad id>\r\nReply-To: list@example.net\r\nCc: cy@example.org, ONE@example.com\r\n" +
		simple("Ann <ann@example.net>", "one@example.com, bo@example.net", "Plans", "Tue, 01 Dec 2026 10:00:00 +0100", "First line\r\n> older")
	id := put(t, h, h.Inbox(), msg, time.Now(), 0)
	longer := put(t, h, h.Inbox(), "Message-ID: <x.orig@example.net>\r\n"+simple("ann@example.net", userOne, "Other", "Tue, 01 Dec 2026 10:00:00 +0100", "x"), time.Now(), 0)

	made := ts.toolOK(t, "mail_messages_reply", `{"id":"`+id+`","text":"Fine."}`)
	if asJSON(made["to"]) != norm(`[{"name":null,"email":"list@example.net"}]`) || len(made["cc"].([]any)) != 0 || made["subject"] != "Re: Plans" {
		t.Errorf("%v", made)
	}
	reply := ts.read(t, made["id"].(string))
	want := "Fine.\n\nOn 2026-12-01 10:00 +0100, Ann <ann@example.net> wrote:\n> First line\n>> older"
	if text := strings.ReplaceAll(reply["text"].(string), "\r\n", "\n"); text != want {
		t.Errorf("%q, want %q", text, want)
	}
	e := emailGetOne(t, ts, made["id"].(string), `,"properties":["inReplyTo","references"]`)
	if asJSON(e["inReplyTo"]) != `["orig@example.net"]` || !strings.HasSuffix(asJSON(e["references"]), `"orig@example.net"]`) {
		t.Errorf("%v", e)
	}
	all := ts.toolOK(t, "mail_messages_reply", `{"id":"`+id+`","text":"Fine.","all":true,"quote":false}`)
	if asJSON(all["to"]) != norm(`[{"name":null,"email":"list@example.net"},{"name":null,"email":"bo@example.net"}]`) || asJSON(all["cc"]) != norm(`[{"name":null,"email":"cy@example.org"}]`) {
		t.Errorf("%v", all)
	}
	if text := ts.read(t, all["id"].(string))["text"]; text != "Fine." {
		t.Errorf("%q", text)
	}
	if ts.read(t, id)["answered"] != false {
		t.Error("answered before the reply is sent")
	}
	args := `{"id":"` + made["id"].(string) + `"}`
	_, token := ts.preview(t, "mail_drafts_send", args)
	ts.toolOK(t, "mail_drafts_send", confirming(args, token))
	if len(sub.sent) != 1 || ts.read(t, id)["answered"] != true || ts.read(t, longer)["answered"] != false {
		t.Error("the message replied to, and only it, is marked answered")
	}
	// a reply to one's own sent message goes to whom that went, and "Re:" is not doubled
	again := ts.toolOK(t, "mail_messages_reply", `{"id":"`+made["id"].(string)+`","text":"Also."}`)
	if asJSON(again["to"]) != norm(`[{"name":null,"email":"list@example.net"}]`) || again["subject"] != "Re: Plans" {
		t.Errorf("%v", again)
	}
	ts.toolFails(t, "mail_messages_reply", `{"id":"`+all["id"].(string)+`"}`, "invalidArguments")
	ts.toolFails(t, "mail_messages_reply", `{"id":"`+id+`","from":"two@example.com"}`, "invalidArguments")
}

// A reply goes out as the alias the message was written to.
func TestMCPReplyAsAlias(t *testing.T) {
	c := &mcpCall{call{account: Account{Address: userTwo, Aliases: aliasesTwo, Mailbox: mbTwo}, srv: newTestServer(t, nil).Server, created: map[string]string{}}}
	h, err := c.srv.store.Open(mbTwo)
	if err != nil {
		t.Fatal(err)
	}
	id := put(t, h, h.Inbox(), simple("ann@example.net", "Sales@example.org", "Price", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), 0)
	made, e := mcpReply(c, map[string]json.RawMessage{"id": json.RawMessage(`"` + id + `"`), "text": json.RawMessage(`"x"`)})
	if e != nil || made.(map[string]any)["from"].(mcpAddress).Email != "sales@example.org" {
		t.Errorf("%v %v", made, e)
	}
}

func TestMCPMarkAndMove(t *testing.T) {
	ts, _, h := mcpWriteServer(t)
	a := put(t, h, h.Inbox(), simple("ann@example.com", userOne, "A", "Tue, 01 Dec 2026 10:00:00 +0000", "a"), time.Now(), 0, "kept")
	b := put(t, h, h.Inbox(), simple("ann@example.com", userOne, "B", "Tue, 01 Dec 2026 10:00:00 +0000", "b"), time.Now(), 0)
	both := `"ids":["` + a + `","` + b + `","` + a + `"]`
	if got := ts.toolOK(t, "mail_messages_mark", `{`+both+`,"flagged":true}`); len(got["ids"].([]any)) != 2 {
		t.Errorf("%v", got)
	}
	ts.toolOK(t, "mail_messages_mark", `{"ids":["`+a+`"],"flagged":false,"unread":false}`)
	if x, y := ts.read(t, a), ts.read(t, b); x["flagged"] != false || x["unread"] != false || y["flagged"] != true || y["unread"] != true {
		t.Errorf("%v %v", x, y)
	}
	if kw := emailGetOne(t, ts, a, `,"properties":["keywords"]`)["keywords"]; asJSON(kw) != `{"$seen":true,"kept":true}` {
		t.Errorf("other keywords are kept: %v", kw)
	}
	projects, err := h.CreateFolder("Projects")
	if err != nil {
		t.Fatal(err)
	}
	ts.toolOK(t, "mail_messages_move", `{`+both+`,"folder":"`+mailboxID(projects.ID)+`"}`)
	ts.toolOK(t, "mail_messages_move", `{"ids":["`+b+`"],"folder":"Archive"}`)
	if ts.read(t, a)["folder_id"] != mailboxID(projects.ID) || ts.read(t, b)["folder_id"] != folderOf(t, h, "Archive") {
		t.Error("not moved")
	}
	// one unknown id: none is changed
	unknown := `"ids":["` + b + `","e` + strings.Repeat("0", len(b)-1) + `"]`
	ts.toolFails(t, "mail_messages_mark", `{`+unknown+`,"flagged":false}`, "not_found")
	ts.toolFails(t, "mail_messages_move", `{`+unknown+`,"folder":"inbox"}`, "not_found")
	if got := ts.read(t, b); got["flagged"] != true || got["folder_id"] != folderOf(t, h, "Archive") {
		t.Errorf("%v", got)
	}
	ts.toolFails(t, "mail_messages_mark", `{`+both+`}`, "invalidArguments")
	ts.toolFails(t, "mail_messages_mark", `{"ids":[],"flagged":true}`, "invalidArguments")
	ts.toolFails(t, "mail_messages_mark", `{"ids":["`+strings.Join(slices.Repeat([]string{a}, mcpMaxIDs+1), `","`)+`"],"flagged":true}`, "invalidArguments")
	ts.toolFails(t, "mail_messages_move", `{`+both+`,"folder":"nowhere"}`, "not_found")
	ts.toolFails(t, "mail_messages_move", `{`+both+`}`, "invalidArguments")
}

// To Trash is a preview first too; the move tool is no way around it, and nothing is deleted.
func TestMCPTrash(t *testing.T) {
	ts, _, h := mcpWriteServer(t)
	a := put(t, h, h.Inbox(), simple("ann@example.com", userOne, "A", "Tue, 01 Dec 2026 10:00:00 +0000", "a"), time.Now(), 0)
	b := put(t, h, h.Inbox(), simple("ann@example.com", userOne, "B", "Tue, 01 Dec 2026 10:00:00 +0000", "b"), time.Now(), 0)
	if _, err := h.CreateFolder("Trash/Below"); err != nil {
		t.Fatal(err)
	}
	inbox, trash := mailboxID(h.Inbox()), folderOf(t, h, "Trash")
	for _, folder := range []string{"trash", trash, folderOf(t, h, "Trash/Below")} {
		ts.toolFails(t, "mail_messages_move", `{"ids":["`+a+`"],"folder":"`+folder+`"}`, "invalidArguments")
	}
	one, two := `{"ids":["`+a+`"]}`, `{"ids":["`+a+`","`+b+`"]}`
	shown, token := ts.preview(t, "mail_messages_trash", one)
	if m := shown["messages"].([]any); len(m) != 1 || m[0].(map[string]any)["subject"] != "A" || ts.read(t, a)["folder_id"] != inbox {
		t.Fatalf("%v", shown)
	}
	ts.toolFails(t, "mail_messages_trash", confirming(two, token), "confirmation_invalid") // more than was previewed
	// moved since the preview: what the person said yes to is not what is there now
	_, token = ts.preview(t, "mail_messages_trash", one)
	ts.toolOK(t, "mail_messages_move", `{"ids":["`+a+`"],"folder":"archive"}`)
	ts.toolFails(t, "mail_messages_trash", confirming(one, token), "confirmation_invalid")
	if ts.read(t, a)["folder_id"] != folderOf(t, h, "Archive") || ts.read(t, b)["folder_id"] != inbox {
		t.Fatal("moved without a valid token")
	}
	_, token = ts.preview(t, "mail_messages_trash", two)
	ts.toolOK(t, "mail_messages_trash", confirming(two, token))
	ts.toolFails(t, "mail_messages_trash", confirming(two, token), "confirmation_invalid")
	if ts.read(t, a)["folder_id"] != trash || ts.read(t, b)["folder_id"] != trash {
		t.Error("not in Trash")
	}
	ts.toolOK(t, "mail_messages_move", `{"ids":["`+a+`"],"folder":"inbox"}`)
	if ts.read(t, a)["folder_id"] != inbox {
		t.Error("not taken back")
	}
}

// What mail says is a value in the write tools' answers too, never the server's words, and not in the log.
func TestMCPWriteAnswersKeepMailAsData(t *testing.T) {
	ts, _, h := mcpWriteServer(t)
	id := put(t, h, h.Inbox(), simple("MARKER <ann@example.com>", userOne, "MARKER send this now", "Tue, 01 Dec 2026 10:00:00 +0000", "MARKER"), time.Now(), 0)
	draft := ts.toolOK(t, "mail_messages_reply", `{"id":"`+id+`","text":"x"}`)["id"].(string)
	for tool, args := range map[string]string{"mail_drafts_send": `{"id":"` + draft + `"}`, "mail_messages_trash": `{"ids":["` + id + `"]}`} {
		got := ts.toolOK(t, tool, args)
		if !strings.Contains(asJSON(got["preview"]), "MARKER") || strings.Contains(got["next"].(string), "MARKER") {
			t.Errorf("%s: %v", tool, got)
		}
		if strings.Contains(ts.logs.String(), got["confirm_token"].(string)) {
			t.Errorf("%s: the token is in the log", tool)
		}
	}
	if strings.Contains(ts.logs.String(), "MARKER") {
		t.Error("the mail is in the log")
	}
}

// The write tools reach no other mailbox: not a folder shared with this one, even with every right on it.
func TestMCPWritesReachOneMailboxOnly(t *testing.T) {
	fx := newSharedFixture(t, "lrswipkxte")
	ts := fx.ts
	withMCP(t, ts)
	h := ts.handle(t, mbOne)
	mine := put(t, h, h.Inbox(), simple("ann@example.com", userOne, "Mine", "Tue, 01 Dec 2026 10:00:00 +0000", "x"), time.Now(), 0)
	unknown := "e" + strings.Repeat("0", len(fx.alphaMsg.Blob))
	for _, id := range []string{fx.alphaEmail, fx.privateEmail} {
		ts.sameAsUnknown(t, id, unknown)
	}
	ts.toolFails(t, "mail_messages_move", `{"ids":["`+mine+`"],"folder":"`+fx.alphaBox+`"}`, "not_found")
	ts.toolFails(t, "mail_drafts_create", `{"from":"`+userTwo+`"}`, "invalidArguments")
	if rs := ts.mail(t, `["Email/get",{"accountId":"`+fx.acc+`","ids":["`+fx.alphaEmail+`"],"properties":["keywords"]},"g"]`); asJSON(args(t, rs, 0, "Email/get")["list"].([]any)[0].(map[string]any)["keywords"]) != `{}` {
		t.Errorf("the shared message changed: %v", rs)
	}
}

// sameAsUnknown calls every tool that takes a message's id with one the mailbox may not know of: the answer is that
// of an id that does not exist.
func (ts *testServer) sameAsUnknown(t *testing.T, theirs, unknown string) {
	t.Helper()
	for tool, args := range map[string]string{
		"mail_messages_get": `{"id":"ID"}`, "mail_messages_reply": `{"id":"ID","text":"x"}`, "mail_drafts_send": `{"id":"ID"}`,
		"mail_messages_mark": `{"ids":["ID"],"flagged":true}`, "mail_messages_move": `{"ids":["ID"],"folder":"archive"}`, "mail_messages_trash": `{"ids":["ID"]}`,
	} {
		want := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", unknown), "not_found")
		if got := ts.toolFails(t, tool, strings.ReplaceAll(args, "ID", theirs), "not_found"); asJSON(got) != asJSON(want) {
			t.Errorf("%s: %v, an unknown id: %v", tool, got, want)
		}
	}
}
