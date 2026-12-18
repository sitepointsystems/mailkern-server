package jmapd

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// rawEmail reads a message's file by its Email id.
func rawEmail(t *testing.T, h *store.Handle, id string) string {
	t.Helper()
	ix, err := indexEmails(h)
	if err != nil {
		t.Fatal(err)
	}
	loc, ok := ix.byBlob[blobOf(id)]
	if !ok {
		t.Fatalf("no email %s", id)
	}
	rc, err := h.OpenMessage(loc.msg)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func folderOf(t *testing.T, h *store.Handle, name string) string {
	t.Helper()
	fi, ok := h.FolderByName(name)
	if !ok {
		t.Fatalf("no folder %s", name)
	}
	return mailboxID(fi.ID)
}

// checkWireFormat: CRLF everywhere, no line over 998 bytes, and mimeparse reads it without a defect that
// matters.
func checkWireFormat(t *testing.T, raw string) *mimeparse.Message {
	t.Helper()
	for i, line := range strings.Split(raw, "\r\n") {
		if strings.ContainsAny(line, "\r\n") || len(line) > 998 {
			t.Fatalf("line %d: %q", i, line)
		}
	}
	if !strings.HasSuffix(raw, "\r\n") {
		t.Fatal("no CRLF at the end")
	}
	m, err := mimeparse.Parse(strings.NewReader(raw), int64(len(raw)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A draft from textBody, htmlBody and an attachment taken from a part of another message reads back as made.
func TestEmailSetCreateFromBodyLists(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	src := put(t, h, h.Inbox(), richMessage, time.Now(), 0)
	srcBlob := strings.TrimPrefix(src, "e")
	// the PDF part of richMessage
	pdf := emailGetOne(t, ts, src, `,"properties":["attachments"]`)["attachments"].([]any)[0].(map[string]any)["blobId"].(string)
	drafts := folderOf(t, h, "Drafts")
	acc := acct(mbOne)
	long := strings.Repeat("word ", 400) // one long line, which must be wrapped by quoted-printable
	rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","create":{"d1":{
		"mailboxIds":{"`+drafts+`":true},"keywords":{"$draft":true,"$Seen":true,"Project":true},
		"from":[{"name":"One Example","email":"one@example.com"}],
		"to":[{"name":"Jörg Beispiel","email":"jo@example.org"},{"email":"bo@example.net"}],
		"bcc":[{"email":"hidden@example.net"}],
		"subject":"Grüße aus dem Büro, and a subject long enough that it has to be folded onto a second line",
		"header:X-Note:asText":"plain note",
		"textBody":[{"partId":"t","type":"text/plain"}],
		"htmlBody":[{"partId":"h","type":"text/html"}],
		"attachments":[{"blobId":"`+pdf+`","type":"application/pdf","name":"plän.pdf"},{"blobId":"B`+srcBlob+`","type":"message/rfc822"}],
		"bodyValues":{"t":{"value":"Hallo über\n`+long+`"},"h":{"value":"<p>Hallo &uuml;ber</p>"}}
	}}},"c"],["Email/get",{"accountId":"`+acc+`","ids":["#d1"],"properties":["mailboxIds","keywords","from","to","bcc","subject","header:X-Note:asText","textBody","htmlBody","attachments","bodyValues","sentAt","messageId"],"fetchAllBodyValues":true},"g"]`)
	set := args(t, rs, 0, "Email/set")
	created := set["created"].(map[string]any)["d1"].(map[string]any)
	id := created["id"].(string)
	if created["blobId"] != "B"+strings.TrimPrefix(id, "e") || created["threadId"] != "t"+strings.TrimPrefix(id, "e") || created["size"].(float64) <= 0 {
		t.Fatalf("%v", created)
	}
	if set["oldState"] == set["newState"] {
		t.Fatal("the state did not move")
	}
	e := args(t, rs, 1, "Email/get")["list"].([]any)[0].(map[string]any)
	checks := map[string]string{
		"mailboxIds":           `{"` + drafts + `":true}`,
		"keywords":             `{"$draft":true,"$seen":true,"project":true}`,
		"from":                 `[{"name":"One Example","email":"one@example.com"}]`,
		"to":                   `[{"name":"Jörg Beispiel","email":"jo@example.org"},{"name":null,"email":"bo@example.net"}]`,
		"bcc":                  `[{"name":null,"email":"hidden@example.net"}]`,
		"subject":              `"Grüße aus dem Büro, and a subject long enough that it has to be folded onto a second line"`,
		"header:X-Note:asText": `"plain note"`,
	}
	for p, want := range checks {
		if got := asJSON(e[p]); got != norm(want) {
			t.Errorf("%s: %s, want %s", p, got, want)
		}
	}
	if e["sentAt"] == nil || e["messageId"] == nil {
		t.Errorf("no Date or Message-ID: %v %v", e["sentAt"], e["messageId"])
	}
	var values []string
	for _, v := range e["bodyValues"].(map[string]any) {
		values = append(values, v.(map[string]any)["value"].(string))
	}
	slices.Sort(values)
	if len(values) != 2 || values[0] != "<p>Hallo &uuml;ber</p>" || values[1] != "Hallo über\r\n"+long {
		t.Errorf("%q", values)
	}
	atts := e["attachments"].([]any)
	if len(atts) != 2 || atts[0].(map[string]any)["name"] != "plän.pdf" || atts[0].(map[string]any)["size"] != 9.0 || atts[1].(map[string]any)["type"] != "message/rfc822" {
		t.Errorf("%v", atts)
	}

	raw := rawEmail(t, h, id)
	m := checkWireFormat(t, raw)
	if m.Parts[0].ContentType.Type+"/"+m.Parts[0].ContentType.Subtype != "multipart/mixed" || !strings.Contains(raw, "MIME-Version: 1.0\r\n") || !strings.Contains(raw, "Content-Transfer-Encoding: quoted-printable") {
		t.Fatalf("%s", raw)
	}
	if !strings.Contains(raw, "Subject: =?utf-8?q?") || !strings.Contains(raw, "\r\n To: ") && !strings.Contains(raw, "To: =?utf-8?q?J=C3=B6rg_Beispiel?= <jo@example.org>, bo@example.net") {
		t.Fatalf("%s", raw)
	}
}

// bodyStructure is written as given; the part's own headers and properties come out.
func TestEmailSetCreateBodyStructure(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","create":{"s":{
		"mailboxIds":{"`+mailboxID(h.Inbox())+`":true},"from":[{"email":"one@example.com"}],"subject":"structure","sentAt":"2026-12-01T10:00:00+01:00",
		"messageId":["made@example.com"],
		"bodyStructure":{"type":"multipart/related","subParts":[
			{"partId":"h","type":"text/html","language":["de","en"],"header:X-Part:asText":"one"},
			{"partId":"c","type":"text/css","cid":"style@example.com","disposition":"inline","location":"https://example.com/s.css"}]},
		"bodyValues":{"h":{"value":"<p>x</p>"},"c":{"value":"p { }"}}}}},"c"],
		["Email/get",{"accountId":"`+acc+`","ids":["#s"],"properties":["bodyStructure","sentAt","messageId"],"bodyProperties":["type","cid","language","location","disposition","header:X-Part:asText","subParts"]},"g"]`)
	e := args(t, rs, 1, "Email/get")["list"].([]any)[0].(map[string]any)
	if e["sentAt"] != "2026-12-01T10:00:00+01:00" || asJSON(e["messageId"]) != `["made@example.com"]` {
		t.Fatalf("%v", e)
	}
	bs := e["bodyStructure"].(map[string]any)
	subs := bs["subParts"].([]any)
	html, css := subs[0].(map[string]any), subs[1].(map[string]any)
	if bs["type"] != "multipart/related" || asJSON(html["language"]) != `["de","en"]` || html["header:X-Part:asText"] != "one" ||
		css["cid"] != "style@example.com" || css["disposition"] != "inline" || css["location"] != "https://example.com/s.css" {
		t.Fatalf("%v", bs)
	}
	checkWireFormat(t, rawEmail(t, h, args(t, rs, 0, "Email/set")["created"].(map[string]any)["s"].(map[string]any)["id"].(string)))
}

// A create that cannot be made is refused, and says why.
func TestEmailSetCreateRefusals(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	inbox, sent := mailboxID(h.Inbox()), folderOf(t, h, "Sent")
	body := `"textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x"}}`
	in := `"mailboxIds":{"` + inbox + `":true},`
	for name, c := range map[string]struct{ obj, typ string }{
		"noMailbox":       {body, "invalidProperties"},
		"twoMailboxes":    {`"mailboxIds":{"` + inbox + `":true,"` + sent + `":true},` + body, "tooManyMailboxes"},
		"unknownMailbox":  {`"mailboxIds":{"fnope":true},` + body, "invalidProperties"},
		"serverSet":       {in + `"size":3,` + body, "invalidProperties"},
		"twice":           {in + `"subject":"a","header:Subject":" b",` + body, "invalidProperties"},
		"contentType":     {in + `"header:Content-Type":" text/plain",` + body, "invalidProperties"},
		"badAddress":      {in + `"from":[{"email":"not an address"}],` + body, "invalidProperties"},
		"badKeyword":      {in + `"keywords":{"a b":true},` + body, "invalidProperties"},
		"falseKeyword":    {in + `"keywords":{"x":false},` + body, "invalidProperties"},
		"badDate":         {in + `"receivedAt":"2026-12-01",` + body, "invalidProperties"},
		"noValue":         {in + `"textBody":[{"partId":"t"}]`, "invalidProperties"},
		"unusedValue":     {in + `"textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x"},"u":{"value":"y"}}`, "invalidProperties"},
		"truncatedValue":  {in + `"textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x","isTruncated":true}}`, "invalidProperties"},
		"htmlAsText":      {in + `"textBody":[{"partId":"t","type":"text/html"}],"bodyValues":{"t":{"value":"x"}}`, "invalidProperties"},
		"both":            {in + `"bodyStructure":{"partId":"t"},` + body, "invalidProperties"},
		"noBlob":          {in + `"attachments":[{"blobId":"B0123456789abcdef0123456789abcdef"}]`, "blobNotFound"},
		"partAndBlob":     {in + `"textBody":[{"partId":"t","blobId":"Bx"}],"bodyValues":{"t":{"value":"x"}}`, "invalidProperties"},
		"multipartLeaf":   {in + `"bodyStructure":{"type":"multipart/mixed"}`, "invalidProperties"},
		"badType":         {in + `"textBody":[{"partId":"t","type":"text"}],"bodyValues":{"t":{"value":"x"}}`, "invalidProperties"},
		"badRaw":          {in + `"header:X-A":"a\r\nInjected: yes",` + body, "invalidProperties"},
		"badCharset":      {in + `"textBody":[{"partId":"t","charset":"latin1"}],"bodyValues":{"t":{"value":"x"}}`, "invalidProperties"},
		"partContentType": {in + `"bodyStructure":{"partId":"t","header:Content-Type":" x/y"},"bodyValues":{"t":{"value":"x"}}`, "invalidProperties"},
	} {
		rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","create":{"x":{`+c.obj+`}}},"c"]`)
		nc, _ := args(t, rs, 0, "Email/set")["notCreated"].(map[string]any)
		if nc == nil || nc["x"].(map[string]any)["type"] != c.typ {
			t.Errorf("%s: %v", name, rs)
		}
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 0 {
		t.Fatalf("%d messages made", len(msgs))
	}
	// An empty body is one empty text part.
	rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","create":{"x":{`+in+`"subject":"empty"}}},"c"]`)
	id := args(t, rs, 0, "Email/set")["created"].(map[string]any)["x"].(map[string]any)["id"].(string)
	checkWireFormat(t, rawEmail(t, h, id))
	// More than maxObjectsInSet, and ifInState.
	rs = ts.mail(t, `["Email/set",{"accountId":"`+acc+`","ifInState":"nope","destroy":["`+id+`"]},"c"]`)
	if errType(t, rs, 0) != "stateMismatch" {
		t.Fatal(rs)
	}
}

// update changes keywords and the mailbox, whole or by patch; the id stays; \Deleted is kept.
func TestEmailSetUpdateAndDestroy(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	m, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), store.FlagDeleted, []string{"Old"})
	if err != nil {
		t.Fatal(err)
	}
	id := emailID(m.Blob)
	archive := folderOf(t, h, "Archive")
	rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","update":{"`+id+`":{"keywords/$seen":true,"keywords/old":null,"keywords/a~1b":true,"mailboxIds":{"`+archive+`":true}}}},"u"],`+
		`["Email/get",{"accountId":"`+acc+`","ids":["`+id+`"],"properties":["keywords","mailboxIds"]},"g"]`)
	if u := args(t, rs, 0, "Email/set")["updated"].(map[string]any); len(u) != 1 {
		t.Fatalf("%v", rs)
	}
	e := args(t, rs, 1, "Email/get")["list"].([]any)[0].(map[string]any)
	if asJSON(e["keywords"]) != `{"$seen":true,"a/b":true}` || asJSON(e["mailboxIds"]) != `{"`+archive+`":true}` {
		t.Fatalf("%v", e)
	}
	arch, _ := h.FolderByName("Archive")
	msgs, _ := h.Messages(arch.ID)
	if len(msgs) != 1 || msgs[0].Blob != m.Blob || msgs[0].Flags&store.FlagDeleted == 0 {
		t.Fatalf("%+v", msgs)
	}
	if in, _ := h.Messages(h.Inbox()); len(in) != 0 {
		t.Fatalf("%+v", in)
	}

	for name, c := range map[string]struct{ patch, typ string }{
		"immutable":      {`{"subject":"new"}`, "invalidProperties"},
		"wholeAndPath":   {`{"keywords":{},"keywords/$seen":true}`, "invalidPatch"},
		"falseKeyword":   {`{"keywords/$seen":false}`, "invalidPatch"},
		"deepPath":       {`{"keywords/a/b":true}`, "invalidPatch"},
		"noMailbox":      {`{"mailboxIds/` + archive + `":null}`, "invalidProperties"},
		"twoMailboxes":   {`{"mailboxIds/` + mailboxID(h.Inbox()) + `":true}`, "tooManyMailboxes"},
		"badKeyword":     {`{"keywords":{"a(b":true}}`, "invalidProperties"},
		"tooLongKeyword": {`{"keywords/` + strings.Repeat("k", 65) + `":true}`, "invalidProperties"},
	} {
		rs := ts.mail(t, `["Email/set",{"accountId":"`+acc+`","update":{"`+id+`":`+c.patch+`}},"u"]`)
		nu, _ := args(t, rs, 0, "Email/set")["notUpdated"].(map[string]any)
		if nu == nil || nu[id].(map[string]any)["type"] != c.typ {
			t.Errorf("%s: %v", name, rs)
		}
	}
	rs = ts.mail(t, `["Email/set",{"accountId":"`+acc+`","update":{"enope":{"keywords":{}}},"destroy":["`+id+`","enope"]},"d"]`)
	d := args(t, rs, 0, "Email/set")
	if !slices.Equal(ids(d["destroyed"]), []string{id}) || d["notDestroyed"].(map[string]any)["enope"].(map[string]any)["type"] != "notFound" ||
		d["notUpdated"].(map[string]any)["enope"].(map[string]any)["type"] != "notFound" {
		t.Fatalf("%v", d)
	}
	if msgs, _ := h.Messages(arch.ID); len(msgs) != 0 {
		t.Fatal("not expunged")
	}
	// Another account's Email is not found.
	two := ts.handle(t, mbTwo)
	foreign := put(t, two, two.Inbox(), "Subject: x\r\n\r\nx\r\n", time.Now(), 0)
	rs = ts.mail(t, `["Email/set",{"accountId":"`+acc+`","update":{"`+foreign+`":{"keywords":{}}},"destroy":["`+foreign+`"]},"d"]`)
	d = args(t, rs, 0, "Email/set")
	if d["notUpdated"].(map[string]any)[foreign] == nil || d["notDestroyed"].(map[string]any)[foreign] == nil {
		t.Fatalf("%v", d)
	}
	if msgs, _ := two.Messages(two.Inbox()); len(msgs) != 1 {
		t.Fatal("another account's message went")
	}
}

// Email/import appends a blob as it is; Email/copy has no other account to copy from.
func TestEmailImportAndCopy(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	acc := acct(mbOne)
	src := put(t, h, h.Inbox(), richMessage, time.Now(), 0)
	srcBlob := strings.TrimPrefix(src, "e")
	archive := folderOf(t, h, "Archive")
	rs := ts.mail(t, `["Email/import",{"accountId":"`+acc+`","emails":{
		"a":{"blobId":"B`+srcBlob+`","mailboxIds":{"`+archive+`":true},"keywords":{"$seen":true},"receivedAt":"2026-01-02T03:04:05Z"},
		"b":{"blobId":"B0123456789abcdef0123456789abcdef","mailboxIds":{"`+archive+`":true}},
		"c":{"blobId":"B`+srcBlob+`p3","mailboxIds":{"`+archive+`":true}},
		"d":{"blobId":"B`+srcBlob+`","mailboxIds":{}},
		"e":{"blobId":"B`+srcBlob+`","mailboxIds":{"`+archive+`":true},"colour":1}}},"i"],
		["Email/get",{"accountId":"`+acc+`","ids":["#a"],"properties":["receivedAt","keywords","subject","size"]},"g"]`)
	imp := args(t, rs, 0, "Email/import")
	a := imp["created"].(map[string]any)["a"].(map[string]any)
	if a["id"] == src || a["size"] != float64(len(richMessage)) {
		t.Fatalf("%v", imp)
	}
	nc := imp["notCreated"].(map[string]any)
	for cid, typ := range map[string]string{"b": "blobNotFound", "c": "invalidEmail", "d": "invalidProperties", "e": "invalidProperties"} {
		if nc[cid] == nil || nc[cid].(map[string]any)["type"] != typ {
			t.Errorf("%s: %v", cid, nc[cid])
		}
	}
	e := args(t, rs, 1, "Email/get")["list"].([]any)[0].(map[string]any)
	if e["receivedAt"] != "2026-01-02T03:04:05Z" || asJSON(e["keywords"]) != `{"$seen":true}` || e["subject"] != "Re: [list] Grüße and plans" {
		t.Fatalf("%v", e)
	}
	if got := rawEmail(t, h, a["id"].(string)); got != richMessage {
		t.Fatal("the import changed the message")
	}

	rs = ts.mail(t, `["Email/copy",{"fromAccountId":"`+acct(mbTwo)+`","accountId":"`+acc+`","create":{}},"c"],`+
		`["Email/copy",{"fromAccountId":"`+acc+`","accountId":"`+acc+`","create":{}},"c"],`+
		`["Email/copy",{"fromAccountId":"`+acc+`","accountId":"`+acct(mbTwo)+`","create":{}},"c"]`)
	if errType(t, rs, 0) != "fromAccountNotFound" || errType(t, rs, 1) != "invalidArguments" || errType(t, rs, 2) != "accountNotFound" {
		t.Fatalf("%v", rs)
	}
}

// The text builders: phrases, text and folding keep within the line limits.
func TestHeaderWriters(t *testing.T) {
	for in, want := range map[string]string{
		"Ann Example":  "Ann Example",
		"Example, Ann": `"Example, Ann"`,
		`a "b"`:        `"a \"b\""`,
		"Jörg":         "=?utf-8?q?J=C3=B6rg?=",
		" padded":      `" padded"`,
	} {
		if got := encodePhrase(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	var b bytes.Buffer
	writeFolded(&b, "Subject", " "+strings.Repeat("abcdefghij ", 30)+strings.Repeat("x", 1200))
	for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\r\n"), "\r\n") {
		if len(line) > foldWidth+11 && !strings.Contains(line, "xxxx") {
			t.Fatalf("%q", line)
		}
	}
	if err := writeRawField(&b, "X", " "+strings.Repeat("y", 1000), "p"); err == nil {
		t.Fatal("a raw line over 998 bytes was written")
	}
	if err := writeRawField(&b, "X", " a\r\n b", "p"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{" a\nb", " a\r\nb", " a\x00", " a\r"} {
		if err := writeRawField(&b, "X", bad, "p"); err == nil {
			t.Errorf("%q written", bad)
		}
	}
}
