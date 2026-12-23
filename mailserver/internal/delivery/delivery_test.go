package delivery

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

var (
	one = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	two = store.Mailbox{Tenant: "22222222-2222-4222-8222-222222222222", ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
)

// resolver is a mailbox map the test can change, with each tenant's quarantine cap (#1549; none unless set).
type resolver struct {
	mu   sync.Mutex
	m    map[string]store.Mailbox
	caps map[string]int64
}

func (r *resolver) QuarantineCap(tenant string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.caps[tenant]
}

func (r *resolver) Resolve(rcpt string) (store.Mailbox, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	mb, ok := r.m[strings.ToLower(rcpt)]
	return mb, ok
}

func (r *resolver) set(rcpt string, mb store.Mailbox) {
	r.mu.Lock()
	r.m[rcpt] = mb
	r.mu.Unlock()
}

type env struct {
	dir    string
	spool  *spool.Spool
	store  *store.Store
	res    *resolver
	agent  *Agent
	now    time.Time
	logs   *bytes.Buffer
	logger *slog.Logger
	rewire func() // sets the agent up again after a restart (bounce_test.go)
}

func setup(t *testing.T) *env {
	t.Helper()
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	e := &env{dir: root, res: &resolver{m: map[string]store.Mailbox{"one@example.com": one, "postmaster": one, "two@example.com": two}}, logs: &bytes.Buffer{}}
	e.logger = slog.New(slog.NewJSONHandler(e.logs, nil))
	e.now = time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	e.restart(t)
	return e
}

// restart opens the spool and the store again over the same directories, as a restarted daemon does.
func (e *env) restart(t *testing.T) {
	t.Helper()
	var err error
	cfg := spool.DefaultConfig(filepath.Join(e.dir, "spool", "inbound"), 1<<20)
	if e.spool, err = spool.New(cfg, e.logger); err != nil {
		t.Fatal(err)
	}
	if e.store, err = store.New(e.dir, e.logger); err != nil {
		t.Fatal(err)
	}
	if e.agent, err = New(e.spool, e.store, e.res, "mx.example.com", e.logger); err != nil {
		t.Fatal(err)
	}
	e.agent.now = func() time.Time { return e.now }
}

func (e *env) put(t *testing.T, msg string, rcpts ...smtpd.Path) (string, *smtpd.Envelope) {
	t.Helper()
	return e.putWith(t, msg, nil, rcpts...)
}

// putWith spools a message whose envelope change has set, as the session's checks do before the commit.
func (e *env) putWith(t *testing.T, msg string, change func(*smtpd.Envelope), rcpts ...smtpd.Path) (string, *smtpd.Envelope) {
	t.Helper()
	conn := traceid.New()
	se := &smtpd.Envelope{
		TraceID: traceid.Message(conn, 1), SessionTraceID: conn,
		Remote: netip.MustParseAddrPort("192.0.2.7:40000"), Helo: "client.example.org", ESMTP: true, TLS: true,
		From: smtpd.Path{Local: "sender", Domain: "example.org"}, Recipients: rcpts, Body: "8BITMIME",
		ReceivedAt: time.Date(2026, 12, 5, 17, 59, 0, 0, time.UTC),
	}
	if change != nil {
		change(se)
	}
	before := map[string]bool{}
	for _, id := range e.spool.Pending() {
		before[id] = true
	}
	d, err := e.spool.Open(context.Background(), se)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(d, msg); err != nil {
		t.Fatal(err)
	}
	if err := d.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range e.spool.Pending() {
		if !before[id] {
			return id, se
		}
	}
	t.Fatal("the new entry is not pending")
	return "", nil
}

func (e *env) mailbox(t *testing.T, mb store.Mailbox) []string {
	t.Helper()
	ids, unknown, err := e.store.Blobs(mb)
	if err != nil || unknown != 0 {
		t.Fatal(err, unknown)
	}
	var out []string
	for _, id := range ids {
		r, err := e.store.OpenBlob(mb, id)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		out = append(out, string(b))
	}
	return out
}

func rcpt(s string) smtpd.Path {
	if s == "Postmaster" {
		return smtpd.Path{Local: s, Postmaster: true}
	}
	l, d, _ := strings.Cut(s, "@")
	return smtpd.Path{Local: l, Domain: d}
}

const msg = "From: sender@example.org\r\nTo: one@example.com\r\nSubject: hello\r\n\r\nHi.\r\n"

func TestDelivers(t *testing.T) {
	e := setup(t)
	id, se := e.put(t, msg, rcpt("one@example.com"), rcpt("two@example.com"), rcpt("Postmaster"))
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	got1, got2 := e.mailbox(t, one), e.mailbox(t, two)
	// Postmaster is mailbox one too: one copy, not two
	if len(got1) != 1 || len(got2) != 1 {
		t.Fatalf("%d and %d copies", len(got1), len(got2))
	}
	want := "Return-Path: <sender@example.org>\r\n" +
		"X-Original-To: one@example.com\r\nDelivered-To: one@example.com\r\n" +
		"Received: from client.example.org ([192.0.2.7])\r\n" +
		"\tby mx.example.com (Mailkern) with ESMTPS id " + se.TraceID + "\r\n" +
		"\tfor <one@example.com>; Sat, 05 Dec 2026 17:59:00 +0000\r\n" + msg
	if got1[0] != want {
		t.Fatalf("got\n%q\nwant\n%q", got1[0], want)
	}
	if !strings.Contains(got2[0], "\tfor <two@example.com>;") || !strings.HasSuffix(got2[0], msg) {
		t.Fatalf("%q", got2[0])
	}
	if len(e.spool.Pending()) != 0 || e.spool.Status().Files != 0 || e.spool.Status().Removed != 1 {
		t.Fatalf("the spool still holds %v", e.spool.Pending())
	}
	if _, _, err := e.spool.Read(id); err == nil {
		t.Fatal("the removed entry can be read")
	}
	st := e.agent.Status()
	if st.Copies != 2 || st.Entries != 1 || st.Waiting != 0 {
		t.Fatalf("%+v", st)
	}
	// each copy is in its mailbox's INBOX, UID 1, with the received time and the spool reference
	for _, mb := range []store.Mailbox{one, two} {
		h, err := e.store.Open(mb)
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := h.Messages(h.Inbox())
		if err != nil || len(msgs) != 1 || msgs[0].UID != 1 || !msgs[0].InternalDate.Equal(se.ReceivedAt) || msgs[0].Flags != 0 {
			t.Fatalf("%+v %v", msgs, err)
		}
		if ok, _ := h.HasSpoolRef(h.Inbox(), id); !ok {
			t.Fatal("no spool reference")
		}
	}
	// the log names ids, never an address or the subject
	if logs := e.logs.String(); strings.Contains(logs, "one@example.com") || strings.Contains(logs, "sender@") || strings.Contains(logs, "hello") {
		t.Fatalf("the log shows message data: %s", logs)
	}
}

// A recipient without a mailbox keeps the entry in the spool; the copies made stay, are not made twice, and the
// entry is delivered when the mailbox appears, with growing pauses between attempts.
// M1.11: tag goes into the Junk folder, found by its role even when renamed; quarantine into the tenant's
// quarantine, outside the mailbox; a repeat delivers nothing twice.
func TestTheVerdictChoosesWhereTheMessageGoes(t *testing.T) {
	e := setup(t)
	judged := func(o spam.Outcome, score spam.Score, rules ...string) func(*smtpd.Envelope) {
		return func(se *smtpd.Envelope) {
			r := spam.Result{Score: score}
			for _, name := range rules {
				r.Hits = append(r.Hits, spam.Hit{Rule: name, Score: score / spam.Score(len(rules))})
			}
			se.Spam = &smtpd.SpamOutcome{Result: r, Outcome: o}
		}
	}
	// the user renamed Junk: the role still finds it
	h, err := e.store.Open(one)
	if err != nil {
		t.Fatal(err)
	}
	junk, _ := h.FolderByName("Junk")
	if err := h.RenameFolder(junk.ID, "Spam"); err != nil {
		t.Fatal(err)
	}
	e.putWith(t, msg, judged(spam.Tag, 60, "date_missing", "executable_attachment"), rcpt("one@example.com"))
	e.putWith(t, msg, judged(spam.Accept, 10, "date_missing"), rcpt("one@example.com"))
	heldID, _ := e.putWith(t, msg, judged(spam.Quarantine, 120, "a", "b"), rcpt("one@example.com"), rcpt("two@example.com"))
	if n := e.agent.RunOnce(); n != 3 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	inJunk, err := h.Messages(junk.ID)
	if err != nil || len(inJunk) != 1 {
		t.Fatalf("Junk: %+v %v", inJunk, err)
	}
	inInbox, _ := h.Messages(h.Inbox())
	if len(inInbox) != 1 {
		t.Fatalf("Inbox: %+v", inInbox)
	}
	got := e.mailbox(t, one)
	if len(got) != 2 {
		t.Fatalf("%d blobs", len(got))
	}
	var tagged, plain string
	for _, m := range got {
		if strings.Contains(m, "X-Mailkern-Spam: yes") {
			tagged = m
		} else {
			plain = m
		}
	}
	if !strings.Contains(tagged, "X-Mailkern-Spam: yes, score=6.0,\r\n\trules=date_missing,executable_attachment\r\nReceived: ") ||
		!strings.Contains(plain, "X-Mailkern-Spam: no, score=1.0\r\nReceived: ") {
		t.Fatalf("%q\n%q", tagged, plain)
	}
	for _, mb := range []store.Mailbox{one, two} {
		blob := store.DeliveryBlobID(heldID, mb)
		if ok, err := e.store.Quarantined(mb, blob); !ok || err != nil {
			t.Fatalf("not held for %s: %v", mb.ID, err)
		}
		if ok, _ := e.store.Has(mb, blob); ok {
			t.Fatal("a held message is in the mailbox")
		}
	}
	if st := e.agent.Status(); st.Copies != 2 || st.Quarantined != 2 || st.Entries != 3 {
		t.Fatalf("%+v", st)
	}
	// delivered again after a crash: nothing twice
	if done, err := e.store.Quarantine(one, store.DeliveryBlobID(heldID, one), nil, strings.NewReader("x")); done || err != nil {
		t.Fatalf("held twice: %v %v", done, err)
	}
	// with Junk deleted, a tagged message goes to the Inbox, still marked
	if err := h.DeleteFolder(junk.ID); err != nil {
		t.Fatal(err)
	}
	e.putWith(t, msg, judged(spam.Tag, 50, "x"), rcpt("one@example.com"))
	e.agent.RunOnce()
	if inInbox, _ := h.Messages(h.Inbox()); len(inInbox) != 2 {
		t.Fatalf("Inbox: %+v", inInbox)
	}
}

// #1549: the backstop. Below 1.5 times the tenant's quarantine cap a spam copy is held; at it, the copy goes into Junk
// with reason quarantine_full on its stored event; another tenant with room is held as before, a virus copy is never
// filed into Junk, and no cap (an older control plane) holds whatever the total.
func TestTheQuarantineBackstop(t *testing.T) {
	e := setup(t)
	fill := func(mb store.Mailbox, blob string, n int) {
		t.Helper()
		if _, err := e.store.Quarantine(mb, blob, nil, strings.NewReader(strings.Repeat("x", n))); err != nil {
			t.Fatal(err)
		}
	}
	fill(one, "00000000000000000000000000000001", 149)
	e.res.caps = map[string]int64{one.Tenant: 100, two.Tenant: 100}
	held := func(id string, mb store.Mailbox) bool {
		ok, err := e.store.Quarantined(mb, store.DeliveryBlobID(id, mb))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	quarantine := func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 120, Hits: []spam.Hit{{Rule: "a", Score: 120}}}, Outcome: spam.Quarantine}
	}
	first, _ := e.putWith(t, msg, quarantine, rcpt("one@example.com"))
	e.agent.RunOnce()
	if !held(first, one) {
		t.Fatalf("at 1.49 times the cap the copy is held: %s", e.logs)
	}
	// now well past 1.5 times: the next one goes into Junk; tenant two (empty) still holds
	second, _ := e.putWith(t, msg, quarantine, rcpt("one@example.com"), rcpt("two@example.com"))
	e.agent.RunOnce()
	if held(second, one) || !held(second, two) {
		t.Fatalf("one held %v, two held %v: %s", held(second, one), held(second, two), e.logs)
	}
	h, err := e.store.Open(one)
	if err != nil {
		t.Fatal(err)
	}
	junk, _ := h.FolderByName("Junk")
	if inJunk, _ := h.Messages(junk.ID); len(inJunk) != 1 {
		t.Fatalf("Junk: %+v", inJunk)
	}
	if !strings.Contains(e.logs.String(), "quarantine full") {
		t.Fatalf("no warning: %s", e.logs)
	}
	// a virus copy is held all the same
	virus, _ := e.putWith(t, msg, scannedWith(marked, holding), rcpt("one@example.com"))
	e.agent.RunOnce()
	if !held(virus, one) {
		t.Fatalf("a virus copy was not held: %s", e.logs)
	}
	// no cap: held whatever the total
	e.res.caps = nil
	third, _ := e.putWith(t, msg, quarantine, rcpt("one@example.com"))
	e.agent.RunOnce()
	if !held(third, one) {
		t.Fatalf("without a cap the copy is held: %s", e.logs)
	}
}

// M1.11 part 2: recipients of tenants with different policies each get their own verdict: one copy tagged into
// Junk, the other held in quarantine (its policy rejects, but the other recipient took the message).
func TestEachRecipientGetsItsOwnVerdict(t *testing.T) {
	e := setup(t)
	id, _ := e.putWith(t, msg, func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 60, Hits: []spam.Hit{{Rule: "executable_attachment", Score: 60}}},
			Outcome: spam.Quarantine, Recipients: []spam.Outcome{spam.Tag, spam.Quarantine}}
	}, rcpt("one@example.com"), rcpt("two@example.com"))
	env, rd, err := e.spool.Read(id)
	if err != nil {
		t.Fatal(err)
	}
	rd.Close()
	if env.Verdict != "quarantine" || len(env.Verdicts) != 2 || env.Verdicts[0] != "tag" || env.Verdicts[1] != "quarantine" {
		t.Fatalf("%+v %v", env.Verdict, env.Verdicts)
	}
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("%d delivered: %s", n, e.logs)
	}
	h, err := e.store.Open(one)
	if err != nil {
		t.Fatal(err)
	}
	junk, _ := h.FolderByName("Junk")
	if inJunk, _ := h.Messages(junk.ID); len(inJunk) != 1 {
		t.Fatalf("Junk: %+v", inJunk)
	}
	got := e.mailbox(t, one)
	if len(got) != 1 || !strings.Contains(got[0], "X-Mailkern-Spam: yes, score=6.0") {
		t.Fatalf("%q", got)
	}
	if ok, err := e.store.Quarantined(two, store.DeliveryBlobID(id, two)); !ok || err != nil {
		t.Fatalf("not held for two: %v", err)
	}
	if ok, _ := e.store.Quarantined(one, store.DeliveryBlobID(id, one)); ok {
		t.Fatal("held for one too")
	}
	if ok, _ := e.store.Has(two, store.DeliveryBlobID(id, two)); ok {
		t.Fatal("in two's mailbox")
	}
	// recipients with one verdict write none per recipient
	same, _ := e.putWith(t, msg, func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 60}, Outcome: spam.Tag, Recipients: []spam.Outcome{spam.Tag, spam.Tag}}
	}, rcpt("one@example.com"), rcpt("two@example.com"))
	if env, rd, err := e.spool.Read(same); err != nil || env.Verdicts != nil {
		t.Fatalf("%+v %v", env.Verdicts, err)
	} else {
		rd.Close()
	}
}

// M1.12: each copy is recorded in the message's trace, numbered by the recipient's place in the entry.
func TestTheDeliveryRecordsTheTrace(t *testing.T) {
	e := setup(t)
	m := &trace.Memory{}
	e.agent.SetTrace(m)
	_, stored := e.put(t, msg, rcpt("one@example.com"), rcpt("two@example.com"))
	_, held := e.putWith(t, msg, func(se *smtpd.Envelope) {
		se.Spam = &smtpd.SpamOutcome{Result: spam.Result{Score: 120, Hits: []spam.Hit{{Rule: "a", Score: 120}}}, Outcome: spam.Quarantine}
	}, rcpt("nobody@example.com"), rcpt("two@example.com"))
	e.agent.RunOnce()
	ev := m.Events(stored.TraceID)
	if len(ev) != 2 || ev[0].Name != trace.Stored || ev[0].Seq != trace.DeliverySeq || ev[1].Seq != trace.DeliverySeq+1 ||
		ev[0].Tenant != one.Tenant || ev[1].Tenant != two.Tenant || ev[0].Address != "" {
		t.Fatalf("%+v", ev)
	}
	if d := ev[0].Data; d["mailbox"] != one.ID || d["uid"] != uint32(1) || d["folder"] == "" || d["blob_size"].(int64) <= int64(len(msg)) {
		t.Fatalf("%+v", d)
	}
	// the first recipient is unknown: the copy for the second is numbered 1, and waits for nothing twice
	hv := m.Events(held.TraceID)
	if len(hv) != 1 || hv[0].Name != trace.Quarantined || hv[0].Seq != trace.DeliverySeq+1 || hv[0].Tenant != two.Tenant || hv[0].Data["blob"] == "" {
		t.Fatalf("%+v", hv)
	}
	e.agent.RunOnce()
	if len(m.Events(held.TraceID)) != 1 {
		t.Fatal("recorded twice")
	}
}

func TestUnresolvedWaitsWithoutDuplicates(t *testing.T) {
	e := setup(t)
	e.put(t, msg, rcpt("one@example.com"), rcpt("new@example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("delivered with a recipient missing")
	}
	if st := e.agent.Status(); st.Waiting != 1 || st.Copies != 1 || !strings.Contains(st.LastError, "1 of 2") {
		t.Fatalf("%+v", st)
	}
	// within the pause nothing is tried
	e.agent.RunOnce()
	if st := e.agent.Status(); st.Deferrals != 1 {
		t.Fatalf("tried within the pause: %+v", st)
	}
	e.now = e.now.Add(61 * time.Second)
	e.agent.RunOnce()
	if st := e.agent.Status(); st.Deferrals != 2 || st.Copies != 1 {
		t.Fatalf("%+v", st)
	}
	// the second pause is two minutes
	e.now = e.now.Add(61 * time.Second)
	e.agent.RunOnce()
	if st := e.agent.Status(); st.Deferrals != 2 {
		t.Fatalf("the pause did not grow: %+v", st)
	}
	e.res.set("new@example.com", two)
	e.now = e.now.Add(61 * time.Second)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatalf("not delivered once the mailbox exists: %s", e.agent.Status().LastError)
	}
	if len(e.mailbox(t, one)) != 1 || len(e.mailbox(t, two)) != 1 || e.agent.Status().Waiting != 0 {
		t.Fatal("a duplicate or a missing copy")
	}
}

// After a restart (the spool replayed, a new worker) a partly delivered entry is finished without a duplicate.
func TestRestartFinishesWithoutDuplicates(t *testing.T) {
	e := setup(t)
	delete(e.res.m, "two@example.com")
	e.put(t, msg, rcpt("one@example.com"), rcpt("two@example.com"))
	e.agent.RunOnce()
	e.res.set("two@example.com", two)
	e.restart(t)
	if len(e.spool.Pending()) != 1 {
		t.Fatal("the replay lost the entry")
	}
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if len(e.mailbox(t, one)) != 1 || len(e.mailbox(t, two)) != 1 {
		t.Fatal("a duplicate or a missing copy")
	}
	for _, mb := range []store.Mailbox{one, two} {
		h, _ := e.store.Open(mb)
		if st, _ := h.Status(h.Inbox()); st.Messages != 1 || st.UIDNext != 2 {
			t.Fatalf("index %+v", st)
		}
	}
}

// A crash after a copy's file was renamed into place but before its index record: the next attempt adds the
// record for that file and writes nothing twice.
func TestFileWithoutRecordGetsItsRecord(t *testing.T) {
	e := setup(t)
	id, _ := e.put(t, msg, rcpt("one@example.com"))
	blob := store.DeliveryBlobID(id, one)
	if _, err := e.store.Deliver(one, blob, []byte("Received: earlier\r\n"), strings.NewReader(msg)); err != nil {
		t.Fatal(err)
	}
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	h, _ := e.store.Open(one)
	msgs, _ := h.Messages(h.Inbox())
	if got := e.mailbox(t, one); len(got) != 1 || len(msgs) != 1 || msgs[0].Blob != blob || !strings.HasPrefix(got[0], "Received: earlier") {
		t.Fatalf("%d files, %d records", len(got), len(msgs))
	}
}

// A spool file whose bytes no longer match its envelope is never delivered; it waits, and nothing is left in
// the store.
func TestDamagedSpoolFileWaits(t *testing.T) {
	e := setup(t)
	id, _ := e.put(t, msg, rcpt("one@example.com"))
	files, _ := filepath.Glob(filepath.Join(e.dir, "spool", "inbound", id+".em?"))
	if len(files) != 1 {
		t.Fatalf("%v", files)
	}
	for _, damage := range []func(string) error{
		func(p string) error { return os.WriteFile(p, []byte(strings.Replace(msg, "Hi.", "Ha.", 1)), 0o600) },
		func(p string) error { return os.WriteFile(p, []byte(msg+"x"), 0o600) },
	} {
		if err := damage(files[0]); err != nil {
			t.Fatal(err)
		}
		e.now = e.now.Add(time.Hour)
		if n := e.agent.RunOnce(); n != 0 {
			t.Fatal("a damaged message was delivered")
		}
		if got := e.mailbox(t, one); len(got) != 0 || !strings.Contains(e.agent.Status().LastError, "does not match") {
			t.Fatalf("%d copies, %q", len(got), e.agent.Status().LastError)
		}
		if tmp, _ := os.ReadDir(filepath.Join(e.dir, "tmp")); len(tmp) != 0 {
			t.Fatalf("tmp holds %v", tmp)
		}
	}
}

// Run delivers a committed message without waiting for the rescan.
func TestRunWakesOnCommit(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.agent.Run(ctx)
		close(done)
	}()
	e.put(t, msg, rcpt("two@example.com"))
	deadline := time.Now().Add(5 * time.Second)
	for len(e.spool.Pending()) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if len(e.spool.Pending()) != 0 || len(e.mailbox(t, two)) != 1 {
		t.Fatal("not delivered within 5 s")
	}
}

func TestPrefixForms(t *testing.T) {
	base := spool.Envelope{TraceID: "tr_X.1", ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	for _, c := range []struct {
		change func(*spool.Envelope)
		want   string
	}{
		{func(e *spool.Envelope) {}, "Return-Path: <>\r\nX-Original-To: a@example.com\r\nDelivered-To: a@example.com\r\nReceived: from unknown\r\n\tby mx.example.com (Mailkern) with ESMTP id tr_X.1\r\n\tfor <a@example.com>; Fri, 02 Jan 2026 03:04:05 +0000\r\n"},
		{func(e *spool.Envelope) { e.RemoteIP = "2001:db8::1"; e.Helo = "h.example.org" }, "Received: from h.example.org ([IPv6:2001:db8::1])\r\n"},
		{func(e *spool.Envelope) { e.RemoteIP = "::ffff:192.0.2.1" }, "Received: from unknown ([192.0.2.1])\r\n"},
		{func(e *spool.Envelope) {
			e.Auth, e.MailFrom, e.TLS, e.Helo = "one@example.com", "one@example.com", true, "c.example.org"
		},
			"Return-Path: <one@example.com>\r\nX-Original-To: a@example.com\r\nDelivered-To: a@example.com\r\nAuthentication-Results: mx.example.com;\r\n\tauth=pass smtp.auth=one@example.com;\r\n" +
				"\tspf=pass (authenticated submission) smtp.mailfrom=one@example.com\r\nReceived: from c.example.org\r\n" +
				"\tby mx.example.com (Mailkern) with ESMTPSA id tr_X.1\r\n"},
		{func(e *spool.Envelope) { e.Auth, e.MailFrom = `o;n\e(1)@example.com`, `o;n\e(1)@example.com` },
			"\tauth=pass smtp.auth=\"o;n\\\\e(1)@example.com\";\r\n\tspf=pass (authenticated submission) smtp.mailfrom=\"o;n\\\\e(1)@example.com\"\r\n"},
		{func(e *spool.Envelope) { e.Auth = "one@example.com" }, "\tauth=pass smtp.auth=one@example.com\r\nReceived: from unknown\r\n\tby mx.example.com (Mailkern) with ESMTPA id"},
	} {
		e := base
		c.change(&e)
		got := string(Prefix(e, "a@example.com", "mx.example.com", Addressed{}))
		if !strings.Contains(got, c.want) {
			t.Fatalf("got %q, want %q in it", got, c.want)
		}
		if strings.Contains(got, "Authentication-Results") != (e.Auth != "") {
			t.Fatalf("Authentication-Results only for a submission: %q", got)
		}
	}
}

// A recipient's learning filter rule (M6.2) is part of its own score in X-Mailkern-Spam, and of its copy's event.
func TestPrefixWithLearnedRule(t *testing.T) {
	e := spool.Envelope{TraceID: "tr_X.1", ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Verdict: spool.VerdictTag,
		Verdicts:   []string{spool.VerdictTag, spool.VerdictAccept},
		Recipients: []string{"a@example.com", "b@example.com"}, Learned: []string{"bayes_95", "bayes_00"},
		Spam: &spool.Spam{Score: 30, Rules: []spool.SpamHit{{Rule: "date_missing", Score: 30}}}}
	if got := string(Prefix(e, "a@example.com", "mx.example.com", Addressed{})); !strings.Contains(got, "X-Mailkern-Spam: yes, score=5.5,\r\n\trules=date_missing,bayes_95\r\n") {
		t.Fatalf("%q", got)
	}
	e.Spam.Score, e.Spam.Rules = 0, []spool.SpamHit{}
	if got := string(Prefix(e, "b@example.com", "mx.example.com", Addressed{})); !strings.Contains(got, "X-Mailkern-Spam: no, score=-1.0\r\n") {
		t.Fatalf("%q", got)
	}
	if d := withLearned(e, 1, map[string]any{}); fmt.Sprint(d["bayes"]) != "map[rule:bayes_00 score:-1.0]" {
		t.Fatalf("%v", d)
	}
	if d := withLearned(spool.Envelope{}, 0, map[string]any{}); d["bayes"] != nil {
		t.Fatalf("%v", d)
	}
}

// Mail received on 25 with its DKIM results (M1.9): one dkim= per signature in the same Authentication-Results
// as spf=, dkim=none without a signature, outside values quoted, long results folded.
func TestPrefixWithDKIM(t *testing.T) {
	base := spool.Envelope{TraceID: "tr_X.1", ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), RemoteIP: "192.0.2.7",
		Helo: "mail.sender.example", MailFrom: "someone@sender.example",
		SPF:  &spool.SPF{Result: "pass", Identity: "mailfrom", Domain: "sender.example", Mechanism: "-all"},
		DKIM: &spool.DKIM{}}
	got := string(Prefix(base, "a@example.com", "mx.example.com", Addressed{}))
	if !strings.Contains(got, "Authentication-Results: mx.example.com;\r\n\tspf=pass smtp.mailfrom=someone@sender.example;\r\n\tdkim=none\r\nReceived-SPF: ") {
		t.Fatalf("%q", got)
	}

	e := base
	e.SPF = nil // a pipe in the tests: no client address, no SPF
	e.DKIM = &spool.DKIM{Signatures: []spool.DKIMSignature{
		{Result: "pass", Domain: "sender.example", Selector: "s1", Algorithm: "rsa-sha256", BodyLength: -1},
		{Result: "fail", Reason: "body hash (did) not verify", Domain: "sender.example", Selector: `s"2`, Algorithm: "ed25519-sha256", BodyLength: -1},
		{Result: "permerror", Reason: "no key", Domain: strings.Repeat("d", 60) + ".example", Selector: strings.Repeat("s", 40), Algorithm: "rsa-sha256", BodyLength: -1},
	}}
	got = string(Prefix(e, "a@example.com", "mx.example.com", Addressed{}))
	want := "Return-Path: <someone@sender.example>\r\nX-Original-To: a@example.com\r\nDelivered-To: a@example.com\r\n" +
		"Authentication-Results: mx.example.com;\r\n" +
		"\tdkim=pass header.d=sender.example header.s=s1 header.a=rsa-sha256;\r\n" +
		"\tdkim=fail (body hash \\(did\\) not verify) header.d=sender.example\r\n\t header.s=\"s\\\"2\" header.a=ed25519-sha256;\r\n" +
		"\tdkim=permerror (no key)\r\n\t header.d=" + strings.Repeat("d", 60) + ".example\r\n\t header.s=" + strings.Repeat("s", 40) + " header.a=rsa-sha256\r\n" +
		"Received: from "
	if !strings.HasPrefix(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	if strings.Contains(got, "Received-SPF") {
		t.Fatal("Received-SPF without SPF")
	}
	for _, line := range strings.Split(got, "\r\n") {
		if len(line) > 998 {
			t.Fatalf("a line of %d", len(line))
		}
	}
}

// Mail received on 25 with its DMARC outcome (M1.10): a dmarc= for each author domain after spf= and dkim=, the
// policy and what was done as a comment, or the reason when no policy was found.
func TestPrefixWithDMARC(t *testing.T) {
	e := spool.Envelope{TraceID: "tr_X.1", ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), MailFrom: "someone@sender.example",
		DKIM: &spool.DKIM{},
		DMARC: &spool.DMARC{Results: []spool.DMARCResult{
			{Result: "pass", FromDomain: "sender.example", PolicyDomain: "sender.example", OrgDomain: "sender.example", Policy: "reject", Disposition: "none", DKIMAligned: true},
			{Result: "fail", FromDomain: "shop.example", PolicyDomain: "example", OrgDomain: "shop.example", Policy: "quarantine", Disposition: "quarantine", Reason: "not aligned"},
			{Result: "none", FromDomain: "plain.example", Reason: "no DMARC policy"},
			{Result: "permerror", Reason: "no From field (really)"},
		}}}
	got := string(Prefix(e, "a@example.com", "mx.example.com", Addressed{}))
	want := "Authentication-Results: mx.example.com;\r\n\tdkim=none;\r\n" +
		"\tdmarc=pass (p=reject dis=none) header.from=sender.example;\r\n" +
		"\tdmarc=fail (p=quarantine dis=quarantine) header.from=shop.example;\r\n" +
		"\tdmarc=none (no DMARC policy) header.from=plain.example;\r\n" +
		"\tdmarc=permerror (no From field \\(really\\))\r\nReceived: "
	if !strings.Contains(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
}

// Mail received on 25 with its SPF outcome (M1.8): our Authentication-Results and a Received-SPF above our
// Received field, every outside value quoted or escaped.
func TestPrefixWithSPF(t *testing.T) {
	base := spool.Envelope{TraceID: "tr_X.1", ReceivedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), RemoteIP: "192.0.2.7",
		Helo: "mail.sender.example", MailFrom: "someone@sender.example",
		SPF: &spool.SPF{Result: "pass", Identity: "mailfrom", Domain: "sender.example", Mechanism: "ip4:192.0.2.0/24", Lookups: 1}}
	got := string(Prefix(base, "a@example.com", "mx.example.com", Addressed{}))
	want := "Return-Path: <someone@sender.example>\r\nX-Original-To: a@example.com\r\nDelivered-To: a@example.com\r\n" +
		"Authentication-Results: mx.example.com;\r\n\tspf=pass smtp.mailfrom=someone@sender.example\r\n" +
		"Received-SPF: pass (mx.example.com: domain of someone@sender.example designates 192.0.2.7 as permitted sender)\r\n" +
		"\tclient-ip=192.0.2.7; envelope-from=\"someone@sender.example\"; helo=mail.sender.example;\r\n" +
		"\treceiver=mx.example.com; identity=mailfrom; mechanism=\"ip4:192.0.2.0/24\"\r\n" +
		"Received: from mail.sender.example ([192.0.2.7])\r\n"
	if !strings.HasPrefix(got, want) {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}

	// the null sender, an IPv6 client, a HELO name and a mechanism that need quoting
	e := base
	e.MailFrom, e.RemoteIP, e.Helo = "", "2001:db8::7", `h"(x).example`
	e.SPF = &spool.SPF{Result: "permerror", Identity: "helo", Domain: `h"(x).example`, Mechanism: `bad term: a:%{z} "q" \ (`}
	got = string(Prefix(e, "a@example.com", "mx.example.com", Addressed{}))
	for _, part := range []string{
		"Return-Path: <>\r\n",
		"\tspf=permerror smtp.helo=\"h\\\"(x).example\"\r\n",
		"Received-SPF: permerror (mx.example.com: the SPF record for postmaster@h\"\\(x\\).example cannot be used)\r\n",
		"\tclient-ip=\"2001:db8::7\"; helo=\"h\\\"(x).example\";\r\n",
		"identity=helo; mechanism=\"bad term: a:%{z} \\\"q\\\" \\\\ (\"\r\n",
	} {
		if !strings.Contains(got, part) {
			t.Fatalf("got\n%q\nwithout\n%q", got, part)
		}
	}
	if strings.Contains(got, "envelope-from") {
		t.Fatal("no envelope-from for the null sender")
	}
	for _, r := range []string{"fail", "softfail", "neutral", "none", "temperror"} {
		e := base
		e.SPF = &spool.SPF{Result: r, Identity: "mailfrom", Domain: "sender.example", Mechanism: "-all"}
		if got := string(Prefix(e, "a@example.com", "mx.example.com", Addressed{})); !strings.Contains(got, "Received-SPF: "+r+" (mx.example.com: ") || !strings.Contains(got, "spf="+r+" ") {
			t.Fatalf("%s: %q", r, got)
		}
	}
}

func TestNewRefuses(t *testing.T) {
	e := setup(t)
	for _, host := range []string{"", "mx example.com", "mx.example.com\r\nX: y", strings.Repeat("a", 256), "mx;x"} {
		if _, err := New(e.spool, e.store, e.res, host, e.logger); err == nil {
			t.Fatalf("host %q accepted", host)
		}
	}
	if _, err := New(nil, e.store, e.res, "mx.example.com", e.logger); err == nil {
		t.Fatal("no spool accepted")
	}
}
