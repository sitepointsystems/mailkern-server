package store

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// reopenStore opens the same root again, as a restarted daemon does: nothing is shared with s.
func reopenStore(t *testing.T, s *Store) *Store {
	t.Helper()
	r, err := newStore(s.root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func open(t *testing.T, s *Store, mb Mailbox) *Handle {
	t.Helper()
	h, err := s.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func appendText(t *testing.T, h *Handle, folder, text string) Message {
	t.Helper()
	m, err := h.Append(folder, strings.NewReader(text), time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNewMailboxHasTheDefaultFolders(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	var names, rolesGot []string
	last := uint32(0)
	for _, fi := range h.Folders() {
		names = append(names, fi.Name)
		rolesGot = append(rolesGot, fi.Role)
		if !ValidStoreID(fi.ID) || !fi.Subscribed {
			t.Fatalf("%+v", fi)
		}
	}
	if strings.Join(names, ",") != "INBOX,Archive,Drafts,Junk,Sent,Trash" || strings.Join(rolesGot, ",") != "inbox,archive,drafts,junk,sent,trash" {
		t.Fatalf("%v %v", names, rolesGot)
	}
	// UIDVALIDITY: all different, from the clock, never repeated
	seen := map[uint32]bool{}
	for _, fi := range h.list.Folders {
		if seen[fi.UIDValidity] || fi.UIDValidity <= last {
			t.Fatalf("uidvalidity %d after %d", fi.UIDValidity, last)
		}
		seen[fi.UIDValidity], last = true, fi.UIDValidity
	}
	if st, err := h.Status(h.Inbox()); err != nil || st.Messages != 0 || st.UIDNext != 1 || st.HighestModSeq != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	// the same handle for every caller; the same folders after a restart
	if open(t, s, mbA) != h {
		t.Fatal("two handles for one mailbox")
	}
	again := open(t, reopenStore(t, s), mbA)
	if !slices.Equal(again.Folders(), h.Folders()) {
		t.Fatal("the folders differ after a restart")
	}
	for _, name := range []string{"inbox", "Inbox", "INBOX"} {
		if fi, ok := h.FolderByName(name); !ok || fi.Role != "inbox" {
			t.Fatalf("%q", name)
		}
	}
	if _, err := s.Open(Mailbox{Tenant: "../x", ID: mbA.ID}); err == nil {
		t.Fatal("a bad id opened")
	}
}

func TestAppendFlagsExpungeSurviveARestart(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	for i, text := range []string{"Subject: one\r\n\r\n1\r\n", "Subject: two\r\n\r\n2\r\n", "Subject: three\r\n\r\n3\r\n"} {
		if m := appendText(t, h, inbox, text); m.UID != uint32(i+1) || m.ModSeq != uint64(i+1) || m.Size != int64(len(text)) {
			t.Fatalf("%+v", m)
		}
	}
	m, err := h.SetFlags(inbox, 2, FlagSeen|FlagFlagged, []string{"$Forwarded", "$label1", "$label1"})
	if err != nil || m.ModSeq != 4 || strings.Join(m.Keywords, " ") != "$Forwarded $label1" {
		t.Fatalf("%+v %v", m, err)
	}
	// no change, no new modseq
	if m, _ := h.SetFlags(inbox, 2, FlagSeen|FlagFlagged, []string{"$label1", "$Forwarded"}); m.ModSeq != 4 {
		t.Fatalf("modseq %d", m.ModSeq)
	}
	msgs, _ := h.Messages(inbox)
	gone := msgs[0].Blob
	done, err := h.Expunge(inbox, []uint32{1, 3, 99, 1})
	if err != nil || !slices.Equal(done, []uint32{1, 3}) {
		t.Fatalf("%v %v", done, err)
	}
	if have, _ := s.Has(mbA, gone); have {
		t.Fatal("an expunged message's file is still there")
	}
	check := func(h *Handle) {
		t.Helper()
		st, err := h.Status(inbox)
		if err != nil || st.Messages != 1 || st.Unseen != 0 || st.UIDNext != 4 || st.HighestModSeq != 6 || strings.Join(st.Keywords, " ") != "$Forwarded $label1" {
			t.Fatalf("%+v %v", st, err)
		}
		if ex, _ := h.Expunged(inbox); len(ex) != 2 || ex[0] != [2]uint32{1, 1} || ex[1] != [2]uint32{3, 3} {
			t.Fatalf("expunged %v", ex)
		}
		msgs, _ := h.Messages(inbox)
		r, err := h.OpenMessage(msgs[0])
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		b.ReadFrom(r)
		r.Close()
		if msgs[0].UID != 2 || b.String() != "Subject: two\r\n\r\n2\r\n" {
			t.Fatalf("%+v %q", msgs[0], b.String())
		}
	}
	check(h)
	h2 := open(t, reopenStore(t, s), mbA)
	check(h2)
	// a UID is never given twice, even after a restart and an expunge
	if m := appendText(t, h2, inbox, "x"); m.UID != 4 || m.ModSeq != 7 {
		t.Fatalf("%+v", m)
	}
	if _, err := h2.SetFlags(inbox, 1, FlagSeen, nil); !errors.Is(err, ErrNoMessage) {
		t.Fatalf("flags on an expunged message: %v", err)
	}
}

func TestKeywordAndFlagLimits(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	appendText(t, h, inbox, "x")
	for _, kw := range [][]string{{"\\Seen"}, {"has space"}, {""}, {strings.Repeat("k", 65)}, {"a(b"}, {"ü"}} {
		if _, err := h.SetFlags(inbox, 1, 0, kw); err == nil {
			t.Fatalf("%q accepted", kw)
		}
	}
	many := make([]string, MaxKeywordsPerMessage+1)
	for i := range many {
		many[i] = "k" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if _, err := h.SetFlags(inbox, 1, 0, many); err == nil {
		t.Fatal("too many keywords on one message")
	}
	if _, err := h.SetFlags(inbox, 1, 1<<6, nil); err == nil {
		t.Fatal("an unknown flag")
	}
}

func logPath(t *testing.T, h *Handle, folder string) string {
	p, err := Path(h.s.root, Loc{Kind: KindLog, Mailbox: h.mb, Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A torn last record (a crash in the middle of an append) is dropped and cut off; later appends follow it.
func TestTornLastRecordIsDropped(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	appendText(t, h, inbox, "one")
	appendText(t, h, inbox, "two")
	lp := logPath(t, h, inbox)
	whole, _ := os.ReadFile(lp)
	frame, _ := encodeFrame(record{T: recFlags, UID: 1, Flags: FlagSeen, ModSeq: 99})
	n := 2
	for _, torn := range [][]byte{frame[:5], frame[:len(frame)-1], append(append([]byte{}, frame[:len(frame)-2]...), 'x', 'y')} {
		if err := os.WriteFile(lp, append(append([]byte{}, whole...), torn...), 0o600); err != nil {
			t.Fatal(err)
		}
		h2 := open(t, reopenStore(t, s), mbA)
		st, err := h2.Status(inbox)
		if err != nil || st.Messages != n || st.Unseen != n || st.HighestModSeq != uint64(n) {
			t.Fatalf("%+v %v", st, err)
		}
		if after, _ := os.ReadFile(lp); !bytes.Equal(after, whole) {
			t.Fatal("the torn record was not cut off")
		}
		n++
		if m := appendText(t, h2, inbox, "next"); m.UID != uint32(n) {
			t.Fatalf("%+v", m)
		}
		if st, err := open(t, reopenStore(t, s), mbA).Status(inbox); err != nil || st.Messages != n {
			t.Fatalf("%+v %v", st, err)
		}
		whole, _ = os.ReadFile(lp)
	}
}

// Damage before the last record stops that folder, and only that one.
func TestDamageInTheMiddleStopsTheFolder(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	appendText(t, h, inbox, "one")
	appendText(t, h, inbox, "two")
	lp := logPath(t, h, inbox)
	data, _ := os.ReadFile(lp)
	i := bytes.Index(data, []byte(`"append"`))
	data[i+2] ^= 0x20
	if err := os.WriteFile(lp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	s2, _ := newStore(s.root, osFS{}, slogTo(&logs))
	h2 := open(t, s2, mbA)
	if _, err := h2.Status(inbox); !errors.Is(err, errCorrupt) {
		t.Fatalf("a damaged folder loaded: %v", err)
	}
	if _, err := h2.Append(inbox, strings.NewReader("x"), time.Now(), 0, nil); !errors.Is(err, errCorrupt) {
		t.Fatalf("appended to a damaged folder: %v", err)
	}
	if !strings.Contains(logs.String(), "folder index damaged") {
		t.Fatal("no alarm in the log")
	}
	sent, _ := h2.FolderByName("Sent")
	if m, err := h2.Append(sent.ID, strings.NewReader("x"), time.Now(), 0, nil); err != nil || m.UID != 1 {
		t.Fatalf("another folder stopped too: %v", err)
	}
}

func TestSnapshotAndReplay(t *testing.T) {
	defer func(r int, b int64) { snapshotRecords, snapshotBytes = r, b }(snapshotRecords, snapshotBytes)
	snapshotRecords = 5
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	for i := 0; i < 7; i++ {
		appendText(t, h, inbox, "message")
	}
	h.Expunge(inbox, []uint32{2, 3, 5})
	h.SetFlags(inbox, 7, FlagSeen, []string{"$Junk"})
	snap, _ := Path(s.root, Loc{Kind: KindSnapshot, Mailbox: mbA, Folder: inbox})
	if _, err := os.Stat(snap); err != nil {
		t.Fatal("no snapshot after the log grew")
	}
	want, _ := h.Messages(inbox)
	wantSt, _ := h.Status(inbox)
	same := func(h *Handle) {
		t.Helper()
		got, err := h.Messages(inbox)
		st, _ := h.Status(inbox)
		if err != nil || len(got) != len(want) || st.UIDNext != wantSt.UIDNext || st.HighestModSeq != wantSt.HighestModSeq {
			t.Fatalf("%v: %d messages, %+v", err, len(got), st)
		}
		for i := range got {
			if got[i].UID != want[i].UID || got[i].ModSeq != want[i].ModSeq || got[i].Flags != want[i].Flags || !slices.Equal(got[i].Keywords, want[i].Keywords) || !got[i].InternalDate.Equal(want[i].InternalDate) {
				t.Fatalf("%+v, want %+v", got[i], want[i])
			}
		}
		if ex, _ := h.Expunged(inbox); len(ex) != 2 || ex[0] != [2]uint32{2, 3} || ex[1] != [2]uint32{5, 5} {
			t.Fatalf("expunged %v", ex)
		}
	}
	same(open(t, reopenStore(t, s), mbA))

	// a crash between the snapshot's rename and the log's cut: the log's records are in the snapshot already
	lp := logPath(t, h, inbox)
	before, _ := os.ReadFile(lp)
	f := h.folders[inbox]
	if err := h.snapshot(f); err != nil {
		t.Fatal(err)
	}
	full := []byte{}
	frame, _ := encodeFrame(record{T: recHeader, UIDValidity: f.uidValidity, UIDNext: 1})
	full = append(append(full, frame...), before...)
	if err := os.WriteFile(lp, full, 0o600); err != nil {
		t.Fatal(err)
	}
	same(open(t, reopenStore(t, s), mbA))
}

// A failing log write leaves the folder as it was, in memory and on disk, and the next write works.
func TestFailedRecordWriteChangesNothing(t *testing.T) {
	f := &failFS{}
	s := newTestStore(t, f)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	appendText(t, h, inbox, "one")
	for _, step := range []string{"write", "sync"} {
		f.mu.Lock()
		f.n, f.at, f.steps = 0, -1, nil
		f.failOn = step
		f.mu.Unlock()
		if _, err := h.SetFlags(inbox, 1, FlagSeen, nil); err == nil {
			t.Fatalf("%s: no error", step)
		}
		if st, _ := h.Status(inbox); st.Unseen != 1 || st.HighestModSeq != 1 {
			t.Fatalf("%s: memory changed: %+v", step, st)
		}
		if st, err := open(t, reopenStore(t, s), mbA).Status(inbox); err != nil || st.Unseen != 1 || st.HighestModSeq != 1 {
			t.Fatalf("%s: disk changed: %+v %v", step, st, err)
		}
	}
	f.mu.Lock()
	f.failOn = ""
	f.mu.Unlock()
	if m, err := h.SetFlags(inbox, 1, FlagSeen, nil); err != nil || m.ModSeq != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	if st, err := open(t, reopenStore(t, s), mbA).Status(inbox); err != nil || st.Unseen != 0 {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestFolderOperations(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	made, err := h.CreateFolder("Projects/2026")
	if err != nil || made.Name != "Projects/2026" {
		t.Fatalf("%+v %v", made, err)
	}
	if _, ok := h.FolderByName("Projects"); !ok {
		t.Fatal("the parent was not made")
	}
	if _, err := h.CreateFolder("projects/2026"); err != nil {
		t.Fatalf("names are case-sensitive apart from INBOX: %v", err)
	}
	if _, err := h.CreateFolder("Projects/2026"); !errors.Is(err, ErrFolderExists) {
		t.Fatalf("%v", err)
	}
	if _, err := h.CreateFolder("inbox"); !errors.Is(err, ErrFolderExists) {
		t.Fatalf("%v", err)
	}
	if _, err := h.CreateFolder("INBOX/Receipts"); err != nil {
		t.Fatalf("a folder under INBOX: %v", err)
	}
	for _, bad := range []string{"", "a//b", "/a", "a/", "a*", "b%", "tab\there", "\x7f", strings.Repeat("x", 256), strings.Repeat("a/", 16) + "a", "\xff"} {
		if _, err := h.CreateFolder(bad); !errors.Is(err, ErrFolderName) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if _, err := h.CreateFolder("Ordrer/Kunden Ä"); err != nil {
		t.Fatalf("a UTF-8 name: %v", err)
	}
	p, _ := h.FolderByName("Projects")
	child, _ := h.FolderByName("Projects/2026")
	m := appendText(t, h, child.ID, "in a child")
	if err := h.RenameFolder(p.ID, "Work"); err != nil {
		t.Fatal(err)
	}
	if fi, ok := h.FolderByName("Work/2026"); !ok || fi.ID != child.ID || fi.UIDValidity != child.UIDValidity {
		t.Fatalf("%+v", fi)
	}
	if err := h.RenameFolder(h.Inbox(), "Old"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("%v", err)
	}
	if err := h.RenameFolder(p.ID, "Work/2026/deeper"); err == nil {
		t.Fatal("renamed into itself or onto a name in use")
	}
	if err := h.DeleteFolder(p.ID); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("deleted a folder with a child: %v", err)
	}
	if err := h.DeleteFolder(child.ID); err != nil {
		t.Fatal(err)
	}
	if have, _ := s.Has(mbA, m.Blob); have {
		t.Fatal("a deleted folder's message file is still there")
	}
	if _, err := h.Status(child.ID); !errors.Is(err, ErrNoFolder) {
		t.Fatalf("%v", err)
	}
	// made again: a new id and a new UIDVALIDITY
	again, err := h.CreateFolder("Work/2026")
	if err != nil || again.ID == child.ID || again.UIDValidity <= child.UIDValidity {
		t.Fatalf("%+v %v", again, err)
	}
	if err := h.Subscribe(again.ID, false); err != nil {
		t.Fatal(err)
	}
	h2 := open(t, reopenStore(t, s), mbA)
	if fi, ok := h2.FolderByName("Work/2026"); !ok || fi.Subscribed || fi.ID != again.ID {
		t.Fatalf("%+v", fi)
	}
	if err := h.DeleteFolder(h.Inbox()); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("%v", err)
	}
}

func TestFolderListChecks(t *testing.T) {
	good := `{"version":1,"last_uidvalidity":10,"folders":[{"id":"` + mbA.ID + `","name":"INBOX","role":"inbox","uidvalidity":10,"subscribed":true}]}`
	if _, err := parseFolderList([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"no inbox":         strings.Replace(good, `"INBOX","role":"inbox"`, `"Box"`, 1),
		"inbox role moved": strings.Replace(good, `"role":"inbox"`, `"role":"sent"`, 1),
		"uidvalidity":      strings.Replace(good, `"uidvalidity":10`, `"uidvalidity":11`, 1),
		"bad id":           strings.Replace(good, mbA.ID, "../x", 1),
		"bad name":         strings.Replace(good, `"INBOX"`, `"a//b"`, 1),
		"unknown field":    strings.Replace(good, `"version":1`, `"version":1,"x":1`, 1),
		"version":          strings.Replace(good, `"version":1`, `"version":2`, 1),
		"trailing":         good + "{}",
	} {
		if _, err := parseFolderList([]byte(bad)); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

// The index's appends point at files in the mailbox: a delivery's file found without its record gets one.
func TestAddBlobForADeliveredFile(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	blob := DeliveryBlobID("ABCDEFGHIJKLMNOPQRSTUVWXYZ", mbA)
	if _, err := s.Deliver(mbA, blob, []byte("Received: x\r\n"), strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	date := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	m, err := h.AddBlob(h.Inbox(), blob, date, 0, nil, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err != nil || m.UID != 1 || m.Size != int64(len("Received: x\r\nbody")) || !m.InternalDate.Equal(date) {
		t.Fatalf("%+v %v", m, err)
	}
	// the same spool entry again: the same message, no second record
	if m2, err := h.AddBlob(h.Inbox(), blob, date, 0, nil, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"); err != nil || m2.UID != 1 {
		t.Fatalf("%+v %v", m2, err)
	}
	if ok, _ := h.HasSpoolRef(h.Inbox(), "ABCDEFGHIJKLMNOPQRSTUVWXYZ"); !ok {
		t.Fatal("the spool reference is not recorded")
	}
	if _, err := h.AddBlob(h.Inbox(), DeliveryBlobID("OTHER", mbA), date, 0, nil, ""); err == nil {
		t.Fatal("a record for a file that is not there")
	}
	// tenant B's mailbox is its own
	hb := open(t, s, mbB)
	if st, _ := hb.Status(hb.Inbox()); st.Messages != 0 {
		t.Fatal("B sees A's message")
	}
	if _, err := hb.AddBlob(hb.Inbox(), blob, date, 0, nil, ""); err == nil {
		t.Fatal("B indexed A's file")
	}
}

func slogTo(b *bytes.Buffer) *slog.Logger { return slog.New(slog.NewJSONHandler(b, nil)) }

func TestPathsOfTheIndex(t *testing.T) {
	root := "/var/lib/mailkern-mail"
	folder := mbB.ID
	for kind, want := range map[Kind]string{
		KindFolderList: filepath.Join(root, "tenants", mbA.Tenant, "mailboxes", mbA.ID, "folders.json"),
		KindFolder:     filepath.Join(root, "tenants", mbA.Tenant, "mailboxes", mbA.ID, "folders", folder),
		KindLog:        filepath.Join(root, "tenants", mbA.Tenant, "mailboxes", mbA.ID, "folders", folder, "index.log"),
		KindSnapshot:   filepath.Join(root, "tenants", mbA.Tenant, "mailboxes", mbA.ID, "folders", folder, "index.snap"),
	} {
		if got, err := Path(root, Loc{Kind: kind, Mailbox: mbA, Folder: folder}); err != nil || got != want {
			t.Fatalf("%d: %q %v", kind, got, err)
		}
	}
	if _, err := Path(root, Loc{Kind: KindLog, Mailbox: mbA, Folder: "../../x"}); err == nil {
		t.Fatal("a bad folder id")
	}
}
