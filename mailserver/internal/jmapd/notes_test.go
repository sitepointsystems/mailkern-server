// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// appleNote is a note as the Notes app writes it over IMAP (the same capture imapd's notes test appends).
const appleNote = "Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
	"From: one@example.com\r\n" +
	"X-Uniform-Type-Identifier: com.apple.mail-note\r\n" +
	"Content-Type: text/html;\r\n\tcharset=utf-8\r\n" +
	"Content-Transfer-Encoding: 7bit\r\n" +
	"Mime-Version: 1.0 (Mac OS X Notes 4.11 \\(2817.100.1\\))\r\n" +
	"X-Universally-Unique-Identifier: 5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01\r\n" +
	"X-Mail-Created-Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
	"Subject: Shopping\r\n" +
	"Message-Id: <5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01@example.com>\r\n" +
	"\r\n" +
	"<html><head></head><body><div>Shopping</div><div>Milk</div></body></html>\r\n"

const appleUID = "5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01"

// notes posts method calls with the core, mail and notes capabilities as one@; ACCT becomes the account id.
func (ts *testServer) notes(t *testing.T, calls string) [][]any {
	t.Helper()
	calls = strings.ReplaceAll(calls, "ACCT", acct(mbOne))
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","`+CapNotes+`"],"methodCalls":[`+calls+`]}`, userOne, passOne, nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	return responses(t, r.json(t))
}

// notesFolderOf makes (or finds) a Notes folder.
func notesFolderOf(t *testing.T, h *store.Handle, name string) string {
	t.Helper()
	if fi, ok := h.FolderByName(name); ok {
		return fi.ID
	}
	fi, err := h.CreateFolder(name)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ID
}

func noteGetAll(t *testing.T, ts *testServer) (map[string]any, []map[string]any) {
	t.Helper()
	a := args(t, ts.notes(t, `["Note/get",{"accountId":"ACCT"},"g"]`), 0, "Note/get")
	var out []map[string]any
	for _, o := range a["list"].([]any) {
		out = append(out, o.(map[string]any))
	}
	return a, out
}

func messageBytes(t *testing.T, h *store.Handle, folder string) []string {
	t.Helper()
	msgs, err := h.Messages(folder)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		rc, err := h.OpenMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		out = append(out, string(b))
	}
	return out
}

// schema checks a response's arguments: exactly these keys, each of its JSON kind.
func schema(t *testing.T, name string, got map[string]any, want map[string]string) {
	t.Helper()
	for k, kind := range want {
		v, ok := got[k]
		if !ok {
			t.Fatalf("%s: no %s in %v", name, k, got)
		}
		okKind := false
		for _, kd := range strings.Split(kind, "|") {
			switch kd {
			case "string":
				_, okKind = v.(string)
			case "bool":
				_, okKind = v.(bool)
			case "number":
				_, okKind = v.(float64)
			case "array":
				_, okKind = v.([]any)
			case "object":
				_, okKind = v.(map[string]any)
			case "null":
				okKind = v == nil
			}
			if okKind {
				break
			}
		}
		if !okKind {
			t.Fatalf("%s: %s is %T (%v), want %s", name, k, v, v, kind)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Fatalf("%s: unexpected %s", name, k)
		}
	}
}

var noteSchema = map[string]string{
	"id": "string", "uid": "string|null", "mailboxId": "string", "title": "string", "html": "string", "text": "string",
	"categories": "array", "isTruncated": "bool", "created": "string", "updated": "string", "size": "number", "emailId": "string",
	"blobId": "string", "attachments": "array",
}

// The session offers the notes capability, for the account too, with its limits.
func TestNotesSession(t *testing.T) {
	ts := newTestServer(t, nil)
	v := ts.call(t, http.MethodGet, "/jmap/session", "", userOne, passOne, nil).json(t)
	if _, ok := v["capabilities"].(map[string]any)[CapNotes]; !ok {
		t.Fatalf("%v", v["capabilities"])
	}
	acc := v["accounts"].(map[string]any)[acct(mbOne)].(map[string]any)
	nc := acc["accountCapabilities"].(map[string]any)[CapNotes].(map[string]any)
	if nc["notesFolder"] != "Notes" || nc["maxSizeNoteHtml"] != float64(applenote.MaxHTML) || nc["mayCreateAttachments"] != false {
		t.Fatalf("%v", nc)
	}
	if v["primaryAccounts"].(map[string]any)[CapNotes] != acct(mbOne) {
		t.Fatalf("%v", v["primaryAccounts"])
	}
	// The methods need the capability in using.
	rs := ts.mail(t, `["Note/get",{"accountId":"`+acct(mbOne)+`"},"g"]`)
	if errType(t, rs, 0) != "unknownMethod" {
		t.Fatalf("%v", rs)
	}
}

// A note the Notes app wrote over IMAP is a Note, and still a plain Email in the Notes mailbox. Messages that are
// not notes, or notes outside the Notes folders, are not Notes. Every Note/get answer has the schema.
func TestNoteFromIMAP(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	notes := notesFolderOf(t, h, "Notes")
	work := notesFolderOf(t, h, "Notes/Work")
	eid := put(t, h, notes, appleNote, time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC), store.FlagSeen)
	put(t, h, notes, simple("a@example.com", "b@example.com", "not a note", "Wed, 9 Dec 2026 12:00:00 +0100", "x"), time.Now(), 0)
	put(t, h, h.Inbox(), strings.Replace(appleNote, appleUID, "OTHER", -1), time.Now(), 0)
	second := strings.NewReplacer(appleUID, "B-2", "Subject: Shopping", "Subject: =?utf-8?q?K=C3=A4se?=", "<div>Milk</div>", "<div>Gouda</div>").Replace(appleNote)
	put(t, h, work, second, time.Now(), 0)

	a, list := noteGetAll(t, ts)
	schema(t, "Note/get", a, map[string]string{"accountId": "string", "state": "string", "list": "array", "notFound": "array"})
	if len(list) != 2 {
		t.Fatalf("%v", list)
	}
	byUID := map[string]map[string]any{}
	for _, n := range list {
		schema(t, "Note", n, noteSchema)
		byUID[n["uid"].(string)] = n
	}
	n := byUID[appleUID]
	want := map[string]any{
		"id": applenote.NoteID("uid:" + appleUID), "mailboxId": mailboxID(notes), "title": "Shopping",
		"html": "<html><head></head><body><div>Shopping</div><div>Milk</div></body></html>", "text": "Shopping\nMilk",
		"created": "2026-12-09T11:00:00Z", "updated": "2026-12-09T11:00:00Z", "emailId": eid, "isTruncated": false,
	}
	for k, v := range want {
		if n[k] != v {
			t.Errorf("%s = %v, want %v", k, n[k], v)
		}
	}
	if w := byUID["B-2"]; w["title"] != "Käse" || w["mailboxId"] != mailboxID(work) || w["text"] != "Shopping\nGouda" {
		t.Fatalf("%v", w)
	}
	// The same message as an Email.
	e := emailGetOne(t, ts, eid, `,"properties":["subject","mailboxIds"]`)
	if e["subject"] != "Shopping" || asJSON(e["mailboxIds"]) != `{"`+mailboxID(notes)+`":true}` {
		t.Fatalf("%v", e)
	}
	// ids and properties.
	rs := ts.notes(t, `["Note/get",{"accountId":"ACCT","ids":["`+n["id"].(string)+`","nope"],"properties":["title"]},"g"]`)
	g := args(t, rs, 0, "Note/get")
	if asJSON(g["list"]) != `[{"id":"`+n["id"].(string)+`","title":"Shopping"}]` || asJSON(g["notFound"]) != `["nope"]` {
		t.Fatalf("%v", g)
	}
	if rs := ts.notes(t, `["Note/get",{"accountId":"ACCT","properties":["nope"]},"g"]`); errType(t, rs, 0) != "invalidArguments" {
		t.Fatalf("%v", rs)
	}
	if rs := ts.notes(t, `["Note/get",{"accountId":"`+acct(mbTwo)+`"},"g"]`); errType(t, rs, 0) != "accountNotFound" {
		t.Fatalf("%v", rs)
	}
}

// A note made through JMAP is the message the Notes app writes, byte for byte, in "Notes" (made when missing);
// read back it says what was written. The IMAP side of the round trip is imapd's TestNotesWrittenByJMAP, which
// serves these bytes.
func TestNoteCreate(t *testing.T) {
	ts := newTestServer(t, nil)
	now := time.Date(2026, 12, 10, 8, 30, 15, 0, time.UTC)
	ts.now = func() time.Time { return now }
	h := ts.handle(t, mbOne)
	if _, ok := h.FolderByName("Notes"); ok {
		t.Fatal("Notes there already")
	}
	rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"a":{"uid":"AB-1","text":"Groceries\n\nEggs & ham"}}},"s"],
		["Note/get",{"accountId":"ACCT","ids":["#a"]},"g"]`)
	s := args(t, rs, 0, "Note/set")
	schema(t, "Note/set", s, map[string]string{"accountId": "string", "oldState": "string", "newState": "string", "created": "object|null", "updated": "object|null",
		"destroyed": "array", "notCreated": "object|null", "notUpdated": "object|null", "notDestroyed": "object|null"})
	c := s["created"].(map[string]any)["a"].(map[string]any)
	fi, ok := h.FolderByName("Notes")
	if !ok || c["id"] != applenote.NoteID("uid:AB-1") || c["title"] != "Groceries" || c["mailboxId"] != mailboxID(fi.ID) || c["created"] != "2026-12-10T08:30:15Z" {
		t.Fatalf("%v", c)
	}
	if _, given := c["uid"]; given {
		t.Fatal("uid was given, so it is not in created")
	}
	want, err := applenote.Build(applenote.Note{UID: "AB-1", Title: "Groceries", HTML: applenote.FromText("Groceries\n\nEggs & ham"), Created: now, Updated: now, From: userOne, Domain: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got := messageBytes(t, h, fi.ID); len(got) != 1 || got[0] != string(want) {
		t.Fatalf("%q\n%q", got, want)
	}
	n := args(t, rs, 1, "Note/get")["list"].([]any)[0].(map[string]any)
	if n["text"] != "Groceries\n\nEggs & ham" || n["uid"] != "AB-1" || n["emailId"] != c["emailId"] || n["size"] != c["size"] {
		t.Fatalf("%v", n)
	}
	// A server uid is an upper-case UUID; a fragment of HTML becomes a document.
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"b":{"title":"T","html":"<div>x</div>"}}},"s"],["Note/get",{"accountId":"ACCT","ids":["#b"],"properties":["uid","html","title"]},"g"]`)
	b := args(t, rs, 0, "Note/set")["created"].(map[string]any)["b"].(map[string]any)
	if u, _ := b["uid"].(string); len(u) != 36 || u != strings.ToUpper(u) {
		t.Fatalf("%v", b)
	}
	if g := args(t, rs, 1, "Note/get")["list"].([]any)[0].(map[string]any); g["html"] != "<html><head></head><body><div>x</div></body></html>" || g["title"] != "T" {
		t.Fatalf("%v", g)
	}
}

// What a create or an update may not do.
func TestNoteSetRefusals(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	other := notesFolderOf(t, h, "Archive")
	big := strings.Repeat("a", applenote.MaxHTML+1)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"x":{"uid":"U1","text":"x"}}},"s"]`)
	rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{
		"dup":{"uid":"U1"},
		"both":{"html":"x","text":"y"},
		"server":{"size":3},
		"unknown":{"colour":"red"},
		"outside":{"mailboxId":"`+mailboxID(other)+`"},
		"big":{"html":"`+big+`"},
		"title":{"title":"`+strings.Repeat("t", applenote.MaxTitle+1)+`"},
		"line":{"title":"a\r\nb"},
		"baduid":{"uid":"a b"},
		"bad id!":{}
	}},"s"]`)
	nc := args(t, rs, 0, "Note/set")["notCreated"].(map[string]any)
	want := map[string]string{"dup": "alreadyExists", "both": "invalidProperties", "server": "invalidProperties", "unknown": "invalidProperties",
		"outside": "invalidProperties", "big": "tooLarge", "title": "invalidProperties", "line": "invalidProperties", "baduid": "invalidProperties", "bad id!": "invalidProperties"}
	for k, typ := range want {
		se, _ := nc[k].(map[string]any)
		if se == nil || se["type"] != typ {
			t.Errorf("%s: %v", k, nc[k])
		}
	}
	if nc["dup"].(map[string]any)["existingId"] != applenote.NoteID("uid:U1") {
		t.Fatalf("%v", nc["dup"])
	}
	if msgs := messageBytes(t, h, notesFolderOf(t, h, "Notes")); len(msgs) != 1 {
		t.Fatalf("%d notes", len(msgs))
	}
	id := applenote.NoteID("uid:U1")
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"uid":"U2"},"nope":{"title":"x"}}},"s"],
		["Note/set",{"accountId":"ACCT","ifInState":"nope","destroy":["`+id+`"]},"s2"],
		["Note/set",{"accountId":"ACCT","destroy":["nope"]},"s3"]`)
	s := args(t, rs, 0, "Note/set")
	nu := s["notUpdated"].(map[string]any)
	if nu[id].(map[string]any)["type"] != "invalidProperties" || nu["nope"].(map[string]any)["type"] != "notFound" {
		t.Fatalf("%v", nu)
	}
	if errType(t, rs, 1) != "stateMismatch" {
		t.Fatalf("%v", rs)
	}
	if args(t, rs, 2, "Note/set")["notDestroyed"].(map[string]any)["nope"].(map[string]any)["type"] != "notFound" {
		t.Fatalf("%v", rs)
	}
}

// Categories (work item #781) are the note message's Keywords field: given on create, changed alone by an update
// (a new version), kept by an edit of the text, read from a note another client wrote, and refused past the limits.
func TestNoteCategories(t *testing.T) {
	ts := newTestServer(t, nil)
	clock := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return clock }
	h := ts.handle(t, mbOne)
	rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"a":{"uid":"CAT-1","text":"Plan","categories":["Work"," Käse ","Work",""]},"b":{"uid":"CAT-2","text":"x"}}},"s"],
		["Note/get",{"accountId":"ACCT","ids":["#a","#b"],"properties":["categories"]},"g"]`)
	cr := args(t, rs, 0, "Note/set")["created"].(map[string]any)
	if _, given := cr["a"].(map[string]any)["categories"]; given || asJSON(cr["b"].(map[string]any)["categories"]) != `[]` {
		t.Fatalf("%v", cr)
	}
	list := args(t, rs, 1, "Note/get")["list"].([]any)
	if asJSON(list[0].(map[string]any)["categories"]) != `["Work","Käse"]` || asJSON(list[1].(map[string]any)["categories"]) != `[]` {
		t.Fatalf("%v", list)
	}
	notes := notesFolderOf(t, h, "Notes")
	if got := messageBytes(t, h, notes); !strings.Contains(got[0]+got[1], "\r\nKeywords: Work, =?utf-8?b?S8Okc2U=?=\r\n") {
		t.Fatalf("%q", got)
	}
	id := applenote.NoteID("uid:CAT-1")
	_, before := noteGetAll(t, ts)
	// The same categories again: nothing is written.
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"categories":["Work","Käse"]}}},"s"]`)
	if s := args(t, rs, 0, "Note/set"); s["oldState"] != s["newState"] {
		t.Fatalf("%v", s)
	}
	// Categories alone: a new version; then a text edit keeps them.
	clock = clock.Add(time.Minute)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"categories":["Home"]}}},"s"]`)
	clock = clock.Add(time.Minute)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"text":"Plan B"}}},"s"]`)
	rs = ts.notes(t, `["Note/get",{"accountId":"ACCT","ids":["`+id+`"],"properties":["categories","text","emailId"]},"g"]`)
	g := args(t, rs, 0, "Note/get")["list"].([]any)[0].(map[string]any)
	if asJSON(g["categories"]) != `["Home"]` || g["text"] != "Plan B" || g["emailId"] == before[0]["emailId"] {
		t.Fatalf("%v", g)
	}
	// A note another client wrote with a folded, quoted Keywords field.
	other := strings.Replace(appleNote, "Subject: Shopping\r\n", "Subject: Shopping\r\nKeywords: \"a, b\",\r\n plain\r\n", 1)
	put(t, h, notes, other, time.Now(), 0)
	rs = ts.notes(t, `["Note/get",{"accountId":"ACCT","ids":["`+applenote.NoteID("uid:"+appleUID)+`"],"properties":["categories"]},"g"]`)
	if g := args(t, rs, 0, "Note/get")["list"].([]any)[0].(map[string]any); asJSON(g["categories"]) != `["a, b","plain"]` {
		t.Fatalf("%v", g)
	}
	// Refusals.
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"x":{"categories":"Work"},"y":{"categories":["`+strings.Repeat("c", applenote.MaxCategory+1)+`"]},"z":{"categories":["a\tb"]}}},"s"]`)
	nc := args(t, rs, 0, "Note/set")["notCreated"].(map[string]any)
	for _, k := range []string{"x", "y", "z"} {
		if se, _ := nc[k].(map[string]any); se == nil || se["type"] != "invalidProperties" || asJSON(se["properties"]) != `["categories"]` {
			t.Errorf("%s: %v", k, nc[k])
		}
	}
}

// An edit keeps the note's id, uid and creation time, writes a new message and expunges the old; the title follows
// the first line while it did. A move keeps the message. A destroy removes every version.
func TestNoteUpdateMoveDestroy(t *testing.T) {
	ts := newTestServer(t, nil)
	clock := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return clock }
	h := ts.handle(t, mbOne)
	notes := notesFolderOf(t, h, "Notes")
	work := notesFolderOf(t, h, "Notes/Work")
	put(t, h, notes, appleNote, time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC), store.FlagSeen|store.FlagFlagged)
	id := applenote.NoteID("uid:" + appleUID)
	_, before := noteGetAll(t, ts)

	rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"text":"Errands\nPost"}}},"s"],["Note/get",{"accountId":"ACCT"},"g"]`)
	u := args(t, rs, 0, "Note/set")["updated"].(map[string]any)[id].(map[string]any)
	if u["title"] != "Errands" || u["updated"] != "2026-12-10T09:00:00Z" || u["emailId"] == before[0]["emailId"] {
		t.Fatalf("%v", u)
	}
	list := args(t, rs, 1, "Note/get")["list"].([]any)
	n := list[0].(map[string]any)
	if len(list) != 1 || n["id"] != id || n["uid"] != appleUID || n["created"] != "2026-12-09T11:00:00Z" || n["text"] != "Errands\nPost" || n["emailId"] != u["emailId"] {
		t.Fatalf("%v", list)
	}
	msgs, _ := h.Messages(notes)
	if len(msgs) != 1 || msgs[0].Flags != store.FlagSeen|store.FlagFlagged {
		t.Fatalf("%+v", msgs)
	}
	// A title given stays; the text alone then leaves it.
	ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"title":"Mine"}}},"s"]`)
	clock = clock.Add(time.Minute)
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"html":"<div>Other</div>"}}},"s"],["Note/get",{"accountId":"ACCT","properties":["title","text"]},"g"]`)
	if g := args(t, rs, 1, "Note/get")["list"].([]any)[0].(map[string]any); g["title"] != "Mine" || g["text"] != "Other" {
		t.Fatalf("%v", g)
	}
	// A move.
	_, cur := noteGetAll(t, ts)
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"mailboxId":"`+mailboxID(work)+`"}}},"s"],["Note/get",{"accountId":"ACCT"},"g"]`)
	if args(t, rs, 0, "Note/set")["updated"].(map[string]any)[id] != nil {
		t.Fatalf("%v", rs)
	}
	n = args(t, rs, 1, "Note/get")["list"].([]any)[0].(map[string]any)
	if n["mailboxId"] != mailboxID(work) || n["emailId"] != cur[0]["emailId"] {
		t.Fatalf("%v", n)
	}
	// The Notes app's own edit: a newer version appended, the old one not yet expunged. The newer counts; a
	// destroy takes both.
	newer := strings.NewReplacer("Date: Wed, 9 Dec 2026 12:00:00", "Date: Fri, 11 Dec 2026 12:00:00", "Subject: Shopping", "Subject: Newer").Replace(appleNote)
	put(t, h, notes, newer, time.Now(), 0)
	_, list2 := noteGetAll(t, ts)
	if len(list2) != 1 || list2[0]["title"] != "Newer" || list2[0]["mailboxId"] != mailboxID(notes) {
		t.Fatalf("%v", list2)
	}
	rs = ts.notes(t, `["Note/set",{"accountId":"ACCT","destroy":["`+id+`"]},"s"]`)
	if asJSON(args(t, rs, 0, "Note/set")["destroyed"]) != `["`+id+`"]` {
		t.Fatalf("%v", rs)
	}
	for _, f := range []string{notes, work} {
		if m, _ := h.Messages(f); len(m) != 0 {
			t.Fatalf("%d left in %s", len(m), f)
		}
	}
}

// A note with an attachment is read with it, and can be moved or destroyed but not edited.
func TestNoteWithAttachment(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	notes := notesFolderOf(t, h, "Notes")
	msg := "X-Uniform-Type-Identifier: com.apple.mail-note\r\nX-Universally-Unique-Identifier: ATT-1\r\nSubject: Plan\r\n" +
		"Date: Wed, 9 Dec 2026 12:00:00 +0100\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<div>Plan</div>\r\n" +
		"--b\r\nContent-Type: application/pdf; name=plan.pdf\r\nContent-Disposition: attachment; filename=plan.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nJVBERi0xLjQK\r\n--b--\r\n"
	put(t, h, notes, msg, time.Now(), 0)
	_, list := noteGetAll(t, ts)
	atts := list[0]["attachments"].([]any)
	if len(atts) != 1 || list[0]["text"] != "Plan" {
		t.Fatalf("%v", list)
	}
	att := atts[0].(map[string]any)
	if att["name"] != "plan.pdf" || att["type"] != "application/pdf" || !strings.HasPrefix(att["blobId"].(string), "B") {
		t.Fatalf("%v", att)
	}
	r := ts.call(t, http.MethodGet, "/jmap/download/"+acct(mbOne)+"/"+att["blobId"].(string)+"/plan.pdf", "", userOne, passOne, nil)
	if r.status != 200 || string(r.body) != "%PDF-1.4\n" {
		t.Fatalf("%d %q", r.status, r.body)
	}
	id := applenote.NoteID("uid:ATT-1")
	rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+id+`":{"text":"x"}}},"s"]`)
	if se := args(t, rs, 0, "Note/set")["notUpdated"].(map[string]any)[id].(map[string]any); se["type"] != "forbidden" {
		t.Fatalf("%v", se)
	}
}

// Note/changes tells what changed since a state, page by page with states of their own; a state the server does
// not know is cannotCalculateChanges. Changes of other mail leave the state as it is.
func TestNoteChanges(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	g, _ := noteGetAll(t, ts)
	s0 := g["state"].(string)
	rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"a":{"uid":"A","text":"a"},"b":{"uid":"B","text":"b"},"c":{"uid":"C","text":"c"}}},"s"]`)
	s1 := args(t, rs, 0, "Note/set")["newState"].(string)
	appendMsg(t, h, h.Inbox(), 0)
	if g, _ := noteGetAll(t, ts); g["state"] != s1 {
		t.Fatal("other mail changed the notes state")
	}
	A, B, C := applenote.NoteID("uid:A"), applenote.NoteID("uid:B"), applenote.NoteID("uid:C")
	ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+A+`":{"text":"a2"}},"destroy":["`+B+`"]},"s"]`)

	rs = ts.notes(t, `["Note/changes",{"accountId":"ACCT","sinceState":"`+s0+`"},"c"]`)
	c := args(t, rs, 0, "Note/changes")
	schema(t, "Note/changes", c, map[string]string{"accountId": "string", "oldState": "string", "newState": "string", "hasMoreChanges": "bool", "created": "array", "updated": "array", "destroyed": "array"})
	created := ids(c["created"])
	sort.Strings(created)
	want := []string{A, C}
	sort.Strings(want)
	if !slices.Equal(created, want) || len(ids(c["updated"])) != 0 || len(ids(c["destroyed"])) != 0 || c["hasMoreChanges"] != false {
		t.Fatalf("%v", c)
	}
	rs = ts.notes(t, `["Note/changes",{"accountId":"ACCT","sinceState":"`+s1+`"},"c"]`)
	c = args(t, rs, 0, "Note/changes")
	if asJSON(c["updated"]) != `["`+A+`"]` || asJSON(c["destroyed"]) != `["`+B+`"]` || len(ids(c["created"])) != 0 {
		t.Fatalf("%v", c)
	}
	// Paged: one at a time, every page a state of its own, ending at the current one.
	state, seen := s1, []string{}
	for i := 0; ; i++ {
		rs = ts.notes(t, `["Note/changes",{"accountId":"ACCT","sinceState":"`+state+`","maxChanges":1},"c"]`)
		c = args(t, rs, 0, "Note/changes")
		seen = append(append(seen, ids(c["updated"])...), ids(c["destroyed"])...)
		state = c["newState"].(string)
		if c["hasMoreChanges"] == false {
			break
		}
		if i > 3 {
			t.Fatal("no end")
		}
	}
	sort.Strings(seen)
	want = []string{A, B}
	sort.Strings(want)
	if g, _ := noteGetAll(t, ts); state != g["state"] || !slices.Equal(seen, want) {
		t.Fatalf("%v %v", state, seen)
	}
	for _, bad := range []string{"nope", ""} {
		if rs := ts.notes(t, `["Note/changes",{"accountId":"ACCT","sinceState":"`+bad+`"},"c"]`); errType(t, rs, 0) != "cannotCalculateChanges" {
			t.Fatalf("%v", rs)
		}
	}
	if rs := ts.notes(t, `["Note/changes",{"accountId":"ACCT","sinceState":"`+s1+`","maxChanges":0},"c"]`); errType(t, rs, 0) != "invalidArguments" {
		t.Fatalf("%v", rs)
	}
}

// Note/query filters, sorts and pages; Note/queryChanges tells the changes of a query since its state.
func TestNoteQuery(t *testing.T) {
	ts := newTestServer(t, nil)
	var mu sync.Mutex
	clock := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(hour int) {
		mu.Lock()
		clock = time.Date(2026, 12, 1, hour, 0, 0, 0, time.UTC)
		mu.Unlock()
	}
	ts.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	h := ts.handle(t, mbOne)
	work := notesFolderOf(t, h, "Notes/Work")
	at(10)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"a":{"uid":"A","text":"Apples\nred and green"}}},"s"]`)
	at(11)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"b":{"uid":"B","text":"Bananas\nyellow","mailboxId":"`+mailboxID(work)+`"}}},"s"]`)
	at(12)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","create":{"c":{"uid":"C","text":"Cherries\nred"}}},"s"]`)
	A, B, C := applenote.NoteID("uid:A"), applenote.NoteID("uid:B"), applenote.NoteID("uid:C")
	q := func(argsJSON string) map[string]any {
		t.Helper()
		return args(t, ts.notes(t, `["Note/query",{"accountId":"ACCT"`+argsJSON+`},"q"]`), 0, "Note/query")
	}
	r := q(`,"calculateTotal":true`)
	schema(t, "Note/query", r, map[string]string{"accountId": "string", "queryState": "string", "canCalculateChanges": "bool", "position": "number", "ids": "array", "total": "number", "limit": "number"})
	if asJSON(r["ids"]) != asJSON([]string{C, B, A}) || r["total"] != float64(3) {
		t.Fatalf("latest first: %v", r)
	}
	for f, want := range map[string][]string{
		`{"text":"RED"}`: {C, A},
		`{"title":"an"}`: {B},
		`{"inMailbox":"` + mailboxID(work) + `"}`:                            {B},
		`{"after":"2026-12-01T11:00:00Z"}`:                                   {C, B},
		`{"before":"2026-12-01T11:00:00Z"}`:                                  {A},
		`{"operator":"NOT","conditions":[{"text":"red"}]}`:                   {B},
		`{"operator":"OR","conditions":[{"title":"apples"},{"title":"ch"}]}`: {C, A},
	} {
		if r := q(`,"filter":` + f); asJSON(r["ids"]) != asJSON(want) {
			t.Errorf("%s: %v", f, r["ids"])
		}
	}
	if r := q(`,"sort":[{"property":"title"}],"position":1,"limit":1`); asJSON(r["ids"]) != asJSON([]string{B}) || r["position"] != float64(1) {
		t.Fatalf("%v", r)
	}
	if r := q(`,"sort":[{"property":"title","isAscending":false}],"anchor":"` + B + `","anchorOffset":1`); asJSON(r["ids"]) != asJSON([]string{A}) {
		t.Fatalf("%v", r)
	}
	for a, typ := range map[string]string{
		`,"filter":{"colour":"x"}`:                                     "unsupportedFilter",
		`,"sort":[{"property":"size"}]`:                                "unsupportedSort",
		`,"sort":[{"property":"title","collation":"i;ascii-casemap"}]`: "unsupportedSort",
		`,"anchor":"nope"`:                                             "anchorNotFound",
		`,"limit":-1`:                                                  "invalidArguments",
	} {
		if rs := ts.notes(t, `["Note/query",{"accountId":"ACCT"`+a+`},"q"]`); errType(t, rs, 0) != typ {
			t.Errorf("%s: %v", a, rs)
		}
	}

	// queryChanges: A changes (and leaves the red filter), a new red note comes, B goes.
	red := q(`,"filter":{"text":"red"}`)
	at(13)
	ts.notes(t, `["Note/set",{"accountId":"ACCT","update":{"`+A+`":{"text":"Apples\ngreen only"}},"destroy":["`+B+`"],"create":{"d":{"uid":"D","text":"Dates\nred"}}},"s"]`)
	D := applenote.NoteID("uid:D")
	rs := ts.notes(t, `["Note/queryChanges",{"accountId":"ACCT","filter":{"text":"red"},"sinceQueryState":"`+red["queryState"].(string)+`","calculateTotal":true},"qc"]`)
	qc := args(t, rs, 0, "Note/queryChanges")
	schema(t, "Note/queryChanges", qc, map[string]string{"accountId": "string", "oldQueryState": "string", "newQueryState": "string", "removed": "array", "added": "array", "total": "number"})
	removed := ids(qc["removed"])
	sort.Strings(removed)
	wantRemoved := []string{A, B}
	sort.Strings(wantRemoved)
	if !slices.Equal(removed, wantRemoved) || asJSON(qc["added"]) != `[{"id":"`+D+`","index":0}]` || qc["total"] != float64(2) {
		t.Fatalf("%v", qc)
	}
	// Applied to the old result, the changes give the new one.
	old := slices.DeleteFunc(ids(red["ids"]), func(id string) bool { return slices.Contains(removed, id) })
	for _, a := range qc["added"].([]any) {
		m := a.(map[string]any)
		i := int(m["index"].(float64))
		old = slices.Insert(old, i, m["id"].(string))
	}
	if now := q(`,"filter":{"text":"red"}`); asJSON(old) != asJSON(now["ids"]) || now["queryState"] != qc["newQueryState"] {
		t.Fatalf("%v != %v", old, now["ids"])
	}
	rs = ts.notes(t, `["Note/queryChanges",{"accountId":"ACCT","sinceQueryState":"`+red["queryState"].(string)+`","maxChanges":1},"qc"],
		["Note/queryChanges",{"accountId":"ACCT","sinceQueryState":"nope"},"qc2"]`)
	if errType(t, rs, 0) != "tooManyChanges" || errType(t, rs, 1) != "cannotCalculateChanges" {
		t.Fatalf("%v", rs)
	}
}

// The event source sends the Note state when a note changes, and nothing for Note when only other mail does.
func TestNotePush(t *testing.T) {
	ts := newTestServer(t, nil)
	h := ts.handle(t, mbOne)
	s := openStream(t, ts.url, "types=Note&closeafter=no&ping=0", userOne, passOne)
	waitFor(t, func() bool {
		ts.hub.mu.Lock()
		defer ts.hub.mu.Unlock()
		return len(ts.hub.conns[mbOne]) == 1
	})
	appendMsg(t, h, h.Inbox(), 0)
	s.quiet(t, 150*time.Millisecond)
	put(t, h, notesFolderOf(t, h, "Notes"), appleNote, time.Now(), 0)
	e := s.next(t, 5*time.Second)
	g, _ := noteGetAll(t, ts)
	want := map[string]any{acct(mbOne): map[string]any{"Note": g["state"]}}
	if e.name != "state" || asJSON(e.data["changed"]) != asJSON(want) {
		t.Fatalf("%+v, want %v", e, want)
	}
}

// The states given out are kept per account within bounds.
func TestNoteSnapshotsBounded(t *testing.T) {
	var n noteSnapshots
	for i := 0; i < maxNoteSnapshots+5; i++ {
		n.put(mbOne, "s"+strings.Repeat("x", i), map[string]string{})
	}
	if _, ok := n.get(mbOne, "s"); ok {
		t.Fatal("the oldest is kept")
	}
	if _, ok := n.get(mbOne, "s"+strings.Repeat("x", maxNoteSnapshots+4)); !ok {
		t.Fatal("the newest is gone")
	}
	if len(n.by[mbOne].order) != maxNoteSnapshots {
		t.Fatal(len(n.by[mbOne].order))
	}
}
