package smtpd

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

// policyRecipients are fakeRecipients whose tenants have their own spam policies (M1.11 part 2), by local part;
// a local part without one is not known to the policy source, so the server's default applies.
type policyRecipients struct {
	fakeRecipients
	policies map[string]spam.Thresholds
	asked    []string
}

func (p *policyRecipients) SpamPolicy(_ context.Context, r Path) (spam.Thresholds, bool) {
	p.asked = append(p.asked, r.Local)
	t, ok := p.policies[r.Local]
	return t, ok
}

// exeMsg scores 5.0 (an executable attachment): tag under the defaults.
const exeMsg = "From: news@sender.example\r\nDate: Sat, 5 Dec 2026 12:00:00 +0000\r\nMessage-ID: <3@sender.example>\r\n" +
	"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
	"--b\r\nContent-Type: text/plain\r\n\r\nSee the file.\r\n--b\r\nContent-Type: application/octet-stream\r\n" +
	"Content-Disposition: attachment; filename=\"invoice.exe\"\r\n\r\nx\r\n--b--\r\n"

func policyServer(t *testing.T, policies map[string]spam.Thresholds) (*Server, *fakeDeliverer, *policyRecipients, *syncBuffer) {
	t.Helper()
	rec := &policyRecipients{policies: policies}
	del := &fakeDeliverer{readable: true}
	srv, logs := newTestServer(t, nil, rec, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	return srv, del, rec, logs
}

// sendTo sends msg to known@ and other@ example.com.
func sendTo(t *testing.T, srv *Server, msg string, code int, contains ...string) {
	t.Helper()
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(msg + ".\r\n")
	c.expect(code, contains...)
	c.cmd("QUIT", 221)
}

func TestEachRecipientIsJudgedByItsTenantsPolicy(t *testing.T) {
	strict := spam.Thresholds{Tag: 20, Quarantine: 30, Reject: 40}
	srv, del, rec, logs := policyServer(t, map[string]spam.Thresholds{"other": strict})
	sendTo(t, srv, exeMsg, 250)
	if !slices.Equal(rec.asked, []string{"known", "other"}) {
		t.Fatalf("asked %v", rec.asked)
	}
	o := del.envs[0].Spam
	// known@ has the defaults (tag at 5); other@'s policy rejects from 4, but known@ takes it: other@ gets quarantine
	if o == nil || o.Score != 50 || o.Outcome != spam.Quarantine || !slices.Equal(o.Recipients, []spam.Outcome{spam.Tag, spam.Quarantine}) {
		t.Fatalf("%+v", o)
	}
	if c := srv.Counters(); c["spam_quarantine"] != 1 || c["spam_reject_as_quarantine"] != 1 {
		t.Fatalf("%v", c)
	}
	if !strings.Contains(logs.String(), `"recipients":2,"policies":"mixed"`) {
		t.Fatalf("%s", logs)
	}
}

func TestAMessageIsRefusedOnlyWhenEveryRecipientsPolicyRefusesIt(t *testing.T) {
	strict := spam.Thresholds{Tag: 20, Quarantine: 30, Reject: 40}
	srv, del, _, _ := policyServer(t, map[string]spam.Thresholds{"known": strict, "other": {Tag: spam.Off, Quarantine: spam.Off, Reject: 45}})
	sendTo(t, srv, exeMsg, 550, "5.7.1", "Message refused as spam")
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
}

func TestAPolicyWithOutcomesOff(t *testing.T) {
	off := spam.Thresholds{Tag: spam.Off, Quarantine: spam.Off, Reject: spam.Off}
	srv, del, _, _ := policyServer(t, map[string]spam.Thresholds{"known": off})
	// GTUBE reaches the strictest outcome that is on: with every one off, the tenant chose to accept everything
	sendData(t, srv, strings.Replace(hamMsg, "Hi.", gtube, 1), 250)
	if o := del.envs[0].Spam; o == nil || o.Score != spam.GTUBEScore || o.Outcome != spam.Accept {
		t.Fatalf("%+v", o)
	}
	// quarantine off: a score past it is tagged, until reject
	srv2, del2, _, _ := policyServer(t, map[string]spam.Thresholds{"known": {Tag: 10, Quarantine: spam.Off, Reject: 9999}})
	sendData(t, srv2, exeMsg, 250)
	if o := del2.envs[0].Spam; o == nil || o.Outcome != spam.Tag {
		t.Fatalf("%+v", o)
	}
}

func TestAnUnknownOrBadPolicyFallsBackToTheDefaults(t *testing.T) {
	// "other" answers a policy that is not valid (falling): the server never trusts it
	srv, del, _, _ := policyServer(t, map[string]spam.Thresholds{"other": {Tag: 100, Quarantine: 50, Reject: 150}})
	sendTo(t, srv, exeMsg, 250)
	if o := del.envs[0].Spam; o == nil || o.Outcome != spam.Tag || !slices.Equal(o.Recipients, []spam.Outcome{spam.Tag, spam.Tag}) {
		t.Fatalf("%+v", o)
	}
}

func TestDecide(t *testing.T) {
	d, strict, off := spam.DefaultThresholds, spam.Thresholds{Tag: 20, Quarantine: 30, Reject: 40}, spam.Thresholds{Tag: spam.Off, Quarantine: spam.Off, Reject: spam.Off}
	cases := []struct {
		score    spam.Score
		policies []spam.Thresholds
		outcome  spam.Outcome
		each     []spam.Outcome
	}{
		{0, []spam.Thresholds{d}, spam.Accept, []spam.Outcome{spam.Accept}},
		{160, []spam.Thresholds{d}, spam.Reject, nil},
		{160, []spam.Thresholds{d, d}, spam.Reject, nil},
		{160, []spam.Thresholds{d, off}, spam.Quarantine, []spam.Outcome{spam.Quarantine, spam.Accept}},
		{50, []spam.Thresholds{d, strict}, spam.Quarantine, []spam.Outcome{spam.Tag, spam.Quarantine}},
		{35, []spam.Thresholds{d, strict}, spam.Quarantine, []spam.Outcome{spam.Accept, spam.Quarantine}},
		{25, []spam.Thresholds{d, strict}, spam.Tag, []spam.Outcome{spam.Accept, spam.Tag}},
		{spam.GTUBEScore, []spam.Thresholds{off}, spam.Accept, []spam.Outcome{spam.Accept}},
	}
	for i, c := range cases {
		o := Decide(spam.Result{Score: c.score}, c.policies)
		if o.Outcome != c.outcome || !slices.Equal(o.Recipients, c.each) {
			t.Errorf("case %d: %s %v", i, o.Outcome, o.Recipients)
		}
	}
}

// FuzzDecide: whatever the policies and the score, a message is rejected only when every recipient's policy
// rejects it, no recipient is ever given reject, and the message's outcome is the strictest a recipient gets.
func FuzzDecide(f *testing.F) {
	f.Add(int16(50), int16(50), int16(100), int16(150), int16(20), int16(-1), int16(40), uint8(2))
	f.Add(int16(10000), int16(-1), int16(-1), int16(-1), int16(1), int16(2), int16(3), uint8(3))
	f.Fuzz(func(t *testing.T, score, t1, q1, r1, t2, q2, r2 int16, n uint8) {
		mk := func(a, b, c int16) spam.Thresholds {
			th := spam.Thresholds{Tag: spam.Score(a), Quarantine: spam.Score(b), Reject: spam.Score(c)}
			if th.Validate() != nil {
				return spam.DefaultThresholds
			}
			return th
		}
		policies := make([]spam.Thresholds, int(n%8)+1)
		for i := range policies {
			if i%2 == 0 {
				policies[i] = mk(t1, q1, r1)
			} else {
				policies[i] = mk(t2, q2, r2)
			}
		}
		o := Decide(spam.Result{Score: spam.Score(score)}, policies)
		all := !slices.ContainsFunc(policies, func(p spam.Thresholds) bool { return p.Decide(spam.Score(score)) != spam.Reject })
		if (o.Outcome == spam.Reject) != all {
			t.Fatalf("reject %v, all reject %v", o.Outcome, all)
		}
		if o.Outcome == spam.Reject {
			if o.Recipients != nil {
				t.Fatal("a rejected message has recipient outcomes")
			}
			return
		}
		if len(o.Recipients) != len(policies) || slices.Contains(o.Recipients, spam.Reject) {
			t.Fatalf("%v", o.Recipients)
		}
		rank := map[spam.Outcome]int{spam.Accept: 0, spam.Tag: 1, spam.Quarantine: 2}
		top := spam.Accept
		for i, r := range o.Recipients {
			if want := policies[i].Decide(spam.Score(score)); want != spam.Reject && want != r {
				t.Fatalf("recipient %d: %s, its policy says %s", i, r, want)
			}
			if rank[r] > rank[top] {
				top = r
			}
		}
		if top != o.Outcome {
			t.Fatalf("message %s, strictest %s", o.Outcome, top)
		}
	})
}
