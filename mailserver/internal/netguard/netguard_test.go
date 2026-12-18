// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package netguard

import (
	"errors"
	"net/netip"
	"testing"
)

func TestPublic(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0",
		"::1", "fe80::1", "fc00::1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "2001:db8::1", "2002:a00:1::1", "224.0.0.1", "203.0.113.5"} {
		if Public(netip.MustParseAddr(a)) {
			t.Errorf("%s is public", a)
		}
	}
	for _, a := range []string{"93.184.216.34", "1.1.1.1", "2606:4700:4700::1111"} {
		if !Public(netip.MustParseAddr(a)) {
			t.Errorf("%s is not public", a)
		}
	}
}

// The dialer check refuses the address resolved, whatever name led to it.
func TestRefuse(t *testing.T) {
	refuse := Refuse(nil)
	var private *PrivateError
	if err := refuse("tcp", "10.0.0.1:443", nil); !errors.As(err, &private) || private.Addr != netip.MustParseAddr("10.0.0.1") {
		t.Errorf("10.0.0.1: %v", err)
	}
	if err := refuse("tcp6", "[::1]:443", nil); !errors.As(err, &private) {
		t.Errorf("::1: %v", err)
	}
	if err := refuse("tcp", "1.1.1.1:443", nil); err != nil {
		t.Errorf("1.1.1.1: %v", err)
	}
	if err := refuse("tcp", "not an address", nil); err == nil {
		t.Error("an unreadable address is taken")
	}
}
