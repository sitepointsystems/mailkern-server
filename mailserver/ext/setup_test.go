// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package ext

import (
	"errors"
	"testing"
)

func setupManifest() Manifest {
	m := validManifest()
	m.Internal = []string{CallDevices, CallRemove, CallAutodiscover, CallProfile}
	m.Setup = &Setup{
		Devices: &Devices{Title: "Devices", Help: "The devices.", Removed: "Removed.",
			Fields: []DeviceField{{Key: "name", Label: "Name", Kind: "text"}, {Key: "last_seen", Label: "Last seen", Kind: "time"}, {Key: "set_up", Label: "Set up", Kind: "flag"}}},
		Autodiscover: &Autodiscover{Schemas: []string{"http://schemas.example.com/sample/2006"}, Protocols: []string{"Sample"}},
		Profiles:     []ProfileKind{{Kind: "sample", Label: "One account", Sentence: "one account", Protocol: "sampleproto", PasswordKey: "Password", Platforms: []string{"ios"}}},
	}
	return m
}

// A manifest's set-up parts (API 1.2) are held to their forms, and each needs the internal calls it is answered
// through and, for a profile kind, a protocol of the same manifest.
func TestCheckSetup(t *testing.T) {
	if err := CheckManifest(setupManifest()); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Manifest){
		"devices without the call":     func(m *Manifest) { m.Internal = []string{CallDevices, CallAutodiscover, CallProfile} },
		"autodiscover without a call":  func(m *Manifest) { m.Internal = []string{CallDevices, CallRemove, CallProfile} },
		"profiles without the call":    func(m *Manifest) { m.Internal = []string{CallDevices, CallRemove, CallAutodiscover} },
		"no device title":              func(m *Manifest) { m.Setup.Devices.Title = "" },
		"no device fields":             func(m *Manifest) { m.Setup.Devices.Fields = nil },
		"a field named id":             func(m *Manifest) { m.Setup.Devices.Fields[0].Key = "id" },
		"a field twice":                func(m *Manifest) { m.Setup.Devices.Fields[1].Key = "name" },
		"a field of another kind":      func(m *Manifest) { m.Setup.Devices.Fields[0].Kind = "html" },
		"an upper-case field":          func(m *Manifest) { m.Setup.Devices.Fields[0].Key = "Name" },
		"a control character":          func(m *Manifest) { m.Setup.Devices.Help = "a\x01b" },
		"a schema that is no URI":      func(m *Manifest) { m.Setup.Autodiscover.Schemas = []string{"sample"} },
		"a schema with a quote":        func(m *Manifest) { m.Setup.Autodiscover.Schemas = []string{`http://x/"a`} },
		"a protocol with a space":      func(m *Manifest) { m.Setup.Autodiscover.Protocols = []string{"Sam ple"} },
		"autodiscover of nothing":      func(m *Manifest) { m.Setup.Autodiscover.Schemas, m.Setup.Autodiscover.Protocols = nil, nil },
		"a kind of no declared proto":  func(m *Manifest) { m.Setup.Profiles[0].Protocol = "imap" },
		"the core's kind":              func(m *Manifest) { m.Setup.Profiles[0].Kind = "separate" },
		"a kind twice":                 func(m *Manifest) { m.Setup.Profiles = append(m.Setup.Profiles, m.Setup.Profiles[0]) },
		"no password key":              func(m *Manifest) { m.Setup.Profiles[0].PasswordKey = "" },
		"a platform Apple has not":     func(m *Manifest) { m.Setup.Profiles[0].Platforms = []string{"android"} },
		"a password key with a symbol": func(m *Manifest) { m.Setup.Profiles[0].PasswordKey = "Pass-word" },
	}
	for name, f := range bad {
		m := setupManifest()
		f(&m)
		if err := CheckManifest(m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidLegacySetting(t *testing.T) {
	for _, ok := range []string{"oldsync", "a", "old-state2"} {
		if !ValidLegacySetting(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "ext-old", "Old", "1old", "old_sync", "a/b", "../x", "abcdefghijabcdefghijabcdefghijabc"} {
		if ValidLegacySetting(bad) {
			t.Errorf("%q taken", bad)
		}
	}
}
