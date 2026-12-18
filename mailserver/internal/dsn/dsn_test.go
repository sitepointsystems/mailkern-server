package dsn

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

const host = "mail.example.com"

var now = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func failed() controlplane.Report {
	return controlplane.Report{
		ID: "rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM", Failed: true, Mailbox: "one@mail.example.com", Recipient: "friend@example.net",
		Status: "5.1.1", Diagnostic: "smtp; 550 5.1.1 user unknown", OccurredAt: now.Add(-time.Minute),
		MessageID: "<tr_ABC.1@mail.example.com>", Subject: "Grüße zum Fest", SentAt: now.Add(-time.Hour),
		Headers: "From: one@mail.example.com\r\nTo: friend@example.net\r\nSubject: =?utf-8?q?Gr=C3=BC=C3=9Fe?=\r\n",
	}
}

func parse(t testing.TB, msg []byte) *mimeparse.Message {
	t.Helper()
	m, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		t.Fatalf("%v\n%s", err, msg)
	}
	return m
}

func types(m *mimeparse.Message) []string {
	var out []string
	for _, p := range m.Parts {
		out = append(out, p.ContentType.Type+"/"+p.ContentType.Subtype)
	}
	return out
}

func TestFailedReport(t *testing.T) {
	msg, err := Build(failed(), host, now)
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, msg)
	if got := strings.Join(types(m), ","); got != "multipart/report,text/plain,message/delivery-status,text/rfc822-headers" {
		t.Fatalf("parts %s\n%s", got, msg)
	}
	s := string(msg)
	for _, want := range []string{
		"From: Mail Delivery System <MAILER-DAEMON@mail.example.com>\r\n",
		"To: <one@mail.example.com>\r\n",
		"Message-ID: <rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM@mail.example.com>\r\n",
		"In-Reply-To: <tr_ABC.1@mail.example.com>\r\n",
		"Auto-Submitted: auto-replied\r\n",
		"report-type=delivery-status",
		"Reporting-MTA: dns; mail.example.com\r\n",
		"\r\n\r\nFinal-Recipient: rfc822; friend@example.net\r\nAction: failed\r\nStatus: 5.1.1\r\nDiagnostic-Code: smtp; 550 5.1.1 user unknown\r\n",
		"Last-Attempt-Date: Sun, 06 Dec 2026 11:59:00 +0000\r\n",
		"Arrival-Date: Sun, 06 Dec 2026 11:00:00 +0000\r\n",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("no %q in\n%s", want, s)
		}
	}
	if m.Subject == nil || m.Subject.Decoded != "Undelivered mail: Grüße zum Fest" {
		t.Fatalf("subject %+v", m.Subject)
	}
	for _, d := range m.Defects {
		t.Errorf("defect %+v", d)
	}
}

func TestDelayedReportWithoutHeaders(t *testing.T) {
	r := failed()
	r.Failed, r.Status, r.Diagnostic, r.Headers, r.Subject = false, "4.4.7", "TransientCommunicationFailure", "", ""
	msg, err := Build(r, host, now)
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, msg)
	if got := strings.Join(types(m), ","); got != "multipart/report,text/plain,message/delivery-status" {
		t.Fatalf("parts %s", got)
	}
	s := string(msg)
	if !strings.Contains(s, "Action: delayed\r\nStatus: 4.4.7\r\nDiagnostic-Code: X-Mailkern; TransientCommunicationFailure\r\n") ||
		!strings.Contains(s, "Subject: Delayed mail (still trying)\r\n") {
		t.Fatal(s)
	}
}

// A UTF-8 header section is message/global-headers (RFC 6533).
func TestUTF8HeadersAreGlobalHeaders(t *testing.T) {
	r := failed()
	r.Headers = "From: one@mail.example.com\r\nSubject: Grüße\r\n"
	msg, _ := Build(r, host, now)
	if !strings.Contains(string(msg), "Content-Type: message/global-headers\r\n\r\nFrom: one@") {
		t.Fatal(string(msg))
	}
}

// Nothing from outside can add a field or a part.
func TestNoInjection(t *testing.T) {
	r := failed()
	r.Subject = "hi\r\nBcc: victim@example.org"
	r.Diagnostic = "smtp; 550 no\r\nX-Evil: 1\r\n\r\n--boundary"
	r.MessageID = "<a@b>\r\nX-Evil: 2"
	msg, err := Build(r, host, now)
	if err != nil {
		t.Fatal(err)
	}
	s := string(msg)
	if strings.Contains(s, "\r\nBcc:") || strings.Contains(s, "\r\nX-Evil:") || strings.Contains(s, "In-Reply-To") {
		t.Fatal(s)
	}
	for name, change := range map[string]func(*controlplane.Report){
		"mailbox":   func(r *controlplane.Report) { r.Mailbox = "one@mail.example.com>\r\nBcc: x@example.org" },
		"recipient": func(r *controlplane.Report) { r.Recipient = "a@example.net\r\nX: y" },
		"status":    func(r *controlplane.Report) { r.Status = "5.1.1\r\nX: y" },
		"id":        func(r *controlplane.Report) { r.ID = "rpt_x>\r\nX: y" },
	} {
		r := failed()
		change(&r)
		if _, err := Build(r, host, now); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := Build(failed(), "bad host\r\n", now); err == nil {
		t.Fatal("bad hostname accepted")
	}
}

// FuzzBuild feeds the free text of a report: never a panic, always a report the parser reads with its parts, and no
// field beyond our own at the top.
func FuzzBuild(f *testing.F) {
	f.Add("Grüße", "smtp; 550 5.1.1 user unknown", "<a@example.com>", true)
	f.Add("\r\nBcc: x@example.org", "\r\n--mk-report-\r\n", "<x>", false)
	f.Fuzz(func(t *testing.T, subject, diagnostic, messageID string, failedKind bool) {
		r := failed()
		r.Subject, r.Diagnostic, r.MessageID, r.Failed = subject, diagnostic, messageID, failedKind
		if !failedKind {
			r.Status = "4.0.0"
		}
		msg, err := Build(r, host, now)
		if err != nil {
			t.Fatal(err)
		}
		m := parse(t, msg)
		if len(m.Parts) != 4 {
			t.Fatalf("%d parts", len(m.Parts))
		}
		allowed := map[string]bool{"from": true, "to": true, "subject": true, "date": true, "message-id": true, "in-reply-to": true,
			"references": true, "auto-submitted": true, "mime-version": true, "content-type": true}
		for _, fl := range m.Fields {
			if !allowed[strings.ToLower(fl.Name)] {
				t.Fatalf("field %q", fl.Name)
			}
		}
	})
}
