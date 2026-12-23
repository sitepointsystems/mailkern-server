// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store_test

import (
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// An erasure (#1546 S1) with the real calendar and contacts storages: their accounts of the mailbox go, counted
// first, and another mailbox's stay as they were.

type noAuth struct{}

func (noAuth) Authenticate(w http.ResponseWriter, _ *http.Request) (caldav.Account, bool) {
	w.WriteHeader(http.StatusUnauthorized)
	return caldav.Account{}, false
}

type davFixture struct {
	st                      *store.Store
	root, calRoot, cardRoot string
	cst                     *caldav.Storage
	bst                     *carddav.Storage
}

// davStores is a store with the real calendar and contacts storages; each mailbox gets one message, two events and
// three cards.
func davStores(t *testing.T, mbs ...store.Mailbox) davFixture {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	root, calRoot, cardRoot := t.TempDir(), t.TempDir(), t.TempDir()
	st, err := store.New(root, log)
	if err != nil {
		t.Fatal(err)
	}
	cst, err := caldav.OpenStorage(calRoot, log)
	if err != nil {
		t.Fatal(err)
	}
	bst, err := carddav.OpenStorage(cardRoot, log)
	if err != nil {
		t.Fatal(err)
	}
	st.SetAccountStorages(cst, bst)
	cal, err := caldav.New(caldav.DefaultConfig(), noAuth{}, nil, cst, log)
	if err != nil {
		t.Fatal(err)
	}
	cards, err := carddav.NewDirect(bst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	for i, mb := range mbs {
		h, err := st.Open(mb)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil); err != nil {
			t.Fatal(err)
		}
		acc := caldav.Account{Address: "user" + string(rune('a'+i)) + "@example.com", Mailbox: mb}
		snap, err := cal.Snapshot(acc)
		if err != nil || len(snap.Calendars) == 0 {
			t.Fatalf("calendars %v %v", snap, err)
		}
		for j, uid := range []string{"event-1", "event-2"} {
			ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nUID:" + uid +
				"\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:2026120" + string(rune('1'+j)) + "T100000Z\r\nDTEND:2026120" + string(rune('1'+j)) + "T110000Z\r\nSUMMARY:Meeting\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
			if _, err := cal.CreateEvent(acc, snap.Calendars[0].ID, []byte(ics), caldav.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		books, err := cards.Snapshot(mb)
		if err != nil || len(books.Books) == 0 {
			t.Fatalf("books %v %v", books, err)
		}
		for _, uid := range []string{"card-1", "card-2", "card-3"} {
			vcf := "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Someone\r\nUID:" + uid + "\r\nEND:VCARD\r\n"
			if _, err := cards.CreateCard(mb, books.Books[0].ID, []byte(vcf)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return davFixture{st: st, root: root, calRoot: calRoot, cardRoot: cardRoot, cst: cst, bst: bst}
}

// noneLeft fails for any path with id in it under the three roots but except, and anything in their tmp/.
func (fx davFixture) noneLeft(t *testing.T, id, except string) {
	t.Helper()
	for _, r := range []string{fx.root, fx.calRoot, fx.cardRoot} {
		err := filepath.WalkDir(r, func(p string, _ fs.DirEntry, err error) error {
			if strings.Contains(p, id) && p != except {
				t.Errorf("left on disk: %s", p)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if tmp, _ := os.ReadDir(filepath.Join(r, "tmp")); len(tmp) != 0 {
			t.Errorf("%s/tmp holds %v", r, tmp)
		}
	}
}

// A tenant's erasure (#1569) with the real storages: all its accounts go, counted first; another tenant's stay.
func TestATenantErasureRemovesItsCalendarsAndContacts(t *testing.T) {
	a := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"}
	b := store.Mailbox{Tenant: a.Tenant, ID: "44444444-4444-4444-8444-444444444444"}
	other := store.Mailbox{Tenant: "55555555-5555-4555-8555-555555555555", ID: "66666666-6666-4666-8666-666666666666"}
	fx := davStores(t, a, b, other)
	st := fx.st
	if err := st.BeginTenantErasure(a.Tenant, "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishTenantErasure(a.Tenant); err != nil {
		t.Fatal(err)
	}
	tomb, _ := store.Path(fx.root, store.Loc{Kind: store.KindTenantErased, Mailbox: store.Mailbox{Tenant: a.Tenant}})
	fx.noneLeft(t, a.Tenant, tomb)
	e, err := st.TenantErased(a.Tenant)
	if err != nil || e.Counts.Messages != 2 || e.Counts.CalendarObjects != 4 || e.Counts.Contacts != 6 {
		t.Errorf("tombstone %+v %v", e, err)
	}
	if n, err := fx.cst.CountAccount(other); err != nil || n != 2 {
		t.Errorf("the other's events: %d %v", n, err)
	}
	if n, err := fx.bst.CountAccount(other); err != nil || n != 3 {
		t.Errorf("the other's cards: %d %v", n, err)
	}
	for _, s := range []store.AccountStorage{fx.cst, fx.bst} {
		if err := s.RemoveTenant("77777777-7777-4777-8777-777777777777"); err != nil {
			t.Errorf("a tenant with no accounts: %v", err)
		}
		if err := s.RemoveTenant("../x"); err == nil {
			t.Error("a bad id was removed")
		}
	}
}

func TestAnErasureRemovesTheMailboxsCalendarsAndContacts(t *testing.T) {
	erased := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"}
	kept := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "44444444-4444-4444-8444-444444444444"}
	fx := davStores(t, erased, kept)
	st, root, cst, bst := fx.st, fx.root, fx.cst, fx.bst
	if err := st.BeginRemoval(erased, store.Removal{Erase: true, Erasure: "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"}); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRemoval(erased); err != nil {
		t.Fatal(err)
	}
	tomb, _ := store.Path(root, store.Loc{Kind: store.KindErased, Mailbox: erased})
	fx.noneLeft(t, erased.ID, tomb)
	e, err := st.Erased(erased)
	if err != nil || e.Counts.Messages != 1 || e.Counts.CalendarObjects != 2 || e.Counts.Contacts != 3 {
		t.Errorf("tombstone %+v %v", e, err)
	}
	// the other mailbox has all it had
	if n, err := cst.CountAccount(kept); err != nil || n != 2 {
		t.Errorf("the other's events: %d %v", n, err)
	}
	if n, err := bst.CountAccount(kept); err != nil || n != 3 {
		t.Errorf("the other's cards: %d %v", n, err)
	}
	if h, err := st.Open(kept); err != nil {
		t.Fatal(err)
	} else if _, messages := h.Usage(); messages != 1 {
		t.Errorf("the other's messages: %d", messages)
	}
	// an account never used counts nothing and goes without an error
	never := store.Mailbox{Tenant: erased.Tenant, ID: "77777777-7777-4777-8777-777777777777"}
	for _, a := range []store.AccountStorage{cst, bst} {
		if n, err := a.CountAccount(never); err != nil || n != 0 {
			t.Errorf("never used: %d %v", n, err)
		}
		if err := a.RemoveAccount(never); err != nil {
			t.Error(err)
		}
	}
}
