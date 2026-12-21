// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"sync"
	"sync/atomic"
)

// The tenant's storage counter (#1550, MAILSERVER.md section 2, "Quotas"): the bytes and messages of every mailbox of
// a tenant together, for the tenant's cap on its total. A pool adds up its members at every check, which is fine for a
// linked account's handful of copies but not for a tenant of thousands, so the tenant gets a counter of its own.
//
//   - The counter is the sum of the usage of the tenant's open mailboxes that have joined it. Every change of a joined
//     mailbox's usage (an append, an expunge, a folder deleted) adds its delta under the mailbox's lock, so a check
//     costs two atomic loads.
//   - CountTenants (run in the background at start) opens every mailbox of each tenant, which reads its folder indexes
//     once as StoredUsage does, and joins it. Once all have joined, the tenant is counted. A mailbox opened later joins
//     at once in Open; one opened while the count runs joins at its end.
//   - Until its tenant is counted, the tenant's cap is not enforced (decision Q7): mailbox quotas still apply.
//   - A tenant the start count did not see (its first mailbox came later) is counted on its own when it is first
//     checked or reported after the start count (countLater), so a new tenant's cap holds without a restart.
//   - A mailbox removed or erased leaves the counter with what it held; an erased tenant's counter is dropped.
//   - Two mailboxes filling at the same moment can pass the cap together by at most the messages they were writing,
//     as a pool can.

// TenantUsage is a tenant's stored mail over all its mailboxes.
type TenantUsage struct {
	Bytes    int64
	Messages int64
	// Counted is false until the background count after a start has seen every mailbox of the tenant.
	Counted bool
}

type tenantCounter struct {
	bytes, messages atomic.Int64
	counted         atomic.Bool
	// counting is set once a count of this tenant alone has been started after the start count (countLater)
	counting atomic.Bool
}

// tenantCounters holds one counter per tenant store id.
type tenantCounters struct {
	mu sync.Mutex
	m  map[string]*tenantCounter
	// started is set when the start count (CountTenants) is done: a tenant it did not count (one whose first mailbox
	// came after the start, or one erased and back) is then counted on its own, in the background, when first asked
	// about (countLater), so its cap is enforced without waiting for a restart
	started atomic.Bool
}

func (s *Store) tenantCounter(tenant string) *tenantCounter {
	s.tenantUse.mu.Lock()
	defer s.tenantUse.mu.Unlock()
	if s.tenantUse.m == nil {
		s.tenantUse.m = map[string]*tenantCounter{}
	}
	c := s.tenantUse.m[tenant]
	if c == nil {
		c = &tenantCounter{}
		s.tenantUse.m[tenant] = c
	}
	return c
}

// TenantStoredUsage is the tenant's counter now (#1550): what the control plane's usage report shows.
func (s *Store) TenantStoredUsage(tenant string) TenantUsage {
	c := s.tenantCounter(tenant)
	counted := c.counted.Load()
	if !counted {
		s.countLater(tenant, c)
	}
	return TenantUsage{Bytes: max(c.bytes.Load(), 0), Messages: max(c.messages.Load(), 0), Counted: counted}
}

// countLater starts, once and in the background, the count of a tenant the start count did not count. Until it is
// done the tenant is not counted and its cap is not enforced (decision Q7), as after a start. Before the start count
// is done it does nothing: that count will reach the tenant. A count that fails is logged and not tried again until a
// restart, as at the start.
func (s *Store) countLater(tenant string, c *tenantCounter) {
	if !s.tenantUse.started.Load() || c.counted.Load() || !c.counting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		if err := s.CountTenant(tenant); err != nil {
			s.log.Warn("store: a tenant's mail storage was not counted; its cap is not enforced until a restart", "tenant", tenant, "err", err)
		}
	}()
}

// addUsage changes the mailbox's usage and, once it has joined its tenant's counter, the tenant's. The caller holds
// h.mu.
func (h *Handle) addUsage(bytes, messages int64) {
	h.usedBytes.Add(bytes)
	h.usedMessages.Add(messages)
	if h.inTenant.Load() {
		c := h.s.tenantCounter(h.mb.Tenant)
		c.bytes.Add(bytes)
		c.messages.Add(messages)
	}
}

// joinTenant adds the mailbox's usage to its tenant's counter once. It takes h.mu.
func (h *Handle) joinTenant() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.joinTenantLocked()
}

func (h *Handle) joinTenantLocked() {
	if h.inTenant.Swap(true) {
		return
	}
	c := h.s.tenantCounter(h.mb.Tenant)
	c.bytes.Add(h.usedBytes.Load())
	c.messages.Add(h.usedMessages.Load())
}

// leaveTenant takes a removed or erased mailbox's usage off its tenant's counter.
func (s *Store) leaveTenant(h *Handle) {
	if h == nil || !h.inTenant.Swap(false) {
		return
	}
	c := s.tenantCounter(h.mb.Tenant)
	c.bytes.Add(-h.usedBytes.Load())
	c.messages.Add(-h.usedMessages.Load())
}

// forgetTenantUsage drops an erased tenant's counter: none of its mailboxes is left.
func (s *Store) forgetTenantUsage(tenant string) {
	s.tenantUse.mu.Lock()
	delete(s.tenantUse.m, tenant)
	s.tenantUse.mu.Unlock()
}

// CountTenants makes every tenant's counter (#1550): the store's tenants, two at a time, each mailbox opened once and
// joined. It is run in the background after a start; a tenant is counted when it returns for it. A mailbox that does
// not open is logged and left out, so its tenant is counted without it rather than never.
func (s *Store) CountTenants() error {
	tenants, err := s.Tenants()
	if err != nil {
		return err
	}
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for _, t := range tenants {
		wg.Add(1)
		sem <- struct{}{}
		go func(tenant string) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.CountTenant(tenant); err != nil {
				s.log.Warn("store: a tenant's mail storage was not counted; its cap is not enforced until a restart", "tenant", tenant, "err", err)
			}
		}(t)
	}
	wg.Wait()
	s.tenantUse.started.Store(true) // from now on a tenant not counted is counted when first asked about
	return nil
}

// CountTenant counts one tenant: every mailbox of it is opened and joined, and then it is counted.
func (s *Store) CountTenant(tenant string) error {
	if !(Mailbox{Tenant: tenant, ID: tenant}).Valid() {
		return errBadID
	}
	if s.tenantCounter(tenant).counted.Load() {
		return nil
	}
	dir, err := Path(s.root, Loc{Kind: KindMailboxes, Mailbox: Mailbox{Tenant: tenant}})
	if err != nil {
		return err
	}
	ids, _, err := s.listIDs(dir)
	if err != nil {
		return err
	}
	for _, id := range ids {
		mb := Mailbox{Tenant: tenant, ID: id}
		if s.gone(mb) {
			continue
		}
		h, err := s.Open(mb)
		if errors.Is(err, ErrGone) {
			continue
		}
		if err != nil {
			s.log.Warn("store: a mailbox does not open; its mail is not in its tenant's storage count", "tenant", tenant, "mailbox", id, "err", err)
			continue
		}
		h.joinTenant()
	}
	// the mailboxes opened while the count ran join now; once none is left the tenant is counted, under handlesMu, so
	// a mailbox Open makes from then on joins there
	for {
		var late []*Handle
		s.handlesMu.Lock()
		for mb, h := range s.handles {
			if mb.Tenant == tenant && !h.inTenant.Load() {
				late = append(late, h)
			}
		}
		if len(late) == 0 {
			s.tenantCounter(tenant).counted.Store(true)
			s.handlesMu.Unlock()
			return nil
		}
		s.handlesMu.Unlock()
		for _, h := range late {
			h.joinTenant()
		}
	}
}

// withinTenant reports whether that much more mail stays within the tenant's cap; true while the tenant is not counted
// yet (decision Q7) and when it has no cap.
func (h *Handle) withinTenant(cap Quota, bytes int64, messages int) bool {
	if cap.Bytes <= 0 && cap.Messages <= 0 {
		return true
	}
	c := h.s.tenantCounter(h.mb.Tenant)
	if !c.counted.Load() {
		h.s.countLater(h.mb.Tenant, c) // a tenant that came after the start count: counted now, in the background
		return true
	}
	return (cap.Bytes <= 0 || c.bytes.Load()+bytes <= cap.Bytes) && (cap.Messages <= 0 || c.messages.Load()+int64(messages) <= int64(cap.Messages))
}

// TenantFull reports whether the mailbox's tenant has no room for one more message of size bytes under its cap
// (#1550): a full mailbox is then told apart from a full tenant (452 "The organisation's mail storage is full").
func (h *Handle) TenantFull(size int64) bool {
	q := h.s.quotaOf(h.mb)
	return !h.withinTenant(Quota{Bytes: q.TenantBytes, Messages: q.TenantMessages}, size, 1)
}

// ErrTenantStorageFull is a message that would take the tenant past its storage cap (#1550). It is also an
// ErrOverQuota, so every caller that answers a full mailbox answers it the same way.
var ErrTenantStorageFull = &tenantFullError{}

type tenantFullError struct{}

func (*tenantFullError) Error() string        { return "store: the tenant's mail storage is full" }
func (*tenantFullError) Is(target error) bool { return target == ErrOverQuota }
