// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/vacation"
)

// sink keeps the replies the agent hands on, as the test sink of the sending path.
type sink struct {
	mu      sync.Mutex
	replies []VacationReply
}

func (s *sink) SendVacation(r VacationReply) {
	s.mu.Lock()
	s.replies = append(s.replies, r)
	s.mu.Unlock()
}

func (s *sink) take() []VacationReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.replies
	s.replies = nil
	return out
}

func str(s string) *string { return &s }

// away switches mb's vacation response on, as VacationResponse/set does.
func away(t *testing.T, e *env, mb store.Mailbox, r vacation.Response) {
	t.Helper()
	r.IsEnabled = true
	if err := vacation.Save(e.store, mb, r); err != nil {
		t.Fatal(err)
	}
}

// signedIn makes the message one a mailbox of this server sent after logging in.
func signedIn(se *smtpd.Envelope) { se.Auth = "sender@example.org" }

const question = "From: Sender <sender@example.org>\r\nTo: one@example.com\r\nSubject: A question\r\nMessage-ID: <q1@example.org>\r\nReferences: <q0@example.org>\r\n\r\nAre you there?\r\n"

// #836: a message to a mailbox that is away gets one reply, from the address it came to, to the envelope sender,
// with RFC 3834's fields; a second message from the same sender in the period gets none, and the mail is filed
// as usual either way.
func TestVacationRepliesOncePerSender(t *testing.T) {
	e := setup(t)
	s := &sink{}
	e.agent.SetVacation(s)
	away(t, e, one, vacation.Response{Seq: 1, Subject: str("Out of the office"), TextBody: str("Back on Monday.\nÆble.")})
	e.putWith(t, question, signedIn, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	got := s.take()
	if len(got) != 1 {
		t.Fatalf("%d replies: %s", len(got), e.logs)
	}
	r := got[0]
	if r.Mailbox != one || r.From != "one@example.com" || r.To != "sender@example.org" || r.TraceID == "" {
		t.Fatalf("%+v", r)
	}
	m := string(r.Message)
	for _, want := range []string{"From: <one@example.com>\r\n", "To: <sender@example.org>\r\n", "Subject: Out of the office\r\n",
		"In-Reply-To: <q1@example.org>\r\n", "References: <q0@example.org>\r\n <q1@example.org>\r\n",
		"Auto-Submitted: auto-replied (vacation)\r\n", "Content-Type: text/plain; charset=utf-8\r\n", "Back on Monday.\r\n=C3=86ble."} {
		if !strings.Contains(m, want) {
			t.Fatalf("no %q in\n%s", want, m)
		}
	}
	if len(folderMessages(t, e, one, "INBOX")) != 1 {
		t.Fatal("the message is not in the Inbox")
	}
	// the same sender again, a day later: no second reply
	e.now = e.now.Add(24 * time.Hour)
	e.putWith(t, question, signedIn, rcpt("one@example.com"))
	e.agent.RunOnce()
	if got := s.take(); len(got) != 0 {
		t.Fatalf("a second reply: %+v", got)
	}
	if !strings.Contains(e.logs.String(), "the sender had a reply in this period") {
		t.Fatalf("%s", e.logs)
	}
	// after the interval, a new reply
	e.now = e.now.Add(vacation.Interval)
	e.putWith(t, question, signedIn, rcpt("one@example.com"))
	e.agent.RunOnce()
	if got := s.take(); len(got) != 1 {
		t.Fatalf("%d replies after the interval", len(got))
	}
	// a changed response starts a new period at once
	away(t, e, one, vacation.Response{Seq: 2, TextBody: str("Changed.")})
	e.putWith(t, question, signedIn, rcpt("one@example.com"))
	e.agent.RunOnce()
	got = s.take()
	if len(got) != 1 || !strings.Contains(string(got[0].Message), "Subject: Auto: A question\r\n") {
		t.Fatalf("%+v", got)
	}
	// no address and no text in the log
	if logs := e.logs.String(); strings.Contains(logs, "sender@example.org") || strings.Contains(logs, "Back on Monday") {
		t.Fatalf("%s", logs)
	}
}

// #836 fix: the reply goes to the envelope sender, so only what vouches for it counts. A DMARC pass (DKIM aligned
// with the From domain) with MAIL FROM at a stranger's address gets no reply, and the skip is logged without the
// message's text or addresses; an SPF pass for MAIL FROM and a login still get one.
func TestVacationAnswersOnlyAnAuthenticatedEnvelopeSender(t *testing.T) {
	dmarcOnly := func(se *smtpd.Envelope) {
		se.From = smtpd.Path{Local: "victim", Domain: "elsewhere.example"}
		se.SPF = &spf.Outcome{Result: spf.Fail, Identity: "mailfrom", Domain: "elsewhere.example", Lookups: 1}
		se.DMARC = &smtpd.DMARCOutcome{Results: []dmarc.Outcome{{Result: dmarc.Pass, Author: "example.org", PolicyDomain: "example.org", OrgDomain: "example.org", Policy: dmarc.PolicyReject, Disposition: dmarc.PolicyNone, DKIMAligned: true}}}
	}
	spfPass := func(se *smtpd.Envelope) {
		se.SPF = &spf.Outcome{Result: spf.Pass, Identity: "mailfrom", Domain: "example.org", Mechanism: "ip4:192.0.2.0/24", Lookups: 1}
	}
	heloPass := func(se *smtpd.Envelope) {
		se.SPF = &spf.Outcome{Result: spf.Pass, Identity: "helo", Domain: "client.example.org", Lookups: 1}
	}
	for _, c := range []struct {
		name   string
		change func(*smtpd.Envelope)
		reply  bool
	}{
		{"dmarc pass, spf fail, another envelope sender", dmarcOnly, false},
		{"spf pass for the helo name only", heloPass, false},
		{"spf pass for mail from", spfPass, true},
		{"a login", signedIn, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			s := &sink{}
			e.agent.SetVacation(s)
			away(t, e, one, vacation.Response{Seq: 1, TextBody: str("mkvacation-away-text")})
			e.putWith(t, question, c.change, rcpt("one@example.com"))
			if n := e.agent.RunOnce(); n != 1 {
				t.Fatalf("%d delivered: %s", n, e.logs)
			}
			got := s.take()
			if c.reply != (len(got) == 1) {
				t.Fatalf("%d replies: %s", len(got), e.logs)
			}
			logs := e.logs.String()
			if !c.reply && !strings.Contains(logs, "not authenticated") {
				t.Fatalf("no skip logged: %s", logs)
			}
			if strings.Contains(logs, "victim@elsewhere.example") || strings.Contains(logs, "Are you there") || strings.Contains(logs, "mkvacation-away-text") {
				t.Fatalf("message text or address in the log: %s", logs)
			}
		})
	}
}

// The mail that never gets a reply, each for its reason, and a response that is off or out of its dates.
func TestVacationDoesNotReply(t *testing.T) {
	plain := question
	cases := []struct {
		name, msg string
		change    func(*smtpd.Envelope)
		reason    string
	}{
		{"not authenticated", plain, nil, "not authenticated"},
		{"null sender", plain, func(se *smtpd.Envelope) { se.Auth = "x@example.org"; se.From = smtpd.Path{Null: true} }, "null sender"},
		{"auto-submitted", "Auto-Submitted: auto-generated\r\n" + plain, signedIn, "Auto-Submitted"},
		{"precedence bulk", "Precedence: bulk\r\n" + plain, signedIn, "Precedence"},
		{"a list", "List-Id: <news.example.org>\r\n" + plain, signedIn, "List-Id"},
		{"a newsletter", "List-Unsubscribe: <https://example.org/u>\r\n" + plain, signedIn, "List-Unsubscribe"},
		{"suppressed", "X-Auto-Response-Suppress: OOF, DR\r\n" + plain, signedIn, "asked for no automatic reply"},
		{"not named", strings.Replace(plain, "To: one@example.com", "To: team@example.com", 1), signedIn, "not named"},
		{"a report", "From: x@example.org\r\nTo: one@example.com\r\nSubject: r\r\nContent-Type: multipart/report; report-type=delivery-status; boundary=b\r\n\r\n--b\r\n\r\nx\r\n--b--\r\n", signedIn, "a report"},
		{"a system sender", plain, func(se *smtpd.Envelope) { se.Auth = "x"; se.From = smtpd.Path{Local: "mailer-daemon", Domain: "example.org"} }, "system"},
		{"a list owner", plain, func(se *smtpd.Envelope) { se.Auth = "x"; se.From = smtpd.Path{Local: "news-request", Domain: "example.org"} }, "system"},
		{"itself", plain, func(se *smtpd.Envelope) { se.Auth = "x"; se.From = smtpd.Path{Local: "one+x", Domain: "example.com"} }, "mailbox itself"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			s := &sink{}
			e.agent.SetVacation(s)
			away(t, e, one, vacation.Response{Seq: 1})
			e.putWith(t, c.msg, c.change, rcpt("one@example.com"))
			if n := e.agent.RunOnce(); n != 1 {
				t.Fatalf("%d delivered: %s", n, e.logs)
			}
			if got := s.take(); len(got) != 0 {
				t.Fatalf("a reply: %s", got[0].Message)
			}
			if !strings.Contains(e.logs.String(), c.reason) {
				t.Fatalf("no %q in %s", c.reason, e.logs)
			}
		})
	}
	t.Run("off, before and after its dates", func(t *testing.T) {
		e := setup(t)
		s := &sink{}
		e.agent.SetVacation(s)
		if err := vacation.Save(e.store, one, vacation.Response{Seq: 1}); err != nil {
			t.Fatal(err)
		}
		e.putWith(t, question, signedIn, rcpt("one@example.com"))
		e.agent.RunOnce()
		from, to := e.now.Add(time.Hour), e.now.Add(48*time.Hour)
		away(t, e, one, vacation.Response{Seq: 2, FromDate: &from, ToDate: &to})
		e.putWith(t, question, signedIn, rcpt("one@example.com"))
		e.agent.RunOnce()
		e.now = to
		e.putWith(t, question, signedIn, rcpt("one@example.com"))
		e.agent.RunOnce()
		if got := s.take(); len(got) != 0 {
			t.Fatalf("%d replies", len(got))
		}
		e.now = from
		e.putWith(t, question, signedIn, rcpt("one@example.com"))
		e.agent.RunOnce()
		if got := s.take(); len(got) != 1 {
			t.Fatalf("%d replies within the dates", len(got))
		}
	})
}

// An SPF pass for the envelope sender counts as authenticated; Junk, a discarding rule and a forwarded copy get no
// reply; a recipient without a vacation response is not touched.
func TestVacationWithSPFJunkRulesAndForwards(t *testing.T) {
	e := setup(t)
	s := &sink{}
	e.agent.SetVacation(s)
	away(t, e, one, vacation.Response{Seq: 1, HTMLBody: str("<p>Away</p><p>Back <b>soon</b> &amp; well</p>")})
	e.putWith(t, question, func(se *smtpd.Envelope) {
		se.SPF = &spf.Outcome{Result: spf.Pass, Identity: "mailfrom", Domain: "example.org", Mechanism: "ip4:192.0.2.0/24", Lookups: 1}
	}, rcpt("one@example.com"), rcpt("two@example.com"))
	e.agent.RunOnce()
	got := s.take()
	if len(got) != 1 || got[0].Mailbox != one {
		t.Fatalf("%+v: %s", got, e.logs)
	}
	m := string(got[0].Message)
	if !strings.Contains(m, "multipart/alternative") || !strings.Contains(m, "Away\r\n\r\nBack soon & well") || !strings.Contains(m, "Content-Type: text/html") {
		t.Fatalf("%s", m)
	}

	// Junk: no reply
	away(t, e, one, vacation.Response{Seq: 2})
	e.putWith(t, question, func(se *smtpd.Envelope) {
		se.SPF = &spf.Outcome{Result: spf.Pass, Identity: "mailfrom", Domain: "example.org", Mechanism: "ip4:192.0.2.0/24", Lookups: 1}
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 60}, Outcome: spam.Tag, Recipients: []spam.Outcome{spam.Tag}}
	}, rcpt("one@example.com"))
	e.agent.RunOnce()
	// a rule that discards: no reply
	rulesFor(t, e, one, `if header :contains "subject" "question" { discard; }`)
	e.putWith(t, question, signedIn, rcpt("one@example.com"))
	e.agent.RunOnce()
	if got := s.take(); len(got) != 0 {
		t.Fatalf("%d replies: %s", len(got), e.logs)
	}
	// a copy forwarded by three's rule into one: no reply from one
	if err := vacation.Save(e.store, one, vacation.Response{Seq: 3, IsEnabled: true}); err != nil {
		t.Fatal(err)
	}
	rulesFor(t, e, one, `keep;`)
	e.res.set("three@example.com", three)
	rulesFor(t, e, three, `redirect "one@example.com";`)
	e.putWith(t, strings.Replace(question, "To: one@", "To: three@", 1), signedIn, rcpt("three@example.com"))
	e.agent.RunOnce()
	if got := s.take(); len(got) != 0 {
		t.Fatalf("a reply to a forwarded copy: %+v", got)
	}
	if len(folderMessages(t, e, one, "INBOX")) == 0 {
		t.Fatalf("the forwarded copy is not in one's Inbox: %s", e.logs)
	}
}

// A delivery repeated after a crash between the claim and the end of the entry answers no second time.
func TestVacationRepeatedDeliveryRepliesOnce(t *testing.T) {
	e := setup(t)
	s := &sink{}
	e.agent.SetVacation(s)
	away(t, e, one, vacation.Response{Seq: 1})
	// later@ has no mailbox yet: the entry stays in the spool after one@'s copy and its reply
	e.putWith(t, question, signedIn, rcpt("one@example.com"), rcpt("later@example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatalf("%d delivered", n)
	}
	e.res.set("later@example.com", two)
	e.now = e.now.Add(maxRetry)
	e.restart(t)
	e.agent.SetVacation(s)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := s.take(); len(got) != 1 {
		t.Fatalf("%d replies", len(got))
	}
}

// A vacation setting that cannot be read gives no reply and files the mail.
func TestVacationUnreadableSetting(t *testing.T) {
	e := setup(t)
	s := &sink{}
	e.agent.SetVacation(s)
	if err := e.store.WriteSetting(one, vacation.SettingName, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	e.putWith(t, question, signedIn, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered", n)
	}
	if len(s.take()) != 0 || !strings.Contains(e.logs.String(), "the vacation response is unreadable") {
		t.Fatalf("%s", e.logs)
	}
}
