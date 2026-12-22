// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package erasure

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The sweep of leftovers (#1573): an orphan older than a day is erased; a known mailbox is never touched; a young
// orphan waits; the control plane away erases nothing; a second round changes nothing; the log has counts only.

func sweepOf(st *store.Store, cp *control, log *slog.Logger, at time.Time) *Sweeper {
	e := New(st, cp, log)
	s := NewSweep(e, cp, log)
	s.now = func() time.Time { return at }
	return s
}

// addKnown opens n more mailboxes of boxA's tenant, all known to cp.
func addKnown(t *testing.T, st *store.Store, cp *control, n int) []store.Mailbox {
	t.Helper()
	var out []store.Mailbox
	for i := range n {
		mb := store.Mailbox{Tenant: boxA.Tenant, ID: fmt.Sprintf("99999999-9999-4999-8999-%012d", i)}
		if _, err := st.Open(mb); err != nil {
			t.Fatal(err)
		}
		cp.known[mb.Tenant+"/"+mb.ID] = true
		out = append(out, mb)
	}
	return out
}

// touch gives the mailbox's directory the date at.
func touch(t *testing.T, root string, mb store.Mailbox, at time.Time) {
	t.Helper()
	p, _ := store.Path(root, store.Loc{Kind: store.KindMailbox, Mailbox: mb})
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestTheSweepErasesOldOrphansOnly(t *testing.T) {
	st, root := newStore(t)
	young := store.Mailbox{Tenant: boxA.Tenant, ID: "77777777-7777-4777-8777-777777777777"}
	if _, err := st.Open(young); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(48 * time.Hour)
	touch(t, root, young, later.Add(-time.Hour))
	// the control plane knows tenant A and its mailbox B; not A's mailbox A, not the young one, not tenant C
	cp := &control{known: map[string]bool{boxA.Tenant: true, boxA.Tenant + "/" + boxB.ID: true}}
	addKnown(t, st, cp, 26) // 3 of 30 mailboxes are unknown: at the limit, not above it
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	s := sweepOf(st, cp, log, later)
	r := s.RunOnce(context.Background())
	// looked at: tenant A, boxA, boxB, young, the 26, tenant C (its mailbox goes with it)
	if r.Erased != 2 || r.StillKnown != 28 || r.Young != 1 || r.Failed != 0 || r.Stopped || r.Refused || r.LookedAt != 31 ||
		r.Stores != 30 || r.Unknown != 3 {
		t.Fatalf("%+v", r)
	}
	if l := left(t, root, boxA.ID); len(l) != 0 {
		t.Errorf("the orphan is left: %v", l)
	}
	if l := left(t, root, boxC.Tenant); len(l) != 0 {
		t.Errorf("the orphan tenant is left: %v", l)
	}
	for _, mb := range []store.Mailbox{boxB, young} {
		if _, err := st.Open(mb); err != nil {
			t.Errorf("%v: %v", mb, err)
		}
	}
	if !st.IsErased(boxA) {
		t.Error("no tombstone")
	}
	for _, id := range []string{boxA.ID, boxB.ID, boxC.Tenant, boxA.Tenant, "@"} {
		if strings.Contains(logs.String(), id) {
			t.Errorf("the log names %s: %s", id, logs.String())
		}
	}
	// a second round: nothing more
	before := len(left(t, root, boxA.Tenant))
	r = s.RunOnce(context.Background())
	if r.Erased != 0 || r.Young != 1 || r.StillKnown != 28 || len(left(t, root, boxA.Tenant)) != before {
		t.Errorf("second round %+v", r)
	}
}

func TestTheSweepNeverTakesAKnownMailboxWithItsTenant(t *testing.T) {
	st, root := newStore(t)
	orphan := store.Mailbox{Tenant: boxC.Tenant, ID: "88888888-8888-4888-8888-888888888888"}
	if _, err := st.Open(orphan); err != nil {
		t.Fatal(err)
	}
	// odd rows: the control plane knows mailbox C but not its tenant
	cp := &control{known: map[string]bool{boxA.Tenant: true, boxA.Tenant + "/" + boxA.ID: true,
		boxA.Tenant + "/" + boxB.ID: true, boxC.Tenant + "/" + boxC.ID: true}}
	s := sweepOf(st, cp, silent, time.Now().Add(48*time.Hour))
	r := s.RunOnce(context.Background())
	// tenant A, boxA, boxB, tenant C (kept by its known mailbox) and boxC are known; the other mailbox of C goes
	if r.Erased != 1 || r.StillKnown != 5 || r.Failed != 0 || r.Stopped || r.LookedAt != 6 {
		t.Fatalf("%+v", r)
	}
	if st.IsErased(boxC) {
		t.Error("the known mailbox is erased")
	}
	if _, err := st.Open(boxC); err != nil {
		t.Errorf("the known mailbox: %v", err)
	}
	if l := left(t, root, boxC.ID); len(l) == 0 {
		t.Error("the known mailbox's files are gone")
	}
	if l := left(t, root, orphan.ID); len(l) != 0 {
		t.Errorf("the orphan is left: %v", l)
	}
	if r := s.RunOnce(context.Background()); r.Erased != 0 || r.StillKnown != 5 {
		t.Errorf("second round %+v", r)
	}
	// the control plane away while the tenant's mailboxes are asked: nothing goes
	cp.away = true
	if r := s.RunOnce(context.Background()); !r.Stopped || r.Erased != 0 {
		t.Errorf("away %+v", r)
	}
	if _, err := st.Open(boxC); err != nil {
		t.Errorf("the known mailbox after the round: %v", err)
	}
}

func TestTheSweepStopsWhenTheControlPlaneIsAway(t *testing.T) {
	st, root := newStore(t)
	before := len(left(t, root, "-"))
	s := sweepOf(st, &control{away: true}, silent, time.Now().Add(48*time.Hour))
	if r := s.RunOnce(context.Background()); !r.Stopped || r.Erased != 0 {
		t.Errorf("%+v", r)
	}
	if len(left(t, root, "-")) != before {
		t.Error("files changed")
	}
	if r := NewSweep(New(st, nil, silent), nil, silent).RunOnce(context.Background()); !r.Stopped {
		t.Errorf("no control plane: %+v", r)
	}
}

func TestTheSweepLeavesAnOrphanOnHold(t *testing.T) {
	st, root := newStore(t)
	st.SetHolds(heldBoxes{boxC: true})
	cp := &control{known: map[string]bool{boxA.Tenant: true, boxA.Tenant + "/" + boxA.ID: true, boxA.Tenant + "/" + boxB.ID: true}}
	r := sweepOf(st, cp, silent, time.Now().Add(48*time.Hour)).RunOnce(context.Background())
	if r.Erased != 0 || r.Held != 2 { // tenant C, and its mailbox
		t.Errorf("%+v", r)
	}
	if l := left(t, root, boxC.ID); len(l) == 0 {
		t.Error("a mailbox on hold was erased")
	}
}

// The limit (#1772): a control plane that knows too little of the store is not believed, and nothing is erased.

func TestTheSweepErasesNothingWhenTheDatabaseIsEmpty(t *testing.T) {
	st, root := newStore(t)
	before := len(left(t, root, "-"))
	cp := &control{known: map[string]bool{}}
	var logs bytes.Buffer
	s := sweepOf(st, cp, slog.New(slog.NewTextHandler(&logs, nil)), time.Now().Add(48*time.Hour))
	if a := s.Status(); a.Alarm != "" || a.AskedAt != nil {
		t.Errorf("before the first round %+v", a)
	}
	r := s.RunOnce(context.Background())
	if !r.Refused || r.Erased != 0 || r.Stores != 3 || r.Unknown != 3 {
		t.Fatalf("%+v", r)
	}
	if len(left(t, root, "-")) != before || st.IsErased(boxA) {
		t.Error("files changed")
	}
	if a := s.Status(); a.Alarm != AlarmTooMuchUnknown || a.AskedAt == nil || a.Stores != 3 || a.Unknown != 3 {
		t.Errorf("status %+v", a)
	}
	if l := logs.String(); !strings.Contains(l, "level=ERROR") || strings.Contains(l, boxA.ID) || strings.Contains(l, boxA.Tenant) {
		t.Errorf("the log: %s", l)
	}
	// a round without answers keeps the alarm; the right database clears it
	cp.away = true
	if r := s.RunOnce(context.Background()); !r.Stopped || s.Status().Alarm != AlarmTooMuchUnknown {
		t.Errorf("away %+v %+v", r, s.Status())
	}
	cp.away = false
	cp.known = map[string]bool{boxA.Tenant: true, boxA.Tenant + "/" + boxA.ID: true, boxA.Tenant + "/" + boxB.ID: true,
		boxC.Tenant: true, boxC.Tenant + "/" + boxC.ID: true}
	if r := s.RunOnce(context.Background()); r.Refused || r.Erased != 0 || r.StillKnown != 5 || s.Status().Alarm != "" {
		t.Errorf("the right database %+v %+v", r, s.Status())
	}
}

// One mailbox is within the count, but it stays when nothing at all is known.
func TestTheSweepErasesNothingWhenNothingIsKnown(t *testing.T) {
	st, err := store.New(t.TempDir(), silent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Open(boxC); err != nil {
		t.Fatal(err)
	}
	r := sweepOf(st, &control{known: map[string]bool{}}, silent, time.Now().Add(48*time.Hour)).RunOnce(context.Background())
	if !r.Refused || r.Erased != 0 || r.Unknown != 1 || st.IsErased(boxC) {
		t.Errorf("%+v", r)
	}
}

func TestTheSweepErasesNothingWhenTheDatabaseIsAnOlderDump(t *testing.T) {
	st, root := newStore(t)
	// the dump is from before tenant C and the last two of A's mailboxes: 3 of 13 are unknown
	cp := &control{known: map[string]bool{boxA.Tenant: true, boxA.Tenant + "/" + boxA.ID: true, boxA.Tenant + "/" + boxB.ID: true}}
	for _, mb := range addKnown(t, st, cp, 10)[8:] {
		delete(cp.known, mb.Tenant+"/"+mb.ID)
	}
	before := len(left(t, root, "-"))
	s := sweepOf(st, cp, silent, time.Now().Add(48*time.Hour))
	r := s.RunOnce(context.Background())
	if !r.Refused || r.Erased != 0 || r.Stores != 13 || r.Unknown != 3 || s.Status().Alarm != AlarmTooMuchUnknown {
		t.Errorf("%+v %+v", r, s.Status())
	}
	if len(left(t, root, "-")) != before {
		t.Error("files changed")
	}
}

func TestTheSweepErasesASingleDeletedMailbox(t *testing.T) {
	st, root := newStore(t)
	cp := &control{known: map[string]bool{boxA.Tenant: true, boxA.Tenant + "/" + boxB.ID: true, boxC.Tenant: true, boxC.Tenant + "/" + boxC.ID: true}}
	s := sweepOf(st, cp, silent, time.Now().Add(48*time.Hour))
	r := s.RunOnce(context.Background())
	if r.Refused || r.Erased != 1 || r.StillKnown != 4 || r.Unknown != 1 || s.Status().Alarm != "" {
		t.Errorf("%+v %+v", r, s.Status())
	}
	if l := left(t, root, boxA.ID); len(l) != 0 {
		t.Errorf("the deleted mailbox is left: %v", l)
	}
}

func TestTheLimitOfTheSweep(t *testing.T) {
	for _, c := range []struct {
		stores, unknown int
		anyKnown, want  bool
	}{
		{0, 0, false, false}, {1, 1, false, true}, {1, 1, true, false}, {2, 2, true, false}, {3, 3, true, true},
		{29, 3, true, true}, {30, 3, true, false}, {1000, 100, true, false}, {1000, 101, true, true},
	} {
		if got := tooMuchUnknown(c.stores, c.unknown, c.anyKnown); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}
