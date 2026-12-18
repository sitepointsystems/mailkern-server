// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// The copies of one mailbox's linked accounts share one allowance, a quota pool (#1199).

var (
	poolOwner = Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaa-0000-4000-8000-000000000000"}
	poolCopy1 = Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaa-0000-4000-8000-000000000001"}
	poolCopy2 = Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaa-0000-4000-8000-000000000002"}
	poolCopy3 = Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaa-0000-4000-8000-000000000003"}
	// another mailbox's copy, in another pool
	otherCopy = Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaa-0000-4000-8000-000000000009"}
)

// poolQuotas gives each copy of members the allowance as one pool; owner has quota of its own.
func poolQuotas(allowance int64, owner Quota, members ...Mailbox) *quotaMap {
	m := map[Mailbox]Quota{poolOwner: owner}
	for _, mb := range members {
		m[mb] = Quota{Bytes: allowance, Pool: members}
	}
	return &quotaMap{m: m}
}

func TestCopiesOfOneMailboxShareTheirAllowance(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	quotas := poolQuotas(30, Quota{Bytes: 1000}, poolCopy1, poolCopy2)
	quotas.m[otherCopy] = Quota{Bytes: 30, Pool: []Mailbox{otherCopy}}
	s.SetQuotas(quotas)
	c1, c2, other := open(t, s, poolCopy1), open(t, s, poolCopy2), open(t, s, otherCopy)
	appendText(t, c1, c1.Inbox(), "0123456789") // 10
	appendText(t, c2, c2.Inbox(), "0123456789") // 20 in the pool
	appendText(t, other, other.Inbox(), strings.Repeat("x", 25))
	if !c1.Fits(10) || c1.Fits(11) || !c2.Fits(10) || c2.Fits(11) {
		t.Fatal("the two copies do not share their room, or another mailbox's copy counts")
	}
	appendText(t, c2, c2.Inbox(), "0123456789") // 30: full
	if _, err := c1.Append(c1.Inbox(), strings.NewReader("x"), time.Now(), 0, nil); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("a copy took a message past the shared allowance: %v", err)
	}
	if b, n := c1.Usage(); b != 10 || n != 1 {
		t.Fatalf("a copy's usage is its own: %d %d", b, n)
	}
	// the mailbox's own mail is never affected by full copies
	owner := open(t, s, poolOwner)
	if !owner.Fits(500) {
		t.Fatal("the mailbox's own mail is refused while its copies are full")
	}
	appendText(t, owner, owner.Inbox(), strings.Repeat("y", 500))
	// another mailbox's copy has its own room
	if !other.Fits(5) || other.Fits(6) {
		t.Fatal("another mailbox's copy is counted with this pool")
	}
	// deleting in one copy gives room to the other
	c2.Expunge(c2.Inbox(), []uint32{1})
	if !c1.Fits(10) || c1.Fits(11) {
		t.Fatal("room made in one copy is not the other's")
	}
}

func TestAPausedCopyCountsAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	quotas := poolQuotas(30, Quota{}, poolCopy1, poolCopy2, poolCopy3)
	s.SetQuotas(quotas)
	c1 := open(t, s, poolCopy1)
	appendText(t, c1, c1.Inbox(), strings.Repeat("p", 25)) // the paused copy holds 25
	// restarted: only the copy that pulls is opened; the paused one and one never made are not
	s2 := reopenStore(t, s)
	s2.SetQuotas(quotas)
	c2 := open(t, s2, poolCopy2)
	if !c2.Fits(5) || c2.Fits(6) {
		t.Fatal("a paused copy that is not open is not counted after a restart")
	}
	if s2.opened(poolCopy3) != nil {
		t.Error("the check made a copy that was never made")
	}
	if _, err := c2.Append(c2.Inbox(), strings.NewReader("0123456"), time.Now(), 0, nil); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("over the allowance with a paused copy: %v", err)
	}
}

func TestARemovedCopyGivesItsRoomBack(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	s.SetQuotas(poolQuotas(30, Quota{}, poolCopy1, poolCopy2))
	c1, c2 := open(t, s, poolCopy1), open(t, s, poolCopy2)
	appendText(t, c1, c1.Inbox(), strings.Repeat("r", 30))
	if c2.Fits(1) {
		t.Fatal("the pool is not full")
	}
	if err := s.BeginRemoval(poolCopy1, Removal{Owner: poolOwner, Folder: "Removed"}); err != nil {
		t.Fatal(err)
	}
	if !c2.Fits(30) {
		t.Fatal("a copy being removed still takes room")
	}
	if err := s.FinishRemoval(poolCopy1); err != nil {
		t.Fatal(err)
	}
	if !c2.Fits(30) || c2.Fits(31) {
		t.Fatal("a removed copy did not give its room back")
	}
}

func TestACopyOverTheAllowanceKeepsItsMail(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	c1 := open(t, s, poolCopy1)
	for range 5 {
		appendText(t, c1, c1.Inbox(), "0123456789")
	}
	// the allowance comes in below what is held already (a lower limit, a smaller quota)
	s.SetQuotas(poolQuotas(30, Quota{}, poolCopy1, poolCopy2))
	if c1.Fits(0) {
		t.Fatal("a copy over the allowance has room")
	}
	if _, err := c1.Append(c1.Inbox(), strings.NewReader("x"), time.Now(), 0, nil); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("a copy over the allowance took more: %v", err)
	}
	if b, n := c1.Usage(); b != 50 || n != 5 {
		t.Fatalf("a copy over the allowance lost mail: %d %d", b, n)
	}
	msgs, err := c1.Messages(c1.Inbox())
	if err != nil || len(msgs) != 5 {
		t.Fatalf("the messages of a copy over the allowance: %d %v", len(msgs), err)
	}
}

func TestCopiesFillingAtOnceNeitherLockUpNorGoFarOver(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, nil)
	members := []Mailbox{poolCopy1, poolCopy2, poolCopy3}
	const allowance, size = 1000, 10
	s.SetQuotas(poolQuotas(allowance, Quota{}, members...))
	var wg sync.WaitGroup
	for _, mb := range members {
		h := open(t, s, mb)
		for w := range 2 {
			wg.Go(func() {
				for i := range 100 {
					if !h.Fits(size) {
						return
					}
					_, err := h.Append(h.Inbox(), strings.NewReader(fmt.Sprintf("%d%d%08d", w, 0, i)), time.Now(), 0, nil)
					if errors.Is(err, ErrOverQuota) {
						return
					}
					if err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("copies filling at once locked up")
	}
	var total int64
	for _, mb := range members {
		b, _ := s.opened(mb).Usage()
		total += b
	}
	// each copy appends one message at a time, so together they go over by at most one message each
	if total < allowance-size || total > allowance+int64(len(members))*size {
		t.Fatalf("the pool holds %d bytes for an allowance of %d", total, allowance)
	}
}
