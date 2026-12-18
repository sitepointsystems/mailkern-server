package smtpd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
)

// fakeDKIM reads the message, keeps it, and answers with results, err, or, with block, waits for its context.
type fakeDKIM struct {
	results  []dkim.Result
	err      error
	block    bool
	readOnly int // read only this many bytes when > 0
	got      chan []byte
}

func (f *fakeDKIM) Verify(ctx context.Context, msg io.Reader) ([]dkim.Result, error) {
	var b []byte
	if f.readOnly > 0 {
		b = make([]byte, f.readOnly)
		_, _ = io.ReadFull(msg, b)
	} else {
		b, _ = io.ReadAll(msg)
	}
	if f.got != nil {
		f.got <- b
	}
	if f.block {
		<-ctx.Done()
		return []dkim.Result{{Status: dkim.TempError, Reason: "key lookup timed out", Domain: "example.org", BodyLength: -1}}, nil
	}
	return f.results, f.err
}

func sendOne(t *testing.T, srv *Server, msg string) {
	t.Helper()
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send(msg + ".\r\n")
	c.expect(250)
	c.cmd("QUIT", 221)
}

func TestDKIMIsVerifiedOnTheMessageAsSent(t *testing.T) {
	del := &fakeDeliverer{}
	srv, logs := newTestServer(t, nil, nil, del)
	v := &fakeDKIM{got: make(chan []byte, 1), results: []dkim.Result{
		{Status: dkim.Pass, Domain: "sender.example", Selector: "s1", Algorithm: "ed25519-sha256", BodyLength: -1},
		{Status: dkim.Fail, Reason: "body hash \x00did not verify\r\n" + strings.Repeat("x", 300), Domain: "a b.example", Selector: "s\x7f", BodyLength: -5},
		{Status: "weird", BodyLength: -1},
	}}
	srv.SetDKIM(v)
	msg := "Authentication-Results: mx.example.com; dkim=pass\r\nDKIM-Signature: v=1\r\nSubject: x\r\n\r\n..dot\r\n"
	sendOne(t, srv, strings.Replace(msg, "\r\n..dot", "\r\n...dot", 1))
	// the verifier saw the message as sent, dot-unstuffed, with the field under our name still in it
	if got := string(<-v.got); got != msg {
		t.Fatalf("%q", got)
	}
	// the mailbox gets it without our name's field
	if got := string(del.messages[0]); got != "DKIM-Signature: v=1\r\nSubject: x\r\n\r\n..dot\r\n" {
		t.Fatalf("%q", got)
	}
	d := del.envs[0].DKIM
	if d == nil || len(d.Results) != 3 || d.Results[0].Status != dkim.Pass || d.Results[1].Status != dkim.Fail {
		t.Fatalf("%+v", d)
	}
	bad := d.Results[1]
	if len(bad.Reason) != maxDKIMReason || strings.ContainsAny(bad.Reason, "\x00\r\n") || bad.Domain != "a?b.example" || bad.Selector != "s?" || bad.BodyLength != -1 {
		t.Fatalf("not cleaned: %+v", bad)
	}
	if d.Results[2].Status != dkim.PermError {
		t.Fatalf("an unknown status: %+v", d.Results[2])
	}
	c := srv.Counters()
	if c["dkim_pass"] != 1 || c["dkim_fail"] != 1 || c["dkim_permerror"] != 1 {
		t.Fatalf("%v", c)
	}
	if !strings.Contains(logs.String(), `"msg":"smtp dkim"`) || !strings.Contains(logs.String(), `"selector":"s1"`) {
		t.Fatal(logs.String())
	}
}

func TestDKIMWithoutSignaturesOrUnreadable(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	srv.SetDKIM(&fakeDKIM{})
	sendOne(t, srv, "Subject: x\r\n\r\nHi.\r\n")
	if d := del.envs[0].DKIM; d == nil || len(d.Results) != 0 || srv.Counters()["dkim_none"] != 1 {
		t.Fatalf("%+v", d)
	}
	// a header section DKIM cannot read: one permerror; the verifier stops early and the rest is drained
	del2 := &fakeDeliverer{}
	srv2, _ := newTestServer(t, nil, nil, del2)
	srv2.SetDKIM(&fakeDKIM{err: errors.New("too large"), readOnly: 10})
	body := strings.Repeat("A line of the body.\r\n", 20000)
	sendOne(t, srv2, "Subject: x\r\n\r\n"+body)
	d := del2.envs[0].DKIM
	if d == nil || len(d.Results) != 1 || d.Results[0].Status != dkim.PermError || !strings.HasSuffix(string(del2.messages[0]), body) {
		t.Fatalf("%+v", d)
	}
}

func TestDKIMLookupsEndAfterTheTimeout(t *testing.T) {
	old := dkimTimeout
	dkimTimeout = 50 * time.Millisecond
	t.Cleanup(func() { dkimTimeout = old })
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	srv.SetDKIM(&fakeDKIM{block: true})
	start := time.Now()
	sendOne(t, srv, "Subject: x\r\n\r\nHi.\r\n")
	if time.Since(start) > 3*time.Second {
		t.Fatal("waited too long")
	}
	if d := del.envs[0].DKIM; d == nil || d.Results[0].Status != dkim.TempError {
		t.Fatalf("%+v", d)
	}
}

func TestDKIMIsStoppedWhenTheMessageIsAborted(t *testing.T) {
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, func(c *Config) { c.MaxMessageSize = 1000 }, nil, del)
	srv.SetDKIM(&fakeDKIM{block: true})
	c := ehlo(t, srv)
	c.cmd("MAIL FROM:<a@sender.example>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: x\r\n\r\n" + strings.Repeat("too long for the limit\r\n", 100) + ".\r\n")
	c.expect(552)
	c.cmd("QUIT", 221)
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
}

func TestSubmissionDoesNotVerifyDKIM(t *testing.T) {
	s := newSubmitServer(t, false, nil)
	v := &fakeDKIM{got: make(chan []byte, 1)}
	s.SetDKIM(v)
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("Subject: x\r\n\r\nHi.\r\n.\r\n")
	c.expect(250)
	if len(v.got) != 0 || s.del.envs[0].DKIM != nil {
		t.Fatal("a submission was verified")
	}
}

// DKIMWithDNS against a fake zone: a real signature passes, a missing key is a permerror, a DNS failure a
// temperror.
func TestDKIMWithDNS(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	record, err := dkim.PublicKeyRecord(private)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := dkim.NewSigner([]dkim.Key{{Domain: "sender.example", Selector: "mailkern", Private: private}})
	if err != nil {
		t.Fatal(err)
	}
	msg := "From: a@sender.example\r\nSubject: x\r\n\r\nHi.\r\n"
	sig, err := signer.Sign(strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		zone func(*dnsq.Zone)
		want string
	}{
		"published": {func(z *dnsq.Zone) { z.Set("TXT", "mailkern._domainkey.sender.example", record) }, dkim.Pass},
		"missing":   {func(*dnsq.Zone) {}, dkim.PermError},
		"failing":   {func(z *dnsq.Zone) { z.Fail("TXT", "mailkern._domainkey.sender.example") }, dkim.TempError},
	} {
		zone := dnsq.NewZone()
		tc.zone(zone)
		res, err := DKIMWithDNS{DNS: zone}.Verify(context.Background(), bytes.NewReader(append(sig, msg...)))
		if err != nil || len(res) != 1 || res[0].Status != tc.want {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	}
}
