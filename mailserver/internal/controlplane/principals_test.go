// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	storeTwo  = store.Mailbox{Tenant: storeOne.Tenant, ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	storeTeam = store.Mailbox{Tenant: storeOne.Tenant, ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}
)

// principalsFake is the control plane's principals call for storeOne's tenant, with an answer that can change, a
// switch to be down, the recipient call for one@ (mailbox.json) and a clock.
type principalsFake struct {
	mu     sync.Mutex
	answer []byte
	down   bool
	calls  int
	now    time.Time
}

func newPrincipalsFake(t *testing.T) (*principalsFake, *Client) {
	f := &principalsFake{answer: fixture(t, "principals.json"), now: time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)}
	mailbox := fixture(t, "mailbox.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		down, answer := f.down, f.answer
		if strings.HasSuffix(r.URL.Path, "/principals") {
			f.calls++
		}
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if down {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/internal/v1/stores/" + storeOne.Tenant + "/principals":
			w.Header().Set("Content-Type", "application/json")
			w.Write(answer)
		case "/internal/v1/recipients/one@mail.example.com", "/internal/v1/recipients/hello@mail.example.com", "/internal/v1/recipients/team@mail.example.com":
			local := strings.Split(strings.TrimPrefix(r.URL.Path, "/internal/v1/recipients/"), "@")[0]
			body := bytes.Replace(mailbox, []byte(`"address": "one@`), []byte(`"address": "`+local+`@`), 1)
			if local == "team" {
				body = bytes.Replace(body, []byte(storeOne.ID), []byte(storeTeam.ID), 1)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(body)
		case "/internal/v1/stores/22222222-2222-4222-8222-222222222222/principals":
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"type":"x","title":"x","status":409,"code":"too_many_principals"}`)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			if strings.HasPrefix(r.URL.Path, "/internal/v1/stores/") {
				io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"unknown_store"}`)
			} else {
				io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"unknown_recipient"}`)
			}
		}
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
	return f, c
}

func (f *principalsFake) set(fn func(*principalsFake)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

func (f *principalsFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// TestPrincipalsAndTheirCache: the example answer (the PHP contract test checks it too) decodes into the tenant's
// principals by address; it is kept for 60 seconds, then asked again; while the control plane is down the set seen
// in the last hour holds, and after that there are none; an unknown store has none and is asked again after 30 s.
func TestPrincipalsAndTheirCache(t *testing.T) {
	f, c := newPrincipalsFake(t)
	set, err := c.Principals(ctx, storeOne.Tenant)
	if err != nil {
		t.Fatal(err)
	}
	if set.TenantID != "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA" || len(set.List) != 3 {
		t.Fatalf("%+v", set)
	}
	team := set.List[1]
	if team.Address != "team@mail.example.com" || team.Mailbox != storeTeam || !team.Shared || strings.Join(team.Members, ",") != "one@mail.example.com,two@mail.example.com" {
		t.Fatalf("%+v", team)
	}
	if set.List[0].Mailbox != storeOne || set.List[0].Shared || len(set.List[0].Members) != 0 {
		t.Fatalf("%+v", set.List[0])
	}
	c.Principals(ctx, storeOne.Tenant)
	if f.count() != 1 {
		t.Fatalf("asked %d times within the minute", f.count())
	}
	f.set(func(f *principalsFake) { f.now = f.now.Add(principalsFresh) })
	c.Principals(ctx, storeOne.Tenant)
	if f.count() != 2 {
		t.Fatalf("asked %d times after the minute", f.count())
	}

	f.set(func(f *principalsFake) { f.down = true; f.now = f.now.Add(59 * time.Minute) })
	if set, err := c.Principals(ctx, storeOne.Tenant); err != nil || len(set.List) != 3 {
		t.Fatalf("down, seen 59 minutes ago: %v %v", set, err)
	}
	f.set(func(f *principalsFake) { f.now = f.now.Add(2 * time.Minute) })
	if set, err := c.Principals(ctx, storeOne.Tenant); !errors.Is(err, ErrUnavailable) || set != nil {
		t.Fatalf("down, seen over an hour ago: %v %v", set, err)
	}
	calls := f.count()
	c.Principals(ctx, storeOne.Tenant)
	if f.count() != calls {
		t.Fatal("a control plane that is down was asked again at once")
	}

	f.set(func(f *principalsFake) { f.down = false })
	other := "33333333-3333-4333-8333-333333333333"
	if set, err := c.Principals(ctx, other); err != nil || set != nil {
		t.Fatalf("unknown store: %v %v", set, err)
	}
	calls = f.count()
	c.Principals(ctx, other)
	f.set(func(f *principalsFake) { f.now = f.now.Add(negativeFresh) })
	c.Principals(ctx, other)
	if f.count() != calls+1 {
		t.Fatalf("an unknown store: %d calls", f.count()-calls)
	}
	// Too many mailboxes (409): nothing is shared in the tenant.
	if set, err := c.Principals(ctx, "22222222-2222-4222-8222-222222222222"); !errors.Is(err, ErrUnavailable) || set != nil {
		t.Fatalf("too many: %v %v", set, err)
	}
	// What is not a store id is not asked.
	calls = f.count()
	if set, err := c.Principals(ctx, "../x"); err != nil || set != nil || f.count() != calls {
		t.Fatalf("not a store id: %v %v", set, err)
	}
}

// TestSharingWithTheControlPlane: the directory works under internal/acl as the mailbox file does. A member reaches
// the shared mailbox and the others do not; a member taken off, and a shared mailbox deleted, lose it once the answer
// is a minute old; an alias finds its mailbox.
func TestSharingWithTheControlPlane(t *testing.T) {
	f, c := newPrincipalsFake(t)
	dir := NewPrincipalDirectory(c)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := acl.New(st, dir, log)
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(storeTeam)
	if err != nil {
		t.Fatal(err)
	}
	inbox, ok := h.FolderByName("INBOX")
	if !ok {
		if inbox, err = h.CreateFolder("INBOX"); err != nil {
			t.Fatal(err)
		}
	}

	if r := svc.Rights(storeTwo, storeTeam, inbox.ID); r != acl.Member {
		t.Fatalf("a member has %q", r)
	}
	if got := svc.Owners(storeOne); len(got) != 1 || got[0].Address != "team@mail.example.com" {
		t.Fatalf("owners: %+v", got)
	}
	if p, ok := svc.Principal("HELLO@mail.example.com"); !ok || p.Address != "one@mail.example.com" || p.Mailbox != storeOne {
		t.Fatalf("an alias: %+v %v", p, ok)
	}
	if _, ok := svc.Principal("nobody@mail.example.com"); ok {
		t.Fatal("an unknown address is a principal")
	}
	// The same inside its tenant, an alias too; for another tenant it is unknown, and no tenant's principals are
	// asked for, so the calls do not tell it from an address that does not exist.
	if p, ok := dir.PrincipalIn(storeOne.Tenant, "HELLO@mail.example.com"); !ok || p.Mailbox != storeOne {
		t.Fatalf("an alias in its tenant: %+v %v", p, ok)
	}
	f.set(func(f *principalsFake) { f.now = f.now.Add(principalsFresh) })
	calls := f.count()
	for _, a := range []string{"one@mail.example.com", "nobody@mail.example.com"} {
		if p, ok := dir.PrincipalIn("33333333-3333-4333-8333-333333333333", a); ok || p.Address != "" || f.count() != calls {
			t.Fatalf("%s in another tenant: %+v %v, %d calls", a, p, ok, f.count()-calls)
		}
	}
	// A grant goes to a mailbox that logs in, never to the shared one.
	if err := svc.Grant(storeTeam, inbox.ID, "team@mail.example.com", acl.Read); !errors.Is(err, acl.ErrNotGrantee) {
		t.Fatalf("grant to the shared mailbox: %v", err)
	}

	// two is taken off the members.
	f.set(func(f *principalsFake) {
		f.answer = bytes.Replace(f.answer, []byte(`"one@mail.example.com", "two@mail.example.com"`), []byte(`"one@mail.example.com"`), 1)
	})
	if r := svc.Rights(storeTwo, storeTeam, inbox.ID); r != acl.Member {
		t.Fatalf("within the minute a member still has %q", r)
	}
	f.set(func(f *principalsFake) { f.now = f.now.Add(principalsFresh) })
	if r := svc.Rights(storeTwo, storeTeam, inbox.ID); r != 0 {
		t.Fatalf("a member taken off has %q", r)
	}
	if r := svc.Rights(storeOne, storeTeam, inbox.ID); r != acl.Member {
		t.Fatalf("the member left has %q", r)
	}

	// The shared mailbox is deleted.
	f.set(func(f *principalsFake) {
		f.answer = []byte(`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` +
			`{"address":"one@mail.example.com","mailbox":"` + storeOne.ID + `","shared":false,"members":[]}]}`)
		f.now = f.now.Add(principalsFresh)
	})
	if r := svc.Rights(storeOne, storeTeam, inbox.ID); r != 0 {
		t.Fatalf("a member of a deleted shared mailbox has %q", r)
	}
	if got := svc.Owners(storeOne); len(got) != 0 {
		t.Fatalf("owners after the delete: %+v", got)
	}
	// Callers get copies: changing one does not change the cached set.
	ps := dir.Principals(storeOne.Tenant)
	ps[0].Address = "changed@mail.example.com"
	if dir.Principals(storeOne.Tenant)[0].Address != "one@mail.example.com" {
		t.Fatal("the cached set was changed through a returned slice")
	}
}

func TestDecodePrincipalsRefuses(t *testing.T) {
	p := func(address, mailbox, shared, members string) string {
		return fmt.Sprintf(`{"address":%q,"mailbox":%q,"shared":%s,"members":%s}`, address, mailbox, shared, members)
	}
	one := p("one@mail.example.com", storeOne.ID, "false", "[]")
	for _, body := range []string{
		`{}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA"}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":null}`,
		`{"tenant_id":"x","principals":[]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[],"extra":1}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("One@mail.example.com", storeOne.ID, "false", "[]") + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("one", storeOne.ID, "false", "[]") + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("one@mail.example.com", "../x", "false", "[]") + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("one@mail.example.com", storeOne.ID, "null", "[]") + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("one@mail.example.com", storeOne.ID, "false", "null") + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + one + `,` + one + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + one + `,` + p("two@mail.example.com", storeOne.ID, "false", "[]") + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("one@mail.example.com", storeOne.ID, "false", `["two@mail.example.com"]`) + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("team@mail.example.com", storeTeam.ID, "true", `["a@mail.example.com","a@mail.example.com"]`) + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("team@mail.example.com", storeTeam.ID, "true", `["team@mail.example.com"]`) + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("team@mail.example.com", storeTeam.ID, "true", `["A@mail.example.com"]`) + `]}`,
		`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[]} {}`,
	} {
		if _, err := DecodePrincipals([]byte(body), storeOne.Tenant); !errors.Is(err, ErrUnavailable) {
			t.Errorf("accepted %s", body)
		}
	}
	many := make([]string, MaxPrincipalMembers+1)
	for i := range many {
		many[i] = fmt.Sprintf("%q", fmt.Sprintf("m%d@mail.example.com", i))
	}
	body := `{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[` + p("team@mail.example.com", storeTeam.ID, "true", "["+strings.Join(many, ",")+"]") + `]}`
	if _, err := DecodePrincipals([]byte(body), storeOne.Tenant); !errors.Is(err, ErrUnavailable) {
		t.Error("accepted too many members")
	}
	if set, err := DecodePrincipals(fixture(t, "principals.json"), storeOne.Tenant); err != nil || len(set.List) != 3 {
		t.Fatalf("%v %v", set, err)
	}
}

// TestALargeAnswerIsRead: a tenant's principals may be far larger than the 64 KiB of the other calls.
func TestALargeAnswerIsRead(t *testing.T) {
	f, c := newPrincipalsFake(t)
	var b strings.Builder
	b.WriteString(`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[`)
	for i := 0; i < 3000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"address":"user%04d@mail.example.com","mailbox":"aaaaaaaa-aaaa-4aaa-8aaa-%012d","shared":false,"members":[]}`, i, i)
	}
	b.WriteString("]}")
	f.set(func(f *principalsFake) { f.answer = []byte(b.String()) })
	set, err := c.Principals(ctx, storeOne.Tenant)
	if err != nil || len(set.List) != 3000 || b.Len() <= MaxAnswerBytes {
		t.Fatalf("%d bytes: %v", b.Len(), err)
	}
}

func FuzzDecodePrincipals(f *testing.F) {
	f.Add(fixture(f, "principals.json"))
	f.Add([]byte(`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","principals":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		set, err := DecodePrincipals(data, storeOne.Tenant)
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("an error that is not ErrUnavailable: %v", err)
			}
			return
		}
		seen := map[store.Mailbox]bool{}
		for i, p := range set.List {
			if !p.Mailbox.Valid() || p.Mailbox.Tenant != storeOne.Tenant || seen[p.Mailbox] || !validAddress(p.Address) || !p.Shared && len(p.Members) > 0 {
				t.Fatalf("accepted %+v", p)
			}
			if i > 0 && set.List[i-1].Address >= p.Address {
				t.Fatal("not sorted")
			}
			seen[p.Mailbox] = true
		}
	})
}
