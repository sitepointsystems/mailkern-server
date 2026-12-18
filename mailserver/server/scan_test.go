// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scanMarker is what the stand-in for clamd reports as found: a harmless string, so no test virus is in the repository.
const scanMarker = "MAILKERN-FAKE-VIRUS-MARKER"

// standInClamd answers clamd's VERSION and INSTREAM on a loopback port, and returns its address.
func standInClamd(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go answerAsClamd(conn)
		}
	}()
	return "tcp://" + ln.Addr().String()
}

func answerAsClamd(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(conn)
	cmd, err := r.ReadString(0)
	if err != nil {
		return
	}
	if cmd == "zVERSION\x00" {
		_, _ = io.WriteString(conn, "ClamAV 1.5.5/28196/Sun Nov 29 06:25:42 2026\x00")
		return
	}
	var data bytes.Buffer
	for {
		var n uint32
		if binary.Read(r, binary.BigEndian, &n) != nil {
			return
		}
		if n == 0 {
			break
		}
		if _, err := io.CopyN(&data, r, int64(n)); err != nil {
			return
		}
	}
	answer := "stream: OK\x00"
	if strings.Contains(data.String(), scanMarker) {
		answer = "stream: Mailkern.Fake.Marker FOUND\x00"
	}
	_, _ = io.WriteString(conn, answer)
}

// sendScanned sends one message to one@example.com and checks the answer to its end of DATA.
func sendScanned(t *testing.T, addr, text string, code int, contains string) {
	t.Helper()
	c, err := textproto.Dial("tcp", addr)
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
	_, _ = io.WriteString(w, "From: sender@example.org\r\nTo: one@example.com\r\nDate: Sun, 06 Dec 2026 10:00:00 +0000\r\n"+
		"Message-ID: <scan@example.org>\r\nX-Mailkern-Virus: clean (forged)\r\nSubject: x\r\n\r\n"+text+"\r\n")
	_ = w.Close()
	expect(t, c, code, contains)
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")
}

// With MK_MAIL_SCAN_ADDR mail received on port 25 is scanned: a virus is refused, what is clean is delivered with the
// scan's field, and /healthz names the scanner's engine and signatures.
func TestTheDaemonScansForViruses(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envScanAddr: standInClamd(t), envScanTimeout: "10s",
	})
	sendScanned(t, addrs.SMTP, "See "+scanMarker, 550, "Message refused: it contains a virus (Mailkern.Fake.Marker)")
	sendScanned(t, addrs.SMTP, "Hello.", 250, "queued")
	var got []string
	for deadline := time.Now().Add(5 * time.Second); len(got) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if healthz(t, addrs.Internal)["delivery"].(map[string]any)["copies"] == 1.0 {
			got = delivered(t, root, mbOne)
		}
	}
	if len(got) != 1 || strings.Count(got[0], "X-Mailkern-Virus") != 1 || !strings.Contains(got[0], "X-Mailkern-Virus: clean (clamav 1.5.5/28196)\r\n") {
		t.Fatalf("%q", got)
	}
	scan := healthz(t, addrs.Internal)["virus_scanning"].(map[string]any)
	if scan["scanner"] != "clamav" || scan["state"] != "ok" || scan["engine"] != "clamav 1.5.5" || scan["signatures"] != "28196" {
		t.Fatalf("%v", scan)
	}
}

// A scanner that is away does not stop the daemon: the mail is deferred, and /healthz says why.
func TestTheDaemonStartsWithoutItsScanner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := ln.Addr().String()
	ln.Close()
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envScanAddr: "tcp://" + gone,
	})
	sendScanned(t, addrs.SMTP, "Hello.", 451, "could not be checked for viruses")
	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["virus_scanning"].(map[string]any)["state"] != "unreachable" {
		if time.Now().After(deadline) {
			t.Fatalf("%v", healthz(t, addrs.Internal)["virus_scanning"])
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheScannersSettings(t *testing.T) {
	get := func(env map[string]string) func(string) string { return func(k string) string { return env[k] } }
	if s, err := openScanner(get(nil)); s != nil || err != nil {
		t.Fatalf("no address: %v %v", s, err)
	}
	if s, err := openScanner(get(map[string]string{envScanTimeout: "30s", envScanMaxBytes: "1048576", envScanConcurrency: "2"})); s != nil || err != nil {
		t.Fatalf("limits without an address: %v %v", s, err)
	}
	for _, addr := range []string{"tcp://clamav:3310", "unix:///run/clamav/clamd.sock"} {
		s, err := openScanner(get(map[string]string{envScanAddr: addr, envScanTimeout: "30s", envScanMaxBytes: "1048576", envScanConcurrency: "2"}))
		if err != nil || s == nil || s.Name() != "clamav" {
			t.Fatalf("%s: %v %v", addr, s, err)
		}
	}
	for name, env := range map[string]map[string]string{
		"an address without a scheme": {envScanAddr: "clamav:3310"},
		"an address of HTTP":          {envScanAddr: "http://clamav:3310"},
		"a timeout without a unit":    {envScanTimeout: "60"},
		"a timeout of zero":           {envScanTimeout: "0s"},
		"a timeout too short":         {envScanTimeout: "1s"},
		"a timeout too long":          {envScanTimeout: "301s"},
		"a size that is no number":    {envScanMaxBytes: "25M"},
		"a size of zero":              {envScanMaxBytes: "0"},
		"a size too large":            {envScanMaxBytes: "52428801"},
		"no slots":                    {envScanConcurrency: "0"},
		"negative slots":              {envScanConcurrency: "-1"},
		"too many slots":              {envScanConcurrency: "33"},
	} {
		if s, err := openScanner(get(env)); err == nil || s != nil || !strings.Contains(err.Error(), "MK_MAIL_SCAN_") {
			t.Errorf("%s: %v %v", name, s, err)
		}
		env[envHostname], env[envSpoolDir], env[envTraceDir] = "mx.example.com", t.TempDir(), off
		var logs bytes.Buffer
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, get(env), &bytes.Buffer{}, &logs, nil); code != 1 ||
			!strings.Contains(logs.String(), "the virus scanner's settings are not valid") {
			t.Errorf("%s: exit %d: %s", name, code, logs.String())
		}
	}
}
