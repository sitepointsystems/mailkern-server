package training

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

const (
	tenantA  = "11111111-1111-4111-8111-111111111111"
	tenantB  = "55555555-5555-4555-8555-555555555555"
	mailboxA = "22222222-2222-4222-8222-222222222222"
	mailboxB = "33333333-3333-4333-8333-333333333333"
)

// pool is one side of our own corpus (testdata/corpus): subjects, senders and body sentences.
type pool struct{ subjects, froms, bodies []string }

func loadPool(t *testing.T, name string) pool {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "corpus", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var p pool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		kind, text, ok := strings.Cut(sc.Text(), ": ")
		switch {
		case !ok:
		case kind == "S":
			p.subjects = append(p.subjects, text)
		case kind == "F":
			p.froms = append(p.froms, text)
		case kind == "B":
			p.bodies = append(p.bodies, text)
		}
	}
	if len(p.subjects) < 10 || len(p.froms) < 5 || len(p.bodies) < 20 {
		t.Fatalf("%s: a pool too small", name)
	}
	return p
}

// draw makes the n-th message of a pool: a subject, a sender and six sentences, every third one as HTML too.
func draw(r *rand.Rand, p pool, n int) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: user@example.com\r\nSubject: %s\r\nDate: Tue, 01 Dec 2026 08:00:00 +0000\r\n", p.froms[r.IntN(len(p.froms))], p.subjects[r.IntN(len(p.subjects))])
	fmt.Fprintf(&b, "Message-ID: <corpus-%d-%d@example.com>\r\nMIME-Version: 1.0\r\n", n, r.Uint32())
	var body []string
	for range 6 {
		body = append(body, p.bodies[r.IntN(len(p.bodies))])
	}
	if n%3 == 0 {
		b.WriteString("Content-Type: multipart/alternative; boundary=\"x\"\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\n")
		b.WriteString(strings.Join(body, "\r\n") + "\r\n--x\r\nContent-Type: text/html\r\n\r\n<html><body><p>")
		b.WriteString(strings.Join(body, "</p><p>") + "</p></body></html>\r\n--x--\r\n")
	} else {
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n" + strings.Join(body, "\r\n") + "\r\n")
	}
	return []byte(b.String())
}

// received is our Received field with a message trace id, as package delivery writes it.
func received(id string) string {
	return "Return-Path: <a@example.net>\r\nReceived: from mx.example.net ([192.0.2.1])\r\n\tby mx.example.com (Mailkern) with ESMTPS id " + id +
		"\r\n\tfor <user@example.com>; Tue, 01 Dec 2026 08:00:01 +0000\r\n"
}

type rig struct {
	st      *store.Store
	tenants *bayes.Tenants
	tr      *Trainer
	rec     *trace.Memory
	h       *store.Handle
	inbox   string
	junk    string
	trash   string
	cancel  context.CancelFunc
}

func newRig(t *testing.T, run bool) *rig {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	set := bayes.DefaultSettings
	set.Floor = bayes.Floor{Spam: 20, Ham: 20}
	tenants, err := bayes.NewTenants(st, set)
	if err != nil {
		t.Fatal(err)
	}
	rec := &trace.Memory{}
	r := &rig{st: st, tenants: tenants, rec: rec, tr: New(st, tenants, rec, log)}
	if r.h, err = st.Open(store.Mailbox{Tenant: tenantA, ID: mailboxA}); err != nil {
		t.Fatal(err)
	}
	r.inbox = r.h.Inbox()
	for _, f := range r.h.Folders() {
		switch f.Role {
		case RoleJunk:
			r.junk = f.ID
		case RoleTrash:
			r.trash = f.ID
		}
	}
	if r.junk == "" || r.trash == "" {
		t.Fatal("no Junk or Trash folder")
	}
	if run {
		ctx, cancel := context.WithCancel(context.Background())
		r.cancel = cancel
		go r.tr.Run(ctx)
		t.Cleanup(cancel)
	}
	return r
}

func (r *rig) add(t *testing.T, folder string, raw []byte) store.Message {
	t.Helper()
	m, err := r.h.Append(folder, bytes.NewReader(raw), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// judge moves a message as a user would and tells the trainer.
func (r *rig) judge(t *testing.T, m store.Message, from, to string, isSpam bool) store.Message {
	t.Helper()
	moved, err := r.h.Move(from, m.UID, to)
	if err != nil {
		t.Fatal(err)
	}
	role := map[string]string{r.inbox: "inbox", r.junk: RoleJunk, r.trash: RoleTrash}
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: moved, Spam: isSpam, From: role[from], To: role[to], Via: ViaMove, Protocol: "imap"})
	return moved
}

func (r *rig) idle(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := r.tr.Idle(ctx); err != nil {
		t.Fatal(err)
	}
}

func holdout(t *testing.T) map[string][]byte {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("testdata", "corpus", "holdout", "*.eml"))
	if len(files) < 6 {
		t.Fatalf("%d hold-out messages", len(files))
	}
	out := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = bytes.ReplaceAll(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
	}
	return out
}

// Our own corpus, trained through the users' moves into and out of Junk, makes the filter judge messages it
// never saw: the hold-out spam scores bayes_95 or higher, the hold-out ham bayes_05 or lower. Another tenant's
// database learns nothing.
func TestCorpusTrainsTheFilter(t *testing.T) {
	r := newRig(t, true)
	rnd := rand.New(rand.NewPCG(6, 2))
	spamPool, hamPool := loadPool(t, "spam.txt"), loadPool(t, "ham.txt")
	var spams []store.Message
	for i := range 25 {
		m := r.add(t, r.inbox, append([]byte(received(traceid.Message(traceid.New(), 1))), draw(rnd, spamPool, i)...))
		spams = append(spams, r.judge(t, m, r.inbox, r.junk, true))
	}
	for i := range 25 {
		m := r.add(t, r.junk, draw(rnd, hamPool, i)) // tagged by the rules, the user says otherwise
		r.judge(t, m, r.junk, r.inbox, false)
	}
	r.idle(t)
	if c := r.tr.Counts(); c.Signals != 50 || c.Learnt != 50 || c.Unreadable+c.Failed+c.Dropped != 0 {
		t.Fatalf("%+v", c)
	}
	if s, h, _ := r.tenants.Messages(tenantA); s != 25 || h != 25 {
		t.Fatalf("trained %d spam, %d ham", s, h)
	}
	if s, h, _ := r.tenants.Messages(tenantB); s != 0 || h != 0 {
		t.Fatal("another tenant learnt")
	}
	for name, raw := range holdout(t) {
		toks, err := Tokens(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c, err := r.tenants.Classify(tenantA, toks)
		if err != nil {
			t.Fatal(err)
		}
		hit, ok := spam.BayesHit(c)
		isSpam := strings.HasPrefix(name, "spam-")
		switch {
		case isSpam && (!ok || (hit.Rule != "bayes_99" && hit.Rule != "bayes_95")):
			t.Errorf("%s: %+v, %v", name, c, hit)
		case !isSpam && (!ok || (hit.Rule != "bayes_00" && hit.Rule != "bayes_05")):
			t.Errorf("%s: %+v, %v", name, c, hit)
		}
	}

	// The same message judged again counts once; a copy of it (another file, the same bytes) too.
	first := spams[0]
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: first, Spam: true, From: "inbox", To: RoleJunk, Via: ViaKeyword, Protocol: "jmap"})
	rc, _ := r.h.OpenMessage(first)
	copied, err := r.h.Append(r.junk, rc, time.Now(), 0, nil)
	rc.Close()
	if err != nil || copied.Blob == first.Blob {
		t.Fatalf("copy: %v", err)
	}
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: copied, Spam: true, From: "inbox", To: RoleJunk, Via: ViaCopy, Protocol: "imap"})
	r.idle(t)
	if c := r.tr.Counts(); c.Known != 2 {
		t.Fatalf("%+v", c)
	}
	// Moved out of Junk again: the spam lesson is taken back and it is ham.
	r.judge(t, first, r.junk, r.inbox, false)
	r.idle(t)
	if s, h, _ := r.tenants.Messages(tenantA); s != 24 || h != 26 || r.tr.Counts().Relearnt != 1 {
		t.Fatalf("after a message went back: %d spam, %d ham, %+v", s, h, r.tr.Counts())
	}
}

// The event goes into the message's own trace when it carries our Received field, else into the session's; a
// session without a trace records nothing there.
func TestFlagEvents(t *testing.T) {
	r := newRig(t, false)
	at := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	r.tr.now = func() time.Time { return at }
	msgID := traceid.Message(traceid.New(), 2)
	ours := r.add(t, r.junk, append([]byte(received(msgID)), []byte("From: a@example.net\r\nSubject: x\r\n\r\nwinner prize\r\n")...))
	appended := r.add(t, r.junk, []byte("Received: from x by mx.example.com (Mailkern) with ESMTP id tr_NOTANID\r\nSubject: y\r\n\r\nhello\r\n"))
	conn := traceid.New()
	sess := trace.Start(r.rec, conn)
	r.tr.Flag(sess, Signal{Mailbox: r.h.Mailbox(), Message: ours, Spam: true, From: "", To: RoleJunk, Via: ViaMove, Protocol: "imap"})
	r.tr.Flag(sess, Signal{Mailbox: r.h.Mailbox(), Message: appended, Spam: false, From: RoleJunk, To: "inbox", Via: ViaMove, Protocol: "imap"})
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: appended, Spam: false, Via: ViaKeyword, Protocol: "jmap"})
	r.tr.Flag(sess, Signal{Mailbox: store.Mailbox{Tenant: "../x", ID: mailboxA}, Message: ours, Spam: true}) // not a mailbox: nothing

	evs := r.rec.Events(msgID)
	if len(evs) != 1 || evs[0].Name != trace.FlaggedSpam || evs[0].Seq != trace.FlagSeq(at, true) || evs[0].Tenant != tenantA {
		t.Fatalf("message trace: %+v", evs)
	}
	data, _ := json.Marshal(evs[0].Data)
	if string(data) != `{"from":"other","mailbox":"`+mailboxA+`","protocol":"imap","to":"junk","via":"move"}` {
		t.Fatalf("data %s", data)
	}
	evs = r.rec.Events(conn)
	if len(evs) != 1 || evs[0].Name != trace.FlaggedHam || evs[0].Seq != 1 || evs[0].Data["message_trace_id"] != nil {
		t.Fatalf("session trace: %+v", evs)
	}
	if n := len(r.rec.Events("")); n != 2 {
		t.Fatalf("%d events", n)
	}
	if c := r.tr.Counts(); c.Signals != 3 {
		t.Fatalf("%+v", c)
	}
	// Before 2026 FlagSeq has no number: the event goes to the session with the message's trace id in its data.
	r.tr.now = func() time.Time { return time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC) }
	r.tr.Flag(sess, Signal{Mailbox: r.h.Mailbox(), Message: ours, Spam: true, Via: ViaKeyword, Protocol: "imap"})
	if evs = r.rec.Events(conn); len(evs) != 2 || evs[1].Data["message_trace_id"] != msgID {
		t.Fatalf("%+v", evs)
	}
	var nilTrainer *Trainer
	nilTrainer.Flag(sess, Signal{}) // a server without training
}

// A full queue drops the lesson but not the event; a message gone before the worker reads it is skipped.
func TestQueueAndUnreadable(t *testing.T) {
	r := newRig(t, false)
	r.tr.queue = make(chan Signal, 1)
	m := r.add(t, r.junk, []byte("Subject: a\r\n\r\nwinner\r\n"))
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: m, Spam: true, Via: ViaMove})
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: m, Spam: true, Via: ViaMove})
	if c := r.tr.Counts(); c.Dropped != 1 || c.Signals != 2 {
		t.Fatalf("%+v", c)
	}
	if _, err := r.h.Expunge(r.junk, []uint32{m.UID}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.tr.Run(ctx)
	r.idle(t)
	if c := r.tr.Counts(); c.Unreadable != 1 || c.Learnt != 0 {
		t.Fatalf("%+v", c)
	}
	// A message beyond the parser's limits is not taught.
	var deep strings.Builder
	for i := range 200 {
		fmt.Fprintf(&deep, "Content-Type: multipart/mixed; boundary=b%d\r\n\r\n--b%d\r\n", i, i)
	}
	big := r.add(t, r.junk, []byte("Subject: deep\r\n"+deep.String()))
	r.tr.Flag(nil, Signal{Mailbox: r.h.Mailbox(), Message: big, Spam: true, Via: ViaMove})
	r.idle(t)
	if c := r.tr.Counts(); c.Unreadable != 2 {
		t.Fatalf("%+v", c)
	}
}

func TestRules(t *testing.T) {
	for _, c := range []struct {
		from, to     string
		spam, signal bool
	}{
		{"", RoleJunk, true, true},
		{"inbox", RoleJunk, true, true},
		{RoleTrash, RoleJunk, true, true},
		{RoleJunk, "inbox", false, true},
		{RoleJunk, "", false, true},
		{RoleJunk, "archive", false, true},
		{RoleJunk, RoleTrash, false, false},
		{RoleJunk, RoleJunk, false, false},
		{"inbox", "archive", false, false},
		{"inbox", RoleTrash, false, false},
	} {
		if s, ok := FromFolders(c.from, c.to); s != c.spam || ok != c.signal {
			t.Errorf("%q to %q: %v %v", c.from, c.to, s, ok)
		}
	}
	for _, c := range []struct {
		before, after []string
		spam, signal  bool
	}{
		{nil, []string{"$Junk"}, true, true},
		{nil, []string{"$junk", "x"}, true, true},
		{[]string{"$junk"}, []string{"$Junk"}, false, false},
		{nil, []string{"$NotJunk"}, false, true},
		{[]string{"$Junk"}, []string{"$Junk", "$notjunk"}, false, true},
		{nil, []string{"$Junk", "$NotJunk"}, false, false},
		{[]string{"$Junk"}, nil, false, false},
		{nil, []string{"$Junky"}, false, false},
	} {
		if s, ok := FromKeywords(c.before, c.after); s != c.spam || ok != c.signal {
			t.Errorf("%v to %v: %v %v", c.before, c.after, s, ok)
		}
	}
	if Role("") != "other" || Role(RoleJunk) != RoleJunk {
		t.Fatal("Role")
	}
}

func TestMessageTraceID(t *testing.T) {
	id := traceid.Message(traceid.New(), 3)
	conn := traceid.New()
	for name, c := range map[string]struct{ header, want string }{
		"ours":            {received(id) + "Subject: x\r\n\r\nbody", id},
		"LF":              {strings.ReplaceAll(received(id), "\r\n", "\n") + "\nbody", id},
		"on one line":     {"Received: from a by mx.example.com (Mailkern) with ESMTP id " + id + "; Tue, 1 Dec 2026\r\n\r\n", id},
		"a connection id": {"Received: from a by mx (Mailkern) with ESMTP id " + conn + "\r\n\r\n", ""},
		"not ours first":  {"Received: from a by mx.example.org with ESMTP id " + id + "\r\n" + received(id) + "\r\n", ""},
		"not valid":       {"Received: from a by mx (Mailkern) with ESMTP id tr_x.1\r\n\r\n", ""},
		"in the body":     {"Subject: x\r\n\r\n" + received(id), ""},
		"none":            {"Subject: x\r\n\r\n", ""},
		"cut short":       {"Received: from a\r\n\tby mx (Mailkern) with ESMTP", ""},
		"a long line":     {"X-Long: " + strings.Repeat("a", 10000) + "\r\n" + received(id) + "\r\n", id},
		"a long Received": {"Received: " + strings.Repeat("a ", 3000) + "\r\n\r\n", ""},
		"long folded":     {"Received: x\r\n" + strings.Repeat("\t"+strings.Repeat("b", 100)+"\r\n", 50) + "\r\n", ""},
		"empty":           {"", ""},
	} {
		if got := MessageTraceID(strings.NewReader(c.header)); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// FuzzMessageTraceID: no header panics the reader, and what it gives is a valid message trace id or nothing.
func FuzzMessageTraceID(f *testing.F) {
	f.Add(received(traceid.Message(traceid.New(), 1)))
	f.Add("Received: by x (Mailkern) with y id")
	f.Add("Received:\r\n\t\r\n")
	f.Fuzz(func(t *testing.T, header string) {
		got := MessageTraceID(strings.NewReader(header))
		if got != "" && (!traceid.Valid(got) || !strings.Contains(got, ".")) {
			t.Fatalf("%q", got)
		}
	})
}
