// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "99999999-9999-4999-8999-999999999999"
)

var (
	boxOne    = store.Mailbox{Tenant: tenantA, ID: "22222222-2222-4222-8222-222222222222"}
	boxTwo    = store.Mailbox{Tenant: tenantA, ID: "33333333-3333-4333-8333-333333333333"}
	boxTeam   = store.Mailbox{Tenant: tenantA, ID: "44444444-4444-4444-8444-444444444444"}
	boxThree  = store.Mailbox{Tenant: tenantA, ID: "55555555-5555-4555-8555-555555555555"}
	boxOther  = store.Mailbox{Tenant: tenantB, ID: "66666666-6666-4666-8666-666666666666"}
	principal = []Principal{
		{Address: "one@example.com", Mailbox: boxOne},
		{Address: "two@example.com", Mailbox: boxTwo},
		{Address: "three@example.com", Mailbox: boxThree},
		{Address: "team@example.com", Mailbox: boxTeam, Shared: true, Members: []string{"two@example.com"}},
		{Address: "other@example.net", Mailbox: boxOther},
	}
)

// fakeDir is a directory of the principals above.
type fakeDir struct{}

func (fakeDir) Principal(a string) (Principal, bool) {
	i := slices.IndexFunc(principal, func(p Principal) bool { return p.Address == a })
	if i < 0 {
		return Principal{}, false
	}
	return principal[i], true
}

func (d fakeDir) PrincipalIn(tenant, a string) (Principal, bool) {
	p, ok := d.Principal(a)
	if !ok || p.Mailbox.Tenant != tenant {
		return Principal{}, false
	}
	return p, true
}

func (fakeDir) PrincipalOf(mb store.Mailbox) (Principal, bool) {
	i := slices.IndexFunc(principal, func(p Principal) bool { return p.Mailbox == mb })
	if i < 0 {
		return Principal{}, false
	}
	return principal[i], true
}

func (fakeDir) Principals(tenant string) []Principal {
	var out []Principal
	for _, p := range principal {
		if p.Mailbox.Tenant == tenant {
			out = append(out, p)
		}
	}
	return out
}

func newService(t *testing.T, root string) (*Service, *store.Store, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	st, err := store.New(root, log)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(st, fakeDir{}, log)
	if err != nil {
		t.Fatal(err)
	}
	return svc, st, &logs
}

func folder(t *testing.T, st *store.Store, mb store.Mailbox, name string) string {
	t.Helper()
	h, err := st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := h.FolderByName(name)
	if !ok {
		if f, err = h.CreateFolder(name); err != nil {
			t.Fatal(err)
		}
	}
	return f.ID
}

// held is what a folder of owner's grants holds, by the grantee's store id, live or not.
func held(svc *Service, owner store.Mailbox, folder string) map[string]Rights {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	out := map[string]Rights{}
	for id, r := range svc.docs[owner][folder] {
		out[id] = r
	}
	return out
}

// storeID is the i-th made-up store id, of no mailbox.
func storeID(i int) string { return fmt.Sprintf("aaaaaaaa-aaaa-4aaa-8aaa-%012x", i) }

func TestRightsLetters(t *testing.T) {
	if All.String() != "lrswipkxtea" || Member.String() != "lrswipkxte" {
		t.Fatalf("All %q, Member %q", All, Member)
	}
	for in, want := range map[string]string{"": "", "rl": "lr", "lrswipkxtea": "lrswipkxtea", "c": "k", "d": "xte", "lrcd": "lrkxte", "aal": "la"} {
		r, err := Parse(in)
		if err != nil || r.String() != want {
			t.Errorf("Parse(%q) = %q, %v; want %q", in, r, err, want)
		}
	}
	for _, in := range []string{"z", "L", "lr ", "+l", strings.Repeat("l", 27)} {
		if _, err := Parse(in); !errors.Is(err, ErrBadRights) {
			t.Errorf("Parse(%q): %v, want ErrBadRights", in, err)
		}
	}
	if got := strings.Join(Letters(), ""); got != "lrswipkxtea" {
		t.Fatalf("Letters %q", got)
	}
}

func TestOwnerMemberAndGrants(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	teamInbox := folder(t, st, boxTeam, "INBOX")

	if r := svc.Rights(boxOne, boxOne, inbox); r != All {
		t.Fatalf("owner %q", r)
	}
	if r := svc.Rights(boxTwo, boxOne, inbox); r != 0 {
		t.Fatalf("a stranger has %q", r)
	}
	if r := svc.Rights(boxTwo, boxTeam, teamInbox); r != Member {
		t.Fatalf("a member has %q", r)
	}
	if r := svc.Rights(boxThree, boxTeam, teamInbox); r != 0 {
		t.Fatalf("a non-member has %q", r)
	}
	if got := svc.Owners(boxTwo); len(got) != 1 || got[0].Address != "team@example.com" {
		t.Fatalf("owners of two: %v", got)
	}

	if err := svc.Grant(boxOne, inbox, "TWO@example.com", Lookup|Read|Seen); err != nil {
		t.Fatal(err)
	}
	if r := svc.Rights(boxTwo, boxOne, inbox); r.String() != "lrs" {
		t.Fatalf("after the grant %q", r)
	}
	if got := svc.Owners(boxTwo); len(got) != 2 || got[0].Address != "one@example.com" {
		t.Fatalf("owners of two: %v", got)
	}
	if g := svc.Grants(boxOne, inbox); len(g) != 1 || g["two@example.com"].String() != "lrs" {
		t.Fatalf("grants %v", g)
	}
	// The grant is kept by two's mailbox, not by its address.
	data, err := st.ReadSetting(boxOne, SettingName)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), boxTwo.ID) || strings.Contains(string(data), "@") {
		t.Fatalf("stored %s", data)
	}
	// A grant on a shared mailbox adds to a member's rights; its owner's rights stay all.
	if err := svc.Grant(boxTeam, teamInbox, "two@example.com", Admin); err != nil {
		t.Fatal(err)
	}
	if r := svc.Rights(boxTwo, boxTeam, teamInbox); r != All {
		t.Fatalf("member with a: %q", r)
	}

	// The grants are kept: a new service over the same store reads them.
	svc2, err := New(st, fakeDir{}, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if r := svc2.Rights(boxTwo, boxOne, inbox); r.String() != "lrs" {
		t.Fatalf("after a restart %q", r)
	}

	if err := svc.Grant(boxOne, inbox, "two@example.com", 0); err != nil {
		t.Fatal(err)
	}
	if r := svc.Rights(boxTwo, boxOne, inbox); r != 0 {
		t.Fatalf("after the revoke %q", r)
	}
	if got := svc.Owners(boxTwo); len(got) != 1 {
		t.Fatalf("owners after the revoke: %v", got)
	}
}

// growingDir is a directory whose list changes while the service runs, as the control plane's does (M8.2b): it
// starts without the mailboxes in hidden.
type growingDir struct {
	fakeDir
	hidden map[store.Mailbox]bool
}

func (d *growingDir) PrincipalOf(mb store.Mailbox) (Principal, bool) {
	if d.hidden[mb] {
		return Principal{}, false
	}
	return d.fakeDir.PrincipalOf(mb)
}

func (d *growingDir) Principals(tenant string) []Principal {
	return slices.DeleteFunc(d.fakeDir.Principals(tenant), func(p Principal) bool { return d.hidden[p.Mailbox] })
}

// TestAMailboxThatAppearsLaterKeepsItsGrants: a mailbox the directory did not list when the tenant was first read
// (added or restored since) has its stored grants read, not overwritten, and is among the viewer's owners once the
// tenant is looked through again.
func TestAMailboxThatAppearsLaterKeepsItsGrants(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	drafts := folder(t, st, boxOne, "Drafts")
	if err := svc.Grant(boxOne, inbox, "two@example.com", Lookup|Read); err != nil {
		t.Fatal(err)
	}

	dir := &growingDir{hidden: map[store.Mailbox]bool{boxOne: true}}
	later, err := New(st, dir, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	later.now = func() time.Time { return now }
	if got := later.Owners(boxTwo); len(got) != 1 || got[0].Address != "team@example.com" {
		t.Fatalf("owners while one is not listed: %v", got)
	}
	delete(dir.hidden, boxOne) // the mailbox is there now

	// Owners finds it once the tenant is looked through again, not before.
	if got := later.Owners(boxTwo); len(got) != 1 {
		t.Fatalf("owners before the rescan: %v", got)
	}
	now = now.Add(RescanEvery)
	if got := later.Owners(boxTwo); len(got) != 2 || got[0].Address != "one@example.com" {
		t.Fatalf("owners after the rescan: %v", got)
	}
	if r := later.Rights(boxTwo, boxOne, inbox); r.String() != "lr" {
		t.Fatalf("rights %q", r)
	}

	// A grant on a mailbox whose grants were never read reads them first and adds to them, before any rescan.
	dir2 := &growingDir{hidden: map[store.Mailbox]bool{boxOne: true}}
	third, err := New(st, dir2, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatal(err)
	}
	third.now = func() time.Time { return now }
	third.Owners(boxTwo)
	delete(dir2.hidden, boxOne)
	if err := third.Grant(boxOne, drafts, "three@example.com", Read); err != nil {
		t.Fatal(err)
	}
	if g := third.Grants(boxOne, inbox); g["two@example.com"].String() != "lr" {
		t.Fatalf("the earlier grant was lost: %v", g)
	}
	if r := third.Rights(boxThree, boxOne, drafts); r != Read {
		t.Fatalf("the new grant %q", r)
	}

	// A mailbox the directory no longer lists (deleted) gives nothing, though its grants stay on disk.
	dir.hidden[boxOne] = true
	if r := later.Rights(boxTwo, boxOne, inbox); r != 0 {
		t.Fatalf("a deleted owner still grants %q", r)
	}
	if got := later.Owners(boxTwo); len(got) != 1 || got[0].Address != "team@example.com" {
		t.Fatalf("owners after the delete: %v", got)
	}
}

func TestGrantRefusals(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	cases := []struct {
		grantee string
		folder  string
		r       Rights
		want    error
	}{
		{"nobody@example.com", inbox, Read, ErrNoPrincipal},
		{"nobody@example.com", inbox, 0, ErrNoPrincipal},
		{"anyone", inbox, Read, ErrNoPrincipal},
		{"one@example.com", inbox, Read, ErrNotGrantee},    // the owner
		{"team@example.com", inbox, Read, ErrNotGrantee},   // a shared mailbox cannot log in
		{"other@example.net", inbox, Read, ErrNoPrincipal}, // another tenant: as one that does not exist
		{"other@example.net", inbox, 0, ErrNoPrincipal},
		{"two@example.com", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Read, store.ErrNoFolder},
		{"two@example.com", inbox, 1 << 12, ErrBadRights},
		{strings.Repeat("x", 300) + "@example.com", inbox, Read, ErrNoPrincipal},
	}
	for _, c := range cases {
		if err := svc.Grant(boxOne, c.folder, c.grantee, c.r); !errors.Is(err, c.want) {
			t.Errorf("Grant to %.30q: %v, want %v", c.grantee, err, c.want)
		}
	}
	// Another tenant never has rights, whatever is stored.
	if r := svc.Rights(boxOther, boxOne, inbox); r != 0 {
		t.Fatalf("another tenant has %q", r)
	}
	if r := svc.Rights(boxTeam, boxOne, inbox); r != 0 {
		t.Fatalf("a shared mailbox as viewer has %q", r)
	}
}

// TestGrantAllIsAllOrNothing: a refused grantee, whichever it is, leaves the stored grants as they were; the limit is
// checked on the outcome, so a full folder can swap one grantee for another.
func TestGrantAllIsAllOrNothing(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	if err := svc.Grant(boxOne, inbox, "two@example.com", Read); err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		data, err := st.ReadSetting(boxOne, SettingName)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before := stored()
	for bad, want := range map[string]error{"zz@example.com": ErrNoPrincipal, "other@example.net": ErrNoPrincipal, "team@example.com": ErrNotGrantee, "one@example.com": ErrNotGrantee} {
		err := svc.GrantAll(boxOne, inbox, map[string]Rights{"two@example.com": 0, "three@example.com": Read, bad: Read})
		if !errors.Is(err, want) {
			t.Errorf("with %s: %v, want %v", bad, err, want)
		}
	}
	if err := svc.GrantAll(boxOne, inbox, map[string]Rights{"three@example.com": Read, "THREE@example.com": Read | Seen}); !errors.Is(err, ErrBadRights) {
		t.Errorf("one grantee with two rights: %v", err)
	}
	if err := svc.GrantAll(boxOne, inbox, map[string]Rights{"two@example.com": 0, "three@example.com": 1 << 12}); !errors.Is(err, ErrBadRights) {
		t.Errorf("a right that does not exist: %v", err)
	}
	if g := svc.Grants(boxOne, inbox); len(g) != 1 || g["two@example.com"] != Read || stored() != before {
		t.Fatalf("a refused change was kept: %v, stored %s", g, stored())
	}

	full := grants{inbox: {boxTwo.ID: Read}}
	for i := 1; i < MaxGrantsPerFolder; i++ {
		full[inbox][storeID(i)] = Read
	}
	svc.mu.Lock()
	svc.docs[boxOne] = full
	svc.mu.Unlock()
	if err := svc.GrantAll(boxOne, inbox, map[string]Rights{"two@example.com": Read | Seen, "three@example.com": Read}); !errors.Is(err, ErrTooMany) {
		t.Fatalf("over the limit: %v", err)
	}
	if g := held(svc, boxOne, inbox); len(g) != MaxGrantsPerFolder || g[boxTwo.ID] != Read || stored() != before {
		t.Fatalf("a change over the limit was kept: %v", g)
	}
	if err := svc.GrantAll(boxOne, inbox, map[string]Rights{"two@example.com": 0, "three@example.com": Read}); err != nil {
		t.Fatal(err)
	}
	if g := held(svc, boxOne, inbox); len(g) != MaxGrantsPerFolder || g[boxTwo.ID] != 0 || g[boxThree.ID] != Read {
		t.Fatalf("after the swap: %v", g)
	}
	if g := svc.Grants(boxOne, inbox); len(g) != 1 || g["three@example.com"] != Read {
		t.Fatalf("the grants of live mailboxes after the swap: %v", g)
	}
	if got := svc.Owners(boxThree); len(got) != 1 || got[0].Mailbox != boxOne {
		t.Fatalf("three's owners: %v", got)
	}
}

// goneDir is fakeDir with the mailboxes of the addresses in gone deleted.
type goneDir struct {
	fakeDir
	gone map[string]bool
}

func (d *goneDir) Principal(a string) (Principal, bool) {
	if d.gone[a] {
		return Principal{}, false
	}
	return d.fakeDir.Principal(a)
}

func (d *goneDir) PrincipalIn(tenant, a string) (Principal, bool) {
	if d.gone[a] {
		return Principal{}, false
	}
	return d.fakeDir.PrincipalIn(tenant, a)
}

func (d *goneDir) PrincipalOf(mb store.Mailbox) (Principal, bool) {
	p, ok := d.fakeDir.PrincipalOf(mb)
	if !ok || d.gone[p.Address] {
		return Principal{}, false
	}
	return p, true
}

func (d *goneDir) Principals(tenant string) []Principal {
	return slices.DeleteFunc(d.fakeDir.Principals(tenant), func(p Principal) bool { return d.gone[p.Address] })
}

// TestARightOfADeletedMailboxGivesNothing: a folder shared with a mailbox that is deleted afterwards no longer lists
// it, and its address can neither be given rights nor taken away: it is the address of no mailbox, or by now of
// another one. Clearing what the folder lists leaves the deleted mailbox's grant kept by its store id, giving nothing
// to anyone, so the mailbox has it again if it is restored.
func TestARightOfADeletedMailboxGivesNothing(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	dir := &goneDir{gone: map[string]bool{}}
	svc, err := New(st, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	inbox, drafts := folder(t, st, boxOne, "INBOX"), folder(t, st, boxOne, "Drafts")
	for _, f := range []string{inbox, drafts} {
		if err := svc.GrantAll(boxOne, f, map[string]Rights{"two@example.com": Read | Lookup, "three@example.com": Read}); err != nil {
			t.Fatal(err)
		}
	}
	dir.gone["two@example.com"] = true // two's mailbox is deleted; its rights stay stored

	if g := svc.Grants(boxOne, inbox); len(g) != 1 || g["three@example.com"] != Read {
		t.Fatalf("a deleted mailbox is listed: %v", g)
	}
	if got := svc.Viewers(boxOne); !slices.Equal(got, []store.Mailbox{boxThree}) {
		t.Fatalf("viewers %v", got)
	}
	for _, r := range []Rights{Read, 0} {
		if err := svc.Grant(boxOne, inbox, "Two@Example.com", r); !errors.Is(err, ErrNoPrincipal) {
			t.Fatalf("rights %q to a deleted mailbox's address: %v", r, err)
		}
	}

	// what the folder lists cleared, as JMAP's shareWith null does
	if err := svc.GrantAll(boxOne, inbox, map[string]Rights{"three@example.com": 0}); err != nil {
		t.Fatal(err)
	}
	if g := svc.Grants(boxOne, inbox); len(g) != 0 {
		t.Fatalf("inbox grants %v", g)
	}
	if g := held(svc, boxOne, inbox); len(g) != 1 || g[boxTwo.ID] != Read|Lookup {
		t.Fatalf("inbox holds %v", g)
	}

	// two's mailbox is restored, with its store id: it has its rights again, here and after a restart.
	delete(dir.gone, "two@example.com")
	for _, s := range []*Service{svc, mustNew(t, st, dir)} {
		if r := s.Rights(boxTwo, boxOne, inbox); r != Read|Lookup {
			t.Fatalf("the restored mailbox's right %q", r)
		}
	}
}

// TestATenantIsReadOutsideTheLock: while a tenant's mailboxes are read from a slow disk, the other questions are
// answered, whoever asks about the same tenant waits for that reading, and a grant made meanwhile is not lost to the
// older document the reading had in hand.
func TestATenantIsReadOutsideTheLock(t *testing.T) {
	first, st, _ := newService(t, t.TempDir())
	inbox, inboxTwo := folder(t, st, boxOne, "INBOX"), folder(t, st, boxTwo, "INBOX")
	if err := first.Grant(boxOne, inbox, "two@example.com", Read); err != nil {
		t.Fatal(err)
	}

	svc, err := New(st, fakeDir{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	reading, release := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	reads := map[store.Mailbox]int{}
	svc.setting = func(mb store.Mailbox, name string) ([]byte, error) {
		data, err := st.ReadSetting(mb, name)
		if name != SettingName {
			return data, err
		}
		mu.Lock()
		reads[mb]++
		slow := mb == boxTwo && reads[mb] == 1
		mu.Unlock()
		if slow {
			close(reading)
			<-release
		}
		return data, err
	}
	within := func(what string, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s waits", what)
		}
	}
	inBackground := func(fn func()) <-chan struct{} {
		done := make(chan struct{})
		go func() { defer close(done); fn() }()
		return done
	}

	var ownersOfTwo, ownersOfThree []Principal
	two := inBackground(func() { ownersOfTwo = svc.Owners(boxTwo) })
	within("the first reading", reading)
	three := inBackground(func() { ownersOfThree = svc.Owners(boxThree) })
	within("a question about a mailbox already read", inBackground(func() {
		if r := svc.Rights(boxTwo, boxOne, inbox); r != Read {
			t.Errorf("rights during the reading: %q", r)
		}
	}))
	within("a grant on the mailbox being read", inBackground(func() {
		if err := svc.Grant(boxTwo, inboxTwo, "three@example.com", Read); err != nil {
			t.Errorf("a grant during the reading: %v", err)
		}
	}))
	close(release)
	within("the first question", two)
	within("the second question", three)

	if len(ownersOfTwo) != 2 || ownersOfTwo[0].Mailbox != boxOne {
		t.Fatalf("two's owners: %v", ownersOfTwo)
	}
	if len(ownersOfThree) != 1 || ownersOfThree[0].Mailbox != boxTwo {
		t.Fatalf("three's owners: %v", ownersOfThree)
	}
	if r := svc.Rights(boxThree, boxTwo, inboxTwo); r != Read {
		t.Fatalf("the grant made during the reading was lost: %q", r)
	}
	if reads[boxOne] != 1 || reads[boxTeam] != 1 || reads[boxTwo] != 2 {
		t.Fatalf("read again: %v", reads)
	}
}

func TestGrantsOfRemovedFoldersAreDropped(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	gone := folder(t, st, boxOne, "Projects")
	if err := svc.Grant(boxOne, gone, "two@example.com", Read); err != nil {
		t.Fatal(err)
	}
	h, _ := st.Open(boxOne)
	if err := h.DeleteFolder(gone); err != nil {
		t.Fatal(err)
	}
	if err := svc.Grant(boxOne, inbox, "three@example.com", Read); err != nil {
		t.Fatal(err)
	}
	data, err := st.ReadSetting(boxOne, SettingName)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), gone) || !strings.Contains(string(data), inbox) {
		t.Fatalf("stored %s", data)
	}
}

func TestDamagedGrantsGrantNothing(t *testing.T) {
	for name, doc := range map[string]string{
		SettingName:       `{"version":2,"folders":{"%s":{"` + boxTwo.ID + `":"lrz"}}}`,
		LegacySettingName: `{"version":1,"folders":{"%s":{"two@example.com":"lrz"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			svc, st, logs := newService(t, t.TempDir())
			inbox := folder(t, st, boxOne, "INBOX")
			if err := st.WriteSetting(boxOne, name, []byte(fmt.Sprintf(doc, inbox))); err != nil {
				t.Fatal(err)
			}
			if r := svc.Rights(boxTwo, boxOne, inbox); r != 0 {
				t.Fatalf("damaged grants give %q", r)
			}
			if !strings.Contains(logs.String(), "cannot be read") {
				t.Fatalf("not logged: %s", logs)
			}
			if err := svc.Grant(boxOne, inbox, "two@example.com", Read); !errors.Is(err, ErrDamaged) {
				t.Fatalf("a grant over damaged grants: %v", err)
			}
			if r := svc.Rights(boxOne, boxOne, inbox); r != All {
				t.Fatalf("the owner lost rights: %q", r)
			}
		})
	}
}

func TestGrantLimits(t *testing.T) {
	svc, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	// A folder holds at most MaxGrantsPerFolder grants; make the document hold that many.
	g := grants{inbox: {}}
	for i := 0; i < MaxGrantsPerFolder; i++ {
		g[inbox][storeID(i)] = Read
	}
	svc.loadTenant(tenantA)
	svc.mu.Lock()
	svc.docs[boxOne] = g
	svc.mu.Unlock()
	if err := svc.Grant(boxOne, inbox, "two@example.com", Read); !errors.Is(err, ErrTooMany) {
		t.Fatalf("a grant over the limit: %v", err)
	}
}

func TestParseDocument(t *testing.T) {
	good := `{"version":2,"folders":{"22222222-2222-4222-8222-222222222222":{"33333333-3333-4333-8333-333333333333":"lr"}}}`
	if g, err := parseDocument([]byte(good)); err != nil || g["22222222-2222-4222-8222-222222222222"][boxTwo.ID] != Lookup|Read {
		t.Fatal(g, err)
	}
	for _, bad := range []string{
		`{"version":1,"folders":{}}`,
		`{"version":3,"folders":{}}`,
		`{"version":2,"folders":{"../x":{"33333333-3333-4333-8333-333333333333":"lr"}}}`,
		`{"version":2,"folders":{"22222222-2222-4222-8222-222222222222":{"two@example.com":"lr"}}}`,
		`{"version":2,"folders":{"22222222-2222-4222-8222-222222222222":{"33333333-3333-4333-8333-33333333333A":"lr"}}}`,
		`{"version":2,"folders":{"22222222-2222-4222-8222-222222222222":{"../33333333-3333-4333-8333-3333333":"lr"}}}`,
		`{"version":2,"folders":{"22222222-2222-4222-8222-222222222222":{"33333333-3333-4333-8333-333333333333":""}}}`,
		`{"version":2,"folders":{},"extra":1}`,
		`{"version":2,"folders":{}} {}`,
	} {
		if _, err := parseDocument([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestParseLegacy(t *testing.T) {
	good := `{"version":1,"folders":{"22222222-2222-4222-8222-222222222222":{"two@example.com":"lr"}}}`
	if _, err := parseLegacy([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"version":2,"folders":{}}`,
		`{"version":1,"folders":{"../x":{"two@example.com":"lr"}}}`,
		`{"version":1,"folders":{"22222222-2222-4222-8222-222222222222":{"TWO@example.com":"lr"}}}`,
		`{"version":1,"folders":{"22222222-2222-4222-8222-222222222222":{"two@example.com":""}}}`,
		`{"version":1,"folders":{"22222222-2222-4222-8222-222222222222":{"anyone":"lr"}}}`,
		`{"version":1,"folders":{},"extra":1}`,
		`{"version":1,"folders":{}} {}`,
	} {
		if _, err := parseLegacy([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// checkParsed fails on grants a parser should not have accepted.
func checkParsed(t *testing.T, g map[string]map[string]Rights, grantee func(string) bool) {
	total := 0
	for folder, m := range g {
		if !store.ValidStoreID(folder) || len(m) > MaxGrantsPerFolder {
			t.Fatalf("accepted folder %q with %d grants", folder, len(m))
		}
		for a, r := range m {
			if r == 0 || r&^All != 0 || !grantee(a) {
				t.Fatalf("accepted %q %d", a, r)
			}
		}
		total += len(m)
	}
	if total > MaxGrantsPerMailbox {
		t.Fatal("over the mailbox's limit")
	}
}

func FuzzParseDocument(f *testing.F) {
	f.Add([]byte(`{"version":2,"folders":{"22222222-2222-4222-8222-222222222222":{"33333333-3333-4333-8333-333333333333":"lrswipkxtea"}}}`))
	f.Add([]byte(`{"version":2,"folders":{}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if g, err := parseDocument(data); err == nil {
			checkParsed(t, g, store.ValidStoreID)
		}
	})
}

func FuzzParseLegacy(f *testing.F) {
	f.Add([]byte(`{"version":1,"folders":{"22222222-2222-4222-8222-222222222222":{"two@example.com":"lrswipkxtea"}}}`))
	f.Add([]byte(`{"version":1,"folders":{}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if g, err := parseLegacy(data); err == nil {
			checkParsed(t, g, func(a string) bool { return a != "" && a == strings.ToLower(a) && strings.Contains(a, "@") })
		}
	})
}

func FuzzParseRights(f *testing.F) {
	for _, s := range []string{"", "lrswipkxtea", "cd", "zz"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := Parse(s)
		if err != nil {
			return
		}
		if r&^All != 0 {
			t.Fatalf("Parse(%q) = %d", s, r)
		}
		if back, err := Parse(r.String()); err != nil || back != r {
			t.Fatalf("round trip of %q: %q %v", s, back, err)
		}
	})
}
