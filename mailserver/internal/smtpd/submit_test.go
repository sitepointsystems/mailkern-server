package smtpd

import (
	"context"
	"errors"
	"strings"
	"testing"
)

var submitter = Account{Address: "known@example.com", Tenant: "t1"}

// Submit delivers local recipients and relays outside ones, the outside ones first, with Date and Message-ID
// added and our Authentication-Results removed, as after DATA.
func TestSubmitDeliversAndRelays(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	out := &fakeOutbound{}
	s.SetOutbound(out)
	msg := "From: known@example.com\r\nAuthentication-Results: " + testHost + "; spf=pass\r\nSubject: hi\r\n\r\nHello."
	res, err := s.Submit(context.Background(), Submission{Account: submitter, To: []string{"other@example.com", "friend@example.net", "other@example.com", "friend@example.net"}, Message: []byte(msg)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Local) != 1 || len(res.Outbound) != 1 || res.TraceID == "" {
		t.Fatalf("%+v", res)
	}
	if s.del.committed != 1 || len(out.msgs) != 1 {
		t.Fatalf("committed %d, relayed %d", s.del.committed, len(out.msgs))
	}
	env := s.del.envs[0]
	if env.Auth != "known@example.com" || env.Helo != "jmap" || !env.TLS || env.SessionTraceID == "" || !strings.HasPrefix(env.TraceID, env.SessionTraceID+".") || env.From.Address() != "known@example.com" || len(env.Outbound) != 1 {
		t.Fatalf("%+v", env)
	}
	got := string(s.del.messages[0])
	if !strings.Contains(got, "\r\nDate: ") && !strings.HasPrefix(got, "Date: ") || !strings.Contains(got, "Message-ID: <"+res.TraceID+"@") ||
		strings.Contains(got, "Authentication-Results") || !strings.HasSuffix(got, "Hello.\r\n") {
		t.Fatalf("%q", got)
	}
	if string(out.msgs[0].Message) != got || out.msgs[0].From != "known@example.com" || out.msgs[0].To[0] != "friend@example.net" {
		t.Fatalf("%+v", out.msgs[0])
	}
}

// M5.2b: Submit sends from one of the account's aliases when asked, and refuses an address that is not the
// account's, or any sender for an API key, before anything is looked up.
func TestSubmitFromAlias(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	out := &fakeOutbound{}
	s.SetOutbound(out)
	acc := Account{Address: "known@example.com", Aliases: []string{"sales@example.org"}, Tenant: "t1"}
	msg := []byte("From: sales@example.org\r\nSubject: hi\r\n\r\nHello.\r\n")
	if _, err := s.Submit(context.Background(), Submission{Account: acc, From: "Sales@Example.org", To: []string{"other@example.com", "friend@example.net"}, Message: msg}); err != nil {
		t.Fatal(err)
	}
	env := s.del.envs[0]
	if env.Auth != "known@example.com" || env.From.Address() != "Sales@example.org" || out.msgs[0].Account != "known@example.com" || out.msgs[0].From != "sales@example.org" {
		t.Fatalf("%+v %+v", env, out.msgs[0])
	}
	for name, sub := range map[string]Submission{
		"not owned": {Account: acc, From: "other@example.org"},
		"null":      {Account: acc, From: "<>"},
		"key":       {Account: Account{APIKey: "key_x", Address: "known@example.com"}, From: "known@example.com"},
	} {
		sub.To, sub.Message = []string{"other@example.com"}, msg
		_, err := s.Submit(context.Background(), sub)
		var r Reply
		if !errors.As(err, &r) || r.Code != 553 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if s.del.opened != 1 || len(out.msgs) != 1 {
		t.Fatalf("opened %d, relayed %d", s.del.opened, len(out.msgs))
	}
}

// A refused recipient sends nothing, and each refusal is named.
func TestSubmitRefusesRecipients(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	_, err := s.Submit(context.Background(), Submission{Account: submitter, To: []string{"known@example.com", "nobody@example.com", "x@later.example.com", "friend@example.net", "bad address", "ü@example.com"}, Message: []byte("Subject: x\r\n\r\nx\r\n")})
	var rr *RecipientsRefused
	if !errors.As(err, &rr) {
		t.Fatal(err)
	}
	want := map[string]int{"nobody@example.com": 550, "x@later.example.com": 451, "friend@example.net": 550, "bad address": 501, "ü@example.com": 553}
	if len(rr.Replies) != len(want) {
		t.Fatalf("%+v", rr.Replies)
	}
	for k, code := range want {
		if rr.Replies[k].Code != code {
			t.Errorf("%s: %+v", k, rr.Replies[k])
		}
	}
	if s.del.opened != 0 {
		t.Fatal("delivered")
	}
}

// A refusal from the outbound path delivers nothing locally either; the message's limits are DATA's.
func TestSubmitLimits(t *testing.T) {
	s := newSubmitServer(t, false, func(c *Config) { c.MaxMessageSize = 1000; c.MaxRecipientsPerMessage = 3 })
	out := &fakeOutbound{err: Reply{550, "5.7.1", "Not sent: suppressed"}}
	s.SetOutbound(out)
	ctx := context.Background()
	check := func(name string, sub Submission, code int) {
		t.Helper()
		_, err := s.Submit(ctx, sub)
		var r Reply
		if !errors.As(err, &r) || r.Code != code {
			t.Errorf("%s: %v", name, err)
		}
	}
	sub := func(msg string, to ...string) Submission {
		return Submission{Account: submitter, To: to, Message: []byte(msg)}
	}
	check("relay refused", sub("Subject: x\r\n\r\nx\r\n", "other@example.com", "friend@example.net"), 550)
	check("too large", sub(strings.Repeat("a\r\n", 400), "other@example.com"), 552)
	check("long line", sub("Subject: "+strings.Repeat("a", 995)+"\r\n", "other@example.com"), 552)
	check("bare LF", sub("Subject: x\n\nx\r\n", "other@example.com"), 554)
	check("bare CR", sub("Subject: x\r\n\r\nx\ry\r\n", "other@example.com"), 554)
	check("no recipients", sub("Subject: x\r\n\r\nx\r\n"), 554)
	check("too many", sub("Subject: x\r\n\r\nx\r\n", "a@example.com", "b@example.com", "c@example.com", "d@example.com"), 452)
	check("bad sender", Submission{Account: Account{Address: "not an address"}, To: []string{"other@example.com"}, Message: []byte("x\r\n")}, 553)
	if s.del.committed != 0 {
		t.Fatalf("committed %d", s.del.committed)
	}

	s2 := newSubmitServer(t, false, func(c *Config) { c.MaxMessageSize = 2000 })
	if _, err := s2.Submit(ctx, sub("Subject: "+strings.Repeat("a", 995)+"\r\n\r\nx\r\n", "other@example.com")); err == nil {
		t.Fatal("a line over 1000 bytes was taken")
	}
	plain, err := New(DefaultConfig(testHost), fakeRecipients{}, &fakeDeliverer{}, s.log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Submit(ctx, sub("x\r\n", "other@example.com")); !errors.Is(err, ErrNotSubmission) {
		t.Fatal(err)
	}
}
