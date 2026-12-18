// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package hosttest

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/exttest"
)

var mb = ext.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

// The Host over the core's stores keeps the contract (package exttest) with every part there.
func TestTheHostKeepsTheContract(t *testing.T) {
	exttest.HostContract(t, func(m ext.Manifest, env map[string]string) ext.Host { return New(t, m, env) }, mb)
}

// oldSync is an extension that took over a setting and the key the core kept for it before it was one (ext.Legacy).
type oldSync struct{}

func (oldSync) Manifest() ext.Manifest {
	return ext.Manifest{Name: "oldsync", Version: "1.0.0", API: ext.API}
}
func (oldSync) Start(context.Context, ext.Host) error { return nil }
func (oldSync) Stop(context.Context) error            { return nil }
func (oldSync) LegacySettings() map[string]string     { return map[string]string{"state": "oldsync"} }
func (oldSync) LegacyKey() bool                       { return true }

// What the stores refuse matches the API's errors; a change of the mail store wakes what OnChange was given; an
// extension's legacy claims (API 1.2) keep its state under the core's old name and its key the core's secret.
func TestTheStoresAreTheCores(t *testing.T) {
	h := NewFor(t, oldSync{}, nil)
	var woken atomic.Int32
	if err := h.OnChange(func(got ext.Mailbox) {
		if got == mb {
			woken.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	h.Started()
	m, err := h.Mail(mb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateFolder("INBOX"); !errors.Is(err, ext.ErrFolderExists) {
		t.Errorf("the inbox again: %v", err)
	}
	if err := m.DeleteFolder(m.Inbox()); !errors.Is(err, ext.ErrNotAllowed) {
		t.Errorf("deleting the inbox: %v", err)
	} else if !strings.Contains(err.Error(), "store:") {
		t.Errorf("the core's text is lost: %v", err)
	}
	if _, err := m.Append(m.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if woken.Load() == 0 {
		t.Error("a new message woke nothing")
	}
	s, err := h.Settings(mb, "state")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write([]byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if data, err := h.CoreSetting(mb, "oldsync"); err != nil || string(data) != `{"version":1}` {
		t.Fatalf("the core's setting: %q %v", data, err)
	}
	if _, err := h.CoreSetting(mb, "ext-oldsync-state"); err == nil {
		t.Fatal("the state went to the extension's namespace as well")
	}
	if k, err := h.Key(); err != nil || string(k) != Secret {
		t.Fatalf("the legacy extension's key: %v", err)
	}
	// Without the claims, the same key is in the extension's own namespace and the key is derived.
	plain := New(t, ext.Manifest{Name: "newsync", Version: "1.0.0", API: ext.API}, nil)
	s2, err := plain.Settings(mb, "state")
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.Write([]byte(`{"version":2}`)); err != nil {
		t.Fatal(err)
	}
	if data, err := plain.CoreSetting(mb, "ext-newsync-state"); err != nil || string(data) != `{"version":2}` {
		t.Fatalf("the namespace: %q %v", data, err)
	}
	if k, err := plain.Key(); err != nil || string(k) == Secret {
		t.Fatalf("an extension without the claim got the core's secret: %v", err)
	}
	cals, _ := h.Calendars()
	acc := ext.Account{Address: "one@example.com", Mailbox: mb}
	snap, err := cals.Snapshot(acc)
	if err != nil || len(snap.Calendars) == 0 {
		t.Fatalf("%+v %v", snap, err)
	}
	if _, err := cals.CreateEvent(acc, snap.Calendars[0].ID, []byte("not a calendar"), ext.PutOptions{}); !errors.Is(err, ext.ErrInvalidObject) {
		t.Errorf("an event that is not one: %v", err)
	}
}
