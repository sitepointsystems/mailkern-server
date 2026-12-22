// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dnsq"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/forward"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// outsideMX is the fake receiver on loopback: the mail server imapHost of in.example.net. No test connects elsewhere.
type outsideMX struct {
	port uint16
	cert tls.Certificate

	mu     sync.Mutex
	refuse string // the answer to RCPT, "" to take the mail
	mails  []outsideMail
}

type outsideMail struct{ from, to, data string }

func (m *outsideMX) got() []outsideMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]outsideMail(nil), m.mails...)
}

func (m *outsideMX) setRefuse(answer string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refuse = answer
}

func (m *outsideMX) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	r := bufio.NewReader(c)
	var mail outsideMail
	say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	say("220 " + imapHost)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch line = strings.TrimSpace(line); {
		case line == "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{m.cert}})
			if tc.Handshake() != nil {
				return
			}
			c, r = tc, bufio.NewReader(tc)
		case strings.HasPrefix(line, "EHLO "):
			say("250-" + imapHost + "\r\n250-8BITMIME\r\n250 STARTTLS")
		case strings.HasPrefix(line, "MAIL FROM:"):
			mail.from, _, _ = strings.Cut(strings.TrimPrefix(line, "MAIL FROM:"), " ")
			say("250 ok")
		case strings.HasPrefix(line, "RCPT TO:"):
			mail.to = strings.TrimPrefix(line, "RCPT TO:")
			m.mu.Lock()
			answer := m.refuse
			m.mu.Unlock()
			if answer == "" {
				answer = "250 ok"
			}
			say(answer)
		case line == "DATA":
			say("354 go on")
			var data strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(l, "."))
			}
			mail.data = data.String()
			m.mu.Lock()
			m.mails = append(m.mails, mail)
			m.mu.Unlock()
			say("250 2.0.0 queued")
		default:
			say("221 bye")
			return
		}
	}
}

// startOutside starts the receiver and routes the daemon's forwards to it.
func startOutside(t *testing.T) *outsideMX {
	t.Helper()
	certFile, keyFile, client := certFiles(t)
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &outsideMX{port: netip.MustParseAddrPort(ln.Addr().String()).Port(), cert: cert}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { m.serve(c) })
		}
	})
	receivingDNS.(*dnsq.Zone).Set("MX", "in.example.net", imapHost).Set("A", imapHost, "127.0.0.1")
	newForwardWorker = func(sp *spool.Forward, targets forward.Targets, tell forward.Observer, dns dnsq.Resolver, hostname string, log *slog.Logger) (*forward.Worker, error) {
		w, err := forward.New(sp, targets, tell, dns, hostname, log)
		if err == nil {
			w.SetRoute(forward.Route{Port: m.port, Allow: netip.Addr.IsLoopback, Roots: client.RootCAs})
		}
		return w, err
	}
	t.Cleanup(func() {
		newForwardWorker = forward.New
		_ = ln.Close()
		wg.Wait()
	})
	return m
}

// forwardingControlPlane answers as the PHP side does (#1754): support@example.com is the shared mailbox two with the
// alias help@, and forwards to box@in.example.net while on; while away it does not answer about a recipient.
type forwardingControlPlane struct {
	mu      sync.Mutex
	off     bool
	away    bool
	suspend bool
	store   store.Mailbox
}

func (cp *forwardingControlPlane) set(change func()) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	change()
}

func (cp *forwardingControlPlane) serve(t *testing.T) string {
	t.Helper()
	cp.store = mbTwo
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		addr, recipient := strings.CutPrefix(r.URL.Path, "/internal/v1/recipients/")
		via := map[string]string{"support@example.com": "mailbox", "help@example.com": "alias"}[addr]
		switch {
		case recipient && cp.away:
			w.WriteHeader(503)
		case recipient && via != "":
			body := map[string]any{
				"address": addr, "tenant_id": "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA", "mailbox_id": "mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",
				"store": map[string]any{"tenant": cp.store.Tenant, "mailbox": cp.store.ID}, "quota": map[string]any{"bytes": 0, "messages": 0},
				"protocols": []string{"imap"}, "state": "active", "accepts_mail": !cp.suspend, "aliases": []string{"help@example.com"},
				"mailbox_address": "support@example.com", "via": via,
			}
			if !cp.off {
				body["forward_to"] = "Box@in.example.net"
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"unknown_recipient"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// #1755, "done when" of slice S3 over real SMTP: the forward reaches the receiver once with the original sender and the
// whole message, also for an alias, and the mailbox has its copy; its own mail is not forwarded; a refusal gives the
// notice, the trace event and the alarm, and the notice is not forwarded; an address taken away stops a waiting one.
func TestTheDaemonForwardsToAnOutsideAddress(t *testing.T) {
	mx := startOutside(t)
	cp := &forwardingControlPlane{}
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	traceDir := filepath.Join(root, "spool", "trace")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envControlPlane: cp.serve(t), envServiceToken: testServiceToken, envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTraceDir: traceDir,
	})
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("EHLO client.example.org")
	expect(t, c, 250, "")
	send := func(from, to, subject, body string, beforeData func()) (message, id string) {
		t.Helper()
		_ = c.PrintfLine("MAIL FROM:<sender@example.org>")
		expect(t, c, 250, "")
		_ = c.PrintfLine("RCPT TO:<%s>", to)
		expect(t, c, 250, "")
		if beforeData != nil {
			beforeData()
		}
		_ = c.PrintfLine("DATA")
		expect(t, c, 354, "")
		message = "From: " + from + "\r\nTo: " + to + "\r\nDate: Tue, 22 Dec 2026 10:00:00 +0000\r\nMessage-ID: <" + subject + "@example.org>\r\nSubject: " + subject + "\r\n" + body
		w := c.DotWriter()
		_, _ = io.WriteString(w, message)
		_ = w.Close()
		_, reply, err := c.ReadResponse(250)
		if err != nil {
			t.Fatal(err)
		}
		return message, reply[strings.LastIndex(reply, " ")+1:]
	}
	status := func() map[string]any {
		return healthz(t, addrs.Internal)["spool"].(map[string]any)["forward"].(map[string]any)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("not %s: %v, %d mails", what, status(), len(mx.got()))
			}
		}
	}
	copies := func(containing string) int {
		n := 0
		for _, m := range delivered(t, root, mbTwo) {
			if strings.Contains(m, containing) {
				n++
			}
		}
		return n
	}
	if st := status(); st["state"] != "ok" || st["files"] != 0.0 || st["alarm"] != false {
		t.Fatalf("%v", st)
	}

	// with two attachments, one of them of 3 MiB
	part := "--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"a.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\n"
	body := "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n.Hello, s\u00f8ren\r\n" +
		part + strings.Repeat(strings.Repeat("QUJD", 19)+"\r\n", 40_000) + part + "QUJD\r\n--b--\r\n"
	message, id := send("customer@example.org", "support@example.com", "big", body, nil)
	until("sent", func() bool { return status()["sent"] == 1.0 })
	got := mx.got()
	if len(got) != 1 || got[0].from != "<sender@example.org>" || got[0].to != "<Box@in.example.net>" || !strings.HasSuffix(got[0].data, "\r\n"+message) ||
		!strings.HasPrefix(got[0].data, "X-Original-To: support@example.com\r\nDelivered-To: support@example.com\r\nReceived: ") {
		t.Fatalf("%d mails", len(got))
	}
	until("filed", func() bool { return copies(message) == 1 })

	send("customer@example.org", "help@example.com", "alias", "\r\nx\r\n", nil)
	until("sent for the alias", func() bool { return status()["sent"] == 2.0 })
	if got := mx.got(); len(got) != 2 || !strings.HasPrefix(got[1].data, "X-Original-To: help@example.com\r\nDelivered-To: support@example.com\r\n") {
		t.Fatalf("%d mails", len(got))
	}

	send("support@example.com", "support@example.com", "own", "\r\nx\r\n", nil)
	until("filed", func() bool { return copies("Subject: own\r\n") == 1 })
	if st := status(); st["queued"] != 2.0 {
		t.Fatalf("its own mail: %v", st)
	}

	mx.setRefuse("550 5.7.1 <box@in.example.net> secret-text")
	_, refused := send("customer@example.org", "support@example.com", "unwanted", "\r\nx\r\n", nil)
	until("told", func() bool { return copies("Subject: Not forwarded: unwanted\r\n") == 1 })
	until("done", func() bool { return status()["files"] == 0.0 })
	if st := status(); st["failed"] != 1.0 || st["alarm"] != true || st["queued"] != 3.0 || len(mx.got()) != 2 {
		t.Fatalf("after the refusal: %v", st)
	}
	for _, m := range delivered(t, root, mbTwo) {
		if strings.Contains(m, "Subject: Not forwarded") {
			text := strings.ReplaceAll(m, "=\r\n", "")
			if !strings.Contains(text, `The message "unwanted" from customer@example.org`) || !strings.Contains(text, "refused it (550 5.7.1)") ||
				!strings.Contains(text, "In-Reply-To: <unwanted@example.org>") || strings.Contains(text, "secret-text") {
				t.Fatalf("%s", m)
			}
		}
	}
	if copies("Subject: unwanted\r\n") != 1 {
		t.Fatal("the mailbox has no copy of the mail that was refused")
	}

	// the control plane goes away after RCPT, so the forward waits; then the address is no longer allowed
	mx.setRefuse("")
	_, stopped := send("customer@example.org", "support@example.com", "stopped", "\r\nx\r\n", func() { cp.set(func() { cp.away = true }) })
	until("waiting", func() bool { return status()["files"] == 1.0 && copies("Subject: stopped\r\n") == 1 })
	cp.set(func() { cp.away, cp.off = false, true })
	until("dropped", func() bool { return status()["skipped"] == 1.0 && status()["files"] == 0.0 })
	if len(mx.got()) != 2 {
		t.Fatal("a forward that is no longer allowed was sent")
	}

	events := func(id string) string {
		var out []string
		files, _ := os.ReadDir(traceDir)
		for _, f := range files {
			b, _ := os.ReadFile(filepath.Join(traceDir, f.Name()))
			entries, _, _ := trace.ReadSegment(bytes.NewReader(b))
			for _, e := range entries {
				if e.TraceID == id && strings.HasPrefix(e.Name, "forward_") {
					if e.Tenant != mbTwo.Tenant {
						t.Fatalf("%+v", e)
					}
					out = append(out, e.Name)
				}
			}
		}
		return strings.Join(out, " ")
	}
	for id, want := range map[string]string{id: "forward_queued forward_sent", refused: "forward_queued forward_failed", stopped: "forward_queued forward_skipped"} {
		until("in the trace: "+want+", but "+events(id), func() bool { return events(id) == want })
	}
}

// #1755: the check before each try asks afresh, and only the mailbox itself, with its saved address, counts.
func TestTheForwardTargetIsTheMailboxsOwnNow(t *testing.T) {
	cp := &forwardingControlPlane{}
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.serve(t), Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	box := forward.Mailbox{Address: "support@example.com", StoreTenant: mbTwo.Tenant, StoreMailbox: mbTwo.ID}
	ask := func(m forward.Mailbox) string {
		t.Helper()
		to, err := forwardTargets{client}.ForwardTarget(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		return to
	}
	if to := ask(box); to != "Box@in.example.net" {
		t.Fatal(to)
	}
	cp.set(func() { cp.away = true })
	if to, err := (forwardTargets{client}).ForwardTarget(context.Background(), box); err == nil || to != "" {
		t.Fatalf("an old answer was used: %q", to)
	}
	cp.set(func() { cp.away, cp.suspend = false, true })
	if to := ask(box); to != "" {
		t.Fatalf("a suspended tenant: %q", to)
	}
	cp.set(func() { cp.suspend, cp.store = false, mbOne })
	if to := ask(box); to != "" {
		t.Fatalf("another mailbox with the address: %q", to)
	}
	cp.set(func() { cp.store, cp.off = mbTwo, true })
	if to := ask(box); to != "" {
		t.Fatalf("no longer allowed: %q", to)
	}
	gone := box
	gone.Address = "gone@example.com"
	if to := ask(gone); to != "" {
		t.Fatalf("a mailbox that is gone: %q", to)
	}
}

type fakeLocal struct {
	err   error
	mails []string
}

func (f *fakeLocal) Local(_ context.Context, _, to string, msg []byte) error {
	if f.err == nil {
		f.mails = append(f.mails, to+"\n"+string(msg))
	}
	return f.err
}

// #1755: a failure is recorded and counted once, told until the mailbox has its notice, and alarms for a day; one that
// can never be queued fails at once; a host name no server takes leaves the forwards waiting; the erasure takes them.
func TestTheForwardsStatusAndNotice(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mail := &fakeLocal{err: errors.New("the spool is full")}
	f, err := openForwards(filepath.Join(t.TempDir(), "inbound"), nil, mail, dnsq.NewZone(), nil, "short", log)
	if err != nil {
		t.Fatal(err)
	}
	mem := &trace.Memory{}
	clock := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	f.tracer, f.now = mem, func() time.Time { return clock }
	entry := func(ref string) spool.ForwardEntry {
		return spool.ForwardEntry{Ref: ref, TraceID: "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1", Rcpt: 2, Mailbox: "support@example.com", StoreTenant: mbTwo.Tenant,
			StoreMailbox: mbTwo.ID, Domain: "in.example.net", From: "sender@example.org", QueuedAt: clock}
	}
	if st := f.Status(); st.Alarm || st.Error == "" {
		t.Fatalf("%+v", st)
	}
	if ok, err := f.Queue(entry("a"), nil, []byte("Subject: x\r\n\r\nx\r\n")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if st := f.Status(); !st.Alarm || st.Files != 1 {
		t.Fatalf("a forward that cannot be sent: %+v", st)
	}
	e := f.spool.Entries()[0]
	e.Attempts, e.Last = 1, spool.ForwardTry{Reason: forward.ReasonNoMX}
	for range 2 {
		if f.Failed(context.Background(), e) == nil {
			t.Fatal("told without a notice")
		}
	}
	mail.err = nil
	for range 2 {
		if err := f.Failed(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	ev := mem.Events("")
	if len(mail.mails) != 1 || !strings.Contains(mail.mails[0], "Subject: Not forwarded: x\r\n") || !strings.Contains(mail.mails[0], "Delivered-To: support@example.com\r\n") ||
		len(ev) != 1 || ev[0].Name != trace.ForwardFailed || ev[0].Data["reason"] != "no_mx" || ev[0].Seq != trace.ForwardSeq(2, trace.ForwardEnd) || f.Status().Failed != 1 {
		t.Fatalf("%q %+v", mail.mails, ev)
	}

	e.Attempts, e.NextAt, e.Last = 3, clock, spool.ForwardTry{Reason: forward.ReasonDeferred, Code: 451}
	f.Waiting(e)
	if ev := mem.Events(""); ev[1].Name != trace.ForwardWaiting || ev[1].Seq != trace.ForwardSeq(2, 3) || ev[1].Data["code"] != 451 || ev[1].Data["next_at"] != "2026-12-22T12:00:00Z" {
		t.Fatalf("%+v", ev[1])
	}

	if ok, err := f.Queue(entry("b"), nil, make([]byte, spool.MaxForwardMessage+1)); ok || err != nil || len(mail.mails) != 2 || f.Status().Failed != 2 {
		t.Fatalf("too large: %v %v", ok, err)
	}
	bad := entry("c")
	bad.Mailbox = "no address"
	if ok, err := f.Queue(bad, nil, []byte("x")); ok || err != nil || f.Status().Failed != 3 {
		t.Fatalf("an entry the spool never takes: %v %v", ok, err)
	}

	if n, err := removeWaiting(nil, f)(mbTwo.Tenant, mbTwo.ID); n != 1 || err != nil {
		t.Fatalf("erased %d: %v", n, err)
	}
	if !f.Status().Alarm {
		t.Fatal("no alarm after a failure")
	}
	clock = clock.Add(forwardAlarmFor)
	if st := f.Status(); st.Alarm || st.LastFailedAt != "2026-12-22T12:00:00Z" {
		t.Fatalf("a day later: %+v", st)
	}
}
