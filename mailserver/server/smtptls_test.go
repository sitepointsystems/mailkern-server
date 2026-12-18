// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// STARTTLS on port 25 with the certificate from the files or the PEM text, without ACME (#682).

// startTLSDelivery sends one message to one@example.com over STARTTLS on the receive port and checks that EHLO
// offers STARTTLS before TLS and not inside it, and never AUTH.
func startTLSDelivery(t *testing.T, smtpAddr string, clientTLS *tls.Config, subject string) {
	t.Helper()
	raw, err := net.Dial("tcp", smtpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	c := textproto.NewConn(raw)
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("EHLO client.example.org")
	_, text, err := c.ReadResponse(250)
	if err != nil || !strings.Contains(text, "\nSTARTTLS") || strings.Contains(text, "AUTH") {
		t.Fatalf("EHLO before TLS: %q %v", text, err)
	}
	_ = c.PrintfLine("STARTTLS")
	expect(t, c, 220, "2.0.0")
	conn := tls.Client(raw, clientTLS)
	if err := conn.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	tc := textproto.NewConn(conn)
	_ = tc.PrintfLine("EHLO client.example.org")
	if _, text, err = tc.ReadResponse(250); err != nil || strings.Contains(text, "STARTTLS") || strings.Contains(text, "AUTH") {
		t.Fatalf("EHLO inside TLS: %q %v", text, err)
	}
	for _, s := range []struct {
		cmd  string
		code int
	}{{"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"DATA", 354}} {
		_ = tc.PrintfLine("%s", s.cmd)
		expect(t, tc, s.code, "")
	}
	w := tc.DotWriter()
	_, _ = w.Write([]byte("From: sender@example.org\r\nSubject: " + subject + "\r\n\r\nHello over TLS.\r\n"))
	_ = w.Close()
	expect(t, tc, 250, "")
	_ = tc.PrintfLine("QUIT")
	expect(t, tc, 221, "")
}

// waitDelivered waits for n messages in one@example.com's Inbox and returns them.
func waitDelivered(t *testing.T, root string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := delivered(t, root, mbOne)
		if len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				t.Fatalf("%d messages, want %d", len(got), n)
			}
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// With the certificate files and no ACME, port 25 offers STARTTLS with that certificate, and a message sent inside
// TLS reaches the mailbox with "with ESMTPS" in our Received field.
func TestPort25OffersSTARTTLSWithTheCertificateFiles(t *testing.T) {
	certFile, keyFile, clientTLS := certFiles(t)
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCert: certFile, envTLSKey: keyFile,
	})
	startTLSDelivery(t, addrs.SMTP, clientTLS, "over starttls")
	msg := waitDelivered(t, root, 1)[0]
	if !strings.Contains(msg, "\tby "+imapHost+" (Mailkern) with ESMTPS id ") || !strings.HasSuffix(msg, "\r\nSubject: over starttls\r\n\r\nHello over TLS.\r\n") {
		t.Fatalf("%q", msg)
	}

	// TLS is offered, never required: a sender without it still delivers.
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	for _, s := range []struct {
		cmd  string
		code int
	}{{"EHLO client.example.org", 250}, {"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"DATA", 354}} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, "")
	}
	w := c.DotWriter()
	_, _ = w.Write([]byte("From: sender@example.org\r\nSubject: in clear text\r\n\r\nHello.\r\n"))
	_ = w.Close()
	expect(t, c, 250, "")
	waitDelivered(t, root, 2)
}

// The PEM text in the environment gives port 25 its STARTTLS as well.
func TestPort25OffersSTARTTLSWithThePEMText(t *testing.T) {
	certText, keyText, _, _, clientTLS := pemTexts(t)
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCertPEM: oneLine(certText), envTLSKeyPEM: keyText,
	})
	startTLSDelivery(t, addrs.SMTP, clientTLS, "over starttls")
	waitDelivered(t, root, 1)
}

// The start line says whether port 25 offers STARTTLS.
func TestTheStartLineSaysWhetherPort25OffersSTARTTLS(t *testing.T) {
	certFile, keyFile, _ := certFiles(t)
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"with the files":   {map[string]string{envTLSCert: certFile, envTLSKey: keyFile}, `"smtp_starttls":true`},
		"without anything": {map[string]string{}, `"smtp_starttls":false`},
	} {
		env := c.env
		env[envHostname], env[envSMTPDomains], env[envSpoolDir], env[envTraceDir] = imapHost, "example.com", t.TempDir(), off
		ctx, cancel := context.WithCancel(context.Background())
		ready := make(chan listening, 1)
		done := make(chan int, 1)
		var logs bytes.Buffer
		go func() {
			done <- run(ctx, []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, func(k string) string { return env[k] }, &bytes.Buffer{}, &logs, ready)
		}()
		select {
		case <-ready:
		case code := <-done:
			cancel()
			t.Fatalf("%s: exit %d: %s", name, code, logs.String())
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatalf("%s: serve did not start", name)
		}
		cancel()
		if code := <-done; code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, logs.String())
		}
		if !strings.Contains(logs.String(), c.want) {
			t.Fatalf("%s: the start line lacks %s: %s", name, c.want, logs.String())
		}
	}
}

// A certificate setting that cannot be used stops the daemon even with only port 25 on: it must not run quietly
// without the TLS it was given.
func TestABrokenCertificateStopsPort25(t *testing.T) {
	certFile, keyFile, _ := certFiles(t)
	for name, env := range map[string]map[string]string{
		"key is not a key": {envTLSCert: certFile, envTLSKey: certFile},
		"missing file":     {envTLSCert: certFile + ".missing", envTLSKey: keyFile},
		"bad PEM text":     {envTLSCertPEM: "not a certificate", envTLSKeyPEM: "not a key"},
	} {
		env[envHostname], env[envSMTPDomains], env[envSpoolDir], env[envTraceDir] = imapHost, "example.com", t.TempDir(), off
		var logs bytes.Buffer
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, func(k string) string { return env[k] }, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the SMTP TLS settings are not valid") || strings.Contains(logs.String(), "BEGIN") {
			t.Fatalf("%s: %s", name, logs.String())
		}
	}
}
