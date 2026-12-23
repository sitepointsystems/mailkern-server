// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
)

// startDaemon runs serve with SMTP on a loopback port and returns its addresses; the daemon stops when the
// test ends, and its log is checked then. The spool is a temp dir unless env names one.
func startDaemon(t *testing.T, env map[string]string) listening {
	t.Helper()
	if env[envSpoolDir] == "" {
		env[envSpoolDir] = t.TempDir()
	}
	if env[envTraceDir] == "" {
		env[envTraceDir] = filepath.Join(t.TempDir(), "trace")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan listening, 1)
	done := make(chan int, 1)
	var logs bytes.Buffer
	getenv := func(k string) string { return env[k] }
	go func() {
		done <- run(ctx, []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, ready)
	}()
	var addrs listening
	select {
	case addrs = <-ready:
	case code := <-done:
		cancel()
		t.Fatalf("serve ended with %d: %s", code, logs.String())
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("serve did not start")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case code := <-done:
			if code != 0 {
				t.Errorf("serve exit %d: %s", code, logs.String())
			}
		case <-time.After(20 * time.Second):
			t.Error("serve did not stop")
		}
		listeners := 1
		for _, k := range []string{envIMAPSAddr, envSubmissionAddr, envSubmissionsAddr, envJMAPAddr, envCalDAVAddr, envCardDAVAddr} {
			if env[k] != "" {
				listeners++
			}
		}
		for _, want := range []string{`"mail_listeners":` + strconv.Itoa(listeners), `"msg":"smtp connected"`, `"msg":"mk-mail stopped"`} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("the log lacks %s:\n%s", want, logs.String())
			}
		}
	})
	return addrs
}

func expect(t *testing.T, c *textproto.Conn, code int, contains string) {
	t.Helper()
	got, msg, err := c.ReadResponse(code)
	if err != nil || !strings.Contains(msg, contains) {
		t.Fatalf("got %d %q (%v), want %d with %q", got, msg, err, code, contains)
	}
}

// healthz returns the decoded /healthz body.
func healthz(t *testing.T, addr string) map[string]any {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body["status"] != "ok" {
		t.Fatalf("healthz: %v %v", body, err)
	}
	return body
}

// sendOne sends one message to someone@example.com and returns the reply to its end of DATA.
func sendOne(t *testing.T, addr, message string, wantCode int, wantText string) {
	t.Helper()
	c, err := textproto.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "mx.example.com ESMTP") // after the greeting delay
	for _, s := range []struct {
		cmd      string
		code     int
		contains string
	}{
		{"EHLO client.example.org", 250, "SIZE 26214400"},
		{"MAIL FROM:<sender@example.org>", 250, "Ok"},
		{"RCPT TO:<someone@example.com>", 250, "Ok"},
		{"RCPT TO:<someone@example.org>", 550, "Relaying denied"},
		{"RCPT TO:<someone%example.org@example.net>", 550, "Relaying denied"},
	} {
		if err := c.PrintfLine("%s", s.cmd); err != nil {
			t.Fatal(err)
		}
		expect(t, c, s.code, s.contains)
	}
	_ = c.PrintfLine("DATA")
	if wantCode != 250 {
		expect(t, c, wantCode, wantText)
		return
	}
	expect(t, c, 354, "")
	w := c.DotWriter()
	_, _ = io.WriteString(w, message)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	expect(t, c, 250, wantText)
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "Bye")
}

func TestTheDaemonSpoolsAcceptedMail(t *testing.T) {
	dir := t.TempDir()
	addrs := startDaemon(t, map[string]string{envHostname: "mx.example.com", envSMTPDomains: " example.com ,example.net", envSpoolDir: dir})
	if body := healthz(t, addrs.Internal); body["spool"].(map[string]any)["state"] != "ok" || body["spool"].(map[string]any)["files"] != 0.0 {
		t.Fatalf("healthz before: %v", body)
	}
	if l := healthz(t, addrs.Internal)["listeners"].([]any); len(l) != 1 || l[0] != "smtp" {
		t.Fatalf("listeners: %v", l)
	}

	sendOne(t, addrs.SMTP, "Subject: test\r\n\r\n.hello\r\n", 250, "queued as tr_")

	emls, _ := filepath.Glob(filepath.Join(dir, "*.eml"))
	envs, _ := filepath.Glob(filepath.Join(dir, "*.env"))
	if len(emls) != 1 || len(envs) != 1 {
		t.Fatalf("spool: %v %v", emls, envs)
	}
	got, _ := os.ReadFile(emls[0])
	if string(got) != "Subject: test\r\n\r\n.hello\r\n" {
		t.Fatalf("spooled %q", got)
	}
	data, _ := os.ReadFile(envs[0])
	env, err := spool.ReadEnvelope(data)
	if err != nil || env.MailFrom != "sender@example.org" || len(env.Recipients) != 1 || env.Recipients[0] != "someone@example.com" || env.Verdict != "accept" || env.RemoteIP != "127.0.0.1" {
		t.Fatalf("envelope %+v, %v", env, err)
	}
	sp := healthz(t, addrs.Internal)["spool"].(map[string]any)
	if sp["files"] != 1.0 || sp["bytes"] != float64(len(got)) || sp["spooled"] != 1.0 {
		t.Fatalf("healthz after: %v", sp)
	}
}

func TestWithoutDomainsEveryRecipientIsDeferred(t *testing.T) {
	addrs := startDaemon(t, map[string]string{envHostname: "mx.example.com"})
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("HELO client.example.org")
	expect(t, c, 250, "mx.example.com")
	_ = c.PrintfLine("MAIL FROM:<>")
	expect(t, c, 250, "Ok")
	_ = c.PrintfLine("RCPT TO:<someone@example.com>")
	expect(t, c, 451, "4.3.0")
	_ = c.PrintfLine("QUIT")
	expect(t, c, 221, "")
}

// The image has no data volume yet (it comes with the deploy slice), so there the spool cannot be made: the
// daemon must still run, answer 451 and say why.
func TestAnUnusableSpoolAnswers451AndHealthzSaysSo(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	addrs := startDaemon(t, map[string]string{envHostname: "mx.example.com", envSMTPDomains: "example.com", envSpoolDir: filepath.Join(blocker, "spool")})
	sp := healthz(t, addrs.Internal)["spool"].(map[string]any)
	if sp["state"] != "unavailable" || sp["error"] == "" {
		t.Fatalf("healthz: %v", sp)
	}
	sendOne(t, addrs.SMTP, "", 451, "cannot be spooled now")
}

func TestBadSpoolSettingsStopTheDaemon(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"bytes not a number": {envSpoolMaxBytes: "lots"},
		"bytes over":         {envSpoolMaxBytes: "68719476737"},
		"files over":         {envSpoolMaxFiles: "1000001"},
		"files zero":         {envSpoolMaxFiles: "0"},
		"age not a duration": {envSpoolAgeAlarm: "soon"},
		"age over":           {envSpoolAgeAlarm: "25h"},
		"relative dir":       {envSpoolDir: "spool"},
		"cap below 1 msg":    {envSpoolMaxBytes: "1000"},
	} {
		env[envHostname] = "mx.example.com"
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the spool settings are not valid") {
			t.Fatalf("%s: log %s", name, logs.String())
		}
	}
}

func TestABadHostnameStopsTheDaemon(t *testing.T) {
	var logs bytes.Buffer
	env := func(k string) string {
		if k == envHostname {
			return "not a host name"
		}
		return ""
	}
	if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, env, &bytes.Buffer{}, &logs, nil); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(logs.String(), "the SMTP settings are not valid") {
		t.Fatalf("log: %s", logs.String())
	}
}
