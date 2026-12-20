// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package dnsq

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

// blocked is a resolver whose lookups wait until release is closed.
type blocked struct{ release chan struct{} }

func (b blocked) TXT(context.Context, string) ([]string, error) { <-b.release; return nil, ErrNotFound }
func (b blocked) IP(context.Context, string, string) ([]netip.Addr, error) {
	<-b.release
	return nil, ErrNotFound
}
func (b blocked) MX(context.Context, string) ([]string, error) { <-b.release; return nil, ErrNotFound }
func (b blocked) PTR(context.Context, netip.Addr) ([]string, error) {
	<-b.release
	return nil, ErrNotFound
}

func TestLimitSharesItsSlots(t *testing.T) {
	b := blocked{release: make(chan struct{})}
	l := Limit(b, 1)
	other := l.Also(NewZone())
	started := make(chan struct{})
	done := make(chan error)
	go func() {
		close(started)
		_, err := l.PTR(context.Background(), netip.MustParseAddr("192.0.2.1"))
		done <- err
	}()
	<-started
	// wait until the blocked lookup holds the one slot
	for l.Peak() == 0 {
		select {
		case err := <-done:
			t.Fatalf("the lookup ended: %v", err)
		default:
		}
	}
	if _, err := other.TXT(context.Background(), "example.org"); !IsBusy(err) || !errors.Is(err, ErrTemporary) {
		t.Fatalf("the other resolver got past the shared cap: %v", err)
	}
	if l.Skipped() != 1 || other.Skipped() != 1 {
		t.Fatalf("skipped %d %d", l.Skipped(), other.Skipped())
	}
	close(b.release)
	if err := <-done; !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := other.TXT(context.Background(), "example.org"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the slot was not given back: %v", err)
	}
}

func TestNewSystemAt(t *testing.T) {
	if _, err := NewSystemAt("192.0.2.53:53", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSystemAt("[2001:db8::53]:5353", 0); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "192.0.2.53", "resolver.example.com:53", "192.0.2.53:x"} {
		if _, err := NewSystemAt(bad, 0); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}
