// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package smtpd

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsbl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/rdns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

const (
	outsideIP = "192.0.2.10"
	ourIP     = "198.51.100.25"
)

// addrConn is one end of a pipe with the addresses of a TCP connection, so the session sees a client's IP.
type addrConn struct {
	net.Conn
	local, remote net.Addr
}

func (c addrConn) LocalAddr() net.Addr  { return c.local }
func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// pipeFrom runs a session for a client at ip, talking to our ourIP, without reading the greeting.
func pipeFrom(t *testing.T, srv *Server, ip string) *client {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	conn := addrConn{Conn: serverEnd,
		local:  net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(ourIP), 25)),
		remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(netip.MustParseAddr(ip), 40000)),
	}
	c := &client{t: t, conn: clientEnd, r: bufio.NewReader(clientEnd), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		srv.ServeConn(context.Background(), conn)
	}()
	t.Cleanup(func() {
		_ = clientEnd.Close()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
			t.Error("the session did not end after the client closed")
		}
	})
	return c
}

// hangingDNS answers nothing until the lookup's context ends.
type hangingDNS struct{}

func (hangingDNS) wait(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: %v", dnsq.ErrTemporary, ctx.Err())
	case <-time.After(10 * time.Second):
		return fmt.Errorf("%w: hung", dnsq.ErrTemporary)
	}
}
func (h hangingDNS) TXT(ctx context.Context, _ string) ([]string, error) { return nil, h.wait(ctx) }
func (h hangingDNS) IP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	return nil, h.wait(ctx)
}
func (h hangingDNS) MX(ctx context.Context, _ string) ([]string, error) { return nil, h.wait(ctx) }
func (h hangingDNS) PTR(ctx context.Context, _ netip.Addr) ([]string, error) {
	return nil, h.wait(ctx)
}

// postmasterRecipients takes postmaster@example.com too.
type postmasterRecipients struct{ fakeRecipients }

func (r postmasterRecipients) Lookup(ctx context.Context, p Path) RecipientVerdict {
	if p.Domain == "example.com" && strings.EqualFold(p.Local, "postmaster") {
		return RecipientAccept
	}
	return r.fakeRecipients.Lookup(ctx, p)
}

// checkedServer is a port 25 server with the verdict, the trace and the reverse DNS check against dns.
func checkedServer(t *testing.T, dns dnsq.Resolver, policy RDNSPolicy) (*Server, *fakeDeliverer, *trace.Memory) {
	t.Helper()
	del := &fakeDeliverer{readable: true}
	srv, _ := newTestServer(t, nil, postmasterRecipients{}, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	m := &trace.Memory{}
	srv.SetTrace(m)
	srv.SetRDNS(rdns.New(dns), policy)
	return srv, del, m
}

// sendFrom sends hamMsg to known@ from ip after the HELO name, and returns the verdict's rules.
func sendFrom(t *testing.T, srv *Server, del *fakeDeliverer, ip, helo string) []string {
	t.Helper()
	c := pipeFrom(t, srv, ip)
	c.expect(220)
	c.cmd("EHLO "+helo, 250)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(hamMsg + ".\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)
	del.mu.Lock()
	defer del.mu.Unlock()
	env := del.envs[len(del.envs)-1]
	var rules []string
	for _, h := range env.Spam.Hits {
		rules = append(rules, h.Rule)
	}
	return rules
}

func eventOf(t *testing.T, m *trace.Memory, name string) string {
	t.Helper()
	for range 100 {
		for _, e := range m.Events("") {
			if e.Name == name {
				return data(t, e)
			}
		}
		time.Sleep(10 * time.Millisecond) // the rdns event is written by the check's own goroutine
	}
	t.Fatalf("no %s event", name)
	return ""
}

func TestParseRDNSPolicy(t *testing.T) {
	for in, want := range map[string]RDNSPolicy{"": RDNSScore, "log": RDNSLog, " Score ": RDNSScore, "reject_none": RDNSRejectNone} {
		if got, err := ParseRDNSPolicy(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ParseRDNSPolicy("reject"); err == nil {
		t.Fatal("reject was taken")
	}
}

func TestTheGreetingNeverWaitsForDNS(t *testing.T) {
	srv, _, _ := checkedServer(t, hangingDNS{}, RDNSScore)
	start := time.Now()
	c := pipeFrom(t, srv, outsideIP)
	c.expect(220, testHost+" ESMTP")
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("the greeting took %v", took)
	}
}

func TestAHangingDNSIsTempErrorAndNeverScores(t *testing.T) {
	srv, del, m := checkedServer(t, hangingDNS{}, RDNSRejectNone)
	start := time.Now()
	rules := sendFrom(t, srv, del, outsideIP, "client.example.org")
	if took := time.Since(start); took > rdns.Budget+time.Second {
		t.Fatalf("the session took %v", took)
	}
	if len(rules) != 0 {
		t.Fatalf("rules %v", rules)
	}
	if d := eventOf(t, m, trace.RDNS); !strings.Contains(d, `"result":"temperror"`) {
		t.Fatalf("%s", d)
	}
	if d := eventOf(t, m, trace.Helo); !strings.Contains(d, `"matches_rdns":null`) {
		t.Fatalf("%s", d)
	}
}

func TestReverseDNSScores(t *testing.T) {
	z := dnsq.NewZone().
		Set("PTR", "192.0.2.11", "other.example.net").Set("A", "other.example.net", "203.0.113.1").
		Set("PTR", "192.0.2.12", "mail.example.net").Set("A", "mail.example.net", "192.0.2.12").
		Fail("PTR", "192.0.2.13")
	cases := []struct {
		ip     string
		policy RDNSPolicy
		want   []string
		result string
	}{
		{outsideIP, RDNSScore, []string{"rdns_none"}, "none"},
		{"192.0.2.11", RDNSScore, []string{"rdns_mismatch"}, "mismatch"},
		{"192.0.2.12", RDNSScore, nil, "pass"},
		{"192.0.2.13", RDNSScore, nil, "temperror"},
		{outsideIP, RDNSLog, nil, "none"},
		{"192.0.2.11", RDNSLog, nil, "mismatch"},
	}
	for _, tc := range cases {
		srv, del, m := checkedServer(t, z, tc.policy)
		if got := sendFrom(t, srv, del, tc.ip, "client.example.org"); !slices.Equal(got, tc.want) {
			t.Errorf("%s under %s: %v, want %v", tc.ip, tc.policy, got, tc.want)
		}
		if d := eventOf(t, m, trace.RDNS); !strings.Contains(d, `"result":"`+tc.result+`"`) {
			t.Errorf("%s: %s", tc.ip, d)
		}
		if c := srv.Counters(); c[CountRDNSPrefix+tc.result] != 1 {
			t.Errorf("%s: %v", tc.ip, c)
		}
	}
}

func TestTheRDNSEventAndTheHeloFields(t *testing.T) {
	z := dnsq.NewZone().Set("PTR", "192.0.2.12", "mail.example.net").Set("A", "mail.example.net", "192.0.2.12")
	srv, del, m := checkedServer(t, z, RDNSScore)
	sendFrom(t, srv, del, "192.0.2.12", "Mail.Example.Net")
	if d := eventOf(t, m, trace.RDNS); !strings.Contains(d, `"name":"mail.example.net","names_checked":1,"result":"pass"`) {
		t.Fatalf("%s", d)
	}
	want := `{"esmtp":true,"fqdn":true,"is_ip_literal":false,"matches_rdns":true,"name":"Mail.Example.Net","our_name":false}`
	if d := eventOf(t, m, trace.Helo); d != want {
		t.Fatalf("%s", d)
	}
}

func TestHeloRules(t *testing.T) {
	z := dnsq.NewZone().
		Set("PTR", outsideIP, "client.example.org").Set("A", "client.example.org", outsideIP).
		Set("PTR", "127.0.0.1", "localhost.example.com").Set("A", "localhost.example.com", "127.0.0.1")
	cases := []struct {
		ip, helo string
		want     []string
	}{
		{outsideIP, testHost, []string{"helo_is_our_name"}},
		{outsideIP, "MX.example.com.", []string{"helo_is_our_name"}},
		{outsideIP, "[" + ourIP + "]", []string{"helo_is_our_name"}},
		{outsideIP, ourIP, []string{"helo_is_our_name", "helo_not_fqdn"}},
		{"127.0.0.1", testHost, nil},
		{ourIP, testHost, nil},
		{outsideIP, "x", []string{"helo_not_fqdn"}},
		{outsideIP, "192.0.2.10", []string{"helo_not_fqdn"}},
		{outsideIP, "[192.0.2.10]", nil},
		{outsideIP, "[IPv6:2001:db8::1]", nil},
		{outsideIP, "client.example.org", nil},
	}
	for _, tc := range cases {
		srv, del, _ := checkedServer(t, z, RDNSLog)
		if got := sendFrom(t, srv, del, tc.ip, tc.helo); !slices.Equal(got, tc.want) {
			t.Errorf("%s from %s: %v, want %v", tc.helo, tc.ip, got, tc.want)
		}
	}
}

func TestRejectNone(t *testing.T) {
	srv, _, m := checkedServer(t, dnsq.NewZone(), RDNSRejectNone)
	c := pipeFrom(t, srv, outsideIP)
	c.expect(220)
	c.cmd("EHLO client.example.org", 250)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 550, "5.7.25", "Reverse DNS required")
	c.cmd("RCPT TO:<postmaster@example.com>", 250)
	c.cmd("QUIT", 221)
	if c := srv.Counters(); c[CountRDNSRefused] != 1 {
		t.Fatalf("%v", c)
	}
	if !strings.Contains(eventOf(t, m, trace.Rcpt), `"status":"5.7.25"`) {
		t.Fatal("the refusal is not in the trace")
	}

	// a client with reverse DNS, or one whose lookup failed, is not refused
	z := dnsq.NewZone().Set("PTR", outsideIP, "other.example.net").Fail("PTR", "192.0.2.13")
	srv, _, _ = checkedServer(t, z, RDNSRejectNone)
	for _, ip := range []string{outsideIP, "192.0.2.13"} {
		c = pipeFrom(t, srv, ip)
		c.expect(220)
		c.cmd("EHLO client.example.org", 250)
		c.cmd("MAIL FROM:<a@sender.example>", 250)
		c.cmd("RCPT TO:<known@example.com>", 250)
		c.cmd("QUIT", 221)
	}
}

func TestSubmissionMakesNoLookup(t *testing.T) {
	z := dnsq.NewZone()
	s := newSubmitServer(t, false, nil)
	s.SetRDNS(rdns.New(z), RDNSRejectNone)
	c := pipeFrom(t, s.Server, outsideIP)
	c.expect(220)
	c.cmd("EHLO "+testHost, 250)
	c.cmd("QUIT", 221)
	if n := z.Lookups(); n != 0 {
		t.Fatalf("%d lookups", n)
	}
}

func TestNoCheckerLooksNothingUp(t *testing.T) {
	srv, del, m := checkedServer(t, dnsq.NewZone(), RDNSScore)
	srv.SetRDNS(nil, RDNSScore)
	if got := sendFrom(t, srv, del, outsideIP, "client.example.org"); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	for _, e := range m.Events("") {
		if e.Name == trace.RDNS {
			t.Fatal("an rdns event without a check")
		}
	}
}

// listedRecipients take postmaster@ and have the sender lists given per local part.
type listedRecipients struct {
	postmasterRecipients
	lists map[string]spam.Lists
}

func (l listedRecipients) SenderLists(_ context.Context, r Path) (spam.Lists, bool) {
	v, ok := l.lists[r.Local]
	return v, ok
}

// blServer is a port 25 server with the verdict, the trace and the blocklists of setting against dns.
func blServer(t *testing.T, dns dnsq.Resolver, setting string, lists map[string]spam.Lists) (*Server, *fakeDeliverer, *trace.Memory) {
	t.Helper()
	parsed, err := dnsbl.Parse(setting)
	if err != nil {
		t.Fatal(err)
	}
	del := &fakeDeliverer{readable: true}
	srv, _ := newTestServer(t, nil, listedRecipients{lists: lists}, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	m := &trace.Memory{}
	srv.SetTrace(m)
	srv.SetDNSBL(dnsbl.New(parsed, dns))
	return srv, del, m
}

// listedZone lists 192.0.2.10 in rej.example.org and sc.example.net, and answers an error code for 192.0.2.12.
func listedZone() *dnsq.Zone {
	return dnsq.NewZone().
		Set("A", "10.2.0.192.rej.example.org", "127.0.0.2").
		Set("A", "10.2.0.192.sc.example.net", "127.0.0.3").
		Set("A", "11.2.0.192.sc.example.net", "127.0.0.3").
		Set("A", "12.2.0.192.rej.example.org", "127.255.255.254")
}

func TestAListedClientIsRefusedAtRCPT(t *testing.T) {
	srv, _, m := blServer(t, listedZone(), "rej.example.org=reject,sc.example.net=score:3.0", nil)
	start := time.Now()
	c := pipeFrom(t, srv, outsideIP)
	c.expect(220)
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("the greeting took %v", took)
	}
	c.cmd("EHLO client.example.org", 250)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 550, "5.7.1", "Service unavailable; client host listed by rej.example.org")
	c.cmd("RCPT TO:<nobody@example.com>", 550, "5.1.1")
	c.cmd("RCPT TO:<Postmaster@example.com>", 250)
	c.cmd("QUIT", 221)
	if c := srv.Counters(); c[CountDNSBLRefused] != 1 || c[CountDNSBLListed] != 1 {
		t.Fatalf("%v", c)
	}
	want := `{"action":"reject","zones":[{"codes":["127.0.0.2"],"error":null,"listed":true,"ms":`
	if d := eventOf(t, m, trace.DNSBL); !strings.HasPrefix(d, want) || !strings.Contains(d, `"zone":"sc.example.net"`) {
		t.Fatalf("%s", d)
	}
}

func TestAnAllowedSenderWinsOverAListing(t *testing.T) {
	lists := map[string]spam.Lists{"known": {Tenant: spam.List{Allow: []string{"sender.example"}, Block: []string{}}}}
	srv, del, _ := blServer(t, listedZone(), "rej.example.org=reject", lists)
	sendFrom(t, srv, del, outsideIP, "client.example.org")
	if _, committed, _ := del.counts(); committed != 1 {
		t.Fatalf("committed %d", committed)
	}
}

func TestAScoringListAddsItsPoints(t *testing.T) {
	srv, del, m := blServer(t, listedZone(), "rej.example.org=log,sc.example.net=score:3.0", nil)
	rules := sendFrom(t, srv, del, outsideIP, "client.example.org")
	if !slices.Equal(rules, []string{"dnsbl_sc_example_net"}) || del.envs[0].Spam.Score != 30 {
		t.Fatalf("%v %s", rules, del.envs[0].Spam.Score)
	}
	if d := eventOf(t, m, trace.DNSBL); !strings.Contains(d, `"action":"score"`) {
		t.Fatalf("%s", d)
	}
}

func TestAListInErrorNeitherRefusesNorScores(t *testing.T) {
	z := listedZone().Fail("A", "12.2.0.192.sc.example.net")
	srv, del, m := blServer(t, z, "rej.example.org=reject,sc.example.net=score:3.0", nil)
	if rules := sendFrom(t, srv, del, "192.0.2.12", "client.example.org"); len(rules) != 0 {
		t.Fatalf("%v", rules)
	}
	d := eventOf(t, m, trace.DNSBL)
	if !strings.Contains(d, `"action":"none"`) || !strings.Contains(d, `"error":"the list refused the query: asked through a public resolver"`) {
		t.Fatalf("%s", d)
	}
	if st := srv.dnsbl.Status(); st[0].Alarm == "" {
		t.Fatalf("no alarm: %+v", st)
	}
}

func TestAHangingListNeverRefuses(t *testing.T) {
	srv, del, _ := blServer(t, hangingDNS{}, "rej.example.org=reject", nil)
	start := time.Now()
	sendFrom(t, srv, del, outsideIP, "client.example.org")
	if took := time.Since(start); took > ChecksBudget+time.Second {
		t.Fatalf("took %v", took)
	}
}

func TestNoListsAsksNothing(t *testing.T) {
	z := listedZone()
	srv, del, _ := blServer(t, z, "", nil)
	if srv.dnsbl != nil {
		t.Fatal("a checker without lists")
	}
	sendFrom(t, srv, del, outsideIP, "client.example.org")
	if z.Lookups() != 0 {
		t.Fatalf("%d lookups", z.Lookups())
	}
}
