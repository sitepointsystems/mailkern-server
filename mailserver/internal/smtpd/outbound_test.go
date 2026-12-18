package smtpd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// fakeOutbound records what it relays and answers with err.
type fakeOutbound struct {
	mu   sync.Mutex
	msgs []OutboundMessage
	err  error
}

func (f *fakeOutbound) Relay(_ context.Context, m OutboundMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.Message = bytes.Clone(m.Message)
	f.msgs = append(f.msgs, m)
	return f.err
}

// outboundSession is a logged-in 587 session on a server with an Outbound.
func outboundSession(t *testing.T, out *fakeOutbound) (*submitServer, *client) {
	t.Helper()
	s := newSubmitServer(t, false, nil)
	s.SetOutbound(out)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	return s, c
}

const outboundBody = "From: known@example.com\r\nTo: friend@example.net\r\nSubject: hi\r\n\r\nHello.\r\n"

func TestOutboundOnly(t *testing.T) {
	out := &fakeOutbound{}
	s, c := outboundSession(t, out)
	c.cmd("MAIL FROM:<Known@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250) // a repeat is kept once
	c.cmd("RCPT TO:<second@example.org>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	c.expect(250, "queued as")
	c.cmd("QUIT", 221)
	if opened, _, _ := s.del.counts(); opened != 0 {
		t.Fatalf("a local delivery was opened for outside recipients only: %d", opened)
	}
	if len(out.msgs) != 1 {
		t.Fatalf("%d relayed", len(out.msgs))
	}
	m := out.msgs[0]
	if m.Account != submitUser || m.From != "known@example.com" || strings.Join(m.To, ",") != "friend@example.net,second@example.org" || !strings.HasPrefix(m.TraceID, "tr_") {
		t.Fatalf("%+v", m)
	}
	// The message as the header fixer left it: Date and Message-ID added.
	msg := string(m.Message)
	if !strings.HasPrefix(msg, "Date: ") || !strings.Contains(msg, "Message-ID: <"+m.TraceID+"@"+testHost+">\r\n") || !strings.HasSuffix(msg, outboundBody) {
		t.Fatalf("%q", msg)
	}
	if s.Counters()[CountRelayed] != 1 {
		t.Fatalf("counters %v", s.Counters())
	}
	if strings.Contains(s.logs.String(), "Hello.") {
		t.Fatal("the message reached the log")
	}
}

func TestOutboundMixed(t *testing.T) {
	out := &fakeOutbound{}
	s, c := outboundSession(t, out)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	c.expect(250)
	if len(out.msgs) != 1 || len(s.del.messages) != 1 {
		t.Fatalf("relayed %d, delivered %d", len(out.msgs), len(s.del.messages))
	}
	env := s.del.envs[0]
	if len(env.Recipients) != 1 || env.Recipients[0].Address() != "other@example.com" || len(env.Outbound) != 1 {
		t.Fatalf("envelope %+v", env)
	}
	if !bytes.Equal(out.msgs[0].Message, s.del.messages[0]) {
		t.Fatal("the local copy and the relayed one differ")
	}
}

func TestOutboundRefusedDeliversNothing(t *testing.T) {
	out := &fakeOutbound{err: Reply{550, "5.7.1", "Not sent: the domain is not verified"}}
	s, c := outboundSession(t, out)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	c.expect(550, "5.7.1", "not verified", "(trace tr_")
	if _, committed, aborted := s.del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d, aborted %d", committed, aborted)
	}
	if s.Counters()[CountRelayRefused] != 1 {
		t.Fatalf("counters %v", s.Counters())
	}
	// Any other error is 451, and the session goes on.
	out.err = errors.New("the control plane is down")
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	c.expect(451, "4.3.0")
}

func TestOutboundLocalCopyFails(t *testing.T) {
	out := &fakeOutbound{}
	s, c := outboundSession(t, out)
	s.del.commitErr = errors.New("the spool is full")
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	c.expect(451)
	if len(out.msgs) != 1 || !strings.Contains(s.logs.String(), "smtp local copy failed after the message was handed") {
		t.Fatalf("relayed %d; log %s", len(out.msgs), s.logs.String())
	}
}

func TestOutboundLimits(t *testing.T) {
	out := &fakeOutbound{}
	s, c := outboundSession(t, out)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	for i := range MaxOutboundRecipients {
		c.cmd(fmt.Sprintf("RCPT TO:<r%d@example.net>", i), 250)
	}
	c.cmd("RCPT TO:<one-more@example.net>", 452, "4.5.3")
	c.cmd("RCPT TO:<other@example.com>", 250) // a local one still fits
	c.cmd("RSET", 250)

	// Declared too large: refused at DATA, before the message.
	c.cmd(fmt.Sprintf("MAIL FROM:<known@example.com> SIZE=%d", MaxOutboundBytes+1), 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 552, "5.3.4")

	// Too large when sent: refused at the end, nothing relayed or delivered.
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<other@example.com>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody)
	line := strings.Repeat("x", 998) + "\r\n"
	for range MaxOutboundBytes/len(line) + 1 {
		c.send(line)
	}
	c.send(".\r\n")
	c.expect(552, "5.3.4", "other domains")
	if _, committed, _ := s.del.counts(); committed != 0 || len(out.msgs) != 0 {
		t.Fatalf("committed %d, relayed %d", committed, len(out.msgs))
	}
	if s.Counters()[CountOutboundLarge] != 2 {
		t.Fatalf("counters %v", s.Counters())
	}
}
