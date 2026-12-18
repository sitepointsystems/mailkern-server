// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package discovery

import (
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// FuzzDecode: whatever is sent, Decode either refuses it or gives a request within every limit.
func FuzzDecode(f *testing.F) {
	f.Add(`{"tenant":"` + tenantA + `","mailboxes":["` + mbOne.ID + `"],"text":"merger","after":0,"held":"only","limit":5}`)
	f.Add(`{"tenant":"` + tenantA + `","mailboxes":[]}`)
	f.Add(`{"tenant":"x","mailboxes":["../a"]}`)
	f.Add(`[]`)
	f.Fuzz(func(t *testing.T, body string) {
		req, q, ids, err := Decode(strings.NewReader(body))
		if err != nil {
			return
		}
		if !store.ValidStoreID(req.Tenant) || len(ids) == 0 || len(ids) > MaxMailboxes || !slices.IsSorted(ids) {
			t.Fatalf("%+v", req)
		}
		for _, id := range ids {
			if !store.ValidStoreID(id) {
				t.Fatalf("%q", id)
			}
		}
		if len(q.Text) > MaxText || len(q.From) > MaxText || len(q.To) > MaxText || len(q.Subject) > MaxText {
			t.Fatal("a text past its limit")
		}
		if q.Held != HeldInclude && q.Held != HeldOnly && q.Held != HeldExclude || req.Limit < 0 {
			t.Fatalf("%+v", q)
		}
		if _, err := q.conditions(); err != nil && err.Error() == "" {
			t.Fatal(err)
		}
	})
}

// FuzzCursor: a cursor read is one of the mailboxes given, and writes back as itself.
func FuzzCursor(f *testing.F) {
	f.Add(mbOne.ID + ".held." + strings.Repeat("a", 32))
	f.Add(mbOne.ID + "." + mbTwo.ID + ".42")
	f.Add(mbOne.ID + "." + mbTwo.ID + ".4294967296")
	f.Add("..")
	f.Fuzz(func(t *testing.T, c string) {
		ids := []string{mbOne.ID, mbTwo.ID}
		p, err := parseCursor(c, ids)
		if err != nil {
			return
		}
		if !slices.Contains(ids, p.mailbox) || p.String() != c {
			t.Fatalf("%q read as %+v", c, p)
		}
	})
}
