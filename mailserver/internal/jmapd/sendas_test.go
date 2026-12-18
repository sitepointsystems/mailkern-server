// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
)

// M8.2d over JMAP: the identities include the mailboxes the account may send as (a shared mailbox it is a member
// of, a mailbox that grants it "p" on its Inbox), EmailSubmission sends as and on behalf of them with their address
// as MAIL FROM, and a mailbox it may not send as is the same unknown identity as one that does not exist, at once
// after the right is taken away; another tenant's mailbox never is one.
func TestSendAsAnotherMailbox(t *testing.T) {
	ts, svc := newSharingServer(t)
	sub := &fakeSubmitter{}
	ts.SetSubmitter(sub)
	mine := acct(mbOne)
	drafts, _ := ts.handle(t, mbOne).FolderByName("Drafts")
	draftsID := mailboxID(drafts.ID)
	teamID, twoID, elseID := delegatedIdentityID("team@example.com"), delegatedIdentityID(userTwo), delegatedIdentityID("else@example.org")
	call := func(user, pass, calls string) [][]any {
		t.Helper()
		r := ts.call(t, http.MethodPost, "/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],"methodCalls":[`+calls+`]}`, user, pass, nil)
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.body)
		}
		return responses(t, r.json(t))
	}
	email := func(from, sender string) string {
		s := `{"mailboxIds":{"` + draftsID + `":true},"from":[{"email":"` + from + `"}],"to":[{"email":"customer@example.net"}],"subject":"s","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"x"}}`
		if sender != "" {
			s += `,"sender":[{"email":"` + sender + `"}]`
		}
		return s + `}`
	}
	identities := func(user, pass, account string) (map[string]string, string) {
		t.Helper()
		g := args(t, call(user, pass, `["Identity/get",{"accountId":"`+account+`"},"g"]`), 0, "Identity/get")
		out := map[string]string{}
		for _, i := range g["list"].([]any) {
			out[i.(map[string]any)["id"].(string)] = i.(map[string]any)["email"].(string)
		}
		return out, g["state"].(string)
	}

	ids, state := identities(userOne, passOne, mine)
	if len(ids) != 2 || ids["i1"] != userOne || ids[teamID] != "team@example.com" {
		t.Fatalf("%v", ids)
	}
	if ids, _ := identities(userTwo, passTwo, acct(mbTwo)); ids[teamID] != "" || ids[delegatedIdentityID(userOne)] != "" {
		t.Fatalf("not a member: %v", ids)
	}

	rs := call(userOne, passOne, `["Email/set",{"accountId":"`+mine+`","create":{`+
		`"as":`+email("team@example.com", "")+`,"behalf":`+email("team@example.com", userOne)+`,"own":`+email(userOne, "")+
		`,"stranger":`+email("team@example.com", userTwo)+`,"else":`+email("else@example.org", "")+`,"two":`+email(userTwo, "")+`}},"e"],`+
		`["EmailSubmission/set",{"accountId":"`+mine+`","create":{`+
		`"s1":{"identityId":"`+teamID+`","emailId":"#as"},`+
		`"s2":{"identityId":"`+teamID+`","emailId":"#behalf"},`+
		`"s3":{"identityId":"`+teamID+`","emailId":"#own"},`+
		`"s4":{"identityId":"`+teamID+`","emailId":"#stranger"},`+
		`"s5":{"identityId":"i1","emailId":"#as"},`+
		`"s6":{"identityId":"`+elseID+`","emailId":"#else"},`+
		`"s7":{"identityId":"`+twoID+`","emailId":"#two"},`+
		`"s8":{"identityId":"dffffffffffffffff","emailId":"#two"},`+
		`"s9":{"identityId":"`+teamID+`","emailId":"#as","envelope":{"mailFrom":{"email":"one@example.com"},"rcptTo":[{"email":"customer@example.net"}]}}}},"s"]`)
	s := args(t, rs, 1, "EmailSubmission/set")
	created, notCreated := s["created"].(map[string]any), s["notCreated"].(map[string]any)
	if len(created) != 2 || created["s1"] == nil || created["s2"] == nil {
		t.Fatalf("%v", s)
	}
	typeOf := func(id string) string { return notCreated[id].(map[string]any)["type"].(string) }
	for _, id := range []string{"s3", "s4", "s5"} {
		if typeOf(id) != "forbiddenFrom" {
			t.Errorf("%s: %v", id, notCreated[id])
		}
	}
	unknown := asJSON(notCreated["s8"])
	if asJSON(notCreated["s6"]) != unknown || asJSON(notCreated["s7"]) != unknown || typeOf("s8") != "invalidProperties" {
		t.Errorf("not the unknown identity's answer: %v", notCreated)
	}
	if typeOf("s9") != "forbiddenMailFrom" {
		t.Errorf("s9: %v", notCreated["s9"])
	}
	if len(sub.sent) != 2 || sub.sent[0].from != "team@example.com" || sub.sent[1].from != "team@example.com" || sub.sent[0].acc.Mailbox != mbOne ||
		!strings.Contains(sub.sent[1].msg, "Sender: one@example.com") {
		t.Fatalf("%+v", sub.sent)
	}

	// "p" on two@'s Inbox: two@ is an identity, and the state moves; "p" on another folder is not enough
	two := ts.handle(t, mbTwo)
	projects, err := two.CreateFolder("Projects")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Grant(mbTwo, projects.ID, userOne, acl.Member); err != nil {
		t.Fatal(err)
	}
	if ids, _ := identities(userOne, passOne, mine); ids[twoID] != "" {
		t.Fatalf("p on another folder: %v", ids)
	}
	if err := svc.Grant(mbTwo, two.Inbox(), userOne, acl.Post); err != nil {
		t.Fatal(err)
	}
	ids, state2 := identities(userOne, passOne, mine)
	if ids[twoID] != userTwo || state2 == state {
		t.Fatalf("%v %s %s", ids, state, state2)
	}
	rs = call(userOne, passOne, `["Email/set",{"accountId":"`+mine+`","create":{"two":`+email(userTwo, "")+`}},"e"],`+
		`["EmailSubmission/set",{"accountId":"`+mine+`","create":{"s":{"identityId":"`+twoID+`","emailId":"#two"}}},"s"],`+
		`["Identity/set",{"accountId":"`+mine+`","update":{"`+twoID+`":{"name":"Two's desk"}}},"is"]`)
	if args(t, rs, 1, "EmailSubmission/set")["created"].(map[string]any)["s"] == nil || len(sub.sent) != 3 || sub.sent[2].from != userTwo {
		t.Fatalf("%v", rs[1])
	}
	if args(t, rs, 2, "Identity/set")["updated"].(map[string]any)[twoID] != nil {
		t.Fatalf("%v", rs[2])
	}

	// revoked: gone at once, and a submission with it is the unknown identity's (invalidProperties on identityId);
	// the account's own identity with that mailbox still as From is forbiddenFrom
	if err := svc.Grant(mbTwo, two.Inbox(), userOne, 0); err != nil {
		t.Fatal(err)
	}
	ids, state3 := identities(userOne, passOne, mine)
	if ids[twoID] != "" || state3 == state2 {
		t.Fatalf("after the revoke: %v", ids)
	}
	rs = call(userOne, passOne, `["Email/set",{"accountId":"`+mine+`","create":{"two":`+email(userTwo, "")+`}},"e"],`+
		`["EmailSubmission/set",{"accountId":"`+mine+`","create":{"s":{"identityId":"`+twoID+`","emailId":"#two"},"u":{"identityId":"dffffffffffffffff","emailId":"#two"},`+
		`"own":{"identityId":"i1","emailId":"#two"}}},"s"]`)
	nc := args(t, rs, 1, "EmailSubmission/set")["notCreated"].(map[string]any)
	want := `{"description":"identityId must be one of the account's identities.","properties":["identityId"],"type":"invalidProperties"}`
	if asJSON(nc["s"]) != want || asJSON(nc["u"]) != want || len(sub.sent) != 3 {
		t.Fatalf("%v", nc)
	}
	if nc["own"].(map[string]any)["type"] != "forbiddenFrom" {
		t.Fatalf("own identity, From the revoked mailbox: %v", nc["own"])
	}
}
