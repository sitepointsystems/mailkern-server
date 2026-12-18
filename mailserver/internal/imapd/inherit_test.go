// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"testing"
)

// A folder made below another mailbox's folder has that folder's grants (RFC 4314, 5.1.1), so whoever made it sees
// it and its rights there are the parent's; a folder the owner makes keeps none.
func TestCreateInAnotherMailboxInheritsTheGrants(t *testing.T) {
	srv := newSharedServer(t)
	one := loggedIn(t, srv)
	one.ok("CREATE Projects")
	one.ok("SETACL Projects " + userTwo + " lrk")
	one.ok("CREATE Projects/Own")

	two := loggedInAs(t, srv, userTwo, passTwo)
	two.ok(`CREATE "Other Users/one@example.com/Projects/Made"`)
	if u := two.ok(`MYRIGHTS "Other Users/one@example.com/Projects/Made"`); !contains(u, `* MYRIGHTS "Other Users/one@example.com/Projects/Made" "lrk"`) {
		t.Fatalf("%q", u)
	}
	if u := one.ok("GETACL Projects/Made"); !contains(u, `* ACL "Projects/Made" "one@example.com" "lrswipkxtea" "two@example.com" "lrk"`) {
		t.Fatalf("%q", u)
	}
	if u := one.ok("GETACL Projects/Own"); !contains(u, `* ACL "Projects/Own" "one@example.com" "lrswipkxtea"`) {
		t.Fatalf("%q", u)
	}
	two.expect(`SELECT "Other Users/one@example.com/Projects/Own"`, "NO [NONEXISTENT]")
}
