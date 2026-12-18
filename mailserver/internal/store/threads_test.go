package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func mail(msgID, subject string, refs ...string) string {
	var b strings.Builder
	b.WriteString("From: a@example.com\r\n")
	if msgID != "" {
		b.WriteString("Message-ID: <" + msgID + ">\r\n")
	}
	if len(refs) > 0 {
		b.WriteString("In-Reply-To: <" + refs[len(refs)-1] + ">\r\n")
		b.WriteString("References:")
		for _, r := range refs {
			b.WriteString("\r\n <" + r + ">")
		}
		b.WriteString("\r\n")
	}
	b.WriteString("Subject: " + subject + "\r\n\r\nbody\r\n")
	return b.String()
}

// A reply joins its thread when the subject matches; another subject, no ids, or a thread whose messages are all
// gone start a new one. A reply that came first is joined by the message it answers. Threads stay what they
// were after a move, a snapshot and a restart.
func TestThreads(t *testing.T) {
	s, h, arch := moveFixture(t)
	in := h.Inbox()
	root := appendText(t, h, in, mail("root@example.com", "Plans for the week"))
	if root.Thread != root.Blob {
		t.Fatalf("a first message starts its thread: %+v", root)
	}
	reply := appendText(t, h, in, mail("r1@example.com", "Re: Plans for the week", "root@example.com"))
	fwd := appendText(t, h, arch.ID, mail("r2@example.com", "Fwd: [team]  RE: plans  for the WEEK", "root@example.com", "r1@example.com"))
	other := appendText(t, h, in, mail("r3@example.com", "Something else", "root@example.com"))
	bare := appendText(t, h, in, "Subject: Plans for the week\r\n\r\nno ids\r\n")
	if reply.Thread != root.Blob || fwd.Thread != root.Blob {
		t.Fatalf("replies: %s %s, want %s", reply.Thread, fwd.Thread, root.Blob)
	}
	if other.Thread != other.Blob || bare.Thread != bare.Blob {
		t.Fatalf("another subject or no ids: %+v %+v", other, bare)
	}

	// a reply first, then what it answers (by the reply's References), then a reply to the late one
	early := appendText(t, h, in, mail("child@example.com", "Re: Lunch", "parent@example.com"))
	late := appendText(t, h, in, mail("parent@example.com", "Lunch"))
	if late.Thread != early.Blob {
		t.Fatalf("the late parent joins the early reply's thread: %s, want %s", late.Thread, early.Blob)
	}

	// a move keeps the thread; so do a snapshot and a restart
	moved, err := h.Move(in, reply.UID, arch.ID)
	if err != nil || moved.Thread != root.Blob {
		t.Fatalf("%+v %v", moved, err)
	}
	h.mu.Lock()
	f, _ := h.folder(arch.ID)
	err = h.snapshot(f)
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	h2 := open(t, reopenStore(t, s), h.mb)
	threads := map[string]string{}
	for _, fi := range h2.Folders() {
		msgs, _ := h2.Messages(fi.ID)
		for _, m := range msgs {
			threads[m.Blob] = m.Thread
		}
	}
	for _, m := range []Message{root, reply, fwd, other, bare, early, late} {
		if threads[m.Blob] != m.Thread {
			t.Fatalf("after a restart %s is in %s, was %s", m.Blob, threads[m.Blob], m.Thread)
		}
	}
	// after the restart, a new reply still finds its thread from the indexes alone
	r4 := appendText(t, h2, in, mail("r4@example.com", "Re: Plans for the week", "root@example.com", "r2@example.com"))
	if r4.Thread != root.Blob {
		t.Fatalf("after a restart: %s, want %s", r4.Thread, root.Blob)
	}

	// once every message of a thread is gone, a reply to it starts a new thread
	msgs, _ := h2.Messages(in)
	for _, m := range msgs {
		if m.Thread == early.Blob {
			if _, err := h2.Expunge(in, []uint32{m.UID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	again := appendText(t, h2, in, mail("again@example.com", "Re: Lunch", "parent@example.com"))
	if again.Thread != again.Blob {
		t.Fatalf("a reply to a gone thread: %+v", again)
	}

	// the folder counts
	sums, _ := h2.Summaries()
	for _, s := range sums {
		if s.ID == h2.Inbox() {
			// root+r4 (one thread, both unseen), other, bare, again
			if s.Messages != 5 || s.Threads != 4 || s.UnreadThreads != 4 {
				t.Fatalf("%+v", s)
			}
		}
	}
	if _, err := h2.SetFlags(in, root.UID, FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	sums, _ = h2.Summaries()
	for _, s := range sums {
		if s.ID == h2.Inbox() && (s.Threads != 4 || s.UnreadThreads != 4) {
			t.Fatalf("r4 is still unseen: %+v", s)
		}
	}
}

func TestThreadHeaderReading(t *testing.T) {
	ti := readThreadInfo(strings.NewReader("Message-ID: <A@Example.COM>\r\nmessage-id: <second@example.com>\r\n" +
		"References: <x@example.com>\r\n\t<y@example.com> <broken\r\nIn-Reply-To: <y@example.com>\r\n" +
		"Subject: =?UTF-8?Q?Re=3A_Gr=C3=BC=C3=9Fe?=\r\n\r\nReferences: <body@example.com>\r\n"))
	if ti.id != threadKey("a@example.com") {
		t.Fatalf("the first Message-ID, in lower case: %+v", ti)
	}
	if !slices.Equal(ti.refs, []string{threadKey("y@example.com"), threadKey("x@example.com")}) {
		t.Fatalf("In-Reply-To first, then References from the last, each once, nothing from the body: %+v", ti)
	}
	if ti.subj != threadKey("grüße") {
		t.Fatalf("the decoded base subject: %+v", ti)
	}
	long := "References:"
	for i := 0; i < 50; i++ {
		long += " <" + strings.Repeat("r", i+1) + "@example.com>"
	}
	ti = readThreadInfo(strings.NewReader(long + "\r\n\r\n"))
	if len(ti.refs) != maxThreadRefs || ti.refs[0] != threadKey(strings.Repeat("r", 50)+"@example.com") || ti.id != "" {
		t.Fatalf("the nearest %d references: %d", maxThreadRefs, len(ti.refs))
	}
	for in, want := range map[string]string{
		"Re: Re: Hello":           "hello",
		"RE: [list] Fwd: Hello  ": "hello",
		"Hello (fwd)":             "hello",
		"AW: SV: Hello":           "hello",
		"[only a tag]":            "[only a tag]",
		"  ":                      "",
		"Re:":                     "",
	} {
		if got := threadSubject(in); got != want {
			t.Errorf("threadSubject(%q) = %q, want %q", in, got, want)
		}
	}
	if got := msgIDs(" <a@b> junk <> <c d> <e@f>"); !slices.Equal(got, []string{"a@b", "e@f"}) {
		t.Fatalf("%q", got)
	}
}

// Thread fields of an append record are checked when the index is read.
func TestThreadFieldsAreChecked(t *testing.T) {
	blob := strings.Repeat("a", 32)
	f := newFolder("x")
	f.header, f.uidValidity, f.uidNext = true, 1, 1
	good := record{T: recAppend, UID: 1, Blob: blob, Size: 1, Date: 1, ModSeq: 1, Thread: strings.Repeat("b", 32), ThreadID: threadKey("a"), ThreadRefs: []string{threadKey("b")}, ThreadSubj: threadKey("")}
	if err := f.checkAppend(good, false); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*record){
		"thread is the blob":  func(r *record) { r.Thread = r.Blob },
		"thread not an id":    func(r *record) { r.Thread = "../x" },
		"id not a key":        func(r *record) { r.ThreadID = "XYZ" },
		"subject not a key":   func(r *record) { r.ThreadSubj = strings.Repeat("0", 15) },
		"a reference not one": func(r *record) { r.ThreadRefs = []string{"g" + strings.Repeat("0", 15)} },
		"too many references": func(r *record) { r.ThreadRefs = slices.Repeat([]string{threadKey("c")}, maxThreadRefs+1) },
	} {
		r := good
		change(&r)
		if err := f.checkAppend(r, false); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func mustObjChanges(t *testing.T, get func(string, int) (Changes, error), since string, limit int) Changes {
	t.Helper()
	c, err := get(since, limit)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Email and thread changes: created, updated (flags, a move), destroyed, a message that came and went, paging,
// and states that cannot be told.
func TestEmailAndThreadChanges(t *testing.T) {
	_, h, arch := moveFixture(t)
	in := h.Inbox()
	keep := appendText(t, h, in, mail("keep@example.com", "Keep"))
	drop := appendText(t, h, in, mail("drop@example.com", "Drop"))
	s0 := h.State()

	a := appendText(t, h, in, mail("a@example.com", "Re: Keep", "keep@example.com")) // joins keep's thread
	if _, err := h.SetFlags(in, keep.UID, FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Move(in, drop.UID, arch.ID); err != nil {
		t.Fatal(err)
	}
	gone := appendText(t, h, in, mail("gone@example.com", "Gone"))
	if _, err := h.Expunge(in, []uint32{gone.UID}); err != nil {
		t.Fatal(err)
	}
	msgs, _ := h.Messages(arch.ID)
	if _, err := h.Expunge(arch.ID, []uint32{msgs[0].UID}); err != nil { // drop, moved there
		t.Fatal(err)
	}

	ch := mustObjChanges(t, h.EmailChanges, s0, 100)
	if !slices.Equal(ch.Created, []string{a.Blob}) || !slices.Equal(ch.Updated, []string{keep.Blob}) ||
		!slices.Equal(ch.Destroyed, []string{drop.Blob}) || ch.HasMore || ch.NewState != h.State() {
		t.Fatalf("emails: %+v", ch)
	}
	th := mustObjChanges(t, h.ThreadChanges, s0, 100)
	if len(th.Created) != 0 || !slices.Equal(th.Updated, []string{keep.Thread}) || !slices.Equal(th.Destroyed, []string{drop.Thread}) {
		t.Fatalf("threads: %+v", th)
	}
	if ch := mustObjChanges(t, h.EmailChanges, h.State(), 100); len(ch.Created)+len(ch.Updated)+len(ch.Destroyed) != 0 || ch.HasMore {
		t.Fatalf("nothing since now: %+v", ch)
	}

	// paging: one message at a time, each new state a step on
	var seen []string
	state := s0
	for i := 0; ; i++ {
		if i > 10 {
			t.Fatal("no end")
		}
		ch := mustObjChanges(t, h.EmailChanges, state, 1)
		seen = append(seen, ch.Created...)
		seen = append(seen, ch.Updated...)
		seen = append(seen, ch.Destroyed...)
		if len(ch.Created)+len(ch.Updated)+len(ch.Destroyed) > 1 {
			t.Fatalf("more than the limit: %+v", ch)
		}
		state = ch.NewState
		if !ch.HasMore {
			break
		}
	}
	slices.Sort(seen)
	want := []string{a.Blob, keep.Blob, drop.Blob}
	slices.Sort(want)
	if !slices.Equal(slices.Compact(seen), want) {
		t.Fatalf("paged %v, want %v", seen, want)
	}

	for _, bad := range []string{"", "x", "0000000000000000-1", h.State() + "0", strings.Split(h.State(), "-")[0] + "-999999"} {
		if _, err := h.EmailChanges(bad, 10); !errors.Is(err, ErrStateUnknown) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := h.ThreadChanges(s0, 0); !errors.Is(err, ErrStateUnknown) {
		t.Fatal("a limit of 0")
	}
}

// Past maxObjEvents the older half is forgotten, and a state from before it cannot be told; a removed folder
// whose messages cannot be read makes every earlier state unknown.
func TestObjLogBounds(t *testing.T) {
	old := maxObjEvents
	maxObjEvents = 10
	defer func() { maxObjEvents = old }()
	_, h, arch := moveFixture(t)
	s0 := h.State()
	m := appendText(t, h, h.Inbox(), mail("m@example.com", "M"))
	s1 := h.State()
	for i := 0; i < 12; i++ {
		if _, err := h.SetFlags(h.Inbox(), m.UID, Flag(i%2)*FlagSeen, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.EmailChanges(s0, 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatalf("a forgotten state: %v", err)
	}
	if _, err := h.EmailChanges(s1, 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatalf("a forgotten state: %v", err)
	}
	if ch := mustObjChanges(t, h.EmailChanges, h.State(), 10); len(ch.Updated) != 0 {
		t.Fatalf("%+v", ch)
	}

	s2 := h.State()
	h.mu.Lock()
	h.broken[arch.ID] = errCorrupt
	delete(h.folders, arch.ID)
	h.mu.Unlock()
	if err := h.DeleteFolder(arch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EmailChanges(s2, 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatalf("after an unreadable folder went: %v", err)
	}
	if _, err := h.ThreadChanges(s2, 10); !errors.Is(err, ErrStateUnknown) {
		t.Fatalf("after an unreadable folder went: %v", err)
	}
}
