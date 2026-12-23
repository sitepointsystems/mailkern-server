// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// Three mailboxes of tenant A's (mbA's tenant) and one of another tenant, for the tenant's storage cap (#1550).
var (
	tuA2 = Mailbox{Tenant: mbA.Tenant, ID: "a2a2a2a2-a2a2-4a2a-8a2a-a2a2a2a2a2a2"}
	tuA3 = Mailbox{Tenant: mbA.Tenant, ID: "a3a3a3a3-a3a3-4a3a-8a3a-a3a3a3a3a3a3"}
)

func countTenant(t *testing.T, s *Store, tenant string) TenantUsage {
	t.Helper()
	if err := s.CountTenant(tenant); err != nil {
		t.Fatal(err)
	}
	return s.TenantStoredUsage(tenant)
}

// sumStored is what the tenant's mailboxes hold, each counted on its own.
func sumStored(t *testing.T, s *Store, mbs ...Mailbox) (bytes, messages int64) {
	t.Helper()
	for _, mb := range mbs {
		b, n, err := s.StoredUsage(mb)
		if err != nil {
			t.Fatal(err)
		}
		bytes, messages = bytes+b, messages+int64(n)
	}
	return bytes, messages
}

// The property: after random appends, expunges and folder deletes across the tenant's mailboxes, a removal and a
// restart, the tenant's counter is the sum of StoredUsage over its mailboxes.
func TestTheTenantCounterIsTheSumOfItsMailboxes(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	r := rand.New(rand.NewSource(1550))
	mbs := []Mailbox{mbA, tuA2, tuA3}
	// mbA has mail before the count, the others only after: both ways must be counted once
	ha := open(t, s, mbA)
	appendText(t, ha, ha.Inbox(), strings.Repeat("p", 40))
	if u := countTenant(t, s, mbA.Tenant); !u.Counted || u.Bytes != 40 || u.Messages != 1 {
		t.Fatalf("after the count: %+v", u)
	}
	for i := 0; i < 300; i++ {
		h := open(t, s, mbs[r.Intn(len(mbs))])
		switch op := r.Intn(10); {
		case op < 6:
			appendText(t, h, h.Inbox(), strings.Repeat("m", 1+r.Intn(50)))
		case op < 8:
			if msgs, _ := h.Messages(h.Inbox()); len(msgs) > 0 {
				if _, err := h.Expunge(h.Inbox(), []uint32{msgs[r.Intn(len(msgs))].UID}); err != nil {
					t.Fatal(err)
				}
			}
		default:
			f, err := h.CreateFolder("F" + strings.Repeat("x", 1+r.Intn(3)) + time.Now().Format("150405.000000000"))
			if err != nil {
				t.Fatal(err)
			}
			appendText(t, h, f.ID, strings.Repeat("f", 1+r.Intn(30)))
			if r.Intn(2) == 0 {
				if err := h.DeleteFolder(f.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		u := s.TenantStoredUsage(mbA.Tenant)
		if b, n := sumStored(t, s, mbs...); u.Bytes != b || u.Messages != n {
			t.Fatalf("step %d: the counter %d/%d, the mailboxes %d/%d", i, u.Bytes, u.Messages, b, n)
		}
	}
	// another tenant's mail is not in it
	hb := open(t, s, mbB)
	appendText(t, hb, hb.Inbox(), "elsewhere")
	if u := s.TenantStoredUsage(mbA.Tenant); func() bool { b, n := sumStored(t, s, mbs...); return u.Bytes != b || u.Messages != n }() {
		t.Fatal("another tenant's mail moved the counter")
	}
	// a removed mailbox leaves the counter with its mail
	if err := s.BeginRemoval(tuA3, Removal{Owner: mbA, Folder: "Removed"}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRemoval(tuA3); err != nil {
		t.Fatal(err)
	}
	b, n := sumStored(t, s, mbA, tuA2)
	if u := s.TenantStoredUsage(mbA.Tenant); u.Bytes != b || u.Messages != n {
		t.Fatalf("after a removal: the counter %d/%d, the mailboxes %d/%d", u.Bytes, u.Messages, b, n)
	}
	// after a restart, the count from the files is the same
	s2 := reopenStore(t, s)
	if u := s2.TenantStoredUsage(mbA.Tenant); u.Counted {
		t.Fatal("a tenant is counted before its count")
	}
	if err := s2.CountTenants(); err != nil {
		t.Fatal(err)
	}
	if u := s2.TenantStoredUsage(mbA.Tenant); !u.Counted || u.Bytes != b || u.Messages != n {
		t.Fatalf("after a restart: %+v, want %d/%d", u, b, n)
	}
}

// A tenant whose first mailbox comes after the start count is counted when it is first checked, in the background,
// and its cap then holds without a restart; before the start count is done, nothing is counted early.
func TestATenantAfterTheStartCountIsCountedWhenFirstChecked(t *testing.T) {
	t.Parallel()
	quotas := &quotaMap{m: map[Mailbox]Quota{mbA: {TenantMessages: 2}, tuA2: {TenantMessages: 2}}}
	early := newTestStore(t, nil)
	early.SetQuotas(quotas)
	if !open(t, early, mbA).Fits(1) {
		t.Fatal("refused before any count")
	}
	time.Sleep(20 * time.Millisecond)
	if early.TenantStoredUsage(mbA.Tenant).Counted {
		t.Fatal("a tenant was counted on its own before the start count was done")
	}

	s := newTestStore(t, nil)
	s.SetQuotas(quotas)
	if err := s.CountTenants(); err != nil { // the start count, on a store with no tenant yet
		t.Fatal(err)
	}
	a, b := open(t, s, mbA), open(t, s, tuA2)
	appendText(t, a, a.Inbox(), "one")
	appendText(t, b, b.Inbox(), "two")
	deadline := time.Now().Add(5 * time.Second)
	for !s.TenantStoredUsage(mbA.Tenant).Counted {
		if time.Now().After(deadline) {
			t.Fatal("the new tenant was never counted: its cap would wait for a restart")
		}
		b.Fits(1) // a check starts the count
		time.Sleep(10 * time.Millisecond)
	}
	if u := s.TenantStoredUsage(mbA.Tenant); u.Messages != 2 {
		t.Fatalf("the late count: %+v, want 2 messages", u)
	}
	if b.Fits(1) || !b.TenantFull(1) {
		t.Fatal("the new tenant's cap does not hold")
	}
}

// The cap across mailboxes: with mailbox A filling the tenant, mailbox B, with room of its own, is refused; another
// tenant is not; until the count is done nothing is refused for the cap; deleting mail in A lets B receive again.
func TestTheTenantCapCoversEveryMailbox(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	s.SetQuotas(&quotaMap{m: map[Mailbox]Quota{
		mbA:  {Bytes: 1000, TenantBytes: 100},
		tuA2: {Bytes: 1000, TenantBytes: 100},
		mbB:  {TenantBytes: 100},
	}})
	a, b := open(t, s, mbA), open(t, s, tuA2)
	appendText(t, a, a.Inbox(), strings.Repeat("a", 100))
	if !b.Fits(1) {
		t.Fatal("the cap is enforced before the tenant is counted (decision Q7)")
	}
	countTenant(t, s, mbA.Tenant)
	if b.Fits(1) || !b.TenantFull(1) {
		t.Fatal("mailbox B has room of its own but its tenant is full: it must be refused")
	}
	if _, err := b.Append(b.Inbox(), strings.NewReader("x"), time.Now(), 0, nil); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("an append past the tenant's cap: %v", err)
	}
	other := open(t, s, mbB)
	countTenant(t, s, mbB.Tenant)
	if !other.Fits(50) {
		t.Fatal("another tenant is affected")
	}
	if _, err := b.Append(b.Inbox(), strings.NewReader("x"), time.Now(), 0, nil); !errors.Is(err, ErrTenantStorageFull) {
		t.Fatalf("a full tenant is not told apart from a full mailbox: %v", err)
	}
	msgs, _ := a.Messages(a.Inbox())
	if _, err := a.Expunge(a.Inbox(), []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	if !b.Fits(100) || b.Fits(101) || b.TenantFull(1) {
		t.Fatal("deleting mail in A did not give the tenant its room back")
	}
}
