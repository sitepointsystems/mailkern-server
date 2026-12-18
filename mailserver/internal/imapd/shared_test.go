// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	userTeam    = "team@example.com"
	mailboxTeam = "66666666-6666-4666-8666-666666666666"
	otherTenant = "99999999-9999-4999-8999-999999999999"
	mailboxElse = "77777777-7777-4777-8777-777777777777"
)

// sharedDir knows one@ and two@, the shared mailbox team@ with one@ as its member, and a mailbox of another
// tenant.
type sharedDir struct{}

var sharedPrincipals = []acl.Principal{
	{Address: userOne, Mailbox: store.Mailbox{Tenant: tenantStore, ID: mailboxOne}},
	{Address: userTeam, Mailbox: store.Mailbox{Tenant: tenantStore, ID: mailboxTeam}, Shared: true, Members: []string{userOne}},
	{Address: userTwo, Mailbox: store.Mailbox{Tenant: tenantStore, ID: mailboxTwo}},
	{Address: "else@example.org", Mailbox: store.Mailbox{Tenant: otherTenant, ID: mailboxElse}},
}

func (sharedDir) Principal(a string) (acl.Principal, bool) {
	i := slices.IndexFunc(sharedPrincipals, func(p acl.Principal) bool { return p.Address == a })
	if i < 0 {
		return acl.Principal{}, false
	}
	return sharedPrincipals[i], true
}

func (d sharedDir) PrincipalIn(tenant, a string) (acl.Principal, bool) {
	p, ok := d.Principal(a)
	if !ok || p.Mailbox.Tenant != tenant {
		return acl.Principal{}, false
	}
	return p, true
}

func (sharedDir) PrincipalOf(mb store.Mailbox) (acl.Principal, bool) {
	i := slices.IndexFunc(sharedPrincipals, func(p acl.Principal) bool { return p.Mailbox == mb })
	if i < 0 {
		return acl.Principal{}, false
	}
	return sharedPrincipals[i], true
}

func (sharedDir) Principals(tenant string) []acl.Principal {
	var out []acl.Principal
	for _, p := range sharedPrincipals {
		if p.Mailbox.Tenant == tenant {
			out = append(out, p)
		}
	}
	return out
}

// newSharedServer is newTestServer with sharing on.
func newSharedServer(t *testing.T) *testServer {
	t.Helper()
	srv := newTestServer(t, nil)
	svc, err := acl.New(srv.store, sharedDir{}, slog.New(slog.NewJSONHandler(srv.logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetSharing(svc)
	return srv
}

// loggedInAs is greeted plus a LOGIN.
func loggedInAs(t *testing.T, srv *testServer, user, pass string) *client {
	t.Helper()
	c, _ := greeted(t, srv)
	c.ok("LOGIN " + user + " " + pass)
	return c
}

func TestSharingOffKeepsTheOldAnswers(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	if u := c.ok("CAPABILITY"); strings.Contains(u[0], "ACL") {
		t.Fatalf("ACL without sharing: %s", u[0])
	}
	if u := c.ok("NAMESPACE"); !contains(u, `* NAMESPACE (("" "/")) NIL NIL`) {
		t.Fatalf("%q", u)
	}
	c.expect("MYRIGHTS INBOX", "BAD")
}

func TestDelegationOverACL(t *testing.T) {
	srv := newSharedServer(t)
	srv.deliver(t, "INBOX", 0)
	one := loggedIn(t, srv)
	if u := one.ok("CAPABILITY"); !strings.Contains(u[0], " ACL RIGHTS=texk") {
		t.Fatalf("CAPABILITY %s", u[0])
	}
	if u := one.ok("NAMESPACE"); !contains(u, `* NAMESPACE (("" "/")) (("Other Users/" "/")) (("Shared Folders/" "/"))`) {
		t.Fatalf("%q", u)
	}
	if u := one.ok("MYRIGHTS INBOX"); !contains(u, `* MYRIGHTS "INBOX" "lrswipkxtea"`) {
		t.Fatalf("%q", u)
	}
	one.ok("SETACL INBOX " + userTwo + " lr")
	if u := one.ok("GETACL INBOX"); !contains(u, `* ACL "INBOX" "one@example.com" "lrswipkxtea" "two@example.com" "lr"`) {
		t.Fatalf("%q", u)
	}
	if u := one.ok("LISTRIGHTS INBOX " + userTwo); !contains(u, `* LISTRIGHTS "INBOX" "two@example.com" "" l r s w i p k x t e a`) {
		t.Fatalf("%q", u)
	}
	if u := one.ok("LISTRIGHTS INBOX " + userOne); !contains(u, `* LISTRIGHTS "INBOX" "one@example.com" "lrswipkxtea"`) {
		t.Fatalf("%q", u)
	}

	two := loggedInAs(t, srv, userTwo, passTwo)
	u := two.ok(`LIST "" "*"`)
	for _, want := range []string{
		`* LIST (\Noselect \HasChildren) "/" "Other Users"`,
		`* LIST (\Noselect \HasChildren) "/" "Other Users/one@example.com"`,
		`* LIST (\HasNoChildren) "/" "Other Users/one@example.com/INBOX"`,
	} {
		if !contains(u, want) {
			t.Errorf("LIST lacks %s: %q", want, u)
		}
	}
	for _, l := range u {
		if strings.Contains(l, "one@example.com/Sent") || strings.Contains(l, "Shared Folders") {
			t.Errorf("LIST shows %s", l)
		}
	}
	if u := two.ok(`STATUS "Other Users/one@example.com/INBOX" (MESSAGES UNSEEN)`); !contains(u, `* STATUS "Other Users/one@example.com/INBOX" (MESSAGES 1 UNSEEN 1)`) {
		t.Fatalf("%q", u)
	}
	two.expect(`SELECT "Other Users/one@example.com/Sent"`, "NO [NONEXISTENT]")
	u = two.expect(`SELECT "Other Users/one@example.com/INBOX"`, "OK [READ-ONLY]")
	if !contains(u, "* 1 EXISTS") {
		t.Fatalf("%q", u)
	}
	// Reading does not set \Seen without "s".
	two.ok("FETCH 1 (BODY[TEXT])")
	if msgs, _ := folderMessages(t, srv, "INBOX"); msgs[0].Flags&store.FlagSeen != 0 {
		t.Fatal("a read without s set \\Seen")
	}
	two.expect("STORE 1 +FLAGS (\\Seen)", "NO")
	two.expect("EXPUNGE", "NO")
	two.expect("GETACL INBOX", "OK") // its own INBOX
	two.expect(`GETACL "Other Users/one@example.com/INBOX"`, "NO [NOPERM]")
	two.expect(`SETACL "Other Users/one@example.com/INBOX" two@example.com lrswipkxtea`, "NO [NOPERM]")
	if u := two.ok(`MYRIGHTS "Other Users/one@example.com/INBOX"`); !contains(u, `* MYRIGHTS "Other Users/one@example.com/INBOX" "lr"`) {
		t.Fatalf("%q", u)
	}
	msg := "Subject: x\r\n\r\ny\r\n"
	two.send("p1 APPEND \"Other Users/one@example.com/INBOX\" {" + itoa(len(msg)) + "}\r\n")
	if l := two.line(); !strings.HasPrefix(l, "p1 NO [NOPERM]") {
		t.Fatalf("APPEND without i: %q", l)
	}

	// More rights, read at the next command.
	one.ok("SETACL INBOX " + userTwo + " +sw")
	if u := two.expect(`SELECT "Other Users/one@example.com/INBOX"`, "OK [READ-WRITE]"); !slices.ContainsFunc(u, func(l string) bool {
		return strings.HasPrefix(l, `* OK [PERMANENTFLAGS (\Answered \Flagged \Seen \Draft \*)]`)
	}) {
		t.Fatalf("%q", u)
	}
	two.ok("STORE 1 +FLAGS (\\Seen \\Flagged)")
	two.expect("STORE 1 +FLAGS (\\Deleted)", "NO [NOPERM]")
	if msgs, _ := folderMessages(t, srv, "INBOX"); msgs[0].Flags&(store.FlagSeen|store.FlagFlagged) != store.FlagSeen|store.FlagFlagged {
		t.Fatalf("flags %v", msgs[0].Flags)
	}
	one.ok("SETACL INBOX " + userTwo + " -w")
	if u := one.ok("GETACL INBOX"); !contains(u, `* ACL "INBOX" "one@example.com" "lrswipkxtea" "two@example.com" "lrs"`) {
		t.Fatalf("%q", u)
	}

	// Taken away: the next command of the open session is refused, and the folder is gone from its view.
	one.ok("DELETEACL INBOX " + userTwo)
	two.expect("FETCH 1 (FLAGS)", "NO [NOPERM]")
	srv.deliver(t, "INBOX", 0)
	if u := two.ok("NOOP"); len(u) != 0 {
		t.Fatalf("NOOP after the revoke tells %q", u)
	}
	two.ok("CLOSE")
	two.expect(`SELECT "Other Users/one@example.com/INBOX"`, "NO [NONEXISTENT]")
	if u := two.ok(`LIST "" "*"`); slices.ContainsFunc(u, func(l string) bool { return strings.Contains(l, "Other Users") }) {
		t.Fatalf("LIST after the revoke: %q", u)
	}
}

func TestACLRefusals(t *testing.T) {
	srv := newSharedServer(t)
	one := loggedIn(t, srv)
	one.expect("SETACL INBOX "+userTwo+" lrz", "BAD")
	one.expect("SETACL INBOX anyone lr", "NO [NONEXISTENT]")
	one.expect("SETACL INBOX nobody@example.com lr", "NO [NONEXISTENT]")
	// An address of another tenant gets the very answer of one that does not exist.
	for _, cmd := range []string{"SETACL INBOX %s lr", "SETACL INBOX %s +r", "SETACL INBOX %s -r", `SETACL INBOX %s ""`, "DELETEACL INBOX %s"} {
		var answers []string
		for _, a := range []string{"nobody@example.com", "else@example.org", "ELSE@example.org"} {
			u, answer := one.run(fmt.Sprintf(cmd, a))
			if len(u) != 0 || !strings.HasPrefix(answer, "NO [NONEXISTENT]") {
				t.Fatalf("%s: %q %q", fmt.Sprintf(cmd, a), u, answer)
			}
			answers = append(answers, answer)
		}
		if answers[0] != answers[1] || answers[0] != answers[2] {
			t.Errorf("%s tells another tenant's address: %q", cmd, answers)
		}
	}
	one.expect("SETACL INBOX "+userTeam+" lr", "NO [CANNOT]")
	one.expect("SETACL INBOX "+userOne+" lr", "NO [CANNOT]")
	one.expect("DELETEACL INBOX "+userOne, "NO [CANNOT]")
	one.expect("SETACL Nope "+userTwo+" lr", "NO [NONEXISTENT]")
	one.expect("SETACL INBOX", "BAD")
	one.expect("GETACL", "BAD")
	// The namespaces' names are not the session's own folders.
	one.expect(`CREATE "Other Users"`, "NO [CANNOT]")
	one.expect(`CREATE "Other Users/two@example.com/Spy"`, "NO [CANNOT]")
	one.expect(`SELECT "Other Users/two@example.com/INBOX"`, "NO [NONEXISTENT]")
	one.expect(`SELECT "Other Users/else@example.org/INBOX"`, "NO [NONEXISTENT]")
	one.expect(`SELECT "Other Users/team@example.com/INBOX"`, "NO [NONEXISTENT]") // a shared mailbox is under Shared Folders
	one.expect(`SELECT "Other Users"`, "NO [NONEXISTENT]")
	one.expect(`SELECT "Other Users/no-at-sign"`, "NO [NONEXISTENT]")
}

// TestACLOfADeletedMailbox: rights of the format before acl2 (by address) are read by the mailbox that has each
// address; a right for an address with no mailbox (gone@ is in no directory) is dropped. GETACL does not show it,
// and SETACL and DELETEACL of that address get the answer of one that does not exist. A change writes acl2, by store
// id, and leaves the old file as it was.
func TestACLOfADeletedMailbox(t *testing.T) {
	srv := newSharedServer(t)
	mb := store.Mailbox{Tenant: tenantStore, ID: mailboxOne}
	inbox := srv.handle(t, mailboxOne).Inbox()
	old := []byte(`{"version":1,"folders":{"` + inbox + `":{"gone@example.com":"lr","` + userTwo + `":"lr"}}}`)
	if err := srv.store.WriteSetting(mb, acl.LegacySettingName, old); err != nil {
		t.Fatal(err)
	}
	one := loggedIn(t, srv)
	if u := one.ok("GETACL INBOX"); !contains(u, `* ACL "INBOX" "one@example.com" "lrswipkxtea" "two@example.com" "lr"`) {
		t.Fatalf("%q", u)
	}
	one.expect("SETACL INBOX gone@example.com lrs", "NO [NONEXISTENT]")
	one.expect("DELETEACL INBOX nobody@example.com", "NO [NONEXISTENT]")
	one.expect("DELETEACL INBOX else@example.org", "NO [NONEXISTENT]")
	one.expect("DELETEACL INBOX Gone@example.com", "NO [NONEXISTENT]")
	one.ok("SETACL INBOX " + userTwo + " lrs")
	data, err := srv.store.ReadSetting(mb, acl.SettingName)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "@") || !strings.Contains(string(data), mailboxTwo) {
		t.Fatalf("stored after SETACL: %s", data)
	}
	if kept, err := srv.store.ReadSetting(mb, acl.LegacySettingName); err != nil || string(kept) != string(old) {
		t.Fatalf("the old file changed: %s %v", kept, err)
	}
}

func TestSharedMailboxOverIMAP(t *testing.T) {
	srv := newSharedServer(t)
	srv.deliver(t, "INBOX", 0)
	one := loggedIn(t, srv)
	u := one.ok(`LIST "" "Shared Folders/*"`)
	for _, want := range []string{
		`* LIST (\Noselect \HasChildren) "/" "Shared Folders/team@example.com"`,
		`* LIST (\HasNoChildren) "/" "Shared Folders/team@example.com/INBOX"`,
		`* LIST (\HasNoChildren) "/" "Shared Folders/team@example.com/Sent"`,
	} {
		if !contains(u, want) {
			t.Errorf("LIST lacks %s: %q", want, u)
		}
	}
	for _, l := range u {
		if strings.Contains(l, `\Sent`) {
			t.Errorf("another mailbox's folder has a special use: %s", l)
		}
	}
	if u := one.ok(`LSUB "" "*"`); !contains(u, `* LSUB () "/" "Shared Folders/team@example.com/INBOX"`) {
		t.Fatalf("%q", u)
	}
	// Copy from the member's own Inbox into the shared one, then work there.
	one.ok("SELECT INBOX")
	if u := one.ok(`COPY 1 "Shared Folders/team@example.com/INBOX"`); len(u) != 0 {
		t.Fatalf("%q", u)
	}
	team := srv.handle(t, mailboxTeam)
	inbox, _ := team.FolderByName("INBOX")
	if msgs, _ := team.Messages(inbox.ID); len(msgs) != 1 {
		t.Fatalf("the shared Inbox holds %d", len(msgs))
	}
	u = one.expect(`SELECT "Shared Folders/team@example.com/INBOX"`, "OK [READ-WRITE]")
	if !slices.ContainsFunc(u, func(l string) bool {
		return strings.HasPrefix(l, `* OK [PERMANENTFLAGS (\Answered \Flagged \Deleted \Seen \Draft \*)]`)
	}) {
		t.Fatalf("%q", u)
	}
	one.ok("STORE 1 +FLAGS (\\Seen)")
	one.ok(`CREATE "Shared Folders/team@example.com/INBOX/Cases"`)
	if _, ok := team.FolderByName("INBOX/Cases"); !ok {
		t.Fatal("the folder was not made in the shared mailbox")
	}
	one.expect(`CREATE "Shared Folders/team@example.com/Top"`, "NO [NOPERM]")
	one.ok(`MOVE 1 "Shared Folders/team@example.com/INBOX/Cases"`)
	one.ok(`RENAME "Shared Folders/team@example.com/INBOX/Cases" "Shared Folders/team@example.com/INBOX/Done"`)
	one.expect(`RENAME "Shared Folders/team@example.com/INBOX/Done" "Mine"`, "NO [CANNOT]")
	// Members may do everything but change the rights.
	one.expect(`SETACL "Shared Folders/team@example.com/INBOX" two@example.com lr`, "NO [NOPERM]")
	if u := one.ok(`MYRIGHTS "Shared Folders/team@example.com/INBOX"`); !contains(u, `* MYRIGHTS "Shared Folders/team@example.com/INBOX" "lrswipkxte"`) {
		t.Fatalf("%q", u)
	}
	one.ok("UNSELECT")
	one.ok(`DELETE "Shared Folders/team@example.com/INBOX/Done"`) // "x": the folder goes with its message
	if _, ok := team.FolderByName("INBOX/Done"); ok {
		t.Fatal("the folder is still there")
	}
	two := loggedInAs(t, srv, userTwo, passTwo)
	two.expect(`SELECT "Shared Folders/team@example.com/INBOX"`, "NO [NONEXISTENT]")
	if u := two.ok(`LIST "" "*"`); slices.ContainsFunc(u, func(l string) bool { return strings.Contains(l, "Shared Folders") }) {
		t.Fatalf("a non-member sees the shared mailbox: %q", u)
	}
}

// FuzzLocate feeds any folder name to the map from names to mailboxes: nothing panics, another mailbox is reached
// only when it shares something with the session, and its name is the namespace, its address and the folder.
func FuzzLocate(f *testing.F) {
	for _, s := range []string{"INBOX", "Other Users", "Other Users/one@example.com/INBOX", "Shared Folders/team@example.com/INBOX/a/b",
		"Other Users/a/b@example.com/x", "Other Users/@/", "Shared Folders/TEAM@EXAMPLE.COM", "Other Users/else@example.org/INBOX"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		srv := newSharedServer(t)
		h := srv.handle(t, mailboxTwo)
		s := &session{srv: srv.Server, account: Account{Address: userTwo, Mailbox: store.Mailbox{Tenant: tenantStore, ID: mailboxTwo}}, handle: h}
		// one@ shares its INBOX with two@; team@ shares nothing with two@ (not a member).
		one := store.Mailbox{Tenant: tenantStore, ID: mailboxOne}
		oh := srv.handle(t, mailboxOne)
		if err := srv.sharing.Grant(one, oh.Inbox(), userTwo, acl.Lookup|acl.Read); err != nil {
			t.Fatal(err)
		}
		pl, ok := s.locate(name)
		if !ok || pl.own || pl.root {
			return
		}
		if pl.owner != one {
			t.Fatalf("%q reached %v", name, pl.owner)
		}
		if !strings.EqualFold(pl.prefix+pl.rest, name) || pl.prefix != "Other Users/one@example.com/" {
			t.Fatalf("%q: prefix %q rest %q", name, pl.prefix, pl.rest)
		}
	})
}

func TestCopyIntoSharedFolderDropsFlagsWithoutRights(t *testing.T) {
	srv := newSharedServer(t)
	two := srv.handle(t, mailboxTwo)
	inbox, _ := two.FolderByName("INBOX")
	if _, err := two.Append(inbox.ID, strings.NewReader("Subject: a\r\n\r\nb\r\n"), srv.now(), store.FlagSeen|store.FlagFlagged, []string{"$Work"}); err != nil {
		t.Fatal(err)
	}
	one := loggedIn(t, srv)
	one.ok("SETACL INBOX " + userTwo + " lri")
	c := loggedInAs(t, srv, userTwo, passTwo)
	c.ok("SELECT INBOX")
	c.ok(`COPY 1 "Other Users/one@example.com/INBOX"`)
	c.expect(`MOVE 1 "Other Users/one@example.com/INBOX"`, "OK") // the source is two's own: t and e are there
	msgs, _ := folderMessages(t, srv, "INBOX")
	if len(msgs) != 2 {
		t.Fatalf("one's Inbox holds %d", len(msgs))
	}
	for _, m := range msgs {
		if m.Flags != 0 || len(m.Keywords) != 0 {
			t.Fatalf("flags kept without s and w: %v %v", m.Flags, m.Keywords)
		}
	}
}
