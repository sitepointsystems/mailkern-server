// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package dsn

import (
	"strings"
	"testing"
	"time"
)

func expired() Expired {
	return Expired{
		ID: "tr_01KC0Q3W5Z9N7RB4XAV2D6HJTM.1", Sender: "sender@example.net",
		Recipients: []ExpiredRecipient{{Address: "full@example.com", Reason: ReasonMailboxFull}, {Address: "Gone@example.com", Reason: ReasonUnknownRecipient}},
		Subject:    "Quarterly figures", MessageID: "<abc.1@example.net>", ReceivedAt: now.Add(-72 * time.Hour), Waited: 72 * time.Hour,
		Headers: "From: sender@example.net\r\nTo: full@example.com\r\nSubject: Quarterly figures\r\n",
	}
}

func TestExpiredNamesEveryRecipientWithItsOwnStatus(t *testing.T) {
	msg, err := BuildExpired(expired(), host, "example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	m := parse(t, msg)
	if got := strings.Join(types(m), ","); got != "multipart/report,text/plain,message/delivery-status,text/rfc822-headers" {
		t.Fatalf("parts %s\n%s", got, msg)
	}
	s := string(msg)
	for _, want := range []string{
		"From: Mail Delivery System <MAILER-DAEMON@example.com>\r\n",
		"To: <sender@example.net>\r\n",
		"Message-ID: <tr_01KC0Q3W5Z9N7RB4XAV2D6HJTM.1@mail.example.com>\r\n",
		"In-Reply-To: <abc.1@example.net>\r\n",
		"Auto-Submitted: auto-replied\r\n",
		"Final-Recipient: rfc822; full@example.com\r\nAction: failed\r\nStatus: 5.2.2\r\nDiagnostic-Code: X-Mailkern; 552 5.2.2 Mailbox full\r\n",
		"Final-Recipient: rfc822; Gone@example.com\r\nAction: failed\r\nStatus: 5.1.1\r\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q\n%s", want, s)
		}
	}
	if strings.Count(s, "Final-Recipient:") != 2 {
		t.Fatalf("not one block per recipient\n%s", s)
	}
	text := strings.ReplaceAll(s, "=\r\n", "") // the text part, its soft line breaks undone
	for _, want := range []string{"full@example.com: the mailbox is full", "waited 3 days", "Gone@example.com: this address no longer exists here", "Quarterly figures"} {
		if !strings.Contains(text, want) {
			t.Errorf("the text lacks %q:\n%s", want, text)
		}
	}
}

// #1776: a suspended tenant's recipient gets its own status and its own wait, and the notification does not say why.
func TestExpiredForASuspendedTenant(t *testing.T) {
	e := expired()
	e.Recipients = append(e.Recipients, ExpiredRecipient{Address: "held@example.com", Reason: ReasonTenantSuspended, Waited: 30 * 24 * time.Hour})
	msg, err := BuildExpired(e, host, "example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(msg), "=\r\n", "")
	for _, want := range []string{
		"Final-Recipient: rfc822; held@example.com\r\nAction: failed\r\nStatus: 5.2.1\r\n",
		"held@example.com: the mailbox is not accepting mail. It waited 30 days",
		"full@example.com: the mailbox is full. It waited 3 days",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q\n%s", want, s)
		}
	}
	if strings.Contains(strings.ToLower(s), "suspend") {
		t.Fatalf("the notification says the tenant is suspended\n%s", s)
	}
}

func TestExpiredAddsNoHeaderFieldFromCRLF(t *testing.T) {
	e := expired()
	e.Subject = "Hi\r\nBcc: victim@example.org"
	if msg, err := BuildExpired(e, host, "example.com", now); err != nil {
		t.Fatal(err)
	} else if strings.Contains(string(msg), "\r\nBcc:") {
		t.Fatalf("the subject added a field\n%s", msg)
	}
	e = expired()
	e.Recipients[0].Address = "a@example.com\r\nBcc: victim@example.org"
	if _, err := BuildExpired(e, host, "example.com", now); err == nil {
		t.Fatal("an address with CR/LF was taken")
	}
	e = expired()
	e.Sender = "s@example.net>\r\nBcc: x@example.org"
	if _, err := BuildExpired(e, host, "example.com", now); err == nil {
		t.Fatal("a sender with CR/LF was taken")
	}
	e = expired()
	e.Headers = "Subject: a\r\n\r\n--x--\r\nContent-Type: text/html\r\n"
	msg, err := BuildExpired(e, host, "example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(msg), "a\r\n\r\n--x--") {
		t.Fatalf("an empty line in the header section ended the part\n%s", msg)
	}
}

func TestExpiredUTF8HeadersAreGlobalHeaders(t *testing.T) {
	e := expired()
	e.Headers = "Subject: Grüße\r\n"
	msg, err := BuildExpired(e, host, "example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(types(parse(t, msg)), ","); !strings.HasSuffix(got, "message/global-headers") {
		t.Fatalf("parts %s", got)
	}
	e = expired()
	e.Recipients[0].Address = "jürgen@example.com"
	msg, err = BuildExpired(e, host, "example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(msg); !strings.Contains(s, "message/global-delivery-status") || !strings.Contains(s, "Final-Recipient: utf-8; jürgen@example.com") {
		t.Fatalf("a UTF-8 recipient\n%s", s)
	}
}

func TestExpiredBoundaryIsNotInTheContent(t *testing.T) {
	for range 50 {
		msg, err := BuildExpired(expired(), host, "example.com", now)
		if err != nil {
			t.Fatal(err)
		}
		s := string(msg)
		i := strings.Index(s, `boundary="`)
		b := s[i+10:]
		b = b[:strings.IndexByte(b, '"')]
		// the boundary occurs only as delimiters: three parts, one closing, and the parameter
		if n := strings.Count(s, b); n != 1+3+1 {
			t.Fatalf("the boundary occurs %d times", n)
		}
	}
}

func TestExpiredRefusesBadInput(t *testing.T) {
	for name, change := range map[string]func(*Expired){
		"no recipients": func(e *Expired) { e.Recipients = nil },
		"bad reason":    func(e *Expired) { e.Recipients[0].Reason = "other" },
		"null sender":   func(e *Expired) { e.Sender = "" },
		"bad id":        func(e *Expired) { e.ID = "a b" },
	} {
		e := expired()
		change(&e)
		if _, err := BuildExpired(e, host, "example.com", now); err == nil {
			t.Errorf("%s: built", name)
		}
	}
	if _, err := BuildExpired(expired(), host, "bad domain", now); err == nil {
		t.Error("a bad From domain was taken")
	}
}

func TestExpiredCutsALongHeaderSection(t *testing.T) {
	e := expired()
	e.Headers = strings.Repeat("X-Long: "+strings.Repeat("a", 90)+"\r\n", 2000)
	msg, err := BuildExpired(e, host, "example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg) > MaxHeaders+8<<10 {
		t.Fatalf("%d bytes", len(msg))
	}
}
