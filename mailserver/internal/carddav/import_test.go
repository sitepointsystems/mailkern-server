// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package carddav

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func cardOutcomes(rs []ImportResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Outcome
	}
	return out
}

// An import stores each card with a PUT's checks; a second import of the same cards adds nothing; with replace a
// changed card is written over and keeps its id.
func TestImport(t *testing.T) {
	d := newDirect(t, nil)
	mb := accA.Mailbox
	snap, err := d.Snapshot(mb) // makes the first address book
	if err != nil {
		t.Fatal(err)
	}
	first := snap.Books[0].ID
	cards := [][]byte{
		vcf("ann"),
		[]byte(card3("bo", "Bo Example", "Example;Bo;;;")),
		[]byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:No UID\r\nEND:VCARD\r\n"),
		[]byte("BEGIN:VCARD\r\nVERSION:2.1\r\nN:Old\r\nEND:VCARD\r\n"),
		vcf("ann"), // the same UID later in the file
	}
	bookID, res, err := d.Import(mb, "", cards, false)
	if err != nil || bookID != first {
		t.Fatalf("%q, %v", bookID, err)
	}
	if got := cardOutcomes(res); !slices.Equal(got, []string{ImportCreated, ImportCreated, ImportInvalid, ImportInvalid, ImportExisting}) {
		t.Fatalf("outcomes %v", got)
	}
	if res[4].Card != res[0].Card || !strings.HasPrefix(res[0].Card, "c") {
		t.Fatalf("ids %+v", res)
	}
	snap, _ = d.Snapshot(mb)
	if len(snap.Cards) != 2 {
		t.Fatalf("%d cards", len(snap.Cards))
	}
	raw, err := d.Read(mb, snap.Card(res[1].Card))
	if err != nil || string(raw) != string(cards[1]) {
		t.Fatalf("read back %q, %v", raw, err)
	}

	_, before := d.Storage().States(mb)
	_, res, err = d.Import(mb, first, cards[:2], false)
	if err != nil || !slices.Equal(cardOutcomes(res), []string{ImportExisting, ImportExisting}) {
		t.Fatalf("again: %v %v", cardOutcomes(res), err)
	}
	changed := []byte(card3("bo", "Bo Changed", "Changed;Bo;;;"))
	_, res2, err := d.Import(mb, first, [][]byte{changed, cards[0]}, true)
	if err != nil || !slices.Equal(cardOutcomes(res2), []string{ImportReplaced, ImportUnchanged}) || res2[0].Card != res[1].Card {
		t.Fatalf("replace: %+v %v", res2, err)
	}
	ch, err := d.Storage().CardChanges(mb, before, 100)
	if err != nil || !slices.Equal(ch.Updated, []string{res[1].Card}) || len(ch.Created) != 0 {
		t.Fatalf("changes %+v %v", ch, err)
	}
	dir, _ := d.st.bookDir(mb, first)
	if files, _ := filepath.Glob(filepath.Join(dir, "*.vcf")); len(files) != 2 {
		t.Fatalf("%d files", len(files))
	}

	// Into a new address book; another account sees none of it; an unknown book is ErrNotFound.
	nb, err := d.ImportBook(mb, "")
	if err != nil || nb.DisplayName != "Imported" {
		t.Fatalf("%+v %v", nb, err)
	}
	if _, res, err = d.Import(mb, nb.ID, cards[:1], false); err != nil || res[0].Outcome != ImportCreated {
		t.Fatalf("into a new book: %+v %v", res, err)
	}
	if _, _, err := d.Import(mb, "00000000-0000-4000-8000-00000000abcd", cards[:1], false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown book: %v", err)
	}
	if s, _ := d.Snapshot(accB.Mailbox); len(s.Cards) != 0 {
		t.Fatal("another account sees the import")
	}
}

func TestImportLimits(t *testing.T) {
	big := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Big\r\nUID:big\r\nNOTE:" + strings.Repeat("x", 600) + "\r\nEND:VCARD\r\n")
	d := newDirect(t, func(c *Config) { c.MaxCards = 2; c.MaxResourceSize = 500 })
	mb := accA.Mailbox
	_, res, err := d.Import(mb, "", [][]byte{vcf("a"), big, vcf("b"), vcf("c")}, false)
	if err != nil || !slices.Equal(cardOutcomes(res), []string{ImportCreated, ImportTooLarge, ImportCreated, ImportFull}) {
		t.Fatalf("%v %v", cardOutcomes(res), err)
	}
	d = newDirect(t, func(c *Config) { c.MaxAccountBytes = int64(len(vcf("a")) + 10) })
	_, res, err = d.Import(mb, "", [][]byte{vcf("a"), vcf("b")}, false)
	if err != nil || !slices.Equal(cardOutcomes(res), []string{ImportCreated, ImportFull}) {
		t.Fatalf("account bytes: %v %v", cardOutcomes(res), err)
	}
	if _, _, err := d.Import(mb, "", make([][]byte, MaxImportCards+1), false); !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("too many: %v", err)
	}
}

func TestImportAllOrNothing(t *testing.T) {
	d := newDirect(t, nil)
	mb := accA.Mailbox
	importIndexFault = func() error { return errors.New("the disk is full") }
	defer func() { importIndexFault = nil }()
	if _, _, err := d.Import(mb, "", [][]byte{vcf("a"), vcf("b")}, false); err == nil {
		t.Fatal("the import did not fail")
	}
	importIndexFault = nil
	snap, _ := d.Snapshot(mb)
	dir, _ := d.st.bookDir(mb, snap.Books[0].ID)
	files, _ := filepath.Glob(filepath.Join(dir, "*.vcf"))
	if len(snap.Cards) != 0 || len(files) != 0 {
		t.Fatalf("%d cards, files %v", len(snap.Cards), files)
	}
}

func TestImportTime(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	d := newDirect(t, nil)
	n := d.cfg.MaxCards
	cards := make([][]byte, n)
	for i := range cards {
		cards[i] = vcf(fmt.Sprintf("u%d", i))
	}
	start := time.Now()
	_, res, err := d.Import(accA.Mailbox, "", cards, false)
	took := time.Since(start)
	if err != nil || res[n-1].Outcome != ImportCreated {
		t.Fatalf("%v", err)
	}
	if took > 25*time.Second {
		t.Fatalf("%d cards took %v", n, took)
	}
}
