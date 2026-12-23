// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/vacation"
)

// catchAllResolver is the test resolver whose domain post.example.com has mailbox one (one@example.com) as its
// catch-all, as the control plane answers it (#1704). down holds addresses that cannot be looked up now, suspended the
// tenants that are suspended (#1776).
type catchAllResolver struct {
	*resolver
	down      map[string]bool
	suspended map[string]bool
}

func (r catchAllResolver) ResolveCatchAll(rcpt string) (store.Mailbox, bool, bool, error) {
	rcpt = strings.ToLower(rcpt)
	if r.down[rcpt] {
		return store.Mailbox{}, false, false, errors.New("the control plane is away")
	}
	if mb, ok := r.resolver.Resolve(rcpt); ok {
		return mb, false, !r.suspended[mb.Tenant], nil
	}
	if strings.HasSuffix(rcpt, "@post.example.com") {
		return one, true, !r.suspended[one.Tenant], nil
	}
	return store.Mailbox{}, false, false, nil
}

func (r catchAllResolver) Resolve(rcpt string) (store.Mailbox, bool) {
	mb, _, ok, _ := r.ResolveCatchAll(rcpt)
	if !ok {
		return store.Mailbox{}, false
	}
	return mb, true
}

func (r catchAllResolver) MailboxAddress(rcpt string) string {
	switch mb, ok := r.Resolve(rcpt); {
	case ok && mb == one:
		return "one@example.com"
	case ok && mb == three:
		return "three@example.com"
	}
	return ""
}

// catching sets the test up with the catch-all, an alias hello@ and an alias hi@ of one@, and three@ of the same
// tenant; e.restart followed by e.rewire is a restarted daemon.
func catching(t *testing.T) (*env, catchAllResolver) {
	t.Helper()
	e := setup(t)
	e.res.set("hello@example.com", one)
	e.res.set("hi@example.com", one)
	e.res.set("three@example.com", three)
	r := catchAllResolver{resolver: e.res, down: map[string]bool{}, suspended: map[string]bool{}}
	e.rewire = func() {
		var err error
		if e.agent, err = New(e.spool, e.store, r, "mx.example.com", e.logger); err != nil {
			t.Fatal(err)
		}
		e.agent.now = func() time.Time { return e.now }
	}
	e.rewire()
	return e, r
}

// originals are the X-Original-To values of a mailbox's stored copies, sorted, each checked to be the second header
// line with the mailbox's own address below it.
func originals(t *testing.T, e *env, mb store.Mailbox, own string) string {
	t.Helper()
	var out []string
	for _, m := range e.mailbox(t, mb) {
		h := headLines(m, 3)
		to, ok := strings.CutPrefix(h[1], "X-Original-To: ")
		if !ok || h[2] != "Delivered-To: "+own {
			t.Fatalf("%q", h)
		}
		out = append(out, to)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// #1705 S3.2 and S3.3: a catch-all mailbox gets one copy per original recipient, each naming its own; the mailbox's
// own address and its aliases in the same mail still share one copy, and the same address twice is one recipient.
func TestACatchAllMailboxGetsOneCopyPerOriginalRecipient(t *testing.T) {
	e, _ := catching(t)
	e.put(t, msg, rcpt("aaa@post.example.com"), rcpt("bbb@post.example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := originals(t, e, one, "one@example.com"); got != "aaa@post.example.com bbb@post.example.com" {
		t.Fatal(got)
	}
	if n := len(folderMessages(t, e, one, "INBOX")); n != 2 {
		t.Fatalf("%d in the Inbox", n)
	}
	if strings.Contains(e.logs.String(), "@post.example.com") {
		t.Fatalf("the log shows an address: %s", e.logs)
	}

	e, _ = catching(t)
	e.put(t, msg, rcpt("hello@example.com"), rcpt("hi@example.com"))
	e.agent.RunOnce()
	if got := originals(t, e, one, "one@example.com"); got != "hello@example.com" {
		t.Fatalf("two aliases: %s", got)
	}

	// a catch-all address before the mailbox's own takes nothing from it
	e, _ = catching(t)
	e.put(t, msg, rcpt("aaa@post.example.com"), rcpt("one@example.com"), rcpt("AAA@post.example.com"), rcpt("hello@example.com"))
	e.agent.RunOnce()
	if got := originals(t, e, one, "one@example.com"); got != "aaa@post.example.com one@example.com" {
		t.Fatalf("mixed: %s", got)
	}
}

// crashing is a trace that ends the delivery at its first stored event, right after that copy was recorded.
type crashing struct{}

func (crashing) Record(ev trace.Event) {
	if ev.Name == trace.Stored {
		panic("crash")
	}
}

// #1705 S3.2: a crash between the two copies, or after the second one's file and before its record, and a delivery
// after the restart: exactly two.
func TestACrashBetweenCatchAllCopiesMakesEachOnce(t *testing.T) {
	e, _ := catching(t)
	id, _ := e.put(t, msg, rcpt("aaa@post.example.com"), rcpt("bbb@post.example.com"))
	e.agent.SetTrace(crashing{})
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no crash")
			}
		}()
		e.agent.RunOnce()
	}()
	if got := originals(t, e, one, "one@example.com"); got != "aaa@post.example.com" {
		t.Fatalf("at the crash: %s", got)
	}
	e.restart(t)
	e.rewire()
	// the second copy's file was written too, its record was not
	env, body, err := e.spool.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	prefix := Prefix(env, "bbb@post.example.com", "mx.example.com", Addressed{Original: "bbb@post.example.com", Mailbox: "one@example.com"})
	_, err = e.store.Deliver(one, store.DeliveryBlobID(catchAllRef(id, env.Recipients, 1), one), prefix, body)
	body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	if got := originals(t, e, one, "one@example.com"); got != "aaa@post.example.com bbb@post.example.com" {
		t.Fatal(got)
	}
	if n := len(folderMessages(t, e, one, "INBOX")); n != 2 || len(e.spool.Pending()) != 0 {
		t.Fatalf("%d in the Inbox, %d pending", n, len(e.spool.Pending()))
	}
}

// #1705: a recipient that cannot be looked up in the first attempt gets its copy in the next, whatever its place: the
// copies' references do not depend on who resolved.
func TestALateCatchAllRecipientIsNeitherSkippedNorDoubled(t *testing.T) {
	e, r := catching(t)
	r.down["aaa@post.example.com"] = true
	e.put(t, msg, rcpt("aaa@post.example.com"), rcpt("bbb@post.example.com"), rcpt("Aaa@post.example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("delivered without a recipient")
	}
	if got := originals(t, e, one, "one@example.com"); got != "bbb@post.example.com" {
		t.Fatal(got)
	}
	delete(r.down, "aaa@post.example.com")
	e.now = e.now.Add(61 * time.Second)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%s", e.logs)
	}
	if got := originals(t, e, one, "one@example.com"); got != "aaa@post.example.com bbb@post.example.com" {
		t.Fatal(got)
	}
}

// #1705 S3.4 and S3.8: tagged catch-all mail is filed into Junk with both fields, held mail is held once per original
// recipient, and the stored event says via: catch_all, which a copy for the mailbox's own address does not.
func TestCatchAllSpamAndItsTrace(t *testing.T) {
	outcome := func(score spam.Score, o spam.Outcome) func(*smtpd.Envelope) {
		return func(se *smtpd.Envelope) {
			se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: score, Hits: []spam.Hit{{Rule: "a", Score: score}}}, Outcome: o}
		}
	}
	e, _ := catching(t)
	m := &trace.Memory{}
	e.agent.SetTrace(m)
	_, tagged := e.putWith(t, msg, outcome(60, spam.Tag), rcpt("aaa@post.example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%s", e.logs)
	}
	if got := originals(t, e, one, "one@example.com"); got != "aaa@post.example.com" {
		t.Fatal(got)
	}
	if junk, inbox := folderMessages(t, e, one, "Junk"), folderMessages(t, e, one, "INBOX"); len(junk) != 1 || len(inbox) != 0 {
		t.Fatalf("Junk %d, Inbox %d", len(junk), len(inbox))
	}
	if ev := m.Events(tagged.TraceID); len(ev) != 1 || ev[0].Name != trace.Stored || ev[0].Data["via"] != "catch_all" || ev[0].Data["verdict"] != "tag" {
		t.Fatalf("%+v", ev)
	}

	id, held := e.putWith(t, msg, outcome(120, spam.Quarantine), rcpt("aaa@post.example.com"), rcpt("bbb@post.example.com"))
	e.agent.RunOnce()
	ev := m.Events(held.TraceID)
	if len(ev) != 2 || ev[0].Name != trace.Quarantined || ev[1].Name != trace.Quarantined || ev[0].Data["blob"] == ev[1].Data["blob"] {
		t.Fatalf("%+v", ev)
	}
	for i := range 2 {
		ref := catchAllRef(id, []string{"aaa@post.example.com", "bbb@post.example.com"}, i)
		if ok, err := e.store.Quarantined(one, store.DeliveryBlobID(ref, one)); !ok || err != nil {
			t.Fatalf("copy %d is not held: %v", i, err)
		}
	}

	_, own := e.put(t, msg, rcpt("one@example.com"), rcpt("ccc@post.example.com"))
	e.agent.RunOnce()
	ev = m.Events(own.TraceID)
	if len(ev) != 2 || ev[1].Data["via"] != "catch_all" {
		t.Fatalf("%+v", ev)
	}
	if _, has := ev[0].Data["via"]; has {
		t.Fatalf("the mailbox's own mail has a via: %+v", ev[0])
	}
}

// #1705 S3.7: a catch-all mailbox that is away answers nothing sent to its catch-all, and still answers mail to its
// own address.
func TestTheVacationResponseLeavesCatchAllMailAlone(t *testing.T) {
	e, _ := catching(t)
	s := &sink{}
	e.agent.SetVacation(s)
	away(t, e, one, vacation.Response{Seq: 1, TextBody: str("Back on Monday.")})
	e.putWith(t, question, signedIn, rcpt("aaa@post.example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%s", e.logs)
	}
	if got := s.take(); len(got) != 0 {
		t.Fatalf("a reply to catch-all mail: %+v", got)
	}
	e.putWith(t, question, signedIn, rcpt("bbb@post.example.com"), rcpt("one@example.com"))
	e.agent.RunOnce()
	if got := s.take(); len(got) != 1 || got[0].From != "one@example.com" {
		t.Fatalf("%+v", got)
	}
}

// #1705: a rule of the catch-all mailbox that forwards runs on each copy, and each forward is its own.
func TestARuleForwardsEachCatchAllCopy(t *testing.T) {
	e, _ := catching(t)
	rulesFor(t, e, one, `redirect "three@example.com";`)
	e.put(t, invoice, rcpt("aaa@post.example.com"), rcpt("bbb@post.example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%s", e.logs)
	}
	if got := originals(t, e, three, "three@example.com"); got != "aaa@post.example.com bbb@post.example.com" {
		t.Fatal(got)
	}
}
