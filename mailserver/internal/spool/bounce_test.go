// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// spooledID puts one message and returns its spool id.
func spooledID(t *testing.T, s *Spool) string {
	t.Helper()
	env := testEnvelope()
	if err := put(s, env, []byte(sample)); err != nil {
		t.Fatal(err)
	}
	e, _ := readEntry(t, s.cfg.Dir, env.TraceID)
	return e.ID
}

func testBounce() Bounce {
	return Bounce{TraceID: traceid.Message(traceid.New(), 1), Expired: []Expired{{Index: 1, Reason: BounceMailboxFull}}, DecidedAt: time.Now()}
}

func TestABounceRecordIsWrittenReadKeptByTheReplayAndRemovedWithItsEntry(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	id := spooledID(t, s)
	if _, ok, err := s.ReadBounce(id); err != nil || ok {
		t.Fatalf("a new entry has a bounce record: %v %v", ok, err)
	}
	b := testBounce()
	if err := s.WriteBounce(id, b); err != nil {
		t.Fatal(err)
	}
	r := reopen(t, s)
	got, ok, err := r.ReadBounce(id)
	if err != nil || !ok || got.TraceID != b.TraceID || !got.Has(1) || got.Has(0) {
		t.Fatalf("after the replay: %+v %v %v", got, ok, err)
	}
	if err := r.Remove(id); err != nil {
		t.Fatal(err)
	}
	if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 0 {
		t.Fatalf("after Remove: %v", names)
	}
}

func TestACrashBeforeTheBounceRecordsRenameLeavesTheEntryAsItWas(t *testing.T) {
	s, fsys, _ := newTestSpool(t, nil)
	id := spooledID(t, s)
	fsys.failOn, fsys.crash = "rename", true
	if err := s.WriteBounce(id, testBounce()); err == nil {
		t.Fatal("the write succeeded across the crash")
	}
	r := reopen(t, s)
	if _, ok, err := r.ReadBounce(id); err != nil || ok {
		t.Fatalf("a half-written record survived: %v %v", ok, err)
	}
	if st := r.Status(); st.Files != 1 {
		t.Fatalf("the entry is gone: %+v", st)
	}
	if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 2 {
		t.Fatalf("on disk: %v", names)
	}
}

func TestABounceRecordNamingARecipientTheEntryHasNotIsRefused(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	id := spooledID(t, s)
	for name, b := range map[string]Bounce{
		"outside":   {TraceID: testBounce().TraceID, Expired: []Expired{{Index: 2, Reason: BounceMailboxFull}}},
		"negative":  {TraceID: testBounce().TraceID, Expired: []Expired{{Index: -1, Reason: BounceMailboxFull}}},
		"twice":     {TraceID: testBounce().TraceID, Expired: []Expired{{Index: 0, Reason: BounceMailboxFull}, {Index: 0, Reason: BounceUnknownRecipient}}},
		"reason":    {TraceID: testBounce().TraceID, Expired: []Expired{{Index: 0, Reason: "other"}}},
		"no trace":  {Expired: []Expired{{Index: 0, Reason: BounceMailboxFull}}},
		"no anyone": {TraceID: testBounce().TraceID},
	} {
		if err := s.WriteBounce(id, b); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	// one placed by hand is removed at the replay, and the entry stays
	bad := `{"trace_id":"` + testBounce().TraceID + `","expired":[{"index":7,"reason":"mailbox_full"}]}`
	if err := os.WriteFile(filepath.Join(s.cfg.Dir, id+".bounce"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	r := reopen(t, s)
	if _, ok, _ := r.ReadBounce(id); ok {
		t.Fatal("the replay kept a record naming recipient 7 of 2")
	}
	if r.Status().Files != 1 {
		t.Fatal("the entry went with its bad record")
	}
}

func TestAnOrphanBounceRecordIsRemovedAtTheReplay(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	orphan := newID()
	if err := os.WriteFile(filepath.Join(s.cfg.Dir, orphan+".bounce"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := reopen(t, s)
	if names := entriesOnDisk(t, s.cfg.Dir); len(names) != 0 {
		t.Fatalf("after the replay: %v", names)
	}
	if r.Status().Replay.Dropped != 1 {
		t.Fatalf("replay %+v", r.Status().Replay)
	}
	if _, _, err := r.ReadBounce(orphan); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("an orphan's record reads as %v", err)
	}
}

func TestTheGraceMarkerIsWrittenOnceAndNotMovedByASecondStart(t *testing.T) {
	s, _, _ := newTestSpool(t, nil)
	first := s.BounceSince()
	if first.IsZero() {
		t.Fatal("no marker after the first start")
	}
	if _, err := os.Stat(filepath.Join(s.cfg.Dir, sinceName)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	r := reopen(t, s)
	if !r.BounceSince().Equal(first) {
		t.Fatalf("the marker moved from %v to %v", first, r.BounceSince())
	}
	if r.Status().Replay.Unknown != 0 {
		t.Fatalf("the marker counts as unknown: %+v", r.Status().Replay)
	}
}
