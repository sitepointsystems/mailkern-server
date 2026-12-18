// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending from a linked account (#1033) over JMAP: its Identity is there only while the account is active, a
// submission with it goes to the linked account's server alone, and the draft is destroyed only once the message was
// taken and is in the linked account's Sent.

const (
	linkedAddr = "person@gmail.example"
	linkedLnk  = "lnk_01J00000000000000000000001"
)

type linkedSent struct {
	owner store.Mailbox
	id    string
	rcpts []string
	msg   string
}

type fakeLinkedSender struct {
	sent   []linkedSent
	copied bool
	err    error
}

func (f *fakeLinkedSender) SendLinked(_ context.Context, owner store.Mailbox, id string, rcpts []string, msg []byte) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	f.sent = append(f.sent, linkedSent{owner, id, slices.Clone(rcpts), string(msg)})
	return f.copied, nil
}

func linkedServer(t *testing.T) (*testServer, *fakeSubmitter, *fakeLinkedSender, fakeLinkedMail) {
	t.Helper()
	ts, sub := submitServer(t)
	mail := fakeLinkedMail{mbOne: {{ID: linkedLnk, Store: mbLinked, Address: linkedAddr, Name: "A Person", Active: true}}}
	sender := &fakeLinkedSender{copied: true}
	ts.SetLinkedMail(mail)
	ts.SetLinkedSender(sender)
	return ts, sub, sender, mail
}

// identities are the own account's Identities by email, and their state.
func identitiesOf(t *testing.T, ts *testServer) (map[string]map[string]any, string) {
	t.Helper()
	got := args(t, mailSubmission(t, ts, `["Identity/get",{"accountId":"`+acct(mbOne)+`","ids":null},"i"]`), 0, "Identity/get")
	out := map[string]map[string]any{}
	for _, i := range got["list"].([]any) {
		m := i.(map[string]any)
		out[m["email"].(string)] = m
	}
	return out, got["state"].(string)
}

func TestALinkedAddressIsAnIdentityOnlyWhileTheAccountIsActive(t *testing.T) {
	ts, _, _, mail := linkedServer(t)
	list, active := identitiesOf(t, ts)
	if len(list) != 2 || list[linkedAddr]["name"] != "A Person" || list[linkedAddr]["mayDelete"] != false {
		t.Fatalf("%v", list)
	}
	if list[linkedAddr]["id"] == "i1" {
		t.Error("the linked address took the own address's id")
	}
	states := []string{active}
	step := func(what string, accounts []LinkedMailAccount, want bool) {
		t.Helper()
		mail[mbOne] = accounts
		list, state := identitiesOf(t, ts)
		if _, there := list[linkedAddr]; there != want {
			t.Errorf("%s: the Identity is there: %v, want %v", what, there, want)
		}
		if state == states[len(states)-1] {
			t.Errorf("%s: the Identity state stayed %s", what, state)
		}
		states = append(states, state)
	}
	one := mail[mbOne][0]
	paused := one
	paused.Active = false
	step("paused", []LinkedMailAccount{paused}, false)
	step("resumed", []LinkedMailAccount{one}, true)
	step("removed", nil, false)
	step("added again", []LinkedMailAccount{one}, true)

	// the linked account itself has no Identities or submissions
	rs := mailSubmission(t, ts, `["Identity/get",{"accountId":"`+acct(mbLinked)+`","ids":null},"i"],["EmailSubmission/set",{"accountId":"`+acct(mbLinked)+`"},"s"]`)
	if errType(t, rs, 0) != "accountNotSupportedByMethod" || errType(t, rs, 1) != "accountNotSupportedByMethod" {
		t.Errorf("%v", rs)
	}

	// an account that is the mailbox's own address, and a server that cannot send as one: no Identity
	own := one
	own.Address = userOne
	mail[mbOne] = []LinkedMailAccount{own}
	if list, _ := identitiesOf(t, ts); len(list) != 1 || list[userOne]["id"] != "i1" {
		t.Errorf("%v", list)
	}
	mail[mbOne] = []LinkedMailAccount{one}
	ts.SetLinkedSender(nil)
	if list, _ := identitiesOf(t, ts); len(list) != 1 {
		t.Errorf("an Identity without a way to send: %v", list)
	}
}

// sendAs makes a draft from that address and submits it with the identity; the answers of the submission, of the
// implicit Email/set (nil when there is none), and whether the draft is there after.
func sendAs(t *testing.T, ts *testServer, from, identity, extra string) (set, implicit map[string]any, draft bool) {
	t.Helper()
	h := ts.handle(t, mbOne)
	acc, drafts := acct(mbOne), folderOf(t, h, "Drafts")
	rs := mailSubmission(t, ts, `["Email/set",{"accountId":"`+acc+`","create":{"d":{"mailboxIds":{"`+drafts+`":true},"keywords":{"$draft":true},`+
		`"from":[{"email":"`+from+`"}],"to":[{"email":"bo@example.net"}],"bcc":[{"email":"dee@example.com"}],"subject":"as linked",`+extra+`"textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"Hi."}}}}},"e"],`+
		`["EmailSubmission/set",{"accountId":"`+acc+`","create":{"s":{"identityId":"`+identity+`","emailId":"#d"}},"onSuccessDestroyEmail":["#s"]},"s"]`)
	made := args(t, rs, 0, "Email/set")["created"].(map[string]any)["d"].(map[string]any)["id"].(string)
	set = args(t, rs, 1, "EmailSubmission/set")
	if len(rs) > 2 {
		implicit = args(t, rs, 2, "Email/set")
	}
	fi, _ := h.FolderByName("Drafts")
	msgs, err := h.Messages(fi.ID)
	if err != nil {
		t.Fatal(err)
	}
	return set, implicit, slices.ContainsFunc(msgs, func(m store.Message) bool { return emailID(m.Blob) == made })
}

func TestASubmissionAsALinkedAccountGoesThroughItsOwnServerOnly(t *testing.T) {
	ts, sub, sender, _ := linkedServer(t)
	list, _ := identitiesOf(t, ts)
	id := list[linkedAddr]["id"].(string)

	set, implicit, draft := sendAs(t, ts, linkedAddr, id, "")
	if set["created"] == nil || implicit["destroyed"] == nil || draft {
		t.Fatalf("%v %v, the draft is there: %v", set, implicit, draft)
	}
	if len(sub.sent) != 0 {
		t.Fatalf("it went through this installation's own sending: %+v", sub.sent)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("%d sent", len(sender.sent))
	}
	s := sender.sent[0]
	if s.owner != mbOne || s.id != linkedLnk || !slices.Equal(s.rcpts, []string{"bo@example.net", "dee@example.com"}) ||
		!strings.Contains(s.msg, "From: "+linkedAddr) && !strings.Contains(s.msg, "From: <"+linkedAddr+">") || strings.Contains(s.msg, "dee@example.com") {
		t.Errorf("%+v", s)
	}

	// another From, another Sender, another MAIL FROM, or the own Identity with the linked From: nothing is sent
	refusals := []struct{ from, identity, extra, want string }{
		{userOne, id, "", "forbiddenFrom"},
		{linkedAddr, id, `"sender":[{"email":"` + userOne + `"}],`, "forbiddenFrom"},
		{linkedAddr, "i1", "", "forbiddenFrom"},
	}
	for _, r := range refusals {
		set, implicit, draft := sendAs(t, ts, r.from, r.identity, r.extra)
		se, _ := set["notCreated"].(map[string]any)["s"].(map[string]any)
		if se["type"] != r.want || implicit != nil || !draft {
			t.Errorf("%+v: %v %v, the draft is there: %v", r, set, implicit, draft)
		}
	}
	if len(sender.sent) != 1 || len(sub.sent) != 0 {
		t.Error("a refused submission was sent")
	}
}

func TestTheDraftStaysUnlessTheMessageWasSentAndKept(t *testing.T) {
	ts, sub, sender, mail := linkedServer(t)
	list, _ := identitiesOf(t, ts)
	id := list[linkedAddr]["id"].(string)
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a recipient refused", &SubmitRefusal{Code: 550, Recipients: map[string]string{"bo@example.net": "550 no such person"}}, "invalidRecipients"},
		{"the message refused", &SubmitRefusal{Code: 554, Reply: "554 looks like spam"}, "forbiddenToSend"},
		{"not now", &SubmitRefusal{Code: 451, Reply: "451 later", Temporary: true}, "serverUnavailable"},
		{"not reached", errors.New("no route"), "serverUnavailable"},
		{"no answer", ErrLinkedUnsure, "serverFail"},
	} {
		sender.err = c.err
		set, implicit, draft := sendAs(t, ts, linkedAddr, id, "")
		se, _ := set["notCreated"].(map[string]any)["s"].(map[string]any)
		if se["type"] != c.want || implicit != nil || !draft || set["created"] != nil {
			t.Errorf("%s: %v %v, the draft is there: %v", c.name, set, implicit, draft)
		}
	}

	// sent, but not in the linked account's Sent: the draft is the only copy, and stays
	sender.err, sender.copied = nil, false
	set, implicit, draft := sendAs(t, ts, linkedAddr, id, "")
	if set["created"] == nil || implicit["destroyed"] != nil || len(implicit["notDestroyed"].(map[string]any)) != 1 || !draft {
		t.Errorf("%v %v, the draft is there: %v", set, implicit, draft)
	}

	// paused: the Identity is gone, and nothing is sent with its id
	mail[mbOne][0].Active = false
	before := len(sender.sent)
	set, _, draft = sendAs(t, ts, linkedAddr, id, "")
	if set["created"] != nil || !draft || len(sender.sent) != before || len(sub.sent) != 0 {
		t.Errorf("a paused account sent: %v", set)
	}
}
