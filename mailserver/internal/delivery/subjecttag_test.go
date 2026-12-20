// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

func TestTagSubject(t *testing.T) {
	long := strings.Repeat("x", 5000)
	cases := []struct{ name, in, want string }{
		{"plain", "From: a@example.org\r\nSubject: hello\r\n\r\nHi.\r\n", "From: a@example.org\r\nSubject: [SPAM] hello\r\n\r\nHi.\r\n"},
		{"case and spacing", "subject:   hello\r\n\r\nx", "subject: [SPAM] hello\r\n\r\nx"},
		{"already tagged", "Subject: [SPAM] hello\r\n\r\nx", "Subject: [SPAM] hello\r\n\r\nx"},
		{"empty", "Subject:\r\n\r\nx", "Subject: [SPAM]\r\n\r\nx"},
		{"folded", "Subject:\r\n hello\r\n there\r\n\r\nx", "Subject: [SPAM]\r\n hello\r\n there\r\n\r\nx"},
		{"encoded word", "Subject: =?utf-8?q?h=C3=A9llo?=\r\n\r\nx", "Subject: [SPAM] =?utf-8?q?h=C3=A9llo?=\r\n\r\nx"},
		{"only the first", "Subject: a\r\nSubject: b\r\n\r\nx", "Subject: [SPAM] a\r\nSubject: b\r\n\r\nx"},
		{"no subject", "From: a@example.org\r\n\r\nSubject: in the body\r\n", "From: a@example.org\r\nSubject: [SPAM]\r\n\r\nSubject: in the body\r\n"},
		{"bare LF", "Subject: hello\n\nx", "Subject: [SPAM] hello\n\nx"},
		{"no end of header", "Subject-Line: x\r\nFrom: a@example.org", "Subject-Line: x\r\nFrom: a@example.org"},
		{"a long line before", "X-Long: " + long + "\r\nSubject: hi\r\n\r\nx", "X-Long: " + long + "\r\nSubject: [SPAM] hi\r\n\r\nx"},
		{"a long line ending like a field", "X-Long: " + long + "subject: no\r\n\r\nx", "X-Long: " + long + "subject: no\r\nSubject: [SPAM]\r\n\r\nx"},
	}
	for _, tc := range cases {
		r, added := tagSubject(strings.NewReader(tc.in), "[SPAM]")
		got, err := io.ReadAll(r)
		if err != nil || string(got) != tc.want || added != int64(len(tc.want)-len(tc.in)) {
			t.Errorf("%s: %q (+%d) %v", tc.name, got, added, err)
		}
		if added > tagRoom("[SPAM]") {
			t.Errorf("%s: %d more than the room", tc.name, added)
		}
	}
}

func TestTagSubjectLeavesAHugeHeaderAlone(t *testing.T) {
	in := "X-Big: " + strings.Repeat("y", maxTaggedHeader) + "\r\nSubject: hi\r\n\r\nx"
	r, added := tagSubject(strings.NewReader(in), "[SPAM]")
	got, _ := io.ReadAll(r)
	if string(got) != in || added != 0 {
		t.Fatalf("changed: +%d", added)
	}
}

func TestTagSubjectPassesAReadError(t *testing.T) {
	broken := io.MultiReader(strings.NewReader("Subject"), errReader{errCorrupt})
	r, _ := tagSubject(broken, "[SPAM]")
	if _, err := io.ReadAll(r); !errors.Is(err, errCorrupt) {
		t.Fatalf("%v", err)
	}
}

// taggingResolver is the test resolver with a subject tag per recipient.
type taggingResolver struct {
	*resolver
	tags map[string]string
}

func (r taggingResolver) SubjectTag(rcpt string) string { return r.tags[strings.ToLower(rcpt)] }

func TestATaggedCopyGetsItsTenantsSubjectTag(t *testing.T) {
	e := setup(t)
	var err error
	tagger := taggingResolver{resolver: e.res, tags: map[string]string{"one@example.com": "[SPAM]"}}
	if e.agent, err = New(e.spool, e.store, tagger, "mx.example.com", e.logger); err != nil {
		t.Fatal(err)
	}
	judged := func(o spam.Outcome) func(*smtpd.Envelope) {
		return func(se *smtpd.Envelope) {
			se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 60, Hits: []spam.Hit{{Rule: "date_missing", Score: 60}}}, Outcome: o}
		}
	}
	// a tagged message to one (whose tenant tags) and two (whose tenant does not), then an accepted one to one
	e.putWith(t, msg, judged(spam.Tag), rcpt("one@example.com"), rcpt("two@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	e.putWith(t, msg, judged(spam.Accept), rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	var tagged, accepted int
	for _, m := range e.mailbox(t, one) {
		switch {
		case strings.Contains(m, "\r\nSubject: [SPAM] hello\r\n") && strings.Contains(m, "X-Mailkern-Spam: yes"):
			tagged++
		case strings.Contains(m, "\r\nSubject: hello\r\n") && strings.Contains(m, "X-Mailkern-Spam: no"):
			accepted++
		default:
			t.Fatalf("%q", m)
		}
	}
	if tagged != 1 || accepted != 1 {
		t.Fatalf("tagged %d accepted %d", tagged, accepted)
	}
	for _, m := range e.mailbox(t, two) {
		if !strings.Contains(m, "\r\nSubject: hello\r\n") {
			t.Fatalf("two's copy was tagged: %q", m)
		}
	}
}
