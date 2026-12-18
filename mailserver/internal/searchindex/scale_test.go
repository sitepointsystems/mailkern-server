// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import (
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// TestScale holds the size of a segment of 100,000 messages to what the design measured with its prototype
// (docs/SEARCH-INDEX.md, 4.3): 65 MiB, within 10%. It runs only with MK_SEARCH_SCALE=1, because it takes minutes.
//
// The design's generator was not kept. This one makes the mail its section 1 describes: 150 to 800 words a message
// on a Zipf curve over 40,000 words, and a vocabulary for each writer. What the document does not say (the curve, the
// number of writers and how many write at a time) is chosen to give the design's numbers of keys and postings, and
// those are checked too: without them the sizes cannot be compared.
func TestScale(t *testing.T) {
	if os.Getenv("MK_SEARCH_SCALE") != "1" {
		t.Skip("MK_SEARCH_SCALE=1 runs it")
	}
	const (
		docs       = 100_000
		perSegment = 2_000 // as the index writes them (4.6), merged 8 at a time
		writers    = 24
		atATime    = 8
		vocabulary = 40_000
		mib        = 1 << 20
	)
	rng := rand.New(rand.NewPCG(9, 9))
	word := func(letters int) string {
		b := make([]byte, letters)
		for i := range b {
			b[i] = byte('a' + rng.IntN(26))
		}
		return string(b)
	}
	var vocabularies [writers][]string
	for w := range vocabularies {
		for range vocabulary {
			vocabularies[w] = append(vocabularies[w], word(5+rng.IntN(7)))
		}
	}
	zipf := rand.NewZipf(rng, 1.15, 10, vocabulary-1)

	dir := t.TempDir()
	files := 0
	create := func(write func(io.Writer) error) *Segment {
		t.Helper()
		files++
		file, err := os.Create(filepath.Join(dir, fmt.Sprint(files)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		if err := write(file); err != nil {
			t.Fatal(err)
		}
		if err := file.Sync(); err != nil {
			t.Fatal(err)
		}
		info, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		s, err := Open(file, info.Size())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	merge := func(segs []*Segment, dead func(ID) bool) *Segment {
		t.Helper()
		return create(func(w io.Writer) error {
			_, err := Merge(w, segs, dead)
			return err
		})
	}
	none := func(ID) bool { return false }

	start := time.Now()
	var segs []*Segment
	b := NewBuilder()
	postings := 0
	for i := range docs {
		words := vocabularies[i*(writers/atATime)/docs*atATime+rng.IntN(atATime)]
		text := func(n int) string {
			var sb strings.Builder
			for range n {
				sb.WriteString(words[zipf.Uint64()])
				sb.WriteByte(' ')
			}
			return sb.String()
		}
		name := func() string { return words[rng.IntN(200)] + " " + words[rng.IntN(200)] }
		address := func(name string) string { return name + " " + strings.ReplaceAll(name, " ", ".") + "@example.com" }
		var id ID
		binary.BigEndian.PutUint64(id[:], rng.Uint64())
		binary.BigEndian.PutUint64(id[8:], rng.Uint64())
		subject, from, to := text(5), name(), name()
		ws := mailtext.NewWordSet()
		ws.Add(mailtext.InSubject, subject)
		ws.Add(mailtext.InFrom, address(from))
		ws.Add(mailtext.InTo, address(to))
		ws.Add(mailtext.InBody, text(150+rng.IntN(651)))
		if i%1000 == 0 {
			ws.Add(mailtext.InBody, "kvartalsrapport")
		}
		if i%20 == 0 {
			ws.Add(mailtext.InBody, "projektplan")
		}
		keys := ws.Keys()
		postings += len(keys)
		row := Row{HasSent: true, Sent: 1_640_995_200 + rng.Int64N(157_000_000), From: from, To: to, Subject: subject}
		if err := b.Add(id, row, keys); err != nil {
			t.Fatal(err)
		}
		if b.Len() == perSegment {
			segs = append(segs, create(b.Write))
			b = NewBuilder()
		}
	}
	t.Logf("%d segments made in %v", len(segs), time.Since(start).Round(time.Millisecond))

	for len(segs) > 1 {
		start = time.Now()
		var merged []*Segment
		for group := range slices.Chunk(segs, 8) {
			merged = append(merged, merge(group, none))
		}
		t.Logf("merged to %d in %v", len(merged), time.Since(start).Round(time.Millisecond))
		segs = merged
	}
	s := segs[0]
	start = time.Now()
	purged := merge(segs, func(id ID) bool { return id == s.ID(docs/2) })
	t.Logf("one message purged in %v", time.Since(start).Round(time.Millisecond))
	if purged.Len() != docs-1 {
		t.Errorf("the purge left %d messages", purged.Len())
	}
	start = time.Now()
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	t.Logf("checked in %v", time.Since(start).Round(time.Millisecond))

	start = time.Now()
	rare, common, prefixed := s.NewSet(), s.NewSet(), s.NewSet()
	if err := s.Exact("b kvartalsrapport", rare); err != nil {
		t.Fatal(err)
	}
	if err := s.Exact("b projektplan", common); err != nil {
		t.Fatal(err)
	}
	rare.Intersect(common)
	t.Logf("two words and their intersection in %v", time.Since(start))
	if rare.Len() != docs/1000 || common.Len() != docs/20 {
		t.Errorf("the planted words are in %d and %d messages", rare.Len(), common.Len())
	}
	start = time.Now()
	prefixKeys, err := s.Prefix("b pr", docs*mailtext.MaxWords, prefixed)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a prefix of %d keys and %d messages in %v", prefixKeys, prefixed.Len(), time.Since(start))

	near := func(what string, got, want float64) {
		t.Helper()
		t.Logf("%s: %.2f, the design's %.2f", what, got, want)
		if got < 0.9*want || got > 1.1*want {
			t.Errorf("%s: not within 10%%", what)
		}
	}
	near("keys, millions", float64(s.keys)/1e6, 1.048)
	near("postings, millions", float64(postings)/1e6, 32.6)
	size := int64(len(magic) + footerSize)
	for i, name := range []string{"docs", "postings", "dict", "blocks"} {
		t.Logf("%s: %.2f MiB", name, float64(s.lengths[i])/mib)
		size += s.lengths[i]
	}
	near("the segment, MiB", float64(size)/mib, 65)
}
