// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package dnsq

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"sync/atomic"
)

// ErrBusy: the lookup was not made, because Limited already had its most lookups in flight. It is also
// ErrTemporary, so a caller that treats every temporary failure alike needs no change.
var ErrBusy = fmt.Errorf("%w: too many lookups in flight", ErrTemporary)

// Limited is a Resolver that makes at most a fixed number of lookups at a time (#1554: the connect-time checks,
// at most 200 per daemon). A lookup past the cap is not queued: it fails at once with ErrBusy and is counted, so a
// DNS server that hangs cannot pile up goroutines. It is safe for use from several goroutines.
type Limited struct {
	r Resolver
	*limits
}

// limits are the slots and counts that Limited values made by Also share.
type limits struct {
	slots   chan struct{}
	skipped atomic.Int64
	peak    atomic.Int64
	now     atomic.Int64
}

// Limit returns r with at most n lookups in flight; n below 1 is 1.
func Limit(r Resolver, n int) *Limited {
	return &Limited{r: r, limits: &limits{slots: make(chan struct{}, max(n, 1))}}
}

// Also returns r under the same cap: its lookups and l's share the slots and the counts (the blocklists' own
// resolver, MK_MAIL_DNSBL_RESOLVER, counts against the same 200).
func (l *Limited) Also(r Resolver) *Limited { return &Limited{r: r, limits: l.limits} }

// Skipped is how many lookups failed with ErrBusy.
func (l *Limited) Skipped() int64 { return l.skipped.Load() }

// Peak is the most lookups that were in flight at once.
func (l *Limited) Peak() int64 { return l.peak.Load() }

// IsBusy reports whether err is a lookup Limited did not make.
func IsBusy(err error) bool { return errors.Is(err, ErrBusy) }

func (l *Limited) take() (func(), error) {
	select {
	case l.slots <- struct{}{}:
	default:
		l.skipped.Add(1)
		return nil, ErrBusy
	}
	n := l.now.Add(1)
	for {
		p := l.peak.Load()
		if n <= p || l.peak.CompareAndSwap(p, n) {
			break
		}
	}
	return func() { l.now.Add(-1); <-l.slots }, nil
}

func (l *Limited) TXT(ctx context.Context, name string) ([]string, error) {
	done, err := l.take()
	if err != nil {
		return nil, err
	}
	defer done()
	return l.r.TXT(ctx, name)
}

func (l *Limited) IP(ctx context.Context, network, name string) ([]netip.Addr, error) {
	done, err := l.take()
	if err != nil {
		return nil, err
	}
	defer done()
	return l.r.IP(ctx, network, name)
}

func (l *Limited) MX(ctx context.Context, name string) ([]string, error) {
	done, err := l.take()
	if err != nil {
		return nil, err
	}
	defer done()
	return l.r.MX(ctx, name)
}

func (l *Limited) PTR(ctx context.Context, addr netip.Addr) ([]string, error) {
	done, err := l.take()
	if err != nil {
		return nil, err
	}
	defer done()
	return l.r.PTR(ctx, addr)
}
