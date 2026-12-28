// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A shared mailbox imported by two of its addresses (#2219): Microsoft gives nothing that says they are one mailbox,
// so its messages are known by their Message-ID, the time they were received and their folder.

const (
	aliasAddress = "info@source.example"
	familyName   = "microsoft365:shared"
)

// familyEnv is a shared mailbox that answers at two addresses. One message has no Message-ID.
func familyEnv(t *testing.T) *env {
	t.Helper()
	v := sharedEnv(t)
	v.g.sharedAlias = aliasAddress
	v.g.folder("AAMk-receipts").messages = []fakeMessage{{id: "AAMk-r1", received: "2024-06-01T00:00:00Z", noID: true}}
	return v
}

// by imports the mailbox by one of its addresses; family is "" for an import as it was before the family's log.
func (v *env) by(t *testing.T, into store.Mailbox, address, family string) migrate.Progress {
	t.Helper()
	p, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: into, Origin: "microsoft365:shared:" + address, Family: family,
		Source: v.sharedAt(t, address), CatchUp: true})
	if err != nil || p.State != migrate.StateFinished || p.Errors != 0 {
		t.Fatalf("by %s: %+v %v", address, p, err)
	}
	return p
}

func (v *env) holds(t *testing.T, into store.Mailbox) int {
	t.Helper()
	h, err := v.st.Open(into)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, fi := range h.Folders() {
		msgs, err := h.Messages(fi.ID)
		if err != nil {
			t.Fatal(err)
		}
		n += len(msgs)
	}
	return n
}

func (v *env) arrives(id string) {
	inbox := v.g.folder("AAMk-inbox")
	inbox.messages = append(inbox.messages, fakeMessage{id: id, received: "2024-07-01T00:00:00Z"})
}

// The standard mailbox has 7 messages: 4 with a Message-ID and a received time, 3 without a time; here one more
// without a Message-ID. Only the 4 can be known again.
const (
	allMessages = 8
	unknowable  = 4
)

func TestASecondAddressBringsOnlyWhatIsNew(t *testing.T) {
	for _, order := range [][2]string{{sharedAddress, aliasAddress}, {aliasAddress, sharedAddress}} {
		v := familyEnv(t)
		v.by(t, mb, order[0], familyName)
		if got := v.holds(t, mb); got != allMessages {
			t.Fatalf("the first import: %d messages", got)
		}
		downloads := v.g.downloads
		v.arrives("AAMk-new")
		v.by(t, mb, order[1], familyName)
		if got := v.count(t, "INBOX"); got != 4 {
			t.Errorf("by %s after %s: INBOX holds %d, want 4", order[1], order[0], got)
		}
		if got := v.holds(t, mb); got != allMessages+1+unknowable {
			t.Errorf("by %s after %s: %d messages", order[1], order[0], got)
		}
		if got := v.g.downloads - downloads; got != 1+unknowable {
			t.Errorf("%d messages were downloaded, want only the new and the unknown", got)
		}
		// back to the first address: it leaves what the second brought, and brings what came since
		v.arrives("AAMk-newer")
		v.by(t, mb, order[0], familyName)
		v.by(t, mb, order[1], familyName)
		if got := v.count(t, "INBOX"); got != 5 {
			t.Errorf("after both caught up: INBOX holds %d, want 5", got)
		}
	}
}

// An import from before the family's log: its messages are read from the mailbox, once.
func TestASecondAddressKnowsAnImportFromBefore(t *testing.T) {
	for _, old := range []bool{false, true} { // true: the listings say no Message-ID, so the message itself does
		v := familyEnv(t)
		v.g.oldListing = old
		v.by(t, mb, sharedAddress, "")
		v.arrives("AAMk-new")
		v.by(t, mb, aliasAddress, familyName)
		if got := v.count(t, "INBOX"); got != 4 {
			t.Errorf("old listing %v: INBOX holds %d, want 4", old, got)
		}
		v.by(t, mb, sharedAddress, familyName)
		if got := v.count(t, "INBOX"); got != 4 {
			t.Errorf("old listing %v, the first address again: INBOX holds %d, want 4", old, got)
		}
	}
	// the person's own mailbox before it is not of the family: it comes over beside it, as it did
	v := familyEnv(t)
	v.g.shared = ""
	if _, err := v.e.Run(ctx, migrate.Job{ID: "mim_TEST", Mailbox: mb, Origin: origin, Source: v.source(t)}); err != nil {
		t.Fatal(err)
	}
	v.g.shared = sharedAddress
	v.g.refresh = testRefresh
	v.by(t, mb, sharedAddress, familyName)
	if got := v.count(t, "INBOX"); got != 6 {
		t.Errorf("beside the person's own mailbox: INBOX holds %d, want 6", got)
	}
}

// RIGHT-2: what was imported into one mailbox says nothing of another, of the same tenant or not.
func TestAFamilyStaysInItsMailbox(t *testing.T) {
	v := familyEnv(t)
	v.by(t, mb, sharedAddress, familyName)
	for _, other := range []store.Mailbox{
		{Tenant: mb.Tenant, ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"},
		{Tenant: "22222222-2222-4222-8222-222222222222", ID: mb.ID},
	} {
		v.by(t, other, aliasAddress, familyName)
		if got := v.holds(t, other); got != allMessages {
			t.Errorf("%+v holds %d messages, want %d", other, got, allMessages)
		}
	}
}

func TestOfFamily(t *testing.T) {
	src := sharedEnv(t).src
	base := src.c.cfg.Graph
	for cursor, want := range map[string]bool{
		base + "/users/support@source.example/mailFolders/x/messages/delta?$deltatoken=1": true,
		base + "/users('0000')/mailFolders('x')/messages/delta?$deltatoken=1":             true,
		base + "/me/mailFolders/x/messages/delta?$deltatoken=/users/":                     false,
		"https://elsewhere.example/v1.0/users/x":                                          false,
		"12:34":                                                                           false,
		"":                                                                                false,
	} {
		if got := src.OfFamily(cursor); got != want {
			t.Errorf("%q: %v", cursor, got)
		}
	}
}
