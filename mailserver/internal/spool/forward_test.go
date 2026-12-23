// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// RemoveStore has the form erasure.SetWaiting takes, as the outbound spool's has.
var _ func(tenant, mailbox string) (int, error) = (*Forward)(nil).RemoveStore

var (
	fwdFields = []byte("X-Original-To: help@example.com\r\nDelivered-To: support@example.com\r\n")
	fwdMsg    = []byte("From: Someone <someone@example.net>\r\nSubject: secret-subject\r\n\r\nsecret-body\r\n")
)

func newTestForward(t *testing.T, change func(*ForwardConfig)) (*Forward, *testFS, *bytes.Buffer) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "spool", "forward")
	cfg := ForwardConfig{Dir: dir, MaxBytes: 1 << 20, MaxFiles: 10}
	if change != nil {
		change(&cfg)
	}
	fsys, logs := &testFS{root: dir}, &bytes.Buffer{}
	f, err := newForward(cfg, fsys, slog.New(slog.NewJSONHandler(logs, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if st := f.Status(); st.State != "ok" {
		t.Fatalf("the forward spool is %s: %s", st.State, st.Error)
	}
	return f, fsys, logs
}

// reopenForward replays the directory with the plain file system, as a restarted daemon would.
func reopenForward(t *testing.T, f *Forward) *Forward {
	t.Helper()
	r, err := newForward(f.cfg, osFS{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if st := r.Status(); st.State != "ok" {
		t.Fatalf("the replayed spool is %s: %s", st.State, st.Error)
	}
	return r
}

func fwdEntry(ref string) ForwardEntry {
	return ForwardEntry{Ref: ref, TraceID: "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.1", Tenant: "tnt_1", Mailbox: "support@example.com",
		StoreTenant: "st-tenant", StoreMailbox: "st-support", Domain: "in.example.net", From: "someone@example.net"}
}

func mustPut(t *testing.T, f *Forward, e ForwardEntry) ForwardEntry {
	t.Helper()
	if made, err := f.Put(e, fwdFields, fwdMsg); err != nil || !made {
		t.Fatalf("Put: %v, %v", made, err)
	}
	for _, got := range f.Entries() {
		if got.Ref == e.Ref {
			return got
		}
	}
	t.Fatal("the entry is not listed")
	return ForwardEntry{}
}

// entryFiles lists the entries' files on disk.
func entryFiles(t *testing.T, f *Forward) string {
	t.Helper()
	var names []string
	for _, n := range entriesOnDisk(t, f.cfg.Dir) {
		if n != "damaged" && n != "done" {
			names = append(names, n)
		}
	}
	return strings.Join(names, " ")
}

func TestForwardKeepsTheFieldsAndTheMessageByteForByte(t *testing.T) {
	f, _, _ := newTestForward(t, nil)
	e := mustPut(t, f, fwdEntry("ref-1"))
	null := fwdEntry("ref-2")
	null.From = ""
	mustPut(t, f, null)
	r := reopenForward(t, f)
	msg, err := r.Read(e.ID)
	if err != nil || !bytes.Equal(msg, append(bytes.Clone(fwdFields), fwdMsg...)) {
		t.Fatalf("read %q, %v", msg, err)
	}
	list := r.Entries()
	if len(list) != 2 || list[0].ID != e.ID || list[1].From != "" || r.Status().Bytes != 2*e.Size {
		t.Fatalf("replayed %+v", list)
	}
	e.Domain, e.Attempts, e.NextAt, e.Last = "other.example.net", 2, time.Now().Add(time.Hour), ForwardTry{Reason: "deferred", Host: "mx.example.net", Code: 451}
	if err := r.Update(e); err != nil {
		t.Fatal(err)
	}
	if got, _ := reopenForward(t, r).Get(e.ID); got.Domain != e.Domain || got.Attempts != 2 || got.Last != e.Last || !got.NextAt.Equal(e.NextAt) {
		t.Fatalf("updated %+v", got)
	}
}

// A crash at every step of writing leaves the whole forward or nothing, and the same delivery repeated ends with one.
func TestForwardCrashAtEveryStepOfWriting(t *testing.T) {
	const steps = 13 // the message is written in two parts
	for step := 1; step <= steps+1; step++ {
		f, fsys, _ := newTestForward(t, nil)
		fsys.reset(step, true)
		made, err := f.Put(fwdEntry("ref-1"), fwdFields, fwdMsg)
		if step > steps {
			if err != nil || !made {
				t.Fatalf("a Put has more than %d steps: %v", steps, fsys.steps())
			}
			break
		}
		if err == nil {
			t.Fatalf("step %d: Put succeeded with a crash", step)
		}
		r := reopenForward(t, f)
		if st := r.Status(); st.Damaged != 0 {
			t.Fatalf("step %d: %+v", step, st)
		}
		if len(r.Entries()) == 0 && entryFiles(t, r) != "" {
			t.Fatalf("step %d: left %s", step, entryFiles(t, r))
		}
		if _, err := r.Put(fwdEntry("ref-1"), fwdFields, fwdMsg); err != nil {
			t.Fatalf("step %d: the repeat: %v", step, err)
		}
		list := r.Entries()
		if len(list) != 1 {
			t.Fatalf("step %d: %d forwards after the repeat", step, len(list))
		}
		if msg, err := r.Read(list[0].ID); err != nil || int64(len(msg)) != list[0].Size {
			t.Fatalf("step %d: a partial forward: %v", step, err)
		}
	}
}

// A failure (not a crash) at any step of writing cleans up, and the reference is free again.
func TestForwardFailedWriteLeavesNothing(t *testing.T) {
	for step := 1; step <= 13; step++ {
		f, fsys, _ := newTestForward(t, nil)
		fsys.reset(step, false)
		if _, err := f.Put(fwdEntry("ref-1"), fwdFields, fwdMsg); err == nil {
			t.Fatalf("step %d: Put succeeded", step)
		}
		if left := entryFiles(t, f); left != "" || f.Status().Files != 0 || f.Status().Bytes != 0 {
			t.Fatalf("step %d: left %q, %+v", step, left, f.Status())
		}
		mustPut(t, f, fwdEntry("ref-1"))
	}
}

// A crash at every step of removing leaves the whole forward or none, and once its mark is there a repeated delivery
// never queues it again.
func TestForwardCrashAtEveryStepOfRemoving(t *testing.T) {
	const steps = 7
	for step := 1; step <= steps+1; step++ {
		f, fsys, _ := newTestForward(t, nil)
		e := mustPut(t, f, fwdEntry("ref-1"))
		fsys.reset(step, true)
		err := f.Remove(e.ID)
		if step > steps {
			if err != nil {
				t.Fatalf("a Remove has more than %d steps: %v", steps, fsys.steps())
			}
		} else if err == nil {
			t.Fatalf("step %d: Remove succeeded with a crash", step)
		}
		r := reopenForward(t, f)
		if st := r.Status(); st.Damaged != 0 {
			t.Fatalf("step %d: %+v", step, st)
		}
		if _, waits := r.Get(e.ID); waits {
			if step > 1 { // from the mark's creation on, the forward is done
				t.Fatalf("step %d: a removed forward came back", step)
			}
			if _, err := r.Read(e.ID); err != nil {
				t.Fatalf("step %d: a partial forward: %v", step, err)
			}
			continue
		}
		if left := entryFiles(t, r); left != "" {
			t.Fatalf("step %d: left %s", step, left)
		}
		if made, err := r.Put(fwdEntry("ref-1"), fwdFields, fwdMsg); made || err != nil {
			t.Fatalf("step %d: queued a second time: %v, %v", step, made, err)
		}
	}
}

func TestForwardQueuesAReferenceOnce(t *testing.T) {
	f, _, _ := newTestForward(t, nil)
	e := mustPut(t, f, fwdEntry("ref-1"))
	for _, when := range []string{"waiting", "done"} {
		if made, err := f.Put(fwdEntry("ref-1"), fwdFields, fwdMsg); made || err != nil {
			t.Fatalf("%s: %v, %v", when, made, err)
		}
		if when == "waiting" {
			if err := f.Remove(e.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := len(f.Entries()); n != 0 {
		t.Fatalf("%d entries", n)
	}
	// the mark goes after its time
	now := time.Now().Add(forwardDoneKept + 2*time.Hour)
	f.now = func() time.Time { return now }
	old := mustPut(t, f, fwdEntry("ref-2"))
	if err := f.Remove(old.ID); err != nil {
		t.Fatal(err)
	}
	if marks, err := os.ReadDir(f.doneDir()); err != nil || len(marks) != 1 {
		t.Fatalf("%d marks, %v", len(marks), err)
	}
}

func TestForwardLimits(t *testing.T) {
	f, fsys, _ := newTestForward(t, func(c *ForwardConfig) { c.MaxFiles = 2 })
	mustPut(t, f, fwdEntry("ref-1"))
	mustPut(t, f, fwdEntry("ref-2"))
	fsys.reset(0, false)
	if _, err := f.Put(fwdEntry("ref-3"), fwdFields, fwdMsg); !errors.Is(err, ErrForwardFull) || len(fsys.steps()) != 0 {
		t.Fatalf("over the files: %v, %v", err, fsys.steps())
	}
	if st := f.Status(); !st.Alarm || st.RefusedFull != 1 || st.UsedPercent != 100 {
		t.Fatalf("status %+v", st)
	}
	small, _, _ := newTestForward(t, func(c *ForwardConfig) { c.MaxBytes = int64(len(fwdFields) + len(fwdMsg)) })
	mustPut(t, small, fwdEntry("ref-1"))
	if _, err := small.Put(fwdEntry("ref-2"), nil, []byte("x")); !errors.Is(err, ErrForwardFull) {
		t.Fatalf("over the bytes: %v", err)
	}
	// 25 MiB and the fields fit, a byte more does not
	big, _, _ := newTestForward(t, func(c *ForwardConfig) { c.MaxBytes = 1 << 30 })
	msg := make([]byte, MaxForwardMessage+1)
	if _, err := big.Put(fwdEntry("ref-1"), fwdFields, msg); !errors.Is(err, ErrForwardTooLarge) {
		t.Fatalf("over the message size: %v", err)
	}
	if made, err := big.Put(fwdEntry("ref-1"), make([]byte, MaxForwardFields), msg[1:]); err != nil || !made {
		t.Fatalf("the largest message: %v, %v", made, err)
	}
	if DefaultForwardConfig(DefaultForwardDir).MaxBytes != 1<<30 || DefaultForwardConfig("relative").Validate() == nil {
		t.Fatal("the defaults")
	}
}

func TestForwardErasureRemovesTheMailboxsForwards(t *testing.T) {
	f, _, _ := newTestForward(t, nil)
	for i, box := range []string{"st-a", "st-b", "st-a"} {
		e := fwdEntry("ref-" + string(rune('1'+i)))
		e.StoreMailbox = box
		mustPut(t, f, e)
	}
	if n, err := f.RemoveStore("st-other", ""); n != 0 || err != nil {
		t.Fatalf("another tenant's: %d, %v", n, err)
	}
	if n, err := f.RemoveStore("st-tenant", "st-a"); n != 2 || err != nil {
		t.Fatalf("the mailbox's: %d, %v", n, err)
	}
	if n, err := f.RemoveStore("st-tenant", ""); n != 1 || err != nil {
		t.Fatalf("the tenant's: %d, %v", n, err)
	}
	if left := entryFiles(t, f); left != "" || f.Status().Bytes != 0 {
		t.Fatalf("left %s", left)
	}
}

func TestForwardDamagedEntriesGoAside(t *testing.T) {
	f, _, logs := newTestForward(t, nil)
	torn, changed, gone := mustPut(t, f, fwdEntry("ref-1")), mustPut(t, f, fwdEntry("ref-2")), mustPut(t, f, fwdEntry("ref-3"))
	if err := errors.Join(os.WriteFile(f.envPath(torn.ID), []byte(`{"version":1,"from":"someone@example.net`), 0o600), os.Remove(f.emlPath(gone.ID))); err != nil {
		t.Fatal(err)
	}
	r := reopenForward(t, f)
	if st := r.Status(); st.Files != 1 || st.Damaged != 2 || !st.Alarm {
		t.Fatalf("status %+v", st)
	}
	if err := os.WriteFile(f.emlPath(changed.ID), bytes.ToUpper(append(bytes.Clone(fwdFields), fwdMsg...)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Read(changed.ID); !errors.Is(err, ErrForwardDamaged) {
		t.Fatalf("read a changed message: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.damagedDir(), changed.ID+".eml")); err != nil {
		t.Fatal(err)
	}
	if s := logs.String(); strings.Contains(s, "@") || strings.Contains(s, "secret") {
		t.Fatalf("the log holds an address or the message: %s", s)
	}
}

func TestForwardRefusesABadEnvelope(t *testing.T) {
	f, _, _ := newTestForward(t, nil)
	for name, change := range map[string]func(*ForwardEntry){
		"no reference":           func(e *ForwardEntry) { e.Ref = "" },
		"a line end in From":     func(e *ForwardEntry) { e.From = "a@example.net\r\nRCPT" },
		"a bracket in From":      func(e *ForwardEntry) { e.From = "a@example.net>" },
		"an address as a domain": func(e *ForwardEntry) { e.Domain = "a@example.net" },
		"no store id":            func(e *ForwardEntry) { e.StoreMailbox = "" },
	} {
		e := fwdEntry("ref-1")
		change(&e)
		if made, err := f.Put(e, fwdFields, fwdMsg); err == nil || made {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "@") {
			t.Errorf("%s: the error holds an address: %v", name, err)
		}
	}
}
