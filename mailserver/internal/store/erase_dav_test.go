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

func TestAnErasureRemovesTheMailboxsCalendarsAndContacts(t *testing.T) {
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
	erased := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"}
	kept := store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "44444444-4444-4444-8444-444444444444"}
	for i, mb := range []store.Mailbox{erased, kept} {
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
	if err := st.BeginRemoval(erased, store.Removal{Erase: true, Erasure: "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"}); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishRemoval(erased); err != nil {
		t.Fatal(err)
	}
	tomb, _ := store.Path(root, store.Loc{Kind: store.KindErased, Mailbox: erased})
	for _, r := range []string{root, calRoot, cardRoot} {
		err := filepath.WalkDir(r, func(p string, _ fs.DirEntry, err error) error {
			if strings.Contains(p, erased.ID) && p != tomb {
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
