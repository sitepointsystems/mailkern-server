// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// SendAs (M8.2d): a shared mailbox's members, and "p" on a mailbox's Inbox; never "p" on another folder, the
// viewer's own mailbox, a shared mailbox as the viewer, an alias-like other address, an unknown mailbox or another
// tenant's; a right taken away counts at once.
func TestSendAs(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	projects := folder(t, st, boxOne, "Projects")

	if p, ok := svc.SendAs(boxTwo, "team@example.com"); !ok || p.Mailbox != boxTeam {
		t.Fatalf("a member: %v %v", p, ok)
	}
	if _, ok := svc.SendAs(boxTwo, "TEAM@Example.com"); !ok {
		t.Fatal("the address in another case")
	}
	for _, c := range []struct {
		name    string
		viewer  store.Mailbox
		address string
	}{
		{"not a member", boxThree, "team@example.com"},
		{"no grant", boxTwo, "one@example.com"},
		{"its own mailbox", boxTwo, "two@example.com"},
		{"a shared mailbox as viewer", boxTeam, "one@example.com"},
		{"another tenant's mailbox", boxTwo, "other@example.net"},
		{"from another tenant", boxOther, "team@example.com"},
		{"an unknown address", boxTwo, "nobody@example.com"},
		{"not an address", boxTwo, ""},
		{"an unknown viewer", store.Mailbox{Tenant: tenantA, ID: "77777777-7777-4777-8777-777777777777"}, "team@example.com"},
		{"no viewer", store.Mailbox{}, "team@example.com"},
	} {
		if p, ok := svc.SendAs(c.viewer, c.address); ok || p.Address != "" {
			t.Errorf("%s: %v %v", c.name, p, ok)
		}
	}

	// "p" on another folder is not enough; on the Inbox it is, with no other right
	if err := svc.Grant(boxOne, projects, "two@example.com", All&^Admin); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.SendAs(boxTwo, "one@example.com"); ok {
		t.Fatal("p on a folder that is not the Inbox")
	}
	if err := svc.Grant(boxOne, inbox, "two@example.com", Lookup|Read); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.SendAs(boxTwo, "one@example.com"); ok {
		t.Fatal("the Inbox without p")
	}
	if err := svc.Grant(boxOne, inbox, "two@example.com", Post); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.SendAs(boxTwo, "one@example.com"); !ok {
		t.Fatal("p on the Inbox")
	}
	if _, ok := svc.SendAs(boxThree, "one@example.com"); ok {
		t.Fatal("another grantee")
	}
	got := svc.SendAsOwners(boxTwo)
	if len(got) != 2 || got[0].Address != "one@example.com" || got[1].Address != "team@example.com" {
		t.Fatalf("owners: %v", got)
	}

	// revoked: at once
	if err := svc.Grant(boxOne, inbox, "two@example.com", Lookup); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.SendAs(boxTwo, "one@example.com"); ok {
		t.Fatal("after p was taken away")
	}
	if got := svc.SendAsOwners(boxTwo); len(got) != 1 || got[0].Address != "team@example.com" {
		t.Fatalf("owners after the revoke: %v", got)
	}
	if got := svc.SendAsOwners(boxOther); len(got) != 0 {
		t.Fatalf("another tenant: %v", got)
	}
}
