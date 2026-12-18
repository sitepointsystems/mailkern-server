// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A linked account's folders (#1155, S3b): one destroyed keeps its mail, in the Archive, and the folders the other
// server keeps (a role, Gmail's own) may not be renamed or destroyed.

// linkedFolders is a server with a linked account of userOne's, with those folders made; it answers the account id and
// each folder's Mailbox id by name.
func linkedFolders(t *testing.T, names ...string) (*testServer, *store.Handle, string, map[string]string) {
	t.Helper()
	ts := newTestServer(t, nil)
	ts.SetLinkedMail(fakeLinkedMail{mbOne: {{ID: "lnk_01J00000000000000000000001", Store: mbLinked, Address: "person@gmail.example"}}})
	h, err := ts.store.Open(mbLinked)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, err := h.CreateFolder(n); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]string{}
	for _, f := range h.Folders() {
		ids[f.Name] = mailboxID(f.ID)
	}
	return ts, h, acct(mbLinked), ids
}

func mailboxSetResults(t *testing.T, ts *testServer, account, args string) map[string]any {
	t.Helper()
	status, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[
		["Mailbox/set",{"accountId":"`+account+`",`+args+`},"0"]]}`)
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, v)
	}
	rs := responses(t, v)
	if rs[0][0] != "Mailbox/set" {
		t.Fatalf("%v", rs)
	}
	return rs[0][1].(map[string]any)
}

func setErrorType(res map[string]any, kind, id string) string {
	all, _ := res[kind].(map[string]any) // null when there is none
	e, _ := all[id].(map[string]any)
	kindOf, _ := e["type"].(string)
	return kindOf
}

func hasKey(m map[string]any, k string) bool { _, ok := m[k]; return ok }

func TestALinkedAccountsMailboxIsDestroyedKeepingItsMail(t *testing.T) {
	ts, h, id, ids := linkedFolders(t, "Work", "Work/Sub")
	work, _ := h.FolderByName("Work")
	if _, err := h.Append(work.ID, strings.NewReader("From: a@example.org\r\nSubject: work mail\r\n\r\nPulled.\r\n"), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}

	res := mailboxSetResults(t, ts, id, `"destroy":["`+ids["Work/Sub"]+`"],"onDestroyRemoveEmails":true`)
	if setErrorType(res, "notDestroyed", ids["Work/Sub"]) != "forbidden" {
		t.Fatalf("destroyed removing its mail: %v", res)
	}
	res = mailboxSetResults(t, ts, id, `"destroy":["`+ids["Work"]+`"]`)
	if setErrorType(res, "notDestroyed", ids["Work"]) != "mailboxHasChild" {
		t.Fatalf("destroyed with a mailbox below it: %v", res)
	}
	res = mailboxSetResults(t, ts, id, `"destroy":["`+ids["Work/Sub"]+`"]`)
	if d, _ := res["destroyed"].([]any); len(d) != 1 {
		t.Fatalf("%v", res)
	}
	res = mailboxSetResults(t, ts, id, `"destroy":["`+ids["Work"]+`"]`)
	if d, _ := res["destroyed"].([]any); len(d) != 1 {
		t.Fatalf("the mailbox with mail is not destroyed: %v", res)
	}
	if _, ok := h.FolderByName("Work"); ok {
		t.Fatal("the folder is still there")
	}
	archive, _ := h.FolderByName("Archive")
	if msgs, err := h.Messages(archive.ID); err != nil || len(msgs) != 1 {
		t.Fatalf("the mail is not in the Archive: %v %v", msgs, err)
	}

	// the session's own mailbox is as before: a mailbox with mail is not destroyed without onDestroyRemoveEmails
	own, err := ts.store.Open(mbOne)
	if err != nil {
		t.Fatal(err)
	}
	f, err := own.CreateFolder("Mine")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := own.Append(f.ID, strings.NewReader("From: a@example.org\r\nSubject: mine\r\n\r\nMine.\r\n"), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	res = mailboxSetResults(t, ts, acct(mbOne), `"destroy":["`+mailboxID(f.ID)+`"]`)
	if setErrorType(res, "notDestroyed", mailboxID(f.ID)) != "mailboxHasEmail" {
		t.Fatalf("%v", res)
	}
}

func TestALinkedAccountsKeptFoldersMayNotBeRenamedOrDestroyed(t *testing.T) {
	ts, _, id, ids := linkedFolders(t, "Work", "[Gmail]", "[Gmail]/Starred", "[GoogleMail]")
	kept := []string{"INBOX", "Sent", "Trash", "Archive", "[Gmail]", "[Gmail]/Starred", "[GoogleMail]"}

	status, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[
		["Mailbox/get",{"accountId":"`+id+`","properties":["name","myRights"]},"0"]]}`)
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, v)
	}
	byID := map[string]map[string]any{}
	for _, m := range responses(t, v)[0][1].(map[string]any)["list"].([]any) {
		byID[m.(map[string]any)["id"].(string)] = m.(map[string]any)["myRights"].(map[string]any)
	}
	for _, n := range kept {
		if r := byID[ids[n]]; r == nil || r["mayRename"] != false || r["mayDelete"] != false || r["mayCreateChild"] != true {
			t.Errorf("%s: %v", n, r)
		}
	}
	if r := byID[ids["Work"]]; r["mayRename"] != true || r["mayDelete"] != true {
		t.Errorf("Work: %v", r)
	}

	for _, n := range kept[1:] {
		res := mailboxSetResults(t, ts, id, `"update":{"`+ids[n]+`":{"name":"Renamed"}}`)
		if setErrorType(res, "notUpdated", ids[n]) != "forbidden" {
			t.Errorf("%s renamed: %v", n, res)
		}
		res = mailboxSetResults(t, ts, id, `"destroy":["`+ids[n]+`"]`)
		if setErrorType(res, "notDestroyed", ids[n]) != "forbidden" {
			t.Errorf("%s destroyed: %v", n, res)
		}
	}
	res := mailboxSetResults(t, ts, id, `"update":{"`+ids["Work"]+`":{"name":"Clients"}}`)
	if updated, _ := res["updated"].(map[string]any); updated == nil || !hasKey(updated, ids["Work"]) {
		t.Errorf("Work not renamed: %v", res)
	}

	// the session's own mailbox is as before
	status, v = ts.api(t, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[
		["Mailbox/get",{"accountId":"`+acct(mbOne)+`","properties":["role","myRights"]},"0"]]}`)
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, v)
	}
	for _, m := range responses(t, v)[0][1].(map[string]any)["list"].([]any) {
		if m.(map[string]any)["role"] == "sent" && m.(map[string]any)["myRights"].(map[string]any)["mayRename"] != true {
			t.Errorf("the own Sent may not be renamed: %v", m)
		}
	}
}
