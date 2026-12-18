// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import (
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"slices"
	"testing"
)

// seal makes a file of the sections with every checksum right, so that the fuzzer gets past them and reaches the
// code that must not trust what they cover.
func seal(docs, postings, dict, blocks []byte, n uint32, keys uint64) []byte {
	var table []byte
	p := parser{b: blocks}
	restDict, restPost := dict, postings
	for len(p.b) > 0 {
		first := p.bytes(p.uvarint(MaxKeyBytes))
		dictLen := p.uvarint(uint64(len(restDict)))
		postLen := p.uvarint(uint64(len(restPost)))
		p.bytes(8)
		if p.bad {
			break // the rest as it is
		}
		dictSum := crc32.Checksum(restDict[:dictLen], castagnoli)
		postSum := crc32.Checksum(restPost[:postLen], castagnoli)
		table = appendBlock(table, string(first), dictLen, postLen, dictSum, postSum)
		restDict, restPost = restDict[dictLen:], restPost[postLen:]
	}
	if p.bad {
		table = append(table, blocks[min(len(table), len(blocks)):]...)
	}

	file := []byte(magic)
	var lengths [sections]uint64
	var sums [sections]uint32
	for i, b := range [sections][]byte{docs, postings, dict, table} {
		file = append(file, b...)
		lengths[i], sums[i] = uint64(len(b)), crc32.Checksum(b, castagnoli)
	}
	return append(file, footer(lengths, sums, n, keys)...)
}

// FuzzSegment opens, searches, checks and merges a segment of any content. Nothing may panic, the only error is
// ErrCorrupt, and one that passes Check is the same after a merge.
func FuzzSegment(f *testing.F) {
	rng := rand.New(rand.NewPCG(7, 7))
	for _, n := range []int{0, 1, 3, 40} {
		file := build(f, messages(rng, n))
		s := open(f, file)
		var sec [sections][]byte
		for i := range sec {
			sec[i] = file[s.offsets[i]:][:s.lengths[i]]
		}
		if !bytes.Equal(seal(sec[0], sec[1], sec[2], sec[3], uint32(n), s.keys), file) {
			f.Fatal("seal does not make the same file")
		}
		f.Add(sec[0], sec[1], sec[2], sec[3], uint32(n), s.keys)
	}
	f.Fuzz(func(t *testing.T, docs, postings, dict, blocks []byte, n uint32, keys uint64) {
		file := seal(docs, postings, dict, blocks, n, keys)
		s, err := Open(bytes.NewReader(file), int64(len(file)))
		if err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatal(err)
			}
			return
		}
		distinct := map[ID]bool{}
		for i := range s.Len() {
			distinct[s.ID(i)] = true
			s.Row(i)
		}
		for _, key := range []string{"", "b a", s.firstKey(), "\xff"} {
			if err := s.Exact(key, s.NewSet()); err != nil && !errors.Is(err, ErrCorrupt) {
				t.Fatal(err)
			}
			if _, err := s.Prefix(key, 100, s.NewSet()); err != nil && !errors.Is(err, ErrCorrupt) {
				t.Fatal(err)
			}
		}
		none := func(ID) bool { return false }
		if err := s.Check(); err != nil {
			if !errors.Is(err, ErrCorrupt) {
				t.Fatal(err)
			}
			if _, err := Merge(io.Discard, []*Segment{s}, none); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Check refuses it and a merge does not: %v", err)
			}
			return
		}
		var out bytes.Buffer
		count, err := Merge(&out, []*Segment{s}, none)
		if err != nil || count != len(distinct) {
			t.Fatalf("merged %d of %d messages: %v", count, len(distinct), err)
		}
		merged := open(t, out.Bytes())
		if err := merged.Check(); err != nil {
			t.Fatal(err)
		}
		if count < s.Len() {
			return // an id twice: the numbers differ
		}
		if merged.keys != s.keys {
			t.Fatalf("%d keys became %d", s.keys, merged.keys)
		}
		for i := range s.Len() {
			if s.ID(i) != merged.ID(i) || s.Row(i) != merged.Row(i) {
				t.Fatalf("message %d changed", i)
			}
		}
		for i := range s.blocks {
			entries, err := s.entries(i)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				a, b := s.NewSet(), merged.NewSet()
				if err := errors.Join(s.Exact(e.key, a), merged.Exact(e.key, b)); err != nil || !slices.Equal(a, b) {
					t.Fatalf("%q changed: %v", e.key, err)
				}
			}
		}
	})
}

func (s *Segment) firstKey() string {
	if len(s.blocks) == 0 {
		return ""
	}
	return s.blocks[0].first
}
