// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package ical

import (
	"testing"
	"time"
)

// Every IANA name of the CLDR table resolves in the zone database Mailkern embeds, and each Windows name is there once.
func TestWindowsZoneTableResolves(t *testing.T) {
	if len(windowsZoneTable) < 100 {
		t.Fatalf("only %d zones", len(windowsZoneTable))
	}
	seen := map[string]bool{}
	for _, z := range windowsZoneTable {
		if seen[z[0]] {
			t.Errorf("%q twice", z[0])
		}
		seen[z[0]] = true
		if IANALocation(z[1]) == nil {
			t.Errorf("%q maps to %q, which does not resolve", z[0], z[1])
		}
		if WindowsZone(z[0]) != z[1] {
			t.Errorf("WindowsZone(%q) = %q", z[0], WindowsZone(z[0]))
		}
	}
}

func TestWindowsZone(t *testing.T) {
	for _, c := range [][2]string{
		{"W. Europe Standard Time", "Europe/Berlin"},
		{"Romance Standard Time", "Europe/Paris"},
		{"GMT Standard Time", "Europe/London"},
		{"Eastern Standard Time", "America/New_York"},
		{"Pacific Standard Time", "America/Los_Angeles"},
		{"AUS Eastern Standard Time", "Australia/Sydney"},
		{"UTC", "Etc/UTC"},
		{"w. europe standard time", ""},
		{"Europe/Berlin", ""},
		{"tzone://Microsoft/Custom", ""},
		{"", ""},
	} {
		name, want := c[0], c[1]
		if got := WindowsZone(name); got != want {
			t.Errorf("WindowsZone(%q) = %q, want %q", name, got, want)
		}
	}
	// The mapping keeps the rules: Berlin's summer time, by the Windows name.
	loc := IANALocation(WindowsZone("W. Europe Standard Time"))
	if _, off := time.Date(2026, 7, 1, 12, 0, 0, 0, loc).Zone(); off != 7200 {
		t.Errorf("offset in July: %d", off)
	}
	if CLDRRelease == "" {
		t.Error("no CLDR release named")
	}
}
