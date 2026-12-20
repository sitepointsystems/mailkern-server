// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
)

// The erasure of an erased tenant (#1569, S2 of #1546): nothing under its store id is left in the store or in the
// calendar and contacts storages, whatever stops it on the way; every mailbox of it is closed from the first step;
// another tenant is not touched; a hold stops it.

var eraTenant = remCopy.Tenant

// tenantLeft are the paths with the tenant's id in them under the store and both DAV roots, but its tombstone.
func (fx eraseFixture) tenantLeft(t *testing.T) []string {
	t.Helper()
	tomb, _ := Path(fx.root, Loc{Kind: KindTenantErased, Mailbox: Mailbox{Tenant: eraTenant}})
	var out []string
	for _, r := range []string{fx.root, fx.cal.root, fx.cards.root} {
		for _, p := range leftOf(t, r, Mailbox{ID: eraTenant}) {
			if p != tomb {
				out = append(out, p)
			}
		}
	}
	return out
}

// otherTenant is every file of the other tenant, by path, with a hash of its content.
func (fx eraseFixture) otherTenant(t *testing.T) map[string]string {
	t.Helper()
	all := fx.others(t, Mailbox{ID: eraTenant})
	for p := range all {
		if !strings.Contains(p, eraOtherTenant.Tenant) {
			delete(all, p)
		}
	}
	return all
}

func eraseTenant(s *Store) error {
	if err := s.BeginTenantErasure(eraTenant, eraID); err != nil {
		return err
	}
	return s.FinishTenantErasure(eraTenant)
}

func TestATenantErasureLeavesNothingOfTheTenantAndTouchesNoOther(t *testing.T) {
	s, fx := eraseStore(t)
	old, _ := s.Open(remOwner)
	before := fx.otherTenant(t)
	if len(before) < 5 || len(fx.tenantLeft(t)) < 20 {
		t.Fatalf("the fixture has too little: %d %v", len(before), fx.tenantLeft(t))
	}
	var messages int
	for _, mb := range []Mailbox{remCopy, remOwner, remOther} {
		h, _ := s.Open(mb)
		_, n := h.Usage()
		messages += n
	}
	if err := s.BeginTenantErasure(eraTenant, eraID); err != nil {
		t.Fatal(err)
	}
	// every mailbox closed at once, a handle in a session's hands too, and one never made
	for _, mb := range []Mailbox{remCopy, remOwner, remOther, {Tenant: eraTenant, ID: "77777777-7777-4777-8777-777777777777"}} {
		if _, err := s.Open(mb); !errors.Is(err, ErrGone) {
			t.Errorf("Open %v: %v", mb, err)
		}
	}
	if _, err := old.CreateFolder("late"); !errors.Is(err, ErrGone) {
		t.Errorf("CreateFolder: %v", err)
	}
	if list, err := s.PendingTenantErasures(); err != nil || !slices.Equal(list, []string{eraTenant}) {
		t.Errorf("pending %v %v", list, err)
	}
	for range 2 {
		if err := s.FinishTenantErasure(eraTenant); err != nil {
			t.Fatal(err)
		}
	}
	if left := fx.tenantLeft(t); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
	if after := fx.otherTenant(t); !mapsEqual(before, after) {
		t.Errorf("another tenant changed:\nbefore %v\nafter  %v", before, after)
	}
	e, err := s.TenantErased(eraTenant)
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != eraID || e.Done.IsZero() || e.Counts.Messages != messages || e.Counts.Quarantined != 2 ||
		e.Counts.CalendarObjects != 6 || e.Counts.Contacts != 4 || e.Counts.Bytes == 0 {
		t.Errorf("tombstone %+v, %d messages", e, messages)
	}
	tomb, _ := Path(fx.root, Loc{Kind: KindTenantErased, Mailbox: Mailbox{Tenant: eraTenant}})
	data, _ := os.ReadFile(tomb)
	for _, word := range []string{"Subject", "four", "Projects", "@", remCopy.ID} {
		if strings.Contains(string(data), word) {
			t.Errorf("the tombstone holds %q: %s", word, data)
		}
	}
	// a second erasure is no error; nothing is made again under the id, before or after a start
	for _, st := range []*Store{s, fx.reopen(t)} {
		if err := eraseTenant(st); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Deliver(remOwner, newBlobID(), nil, strings.NewReader("x")); !errors.Is(err, ErrGone) {
			t.Errorf("Deliver: %v", err)
		}
		if _, err := st.Quarantine(remOwner, newBlobID(), nil, strings.NewReader("x")); !errors.Is(err, ErrGone) {
			t.Errorf("Quarantine: %v", err)
		}
		if err := st.WriteSetting(remOwner, "labels", []byte("{}")); !errors.Is(err, ErrGone) {
			t.Errorf("WriteSetting: %v", err)
		}
		if list, err := st.Tenants(); err != nil || slices.Contains(list, eraTenant) {
			t.Errorf("tenants %v %v", list, err)
		}
		if list, err := st.PendingTenantErasures(); err != nil || len(list) != 0 {
			t.Errorf("pending %v %v", list, err)
		}
		if left := fx.tenantLeft(t); len(left) != 0 {
			t.Errorf("left on disk: %v", left)
		}
	}
	if got := mailOf(t, s, eraOtherTenant); !slices.Equal(got, []string{"INBOX: another tenant's"}) {
		t.Errorf("the other tenant: %v", got)
	}
}

// A crash at any step, and a start after it: the erasure, asked again, ends with nothing of the tenant left and the
// other tenant as it was. From the first step on, no mailbox of it opens.
func TestATenantErasureCutShortAtAnyStepEndsAfterAStart(t *testing.T) {
	for at := 1; ; at++ {
		if at > 2000 {
			t.Fatal("no end to the steps")
		}
		_, fx := eraseStore(t)
		before := fx.otherTenant(t)
		f := &failFS{from: at}
		s, err := newStore(fx.root, crashFS{f}, slog.New(slog.DiscardHandler))
		if err == nil {
			s.SetAccountStorages(fx.cal, fx.cards)
			err = eraseTenant(s)
		}
		if !f.failed {
			if err != nil {
				t.Fatalf("no failure injected, yet %v", err)
			}
			if at < 10 || !slices.Contains(f.steps, "rename") {
				t.Fatalf("only %d steps: %v", at-1, f.steps)
			}
			break
		}
		if err == nil {
			t.Fatalf("step %d (%s) failed and the erasure said it was done", at, f.steps[len(f.steps)-1])
		}
		again := fx.reopen(t)
		if _, err := again.TenantErased(eraTenant); err == nil {
			if _, err := again.Open(remOwner); !errors.Is(err, ErrGone) {
				t.Fatalf("step %d: begun, and a mailbox opens after a start: %v", at, err)
			}
		}
		if err := eraseTenant(again); err != nil {
			t.Fatalf("step %d (%s): after the start: %v", at, f.steps[len(f.steps)-1], err)
		}
		if left := fx.tenantLeft(t); len(left) != 0 {
			t.Fatalf("step %d (%s): left on disk: %v", at, f.steps[len(f.steps)-1], left)
		}
		if after := fx.otherTenant(t); !mapsEqual(before, after) {
			t.Fatalf("step %d: the other tenant changed", at)
		}
		if e, err := again.TenantErased(eraTenant); err != nil || e.Done.IsZero() || e.Counts.Contacts != 4 {
			t.Fatalf("step %d (%s): tombstone %+v %v", at, f.steps[len(f.steps)-1], e, err)
		}
	}
}

// Renamed to the trash and stopped there: after a start the tree is gone, the counts counted before the rename.
func TestATenantErasureStoppedAfterTheRenameGoesOn(t *testing.T) {
	s, fx := eraseStore(t)
	if err := s.BeginTenantErasure(eraTenant, eraID); err != nil {
		t.Fatal(err)
	}
	// carry it to the rename by hand: the counts, then the rename, then stop
	live, _ := Path(fx.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: eraTenant}})
	e, _ := s.readTenantErasure(eraTenant)
	c := ErasureCounts{Messages: 7}
	e.Counts = &c
	if err := s.writeTenantErasure(eraTenant, e); err != nil {
		t.Fatal(err)
	}
	trash, _ := Path(fx.root, Loc{Kind: KindTrash})
	gone, _ := Path(fx.root, Loc{Kind: KindTrashTenant, Mailbox: Mailbox{Tenant: eraTenant}})
	if err := os.MkdirAll(trash, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(live, gone); err != nil {
		t.Fatal(err)
	}
	again := fx.reopen(t)
	if _, err := again.Open(remCopy); !errors.Is(err, ErrGone) {
		t.Errorf("Open: %v", err)
	}
	if err := again.FinishTenantErasure(eraTenant); err != nil {
		t.Fatal(err)
	}
	if left := fx.tenantLeft(t); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
	if e, _ := again.TenantErased(eraTenant); e.Counts.Messages != 7 || e.Done.IsZero() {
		t.Errorf("tombstone %+v", e)
	}
}

func TestATenantErasureOfATenantOnHoldChangesNothing(t *testing.T) {
	s, fx := eraseStore(t)
	held := heldBoxes{remOther: true}
	s.SetHolds(held)
	before := fx.tenantLeft(t)
	if err := s.BeginTenantErasure(eraTenant, eraID); !errors.Is(err, ErrOnHold) {
		t.Fatalf("%v, want ErrOnHold", err)
	}
	if _, err := s.Open(remCopy); err != nil {
		t.Errorf("a mailbox was closed: %v", err)
	}
	if _, err := s.TenantErased(eraTenant); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("tombstone: %v", err)
	}
	if after := fx.tenantLeft(t); len(after) < len(before) {
		t.Errorf("files went: %d before, %d after", len(before), len(after))
	}

	// a hold set between the beginning and the removal: nothing is removed until it is lifted
	delete(held, remOther)
	if err := s.BeginTenantErasure(eraTenant, eraID); err != nil {
		t.Fatal(err)
	}
	held[remOwner] = true
	if err := s.FinishTenantErasure(eraTenant); !errors.Is(err, ErrOnHold) {
		t.Fatalf("%v, want ErrOnHold", err)
	}
	if live, _ := Path(fx.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: eraTenant}}); !exists(live) {
		t.Error("a tenant on hold lost its directory")
	}
	delete(held, remOwner)
	if err := s.FinishTenantErasure(eraTenant); err != nil {
		t.Fatal(err)
	}
	if left := fx.tenantLeft(t); len(left) != 0 {
		t.Errorf("left on disk: %v", left)
	}
}

// The other writers and readers (#1570): the quarantine digest, the learning filter's reads and its database, the
// domain icons and a read of a message by a handle a session holds; each refuses an erased mailbox or tenant, from
// the beginning of the erasure on, and makes nothing under its id.
func TestNothingWritesOrReadsAnErasedMailboxOrTenant(t *testing.T) {
	s, fx := eraseStore(t)
	h, _ := s.Open(remCopy)
	msgs, _ := h.Messages(h.Inbox())
	if err := s.BeginRemoval(remCopy, Removal{Erase: true, Erasure: eraID}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.OpenMessage(msgs[0]); !errors.Is(err, ErrGone) {
		t.Errorf("OpenMessage: %v", err)
	}
	if _, err := h.Messages(h.Inbox()); !errors.Is(err, ErrGone) {
		t.Errorf("Messages: %v", err)
	}
	if _, err := s.DeliverDigest(remCopy, newBlobID(), []byte("Subject: digest\r\n\r\nx\r\n")); !errors.Is(err, ErrGone) {
		t.Errorf("DeliverDigest: %v", err)
	}
	if err := s.FinishRemoval(remCopy); err != nil {
		t.Fatal(err)
	}
	if err := eraseTenant(s); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteBayes(eraTenant, []byte("tokens")); !errors.Is(err, ErrGone) {
		t.Errorf("WriteBayes: %v", err)
	}
	if err := s.WriteIcon(eraTenant, "example.com", []byte("png")); !errors.Is(err, ErrGone) {
		t.Errorf("WriteIcon: %v", err)
	}
	if _, err := s.DeliverDigest(remOwner, newBlobID(), []byte("Subject: digest\r\n\r\nx\r\n")); !errors.Is(err, ErrGone) {
		t.Errorf("DeliverDigest: %v", err)
	}
	if left := fx.tenantLeft(t); len(left) != 0 {
		t.Errorf("made again: %v", left)
	}
	// another tenant's go on
	if err := s.WriteBayes(eraOtherTenant.Tenant, []byte("tokens")); err != nil {
		t.Errorf("another tenant's WriteBayes: %v", err)
	}
}

func TestATenantErasureRefusesWhatIsNotInItsForm(t *testing.T) {
	s, fx := eraseStore(t)
	for _, c := range [][2]string{{"../x", eraID}, {eraTenant, "era_short"}, {"", eraID}} {
		if err := s.BeginTenantErasure(c[0], c[1]); err == nil {
			t.Errorf("%v began", c)
		}
	}
	if err := s.FinishTenantErasure(eraTenant); err == nil {
		t.Error("a removal that was never begun was finished")
	}
	if _, err := s.Open(remCopy); err != nil {
		t.Errorf("the mailbox was closed: %v", err)
	}
	// a tenant the store never had gets its tombstone and is never made
	never := "77777777-7777-4777-8777-777777777777"
	if err := s.BeginTenantErasure(never, eraID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTenantErasure(never); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(Mailbox{Tenant: never, ID: remCopy.ID}); !errors.Is(err, ErrGone) {
		t.Errorf("Open: %v", err)
	}
	if p, _ := Path(fx.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: never}}); exists(p) {
		t.Error("the tenant's directory was made")
	}
}
