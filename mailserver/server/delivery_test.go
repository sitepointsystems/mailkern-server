// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io/fs"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dkim"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

var (
	mbOne = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	mbTwo = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
)

// testSigner signs as example.org with selector mailkern, an Ed25519 key made when the tests start.
var testSigner *dkim.Signer

// The daemon's checks ask this zone, never the internet: example.org lets 127.0.0.1 send and publishes the
// test signer's key; every other name has no record.
func init() {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	record, err := dkim.PublicKeyRecord(private)
	if err != nil {
		panic(err)
	}
	if testSigner, err = dkim.NewSigner([]dkim.Key{{Domain: "example.org", Selector: "mailkern", Private: private}}); err != nil {
		panic(err)
	}
	zone := dnsq.NewZone()
	zone.Set("TXT", "example.org", "v=spf1 ip4:127.0.0.1 -all")
	zone.Set("TXT", "mailkern._domainkey.example.org", record)
	zone.Set("TXT", "_dmarc.example.org", "v=DMARC1; p=reject")
	// the tests connect from 127.0.0.1, whose reverse DNS passes (#1554)
	zone.Set("PTR", "127.0.0.1", "client.example.org")
	zone.Set("A", "client.example.org", "127.0.0.1")
	receivingDNS = zone
}

// mailboxFile writes a mailbox file with one@ and two@example.com, one@ the postmaster.
func mailboxFile(t *testing.T) string {
	t.Helper()
	h, err := passhash.PBKDF2{Iterations: 100_000}.Hash("mailkern-test-pw")
	if err != nil {
		t.Fatal(err)
	}
	entry := func(addr string, mb store.Mailbox) string {
		return `{"address":"` + addr + `","tenant":"` + mb.Tenant + `","mailbox":"` + mb.ID + `","password_hash":"` + h + `"}`
	}
	p := filepath.Join(t.TempDir(), "mailkern-mailboxes.json")
	body := `{"version":1,"postmaster":"one@example.com","mailboxes":[` + entry("one@example.com", mbOne) + "," + entry("two@example.com", mbTwo) + `]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// delivered reads every message in a mailbox, finding them from store.Path.
func delivered(t *testing.T, root string, mb store.Mailbox) []string {
	t.Helper()
	dir, err := store.Path(root, store.Loc{Kind: store.KindBlobs, Mailbox: mb})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			out = append(out, string(b))
		}
		return nil
	})
	return out
}

func TestTheDaemonDeliversIntoMailboxes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	for _, s := range []struct {
		cmd      string
		code     int
		contains string
	}{
		{"EHLO client.example.org", 250, "SIZE"},
		{"MAIL FROM:<sender@example.org>", 250, "Ok"},
		{"RCPT TO:<One@example.com>", 250, "Ok"},
		{"RCPT TO:<nobody@example.com>", 550, "5.1.1"},
		{"RCPT TO:<one@example.org>", 550, "Relaying denied"},
		{"RCPT TO:<two@example.com>", 250, "Ok"},
		{"DATA", 354, ""},
	} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, s.contains)
	}
	w := c.DotWriter()
	_, _ = w.Write([]byte("Subject: to the mailbox\r\n\r\nHello.\r\n"))
	_ = w.Close()
	_, reply, err := c.ReadResponse(250)
	if err != nil {
		t.Fatal(err)
	}
	trace := reply[strings.Index(reply, "tr_"):]
	trace = strings.Fields(trace)[0]
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")

	// the copies are made first, then the spool entry is removed, then the entry counts as done: wait for that
	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != 1.0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	one, two := delivered(t, root, mbOne), delivered(t, root, mbTwo)
	if len(one) != 1 || len(two) != 1 {
		t.Fatalf("%d and %d messages", len(one), len(two))
	}
	if !strings.HasPrefix(one[0], "Return-Path: <sender@example.org>\r\n"+
		"X-Original-To: one@example.com\r\nDelivered-To: one@example.com\r\n"+ // #1695: the mailbox file names no other address
		"Authentication-Results: mx.example.com;\r\n\tspf=pass smtp.mailfrom=sender@example.org;\r\n\tdkim=none;\r\n\tdmarc=permerror (no From field)\r\n"+
		"Received-SPF: pass (mx.example.com: domain of sender@example.org designates 127.0.0.1 as permitted sender)\r\n"+
		"\tclient-ip=127.0.0.1; envelope-from=\"sender@example.org\"; helo=client.example.org;\r\n"+
		"\treceiver=mx.example.com; identity=mailfrom; mechanism=\"ip4:127.0.0.1\"\r\n"+
		"X-Mailkern-Spam: no, score=4.0\r\n"+ // no Date, Message-ID or From: 1 + 1 + 2
		"Received: from client.example.org ([127.0.0.1])\r\n\tby mx.example.com (Mailkern) with ESMTP id "+trace+"\r\n\tfor <One@example.com>; ") ||
		!strings.HasSuffix(one[0], "\r\nSubject: to the mailbox\r\n\r\nHello.\r\n") {
		t.Fatalf("%q", one[0])
	}
	body := healthz(t, addrs.Internal)
	sp, dl := body["spool"].(map[string]any), body["delivery"].(map[string]any)
	if sp["files"] != 0.0 || sp["removed"] != 1.0 || dl["copies"] != 2.0 || dl["entries"] != 1.0 || dl["waiting"] != 0.0 {
		t.Fatalf("healthz: %v", body)
	}
}

// M1.9: a message signed by example.org arrives with dkim=pass; the same message changed on the way, with
// dkim=fail; and a forged result under our name is gone.
func TestTheDaemonVerifiesDKIMSignatures(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	msg := "From: sender@example.org\r\nTo: one@example.com\r\nSubject: mailkern dkim\r\n\r\nSigned.\r\n"
	sig, err := testSigner.Sign(strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	forged := "Authentication-Results: mx.example.com; dkim=pass header.d=example.net\r\n"
	signed := forged + string(sig) + msg
	tampered := string(sig) + strings.Replace(msg, "Signed.", "Changed.", 1)

	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("EHLO client.example.org")
	expect(t, c, 250, "")
	for _, m := range []string{signed, tampered} {
		for _, s := range []struct {
			cmd  string
			code int
		}{{"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"DATA", 354}} {
			_ = c.PrintfLine("%s", s.cmd)
			expect(t, c, s.code, "")
		}
		w := c.DotWriter()
		_, _ = w.Write([]byte(m))
		_ = w.Close()
		expect(t, c, 250, "queued")
	}
	// M1.10: example.org says p=reject; From example.org sent through another domain, unsigned, fails DMARC
	for _, s := range []struct {
		cmd  string
		code int
	}{{"MAIL FROM:<sender@other.example>", 250}, {"RCPT TO:<one@example.com>", 250}, {"DATA", 354}} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, "")
	}
	w := c.DotWriter()
	_, _ = w.Write([]byte("From: Accounts <accounts@example.org>\r\nSubject: mailkern forged\r\n\r\nPay now.\r\n"))
	_ = w.Close()
	expect(t, c, 550, "DMARC policy of example.org")
	// two From fields: one could be shown and the other checked, so neither is taken
	for _, s := range []struct {
		cmd  string
		code int
	}{{"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"DATA", 354}} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, "")
	}
	w = c.DotWriter()
	_, _ = w.Write([]byte("From: sender@example.org\r\nFrom: accounts@bank.example\r\nSubject: x\r\n\r\nHi.\r\n"))
	_ = w.Close()
	expect(t, c, 554, "5.6.0")
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")

	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != 2.0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	got := delivered(t, root, mbOne)
	if len(got) != 2 {
		t.Fatalf("%d messages", len(got))
	}
	pass, fail := 0, 0
	for _, m := range got {
		if strings.Contains(m, "header.d=example.net") {
			t.Fatalf("the forged result stayed: %q", m)
		}
		if !strings.Contains(m, "\tdmarc=pass (p=reject dis=none) header.from=example.org\r\n") {
			t.Fatalf("SPF is aligned, so DMARC passes: %q", m)
		}
		if strings.Contains(m, "\tdkim=pass header.d=example.org header.s=mailkern header.a=ed25519-sha256;\r\n") && strings.HasSuffix(m, "Signed.\r\n") {
			pass++
		}
		if strings.Contains(m, "\tdkim=fail (") && strings.Contains(m, "header.d=example.org") && strings.HasSuffix(m, "Changed.\r\n") {
			fail++
		}
	}
	if pass != 1 || fail != 1 {
		t.Fatalf("pass %d, fail %d:\n%q", pass, fail, got)
	}
}

// M1.11: GTUBE is refused in the session, a message at 5 points goes to Junk, one at 10 into the quarantine, and
// a forged X-Mailkern-Spam is replaced by ours.
// M1.12: a message's whole path is in the trace journal, from MAIL FROM to the mailbox, under the trace id the
// client was given; the connection's events are under the connection's id.
func TestTheDaemonRecordsTheTrace(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	traceDir := filepath.Join(root, "spool", "trace")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTraceDir: traceDir,
	})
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
	_, _ = w.Write([]byte("From: sender@example.org\r\nTo: one@example.com\r\nDate: Sun, 06 Dec 2026 10:00:00 +0000\r\nMessage-ID: <t1@example.org>\r\nSubject: hi\r\n\r\nHello.\r\n"))
	_ = w.Close()
	_, msg, err := c.ReadResponse(250)
	if err != nil {
		t.Fatal(err)
	}
	id := msg[strings.LastIndex(msg, " ")+1:]
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")

	read := func() map[string][]trace.Entry {
		out := map[string][]trace.Entry{}
		files, _ := os.ReadDir(traceDir)
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(traceDir, f.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got, _, _ := trace.ReadSegment(bytes.NewReader(b))
			for _, e := range got {
				out[e.TraceID] = append(out[e.TraceID], e)
			}
		}
		return out
	}
	names := func(es []trace.Entry) string {
		var n []string
		for _, e := range es {
			n = append(n, e.Name)
		}
		return strings.Join(n, " ")
	}
	want := "mail_from spf rcpt data_received dkim dmarc spam_verdict accepted stored"
	var events map[string][]trace.Entry
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if events = read(); names(events[id]) == want {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := names(events[id]); got != want {
		t.Fatalf("%s: %s", id, got)
	}
	conn, _, _ := strings.Cut(id, ".")
	if got := names(events[conn]); got != "connected rdns helo" { // the HELO waits for reverse DNS (#1554)
		t.Fatalf("connection: %s", got)
	}
	ev := events[id]
	stored := ev[len(ev)-1]
	if ev[0].Address != "sender@example.org" || ev[2].Address != "one@example.com" || stored.Tenant != mbOne.Tenant || stored.Seq != trace.DeliverySeq ||
		!strings.Contains(string(stored.Data), `"mailbox":"`+mbOne.ID+`"`) || !strings.Contains(string(ev[1].Data), `"result":"pass"`) {
		t.Fatalf("%+v", ev)
	}
	for _, e := range ev {
		if strings.Contains(string(e.Data), "Hello.") {
			t.Fatalf("the body is in %s", e.Name)
		}
	}
	// The lines can be on disk a moment before the journal counts them (it counts after its sync).
	tr := healthz(t, addrs.Internal)["trace"].(map[string]any)
	for tr["written"].(float64) < 11 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		tr = healthz(t, addrs.Internal)["trace"].(map[string]any)
	}
	if tr["state"] != "ok" || tr["written"].(float64) < 11 || tr["dropped"] != 0.0 {
		t.Fatalf("%v", tr)
	}
}

func TestTheDaemonJudgesSpam(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	head := "From: sender@example.org\r\nTo: one@example.com\r\nDate: Sun, 06 Dec 2026 10:00:00 +0000\r\nMessage-ID: <%s@example.org>\r\n" +
		"MIME-Version: 1.0\r\nX-Mailkern-Spam: no, score=0.0\r\nContent-Type: multipart/mixed; boundary=z\r\n\r\n--z\r\nContent-Type: text/plain\r\n\r\nHello.\r\n"
	exe := "--z\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"setup.exe\"\r\n\r\nx\r\n"
	img := "--z\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"disk.iso\"\r\n\r\nCD001 RUN.EXE;1\r\n"
	gtube := "XJS*C4JDBQADN1.NSBN3*2IDNEN*GTUBE-STANDARD-" + "ANTI-UBE-TEST-EMAIL*C.34X"
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("EHLO client.example.org")
	expect(t, c, 250, "")
	for _, m := range []struct {
		body     string
		code     int
		contains string
	}{
		{fmt.Sprintf(head, "gtube") + gtube + "\r\n--z--\r\n", 550, "refused as spam"},
		{fmt.Sprintf(head, "tag") + exe + "--z--\r\n", 250, "queued"},
		{fmt.Sprintf(head, "held") + exe + img + "--z--\r\n", 250, "queued"},
	} {
		for _, s := range []struct {
			cmd  string
			code int
		}{{"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"DATA", 354}} {
			_ = c.PrintfLine("%s", s.cmd)
			expect(t, c, s.code, "")
		}
		w := c.DotWriter()
		_, _ = w.Write([]byte(m.body))
		_ = w.Close()
		expect(t, c, m.code, m.contains)
	}
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")

	deadline := time.Now().Add(5 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != 2.0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	dl := healthz(t, addrs.Internal)["delivery"].(map[string]any)
	if dl["copies"] != 1.0 || dl["quarantined"] != 1.0 {
		t.Fatalf("delivery: %v", dl)
	}
	got := delivered(t, root, mbOne)
	if len(got) != 1 || !strings.Contains(got[0], "X-Mailkern-Spam: yes, score=5.0,\r\n\trules=executable_attachment\r\n") ||
		strings.Count(got[0], "X-Mailkern-Spam") != 1 {
		t.Fatalf("%q", got)
	}
	dir, _ := store.Path(root, store.Loc{Kind: store.KindQuarantine, Mailbox: mbOne})
	held, err := os.ReadDir(dir)
	if err != nil || len(held) != 1 {
		t.Fatalf("quarantine: %v %v", held, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, held[0].Name()))
	if !strings.Contains(string(b), "rules=executable_attachment,executable_in_disk_image\r\n") {
		t.Fatalf("%q", b)
	}
}

func TestBadMailboxSettingsStopTheDaemon(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "mailkern-plain.json")
	if err := os.WriteFile(bad, []byte(`{"version":1,"mailboxes":[{"address":"one@example.com","tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`","password_hash":"mailkern-plaintext"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	good := mailboxFile(t)
	for name, env := range map[string]map[string]string{
		"plaintext password": {envMailboxes: bad},
		"missing file":       {envMailboxes: bad + ".missing"},
		"both settings":      {envMailboxes: good, envSMTPDomains: "example.com"},
		"relative store":     {envMailboxes: good, envStoreDir: "mail"},
	} {
		env[envHostname] = "mx.example.com"
		env[envSpoolDir] = t.TempDir()
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the mailbox settings are not valid") || strings.Contains(logs.String(), "mailkern-plaintext") {
			t.Fatalf("%s: log %s", name, logs.String())
		}
	}
}

// A store that cannot be made does not stop the daemon: mail is accepted into the spool and waits, and
// /healthz says why.
func TestAnUnusableStoreKeepsMailInTheSpool(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	addrs := startDaemon(t, map[string]string{envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: filepath.Join(blocker, "store")})
	dl := healthz(t, addrs.Internal)["delivery"].(map[string]any)
	if dl["state"] != "unavailable" || dl["error"] == "" {
		t.Fatalf("healthz: %v", dl)
	}
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	for _, s := range []string{"HELO client.example.org", "MAIL FROM:<>", "RCPT TO:<two@example.com>"} {
		_ = c.PrintfLine("%s", s)
		expect(t, c, 250, "")
	}
	_ = c.PrintfLine("DATA")
	expect(t, c, 354, "")
	w := c.DotWriter()
	_, _ = w.Write([]byte("Subject: x\r\n\r\ny\r\n"))
	_ = w.Close()
	expect(t, c, 250, "queued")
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")
	if sp := healthz(t, addrs.Internal)["spool"].(map[string]any); sp["files"] != 1.0 {
		t.Fatalf("spool: %v", sp)
	}
}
