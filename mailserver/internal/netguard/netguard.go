// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package netguard is the address check of the server's own requests to a URL someone else chose (a browser's push
// service, a sender's one-click unsubscribe): such a request must never reach the server's own network (SSRF). An
// address is public when it is a global unicast address outside the private, shared, documentation and translation
// ranges. Refuse is a net.Dialer's Control that applies it to the address the connection is about to be made to,
// after the DNS answer, so a name that resolves to 127.0.0.1 or 10.0.0.1 is refused as a literal one is.
package netguard

import (
	"fmt"
	"net/netip"
	"syscall"
)

// nonPublic are the ranges a server on the internet is never in, beyond those netip knows.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // shared address space (CGNAT)
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64, which can map to a private IPv4 address
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // 6to4, likewise
}

// Public reports whether a is a global unicast address outside the private, shared and documentation ranges.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Refuse is a dialer Control that refuses every address allow does not take; allow nil is Public.
func Refuse(allow func(netip.Addr) bool) func(network, address string, _ syscall.RawConn) error {
	if allow == nil {
		allow = Public
	}
	return func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("netguard: cannot read the address %q", address)
		}
		if !allow(ap.Addr()) {
			return &PrivateError{Addr: ap.Addr()}
		}
		return nil
	}
}

// PrivateError is a connection refused because its address is not public.
type PrivateError struct{ Addr netip.Addr }

func (e *PrivateError) Error() string {
	return "netguard: " + e.Addr.String() + " is not a public address"
}
