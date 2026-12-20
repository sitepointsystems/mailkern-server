// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// The connect-time checks over real SMTP on port 25 (#1554, S6). The tests connect from 127.0.0.1, whose reverse
// DNS passes in the test zone (init); TestTheDaemonRecordsTheTrace checks that a stored message's connection has
// its rdns event.

func TestTheDaemonRefusesAListedClientAtRCPT(t *testing.T) {
	receivingDNS.(*dnsq.Zone).Set("A", "1.0.0.127.bl.example.net", "127.0.0.2")
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envDNSBL: "bl.example.net=reject",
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
		{"EHLO client.example.org", 250, ""},
		{"MAIL FROM:<sender@example.org>", 250, ""},
		{"RCPT TO:<two@example.com>", 550, "5.7.1 Service unavailable; client host listed by bl.example.net"},
		{"RCPT TO:<postmaster@example.com>", 250, "Ok"},
		{"QUIT", 221, ""},
	} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, s.contains)
	}
	h := healthz(t, addrs.Internal)
	lists, ok := h["dnsbl"].([]any)
	if !ok || len(lists) != 1 {
		t.Fatalf("%v", h["dnsbl"])
	}
	if z := lists[0].(map[string]any); z["zone"] != "bl.example.net" || z["action"] != "reject" || z["queries_today"] != 1.0 {
		t.Fatalf("%v", z)
	}
	if d, ok := h["dnscheck"].(map[string]any); !ok || d["rdns_policy"] != "score" || d["skipped"] != 0.0 {
		t.Fatalf("%v", h["dnscheck"])
	}
}

func TestBadBlocklistSettingsStopTheDaemon(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"a bad zone":     {envDNSBL: "not a zone=reject"},
		"a bad action":   {envDNSBL: "bl.example.net=block"},
		"a bad resolver": {envDNSBL: "bl.example.net=log", envDNSBLResolver: "resolver.example.net"},
		"a bad policy":   {envRDNSPolicy: "reject"},
	} {
		env[envHostname] = "mx.example.com"
		env[envSpoolDir] = t.TempDir()
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Errorf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "is not valid") {
			t.Errorf("%s: log %s", name, logs.String())
		}
	}
}

// hangingZone is the test zone whose PTR lookups hang until their context ends.
type hangingZone struct{ *dnsq.Zone }

func (hangingZone) PTR(ctx context.Context, _ netip.Addr) ([]string, error) {
	<-ctx.Done()
	return nil, fmt.Errorf("%w: %v", dnsq.ErrTemporary, ctx.Err())
}

func TestAHangingDNSNeverDelaysTheGreeting(t *testing.T) {
	zone := receivingDNS.(*dnsq.Zone)
	receivingDNS = hangingZone{zone}
	t.Cleanup(func() { receivingDNS = zone })
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	receivingDNS = zone
	start := time.Now()
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	// the greeting waits the early-talker delay (1 s by default), and never more for DNS
	if took := time.Since(start); took > smtpd.DefaultConfig("mx.example.com").GreetingDelay+100*time.Millisecond {
		t.Fatalf("the greeting took %v", took)
	}
	// the session goes on; the HELO waits at most the reverse DNS budget, and the mail is taken
	for _, s := range []struct {
		cmd  string
		code int
	}{{"EHLO client.example.org", 250}, {"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"QUIT", 221}} {
		_ = c.PrintfLine("%s", s.cmd)
		expect(t, c, s.code, "")
	}
}
