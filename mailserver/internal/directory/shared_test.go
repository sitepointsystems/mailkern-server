// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package directory

import (
	"context"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	boxTeam    = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	otherTnt   = "99999999-9999-4999-8999-999999999999"
	boxElse    = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	teamMember = `{"address":"team@example.com","tenant":"` + tenant + `","mailbox":"` + boxTeam + `","shared":true,"members":["one@example.com"]}`
)

func TestSharedMailbox(t *testing.T) {
	d, err := Parse([]byte(file("", entry("one@example.com", boxOne, hashOne), entry("two@example.com", boxTwo, hashTwo), teamMember)))
	if err != nil {
		t.Fatal(err)
	}
	// It receives mail like any mailbox ...
	if d.Lookup(context.Background(), smtpd.Path{Local: "team", Domain: "example.com"}) != smtpd.RecipientAccept {
		t.Fatal("a shared mailbox does not receive mail")
	}
	team := store.Mailbox{Tenant: tenant, ID: boxTeam}
	if mb, ok := d.Resolve("team@example.com"); !ok || mb != team {
		t.Fatal("a shared mailbox does not resolve")
	}
	// ... and never logs in, whatever password is tried.
	for _, pw := range []string{"", "mailkern-pw-one"} {
		if _, ok := d.Authenticate("team@example.com", pw); ok {
			t.Fatal("a shared mailbox logged in")
		}
	}
	p, ok := d.PrincipalOf(team)
	if !ok || !p.Shared || p.Address != "team@example.com" || len(p.Members) != 1 || p.Members[0] != "one@example.com" {
		t.Fatalf("principal %+v", p)
	}
	if p, ok := d.Principal("one@example.com"); !ok || p.Shared || p.Mailbox.ID != boxOne {
		t.Fatalf("principal one %+v", p)
	}
	if _, ok := d.Principal("nobody@example.com"); ok {
		t.Fatal("an unknown principal")
	}
	if p, ok := d.PrincipalIn(tenant, "one@example.com"); !ok || p.Mailbox.ID != boxOne {
		t.Fatalf("one in its tenant: %+v %v", p, ok)
	}
	if p, ok := d.PrincipalIn(otherTnt, "one@example.com"); ok || p.Address != "" {
		t.Fatalf("one in another tenant: %+v %v", p, ok)
	}
	all := d.Principals(tenant)
	if len(all) != 3 || all[0].Address != "one@example.com" || all[2].Address != "two@example.com" {
		t.Fatalf("principals %+v", all)
	}
	if len(d.Principals(otherTnt)) != 0 {
		t.Fatal("principals of another tenant")
	}
	// The members are a copy: changing them changes nothing in the directory.
	p.Members[0] = "two@example.com"
	if q, _ := d.PrincipalOf(team); q.Members[0] != "one@example.com" {
		t.Fatal("the members are shared with the caller")
	}
}

func TestSharedMailboxRefusals(t *testing.T) {
	one, two := entry("one@example.com", boxOne, hashOne), entry("two@example.com", boxTwo, hashTwo)
	shared := func(extra string) string {
		return `{"address":"team@example.com","tenant":"` + tenant + `","mailbox":"` + boxTeam + `","shared":true` + extra + `}`
	}
	cases := map[string]string{
		"with a password":      shared(`,"password_hash":"` + hashOne + `"`),
		"unknown member":       shared(`,"members":["nobody@example.com"]`),
		"member listed twice":  shared(`,"members":["one@example.com","one@example.com"]`),
		"shared member":        shared(`,"members":["team@example.com"]`),
		"other tenant member":  shared(`,"members":["else@example.org"]`),
		"members, not shared":  `{"address":"team@example.com","tenant":"` + tenant + `","mailbox":"` + boxTeam + `","password_hash":"` + hashTwo + `","members":["one@example.com"]}`,
		"too many members":     shared(`,"members":[` + strings.TrimSuffix(strings.Repeat(`"one@example.com",`, MaxMembers+1), ",") + `]`),
		"not shared, no hash":  `{"address":"team@example.com","tenant":"` + tenant + `","mailbox":"` + boxTeam + `"}`,
		"member is not string": shared(`,"members":[1]`),
	}
	elsewhere := `{"address":"else@example.org","tenant":"` + otherTnt + `","mailbox":"` + boxElse + `","password_hash":"` + hashTwo + `"}`
	for name, e := range cases {
		if _, err := Parse([]byte(file("", one, two, elsewhere, e))); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "$pbkdf2") {
			t.Errorf("%s: the error shows a hash: %v", name, err)
		}
	}
}
