// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// boxNewTwo is a mailbox made after boxTwo was deleted, with boxTwo's address and a store id of its own, as the
// control plane makes it (MailboxService::create gives every new mailbox a new store id).
var boxNewTwo = store.Mailbox{Tenant: tenantA, ID: "77777777-7777-4777-8777-777777777777"}

// listDir is a directory of the principals in list, which a test changes as mailboxes are deleted, made and
// restored. down: the directory cannot list a tenant now, as the control plane when it cannot be reached.
type listDir struct {
	list []Principal
	down bool
}

func (d *listDir) Principal(a string) (Principal, bool) {
	i := slices.IndexFunc(d.list, func(p Principal) bool { return p.Address == a })
	if i < 0 {
		return Principal{}, false
	}
	return d.list[i], true
}

func (d *listDir) PrincipalIn(tenant, a string) (Principal, bool) {
	p, ok := d.Principal(a)
	if !ok || p.Mailbox.Tenant != tenant {
		return Principal{}, false
	}
	return p, true
}

func (d *listDir) PrincipalOf(mb store.Mailbox) (Principal, bool) {
	i := slices.IndexFunc(d.list, func(p Principal) bool { return p.Mailbox == mb })
	if i < 0 {
		return Principal{}, false
	}
	return d.list[i], true
}

func (d *listDir) Principals(tenant string) []Principal {
	if d.down {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(d.list), func(p Principal) bool { return p.Mailbox.Tenant != tenant })
}

// reused is the principals after boxTwo was deleted and a new mailbox was made at its address. The new one is no
// member of the team: membership is the control plane's, given to a mailbox, and the new one was given none.
func reused() []Principal {
	var out []Principal
	for _, p := range principal {
		switch p.Mailbox {
		case boxTwo:
		case boxTeam:
			p.Members = nil
			out = append(out, p)
		default:
			out = append(out, p)
		}
	}
	return append(out, Principal{Address: "two@example.com", Mailbox: boxNewTwo})
}

// TestANewMailboxAtADeletedOnesAddressInheritsNothing (#1325): a folder shared with a mailbox that is deleted
// afterwards gives nothing to a new mailbox made later at the same address, which is another mailbox (another
// store id) and so another person.
func TestANewMailboxAtADeletedOnesAddressInheritsNothing(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	before, err := New(st, fakeDir{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	inbox := folder(t, st, boxOne, "INBOX")
	if err := before.Grant(boxOne, inbox, "two@example.com", All); err != nil {
		t.Fatal(err)
	}
	if r := before.Rights(boxTwo, boxOne, inbox); r != All {
		t.Fatalf("the first mailbox's right %q", r)
	}

	// two's mailbox is deleted and a new one is made at its address; mk-mail reads the grants again (a restart, or a
	// service whose directory has changed: the answer is the same).
	after, err := New(st, &listDir{list: reused()}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if r := after.Rights(boxNewTwo, boxOne, inbox); r != 0 {
		t.Errorf("the new mailbox at the deleted one's address has %q on a folder shared with the deleted one", r)
	}
	if got := after.Owners(boxNewTwo); len(got) != 0 {
		t.Errorf("the new mailbox has owners: %v", got)
	}
	if _, ok := after.SendAs(boxNewTwo, "one@example.com"); ok {
		t.Errorf("the new mailbox may send as a mailbox that shared with the deleted one")
	}
	if got := after.Viewers(boxOne); slices.Contains(got, boxNewTwo) {
		t.Errorf("the new mailbox is woken as a viewer of the deleted one's owner: %v", got)
	}
	if g := after.Grants(boxOne, inbox); len(g) != 0 {
		t.Errorf("the folder lists %v", g)
	}
}

// TestARestoredMailboxHasOnlyItsOwnGrants: two's mailbox is deleted, a new one at its address is given a right of
// its own, the new one is deleted and the old one restored: the old one has what was shared with it, and nothing of
// what was shared with the new one; the new one, while it was there, had only its own.
func TestARestoredMailboxHasOnlyItsOwnGrants(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	dir := &listDir{list: slices.Clone(principal)}
	svc, err := New(st, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	inbox, drafts := folder(t, st, boxOne, "INBOX"), folder(t, st, boxOne, "Drafts")
	if err := svc.Grant(boxOne, inbox, "two@example.com", Lookup|Read); err != nil {
		t.Fatal(err)
	}

	dir.list = reused()
	if err := svc.Grant(boxOne, drafts, "two@example.com", Lookup|Read|Seen); err != nil {
		t.Fatal(err)
	}
	if r := svc.Rights(boxNewTwo, boxOne, inbox); r != 0 {
		t.Fatalf("the new mailbox has %q on the old one's folder", r)
	}
	if r := svc.Rights(boxNewTwo, boxOne, drafts); r != Lookup|Read|Seen {
		t.Fatalf("the new mailbox's own right %q", r)
	}
	if g := svc.Grants(boxOne, drafts); len(g) != 1 || g["two@example.com"] != Lookup|Read|Seen {
		t.Fatalf("drafts grants %v", g)
	}

	dir.list = slices.Clone(principal) // the new one deleted, the old one restored with its store id
	for _, s := range []*Service{svc, mustNew(t, st, dir)} {
		if r := s.Rights(boxTwo, boxOne, inbox); r != Lookup|Read {
			t.Fatalf("the restored mailbox's right %q", r)
		}
		if r := s.Rights(boxTwo, boxOne, drafts); r != 0 {
			t.Fatalf("the restored mailbox has the new one's right %q", r)
		}
		if g := s.Grants(boxOne, drafts); len(g) != 0 {
			t.Fatalf("drafts grants after the restore %v", g)
		}
		if got := s.Owners(boxTwo); !slices.ContainsFunc(got, func(p Principal) bool { return p.Mailbox == boxOne }) {
			t.Fatalf("the restored mailbox's owners %v", got)
		}
	}
}

func mustNew(t *testing.T, st *store.Store, dir Directory) *Service {
	t.Helper()
	svc, err := New(st, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return svc
}
