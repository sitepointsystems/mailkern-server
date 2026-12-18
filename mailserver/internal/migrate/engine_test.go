// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	mb     = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	origin = "microsoft365:person@source.example"
	ctx    = context.Background()
	t0     = time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
)

// fakeSource is a source mailbox in memory: folders, their messages oldest first, pages of two.
type fakeSource struct {
	mu       sync.Mutex
	folders  []Folder
	messages map[string][]Message // folder id -> messages
	bodies   map[string]string    // message id -> MIME
	pageSize int

	opened    []string
	listings  int
	failList  int             // the listing call that fails (1-based), 0 never
	failOpen  map[string]bool // ids whose Open fails, a retry may mend it
	goneOpen  map[string]bool // ids the source can never give
	foldersOK bool
}

type gone struct{}

func (gone) Error() string   { return "the message is gone at the source" }
func (gone) Permanent() bool { return true }

func newFake() *fakeSource {
	return &fakeSource{messages: map[string][]Message{}, bodies: map[string]string{}, pageSize: 2, failOpen: map[string]bool{}, goneOpen: map[string]bool{}, foldersOK: true}
}

func (s *fakeSource) folder(id, parent, name string, kind Kind) {
	s.folders = append(s.folders, Folder{ID: id, ParentID: parent, Name: name, Kind: kind})
}

func (s *fakeSource) add(folder string, m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Received.IsZero() {
		m.Received = t0.Add(time.Duration(len(s.bodies)) * time.Hour)
	}
	s.messages[folder] = append(s.messages[folder], m)
	s.bodies[m.ID] = fmt.Sprintf("Message-ID: <%s@source.example>\r\nSubject: message %s\r\n\r\nThe text of %s.\r\n", m.ID, m.ID, m.ID)
}

func (s *fakeSource) Folders(context.Context) ([]Folder, error) {
	if !s.foldersOK {
		return nil, errors.New("the source cannot be reached")
	}
	return slices.Clone(s.folders), nil
}

func (s *fakeSource) Messages(_ context.Context, f Folder, cursor string) (Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listings++
	if s.listings == s.failList {
		return Page{}, errors.New("the source cannot be reached")
	}
	at := 0
	if cursor != "" {
		at, _ = strconv.Atoi(cursor)
	}
	all := s.messages[f.ID]
	end := min(at+s.pageSize, len(all))
	return Page{Messages: slices.Clone(all[at:end]), Next: strconv.Itoa(end), Done: end == len(all)}, nil
}

func (s *fakeSource) Open(_ context.Context, _ Folder, m Message) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.goneOpen[m.ID] {
		return nil, gone{}
	}
	if s.failOpen[m.ID] {
		return nil, errors.New("the source cannot be reached")
	}
	s.opened = append(s.opened, m.ID)
	return io.NopCloser(strings.NewReader(s.bodies[m.ID])), nil
}

// fakeReporter keeps every report; stopAfter > 0 answers "stop" from that report on.
type fakeReporter struct {
	mu        sync.Mutex
	reports   []Progress
	stopAfter int
	fail      bool
}

func (r *fakeReporter) Report(_ context.Context, id string, p Progress) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != "mim_TEST" {
		return false, errors.New("another import")
	}
	if r.fail {
		return false, errors.New("the control plane cannot be reached")
	}
	r.reports = append(r.reports, p)
	return r.stopAfter == 0 || len(r.reports) < r.stopAfter, nil
}

func (r *fakeReporter) last() Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reports[len(r.reports)-1]
}

type quotas struct{ q store.Quota }

func (q *quotas) Quota(store.Mailbox) store.Quota { return q.q }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "store"), quiet())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func newEngine(t *testing.T, st *store.Store) (*Engine, *fakeReporter) {
	t.Helper()
	r := &fakeReporter{}
	e, err := New(st, r, quiet())
	if err != nil {
		t.Fatal(err)
	}
	return e, r
}

func job(src Source) Job { return Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: src} }

// exchangeLike is a source with the well-known folders, nested folders and messages in several states.
func exchangeLike() *fakeSource {
	s := newFake()
	s.folder("AAMk-inbox", "", "Inbox", KindInbox)
	s.folder("AAMk-sent", "", "Sent Items", KindSent)
	s.folder("AAMk-drafts", "", "Drafts", KindDrafts)
	s.folder("AAMk-deleted", "", "Deleted Items", KindTrash)
	s.folder("AAMk-junk", "", "Junk Email", KindJunk)
	s.folder("AAMk-archive", "", "Archive", KindArchive)
	s.folder("AAMk-projects", "AAMk-inbox", "Projects", KindOther)
	s.folder("AAMk-2025", "AAMk-projects", "2025", KindOther)
	s.folder("AAMk-receipts", "", "Receipts", KindOther)
	s.folder("AAMk-slash", "", "Clients/Partners", KindOther)
	s.add("AAMk-inbox", Message{ID: "in-1", Read: true})
	s.add("AAMk-inbox", Message{ID: "in-2", Flagged: true})
	s.add("AAMk-inbox", Message{ID: "in-3", Read: true, Flagged: true, Answered: true})
	s.add("AAMk-sent", Message{ID: "sent-1", Read: true})
	s.add("AAMk-drafts", Message{ID: "draft-1", Draft: true})
	s.add("AAMk-deleted", Message{ID: "del-1", Read: true})
	s.add("AAMk-junk", Message{ID: "junk-1"})
	s.add("AAMk-archive", Message{ID: "arch-1", Read: true})
	s.add("AAMk-2025", Message{ID: "deep-1", Read: true})
	s.add("AAMk-2025", Message{ID: "deep-2"})
	s.add("AAMk-receipts", Message{ID: "rec-1"})
	s.add("AAMk-slash", Message{ID: "slash-1"})
	return s
}

// messages lists a folder's messages by name.
func messages(t *testing.T, st *store.Store, name string) []store.Message {
	t.Helper()
	h, err := st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	fi, ok := h.FolderByName(name)
	if !ok {
		t.Fatalf("no folder %q in %v", name, h.Folders())
	}
	msgs, err := h.Messages(fi.ID)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

func total(t *testing.T, st *store.Store) int {
	t.Helper()
	h, _ := st.Open(mb)
	_, n := h.Usage()
	return n
}

func TestImportMapsFoldersFlagsAndDates(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	src := exchangeLike()
	p, err := e.Run(ctx, job(src))
	if err != nil {
		t.Fatal(err)
	}
	want := Progress{State: StateFinished, FoldersTotal: 10, FoldersDone: 10, Messages: 12, Bytes: p.Bytes}
	if p != want || p.Bytes == 0 || rep.last() != p {
		t.Fatalf("%+v, reported %+v", p, rep.last())
	}
	for name, n := range map[string]int{"INBOX": 3, "Sent": 1, "Drafts": 1, "Trash": 1, "Junk": 1, "Archive": 1, "INBOX/Projects": 0, "INBOX/Projects/2025": 2, "Receipts": 1, "Clients-Partners": 1} {
		if got := len(messages(t, st, name)); got != n {
			t.Errorf("%s: %d messages, want %d", name, got, n)
		}
	}
	in := messages(t, st, "INBOX")
	flags := []store.Flag{store.FlagSeen, store.FlagFlagged, store.FlagSeen | store.FlagFlagged | store.FlagAnswered}
	for i, m := range in {
		if m.Flags != flags[i] {
			t.Errorf("INBOX %d: flags %v, want %v", i, m.Flags, flags[i])
		}
		if !m.InternalDate.Equal(t0.Add(time.Duration(i) * time.Hour)) {
			t.Errorf("INBOX %d: internal date %v", i, m.InternalDate)
		}
	}
	if d := messages(t, st, "Drafts")[0]; d.Flags != store.FlagDraft {
		t.Errorf("draft flags %v", d.Flags)
	}
	// the message as the source gave it, byte for byte
	h, _ := st.Open(mb)
	r, err := h.OpenMessage(in[0])
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if string(got) != src.bodies["in-1"] {
		t.Errorf("stored %q", got)
	}
	// the well-known folders went into the mailbox's own, whatever it calls them: no second Sent
	names := []string{}
	for _, fi := range h.Folders() {
		names = append(names, fi.Name)
	}
	if strings.Count(strings.Join(names, ","), "Sent") != 1 || slices.Contains(names, "Sent Items") || slices.Contains(names, "Inbox") {
		t.Errorf("folders %v", names)
	}
}

// The mailbox's own folder of a role takes that role's mail, renamed or not.
func TestImportIntoRenamedRoleFolders(t *testing.T) {
	st := newStore(t)
	h, _ := st.Open(mb)
	sent, _ := h.FolderByName("Sent")
	if err := h.RenameFolder(sent.ID, "Sent Mail"); err != nil {
		t.Fatal(err)
	}
	src := newFake()
	src.folder("s", "", "Sent Items", KindSent)
	src.folder("s2", "s", "Customers", KindOther)
	src.add("s", Message{ID: "1"})
	src.add("s2", Message{ID: "2"})
	e, _ := newEngine(t, st)
	if _, err := e.Run(ctx, job(src)); err != nil {
		t.Fatal(err)
	}
	if len(messages(t, st, "Sent Mail")) != 1 || len(messages(t, st, "Sent Mail/Customers")) != 1 {
		t.Fatal("not in the renamed folder")
	}
	if _, ok := h.FolderByName("Sent"); ok {
		t.Fatal("a second Sent was made")
	}
}

// A run that stops in the middle of a folder (the source went away, the server restarted) goes on where it stopped,
// stores nothing twice, and asks the source only for what is missing. A run once finished brings nothing new, and
// never brings back what the person deleted; a catch-up brings what came since.
func TestImportResumesAndStoresOnce(t *testing.T) {
	st := newStore(t)
	src := exchangeLike()
	src.failList = 4 // Archive, Drafts, the Inbox's first page, then its second
	e, rep := newEngine(t, st)
	p, err := e.Run(ctx, job(src))
	if err == nil || p.State != StateRunning || rep.last().State != StateRunning || rep.last().LastError == "" {
		t.Fatalf("%+v %v", p, err)
	}
	firstRun := slices.Clone(src.opened)
	if !slices.Equal(firstRun, []string{"arch-1", "draft-1", "in-1", "in-2"}) || p.Messages != 4 {
		t.Fatalf("opened %v, %+v", firstRun, p)
	}

	// a new engine, as after a restart
	e2, rep2 := newEngine(t, st)
	src.opened = nil
	p, err = e2.Run(ctx, job(src))
	if err != nil || p.State != StateFinished || p.Messages != 12 || p.FoldersDone != 10 {
		t.Fatalf("%+v %v", p, err)
	}
	if slices.ContainsFunc(src.opened, func(id string) bool { return slices.Contains(firstRun, id) }) {
		t.Errorf("asked again for %v", src.opened)
	}
	if total(t, st) != 12 {
		t.Fatalf("%d messages stored", total(t, st))
	}
	if first := rep2.reports[0]; first.Messages != 4 || first.FoldersDone != 2 {
		t.Errorf("the counts did not go on: %+v", first)
	}

	// the person deletes one; running again changes nothing and asks for nothing
	h, _ := st.Open(mb)
	inbox := h.Inbox()
	msgs, _ := h.Messages(inbox)
	if _, err := h.Expunge(inbox, []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	src.opened = nil
	if p, err := e2.Run(ctx, job(src)); err != nil || p.State != StateFinished || p.Messages != 12 {
		t.Fatalf("%+v %v", p, err)
	}
	if len(src.opened) != 0 || total(t, st) != 11 {
		t.Fatalf("opened %v, %d stored", src.opened, total(t, st))
	}

	// new mail at the source, then a catch-up: only that comes over
	src.add("AAMk-inbox", Message{ID: "in-4"})
	src.add("AAMk-2025", Message{ID: "deep-3"})
	catchUp := job(src)
	catchUp.CatchUp = true
	if p, err := e2.Run(ctx, catchUp); err != nil || p.Messages != 14 || p.FoldersDone != 10 {
		t.Fatalf("%+v %v", p, err)
	}
	if !slices.Equal(src.opened, []string{"in-4", "deep-3"}) || total(t, st) != 13 {
		t.Fatalf("opened %v, %d stored", src.opened, total(t, st))
	}

	// another account into the same mailbox is another origin: its own ledger, its own messages
	src.opened = nil
	other := job(src)
	other.Origin = "microsoft365:someone-else@source.example"
	if p, err := e2.Run(ctx, other); err != nil || p.Messages != 14 || len(src.opened) != 14 || total(t, st) != 27 {
		t.Fatalf("%+v %v %v, %d stored", p, err, src.opened, total(t, st))
	}
}

// A crash after the store took a message and before the ledger knew: the run finds the copy, and stores no second.
func TestImportAfterACrashBeforeTheLedger(t *testing.T) {
	st := newStore(t)
	src := newFake()
	src.folder("i", "", "Inbox", KindInbox)
	src.add("i", Message{ID: "one"})
	h, _ := st.Open(mb)
	if _, _, err := st.ImportMessage(mb, h.Inbox(), blobID(mb, origin, "one"), t0, 0, 0, strings.NewReader(src.bodies["one"])); err != nil {
		t.Fatal(err)
	}
	e, _ := newEngine(t, st)
	p, err := e.Run(ctx, job(src))
	if err != nil || p.Messages != 1 || total(t, st) != 1 {
		t.Fatalf("%+v %v, %d stored", p, err, total(t, st))
	}
}

// A full mailbox pauses the import, with nothing half done; once there is room it goes on.
func TestImportPausesWhenTheMailboxIsFull(t *testing.T) {
	st := newStore(t)
	q := &quotas{q: store.Quota{Messages: 5}}
	st.SetQuotas(q)
	e, rep := newEngine(t, st)
	src := exchangeLike()
	p, err := e.Run(ctx, job(src))
	if err != nil || p.State != StatePaused || p.Reason != ReasonQuotaFull || p.Messages != 5 || rep.last() != p {
		t.Fatalf("%+v %v", p, err)
	}
	if !strings.Contains(p.LastError, "full") || total(t, st) != 5 {
		t.Fatalf("%+v, %d stored", p, total(t, st))
	}
	// by size, before the download
	src2 := newFake()
	src2.folder("i", "", "Inbox", KindInbox)
	src2.add("i", Message{ID: "big", Size: 1 << 20})
	st2 := newStore(t)
	st2.SetQuotas(&quotas{q: store.Quota{Bytes: 1000}})
	e2, _ := newEngine(t, st2)
	if p, err := e2.Run(ctx, job(src2)); err != nil || p.Reason != ReasonQuotaFull || len(src2.opened) != 0 {
		t.Fatalf("%+v %v %v", p, err, src2.opened)
	}

	q.q = store.Quota{}
	p, err = e.Run(ctx, job(src))
	if err != nil || p.State != StateFinished || p.Messages != 12 || total(t, st) != 12 {
		t.Fatalf("%+v %v, %d stored", p, err, total(t, st))
	}
}

// A person paused or cancelled it meanwhile: the engine stops at the next report.
func TestImportStopsWhenTheControlPlaneSaysSo(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	e.ReportEvery = 2
	rep.stopAfter = 2 // the first report (at the start) says go on, the second (Archive read) stop
	src := exchangeLike()
	p, err := e.Run(ctx, job(src))
	if err != nil || p.State != StateRunning || len(rep.reports) != 2 || p.Messages != 1 || total(t, st) != 1 {
		t.Fatalf("%+v %v, %d reports, %d stored", p, err, len(rep.reports), total(t, st))
	}
	// at the very start too
	rep.reports, rep.stopAfter = nil, 1
	src.opened = nil
	if _, err := e.Run(ctx, job(src)); err != nil || len(src.opened) != 0 {
		t.Fatalf("%v %v", err, src.opened)
	}
	// a control plane that cannot be reached does not stop the import; only its end is an error to send again
	rep.reports, rep.stopAfter, rep.fail = nil, 0, true
	p, err = e.Run(ctx, job(src))
	if err == nil || p.State != StateFinished || total(t, st) != 12 {
		t.Fatalf("%+v %v", p, err)
	}
}

// A message the source can never give is counted and left; one it cannot give now is tried again at the next run.
func TestImportErrors(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	src := exchangeLike()
	src.goneOpen["in-2"] = true
	src.failOpen["sent-1"] = true
	p, err := e.Run(ctx, job(src))
	if !errors.Is(err, ErrIncomplete) || p.Errors != 2 || p.Messages != 10 || p.FoldersDone != 9 {
		t.Fatalf("%+v %v", p, err)
	}
	if strings.Contains(fmt.Sprint(rep.reports), "in-2") || strings.Contains(fmt.Sprint(rep.reports), "sent-1") {
		t.Error("a report names a message")
	}
	delete(src.failOpen, "sent-1")
	src.opened = nil
	p, err = e.Run(ctx, job(src))
	if err != nil || p.State != StateFinished || p.Errors != 1 || p.Messages != 11 || !slices.Equal(src.opened, []string{"sent-1"}) {
		t.Fatalf("%+v %v %v", p, err, src.opened)
	}
	// the source's folders cannot be read: the import is still running, and the run is an error
	src.foldersOK = false
	if p, err := e.Run(ctx, job(src)); err == nil || p.State != StateRunning {
		t.Fatalf("%+v %v", p, err)
	}
	// a message without a usable id is counted, nothing more
	src3 := newFake()
	src3.folder("i", "", "Inbox", KindInbox)
	src3.messages["i"] = []Message{{ID: ""}, {ID: strings.Repeat("x", MaxSourceID+1)}}
	e3, _ := newEngine(t, newStore(t))
	if p, err := e3.Run(ctx, job(src3)); !errors.Is(err, ErrIncomplete) || p.Errors != 2 || p.Messages != 0 {
		t.Fatalf("%+v %v", p, err)
	}
}

// A listing that does not move on is an error, not a loop.
type stuckSource struct{ *fakeSource }

func (s stuckSource) Messages(ctx context.Context, f Folder, cursor string) (Page, error) {
	p, err := s.fakeSource.Messages(ctx, f, cursor)
	p.Next, p.Done = "same", false
	return p, err
}

func TestImportListingThatDoesNotMoveOn(t *testing.T) {
	src := newFake()
	src.folder("i", "", "Inbox", KindInbox)
	src.add("i", Message{ID: "1"})
	e, _ := newEngine(t, newStore(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := e.Run(ctx, job(stuckSource{src})); !errors.Is(err, ErrIncomplete) {
			t.Errorf("%v", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the run does not end")
	}
}

// A damaged ledger fails the import rather than guess; a line a crash tore off is dropped.
func TestImportLedger(t *testing.T) {
	st := newStore(t)
	src := exchangeLike()
	e, rep := newEngine(t, st)
	key := ledgerKey(mb, origin)
	if err := st.AppendImportLog(mb, key, []byte(`{"m":"`+blobID(mb, origin, "in-1")+`","n":5}`+"\n")); err != nil {
		t.Fatal(err)
	}
	// a torn last line, as a crash leaves it: dropped (the next whole line follows it on a line of its own)
	path, _ := store.Path(st.Root(), store.Loc{Kind: store.KindImportLog, Mailbox: mb, Blob: key})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"m":"0123`)
	f.Close()
	l, err := openLedger(st, mb, origin)
	if err != nil || l.msgs != 1 || l.bytes != 5 {
		t.Fatalf("%+v %v", l, err)
	}
	os.WriteFile(path, []byte("{\"m\":\"x\"}\n"), 0o600)
	p, err := e.Run(ctx, job(src))
	if err != nil || p.State != StateFailed || p.Reason != ReasonLedgerDamaged || rep.last().Reason != ReasonLedgerDamaged || total(t, st) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{`{"m":"0123456789abcdef0123456789abcdef","d":"x"}`, `{"q":1}`, `{"x":"short"}`, `{"m":"0123456789abcdef0123456789abcdef","n":-1}`, `[]`, `{"d":"a"} {"d":"b"}`, `{"c":"","v":"x"}`,
		`{"x":"0123456789abcdef0123456789abcdef","a":"archive"}`, `{"d":"a","a":"archive"}`, `{"m":"0123456789abcdef0123456789abcdef","a":"` + strings.Repeat("p", 65) + `"}`} {
		var l ledger
		if err := l.load([]byte(bad + "\n")); !errors.Is(err, ErrLedgerDamaged) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// #1117: a message of another part (the Online Archive) is counted in the messages and apart, once
	var parts ledger
	a, b := `{"m":"0123456789abcdef0123456789abcdef","n":3,"a":"archive"}`, `{"m":"fedcba9876543210fedcba9876543210","n":4}`
	if err := parts.load([]byte(a + "\n" + b + "\n" + a + "\n")); err != nil || parts.msgs != 2 || parts.bytes != 7 || parts.partCount() != 1 {
		t.Errorf("parts: %d %d %d %v", parts.msgs, parts.bytes, parts.parts, err)
	}
}

func TestOneRunAtATime(t *testing.T) {
	e, _ := newEngine(t, newStore(t))
	e.running[ledgerKey(mb, origin)] = true
	if _, err := e.Run(ctx, job(newFake())); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	for _, j := range []Job{{}, {ID: "x", Mailbox: mb, Source: newFake()}, {ID: "x", Origin: "o", Source: newFake()}, {ID: "x", Origin: "o", Mailbox: mb}} {
		if _, err := e.Run(ctx, j); err == nil || errors.Is(err, ErrBusy) {
			t.Errorf("%+v: %v", j, err)
		}
	}
}

// Imported mail never meets the delivery: a mailbox with a rule that throws all mail away and a vacation response
// on gets every message in its folder, and no reply is recorded or sent. The package cannot reach the delivery, the
// rules, the replies, the spool or the network to send: it imports none of them.
func TestImportedMailTriggersNoRuleOrReply(t *testing.T) {
	st := newStore(t)
	rules := []byte(`{"scripts":[{"name":"discard all","active":true,"content":"discard;"}]}`)
	vacation := []byte(`{"enabled":true,"subject":"Away","text":"I am away."}`)
	if err := st.WriteSetting(mb, "sieve", rules); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSetting(mb, "vacation", vacation); err != nil {
		t.Fatal(err)
	}
	e, _ := newEngine(t, st)
	if p, err := e.Run(ctx, job(exchangeLike())); err != nil || p.Messages != 12 {
		t.Fatalf("%+v %v", p, err)
	}
	if total(t, st) != 12 || len(messages(t, st, "INBOX")) != 3 {
		t.Fatal("a message did not stay where it was imported")
	}
	if _, err := st.ReadSetting(mb, "vacation-replies"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a vacation reply was recorded: %v", err)
	}
	for name, want := range map[string][]byte{"sieve": rules, "vacation": vacation} {
		if got, _ := st.ReadSetting(mb, name); string(got) != string(want) {
			t.Errorf("%s changed", name)
		}
	}

	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	forbidden := []string{"/delivery", "/sieve", "/vacation", "/smtpd", "/relay", "/spool", "/spam", "/dsn", "/imip", "/push", "net/smtp"}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if strings.HasSuffix(path, bad) || strings.Contains(path, "/internal"+bad+"/") {
					t.Errorf("%s imports %s", name, path)
				}
			}
			if strings.Contains(path, "mailkern/mailserver/internal/") && !strings.HasSuffix(path, "/internal/store") {
				t.Errorf("%s imports %s: the engine writes through the store and nothing else", name, path)
			}
		}
	}
}
