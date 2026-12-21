// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package ical

import "sync"

// Windows time zone names (#1697 S3a). Microsoft 365 names a zone by its Windows name ("W. Europe Standard Time"),
// which no IANA database knows. windowszones.go is the Unicode CLDR's mapping of each such name to the IANA zone
// that keeps the same rules (made by bin/windows-zones). It is used where Mailkern reads a Windows name itself,
// as the Microsoft 365 import does; a TZID in a stored object is still resolved by the order in tz.go.

var windowsZones = sync.OnceValue(func() map[string]string {
	m := make(map[string]string, len(windowsZoneTable))
	for _, z := range windowsZoneTable {
		m[z[0]] = z[1]
	}
	return m
})

// WindowsZone is the IANA name CLDR gives for a Windows time zone name, or "" for a name it does not know. The
// name is matched exactly, as Windows and Microsoft 365 write it.
func WindowsZone(name string) string { return windowsZones()[name] }
