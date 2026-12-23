// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// forwardingResolver is the catch-all test's resolver (hello@ and hi@ are aliases of one@example.com, and
// post.example.com has it as its catch-all) whose mailbox one forwards its mail outside.
type forwardingResolver struct {
	catchAllResolver
	to   *string
	away *bool
}

func (r forwardingResolver) ForwardOf(rcpt string) (string, []string, bool) {
	if *r.away {
		return "", nil, false
	}
	if mb, caught, ok, _ := r.ResolveCatchAll(rcpt); !ok || caught || mb != one {
		return "", nil, ok
	}
	return *r.to, []string{"one@example.com", "hello@example.com", "hi@example.com"}, true
}

// forwardQueue is a real forward spool; after runs once a forward was put into it.
type forwardQueue struct {
	*spool.Forward
	after func()
	err   error
}

func (q *forwardQueue) Queue(e spool.ForwardEntry, fields, msg []byte) (bool, error) {
	if q.err != nil {
		return false, q.err
	}
	_, err := q.Put(e, fields, msg)
	if q.after != nil {
		q.after()
	}
	return err == nil, err
}

type outsideBench struct {
	*env
	to    string
	away  bool
	queue *forwardQueue
	trace *trace.Memory
}

func forwarding(t *testing.T) *outsideBench {
	t.Helper()
	e, r := catching(t)
	b := &outsideBench{env: e, to: "Box@in.example.net", trace: &trace.Memory{}}
	b.rewire = func() {
		var err error
		if b.agent, err = New(b.spool, b.store, forwardingResolver{r, &b.to, &b.away}, "mx.example.com", b.logger); err != nil {
			t.Fatal(err)
		}
		b.agent.now = func() time.Time { return b.now }
		b.agent.SetTrace(b.trace)
		sp, err := spool.NewForward(spool.DefaultForwardConfig(filepath.Join(b.dir, "spool", "forward")), b.logger)
		if err != nil {
			t.Fatal(err)
		}
		b.queue = &forwardQueue{Forward: sp}
		b.agent.SetForwards(b.queue)
	}
	b.rewire()
	return b
}

// waiting are the forwards' messages, oldest first.
func (b *outsideBench) waiting(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range b.queue.Entries() {
		m, err := b.queue.Read(e.ID)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(m))
	}
	return out
}

func (b *outsideBench) deliverOne(t *testing.T, m string, change func(*smtpd.Envelope), rcpts ...string) *smtpd.Envelope {
	t.Helper()
	var paths []smtpd.Path
	for _, r := range rcpts {
		paths = append(paths, rcpt(r))
	}
	_, se := b.putWith(t, m, change, paths...)
	if n := b.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, b.logs)
	}
	return se
}

func (b *outsideBench) forwardEvents(id string) []trace.Event {
	var out []trace.Event
	for _, e := range b.trace.Events(id) {
		if strings.HasPrefix(e.Name, "forward_") {
			out = append(out, e)
		}
	}
	return out
}

// #1755: mail to the mailbox or an alias is queued once, as received behind our three fields, and the copy is filed.
func TestAMailboxsMailIsQueuedForItsOutsideAddress(t *testing.T) {
	b := forwarding(t)
	se := b.deliverOne(t, msg, nil, "hello@example.com", "one@example.com", "two@example.com")
	got := b.waiting(t)
	if len(got) != 1 || !strings.HasSuffix(got[0], "\r\n"+msg) {
		t.Fatalf("%q", got)
	}
	head := strings.TrimSuffix(got[0], msg)
	if !strings.HasPrefix(head, "X-Original-To: hello@example.com\r\nDelivered-To: one@example.com\r\nReceived: from client.example.org") ||
		strings.Count(head, "\r\n") != 5 || strings.Contains(head, "Return-Path") {
		t.Fatalf("%q", head)
	}
	e := b.queue.Entries()[0]
	if e.From != "sender@example.org" || e.Domain != "in.example.net" || e.Mailbox != "one@example.com" || e.StoreMailbox != one.ID || e.StoreTenant != one.Tenant || e.TraceID != se.TraceID {
		t.Fatalf("%+v", e)
	}
	if len(b.mailbox(t, one)) != 1 || len(b.mailbox(t, two)) != 1 {
		t.Fatal("a mailbox has no copy")
	}
	ev := b.forwardEvents(se.TraceID)
	if len(ev) != 1 || ev[0].Name != trace.ForwardQueued || ev[0].Address != "Box@in.example.net" || ev[0].Tenant != one.Tenant || ev[0].Data["domain"] != "in.example.net" ||
		ev[0].Data["size"] != int64(len(got[0])) || ev[0].Seq != trace.ForwardSeq(0, 0) {
		t.Fatalf("%+v", ev)
	}
	if strings.Contains(strings.ToLower(b.logs.String()), "box@") {
		t.Fatalf("the log shows the address: %s", b.logs)
	}

	// the null sender stays empty
	b.deliverOne(t, msg, func(se *smtpd.Envelope) { se.From = smtpd.Path{Null: true} }, "one@example.com")
	if es := b.queue.Entries(); len(es) != 2 || es[0].From == es[1].From {
		t.Fatalf("%+v", es)
	}
}

// #1755, decisions 2 and 4: spam, held and catch-all copies, and those a rule forwarded, are not forwarded; a rule that
// discards the mailbox's own copy does not stop the forward.
func TestWhatIsNotForwarded(t *testing.T) {
	b := forwarding(t)
	judged := func(o spam.Outcome) func(*smtpd.Envelope) {
		return func(se *smtpd.Envelope) {
			se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 80, Hits: []spam.Hit{{Rule: "a", Score: 80}}}, Outcome: o}
		}
	}
	b.deliverOne(t, msg, judged(spam.Tag), "one@example.com")
	b.deliverOne(t, msg, judged(spam.Quarantine), "one@example.com")
	b.deliverOne(t, msg, nil, "anything@post.example.com")
	b.deliverOne(t, msg, nil, "two@example.com")
	rulesFor(t, b.env, three, `redirect "one@example.com";`)
	b.deliverOne(t, msg, nil, "three@example.com")
	if n := len(folderMessages(t, b.env, one, "INBOX")); n != 2 { // the catch-all's and the rule's
		t.Fatalf("%d in the Inbox: %s", n, b.logs)
	}
	if got := b.waiting(t); len(got) != 0 {
		t.Fatalf("%q", got)
	}
	b.to = ""
	b.deliverOne(t, msg, nil, "one@example.com")
	if got := b.waiting(t); len(got) != 0 {
		t.Fatalf("without an address: %q", got)
	}
	b.to = "box@in.example.net"
	rulesFor(t, b.env, one, `discard;`)
	b.deliverOne(t, msg, nil, "one@example.com")
	if got := b.waiting(t); len(got) != 1 {
		t.Fatalf("%d after a rule that discards", len(got))
	}
}

// #1755, decision 8: what would loop is skipped, the trace says why, and the mailbox has its copy.
func TestAForwardThatWouldLoopIsSkipped(t *testing.T) {
	hop := "Received: from a.example.net by b.example.net; Sat, 05 Dec 2026 10:00:00 +0000\r\n"
	for name, c := range map[string]struct{ msg, why string }{
		"its own address":  {"From: \"The team\" <One@Example.com>\r\nSubject: x\r\n\r\nx\r\n", skippedOwnAddress},
		"an alias, folded": {"Subject: x\r\nFrom: The team\r\n <hi@example.com>\r\n\r\nx\r\n", skippedOwnAddress},
		"delivered before": {"delivered-to: One@example.com\r\n" + msg, skippedDelivered},
		"25 servers":       {strings.Repeat(hop, 25) + msg, skippedHops},
		"24 servers":       {strings.Repeat(hop, 24) + msg, ""},
		"another mailbox":  {"Delivered-To: other@example.com\r\n" + msg, ""},
		"only in the body": {msg + "Delivered-To: one@example.com\r\nFrom: one@example.com\r\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := forwarding(t)
			se := b.deliverOne(t, c.msg, nil, "one@example.com")
			ev := b.forwardEvents(se.TraceID)
			if len(ev) != 1 || len(b.mailbox(t, one)) != 1 {
				t.Fatalf("%+v", ev)
			}
			if c.why == "" {
				if ev[0].Name != trace.ForwardQueued || len(b.waiting(t)) != 1 {
					t.Fatalf("%+v", ev)
				}
			} else if ev[0].Name != trace.ForwardSkipped || ev[0].Data["reason"] != c.why || len(b.waiting(t)) != 0 {
				t.Fatalf("%+v", ev)
			}
		})
	}
}

// #1755: a crash after the forward was queued and before the copy was filed: one forward and one copy, also when the
// forward was sent before the delivery is repeated.
func TestACrashBetweenTheForwardAndTheCopy(t *testing.T) {
	for _, sent := range []bool{false, true} {
		b := forwarding(t)
		b.queue.after = func() { panic("crash") }
		b.put(t, msg, rcpt("one@example.com"))
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("no crash")
				}
			}()
			b.agent.RunOnce()
		}()
		if len(b.mailbox(t, one)) != 0 || len(b.waiting(t)) != 1 {
			t.Fatal("not between the two")
		}
		b.restart(t)
		b.rewire()
		want := 1
		if sent {
			if err := b.queue.Remove(b.queue.Entries()[0].ID); err != nil {
				t.Fatal(err)
			}
			want = 0
		}
		if n := b.agent.RunOnce(); n != 1 {
			t.Fatalf("%d delivered: %s", n, b.logs)
		}
		if got := len(b.waiting(t)); got != want || len(b.mailbox(t, one)) != 1 {
			t.Fatalf("sent %v: %d forwards, %d copies", sent, got, len(b.mailbox(t, one)))
		}
	}
}

// #1755, decision 9: while the forward cannot be queued, or it cannot be told whether there is one, the mail waits in
// the inbound spool; another recipient's copy does not.
func TestTheDeliveryWaitsForTheForwardSpool(t *testing.T) {
	b := forwarding(t)
	b.queue.err = spool.ErrForwardFull
	b.put(t, msg, rcpt("one@example.com"), rcpt("two@example.com"))
	if n := b.agent.RunOnce(); n != 0 || len(b.mailbox(t, one)) != 0 || len(b.mailbox(t, two)) != 1 {
		t.Fatalf("%d delivered", n)
	}
	b.queue.err, b.away = nil, true
	b.now = b.now.Add(firstRetry)
	if n := b.agent.RunOnce(); n != 0 || len(b.mailbox(t, one)) != 0 || !errors.Is(b.agent.deliver(b.spool.Pending()[0]), errForwardUnknown) {
		t.Fatalf("%d delivered", n)
	}
	b.away = false
	b.now = b.now.Add(maxRetry)
	if n := b.agent.RunOnce(); n != 1 || len(b.mailbox(t, one)) != 1 || len(b.mailbox(t, two)) != 1 || len(b.waiting(t)) != 1 {
		t.Fatalf("%d delivered: %s", n, b.logs)
	}
}
