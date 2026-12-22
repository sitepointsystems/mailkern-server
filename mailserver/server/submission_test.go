// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/textproto"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// submit sends one message from one@example.com to rcpt through a client that is already connected (and on 587
// upgraded with STARTTLS), and logs in with PLAIN.
func submit(t *testing.T, c *smtp.Client, rcpt, body string) {
	t.Helper()
	if err := c.Auth(smtp.PlainAuth("", "one@example.com", "mailkern-test-pw", imapHost)); err != nil {
		t.Fatalf("AUTH: %v", err)
	}
	if err := c.Mail("one@example.com"); err != nil {
		t.Fatalf("MAIL: %v", err)
	}
	if err := c.Rcpt(rcpt); err != nil {
		t.Fatalf("RCPT: %v", err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("DATA: %v", err)
	}
	if err := c.Quit(); err != nil {
		t.Fatal(err)
	}
}

// A message submitted on 587 or 465 by mailbox one to mailbox two is delivered into mailbox two's INBOX, with
// a Received line that says it was authenticated, our Authentication-Results for the login, and a Date and
// Message-ID when it had none.
func TestSubmissionDeliversToLocalMailboxes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	addrs := startIMAP(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
		envSubmissionAddr: "127.0.0.1:0", envSubmissionsAddr: "127.0.0.1:0",
	})
	if addrs.Submission == "" || addrs.Submissions == "" {
		t.Fatalf("%+v", addrs)
	}
	if l := strings.Join(anyStrings(healthz(t, addrs.Internal)["listeners"]), ","); !strings.Contains(l, "submission,submissions") {
		t.Fatalf("healthz listeners %s", l)
	}

	// 587: no AUTH before STARTTLS.
	pc, err := net.Dial("tcp", addrs.Submission)
	if err != nil {
		t.Fatal(err)
	}
	c, err := smtp.NewClient(pc, imapHost)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Hello("client.example.org"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.Extension("AUTH"); ok {
		t.Fatal("AUTH offered before TLS")
	}
	if err := c.StartTLS(clientTLS); err != nil {
		t.Fatal(err)
	}
	if ok, mechs := c.Extension("AUTH"); !ok || mechs != "PLAIN LOGIN" {
		t.Fatalf("AUTH %q", mechs)
	}
	submit(t, c, "two@example.com", "Subject: over 587\r\nTo: two@example.com\r\n\r\nFirst.\r\n")

	// 465: TLS from the first byte; a sender that is not the account's is refused.
	tc, err := tls.Dial("tcp", addrs.Submissions, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	c, err = smtp.NewClient(tc, imapHost)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Auth(smtp.PlainAuth("", "one@example.com", "mailkern-test-pw", imapHost)); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("two@example.com"); err == nil || !strings.Contains(err.Error(), "553") {
		t.Fatalf("another sender: %v", err)
	}
	if err := c.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("one@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("someone@example.net"); err == nil || !strings.Contains(err.Error(), "550") {
		t.Fatalf("an outside recipient: %v", err)
	}
	if err := c.Rcpt("two@example.com"); err != nil {
		t.Fatal(err)
	}
	w, _ := c.Data()
	_, _ = w.Write([]byte("Subject: over 465\r\nDate: Sun, 06 Dec 2026 06:00:00 +0000\r\nMessage-ID: <kept@example.com>\r\n" +
		"Authentication-Results: " + imapHost + "; dkim=pass header.d=example.net\r\n\r\nSecond.\r\n"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_ = c.Quit()

	var got []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = delivered(t, root, mbTwo); len(got) == 2 {
			break
		}
	}
	if len(got) != 2 {
		t.Fatalf("%d messages in mailbox two", len(got))
	}
	var first, second string
	for _, m := range got {
		if strings.Contains(m, "over 587") {
			first = m
		} else {
			second = m
		}
	}
	// Local delivery (M2.4): our verdict for the login, and only ours; the one the client forged is gone.
	verdict := "Return-Path: <one@example.com>\r\nX-Original-To: two@example.com\r\nDelivered-To: two@example.com\r\nAuthentication-Results: " + imapHost + ";\r\n\tauth=pass smtp.auth=one@example.com;\r\n" +
		"\tspf=pass (authenticated submission) smtp.mailfrom=one@example.com\r\nReceived: from "
	for _, m := range []string{first, second} {
		if !strings.Contains(m, "with ESMTPSA id tr_") || !strings.HasPrefix(m, verdict) || strings.Count(m, "Authentication-Results") != 1 {
			t.Fatalf("trace headers: %q", m)
		}
	}
	if !strings.Contains(first, "\r\nDate: ") || !strings.Contains(first, "\r\nMessage-ID: <tr_") {
		t.Fatalf("Date and Message-ID not added: %q", first)
	}
	if strings.Count(second, "Message-ID:") != 1 || !strings.Contains(second, "<kept@example.com>") {
		t.Fatalf("the client's Message-ID was not kept alone: %q", second)
	}

	// Mailbox two reads both over IMAPS: the demo path.
	ic, err := tls.Dial("tcp", addrs.IMAPS, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer ic.Close()
	m := &imapConn{t: t, conn: ic, r: bufio.NewReader(ic)}
	m.line()
	m.want("LOGIN two@example.com mailkern-test-pw", "OK")
	if u := m.want("SELECT INBOX", "OK"); !contains(u, "* 2 EXISTS") {
		t.Fatalf("%q", u)
	}
	m.want("LOGOUT", "OK")
}

// With the control plane, a message submitted for another domain is handed to /internal/v1/outbound, with the
// envelope in headers and a Received field added; a mailbox file has no outbound path (above, 550).
func TestSubmissionRelaysThroughTheControlPlane(t *testing.T) {
	type call struct {
		header http.Header
		body   string
	}
	calls := make(chan call, 4)
	var outbound atomic.Int32
	mailbox := `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",` +
		`"store":{"tenant":"` + mbOne.Tenant + `","mailbox":"` + mbOne.ID + `"},"quota":{"bytes":0,"messages":0},"protocols":["imap","smtp"],"state":"active","accepts_mail":true,"aliases":["sales@example.org"]}`
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testServiceToken {
			w.WriteHeader(401)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/internal/v1/auth" && strings.Contains(string(raw), `"password":"mailkern-test-pw"`):
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, mailbox)
		case r.URL.Path == "/internal/v1/dkim-keys/example.com":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"domain":"example.com","keys":[]}`)
		case r.URL.Path == "/internal/v1/outbound" && outbound.Add(1) > 1:
			// The second message: the mailbox's send limit is reached (M2.6).
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(429)
			io.WriteString(w, `{"type":"x","title":"Send limit reached","status":429,"code":"send_limit","detail":"This mailbox may send to 500 recipients an hour."}`)
		case r.URL.Path == "/internal/v1/outbound":
			calls <- call{r.Header.Clone(), string(raw)}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			io.WriteString(w, `{"submission_id":"sub_01KC0Q3W5Z9N7RB4XAV2D6HJTM","created":true,"recipients":[{"to":"someone@example.net","state":"queued"}]}`)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"not_local"}`)
		}
	}))
	t.Cleanup(cp.Close)
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	certFile, keyFile, clientTLS := certFiles(t)
	addrs := startDaemon(t, map[string]string{
		envHostname: imapHost, envControlPlane: cp.URL, envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile, envSubmissionsAddr: "127.0.0.1:0",
	})
	tc, err := tls.Dial("tcp", addrs.Submissions, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	c, err := smtp.NewClient(tc, imapHost)
	if err != nil {
		t.Fatal(err)
	}
	submit(t, c, "someone@example.net", "From: one@example.com\r\nTo: someone@example.net\r\nSubject: out\r\n\r\nHello.\r\n")
	var got call
	select {
	case got = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing handed to the control plane")
	}
	h := got.header
	if h.Get("Content-Type") != "message/rfc822" || h.Get("Mailkern-Account") != "one@example.com" || h.Get("Mailkern-Mail-From") != "one@example.com" ||
		h.Get("Mailkern-Rcpt-To") != "someone@example.net" || !strings.HasPrefix(h.Get("Mailkern-Trace-Id"), "tr_") {
		t.Fatalf("headers %v", h)
	}
	trace := h.Get("Mailkern-Trace-Id")
	if !strings.HasPrefix(got.body, "Received: by "+imapHost+" (Mailkern) with ESMTPSA id "+trace+";\r\n\t") ||
		!strings.Contains(got.body, "\r\nMessage-ID: <"+trace+"@"+imapHost+">\r\n") || !strings.HasSuffix(got.body, "Subject: out\r\n\r\nHello.\r\n") {
		t.Fatalf("%q", got.body)
	}

	// The control plane refuses the next one for the mailbox's send limit: the client hears a temporary 452 after
	// DATA, with the reason, and keeps the message. It is sent as the mailbox's alias (M5.2b), which the control
	// plane's answer names, so MAIL FROM takes it.
	tc, err = tls.Dial("tcp", addrs.Submissions, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	c, err = smtp.NewClient(tc, imapHost)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Auth(smtp.PlainAuth("", "one@example.com", "mailkern-test-pw", imapHost)); err != nil {
		t.Fatal(err)
	}
	if err := c.Mail("other@example.org"); err == nil || !strings.Contains(err.Error(), "553") {
		t.Fatalf("an address that is not the mailbox's: %v", err)
	}
	if err := c.Mail("sales@example.org"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("someone@example.net"); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "From: sales@example.org\r\nTo: someone@example.net\r\nSubject: again\r\n\r\nHello.\r\n")
	var limited *textproto.Error
	if err := w.Close(); !errors.As(err, &limited) || limited.Code != 452 || !strings.HasPrefix(limited.Msg, "4.5.3 Not sent: This mailbox may send to 500") {
		t.Fatalf("DATA: %v", err)
	}
}
