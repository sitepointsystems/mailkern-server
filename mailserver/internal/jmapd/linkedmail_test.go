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

// A linked account's pulled mail (#1032) is an account of the session of the mailbox that linked it, and of no other:
// isPersonal, named by the linked address, with the mail capability and urn:mailkern:params:jmap:linkedaccount.

type fakeLinkedMail map[store.Mailbox][]LinkedMailAccount

func (f fakeLinkedMail) Of(owner store.Mailbox) []LinkedMailAccount { return f[owner] }

var mbLinked = store.Mailbox{Tenant: mbOne.Tenant, ID: "55555555-5555-4555-8555-555555555555"}

func TestALinkedAccountsMailIsAnAccountOfItsOwnersSessionOnly(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.SetLinkedMail(fakeLinkedMail{mbOne: {{ID: "lnk_01J00000000000000000000001", Store: mbLinked, Address: "person@gmail.example"}}})
	h, err := ts.store.Open(mbLinked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(h.Inbox(), strings.NewReader("From: a@example.org\r\nSubject: pulled\r\n\r\nPulled.\r\n"), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}

	s := sessionOf(t, ts, userOne, passOne)
	id := acct(mbLinked)
	a, ok := s["accounts"].(map[string]any)[id].(map[string]any)
	if !ok {
		t.Fatalf("the linked account is not in the session: %v", s["accounts"])
	}
	caps := a["accountCapabilities"].(map[string]any)
	if a["name"] != "person@gmail.example" || a["isPersonal"] != true || caps[CapMail] == nil || caps[CapSubmission] != nil ||
		caps[CapLinkedAccount].(map[string]any)["linkedAccountId"] != "lnk_01J00000000000000000000001" {
		t.Fatalf("%v", a)
	}
	for k, v := range s["primaryAccounts"].(map[string]any) {
		if v == id {
			t.Errorf("the linked account is the primary account of %s", k)
		}
	}

	// the mail methods work on it, with every right
	status, v := ts.api(t, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[
		["Email/query",{"accountId":"`+id+`"},"0"],
		["Email/get",{"accountId":"`+id+`","#ids":{"resultOf":"0","name":"Email/query","path":"/ids"},"properties":["subject"]},"1"],
		["Mailbox/get",{"accountId":"`+id+`","properties":["role","myRights"]},"2"]]}`)
	if status != http.StatusOK {
		t.Fatalf("%d %v", status, v)
	}
	rs := responses(t, v)
	list := rs[1][1].(map[string]any)["list"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["subject"] != "pulled" {
		t.Fatalf("%v", rs)
	}
	for _, m := range rs[2][1].(map[string]any)["list"].([]any) {
		r := m.(map[string]any)["myRights"].(map[string]any)
		if r["mayReadItems"] != true || r["mayAddItems"] != true || r["mayRemoveItems"] != true || r["maySetSeen"] != true {
			t.Errorf("a folder of the linked account without every right: %v", m)
		}
	}

	// another mailbox's session: not there, as for an account that does not exist
	r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail"],"methodCalls":[["Email/query",{"accountId":"`+id+`"},"0"]]}`, userTwo, passTwo, nil)
	if rs := responses(t, r.json(t)); rs[0][0] != "error" || rs[0][1].(map[string]any)["type"] != "accountNotFound" {
		t.Fatalf("%v", rs)
	}
	if _, there := sessionOf(t, ts, userTwo, passTwo)["accounts"].(map[string]any)[id]; there {
		t.Error("the linked account is in another mailbox's session")
	}

	// the session state changes when the linked accounts do
	before := s["state"]
	ts.SetLinkedMail(fakeLinkedMail{})
	if after := sessionOf(t, ts, userOne, passOne)["state"]; after == before {
		t.Error("the session state stayed the same without the linked account")
	}
}
