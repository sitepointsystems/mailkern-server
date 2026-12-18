// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/labels"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// three is a second mailbox of mailbox one's tenant; two is of another tenant.
var three = store.Mailbox{Tenant: one.Tenant, ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}

// rulesFor makes script the mailbox's active mail rules, as SieveScript/set does.
func rulesFor(t *testing.T, e *env, mb store.Mailbox, script string) {
	t.Helper()
	if err := sieve.Save(e.store, mb, sieve.Scripts{Seq: 1, Active: "S1", List: []sieve.Stored{{ID: "S1", Name: "rules", Content: script, Created: 1, Updated: 1}}}); err != nil {
		t.Fatal(err)
	}
}

// folderMessages are the messages of a mailbox's folder by name; nil when there is no such folder.
func folderMessages(t *testing.T, e *env, mb store.Mailbox, name string) []store.Message {
	t.Helper()
	h, err := e.store.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	fi, ok := h.FolderByName(name)
	if !ok {
		return nil
	}
	msgs, err := h.Messages(fi.ID)
	if err != nil {
		t.Fatal(err)
	}
	if msgs == nil {
		msgs = []store.Message{}
	}
	return msgs
}

const invoice = "From: billing@example.net\r\nTo: one@example.com\r\nSubject: Invoice 42\r\n\r\nPlease pay.\r\n"

// #835: a rule files the copy into a folder with its flags, and not into the Inbox.
func TestRuleFilesIntoAFolder(t *testing.T) {
	e := setup(t)
	h, err := e.store.Open(one)
	if err != nil {
		t.Fatal(err)
	}
	work, err := h.CreateFolder("Work")
	if err != nil {
		t.Fatal(err)
	}
	rulesFor(t, e, one, `require ["fileinto","imap4flags","mailboxid"];
if address :domain :is "from" "example.net" { fileinto :mailboxid "`+store.JMAPMailboxID(work.ID)+`" :flags ["\\Seen","$invoice"] "Renamed since"; }`)
	id, _ := e.put(t, invoice, rcpt("one@example.com"))
	e.put(t, msg, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 2 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	inWork, inbox := folderMessages(t, e, one, "Work"), folderMessages(t, e, one, "INBOX")
	if len(inWork) != 1 || len(inbox) != 1 {
		t.Fatalf("Work %d, Inbox %d: %s", len(inWork), len(inbox), e.logs)
	}
	if inWork[0].Flags != store.FlagSeen || len(inWork[0].Keywords) != 1 || inWork[0].Keywords[0] != "$invoice" {
		t.Fatalf("%+v", inWork[0])
	}
	if ok, _ := h.HasSpoolRef(work.ID, id); !ok {
		t.Fatal("no spool reference in Work")
	}
	if inWork[0].Blob != store.DeliveryBlobID(id, one) {
		t.Fatal("the first copy has not the delivery's blob id")
	}
	if !strings.Contains(e.logs.String(), `"msg":"mail rules applied"`) || !strings.Contains(e.logs.String(), `"actions":"fileinto"`) {
		t.Fatalf("%s", e.logs)
	}
}

// #1157 (labels, S4): a rule adds a label of the list to the incoming mail with addflag, and a later rule removes
// one with removeflag; the copy carries the labels left, as keywords, where it is kept and where it is filed.
func TestRulesAddAndRemoveLabels(t *testing.T) {
	e := setup(t)
	customers := labels.Label{ID: "cust0001", Name: "Customers/Example Net", Color: "blue"}
	review := labels.Label{ID: "revw0002", Name: "To review", Color: "red"}
	if err := labels.Save(e.store, one, labels.List{Version: 1, Seq: 1, Labels: []labels.Label{customers, review}}); err != nil {
		t.Fatal(err)
	}
	rulesFor(t, e, one, `require ["fileinto","copy","imap4flags"];
# rule: Label the customer
if address :domain :is "from" "example.net" { addflag ["`+customers.Keyword()+`", "`+review.Keyword()+`"]; }
# rule: Invoices need no review
if header :contains "subject" "invoice" { removeflag "`+review.Keyword()+`"; fileinto :copy "Bills"; }`)
	h, err := e.store.Open(one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.CreateFolder("Bills"); err != nil {
		t.Fatal(err)
	}
	e.put(t, invoice, rcpt("one@example.com"))
	e.put(t, strings.Replace(invoice, "Invoice 42", "Question", 1), rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 2 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	keywords := func(msgs []store.Message) map[string]bool {
		out := map[string]bool{}
		for _, m := range msgs {
			out[strings.Join(m.Keywords, " ")] = true
		}
		return out
	}
	inbox, bills := keywords(folderMessages(t, e, one, "INBOX")), keywords(folderMessages(t, e, one, "Bills"))
	both := customers.Keyword() + " " + review.Keyword()
	if len(inbox) != 2 || !inbox[customers.Keyword()] || !inbox[both] {
		t.Fatalf("Inbox keywords %v: %s", inbox, e.logs)
	}
	if len(bills) != 1 || !bills[customers.Keyword()] {
		t.Fatalf("Bills keywords %v", bills)
	}
}

// fileinto :copy keeps the Inbox copy, :create makes the folder, and a delivery repeated after a crash makes no
// copy twice.
func TestRuleCopiesAndRepeats(t *testing.T) {
	e := setup(t)
	rulesFor(t, e, one, `require ["fileinto","copy","mailbox"]; if header :contains "subject" "invoice" { fileinto :copy :create "Bills/2026"; }`)
	// the second recipient has no mailbox yet: the entry stays in the spool with one@'s copies made
	e.put(t, invoice, rcpt("one@example.com"), rcpt("later@example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatalf("%d delivered", n)
	}
	e.res.set("later@example.com", two)
	e.now = e.now.Add(maxRetry)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	bills, inbox := folderMessages(t, e, one, "Bills/2026"), folderMessages(t, e, one, "INBOX")
	if len(bills) != 1 || len(inbox) != 1 || bills[0].Blob == inbox[0].Blob {
		t.Fatalf("Bills %+v, Inbox %+v", bills, inbox)
	}
	if got := e.mailbox(t, one); len(got) != 2 {
		t.Fatalf("%d files", len(got))
	}
	if folderMessages(t, e, one, "Bills") == nil {
		t.Fatal("the parent folder was not made")
	}
}

// discard drops the copy, and says so in the log; the other recipients get theirs.
func TestRuleDiscards(t *testing.T) {
	e := setup(t)
	rulesFor(t, e, one, `if header :contains "subject" "invoice" { discard; }`)
	e.put(t, invoice, rcpt("one@example.com"), rcpt("two@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := e.mailbox(t, one); len(got) != 0 {
		t.Fatalf("one@ has %d", len(got))
	}
	if got := e.mailbox(t, two); len(got) != 1 {
		t.Fatalf("two@ has %d", len(got))
	}
	if len(e.spool.Pending()) != 0 || !strings.Contains(e.logs.String(), "message discarded by a mail rule") {
		t.Fatalf("%v %s", e.spool.Pending(), e.logs)
	}
}

// redirect forwards a copy to a mailbox of the same tenant, through that mailbox's rules, whose redirects are not
// followed: no loop. A redirect to another tenant is never done, and the message stays in the Inbox.
func TestRuleRedirectsWithinTheTenantOnly(t *testing.T) {
	e := setup(t)
	e.res.set("three@example.com", three)
	rulesFor(t, e, one, `require "copy"; redirect "three@example.com"; redirect :copy "two@example.com";`)
	rulesFor(t, e, three, `require ["fileinto","mailbox"]; redirect "one@example.com"; fileinto :create "Forwarded";`)
	id, _ := e.put(t, invoice, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	// one@: the redirect to two@ (another tenant) was not done, so the message stays in its Inbox
	if got := folderMessages(t, e, one, "INBOX"); len(got) != 1 {
		t.Fatalf("one@'s Inbox: %+v", got)
	}
	if got := e.mailbox(t, two); len(got) != 0 {
		t.Fatalf("another tenant got %d", len(got))
	}
	// three@: the forwarded copy went through its rules: Forwarded, and the Inbox for the redirect not followed
	fwd, inbox := folderMessages(t, e, three, "Forwarded"), folderMessages(t, e, three, "INBOX")
	if len(fwd) != 1 || len(inbox) != 1 {
		t.Fatalf("three@: Forwarded %+v, Inbox %+v: %s", fwd, inbox, e.logs)
	}
	files := e.mailbox(t, three)
	if len(files) != 2 || !strings.Contains(files[0], "\tfor <three@example.com>;") || !strings.HasSuffix(files[0], invoice) {
		t.Fatalf("%q", files)
	}
	h, _ := e.store.Open(three)
	if ok, _ := h.HasSpoolRef(h.Inbox(), forwardRef(id, one)); !ok {
		t.Fatal("the forwarded copy has no spool reference")
	}
	logs := e.logs.String()
	for _, want := range []string{"the address is not of the same tenant", "a forwarded copy is not forwarded again", "message forwarded by a mail rule"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("no %q in %s", want, logs)
		}
	}
	if st := e.agent.Status(); st.Copies != 3 {
		t.Fatalf("%+v", st)
	}
}

// A mailbox the message is addressed to gets its own copy only, not a forwarded one too; an address without a
// mailbox keeps the message in the Inbox.
func TestRuleRedirectToARecipientOrNobody(t *testing.T) {
	e := setup(t)
	e.res.set("three@example.com", three)
	rulesFor(t, e, one, `redirect "three@example.com";`)
	e.put(t, invoice, rcpt("one@example.com"), rcpt("three@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if a, b := e.mailbox(t, one), e.mailbox(t, three); len(a) != 0 || len(b) != 1 {
		t.Fatalf("one@ %d, three@ %d", len(a), len(b))
	}

	rulesFor(t, e, one, `redirect "nobody@example.com";`)
	e.put(t, invoice, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := folderMessages(t, e, one, "INBOX"); len(got) != 1 || !strings.Contains(e.logs.String(), "no mailbox has the address") {
		t.Fatalf("%+v %s", got, e.logs)
	}
}

// Rules that cannot be used never lose a message: a damaged setting, a script that does not compile, a run past its
// limits and a folder that is not there all file into the Inbox.
func TestRulesThatFailDeliverToTheInbox(t *testing.T) {
	e := setup(t)
	cases := []struct {
		name, log string
		set       func()
	}{
		{"damaged", "mail rules unreadable", func() {
			if err := e.store.WriteSetting(one, sieve.SettingName, []byte("{not json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"does not compile", "mail rules do not compile", func() { rulesFor(t, e, one, `fileinto "Work";`) }},
		{"too many redirects", "mail rules failed", func() {
			rulesFor(t, e, one, `require "copy"; redirect :copy "a@example.com"; redirect :copy "b@example.com"; redirect :copy "c@example.com"; redirect :copy "d@example.com"; redirect :copy "e@example.com";`)
		}},
		{"no folder", "a mail rule's folder is not there", func() { rulesFor(t, e, one, `require "fileinto"; fileinto "Nope";`) }},
	}
	for i, c := range cases {
		c.set()
		e.put(t, invoice, rcpt("one@example.com"))
		if n := e.agent.RunOnce(); n != 1 {
			t.Fatalf("%s: %d delivered: %s", c.name, n, e.logs)
		}
		if got := folderMessages(t, e, one, "INBOX"); len(got) != i+1 || !strings.Contains(e.logs.String(), c.log) {
			t.Fatalf("%s: %d in the Inbox: %s", c.name, len(got), e.logs)
		}
	}
	if folderMessages(t, e, one, "Nope") != nil {
		t.Fatal("a folder was made without :create")
	}
}

// #835 fix: a rule that panics never ends the process. The copy goes to the Inbox, the panic is logged with the
// script's id but not its text, and the spool entry is removed, so the message cannot crash mk-mail again.
func TestRulesThatPanicDeliverToTheInbox(t *testing.T) {
	e := setup(t)
	rulesFor(t, e, one, `require "fileinto"; if header :contains "subject" "mkrule-secret-word" { fileinto "Work"; }`)
	run := runScript
	runScript = func(*sieve.Script, *sieve.Mail, sieve.Context) (sieve.Result, error) { panic("rule bug") }
	t.Cleanup(func() { runScript = run })
	e.put(t, invoice, rcpt("one@example.com"), rcpt("two@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := folderMessages(t, e, one, "INBOX"); len(got) != 1 {
		t.Fatalf("%d in one@'s Inbox: %s", len(got), e.logs)
	}
	if got := e.mailbox(t, two); len(got) != 1 {
		t.Fatalf("two@ has %d", len(got))
	}
	logs := e.logs.String()
	if len(e.spool.Pending()) != 0 || !strings.Contains(logs, "mail rules panicked; the message goes to the Inbox") || !strings.Contains(logs, `"script":"S1"`) {
		t.Fatalf("%v %s", e.spool.Pending(), logs)
	}
	if strings.Contains(logs, "mkrule-secret-word") {
		t.Fatal("the script's text was logged")
	}
}

// The message that made the sieve body test panic before the fix (a Kelvin sign before a tag in an html part) is
// delivered by the real rules, and the rule sees the html part's text.
func TestRulesOnHTMLWithShorterLowerCase(t *testing.T) {
	e := setup(t)
	if _, err := mustOpen(t, e, one).CreateFolder("Work"); err != nil {
		t.Fatal(err)
	}
	rulesFor(t, e, one, `require ["body","fileinto"]; if body :text :contains "pay now" { fileinto "Work"; }`)
	html := "From: billing@example.net\r\nTo: one@example.com\r\nSubject: x\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n" +
		// the shorter lower cases come just before the last tag, so the old lower-cased copy ended before the offset
		"Content-Transfer-Encoding: 8bit\r\n\r\n<b>pay now</b>KK<i>"
	e.put(t, html, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := folderMessages(t, e, one, "Work"); len(got) != 1 || strings.Contains(e.logs.String(), "panicked") {
		t.Fatalf("%d in Work: %s", len(got), e.logs)
	}
}

func mustOpen(t *testing.T, e *env, mb store.Mailbox) *store.Handle {
	t.Helper()
	h, err := e.store.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Mail the spam filter puts in Junk stays there: the rules run on Inbox mail only. An inactive script does nothing.
func TestRulesSkipJunkAndInactiveScripts(t *testing.T) {
	e := setup(t)
	rulesFor(t, e, one, `require "fileinto"; fileinto "Archive";`)
	e.putWith(t, invoice, func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 60}, Outcome: spam.Tag}
	}, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if j, a := folderMessages(t, e, one, "Junk"), folderMessages(t, e, one, "Archive"); len(j) != 1 || len(a) != 0 {
		t.Fatalf("Junk %d, Archive %d", len(j), len(a))
	}
	if err := sieve.Save(e.store, one, sieve.Scripts{Seq: 2, List: []sieve.Stored{{ID: "S1", Name: "rules", Content: `require "fileinto"; fileinto "Archive";`}}}); err != nil {
		t.Fatal(err)
	}
	e.put(t, invoice, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := folderMessages(t, e, one, "INBOX"); len(got) != 1 {
		t.Fatalf("Inbox %d", len(got))
	}
}

// The rules read the message as it is stored: our own header fields too.
func TestRulesSeeOurHeaderFields(t *testing.T) {
	e := setup(t)
	rulesFor(t, e, one, `require "fileinto"; if header :contains "received" "by mx.example.com (Mailkern)" { fileinto "Archive"; }`)
	e.put(t, invoice, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := folderMessages(t, e, one, "Archive"); len(got) != 1 {
		t.Fatalf("Archive %d: %s", len(got), e.logs)
	}
}

// #1306 (subscriptions, S4): the rule the webmail writes for "archive this sender's future mail" (docs/JMAP-RULES.md)
// files the sender's new mail into Archive by its id, and no one else's; with the rule taken out again, the
// sender's mail comes to the Inbox.
func TestRuleArchivesASender(t *testing.T) {
	e := setup(t)
	h := mustOpen(t, e, one)
	archive := ""
	for _, f := range h.Folders() {
		if f.Role == "archive" {
			archive = store.JMAPMailboxID(f.ID)
		}
	}
	if archive == "" {
		t.Fatal("no Archive")
	}
	news := "From: \"Shop\" <Shop@Example.net>\r\nTo: one@example.com\r\nSubject: This week\r\nList-Unsubscribe: <https://example.net/leave>\r\n\r\nOffers.\r\n"
	rulesFor(t, e, one, `require ["fileinto","mailboxid"];
# Mailkern webmail rules v1
# rule: Archive shop@example.net (subscriptions)
if address :is "from" "shop@example.net" { fileinto :mailboxid "`+archive+`" "Archive"; stop; }`)
	e.put(t, news, rcpt("one@example.com"))
	e.put(t, msg, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 2 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if a, in := folderMessages(t, e, one, "Archive"), folderMessages(t, e, one, "INBOX"); len(a) != 1 || len(in) != 1 {
		t.Fatalf("Archive %d, Inbox %d: %s", len(a), len(in), e.logs)
	}

	rulesFor(t, e, one, `require ["fileinto","mailboxid"];
# Mailkern webmail rules v1
`)
	e.put(t, news, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if a, in := folderMessages(t, e, one, "Archive"), folderMessages(t, e, one, "INBOX"); len(a) != 1 || len(in) != 2 {
		t.Fatalf("after the undo: Archive %d, Inbox %d", len(a), len(in))
	}
}
