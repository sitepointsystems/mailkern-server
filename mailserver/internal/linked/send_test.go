// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Sending as a linked account (#1033): through its own SMTP server only, sent once that server took the message, and
// then in the account's Sent on both sides exactly once, whether the provider keeps what it sends or not.

// outgoing is the provider's SMTP server: it records what it takes, and refuses as told.
type outgoing struct {
	mu       sync.Mutex
	commands []string
	taken    []string // the messages
	refuse   string   // the recipient it refuses
	dataNo   string   // its answer to the message, "" to take it
	hangUp   bool     // it ends the connection after the message, without an answer
	onTaken  func(msg string)
}

func (o *outgoing) got() (commands, taken []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.commands...), append([]string(nil), o.taken...)
}

func (o *outgoing) start(t *testing.T) imap.Options {
	t.Helper()
	cert, pool := certFor(t, host)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go o.session(c)
		}
	}()
	return to(ln.Addr().String(), pool)
}

func (o *outgoing) session(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
	say("220 " + host + " ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(strings.Fields(line + " x")[0])
		o.mu.Lock()
		if verb != "AUTH" {
			o.commands = append(o.commands, line)
		}
		refuse, dataNo, hangUp := o.refuse, o.dataNo, o.hangUp
		o.mu.Unlock()
		switch verb {
		case "EHLO":
			say("250-" + host + "\r\n250-SIZE 1000000\r\n250-8BITMIME\r\n250 AUTH PLAIN")
		case "AUTH":
			say("235 ok")
		case "RCPT":
			if refuse != "" && strings.Contains(line, refuse) {
				say("550 5.1.1 no such person")
			} else {
				say("250 ok")
			}
		case "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			if hangUp {
				return
			}
			if dataNo != "" {
				say(dataNo)
				continue
			}
			o.mu.Lock()
			o.taken = append(o.taken, b.String())
			o.mu.Unlock()
			if o.onTaken != nil {
				o.onTaken(b.String())
			}
			say("250 ok taken")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

const reply = "From: " + user + "\r\nTo: friend@example.org\r\nMessage-ID: <reply@example.org>\r\nDate: Sun, 13 Dec 2026 10:00:00 +0000\r\nSubject: my reply\r\n\r\n.A line with a dot.\r\nBye\r\n"

// sendingPair is linkedPair with an SMTP server.
func sendingPair(t *testing.T, o *outgoing) (here, there side, p *Puller, ctl *fakeControl) {
	t.Helper()
	here, there, p, ctl = linkedPair(t, "a question")
	opts := o.start(t)
	p.SMTP, p.SentGrace = opts, time.Second
	ctl.mu.Lock()
	ctl.accounts[0].SMTP = SMTPAccount{Host: host, Port: 465, Security: SecurityTLS, Username: user}
	ctl.mu.Unlock()
	p.Refresh(context.Background())
	return here, there, p, ctl
}

func TestASentMessageIsInSentOnBothSidesOnce(t *testing.T) {
	t.Parallel()
	for _, keeps := range []bool{true, false} {
		name := map[bool]string{true: "the provider keeps it", false: "the provider does not"}[keeps]
		t.Run(name, func(t *testing.T) {
			o := &outgoing{}
			here, there, p, _ := sendingPair(t, o)
			if keeps {
				o.onTaken = func(msg string) {
					_, _ = there.handle().Append(there.folder("Sent"), strings.NewReader(msg), time.Now(), store.FlagSeen, nil)
				}
			}
			copied, err := p.Send(context.Background(), ownerMB, linkedID, []string{"friend@example.org"}, []byte(reply))
			if err != nil || !copied {
				t.Fatalf("copied %v, %v", copied, err)
			}
			if !here.in("Sent", "my reply") || here.flags("my reply") != store.FlagSeen {
				t.Fatalf("not in Sent here at once: %v", here.all()["my reply"])
			}
			commands, taken := o.got()
			if len(taken) != 1 || taken[0] != reply {
				t.Errorf("taken %q", taken)
			}
			if all := strings.Join(commands, "\n"); !strings.Contains(all, "MAIL FROM:<"+user+">") || !strings.Contains(all, "RCPT TO:<friend@example.org>") {
				t.Errorf("the envelope: %v", commands)
			}
			eventually(t, "in Sent there", func() bool { return there.in("Sent", "my reply") })
			settled()
			if !here.in("Sent", "my reply") || !there.in("Sent", "my reply") || there.flags("my reply") != store.FlagSeen {
				t.Errorf("here %v, there %v", here.all()["my reply"], there.all()["my reply"])
			}
		})
	}
}

func TestARefusalSendsNothingAndKeepsNothing(t *testing.T) {
	t.Parallel()
	o := &outgoing{}
	here, there, p, ctl := sendingPair(t, o)
	send := func() error {
		copied, err := p.Send(context.Background(), ownerMB, linkedID, []string{"friend@example.org", "gone@example.org"}, []byte(reply))
		if copied || err == nil {
			t.Errorf("copied %v, %v", copied, err)
		}
		return err
	}
	set := func(refuse, dataNo string, hangUp bool) {
		o.mu.Lock()
		o.refuse, o.dataNo, o.hangUp = refuse, dataNo, hangUp
		o.mu.Unlock()
	}
	var refused *SendRefusal

	set("gone@", "", false)
	if err := send(); !errors.As(err, &refused) || len(refused.Recipients) != 1 || !strings.Contains(refused.Recipients["gone@example.org"], "no such person") {
		t.Errorf("a refused recipient: %v", err)
	}
	set("", "554 5.7.1 looks like spam", false)
	if err := send(); !errors.As(err, &refused) || refused.Code != 554 || !strings.Contains(refused.Reply, "looks like spam") {
		t.Errorf("a refused message: %v", err)
	}
	set("", "", true)
	if err := send(); !errors.Is(err, ErrUnsure) {
		t.Errorf("no answer for the message: %v, want ErrUnsure", err)
	}
	set("", "", false)
	// another mailbox's session, and a paused account
	if _, err := p.Send(context.Background(), linkedMB, linkedID, []string{"friend@example.org"}, []byte(reply)); !errors.As(err, &refused) {
		t.Errorf("another mailbox sends as the account: %v", err)
	}
	ctl.mu.Lock()
	ctl.secret = ""
	ctl.mu.Unlock()
	if err := send(); !errors.As(err, &refused) { // paused at the control plane a moment ago
		t.Errorf("an account without its secret: %v", err)
	}
	ctl.mu.Lock()
	ctl.accounts[0].Active = false
	ctl.mu.Unlock()
	p.Refresh(context.Background())
	if err := send(); !errors.As(err, &refused) {
		t.Errorf("a paused account: %v", err)
	}
	if _, taken := o.got(); len(taken) != 0 {
		t.Errorf("sent all the same: %q", taken)
	}
	if len(here.all()["my reply"])+len(there.all()["my reply"]) != 0 {
		t.Error("a message that was not sent is in a folder")
	}
}

func TestAServerThatCannotBeReachedSendsNothing(t *testing.T) {
	t.Parallel()
	_, _, p, _ := sendingPair(t, &outgoing{})
	p.SMTP.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route") }
	_, err := p.Send(context.Background(), ownerMB, linkedID, []string{"friend@example.org"}, []byte(reply))
	var refused *SendRefusal
	if err == nil || errors.As(err, &refused) || errors.Is(err, ErrUnsure) {
		t.Errorf("%v, want an error to try again after", err)
	}
}

func TestWithIDsGivesWhatIsMissing(t *testing.T) {
	t.Parallel()
	got := string(withIDs([]byte("From: a@example.com\r\n\r\nx"), "a@example.com", time.Now()))
	if !strings.HasPrefix(got, "Message-ID: <") || !strings.Contains(got, "@example.com>\r\nDate: ") {
		t.Errorf("%q", got)
	}
	if got := string(withIDs([]byte("message-id: <a@b>\r\ndate: x\r\n\r\nx"), "a@example.com", time.Now())); !strings.HasPrefix(got, "message-id: <a@b>\r\ndate") {
		t.Errorf("%q", got)
	}
}
