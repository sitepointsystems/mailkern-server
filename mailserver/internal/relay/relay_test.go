package relay

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

var ctx = context.Background()

type fakeSender struct {
	reqs []controlplane.OutboundRequest
	res  controlplane.OutboundResult
	err  error
}

func (f *fakeSender) Outbound(_ context.Context, r controlplane.OutboundRequest) (controlplane.OutboundResult, error) {
	f.reqs = append(f.reqs, r)
	return f.res, f.err
}

const message = "Date: Sun, 06 Dec 2026 06:00:00 +0000\r\nMessage-ID: <tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1@mail.example.com>\r\n" +
	"From: one@mail.example.com\r\nTo: friend@example.net\r\nSubject: hi\r\n\r\nHello.\r\n"

func outboundMsg() smtpd.OutboundMessage {
	return smtpd.OutboundMessage{TraceID: "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1", Account: "one@mail.example.com", From: "one@Mail.Example.com",
		To: []string{"friend@example.net"}, Message: []byte(message)}
}

func newRelay(t *testing.T, send *fakeSender) (*Relay, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	r, err := New("mail.example.com", send, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return time.Date(2026, 12, 6, 6, 0, 1, 0, time.UTC) }
	return r, logs
}

func queued() controlplane.OutboundResult {
	return controlplane.OutboundResult{SubmissionID: "sub_x", Created: true, Queued: []string{"friend@example.net"}}
}

// #670: the outbound path goes to SES, which rewrites Message-ID and Date and so breaks any signature made before
// it; SES signs with the domain's Easy DKIM key itself. The message is handed on unsigned: a Received field, then
// the message exactly as submitted, without any DKIM-Signature of ours.
func TestRelayHandsTheMessageOnUnsigned(t *testing.T) {
	send := &fakeSender{res: queued()}
	r, logs := newRelay(t, send)
	if err := r.Relay(ctx, outboundMsg()); err != nil {
		t.Fatal(err)
	}
	if len(send.reqs) != 1 {
		t.Fatalf("sent %d", len(send.reqs))
	}
	req := send.reqs[0]
	if req.TraceID != outboundMsg().TraceID || req.Account != "one@mail.example.com" || strings.Join(req.To, ",") != "friend@example.net" {
		t.Fatalf("%+v", req)
	}
	out := string(req.Message)
	want := "Received: by mail.example.com (Mailkern) with ESMTPSA id tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1;\r\n\tSun, 06 Dec 2026 06:00:01 +0000\r\n" + message
	if out != want {
		t.Fatalf("%q", out)
	}
	if strings.Contains(strings.ToLower(out), "dkim-signature") {
		t.Fatalf("a DKIM-Signature on the SES path: %q", out)
	}
	if strings.Contains(logs.String(), "Hello.") || strings.Contains(logs.String(), "friend@") || !strings.Contains(logs.String(), `"msg":"outbound handed"`) {
		t.Fatalf("log %s", logs.String())
	}
}

// A signature the client itself put on the message is passed on as it came; the control plane decides at SES.
func TestRelayKeepsTheClientsOwnHeader(t *testing.T) {
	send := &fakeSender{res: queued()}
	r, _ := newRelay(t, send)
	m := outboundMsg()
	own := "DKIM-Signature: v=1; a=rsa-sha256; d=example.org; s=theirs; h=from; bh=AAAA; b=BBBB\r\n"
	m.Message = []byte(own + message)
	if err := r.Relay(ctx, m); err != nil {
		t.Fatal(err)
	}
	if out := string(send.reqs[0].Message); strings.Count(out, "DKIM-Signature:") != 1 || !strings.Contains(out, own+message) {
		t.Fatalf("%q", out)
	}
}

func replyOf(t *testing.T, err error) smtpd.Reply {
	t.Helper()
	var r smtpd.Reply
	if !errors.As(err, &r) {
		t.Fatalf("not a reply: %v", err)
	}
	return r
}

func TestRelayReplies(t *testing.T) {
	cases := []struct {
		name   string
		send   *fakeSender
		msg    func(*smtpd.OutboundMessage)
		code   int
		status string
		text   string
		sent   int
	}{
		{"no domain", &fakeSender{}, func(m *smtpd.OutboundMessage) { m.From = "nobody" }, 550, "5.7.1", "cannot be sent", 0},
		{"too large", &fakeSender{}, func(m *smtpd.OutboundMessage) {
			m.Message = append([]byte(message), bytes.Repeat([]byte("x"), controlplane.MaxOutboundMessage)...)
		}, 552, "5.3.4", "too large", 0},
		{"refused", &fakeSender{err: &controlplane.OutboundRefused{Status: 422, Code: "validation_failed", Detail: "The domain is not a verified sending domain."}}, nil, 550, "5.7.1", "Not sent: The domain is not a verified", 1},
		{"refused without detail", &fakeSender{err: &controlplane.OutboundRefused{Status: 409, Code: "tenant_suspended"}}, nil, 550, "5.7.1", "cannot be sent", 1},
		{"paused for sending", &fakeSender{err: &controlplane.OutboundRefused{Status: 403, Code: "sending_paused", Detail: "This mailbox is paused for sending."}}, nil, 550, "5.7.1", "Not sent: This mailbox is paused for sending.", 1},
		{"send limit", &fakeSender{err: &controlplane.OutboundRefused{Status: 429, Code: "send_limit", Detail: "This mailbox may send to 500 recipients an hour."}}, nil, 452, "4.5.3", "Not sent: This mailbox may send to 500", 1},
		{"send limit without detail", &fakeSender{err: &controlplane.OutboundRefused{Status: 429, Code: "send_limit"}}, nil, 452, "4.5.3", "send limit is reached", 1},
		{"refused as too large", &fakeSender{err: &controlplane.OutboundRefused{Status: 413, Code: "too_large"}}, nil, 552, "5.3.4", "too large", 1},
		{"unavailable", &fakeSender{err: controlplane.ErrUnavailable}, nil, 451, "4.3.0", "try again later", 1},
		{"all suppressed", &fakeSender{res: controlplane.OutboundResult{SubmissionID: "sub_x", Suppressed: []string{"friend@example.net"}}}, nil, 550, "5.7.1", "suppression list", 1},
	}
	for _, c := range cases {
		r, _ := newRelay(t, c.send)
		m := outboundMsg()
		if c.msg != nil {
			c.msg(&m)
		}
		reply := replyOf(t, r.Relay(ctx, m))
		if reply.Code != c.code || reply.Status != c.status || !strings.Contains(reply.Text, c.text) || len(c.send.reqs) != c.sent {
			t.Fatalf("%s: %+v, sent %d", c.name, reply, len(c.send.reqs))
		}
	}
}

func TestNewChecks(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	for _, host := range []string{"", "mail example.com", "mail.example.com\r\nX: y", "a;b"} {
		if _, err := New(host, &fakeSender{}, log); err == nil {
			t.Fatalf("%q accepted", host)
		}
	}
	if _, err := New("mail.example.com", nil, log); err == nil {
		t.Fatal("no sender accepted")
	}
}
