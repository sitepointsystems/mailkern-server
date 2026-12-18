// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// fakeDelegation lets known@example.com send as team@example.com while allowed, and keeps the copies.
type fakeDelegation struct {
	mu      sync.Mutex
	allowed bool
	asked   []string
	kept    map[string][]string
}

func (f *fakeDelegation) MaySendAs(acc Account, address string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, acc.Address+">"+address)
	return f.allowed && acc.Address == "known@example.com" && address == "team@example.com"
}

func (f *fakeDelegation) KeepSent(acc Account, address string, msg []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kept == nil {
		f.kept = map[string][]string{}
	}
	f.kept[address] = append(f.kept[address], acc.Address+"\n"+string(msg))
	return nil
}

func (f *fakeDelegation) set(allowed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowed = allowed
}

// M8.2d over SMTP: send as and on behalf of a mailbox the account may send as, with the shared address as MAIL FROM;
// the copy in its Sent folder, the trace and the log line; the outbound call says Mailkern-Sent-As.
func TestSubmissionSendsAsAnotherMailbox(t *testing.T) {
	out := &fakeOutbound{}
	s, c := outboundSession(t, out)
	m := &trace.Memory{}
	s.SetTrace(m)
	del := &fakeDelegation{allowed: true}
	s.SetDelegation(del)

	c.cmd("MAIL FROM:<Team@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send("From: Team <team@example.com>\r\nTo: friend@example.net\r\nSubject: as\r\n\r\nHello.\r\n.\r\n")
	c.expect(250)
	c.cmd("MAIL FROM:<team@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send("From: team@example.com\r\nSender: Known@Example.com\r\nTo: friend@example.net\r\nSubject: behalf\r\n\r\nHello.\r\n.\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)

	if len(out.msgs) != 2 || out.msgs[0].SentAs != "team@example.com" || out.msgs[0].From != "team@example.com" || out.msgs[0].Account != submitUser {
		t.Fatalf("%+v", out.msgs)
	}
	if len(s.del.envs) != 1 || s.del.envs[0].SentAs != "team@example.com" || s.del.envs[0].Auth != submitUser {
		t.Fatalf("%+v", s.del.envs)
	}
	kept := del.kept["team@example.com"]
	if len(kept) != 2 || !strings.HasPrefix(kept[0], "known@example.com\nDate: ") || !strings.Contains(kept[0], "Message-ID: <") ||
		!strings.HasSuffix(kept[0], "Subject: as\r\n\r\nHello.\r\n") || !strings.HasSuffix(kept[1], "Subject: behalf\r\n\r\nHello.\r\n") {
		t.Fatalf("%q", kept)
	}
	logs := s.logs.String()
	if strings.Count(logs, `"msg":"mail sent as another mailbox"`) != 2 || !strings.Contains(logs, `"sent_as":"team@example.com","send_mode":"send_as"`) ||
		!strings.Contains(logs, `"sent_as":"team@example.com","send_mode":"on_behalf"`) || strings.Contains(logs, "Hello.") {
		t.Fatalf("%s", logs)
	}
	var modes []string
	for _, e := range m.Events("") {
		if e.Name == trace.Submitted {
			modes = append(modes, data(t, e))
			if strings.Contains(data(t, e), "team@") || e.Address != submitUser {
				t.Fatalf("an address in the trace's data: %+v", e)
			}
		}
	}
	if len(modes) != 2 || !strings.Contains(modes[0], `"send_mode":"send_as"`) || !strings.Contains(modes[1], `"send_mode":"on_behalf"`) {
		t.Fatalf("%v", modes)
	}
}

// Refused with the answer an address the account does not own gets, and nothing sent or kept: no right (never
// asked or taken away), a From or Sender the rule refuses, another mailbox's envelope with the account's own From,
// and a From the account does not own with its own envelope.
func TestSubmissionRefusesSendAs(t *testing.T) {
	out := &fakeOutbound{}
	s, c := outboundSession(t, out)
	c.cmd("MAIL FROM:<team@example.com>", 553, "5.7.1", "Sender address is not owned by the logged-in account") // no delegation set
	del := &fakeDelegation{}
	s.SetDelegation(del)
	c.cmd("MAIL FROM:<team@example.com>", 553, "5.7.1", "Sender address is not owned by the logged-in account") // not allowed
	c.cmd("MAIL FROM:<nobody@example.com>", 553, "5.7.1", "Sender address is not owned by the logged-in account")
	del.set(true)
	for name, header := range map[string]string{
		"its own From":            "From: known@example.com\r\n",
		"no From":                 "Subject: x\r\n",
		"another Sender":          "From: team@example.com\r\nSender: other@example.com\r\n",
		"two From fields":         "From: team@example.com\r\nFrom: team@example.com\r\n",
		"the shared and its own":  "From: team@example.com, known@example.com\r\n",
		"a group":                 "From: Team: team@example.com;\r\n",
		"its own From, as Sender": "From: known@example.com\r\nSender: team@example.com\r\n",
	} {
		c.cmd("MAIL FROM:<team@example.com>", 250)
		c.cmd("RCPT TO:<friend@example.net>", 250)
		c.cmd("DATA", 354)
		c.send(header + "To: friend@example.net\r\n\r\nHello.\r\n.\r\n")
		if code, text := c.reply(); code != 553 || !strings.Contains(text, "Sender address is not owned by the logged-in account") {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}
	for name, header := range map[string]string{
		"the shared From":    "From: team@example.com\r\n",
		"on behalf of":       "From: team@example.com\r\nSender: known@example.com\r\n",
		"a stranger's From":  "From: boss@example.net\r\n",
		"a stranger, Sender": "From: known@example.com\r\nSender: boss@example.net\r\n",
	} {
		c.cmd("MAIL FROM:<known@example.com>", 250)
		c.cmd("RCPT TO:<friend@example.net>", 250)
		c.cmd("DATA", 354)
		c.send(header + "To: friend@example.net\r\n\r\nHello.\r\n.\r\n")
		if code, _ := c.reply(); code != 553 {
			t.Errorf("own envelope, %s: %d", name, code)
		}
	}
	// revoked between two messages: at once
	c.cmd("MAIL FROM:<team@example.com>", 250)
	c.cmd("RSET", 250)
	del.set(false)
	c.cmd("MAIL FROM:<team@example.com>", 553, "5.7.1")
	c.cmd("QUIT", 221)
	if len(out.msgs) != 0 || len(del.kept) != 0 {
		t.Fatalf("sent %d, kept %v", len(out.msgs), del.kept)
	}
	if n := s.Counters()[CountSenderNotOwned]; n != 15 {
		t.Fatalf("counted %d", n)
	}
}

// Submit (JMAP and the extensions) takes the same road: the shared address as From, the copy, the Sent-As outbound;
// refused alike without the right or with a From the rule refuses.
func TestSubmitSendsAsAnotherMailbox(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	out := &fakeOutbound{}
	s.SetOutbound(out)
	del := &fakeDelegation{allowed: true}
	acc := Account{Address: "known@example.com", Tenant: "t1"}
	msg := []byte("From: team@example.com\r\nSender: known@example.com\r\nSubject: hi\r\n\r\nHello.\r\n")
	sub := Submission{Account: acc, From: "team@example.com", To: []string{"other@example.com", "friend@example.net"}, Message: msg}
	_, err := s.Submit(context.Background(), sub)
	var r Reply
	if !errors.As(err, &r) || r != replySenderNotOwned {
		t.Fatalf("without a delegation: %v", err)
	}
	s.SetDelegation(del)
	res, err := s.Submit(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.msgs) != 1 || out.msgs[0].SentAs != "team@example.com" || out.msgs[0].Account != "known@example.com" || len(res.Local) != 1 {
		t.Fatalf("%+v %+v", out.msgs, res)
	}
	if k := del.kept["team@example.com"]; len(k) != 1 || !strings.Contains(k[0], "Message-ID: <"+res.TraceID+"@") {
		t.Fatalf("%q", k)
	}
	for name, sub := range map[string]Submission{
		"its own From":      {Account: acc, From: "team@example.com", Message: []byte("From: known@example.com\r\n\r\nx\r\n")},
		"a stranger Sender": {Account: acc, From: "team@example.com", Message: []byte("From: team@example.com\r\nSender: x@example.net\r\n\r\nx\r\n")},
		"the shared From":   {Account: acc, From: "known@example.com", Message: []byte("From: team@example.com\r\n\r\nx\r\n")},
		"another mailbox":   {Account: acc, From: "other@example.com", Message: []byte("From: other@example.com\r\n\r\nx\r\n")},
	} {
		sub.To = []string{"other@example.com", "friend@example.net"}
		_, err := s.Submit(context.Background(), sub)
		if !errors.As(err, &r) || r != replySenderNotOwned {
			t.Errorf("%s: %v", name, err)
		}
	}
	del.set(false)
	if _, err := s.Submit(context.Background(), Submission{Account: acc, From: "team@example.com", To: []string{"other@example.com"}, Message: msg}); !errors.As(err, &r) || r != replySenderNotOwned {
		t.Fatalf("revoked: %v", err)
	}
	if len(out.msgs) != 1 || len(del.kept["team@example.com"]) != 1 || s.del.committed != 1 {
		t.Fatalf("sent %d, kept %d, committed %d", len(out.msgs), len(del.kept["team@example.com"]), s.del.committed)
	}
}
