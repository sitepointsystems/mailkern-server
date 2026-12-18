// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

func condition(t *testing.T, q string, in ...mailtext.In) mailtext.Condition {
	t.Helper()
	c, err := mailtext.ParseCondition(q, in...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Find answers over the segments and the messages in memory at once, and says which messages it knows nothing of. Its
// answer stays good while the index changes.
func TestFind(t *testing.T) {
	smallSearch(t)
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 8) // i: "uniquei", "shared" and i%3
	var blobs []string
	for _, m := range msgs {
		blobs = append(blobs, m.Blob)
	}
	conds := []mailtext.Condition{
		condition(t, "unique"), condition(t, "shared1 everyone"), condition(t, "shared1", mailtext.InSubject),
		condition(t, "report", mailtext.InSubject), condition(t, "..."), condition(t, `"everyone shared1"`), condition(t, "report everyone"),
	}
	find := func() *Found {
		t.Helper()
		f, err := h.Find(conds, blobs)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := find()
	for i := range blobs {
		if f.Held(i) {
			t.Fatal("held by an index that is not open")
		}
	}

	x := openSearch(t, s, mbA)
	for _, i := range []int{0, 1, 3, 4, 7} { // four in a segment, the last in memory
		if err := x.Index(blobs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if len(x.segments) != 1 || x.fresh.Len() != 1 {
		t.Fatalf("%d segments and %d in memory", len(x.segments), x.fresh.Len())
	}
	x.Remove(blobs[3])
	check := func(f *Found) {
		t.Helper()
		for i := range blobs {
			if want := slices.Contains([]int{0, 1, 4, 7}, i); f.Held(i) != want {
				t.Fatalf("message %d held: %v", i, !want)
			}
			if !f.Held(i) {
				continue
			}
			one := i%3 == 1
			for c, want := range []bool{true, one, false, true, false, one, true} { // the phrase by its words only
				if f.Meets(i, c) != want {
					t.Errorf("message %d, condition %d: %v", i, c, !want)
				}
			}
			if want := (searchindex.Row{HasSent: true, Sent: 1_796_472_000, From: "ada", Subject: "report " + string(rune('0'+i))}); f.Row(i) != want {
				t.Errorf("message %d: %+v", i, f.Row(i))
			}
		}
	}
	f = find()
	check(f)
	for _, i := range []int{2, 5, 6} {
		if err := x.Index(blobs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(x.Flush(), x.Purge()); err != nil {
		t.Fatal(err)
	}
	check(f) // from before the change
	if f = find(); !f.Held(2) || f.Held(3) {
		t.Fatal("the new state is not seen")
	}

	// After a start the first search does not wait for the indexer to open the index.
	again, err := newStore(s.root, noSyncFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if f, err := open(t, again, mbA).Find(conds, blobs); err != nil || !f.Held(0) || !f.Meets(0, 0) {
		t.Fatalf("after a start: %v", err)
	}
}

// A search of too many words has no answer, whatever the segments they are in.
func TestFindTooBroad(t *testing.T) {
	smallSearch(t)
	old := maxFindKeys
	t.Cleanup(func() { maxFindKeys = old })
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	m := searchMail(t, h, 0, 6)
	x := openSearch(t, s, mbA)
	catchUp(t, x, h)
	// "unique" starts six keys of the body
	for budget, ok := range map[int]bool{6: true, 5: false} {
		maxFindKeys = budget
		f, err := h.Find([]mailtext.Condition{condition(t, "unique", mailtext.InBody)}, []string{m[0].Blob})
		if ok && (err != nil || !f.Meets(0, 0)) || !ok && (!errors.Is(err, ErrSearchTooBroad) || f != nil) {
			t.Errorf("%d keys: %v, %v", budget, f, err)
		}
	}
	if x.isSuspect() {
		t.Fatal("a broad search is no damage")
	}
}

// The messages of a damaged segment count as not held, the others are still found, and the indexer is told.
func TestFindInADamagedIndex(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1<<30, indexerStart)
	h := open(t, s, mbA)
	searchMail(t, h, 0, 5)
	ix.drain(t)
	x := indexOf(s, mbA)
	if len(x.segments) != 1 || x.fresh.Len() != 1 {
		t.Fatalf("%d segments and %d in memory", len(x.segments), x.fresh.Len())
	}
	p, _ := Path(s.root, Loc{Kind: KindSearchSegment, Mailbox: mbA, Segment: x.segments[0].id})
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	data[strings.Index(string(data), "everyone")] ^= 1
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	live, _ := h.LiveBlobs()
	conds := []mailtext.Condition{condition(t, "everyone")}
	count := func() (held int, err error) {
		f, err := h.Find(conds, live)
		for i := range live {
			if f.Held(i) {
				held++
				if !f.Meets(i, 0) {
					t.Errorf("message %d is not found", i)
				}
			}
		}
		return held, err
	}
	if held, err := count(); held != 1 || !errors.Is(err, searchindex.ErrCorrupt) {
		t.Fatalf("%d held, %v", held, err)
	}
	ix.settle(t)
	if held, err := count(); held != 5 || err != nil {
		t.Fatalf("after the repair %d held, %v", held, err)
	}
}

func TestMessageIDKey(t *testing.T) {
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	m := appendText(t, h, h.Inbox(), "Message-ID: <One@Example.com>\r\n\r\nx\r\n")
	bare := appendText(t, h, h.Inbox(), "Subject: none\r\n\r\nx\r\n")
	for text, want := range map[string]bool{"one@example.com": true, " <ONE@example.com> ": true, "<one>": false, "two@example.com": false, "one@example.co": false} {
		key, ok := MessageIDKey(text)
		if !ok || m.MayHaveID(key) != want || !bare.MayHaveID(key) {
			t.Errorf("%q: %v, %v", text, ok, m.MayHaveID(key))
		}
	}
	for _, text := range []string{"", "one", "@example.com", "one@", "<one@example.com", "one@example.com>", "a b@example.com", "<a@b><c@d>", "<>"} {
		if _, ok := MessageIDKey(text); ok {
			t.Errorf("%q is taken for a Message-ID", text)
		}
	}
}
