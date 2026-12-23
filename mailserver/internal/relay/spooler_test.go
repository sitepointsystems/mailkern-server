// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

var errDown = fmt.Errorf("%w: status 503", controlplane.ErrUnavailable)

// fakeCP is the control plane's sending path: the trace id is the idempotency key, as in the real one.
type fakeCP struct {
	mu     sync.Mutex
	calls  []controlplane.OutboundRequest
	stored map[string]int
	answer func(controlplane.OutboundRequest) error // nil: 201
	onCall func(controlplane.OutboundRequest)
}

func newFakeCP() *fakeCP { return &fakeCP{stored: map[string]int{}} }

func (f *fakeCP) Outbound(_ context.Context, r controlplane.OutboundRequest) (controlplane.OutboundResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r)
	if f.onCall != nil {
		f.onCall(r)
	}
	if f.answer != nil {
		if err := f.answer(r); err != nil {
			return controlplane.OutboundResult{}, err
		}
	}
	created := f.stored[r.TraceID] == 0
	f.stored[r.TraceID]++
	return controlplane.OutboundResult{SubmissionID: "sub_" + r.TraceID[3:8], Created: created, Queued: r.To}, nil
}

func (f *fakeCP) traces() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.TraceID)
	}
	return out
}

type fakeReporter struct {
	mu   sync.Mutex
	to   []string
	msgs [][]byte
	err  error
}

func (f *fakeReporter) Local(_ context.Context, traceID, to string, msg []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.to, f.msgs = append(f.to, to), append(f.msgs, msg)
	return nil
}

func newOutSpool(t *testing.T, dir string, change func(*spool.OutboundConfig)) *spool.Outbound {
	t.Helper()
	cfg := spool.DefaultOutboundConfig(dir)
	if change != nil {
		change(&cfg)
	}
	o, err := spool.NewOutbound(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// spoolingRelay is a relay whose sending path does not answer, spooling into o.
func spoolingRelay(t *testing.T, o *spool.Outbound) *Relay {
	t.Helper()
	r, _ := newRelay(t, &fakeSender{err: errDown})
	if r.Spools() {
		t.Fatal("a relay without the spool says it spools")
	}
	r.SetSpool(o)
	if !r.Spools() {
		t.Fatal("a relay with the spool does not say so") // smtpd.OutboundSpooler, for RCPT (#1553)
	}
	var _ smtpd.OutboundSpooler = r
	return r
}

func mailboxMsg(account string, n int) smtpd.OutboundMessage {
	m := outboundMsg()
	m.TraceID = fmt.Sprintf("tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.%d", n)
	m.Account, m.From, m.Tenant = account, account, "tnt_1"
	m.StoreTenant, m.StoreMailbox = "st-t", "st-"+strings.Split(account, "@")[0]
	return m
}

func newTestSpooler(t *testing.T, o *spool.Outbound, cp Sender, rep *fakeReporter) (*Spooler, *trace.Memory) {
	t.Helper()
	mem := &trace.Memory{}
	s, err := NewSpooler(o, cp, rep, mem, "mail.example.com", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.every = time.Millisecond
	return s, mem
}

// S2: only a mailbox's message is spooled, and only when the sending path does not answer.
func TestRelaySpoolsAMailboxMessageOnlyWhenTheSendingPathIsUnavailable(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	var sp *smtpd.Spooled
	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 1)); !errors.As(err, &sp) {
		t.Fatalf("a mailbox's message: %v", err)
	}
	list := o.Entries()
	if len(list) != 1 || list[0].TraceID != "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1" || list[0].Account != "one@mail.example.com" || list[0].StoreMailbox != "st-one" {
		t.Fatalf("spooled %+v", list)
	}
	msg, err := o.Read(list[0].ID)
	if err != nil || !bytes.HasPrefix(msg, []byte("Received: by mail.example.com (Mailkern) with ESMTPSA id tr_")) || !bytes.HasSuffix(msg, []byte(message)) {
		t.Fatalf("stored %q, %v", msg, err)
	}

	// an API key's message never is: its login is never cached, and a revoked key could not be told apart
	key := mailboxMsg("", 2)
	key.Account, key.APIKey, key.From = "", "key_abc", "app@mail.example.com"
	if err := r.Relay(ctx, key); !isReply(err, 451, "4.3.0") {
		t.Fatalf("an API key's message: %v", err)
	}
	// a real answer of the control plane is passed on as before, and nothing is spooled
	for _, refused := range []*controlplane.OutboundRefused{{Status: 429, Code: "send_limit"}, {Status: 403, Code: "mailbox_paused"}, {Status: 422, Code: "domain_unverified"}} {
		rr, _ := newRelay(t, &fakeSender{err: refused})
		rr.SetSpool(o)
		err := rr.Relay(ctx, mailboxMsg("one@mail.example.com", 3))
		if errors.As(err, &sp) || err == nil {
			t.Fatalf("%d was spooled", refused.Status)
		}
	}
	// a request the client refuses to send (not "unavailable") is not spooled either
	rr, _ := newRelay(t, &fakeSender{err: errors.New("controlplane: outbound: a bad sender")})
	rr.SetSpool(o)
	if err := rr.Relay(ctx, mailboxMsg("one@mail.example.com", 4)); !isReply(err, 451, "4.3.0") {
		t.Fatalf("a bad request: %v", err)
	}
	if n := len(o.Entries()); n != 1 {
		t.Fatalf("%d entries", n)
	}
	// Undo (the local copy failed) takes the entry out again
	sp.Undo()
	if n := len(o.Entries()); n != 0 {
		t.Fatalf("%d entries after Undo", n)
	}
}

func isReply(err error, code int, status string) bool {
	var r smtpd.Reply
	return errors.As(err, &r) && r.Code == code && r.Status == status
}

// S2: the local hourly cap is the lower of the mailbox's own limit and 100 recipients; past it, 452 4.5.3.
func TestRelayLocalHourlyCapWhileSpooling(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	m := mailboxMsg("one@mail.example.com", 1)
	m.To, m.SendLimitHour = []string{"a@example.net", "b@example.net"}, 3
	if err := r.Relay(ctx, m); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	m.TraceID = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2"
	if err := r.Relay(ctx, m); !isReply(err, 452, "4.5.3") {
		t.Fatalf("past the mailbox's own limit: %v", err)
	}
	// another mailbox has its own count; without a limit of its own, 100
	other := mailboxMsg("two@mail.example.com", 3)
	other.To = make([]string, 50)
	for i := range other.To {
		other.To[i] = fmt.Sprintf("r%d@example.net", i)
	}
	for i := range 2 {
		other.TraceID = fmt.Sprintf("tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.%d", 10+i)
		if err := r.Relay(ctx, other); !errors.As(err, new(*smtpd.Spooled)) {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	other.TraceID, other.To = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.20", other.To[:1]
	if err := r.Relay(ctx, other); !isReply(err, 452, "4.5.3") {
		t.Fatalf("past 100 an hour: %v", err)
	}
	// an hour later the count starts again
	r.now = func() time.Time { return time.Date(2026, 12, 6, 7, 0, 2, 0, time.UTC) }
	if err := r.Relay(ctx, other); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatalf("an hour later: %v", err)
	}
}

// S2: over the spool's limits nothing is written and the client gets 452 4.3.1.
func TestRelaySpoolFullIs452(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), func(c *spool.OutboundConfig) { c.MailboxFiles = 1 })
	r := spoolingRelay(t, o)
	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 1)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 2)); !isReply(err, 452, "4.3.1") {
		t.Fatalf("over the mailbox's share: %v", err)
	}
	if n := len(o.Entries()); n != 1 {
		t.Fatalf("%d entries", n)
	}
}

// S3, the central test: a crash after the control plane's 201 and before the removal. The restarted mk-mail hands the
// entry over again under the same trace id, and the control plane stores one message.
func TestSpoolerCrashAfterThe201StoresOneMessage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outbound")
	o := newOutSpool(t, dir, nil)
	if err := spoolingRelay(t, o).Relay(ctx, mailboxMsg("one@mail.example.com", 1)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	// "the crash": what is on disk when the 201 is given is what a restarted mk-mail finds
	crashed := filepath.Join(t.TempDir(), "outbound")
	cp := newFakeCP()
	cp.onCall = func(controlplane.OutboundRequest) {
		if len(cp.calls) == 1 {
			copyDir(t, dir, crashed)
		}
	}
	s, mem := newTestSpooler(t, o, cp, &fakeReporter{})
	s.Round(ctx)
	if n := len(o.Entries()); n != 0 {
		t.Fatalf("%d entries left after the 201", n)
	}
	restarted := newOutSpool(t, crashed, nil)
	if n := len(restarted.Entries()); n != 1 {
		t.Fatalf("the restarted spool has %d entries", n)
	}
	s2, _ := newTestSpooler(t, restarted, cp, &fakeReporter{})
	s2.Round(ctx)
	if got := cp.traces(); len(got) != 2 || got[0] != got[1] || got[0] != "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1" {
		t.Fatalf("handed over as %v", got)
	}
	if cp.stored["tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"] != 2 || len(cp.stored) != 1 {
		t.Fatalf("stored %v", cp.stored)
	}
	if n := len(restarted.Entries()); n != 0 {
		t.Fatalf("%d entries left after the second hand-over", n)
	}
	// the hand-over says when the message was really submitted, and the trace says it waited
	if cp.calls[0].SpooledAt.IsZero() || cp.calls[0].Account != "one@mail.example.com" {
		t.Fatalf("request %+v", cp.calls[0])
	}
	ev := mem.Events("tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1")
	if len(ev) != 1 || ev[0].Name != trace.OutboundHanded || ev[0].Seq != trace.OutboundSeq || ev[0].Data["spooled"] != true || ev[0].Address != "" {
		t.Fatalf("trace %+v", ev)
	}
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(to, 0o700); err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, e.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// S3: a mailbox's mail goes out in the order it was sent, and the mailboxes take turns.
func TestSpoolerKeepsEachMailboxsOrderAndTakesTurns(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	for i, acct := range []string{"one@mail.example.com", "one@mail.example.com", "one@mail.example.com", "two@mail.example.com"} {
		time.Sleep(2 * time.Millisecond) // spooled_at orders them
		if err := r.Relay(ctx, mailboxMsg(acct, i+1)); !errors.As(err, new(*smtpd.Spooled)) {
			t.Fatal(err)
		}
	}
	cp := newFakeCP()
	s, _ := newTestSpooler(t, o, cp, &fakeReporter{})
	if wait := s.Round(ctx); wait != 0 {
		t.Fatalf("a round with progress waits %v", wait)
	}
	first := cp.traces()
	if len(first) != 2 || !contains(first, "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1") || !contains(first, "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.4") {
		t.Fatalf("the first round handed over %v: each mailbox's oldest, both mailboxes", first)
	}
	s.Round(ctx)
	s.Round(ctx)
	got := cp.traces()
	want := []string{"tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2", "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.3"}
	if len(got) != 4 || got[2] != want[0] || got[3] != want[1] {
		t.Fatalf("handed over %v", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// S3: one mailbox at its send limit (429) waits 15 minutes; another's mail goes on.
func TestSpoolerOneMailboxsSendLimitDoesNotHoldBackAnother(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	for i, acct := range []string{"one@mail.example.com", "two@mail.example.com"} {
		if err := r.Relay(ctx, mailboxMsg(acct, i+1)); !errors.As(err, new(*smtpd.Spooled)) {
			t.Fatal(err)
		}
	}
	cp := newFakeCP()
	cp.answer = func(req controlplane.OutboundRequest) error {
		if req.Account == "one@mail.example.com" {
			return &controlplane.OutboundRefused{Status: 429, Code: "send_limit", Detail: "limit"}
		}
		return nil
	}
	rep := &fakeReporter{}
	s, _ := newTestSpooler(t, o, cp, rep)
	s.Round(ctx)
	left := o.Entries()
	if len(left) != 1 || left[0].Account != "one@mail.example.com" || left[0].Attempts != 1 || left[0].NextAt.Before(time.Now().Add(14*time.Minute)) {
		t.Fatalf("left %+v", left)
	}
	if len(rep.to) != 0 {
		t.Fatal("a 429 made a report")
	}
	if wait := s.Round(ctx); wait <= 0 {
		t.Fatalf("the held mailbox is tried again at once (%v)", wait)
	}
	if n := len(cp.traces()); n != 2 {
		t.Fatalf("%d hand-overs", n)
	}
}

// S3: a refusal at hand-over and an expiry each make exactly one "Not sent" report in the sender's Inbox, and the
// entry goes.
func TestSpoolerRefusalAndExpiryEachMakeOneReport(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 1)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	cp := newFakeCP()
	cp.answer = func(controlplane.OutboundRequest) error {
		return &controlplane.OutboundRefused{Status: 403, Code: "mailbox_paused", Detail: "This mailbox is paused for sending"}
	}
	rep := &fakeReporter{}
	s, mem := newTestSpooler(t, o, cp, rep)
	s.Round(ctx)
	s.Round(ctx)
	if len(rep.to) != 1 || rep.to[0] != "one@mail.example.com" || len(o.Entries()) != 0 || len(cp.traces()) != 1 {
		t.Fatalf("reports to %v, %d entries, %d hand-overs", rep.to, len(o.Entries()), len(cp.traces()))
	}
	report := string(rep.msgs[0])
	for _, want := range []string{"Subject: Not sent: hi", "To: <one@mail.example.com>", "From: Mail Delivery System <MAILER-DAEMON@mail.example.com>",
		"Final-Recipient: rfc822; friend@example.net", "Status: 5.7.1", "mailbox_paused", "This mailbox is paused for sending",
		"In-Reply-To: <tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1@mail.example.com>", "multipart/report"} {
		if !strings.Contains(report, want) {
			t.Fatalf("the report lacks %q:\n%s", want, report)
		}
	}
	if ev := mem.Events("tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"); len(ev) != 1 || ev[0].Name != trace.OutboundRefusedLater || ev[0].Data["code"] != "mailbox_paused" {
		t.Fatalf("trace %+v", ev)
	}

	// an expiry: nothing is handed over, one report
	if err := r.Relay(ctx, mailboxMsg("two@mail.example.com", 2)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	s.Round(ctx)
	s.Round(ctx)
	if len(rep.to) != 2 || rep.to[1] != "two@mail.example.com" || len(o.Entries()) != 0 || len(cp.traces()) != 1 {
		t.Fatalf("reports to %v, %d entries, %d hand-overs", rep.to, len(o.Entries()), len(cp.traces()))
	}
	if !strings.Contains(string(rep.msgs[1]), "Status: 4.4.7") || !strings.Contains(string(rep.msgs[1]), "did not answer for 24 hours") {
		t.Fatalf("the expiry report:\n%s", rep.msgs[1])
	}
	if ev := mem.Events("tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.2"); len(ev) != 1 || ev[0].Name != trace.OutboundExpired {
		t.Fatalf("trace %+v", ev)
	}
}

// S3: a report that cannot be put into the Inbox keeps the entry and is tried again; every recipient suppressed is
// a report too.
func TestSpoolerReportRetriedAndSuppressedIsReported(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 1)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	cp := newFakeCP()
	cp.answer = func(controlplane.OutboundRequest) error { return &controlplane.OutboundRefused{Status: 409, Code: "tenant_suspended"} }
	rep := &fakeReporter{err: errors.New("the inbound spool is full")}
	s, _ := newTestSpooler(t, o, cp, rep)
	s.Round(ctx)
	if left := o.Entries(); len(left) != 1 || !strings.HasPrefix(left[0].LastError, "report: ") {
		t.Fatalf("left %+v", left)
	}
	rep.err = nil
	s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	s.Round(ctx)
	if len(rep.to) != 1 || len(o.Entries()) != 0 {
		t.Fatalf("%d reports, %d entries", len(rep.to), len(o.Entries()))
	}

	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 2)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	sup := &suppressingCP{}
	s2, _ := newTestSpooler(t, o, sup, rep)
	s2.Round(ctx)
	if len(rep.to) != 2 || len(o.Entries()) != 0 || !strings.Contains(string(rep.msgs[1]), "suppression list") {
		t.Fatalf("%d reports, %d entries", len(rep.to), len(o.Entries()))
	}
}

type suppressingCP struct{}

func (suppressingCP) Outbound(_ context.Context, r controlplane.OutboundRequest) (controlplane.OutboundResult, error) {
	return controlplane.OutboundResult{SubmissionID: "sub_x", Created: true, Suppressed: r.To}, nil
}

// S3: while the sending path is still down the whole spool backs off, from 5 s doubling to 5 minutes; an answer
// resets it.
func TestSpoolerBacksOffWhileUnavailable(t *testing.T) {
	o := newOutSpool(t, t.TempDir(), nil)
	r := spoolingRelay(t, o)
	if err := r.Relay(ctx, mailboxMsg("one@mail.example.com", 1)); !errors.As(err, new(*smtpd.Spooled)) {
		t.Fatal(err)
	}
	cp := newFakeCP()
	cp.answer = func(controlplane.OutboundRequest) error { return errDown }
	s, _ := newTestSpooler(t, o, cp, &fakeReporter{})
	clock := time.Now()
	s.now = func() time.Time { return clock }
	var waits []time.Duration
	for range 8 {
		waits = append(waits, s.Round(ctx))
		clock = clock.Add(waits[len(waits)-1])
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 300 * time.Second, 300 * time.Second}
	for i := range want {
		if waits[i] != want[i] {
			t.Fatalf("waits %v, want %v", waits, want)
		}
	}
	if left := o.Entries(); len(left) != 1 || left[0].Attempts != 8 {
		t.Fatalf("left %+v", left)
	}
	cp.answer = nil
	s.Round(ctx)
	if len(o.Entries()) != 0 || s.backoff != 0 {
		t.Fatal("not handed over once the sending path answered")
	}
}
