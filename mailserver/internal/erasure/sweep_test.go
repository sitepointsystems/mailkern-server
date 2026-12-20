// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package erasure

import (
	"bytes"
	"context"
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
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	s := sweepOf(st, cp, log, later)
	r := s.RunOnce(context.Background())
	// looked at: tenant A, boxA, boxB, young, tenant C (its mailbox goes with it)
	if r.Erased != 2 || r.StillKnown != 2 || r.Young != 1 || r.Failed != 0 || r.Stopped || r.LookedAt != 5 {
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
	if r.Erased != 0 || r.Young != 1 || r.StillKnown != 2 || len(left(t, root, boxA.Tenant)) != before {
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
