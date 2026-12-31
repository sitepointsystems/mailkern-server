// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// fakeSendAs lets the test account send as team@mail.example.com while allowed.
type fakeSendAs struct {
	mu      sync.Mutex
	allowed bool
}

func (f *fakeSendAs) MaySendAs(viewer ext.Mailbox, address string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.allowed && viewer == testAccount().Mailbox && address == "team@mail.example.com"
}

// M8.2d over ActiveSync: SendMail and SmartReply with a shared mailbox's address as From (send as) or with the
// account as Sender (on behalf of), the shared address as the envelope sender; refused as an address the account does
// not own without the right, at once after it is taken away, and with a Sender the rule refuses.
func TestSendMailAsAnotherMailbox(t *testing.T) {
	c := newMailClient(t)
	sub := &fakeSubmitter{}
	c.h.SetSubmitter(sub)
	as := "From: Team <team@mail.example.com>\r\nTo: dave@example.com\r\nSubject: as\r\n\r\nx\r\n"
	if _, out := c.post("SendMail", sendMail("a0", as, false)); out.ChildText("ComposeMail:Status") != statusSubmissionFailed || sub.n != 0 {
		t.Fatalf("without SetSendAs: %+v", out)
	}
	sendAs := &fakeSendAs{allowed: true}
	c.h.SetSendAs(sendAs)
	if _, out := c.post("SendMail", sendMail("a1", as, true)); out != nil || sub.from != "team@mail.example.com" {
		t.Fatalf("send as: %+v %s", out, sub.from)
	}
	behalf := "From: team@mail.example.com\r\nSender: phone@mail.example.com\r\nTo: dave@example.com\r\nSubject: behalf\r\n\r\nx\r\n"
	if _, out := c.post("SendMail", sendMail("a2", behalf, false)); out != nil || sub.from != "team@mail.example.com" || !bytes.Contains(sub.msg, []byte("Sender: phone@mail.example.com")) {
		t.Fatalf("on behalf of: %+v %s", out, sub.from)
	}
	// the device's own Sent copy is its own, as always
	if saved, _ := c.mh.Messages(c.folders["Sent"].ID); len(saved) != 1 {
		t.Fatalf("saved %d", len(saved))
	}

	orig := c.add("INBOX", plainMessage("Question", "Can the team help?"), time.Now(), 0)
	c.drain("INBOX", c.prime("INBOX", nil))
	reply := E("ComposeMail:SmartReply", T("ComposeMail:ClientId", "r1"),
		E("ComposeMail:Source", T("ComposeMail:FolderId", c.ids["INBOX"]), T("ComposeMail:ItemId", itemID(c.ids["INBOX"], orig.UID))),
		&Node{Name: "ComposeMail:Mime", Opaque: []byte("From: team@mail.example.com\r\nTo: alice@example.com\r\nSubject: Re: Question\r\n\r\nYes.\r\n")})
	if _, out := c.post("SmartReply", reply); out != nil || sub.from != "team@mail.example.com" || sub.n != 3 {
		t.Fatalf("SmartReply as: %+v %s", out, sub.from)
	}

	for id, mime := range map[string]string{
		"b1": "From: team@mail.example.com\r\nSender: boss@example.com\r\nTo: e@example.com\r\n\r\nx\r\n",
		"b2": "From: team@mail.example.com, phone@mail.example.com\r\nTo: e@example.com\r\n\r\nx\r\n",
		"b3": "From: phone@mail.example.com\r\nSender: team@mail.example.com\r\nTo: e@example.com\r\n\r\nx\r\n",
		"b4": "From: other@mail.example.com\r\nTo: e@example.com\r\n\r\nx\r\n",
		"b5": "From: team@mail.example.com\r\nFrom: team@mail.example.com\r\nTo: e@example.com\r\n\r\nx\r\n",
	} {
		if _, out := c.post("SendMail", sendMail(id, mime, false)); out.ChildText("ComposeMail:Status") != statusSubmissionFailed {
			t.Errorf("%s: %+v", id, out)
		}
	}
	sendAs.mu.Lock()
	sendAs.allowed = false
	sendAs.mu.Unlock()
	if _, out := c.post("SendMail", sendMail("a3", as, false)); out.ChildText("ComposeMail:Status") != statusSubmissionFailed {
		t.Fatalf("revoked: %+v", out)
	}
	if sub.n != 3 || strings.Contains(sub.from, "other") {
		t.Fatalf("sent %d", sub.n)
	}
}
