// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package spam

// MaxSubjectTag is the longest subject tag a tenant may set (#1555).
const MaxSubjectTag = 32

// ValidSubjectTag reports whether tag can be put in front of a Subject (#1555): 1 to MaxSubjectTag printable ASCII
// characters, without a space at either end. So it never needs encoding and never breaks the field. The control
// plane holds the tenant's tag to the same rule.
func ValidSubjectTag(tag string) bool {
	if tag == "" || len(tag) > MaxSubjectTag || tag[0] == ' ' || tag[len(tag)-1] == ' ' {
		return false
	}
	for i := 0; i < len(tag); i++ {
		if tag[i] < 0x20 || tag[i] > 0x7e {
			return false
		}
	}
	return true
}
