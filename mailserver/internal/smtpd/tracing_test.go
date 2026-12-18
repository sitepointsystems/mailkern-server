package smtpd

import (
	"encoding/json"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// tracedServer is a port 25 server with every check, the verdict and the trace.
func tracedServer(t *testing.T) (*Server, *fakeDeliverer, *trace.Memory) {
	t.Helper()
	srv, del, _ := dmarcServer(t, dmarc.PolicyNone)
	del.readable = true
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	m := &trace.Memory{}
	srv.SetTrace(m)
	return srv, del, m
}

// connectionOf is the connection's trace id: the one with a connected event.
func connectionOf(t *testing.T, m *trace.Memory) string {
	t.Helper()
	for _, e := range m.Events("") {
		if e.Name == trace.Connected {
			return e.TraceID
		}
	}
	t.Fatal("no connected event")
	return ""
}

func data(t *testing.T, e trace.Event) string {
	t.Helper()
	b, err := json.Marshal(e.Data)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTheTraceOfAMessageOnPort25(t *testing.T) {
	srv, del, m := tracedServer(t)
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<a@sender.example> SIZE=100", 250)
	c.cmd("RCPT TO:<nobody@example.com>", 550)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(hamMsg + ".\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)

	conn := connectionOf(t, m)
	if got := strings.Join(m.Names(conn), " "); got != "connected helo" {
		t.Fatalf("connection: %s", got)
	}
	msg := del.envs[0].TraceID
	if msg != traceid.Message(conn, 1) {
		t.Fatalf("%s %s", msg, conn)
	}
	events := m.Events(msg)
	want := "mail_from rcpt rcpt data_received dkim dmarc spam_verdict accepted"
	if got := strings.Join(m.Names(msg), " "); got != want {
		t.Fatalf("message: %s", got)
	}
	for i, e := range events {
		if e.Seq != uint32(i+1) || e.At.IsZero() || e.At.Location().String() != "UTC" {
			t.Fatalf("%d: seq %d at %v", i, e.Seq, e.At)
		}
	}
	if events[0].Address != "a@sender.example" || data(t, events[0]) != `{"body":"7BIT","declared_size":100,"null":false}` {
		t.Fatalf("%+v %s", events[0], data(t, events[0]))
	}
	if events[1].Address != "nobody@example.com" || !strings.Contains(data(t, events[1]), `"code":550,"reason":"No such recipient here","status":"5.1.1"`) ||
		events[2].Address != "known@example.com" || !strings.Contains(data(t, events[2]), `"code":250`) {
		t.Fatalf("%+v %+v", events[1], events[2])
	}
	if data(t, events[3]) != `{"size":`+strconv.Itoa(len(hamMsg))+`}` {
		t.Fatalf("%s", data(t, events[3]))
	}
	if !strings.Contains(data(t, events[4]), `"domain":"signer.example"`) || !strings.Contains(data(t, events[5]), `"from_domain":"sender.example"`) {
		t.Fatalf("%s %s", data(t, events[4]), data(t, events[5]))
	}
	v := data(t, events[6])
	for _, s := range []string{`"outcome":"accept"`, `"score":"0.0"`, `"message_id":"1@sender.example"`, `"header_fields":5`, `"defects":[]`,
		`"thresholds":{"quarantine":"10.0","reject":"15.0","tag":"5.0"}`} {
		if !strings.Contains(v, s) {
			t.Fatalf("%s lacks %s", v, s)
		}
	}
	if !strings.Contains(data(t, events[7]), `"code":250`) || strings.Contains(data(t, events[7]), "trace") {
		t.Fatalf("%s", data(t, events[7]))
	}
	// no body and no address in any event's data
	for _, e := range m.Events("") {
		d := data(t, e)
		if strings.Contains(d, "Hi.") || strings.Contains(d, "@") && e.Name != trace.SpamVerdict {
			t.Fatalf("%s: %s", e.Name, d)
		}
	}
}

func TestTheTraceOfRefusals(t *testing.T) {
	srv, del, m := tracedServer(t)
	sendData(t, srv, strings.Replace(hamMsg, "Hi.", gtube, 1), 550)
	msg := traceid.Message(connectionOf(t, m), 1)
	events := m.Events(msg)
	last := events[len(events)-1]
	if last.Name != trace.Rejected || !strings.Contains(data(t, last), `"code":550,"reason":"Message refused as spam","status":"5.7.1"`) {
		t.Fatalf("%+v %s", last, data(t, last))
	}
	if _, committed, _ := del.counts(); committed != 0 {
		t.Fatal("stored")
	}

	// a connection refused before its session: connected and rejected, with why
	srv2, _, m2 := tracedServer(t)
	a, b := net.Pipe()
	go func() { buf := make([]byte, 512); _, _ = b.Read(buf); _ = b.Close() }()
	id := traceid.New()
	srv2.refuse(a, id, netip.MustParseAddrPort("192.0.2.9:4000"), CountRefusedTotal)
	if got := strings.Join(m2.Names(id), " "); got != "connected rejected" {
		t.Fatalf("%s", got)
	}
	if d := data(t, m2.Events(id)[1]); !strings.Contains(d, `"code":421`) || !strings.Contains(d, `"why":"`+CountRefusedTotal+`"`) {
		t.Fatalf("%s", d)
	}
	if d := data(t, m2.Events(id)[0]); !strings.Contains(d, `"remote_ip":"192.0.2.9"`) {
		t.Fatalf("%s", d)
	}
}

func TestTheTraceOfASubmission(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	m := &trace.Memory{}
	s.SetTrace(m)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, "wrong"), 535)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: x\r\n\r\nHi.\r\n.\r\n")
	c.expect(250)

	conn := connectionOf(t, m)
	if got := strings.Join(m.Names(conn), " "); got != "connected helo tls helo auth auth" {
		t.Fatalf("%s", got)
	}
	ce := m.Events(conn)
	if !strings.Contains(data(t, ce[0]), `"submission":true`) || !strings.Contains(data(t, ce[2]), `"version":"TLS 1.3"`) {
		t.Fatalf("%s %s", data(t, ce[0]), data(t, ce[2]))
	}
	failed, ok := ce[4], ce[5]
	if failed.Address != "" || failed.Tenant != "" || data(t, failed) != `{"mechanism":"PLAIN","result":"failed"}` {
		t.Fatalf("%+v", failed)
	}
	if ok.Address != "known@example.com" || data(t, ok) != `{"mechanism":"PLAIN","result":"ok"}` {
		t.Fatalf("%+v", ok)
	}
	msg := traceid.Message(conn, 1)
	if got := strings.Join(m.Names(msg), " "); got != "mail_from rcpt submitted accepted" {
		t.Fatalf("%s", got)
	}
	sub := m.Events(msg)[2]
	if sub.Address != "known@example.com" || !strings.Contains(data(t, sub), `"outbound_recipients":0,"recipients":1`) {
		t.Fatalf("%+v %s", sub, data(t, sub))
	}
}

// Without SetTrace nothing is recorded and nothing changes.
func TestNoTraceWithoutARecorder(t *testing.T) {
	srv, del, _ := spamServer(t)
	sendData(t, srv, hamMsg, 250)
	if del.envs[0].events != nil {
		t.Fatal("a trace without a recorder")
	}
}
