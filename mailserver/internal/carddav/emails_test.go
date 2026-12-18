// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The domain icon lookups (#1480) read the contacts' addresses without making an address book.
func TestEmailsOnlyReads(t *testing.T) {
	d := newDirect(t, nil)
	mb := accA.Mailbox
	got, err := d.Emails(mb)
	if err != nil || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	acc, _ := d.st.accountDir(mb)
	if _, err := os.Stat(filepath.Join(acc, "addressbooks.json")); !os.IsNotExist(err) {
		t.Fatalf("an address book was made: %v", err)
	}
	snap, err := d.Snapshot(mb) // as a contacts client would
	if err != nil {
		t.Fatal(err)
	}
	card := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Someone\r\nUID:u1\r\nEMAIL;TYPE=work:someone@example.com\r\nEMAIL:other@example.org\r\nEND:VCARD\r\n")
	if _, err := d.CreateCard(mb, snap.Books[0].ID, card); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateCard(mb, snap.Books[0].ID, vcf("u2")); err != nil {
		t.Fatal(err)
	}
	got, err = d.Emails(mb)
	if err != nil || !slices.Equal(got, []string{"someone@example.com", "other@example.org"}) {
		t.Fatalf("%v %v", got, err)
	}
}
