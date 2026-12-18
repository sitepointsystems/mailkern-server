// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"errors"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Viewers are a shared mailbox's members and a mailbox's grantees, never the owner, a shared mailbox or another
// tenant's mailbox.
func TestViewers(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	if got := svc.Viewers(boxOne); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if got := svc.Viewers(boxTeam); len(got) != 1 || got[0] != boxTwo {
		t.Fatalf("members: %v", got)
	}
	if err := svc.Grant(boxOne, inbox, "three@example.com", Lookup); err != nil {
		t.Fatal(err)
	}
	if err := svc.Grant(boxOne, inbox, "two@example.com", Lookup|Read); err != nil {
		t.Fatal(err)
	}
	if got := svc.Viewers(boxOne); len(got) != 2 || got[0] != boxTwo || got[1] != boxThree {
		t.Fatalf("grantees: %v", got)
	}
	if got := svc.Viewers(store.Mailbox{Tenant: tenantA, ID: "77777777-7777-4777-8777-777777777777"}); got != nil {
		t.Fatalf("an unknown mailbox: %v", got)
	}
}

// Inherit gives a new folder its parent's grants, in one write that is kept; a parent without grants leaves it
// without, and folders that are not there are refused.
func TestInherit(t *testing.T) {
	root := t.TempDir()
	svc, st, _ := newService(t, root)
	parent := folder(t, st, boxOne, "Projects")
	child := folder(t, st, boxOne, "Projects/Alpha")
	bare := folder(t, st, boxOne, "Other")
	other := folder(t, st, boxOne, "Other/Sub")
	if err := svc.Grant(boxOne, parent, "two@example.com", Lookup|Read|CreateSub); err != nil {
		t.Fatal(err)
	}
	if err := svc.Inherit(boxOne, parent, child); err != nil {
		t.Fatal(err)
	}
	if r := svc.Rights(boxTwo, boxOne, child); r.String() != "lrk" {
		t.Fatalf("inherited %q", r)
	}
	if err := svc.Inherit(boxOne, bare, other); err != nil {
		t.Fatal(err)
	}
	if g := svc.Grants(boxOne, other); len(g) != 0 {
		t.Fatalf("from a parent without grants: %v", g)
	}
	if err := svc.Inherit(boxOne, parent, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, store.ErrNoFolder) {
		t.Fatalf("%v", err)
	}
	if err := svc.Inherit(store.Mailbox{Tenant: tenantA, ID: "77777777-7777-4777-8777-777777777777"}, parent, child); !errors.Is(err, ErrNoPrincipal) {
		t.Fatalf("%v", err)
	}
	svc2, _, _ := newService(t, root)
	if r := svc2.Rights(boxTwo, boxOne, child); r.String() != "lrk" {
		t.Fatalf("after a restart %q", r)
	}
}
