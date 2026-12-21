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

func testOutboundConfig(dir string) OutboundConfig {
	return OutboundConfig{Dir: dir, MaxBytes: 1 << 20, MaxFiles: 10, MailboxBytes: 256 << 10, MailboxFiles: 3, MaxAge: 24 * time.Hour}
}

func newTestOutbound(t *testing.T, change func(*OutboundConfig)) (*Outbound, *testFS, *bytes.Buffer) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "spool", "outbound")
	cfg := testOutboundConfig(dir)
	if change != nil {
		change(&cfg)
	}
	fsys := &testFS{root: dir}
	logs := &bytes.Buffer{}
	o, err := newOutbound(cfg, fsys, slog.New(slog.NewJSONHandler(logs, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if st := o.Status(); st.State != "ok" {
		t.Fatalf("the outbound spool is %s: %s", st.State, st.Error)
	}
	return o, fsys, logs
}

func reopenOutbound(t *testing.T, o *Outbound) *Outbound {
	t.Helper()
	r, err := newOutbound(o.cfg, osFS{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func outEntry(account string, trace string) OutboundEntry {
	local, _, _ := strings.Cut(account, "@")
	return OutboundEntry{TraceID: trace, Account: account, Tenant: "tnt_1", StoreTenant: "st-tenant", StoreMailbox: "st-" + local,
		From: account, To: []string{"someone@example.net", "other@example.org"}}
}

var outMsg = []byte("From: a@example.com\r\nTo: someone@example.net\r\nSubject: hi\r\n\r\nHello\r\n")

func TestOutboundPutWritesAWholeEntryThatTheReplayKeeps(t *testing.T) {
	o, fsys, _ := newTestOutbound(t, nil)
	fsys.reset(0, false)
	e, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.1"), outMsg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"create tmp/ID.eml", "write tmp/ID.eml", "sync tmp/ID.eml", "close tmp/ID.eml",
		"create tmp/ID.json", "write tmp/ID.json", "sync tmp/ID.json", "close tmp/ID.json",
		"rename tmp/ID.eml -> ID.eml", "syncdir .", "rename tmp/ID.json -> ID.json", "syncdir .",
	}
	if got := fsys.steps(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("steps\n got %v\nwant %v", got, want)
	}
	r := reopenOutbound(t, o)
	got := r.Entries()
	if len(got) != 1 || got[0].ID != e.ID || got[0].TraceID != e.TraceID || got[0].Size != int64(len(outMsg)) {
		t.Fatalf("replayed %+v", got)
	}
	msg, err := r.Read(e.ID)
	if err != nil || !bytes.Equal(msg, outMsg) {
		t.Fatalf("read %q, %v", msg, err)
	}
}

// A crash after every write step leaves either the whole entry or nothing at all once replayed.
func TestOutboundCrashAtEveryStepLeavesAWholeEntryOrNothing(t *testing.T) {
	for step := 1; step <= 12; step++ {
		o, fsys, _ := newTestOutbound(t, nil)
		fsys.reset(step, true)
		_, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.1"), outMsg)
		if err == nil {
			t.Fatalf("step %d: Put succeeded with a crash", step)
		}
		r := reopenOutbound(t, o)
		if st := r.Status(); st.Damaged != 0 {
			t.Fatalf("step %d: %+v", step, st)
		}
		switch list := r.Entries(); len(list) {
		case 0:
			if names := entriesOnDisk(t, o.cfg.Dir); len(names) != 1 || names[0] != "damaged" {
				t.Fatalf("step %d: left %v", step, names)
			}
		case 1:
			// the crash came after the envelope's rename: the entry is whole (the client never got 250, and
			// handing it over sends it once, under its trace id)
			if msg, err := r.Read(list[0].ID); err != nil || !bytes.Equal(msg, outMsg) {
				t.Fatalf("step %d: a partial entry: %v", step, err)
			}
		default:
			t.Fatalf("step %d: %d entries", step, len(list))
		}
	}
}

// A failure (not a crash) at any step cleans up after itself at once.
func TestOutboundFailedWriteRemovesWhatItWrote(t *testing.T) {
	for step := 1; step <= 12; step++ {
		o, fsys, _ := newTestOutbound(t, nil)
		fsys.reset(step, false)
		if _, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.1"), outMsg); err == nil {
			t.Fatalf("step %d: Put succeeded", step)
		}
		if names := entriesOnDisk(t, o.cfg.Dir); len(names) != 1 || names[0] != "damaged" {
			t.Fatalf("step %d: left %v", step, names)
		}
		if st := o.Status(); st.Files != 0 || st.Bytes != 0 {
			t.Fatalf("step %d: %+v", step, st)
		}
	}
}

func TestOutboundLimitsWriteNothing(t *testing.T) {
	o, fsys, _ := newTestOutbound(t, func(c *OutboundConfig) { c.MaxFiles, c.MailboxFiles = 4, 2 })
	for i := range 2 {
		if _, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA."+string(rune('1'+i))), outMsg); err != nil {
			t.Fatal(err)
		}
	}
	fsys.reset(0, false)
	if _, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.3"), outMsg); !errors.Is(err, ErrOutboundMailboxFull) {
		t.Fatalf("over the mailbox's share: %v", err)
	}
	if steps := fsys.steps(); len(steps) != 0 {
		t.Fatalf("wrote %v over a limit", steps)
	}
	// another mailbox still has room, up to the whole spool's cap
	for i := range 2 {
		if _, err := o.Put(outEntry("b@example.com", "tr_BBBBBBBBBBBBBBBBBBBBBBBBBB."+string(rune('1'+i))), outMsg); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := o.Put(outEntry("c@example.com", "tr_CCCCCCCCCCCCCCCCCCCCCCCCCC.1"), outMsg); !errors.Is(err, ErrOutboundFull) {
		t.Fatalf("over the cap: %v", err)
	}
	if st := o.Status(); st.Files != 4 || st.RefusedFull != 2 || !st.Alarm || st.UsedPercent != 100 {
		t.Fatalf("status %+v", st)
	}
	// bytes count as well as files
	big, _, _ := newTestOutbound(t, func(c *OutboundConfig) { c.MailboxBytes = int64(len(outMsg)) + 10 })
	if _, err := big.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.1"), outMsg); err != nil {
		t.Fatal(err)
	}
	if _, err := big.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.2"), outMsg); !errors.Is(err, ErrOutboundMailboxFull) {
		t.Fatalf("over the mailbox's bytes: %v", err)
	}
}

func TestOutboundDamagedEntriesGoAsideAndAreNeverListed(t *testing.T) {
	o, _, _ := newTestOutbound(t, nil)
	good, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.1"), outMsg)
	if err != nil {
		t.Fatal(err)
	}
	bad, err := o.Put(outEntry("a@example.com", "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA.2"), outMsg)
	if err != nil {
		t.Fatal(err)
	}
	torn, err := o.Put(outEntry("b@example.com", "tr_BBBBBBBBBBBBBBBBBBBBBBBBBB.1"), outMsg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.envPath(bad.ID), []byte(`{"version":1,"id":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(o.emlPath(torn.ID)); err != nil {
		t.Fatal(err)
	}
	r := reopenOutbound(t, o)
	got := r.Entries()
	if len(got) != 1 || got[0].ID != good.ID {
		t.Fatalf("listed %+v", got)
	}
	st := r.Status()
	if st.Damaged != 2 || !st.Alarm {
		t.Fatalf("status %+v", st)
	}
	for _, name := range []string{bad.ID + ".json", bad.ID + ".eml", torn.ID + ".json"} {
		if _, err := os.Stat(filepath.Join(o.cfg.Dir, "damaged", name)); err != nil {
			t.Fatalf("%s not in damaged/: %v", name, err)
		}
	}
	// a message changed on disk after the replay is found at reading, moved aside and never handed over
	if err := os.WriteFile(r.emlPath(good.ID), bytes.ToUpper(outMsg), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(good.ID); !errors.Is(err, ErrOutboundDamaged) {
		t.Fatalf("read a changed message: %v", err)
	}
	if n := len(r.Entries()); n != 0 || r.Status().Damaged != 3 {
		t.Fatalf("after the damaged read: %d entries, %+v", n, r.Status())
	}
	// the daemon never deletes from damaged/
	r2 := reopenOutbound(t, r)
	if st := r2.Status(); st.Damaged != 3 {
		t.Fatalf("after another replay %+v", st)
	}
}

func TestOutboundReplayDropsAMessageWithoutItsEnvelopeAndEmptiesTmp(t *testing.T) {
	o, _, _ := newTestOutbound(t, nil)
	id := newID()
	_ = os.WriteFile(o.emlPath(id), outMsg, 0o600)
	_ = os.WriteFile(o.tmpEmlPath(newID()), outMsg, 0o600)
	r := reopenOutbound(t, o)
	if n := len(r.Entries()); n != 0 || r.Status().Damaged != 0 {
		t.Fatalf("%d entries, %+v", n, r.Status())
	}
	if names := entriesOnDisk(t, o.cfg.Dir); len(names) != 1 {
		t.Fatalf("left %v", names)
	}
}

func TestOutboundUpdateRemoveOrderAndErasure(t *testing.T) {
	o, fsys, _ := newTestOutbound(t, nil)
	start := time.Now().UTC().Add(-time.Hour)
	var ids []string
	for i, acct := range []string{"a@example.com", "b@example.com", "a@example.com"} {
		e := outEntry(acct, "tr_AAAAAAAAAAAAAAAAAAAAAAAAAA."+string(rune('1'+i)))
		e.SpooledAt = start.Add(time.Duration(i) * time.Minute)
		got, err := o.Put(e, outMsg)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, got.ID)
	}
	list := o.Entries()
	if list[0].ID != ids[0] || list[1].ID != ids[1] || list[2].ID != ids[2] {
		t.Fatal("not in the order spooled")
	}
	e := list[0]
	e.Attempts, e.NextAt, e.LastError = 3, start.Add(2*time.Hour), "status 503\r\n"
	if err := o.Update(e); err != nil {
		t.Fatal(err)
	}
	r := reopenOutbound(t, o)
	if got := r.Entries()[0]; got.Attempts != 3 || !got.NextAt.Equal(e.NextAt) || got.LastError != "status 503" {
		t.Fatalf("updated %+v", got)
	}
	fsys.reset(0, false)
	if err := o.Remove(ids[1]); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fsys.steps(), "|"); got != "remove ID.json|remove ID.eml|syncdir ." {
		t.Fatalf("removal steps %s", got)
	}
	if n, err := o.RemoveStore("st-other", ""); err != nil || n != 0 {
		t.Fatalf("erased another tenant's: %d, %v", n, err)
	}
	n, err := o.RemoveStore("st-tenant", "st-a")
	if err != nil || n != 2 {
		t.Fatalf("erased %d, %v", n, err)
	}
	if st := o.Status(); st.Files != 0 || st.Bytes != 0 || st.Removed != 3 {
		t.Fatalf("status %+v", st)
	}
}

func TestOutboundConfigCeilings(t *testing.T) {
	if err := DefaultOutboundConfig(DefaultOutboundDir).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*OutboundConfig){
		func(c *OutboundConfig) { c.Dir = "relative" },
		func(c *OutboundConfig) { c.MaxBytes = OutboundCeilings.MaxBytes + 1 },
		func(c *OutboundConfig) { c.MailboxFiles = 0 },
		func(c *OutboundConfig) { c.MailboxBytes = c.MaxBytes + 1 },
		func(c *OutboundConfig) { c.MaxAge = 8 * 24 * time.Hour },
	} {
		c := DefaultOutboundConfig(DefaultOutboundDir)
		change(&c)
		if c.Validate() == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}
