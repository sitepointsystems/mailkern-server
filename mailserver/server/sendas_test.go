// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	sendAsOne   = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}
	sendAsTeam  = store.Mailbox{Tenant: sendAsOne.Tenant, ID: "44444444-4444-4444-8444-444444444444"}
	sendAsOther = store.Mailbox{Tenant: "99999999-9999-4999-8999-999999999999", ID: "66666666-6666-4666-8666-666666666666"}
	sendAsDir   = []acl.Principal{
		{Address: "one@example.com", Mailbox: sendAsOne},
		{Address: "team@example.com", Mailbox: sendAsTeam, Shared: true, Members: []string{"one@example.com"}},
		{Address: "other@example.net", Mailbox: sendAsOther},
	}
)

type sendAsPrincipals struct{}

func (sendAsPrincipals) Principal(a string) (acl.Principal, bool) {
	i := slices.IndexFunc(sendAsDir, func(p acl.Principal) bool { return p.Address == a })
	if i < 0 {
		return acl.Principal{}, false
	}
	return sendAsDir[i], true
}

func (d sendAsPrincipals) PrincipalIn(tenant, a string) (acl.Principal, bool) {
	p, ok := d.Principal(a)
	if !ok || p.Mailbox.Tenant != tenant {
		return acl.Principal{}, false
	}
	return p, true
}

func (sendAsPrincipals) PrincipalOf(mb store.Mailbox) (acl.Principal, bool) {
	i := slices.IndexFunc(sendAsDir, func(p acl.Principal) bool { return p.Mailbox == mb })
	if i < 0 {
		return acl.Principal{}, false
	}
	return sendAsDir[i], true
}

func (sendAsPrincipals) Principals(tenant string) []acl.Principal {
	var out []acl.Principal
	for _, p := range sendAsDir {
		if p.Mailbox.Tenant == tenant {
			out = append(out, p)
		}
	}
	return out
}

// The delegation mk-mail gives the submission path (M8.2d): a member may send as its shared mailbox, nobody as
// another tenant's mailbox or from a login it does not know; the copy goes into the shared mailbox's Sent, read.
func TestSendAsDelegation(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	st, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	sharing, err := acl.New(st, sendAsPrincipals{}, log)
	if err != nil {
		t.Fatal(err)
	}
	d := newSendAsDelegation(sharing, st, log)
	one := smtpd.Account{Address: "one@example.com", Tenant: "t1"}
	if !d.MaySendAs(one, "team@example.com") {
		t.Fatal("a member")
	}
	for _, c := range []struct {
		acc     smtpd.Account
		address string
	}{
		{one, "other@example.net"},
		{one, "one@example.com"},
		{smtpd.Account{Address: "other@example.net"}, "team@example.com"},
		{smtpd.Account{Address: "team@example.com"}, "one@example.com"},
		{smtpd.Account{Address: "nobody@example.com"}, "team@example.com"},
	} {
		if d.MaySendAs(c.acc, c.address) {
			t.Errorf("%s as %s", c.acc.Address, c.address)
		}
	}
	msg := "Date: Mon, 7 Dec 2026 10:00:00 +0000\r\nFrom: team@example.com\r\nSender: one@example.com\r\nSubject: sent\r\n\r\nHello.\r\n"
	if err := d.KeepSent(one, "team@example.com", []byte(msg)); err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(sendAsTeam)
	if err != nil {
		t.Fatal(err)
	}
	var sent store.FolderInfo
	for _, f := range h.Folders() {
		if f.Role == "sent" {
			sent = f
		}
	}
	got, err := h.Messages(sent.ID)
	if err != nil || len(got) != 1 || got[0].Flags != store.FlagSeen {
		t.Fatalf("%+v %v", got, err)
	}
	rc, err := h.OpenMessage(got[0])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	rc.Close()
	if string(body) != msg {
		t.Fatalf("%q", body)
	}
	if err := d.KeepSent(one, "nobody@example.com", []byte(msg)); err == nil || !strings.Contains(logs.String(), "could not be saved") {
		t.Fatalf("%v %s", err, logs.String())
	}
}
