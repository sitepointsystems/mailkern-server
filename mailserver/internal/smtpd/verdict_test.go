package smtpd

import (
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dmarc"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
)

// gtube is built from two parts, so this file holds no string that a scanner reading it would score.
var gtube = "XJS*C4JDBQADN1.NSBN3*2IDNEN*" + "GTUBE-STANDARD-ANTI-UBE-TEST-EMAIL*C.34X"

const hamMsg = "From: news@sender.example\r\nTo: known@example.com\r\nDate: Sat, 5 Dec 2026 12:00:00 +0000\r\n" +
	"Message-ID: <1@sender.example>\r\nSubject: hello\r\n\r\nHi.\r\n"

func spamServer(t *testing.T) (*Server, *fakeDeliverer, *syncBuffer) {
	t.Helper()
	del := &fakeDeliverer{readable: true}
	srv, logs := newTestServer(t, nil, nil, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	return srv, del, logs
}

func TestSpamIsRefusedAndNothingIsStored(t *testing.T) {
	srv, del, logs := spamServer(t)
	sendData(t, srv, strings.Replace(hamMsg, "Hi.", gtube, 1), 550, "5.7.1", "Message refused as spam", "trace")
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
	if c := srv.Counters(); c["spam_reject"] != 1 || c[CountDeliveryRefused] != 1 {
		t.Fatalf("%v", c)
	}
	if !strings.Contains(logs.String(), `"outcome":"reject","score":"1000.0","rules":"gtube","recipients":1,"policies":"5.0/10.0/15.0"`) {
		t.Fatalf("%s", logs)
	}
}

func TestTheVerdictGoesWithTheEnvelope(t *testing.T) {
	srv, del, _ := spamServer(t)
	sendData(t, srv, hamMsg, 250)
	exe := "From: news@sender.example\r\nDate: Sat, 5 Dec 2026 12:00:00 +0000\r\nMessage-ID: <2@sender.example>\r\n" +
		"X-Mailkern-Spam: no, score=0.0\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nSee the file.\r\n--b\r\nContent-Type: application/octet-stream\r\n" +
		"Content-Disposition: attachment; filename=\"invoice.exe\"\r\n\r\nx\r\n--b--\r\n"
	sendData(t, srv, exe, 250)
	if _, committed, _ := del.counts(); committed != 2 {
		t.Fatalf("committed %d", committed)
	}
	if o := del.envs[0].Spam; o == nil || o.Outcome != spam.Accept || o.Score != 0 || len(o.Hits) != 0 {
		t.Fatalf("%+v", o)
	}
	if o := del.envs[1].Spam; o == nil || o.Outcome != spam.Tag || o.Score != 50 || o.Hits[0].Rule != "executable_attachment" {
		t.Fatalf("%+v", o)
	}
	// a sender's own X-Mailkern-Spam never reaches the spool
	if strings.Contains(string(del.messages[1]), "X-Mailkern-Spam") {
		t.Fatalf("%q", del.messages[1])
	}
	if c := srv.Counters(); c["spam_accept"] != 1 || c["spam_tag"] != 1 {
		t.Fatalf("%v", c)
	}
}

// Stage 6: a message beyond the parser's limits is refused before it is scored.
func TestAMessageBeyondTheParsersLimitsIsRefused(t *testing.T) {
	srv, del, _ := spamServer(t)
	sendData(t, srv, strings.Repeat("X-Many: x\r\n", 1001)+"\r\nx\r\n", 554, "5.6.0", "too_many_header_fields")
	if _, committed, aborted := del.counts(); committed != 0 || aborted != 1 {
		t.Fatalf("committed %d aborted %d", committed, aborted)
	}
	if c := srv.Counters(); c["parse_refused"] != 1 || c["spam_reject"] != 0 {
		t.Fatalf("%v", c)
	}
}

// DMARC's quarantine disposition is a rule of the score (the message is otherwise clean).
func TestDMARCQuarantineScores(t *testing.T) {
	srv, del, _ := dmarcServer(t, dmarc.PolicyQuarantine)
	del.readable = true
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	sendData(t, srv, hamMsg, 250)
	o := del.envs[0].Spam
	if o == nil || o.Outcome != spam.Tag || o.Score != 50 || o.Hits[0].Rule != "dmarc_quarantine" {
		t.Fatalf("%+v", o)
	}
}

func TestWhatIsNotJudged(t *testing.T) {
	// a Delivery that cannot be read back
	del := &fakeDeliverer{}
	srv, _ := newTestServer(t, nil, nil, del)
	if err := srv.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	sendData(t, srv, gtube+"\r\n", 250)
	if del.envs[0].Spam != nil {
		t.Fatal("judged")
	}
	// without SetSpam
	srv2, del2, _ := spamServer(t)
	srv2.spam = nil
	sendData(t, srv2, gtube+"\r\n", 250)
	if del2.envs[0].Spam != nil {
		t.Fatal("judged")
	}
	// a submission: our own users' mail is not scored, and a forged X-Mailkern-Spam is dropped
	s := newSubmitServer(t, false, nil)
	s.del.readable = true
	if err := s.SetSpam(spam.DefaultThresholds); err != nil {
		t.Fatal(err)
	}
	c := s.startTLS(t)
	c.cmd("AUTH PLAIN "+plain(submitUser, submitPass), 235)
	c.cmd("MAIL FROM:<known@example.com>", 250)
	c.cmd("RCPT TO:<known@example.com>", 250)
	c.cmd("DATA", 354)
	c.send("X-Mailkern-Spam: no, score=0.0\r\nSubject: x\r\n\r\n" + gtube + "\r\n.\r\n")
	c.expect(250)
	if s.del.envs[0].Spam != nil || strings.Contains(string(s.del.messages[0]), "X-Mailkern-Spam") {
		t.Fatalf("%+v %q", s.del.envs[0].Spam, s.del.messages[0])
	}
}

func TestSetSpamChecksTheThresholds(t *testing.T) {
	srv, _ := newTestServer(t, nil, nil, nil)
	for _, bad := range []spam.Thresholds{{Tag: 100, Quarantine: 50, Reject: 150}, {Tag: 0, Quarantine: 100, Reject: 150}, {Tag: 50, Quarantine: 100, Reject: spam.MaxThreshold + 1}} {
		if err := srv.SetSpam(bad); err == nil || srv.spam != nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
	if err := srv.SetSpam(spam.Thresholds{Tag: spam.Off, Quarantine: spam.Off, Reject: 150}); err != nil {
		t.Fatal(err)
	}
}
