package smtpd

import (
	"strings"
	"testing"
)

// M2.8: an API key with smtp:send logs in to submit, as it did on Haraka, with any user name.

func keySession(t *testing.T, out *fakeOutbound, pass string) (*submitServer, *client) {
	t.Helper()
	s := newSubmitServer(t, false, nil)
	s.SetOutbound(out)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain("apikey", pass), 235)
	return s, c
}

func TestAnApiKeySendsFromAnyOfItsTenantsDomains(t *testing.T) {
	out := &fakeOutbound{}
	s, c := keySession(t, out, keyAnyPass)
	c.cmd("EHLO client.example.org", 250) // AUTH is no longer offered once logged in
	c.cmd("AUTH PLAIN "+plain("apikey", keyAnyPass), 503)
	c.cmd("MAIL FROM:<>", 553) // never the null sender
	c.cmd("MAIL FROM:<News@News-Published.example>", 250)
	c.cmd("RCPT TO:<friend@example.net>", 250)
	c.cmd("DATA", 354)
	c.send(outboundBody + ".\r\n")
	c.expect(250, "queued as")
	c.cmd("QUIT", 221)
	if len(out.msgs) != 1 {
		t.Fatalf("%d relayed", len(out.msgs))
	}
	m := out.msgs[0]
	if m.APIKey != testKeyID || m.Account != "" || m.From != "news@news-published.example" || strings.Join(m.To, ",") != "friend@example.net" {
		t.Fatalf("%+v", m)
	}
	if !strings.Contains(s.logs.String(), `"account":"`+testKeyID+`"`) {
		t.Fatalf("the login is not logged by the key's id: %s", s.logs.String())
	}
	if strings.Contains(s.logs.String(), keyAnyPass) {
		t.Fatal("the key reached the log")
	}
}

func TestAKeyLimitedToDomainsSendsFromThoseOnly(t *testing.T) {
	out := &fakeOutbound{}
	s, c := keySession(t, out, keyOnePass)
	c.cmd("MAIL FROM:<news@news-published.example>", 553)
	c.cmd("MAIL FROM:<news@sub.example.com>", 553) // a subdomain is another domain
	c.cmd("MAIL FROM:<News@EXAMPLE.com>", 250)
	c.cmd("RSET", 250)
	c.cmd("QUIT", 221)
	if s.Counters()[CountSenderNotOwned] != 2 {
		t.Fatalf("counters %v", s.Counters())
	}

	// a restricted key whose domains are all gone sends from none
	_, c = keySession(t, out, keyNonePass)
	c.cmd("MAIL FROM:<news@example.com>", 553)
	c.cmd("QUIT", 221)
}

func TestAKeyDeliversToLocalRecipientsUnderItsSender(t *testing.T) {
	out := &fakeOutbound{}
	s, c := keySession(t, out, keyAnyPass)
	c.cmd("MAIL FROM:<news@news-published.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: local\r\n\r\nHi.\r\n.\r\n")
	c.expect(250, "queued as")
	c.cmd("QUIT", 221)
	if len(out.msgs) != 0 {
		t.Fatalf("a local recipient was relayed: %+v", out.msgs)
	}
	if opened, _, _ := s.del.counts(); opened != 1 {
		t.Fatalf("%d local deliveries", opened)
	}
	// a key has no address: the spool's envelope names the sender it used
	s.del.mu.Lock()
	defer s.del.mu.Unlock()
	if len(s.del.envs) != 1 || s.del.envs[0].Auth != "news@news-published.example" {
		t.Fatalf("envelopes %+v", s.del.envs)
	}
}

func TestAKeyWithoutTheScopeIsToldSo(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain("apikey", keyNoScopePass), 535, "needs the scope smtp:send")
	c.cmd("MAIL FROM:<news@example.com>", 530)
	c.cmd("QUIT", 221)
}
