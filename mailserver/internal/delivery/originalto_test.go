// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"io"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// addressingResolver is the test resolver that also knows each address's mailbox's own address, as the control
// plane's answer does (#1695): an alias answers its mailbox's address.
type addressingResolver struct {
	*resolver
	own map[string]string
}

func (r addressingResolver) MailboxAddress(rcpt string) string { return r.own[strings.ToLower(rcpt)] }

// addressing sets the test up with hello@example.com as an alias of one@ and three@example.com as a mailbox of one's
// tenant, each with its mailbox's own address.
func addressing(t *testing.T) *env {
	t.Helper()
	e := setup(t)
	e.res.set("hello@example.com", one)
	e.res.set("three@example.com", three)
	r := addressingResolver{resolver: e.res, own: map[string]string{
		"one@example.com": "one@example.com", "hello@example.com": "one@example.com",
		"two@example.com": "two@example.com", "three@example.com": "three@example.com",
	}}
	var err error
	if e.agent, err = New(e.spool, e.store, r, "mx.example.com", e.logger); err != nil {
		t.Fatal(err)
	}
	return e
}

// headLines are the first n lines of a stored copy.
func headLines(m string, n int) []string {
	lines := strings.SplitN(m, "\r\n", n+1)
	return lines[:min(n, len(lines))]
}

// #1695 S1.1 and S1.2: a copy for the mailbox's own address names it twice; a copy for an alias names the alias in
// X-Original-To and the mailbox in Delivered-To, as the second and third lines.
func TestEveryCopyNamesItsOriginalRecipient(t *testing.T) {
	e := addressing(t)
	e.put(t, msg, rcpt("two@example.com"))
	e.put(t, msg, rcpt("Hello@example.com"))
	if n := e.agent.RunOnce(); n != 2 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	got := e.mailbox(t, two)
	if len(got) != 1 {
		t.Fatalf("%d copies", len(got))
	}
	if h := headLines(got[0], 3); h[1] != "X-Original-To: two@example.com" || h[2] != "Delivered-To: two@example.com" {
		t.Fatalf("%q", h)
	}
	got = e.mailbox(t, one)
	if len(got) != 1 {
		t.Fatalf("%d copies", len(got))
	}
	if h := headLines(got[0], 3); h[0] != "Return-Path: <sender@example.org>" || h[1] != "X-Original-To: hello@example.com" || h[2] != "Delivered-To: one@example.com" {
		t.Fatalf("%q", h)
	}
	// the log names ids, never an address
	if strings.Contains(e.logs.String(), "hello@example.com") {
		t.Fatalf("the log shows an address: %s", e.logs)
	}
}

// #1695 S1.3: a quarantined copy holds both fields, and the copy released into the Inbox still has them.
func TestAReleasedCopyKeepsItsOriginalRecipient(t *testing.T) {
	e := addressing(t)
	id, _ := e.putWith(t, msg, func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 120, Hits: []spam.Hit{{Rule: "a", Score: 120}}}, Outcome: spam.Quarantine}
	}, rcpt("hello@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	blob := store.DeliveryBlobID(id, one)
	if held, err := e.store.Quarantined(one, blob); !held || err != nil {
		t.Fatalf("not held: %v", err)
	}
	if _, err := e.store.Release(one, blob); err != nil {
		t.Fatal(err)
	}
	r, err := e.store.OpenBlob(one, blob)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	r.Close()
	if h := headLines(string(b), 3); h[1] != "X-Original-To: hello@example.com" || h[2] != "Delivered-To: one@example.com" {
		t.Fatalf("%q", h)
	}
}

// #1695 S1.4: a copy a mail rule forwards from one@ to three@ names the original recipient and the receiving mailbox.
func TestAForwardedCopyNamesTheOriginalRecipientAndItsMailbox(t *testing.T) {
	e := addressing(t)
	rulesFor(t, e, one, `redirect "three@example.com";`)
	e.put(t, invoice, rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	got := e.mailbox(t, three)
	if len(got) != 1 {
		t.Fatalf("%d copies: %s", len(got), e.logs)
	}
	if h := headLines(got[0], 3); h[1] != "X-Original-To: one@example.com" || h[2] != "Delivered-To: three@example.com" || !strings.Contains(got[0], "\tfor <three@example.com>;") {
		t.Fatalf("%q", got[0])
	}
}

// #1695 S1.5: without the mailbox's own address (the mailbox-file mode, or a control plane before it) Delivered-To is
// the recipient address.
func TestDeliveredToFallsBackToTheRecipient(t *testing.T) {
	e := setup(t)
	e.res.set("hello@example.com", one)
	e.put(t, msg, rcpt("HELLO@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	got := e.mailbox(t, one)
	if len(got) != 1 {
		t.Fatalf("%d copies", len(got))
	}
	if h := headLines(got[0], 3); h[1] != "X-Original-To: hello@example.com" || h[2] != "Delivered-To: hello@example.com" {
		t.Fatalf("%q", h)
	}
}

// #1695 S1.8 (the owner's decision D-6): fields of the same names the sender wrote stay, below ours.
func TestTheSendersOwnFieldsStayBelowOurs(t *testing.T) {
	e := addressing(t)
	forged := "X-Original-To: other@example.com\r\nDelivered-To: other@example.com\r\n" + msg
	e.put(t, forged, rcpt("hello@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	got := e.mailbox(t, one)
	if len(got) != 1 {
		t.Fatalf("%d copies", len(got))
	}
	m := got[0]
	ours, theirs := strings.Index(m, "X-Original-To: hello@example.com\r\n"), strings.Index(m, "X-Original-To: other@example.com\r\n")
	if ours < 0 || theirs < 0 || ours > theirs || !strings.HasSuffix(m, forged) || strings.Count(m, "Delivered-To: ") != 2 {
		t.Fatalf("%q", m)
	}
	// the first address of the receiving domain in the header block is ours
	if first := strings.Index(m, "@example.com"); first != strings.Index(m, "hello@example.com")+len("hello") {
		t.Fatalf("not first: %q", m)
	}
}
