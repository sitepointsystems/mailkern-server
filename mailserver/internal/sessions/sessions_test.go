// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sessions

import (
	"sync/atomic"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

func TestSelector(t *testing.T) {
	for pass, want := range map[string]string{
		"Ab3d-Ef4g-Hj5k-Mn6p-Qr7s":  "Ab3d",
		"Ab3d-Ef4g-Hj5k-Mn6p-Qr7":   "", // too short
		"Ab3d-Ef4g-Hj5k-Mn6p-Qr7sX": "", // too long
		"Ab0d-Ef4g-Hj5k-Mn6p-Qr7s":  "", // 0 is not in the alphabet
		"Ab3d_Ef4g-Hj5k-Mn6p-Qr7s":  "", // not a hyphen
		"a-plain-password-of-24ch":  "", // a mailbox's own password
		"":                          "",
	} {
		if got := Selector(pass); got != want {
			t.Errorf("%q: %q, want %q", pass, got, want)
		}
	}
}

func TestRegistry(t *testing.T) {
	one := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	two := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	r := New()
	var ended atomic.Int32
	removeOne := r.Add(Info{Mailbox: one, Protocol: "imap"}, func() { ended.Add(1) })
	r.Add(Info{Mailbox: one, Protocol: "pop3"}, func() { ended.Add(1) })
	r.Add(Info{Mailbox: two, Protocol: "imap"}, func() { ended.Add(1) })
	if r.Len() != 3 || len(r.Of(func(m store.Mailbox) bool { return m == one })) != 2 {
		t.Fatal(r.Len())
	}
	for _, s := range r.Of(func(m store.Mailbox) bool { return m == two }) {
		s.End()
		s.End() // once
	}
	if ended.Load() != 1 {
		t.Fatal(ended.Load())
	}
	removeOne()
	removeOne()
	if r.Len() != 2 {
		t.Fatal(r.Len())
	}
	var none *Registry
	none.Add(Info{}, func() {})()
	if none.Len() != 0 || none.Of(func(store.Mailbox) bool { return true }) != nil {
		t.Fatal("a nil registry holds something")
	}
}
