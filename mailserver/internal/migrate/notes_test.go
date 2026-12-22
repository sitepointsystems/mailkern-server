// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// noteSource is a mailbox with notes, two a page.
type noteSource struct {
	*fakeSource
	list []SourceNote
	fail bool
	loop bool // the last page names the first again
}

func newNoteSource() *noteSource {
	s := &noteSource{fakeSource: newFake()}
	s.folder("AAMk-inbox", "", "Inbox", KindInbox)
	s.add("AAMk-inbox", Message{ID: "in-1"})
	for _, id := range []string{"n-1", "n-2", "n-3"} {
		s.set(id, "v1", "text of "+id)
	}
	return s
}

func (s *noteSource) set(id, version, text string) {
	n := SourceNote{ID: id, Version: version, Title: id, HTML: "<div>" + text + "</div>", Created: t0, Updated: t0.Add(time.Hour)}
	if i := slices.IndexFunc(s.list, func(o SourceNote) bool { return o.ID == id }); i >= 0 {
		s.list[i] = n
		return
	}
	s.list = append(s.list, n)
}

func (s *noteSource) Notes(_ context.Context, cursor string) (NotePage, error) {
	if s.fail {
		return NotePage{}, errors.New("the source cannot be reached")
	}
	at, _ := strconv.Atoi(cursor)
	end := min(at+2, len(s.list))
	page := NotePage{Notes: slices.Clone(s.list[at:end])}
	if end < len(s.list) {
		page.Next = strconv.Itoa(end)
	} else if s.loop {
		page.Next = "2"
	}
	return page, nil
}

func noteJob(src Source) Job {
	j := job(src)
	j.Notes, j.CatchUp, j.Account = true, true, "person@source.example"
	return j
}

func runNotes(t *testing.T, e *Engine, src Source) *NoteCounts {
	t.Helper()
	p, err := e.Run(ctx, noteJob(src))
	if err != nil || p.State != StateFinished || p.Notes == nil {
		t.Fatalf("%+v %v", p, err)
	}
	return p.Notes
}

// bodies are the messages of a folder, whole.
func noteBodies(t *testing.T, st *store.Store, folder string) []string {
	t.Helper()
	h, _ := st.Open(mb)
	var out []string
	for _, m := range messages(t, st, folder) {
		rc, err := h.OpenMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		out = append(out, string(b))
	}
	return out
}

func TestNotesAreWrittenOnce(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	src := newNoteSource()
	if c := runNotes(t, e, src); c.Imported != 3 || c.LeftOut != 0 {
		t.Fatalf("%+v", c)
	}
	if rep.reports[0].Notes == nil {
		t.Error("the first report has no note counts")
	}
	first := noteBodies(t, st, "Notes")
	if len(first) != 3 || !strings.Contains(first[0], "From: person@source.example\r\n") || strings.Contains(first[0], "n-1@") {
		t.Fatalf("%q", first)
	}
	if m := messages(t, st, "Notes")[0]; m.Flags != store.FlagSeen || !m.InternalDate.Equal(t0.Add(time.Hour)) {
		t.Errorf("%+v", m)
	}
	// a new engine, as after a restart; and a new version that says the same
	src.set("n-1", "v2", "text of n-1")
	e, _ = newEngine(t, st)
	if c := runNotes(t, e, src); c.Imported != 3 || !slices.Equal(noteBodies(t, st, "Notes"), first) {
		t.Fatalf("%+v", c)
	}
}

// A changed note replaces its message where a person put it, with its flags and keywords, also after a phone wrote a
// version of its own; one the source did not change keeps what a person did here.
func TestNoteChanged(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newNoteSource()
	runNotes(t, e, src)
	h, _ := st.Open(mb)
	work, err := h.CreateFolder("Notes/Work")
	if err != nil {
		t.Fatal(err)
	}
	notes, _ := h.FolderByName("Notes")
	all := messages(t, st, "Notes")
	moved, err := h.Move(notes.ID, all[0].UID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.SetFlags(work.ID, moved.UID, store.FlagSeen|store.FlagFlagged, []string{"mine"}); err != nil {
		t.Fatal(err)
	}
	key := func(id string) string { return blobID(mb, origin, "note\x00"+id) }
	phone := func(id, text string) {
		msg, err := applenote.Build(applenote.Note{UID: noteUID(key(id)), Title: id, HTML: text, Created: t0, Updated: t0.Add(48 * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(notes.ID, strings.NewReader(string(msg)), t0.Add(48*time.Hour), store.FlagSeen, nil); err != nil {
			t.Fatal(err)
		}
	}
	phone("n-2", "from the phone") // the old version is still there too, as between the phone's two steps
	if _, err := h.Expunge(notes.ID, []uint32{all[2].UID}); err != nil {
		t.Fatal(err)
	}

	runNotes(t, e, src) // nothing changed at the source: nothing is written over, and what was removed stays removed
	if n := len(messages(t, st, "Notes")); n != 2 {
		t.Fatalf("%d messages", n)
	}

	src.set("n-1", "v2", "changed one")
	src.set("n-2", "v2", "changed two")
	if c := runNotes(t, e, src); c.Imported != 3 {
		t.Fatalf("%+v", c)
	}
	if b := noteBodies(t, st, "Notes/Work"); len(b) != 1 || !strings.Contains(b[0], "changed one") {
		t.Errorf("%q", b)
	}
	if m := messages(t, st, "Notes/Work")[0]; m.Flags&store.FlagFlagged == 0 || !slices.Contains(m.Keywords, "mine") {
		t.Errorf("%+v", m)
	}
	if b := noteBodies(t, st, "Notes"); len(b) != 1 || !strings.Contains(b[0], "changed two") {
		t.Errorf("%q", b)
	}
}

// A crash after a message and before its line in the ledger leaves one message, not two, on the next run; so does one
// before the older version went.
func TestNotesAfterACrash(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newNoteSource()
	runNotes(t, e, src)
	key := noteLedgerKey(mb, origin)
	before, err := st.ReadImportLog(mb, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceImportLog(mb, key, nil); err != nil {
		t.Fatal(err)
	}
	if c := runNotes(t, e, src); c.Imported != 3 || len(messages(t, st, "Notes")) != 3 {
		t.Fatalf("%+v, %d messages", c, len(messages(t, st, "Notes")))
	}
	src.set("n-1", "v2", "changed")
	runNotes(t, e, src)
	if err := st.ReplaceImportLog(mb, key, before); err != nil { // the change is written, the ledger is from before it
		t.Fatal(err)
	}
	if c := runNotes(t, e, src); c.Imported != 3 || len(messages(t, st, "Notes")) != 3 {
		t.Fatalf("%+v, %d messages", c, len(messages(t, st, "Notes")))
	}
}

func TestNotesLeftOut(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newNoteSource()
	src.list[0].Reason = "malformed"
	src.list[1].HTML = strings.Repeat("x", applenote.MaxHTML+1)
	src.list[2].Title = "two\nlines"
	src.list[2].Lost = map[string]int{"attachments": 1}
	c := runNotes(t, e, src)
	if c.Imported != 0 || !maps.Equal(c.Reasons, map[string]int64{"malformed": 1, NoteTooLarge: 1, NoteInvalid: 1}) || len(c.Lost) != 0 {
		t.Fatalf("%+v", c)
	}
	src.set("n-1", "v2", "reads now")
	if c = runNotes(t, e, src); c.Imported != 1 || c.LeftOut != 2 {
		t.Fatalf("%+v", c)
	}
}

func TestNotesStopAndGoOn(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newNoteSource()
	src.fail = true
	if _, err := e.Run(ctx, noteJob(src)); err == nil {
		t.Fatal("a source that cannot be read")
	}
	src.fail, src.loop = false, true
	if p, err := e.Run(ctx, noteJob(src)); !errors.Is(err, ErrIncomplete) || p.Notes.Imported != 3 {
		t.Fatalf("a listing in a circle: %+v %v", p.Notes, err)
	}
	if _, err := e.Run(ctx, noteJob(newFake())); !errors.Is(err, ErrIncomplete) {
		t.Fatalf("a source without notes: %v", err)
	}

	// a full mailbox pauses the import, as for the mail
	st = newStore(t)
	st.SetQuotas(&quotas{q: store.Quota{Messages: 2}})
	e, _ = newEngine(t, st)
	src.loop = false
	p, err := e.Run(ctx, noteJob(src))
	if err != nil || p.State != StatePaused || p.Reason != ReasonQuotaFull || p.Notes.Imported != 1 {
		t.Fatalf("%+v %+v %v", p, p.Notes, err)
	}
	st.SetQuotas(&quotas{})
	if c := runNotes(t, e, src); c.Imported != 3 {
		t.Fatalf("%+v", c)
	}

	if err := st.AppendImportLog(mb, noteLedgerKey(mb, origin), []byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if p, _ := e.Run(ctx, noteJob(src)); p.State != StateFailed || p.Reason != ReasonLedgerDamaged {
		t.Fatalf("%+v", p)
	}
}

// Only the mailbox's own top folder called Notes is left out of the mail, and only while the notes are brought.
func TestNotesFolderLeftOut(t *testing.T) {
	folders := []Folder{{ID: "a", Name: "Notes"}, {ID: "b", ParentID: "a", Name: "Old"}, {ID: "c", Name: "Inbox", Kind: KindInbox},
		{ID: "d", ParentID: "c", Name: "Notes"}, {ID: "e", Name: "Notes", Part: "archive"}, {ID: "f", Name: "Notes from Kim"}}
	mapped, err := MapFolders(folders)
	if err != nil {
		t.Fatal(err)
	}
	rest, n := skipNotesFolder(mapped)
	var ids []string
	for _, m := range rest {
		ids = append(ids, m.Folder.ID)
	}
	slices.Sort(ids)
	if n != 1 || !slices.Equal(ids, []string{"b", "c", "d", "e", "f"}) {
		t.Fatalf("%d %v", n, ids)
	}

	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newNoteSource()
	src.folder("AAMk-notes", "", "Notes", KindOther)
	src.add("AAMk-notes", Message{ID: "hidden"})
	if c := runNotes(t, e, src); !maps.Equal(c.Skipped, map[string]int64{"notes": 1}) || len(messages(t, st, "Notes")) != 3 {
		t.Fatalf("%+v", c)
	}
}

func TestRunnerBringsNotes(t *testing.T) {
	st := newStore(t)
	e, rep := newEngine(t, st)
	src := newNoteSource()
	queued := Queued{ID: "mim_TEST", Source: "microsoft_365", Mailbox: mb, Account: "person@source.example", Notes: true}
	r, err := NewRunner(e, &fakeQueue{queued: []Queued{queued}}, func(context.Context, Queued) (Source, error) { return src, nil }, quiet())
	if err != nil {
		t.Fatal(err)
	}
	r.Tick(ctx)
	r.Wait()
	if p := rep.last(); p.State != StateFinished || p.Notes == nil || p.Notes.Imported != 3 {
		t.Fatalf("%+v %+v", p, p.Notes)
	}
	if p := e.counted(mb, Origin(queued), queued); p.Notes == nil || p.Notes.Imported != 3 || p.Calendar != nil {
		t.Fatalf("%+v", p)
	}
}
