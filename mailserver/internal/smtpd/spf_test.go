package smtpd

import (
	"bufio"
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
)

// fakeSPF records what it was asked and answers with result.
type fakeSPF struct {
	mu     sync.Mutex
	result spf.Result
	asked  []string // "ip helo mailFrom"
}

func (f *fakeSPF) Check(_ context.Context, ip netip.Addr, helo, mailFrom string) spf.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, ip.String()+" "+helo+" "+mailFrom)
	identity, domain := "mailfrom", mailFrom[strings.LastIndexByte(mailFrom, '@')+1:]
	if mailFrom == "" {
		identity, domain = "helo", helo
	}
	return spf.Outcome{Result: f.result, Identity: identity, Domain: domain, Mechanism: "ip4:192.0.2.0/24", Lookups: 1}
}

// tcpConn gives a pipe a TCP client address, as the SPF check needs one.
type tcpConn struct {
	net.Conn
	addr *net.TCPAddr
}

func (c tcpConn) RemoteAddr() net.Addr { return c.addr }

func spfClient(t *testing.T, srv *Server) *client {
	t.Helper()
	serverEnd, clientEnd := net.Pipe()
	c := &client{t: t, conn: clientEnd, r: bufio.NewReader(clientEnd), done: make(chan struct{})}
	go func() {
		defer close(c.done)
		srv.ServeConn(context.Background(), tcpConn{serverEnd, &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 40000}})
	}()
	t.Cleanup(func() {
		_ = clientEnd.Close()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
			t.Error("the session did not end")
		}
	})
	c.expect(220)
	c.cmd("EHLO mail.sender.example", 250)
	return c
}

func TestSPFIsCheckedAtMailFromAndTravelsWithTheEnvelope(t *testing.T) {
	del := &fakeDeliverer{}
	srv, logs := newTestServer(t, nil, nil, del)
	checker := &fakeSPF{result: spf.Pass}
	srv.SetSPF(checker)
	c := spfClient(t, srv)
	c.cmd("MAIL FROM:<Someone@Sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Authentication-Results: mx.example.com; spf=pass smtp.mailfrom=forged@example.org\r\n" +
		"Authentication-Results: other.example; spf=fail\r\nSubject: mailkern spf\r\n\r\nHello.\r\n.\r\n")
	c.expect(250)
	// the null sender is checked with the HELO name
	c.cmd("MAIL FROM:<>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: bounce\r\n\r\nHello.\r\n.\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)

	if strings.Join(checker.asked, "|") != "192.0.2.7 mail.sender.example Someone@sender.example|192.0.2.7 mail.sender.example " {
		t.Fatalf("%q", checker.asked)
	}
	if len(del.envs) != 2 || del.envs[0].SPF == nil || del.envs[0].SPF.Result != spf.Pass || del.envs[1].SPF.Identity != "helo" {
		t.Fatalf("%+v", del.envs)
	}
	got := string(del.messages[0])
	// our name's verdict is gone, another server's stays, and nothing is added to mail from outside
	if strings.Contains(got, "forged@example.org") || !strings.HasPrefix(got, "Authentication-Results: other.example; spf=fail\r\nSubject: mailkern spf\r\n") {
		t.Fatalf("%q", got)
	}
	if n := srv.Counters()["spf_pass"]; n != 2 {
		t.Fatalf("spf_pass %d", n)
	}
	if !strings.Contains(logs.String(), `"msg":"smtp spf"`) || !strings.Contains(logs.String(), `"mechanism":"ip4:192.0.2.0/24"`) {
		t.Fatal(logs.String())
	}
}

func TestWithoutAClientAddressNothingIsCheckedAndAFailIsNotRefused(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	checker := &fakeSPF{result: spf.Fail}
	srv.SetSPF(checker)
	c := ehlo(t, srv) // a pipe: no client address
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Authentication-Results: mx.example.com; spf=pass\r\nSubject: x\r\n\r\nHi.\r\n.\r\n")
	c.expect(250)
	if len(checker.asked) != 0 || del.envs[0].SPF != nil {
		t.Fatalf("%q %+v", checker.asked, del.envs[0].SPF)
	}
	if !strings.HasPrefix(string(del.messages[0]), "Authentication-Results: mx.example.com; spf=pass\r\n") {
		t.Fatal("without our verdict, the message passes as it came") // as before M1.8
	}
	// a fail is recorded, never refused here: the policy comes with the verdict
	srv2, _ := newTestServer(t, nil, nil, &fakeDeliverer{})
	srv2.SetSPF(checker)
	c2 := spfClient(t, srv2)
	c2.cmd("MAIL FROM:<a@sender.example>", 250)
	c2.cmd("RCPT TO:<known@example.com>", 250)
}
