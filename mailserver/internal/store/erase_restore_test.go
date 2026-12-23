// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// A restore never brings erased mail back (#1572, S5 of #1546): a backup taken before an erasure, restored after
// it, leaves the erased tenant or mailbox out and says so; with the control plane's list when the tombstones are
// lost too. Tombstones older than the window are pruned, younger ones kept.

func TestABackupFromBeforeATenantErasureDoesNotBringItBack(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	data, _ := backup(t, src)
	if err := src.BeginTenantErasure(bkTenant, eraID); err != nil {
		t.Fatal(err)
	}
	if err := src.FinishTenantErasure(bkTenant); err != nil {
		t.Fatal(err)
	}
	// into the same store: its tombstone stops it
	rep, err := RestoreTenant(src.root, bytes.NewReader(data), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.SkippedErased, []string{bkTenant}) || rep.Messages != 0 {
		t.Errorf("%+v", rep)
	}
	if p, _ := Path(src.root, Loc{Kind: KindTenant, Mailbox: Mailbox{Tenant: bkTenant}}); exists(p) {
		t.Error("the erased tenant is back")
	}
	// into a new store, the tombstones lost too: the control plane's list stops it
	list, err := ParseErasedIDs([]byte(`{"erased":[{"tenant_store_id":"` + bkTenant + `","mailbox_store_id":null}]}`))
	if err != nil {
		t.Fatal(err)
	}
	fresh := t.TempDir()
	rep, err = RestoreTenantWith(fresh, bytes.NewReader(data), quiet(), RestoreOptions{Erased: list})
	if err != nil || !slices.Equal(rep.SkippedErased, []string{bkTenant}) {
		t.Fatalf("%+v %v", rep, err)
	}
	if entries, _ := os.ReadDir(fresh); len(entries) > 1 { // tmp/ at most
		t.Errorf("written: %v", entries)
	}
}

func TestTheListLeavesAnErasedMailboxOutOfARestore(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	data, st := backup(t, src)
	list, err := ParseErasedIDs([]byte(`{"erased":[{"tenant_store_id":"` + bkTenant + `","mailbox_store_id":"` + bkTwo.ID + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	rep, err := RestoreTenantWith(root, bytes.NewReader(data), quiet(), RestoreOptions{Erased: list})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.SkippedErased, []string{bkTwo.ID}) || rep.Mailboxes != 1 || rep.Files != st.Files || len(rep.Damaged) != 0 {
		t.Fatalf("%+v", rep)
	}
	for _, p := range leftOf(t, root, bkTwo) {
		t.Errorf("restored: %s", p)
	}
	dst := reopenStore(t, &Store{root: root})
	sameMailbox(t, src, dst, bkOne)
	if held, _ := dst.Quarantined(bkTwo, strings.Repeat("ab", 16)); held {
		t.Error("the erased mailbox's held message is back")
	}
}

func TestTheListOfErasedIdsIsReadStrictly(t *testing.T) {
	for _, bad := range []string{``, `{}`, `{"erased":[{"tenant_store_id":"../x","mailbox_store_id":null}]}`,
		`{"erased":[{"tenant_store_id":"` + bkTenant + `","mailbox_store_id":"x"}]}`, `{"erased":[],"more":1}`} {
		if _, err := ParseErasedIDs([]byte(bad)); err == nil {
			t.Errorf("%q read", bad)
		}
	}
	if l, err := ParseErasedIDs([]byte(`{"erased":[]}`)); err != nil || l.Tenant(bkTenant) || l.Mailbox(bkOne) {
		t.Errorf("%+v %v", l, err)
	}
	var none *ErasedIDs
	if none.Tenant(bkTenant) || none.Mailbox(bkOne) {
		t.Error("no list erases nothing")
	}
}

func TestOldTombstonesArePrunedAndYoungOnesKept(t *testing.T) {
	s, _ := eraseStore(t)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return at }
	if err := erase(s, remCopy); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return at.Add(40 * 24 * time.Hour) }
	if err := s.BeginRemoval(remOwner, Removal{Erase: true, Erasure: eraID}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRemoval(remOwner); err != nil {
		t.Fatal(err)
	}
	other := eraOtherTenant.Tenant
	if err := s.BeginTenantErasure(other, eraID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTenantErasure(other); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneTombstones(at.Add(time.Hour)) // only the first was done before
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := s.Erased(remCopy); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old one: %v", err)
	}
	if _, err := s.Erased(remOwner); err != nil {
		t.Errorf("the young one: %v", err)
	}
	if _, err := s.TenantErased(other); err != nil {
		t.Errorf("the young tenant's: %v", err)
	}
	// later, every one is old
	if n, err := s.PruneTombstones(at.Add(90 * 24 * time.Hour)); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
}
