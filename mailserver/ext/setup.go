// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package ext

import (
	"fmt"
	"strings"
)

// API 1.2 (#1427 S5): what the control plane offers people for an extension, and what an extension takes over from
// the time before it was one.
//
// The control plane knows no extension by name. It reads each started extension's manifest from
// GET /internal/v1/extensions, and for the parts of Setup an extension declares it shows a list or answers a client,
// asking the extension through the internal calls of the same names. Each call is a POST of one JSON object with the
// mailbox's store ids, "tenant" and "mailbox", and the call's own fields:
//
//   - "devices" and "remove" (Setup.Devices): the devices a mailbox has, and removing one ("device": its id).
//     "devices" answers {"devices":[{"id":..., ...}]}, each device an object with the fields Setup.Devices.Fields
//     names: a string for a field of kind "text", Unix seconds (0 for never) for "time", a boolean for "flag".
//     "remove" answers 200, or 404 for a device it does not have. Ids are 1 to 32 lower-case letters and digits.
//   - "autodiscover" (Setup.Autodiscover): an Autodiscover request for an address whose mailbox has one of the
//     extension's protocols turned on, with "address" and "host" (the client host name the control plane serves) and
//     "schema" for an XML request of one of Schemas, or "protocol" for a JSON one of Protocols. The extension answers
//     {"content_type":..., "body":...}: the reply as it goes to the client, "application/xml" or "application/json".
//   - "profile" (Setup.Profiles): an Apple configuration profile payload for one of the kinds, with "address",
//     "host", "username" and "kind". The extension answers {"payload":{...}}: one payload dictionary of string,
//     boolean and integer values, without a password and without PayloadUUID, PayloadIdentifier or PayloadVersion,
//     which the control plane sets. It adds the password under PasswordKey, wraps the payload in the profile, and
//     signs and serves it.
type Setup struct {
	// Devices is the device list, or nil for none.
	Devices *Devices `json:"devices,omitempty"`
	// Autodiscover is what the extension answers of Autodiscover, or nil for nothing.
	Autodiscover *Autodiscover `json:"autodiscover,omitempty"`
	// Profiles are the Apple profile kinds it builds; none for none.
	Profiles []ProfileKind `json:"profiles,omitempty"`
}

// Devices is how the control plane shows an extension's devices.
type Devices struct {
	// Title heads the list, such as "Phones and tablets".
	Title string `json:"title"`
	// Help is a sentence under it; empty for none.
	Help string `json:"help"`
	// Removed is the sentence that confirms a removal, such as "The phone has to set the account up again."
	Removed string `json:"removed"`
	// Fields are the columns, in order. The device's "id" is always there and is not among them.
	Fields []DeviceField `json:"fields"`
}

// DeviceField is one column of the device list.
type DeviceField struct {
	// Key is the field's name in a device object (ValidKey, with "_" allowed as well as "-").
	Key string `json:"key"`
	// Label is its heading.
	Label string `json:"label"`
	// Kind is "text", "time" or "flag".
	Kind string `json:"kind"`
}

// Autodiscover is what an extension answers of Autodiscover.
type Autodiscover struct {
	// Schemas are the response schemas of XML Autodiscover requests it answers (absolute http or https URIs).
	Schemas []string `json:"schemas"`
	// Protocols are the protocols of JSON Autodiscover requests it answers (letters and digits).
	Protocols []string `json:"protocols"`
}

// ProfileKind is an Apple profile kind an extension builds.
type ProfileKind struct {
	// Kind is its name (ValidName), the value of the set-up page's profile kind.
	Kind string `json:"kind"`
	// Label is its name for people, and Sentence what it sets up, in words ("one account with mail, ...").
	Label    string `json:"label"`
	Sentence string `json:"sentence"`
	// Protocol is the extension's protocol a mailbox must have turned on for the kind.
	Protocol string `json:"protocol"`
	// PasswordKey is the payload key the control plane puts the password under, such as "Password".
	PasswordKey string `json:"password_key"`
	// Platforms lists the Apple platforms the kind is for, such as ["ios"]; empty for every platform.
	Platforms []string `json:"platforms"`
}

// Legacy is what an extension may implement as well, when it takes over what the core kept for it before it was an
// extension (API 1.2), so nothing has to be set up again.
type Legacy interface {
	// LegacySettings names, for keys of the extension's settings namespace, the mailbox setting the core kept each
	// under: a name of a setting's form (a lower-case letter, then lower-case letters, digits and hyphens) that is not
	// one of the core's own and does not begin "ext-". The core reads and writes the key there, and backs it up.
	LegacySettings() map[string]string
	// LegacyKey reports that Host.Key is the core's secret itself, as the core keyed what it handed out for the
	// extension before. Every other extension's key is derived from the secret and its name.
	LegacyKey() bool
}

// The internal calls a Setup part is answered through.
const (
	CallDevices      = "devices"
	CallRemove       = "remove"
	CallAutodiscover = "autodiscover"
	CallProfile      = "profile"
)

// checkSetup reports the first thing in m.Setup that is not valid, or that needs an internal call or a protocol m
// does not declare.
func checkSetup(m Manifest) error {
	s := m.Setup
	if s == nil {
		return nil
	}
	calls := func(names ...string) error {
		for _, c := range names {
			if !contains(m.Internal, c) {
				return fmt.Errorf("%w: the setup of %s needs the internal call %q", ErrInvalid, m.Name, c)
			}
		}
		return nil
	}
	text := func(s string, max int, empty bool) bool { return (empty || s != "") && len(s) <= max && printable(s) }
	if d := s.Devices; d != nil {
		if err := calls(CallDevices, CallRemove); err != nil {
			return err
		}
		if !text(d.Title, 64, false) || !text(d.Help, 500, true) || !text(d.Removed, 500, true) || len(d.Fields) == 0 || len(d.Fields) > 12 {
			return fmt.Errorf("%w: the device list of %s", ErrInvalid, m.Name)
		}
		seen := map[string]bool{"id": true}
		for _, f := range d.Fields {
			if !validFieldKey(f.Key) || seen[f.Key] || !text(f.Label, 64, false) || !contains([]string{"text", "time", "flag"}, f.Kind) {
				return fmt.Errorf("%w: the device field %q of %s", ErrInvalid, f.Key, m.Name)
			}
			seen[f.Key] = true
		}
	}
	if a := s.Autodiscover; a != nil {
		if err := calls(CallAutodiscover); err != nil {
			return err
		}
		if len(a.Schemas)+len(a.Protocols) == 0 || len(a.Schemas) > 8 || len(a.Protocols) > 8 {
			return fmt.Errorf("%w: the autodiscover of %s", ErrInvalid, m.Name)
		}
		for _, u := range a.Schemas {
			if len(u) > 200 || !(strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) || strings.ContainsAny(u, " \"'<>&") || !printable(u) {
				return fmt.Errorf("%w: the autodiscover schema %q of %s", ErrInvalid, u, m.Name)
			}
		}
		for _, p := range a.Protocols {
			if !alnum(p, 32) {
				return fmt.Errorf("%w: the autodiscover protocol %q of %s", ErrInvalid, p, m.Name)
			}
		}
	}
	if len(s.Profiles) > 0 {
		if err := calls(CallProfile); err != nil {
			return err
		}
	}
	kinds := map[string]bool{}
	for _, k := range s.Profiles {
		declared := false
		for _, p := range m.Protocols {
			declared = declared || p.Name == k.Protocol
		}
		switch {
		case !ValidName(k.Kind) || kinds[k.Kind] || k.Kind == "separate":
			return fmt.Errorf("%w: the profile kind %q of %s", ErrInvalid, k.Kind, m.Name)
		case !declared:
			return fmt.Errorf("%w: the profile kind %q of %s needs a protocol it declares", ErrInvalid, k.Kind, m.Name)
		case !text(k.Label, 64, false) || !text(k.Sentence, 200, false) || !alnum(k.PasswordKey, 64) || len(k.Platforms) > 4:
			return fmt.Errorf("%w: the profile kind %q of %s", ErrInvalid, k.Kind, m.Name)
		}
		for _, p := range k.Platforms {
			if !contains([]string{"ios", "ipados", "macos", "visionos"}, p) {
				return fmt.Errorf("%w: the platform %q of the profile kind %q of %s", ErrInvalid, p, k.Kind, m.Name)
			}
		}
		kinds[k.Kind] = true
	}
	return nil
}

// validFieldKey: a lower-case letter, then up to 31 lower-case letters, digits and underscores.
func validFieldKey(s string) bool {
	if len(s) == 0 || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// alnum: 1 to max ASCII letters and digits.
func alnum(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// ValidLegacySetting reports whether name may be a setting Legacy.LegacySettings names: a lower-case letter, then up
// to 31 lower-case letters, digits and hyphens, not beginning "ext-". Whether it is one of the core's own is the
// store's to say.
func ValidLegacySetting(name string) bool {
	if len(name) == 0 || len(name) > 32 || name[0] < 'a' || name[0] > 'z' || strings.HasPrefix(name, "ext-") {
		return false
	}
	return ValidKey(name)
}
