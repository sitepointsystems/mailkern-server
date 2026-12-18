// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package searchindex is the segment file of a mailbox's word index (docs/SEARCH-INDEX.md, 4.3): which messages
// hold which word in which field. A segment is written once, by a Builder or a Merge, and never changed. The
// package knows nothing of the store: it reads an io.ReaderAt and writes an io.Writer.
//
// The file, every number an unsigned varint unless said:
//
//	"MKSIX" 1
//	docs      per message: its blob id (16 bytes) and its Row
//	postings  per key, in the order of the dictionary: the numbers of the messages holding it, each as the distance
//	          to the one before, the first to -1
//	dict      the keys in order, in blocks of 64: the bytes shared with the key before (0 for a block's first), the
//	          length of the rest, the rest, the number of messages, the length of its postings
//	blocks    per dict block: the length of its first key, that key, the block's length, the length of its keys'
//	          postings, the CRC-32C of each (4 bytes, big-endian)
//	footer    fixed size, big-endian: the lengths of the four sections (8 bytes each), their CRC-32C (4 bytes
//	          each), the messages (4 bytes), the keys (8 bytes), the CRC-32C of the footer so far, "MKSIX" 1
//
// The sections follow each other without a gap, so the lengths give the offsets. A message's number is its place in
// docs.
package searchindex

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sort"
	"strings"
)

// The sections, in the order of the file.
const (
	secDocs = iota
	secPostings
	secDict
	secBlocks
	sections
)

const (
	magic      = "MKSIX\x01"
	footerSize = sections*(8+4) + 4 + 8 + 4 + len(magic)
	blockKeys  = 64      // keys in a dict block; the last block can have fewer
	minEntry   = 5       // bytes of the shortest dict entry, of a key of one byte
	minBlock   = 12      // bytes of the shortest entry of the block table
	maxDocs    = 1 << 24 // messages in one segment, so the docs section stays under 4 GiB

	// MaxKeyBytes is the longest key: a field letter, a space and a word of mailtext.MaxWordBytes.
	MaxKeyBytes = 66
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// ErrCorrupt is a file that is not a whole segment as it was written: cut, damaged or of another version. The index
// is derived data, so the answer is to set the file aside and index its messages again.
var ErrCorrupt = errors.New("searchindex: the segment is damaged")

func corrupt(what string) error { return fmt.Errorf("%w: %s", ErrCorrupt, what) }

// Segment is an open segment. Its docs and its block table are in memory; the rest is read, and checked, when it is
// asked for. Several goroutines may use it at once.
type Segment struct {
	r       io.ReaderAt
	lengths [sections]int64
	sums    [sections]uint32
	offsets [sections]int64
	keys    uint64
	docs    []byte
	docAt   []uint32 // where each message starts in docs
	blocks  []block
}

// block is one dict block: where it and its keys' postings are, from the start of their sections.
type block struct {
	first            string
	dictAt, dictLen  int64
	postAt, postLen  int64
	dictSum, postSum uint32
}

// entry is one key of the dictionary.
type entry struct {
	key     string
	count   uint64 // messages
	at, end int64  // its postings, in those of its block
}

// Open reads the footer, the docs and the block table of the segment in the first size bytes of r. They are checked
// here, and every other part when it is read, so a damaged byte is never part of an answer. r stays in use until
// the segment is done with.
func Open(r io.ReaderAt, size int64) (*Segment, error) {
	if size < int64(len(magic)+footerSize) {
		return nil, corrupt("too short")
	}
	head, err := readAt(r, 0, int64(len(magic)))
	if err != nil {
		return nil, err
	}
	foot, err := readAt(r, size-int64(footerSize), int64(footerSize))
	if err != nil {
		return nil, err
	}
	sumAt := footerSize - len(magic) - 4
	if string(head) != magic || string(foot[sumAt+4:]) != magic {
		return nil, corrupt("not a segment of this version")
	}
	if crc32.Checksum(foot[:sumAt], castagnoli) != binary.BigEndian.Uint32(foot[sumAt:]) {
		return nil, corrupt("the footer's checksum")
	}

	s := &Segment{r: r}
	at, rest := int64(len(magic)), size-int64(len(magic)+footerSize)
	for i := range sections {
		n := binary.BigEndian.Uint64(foot[8*i:])
		if n > uint64(rest) {
			return nil, corrupt("the length of a section")
		}
		s.offsets[i], s.lengths[i] = at, int64(n)
		s.sums[i] = binary.BigEndian.Uint32(foot[8*sections+4*i:])
		at += int64(n)
		rest -= int64(n)
	}
	if rest != 0 {
		return nil, corrupt("bytes outside the sections")
	}
	docs := binary.BigEndian.Uint32(foot[12*sections:])
	s.keys = binary.BigEndian.Uint64(foot[12*sections+4:])
	if err := s.readDocs(docs); err != nil {
		return nil, err
	}
	if err := s.readBlocks(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Segment) readDocs(n uint32) error {
	if size := s.lengths[secDocs]; n > maxDocs || size < int64(n)*minDoc || size > int64(n)*maxDoc {
		return corrupt("the number of messages")
	}
	b, err := s.section(secDocs)
	if err != nil {
		return err
	}
	s.docs, s.docAt = b, make([]uint32, n)
	at := 0
	for i := range s.docAt {
		s.docAt[i] = uint32(at)
		if len(b)-at < idBytes {
			return corrupt("a message")
		}
		_, size, ok := decodeRow(b[at+idBytes:])
		if !ok {
			return corrupt("a message's row")
		}
		at += idBytes + size
	}
	if at != len(b) {
		return corrupt("bytes after the messages")
	}
	return nil
}

func (s *Segment) readBlocks() error {
	if s.keys > uint64(s.lengths[secDict])/minEntry {
		return corrupt("the number of keys")
	}
	n := int64(s.keys+blockKeys-1) / blockKeys
	if n > s.lengths[secBlocks]/minBlock {
		return corrupt("the number of blocks")
	}
	b, err := s.section(secBlocks)
	if err != nil {
		return err
	}
	s.blocks = make([]block, n)
	p := parser{b: b}
	var dictAt, postAt int64
	for i := range s.blocks {
		bl := block{dictAt: dictAt, postAt: postAt}
		bl.first = string(p.bytes(p.uvarint(MaxKeyBytes)))
		bl.dictLen = int64(p.uvarint(uint64(s.lengths[secDict] - dictAt)))
		bl.postLen = int64(p.uvarint(uint64(s.lengths[secPostings] - postAt)))
		sums := p.bytes(8)
		if p.bad || bl.first == "" || i > 0 && bl.first <= s.blocks[i-1].first {
			return corrupt("the block table")
		}
		bl.dictSum, bl.postSum = binary.BigEndian.Uint32(sums), binary.BigEndian.Uint32(sums[4:])
		dictAt += bl.dictLen
		postAt += bl.postLen
		s.blocks[i] = bl
	}
	if len(p.b) != 0 || dictAt != s.lengths[secDict] || postAt != s.lengths[secPostings] {
		return corrupt("the block table's lengths")
	}
	return nil
}

// Len is the number of messages.
func (s *Segment) Len() int { return len(s.docAt) }

// Size is the length of the segment's file.
func (s *Segment) Size() int64 {
	return s.offsets[secBlocks] + s.lengths[secBlocks] + int64(footerSize)
}

// Memory is about how many bytes the open segment takes in memory.
func (s *Segment) Memory() int64 {
	const perBlock = 72 // a block; the first keys are counted with the length of the block table
	return int64(len(s.docs)) + 4*int64(len(s.docAt)) + perBlock*int64(len(s.blocks)) + s.lengths[secBlocks]
}

// ID is the blob id of message n, 0 to Len()-1.
func (s *Segment) ID(n int) ID { return ID(s.docs[s.docAt[n]:][:idBytes]) }

// Row is the summary row of message n, 0 to Len()-1.
func (s *Segment) Row(n int) Row {
	r, _, _ := decodeRow(s.docs[s.docAt[n]+idBytes:])
	return r
}

// doc is message n as it is written in the file.
func (s *Segment) doc(n int) []byte {
	if n+1 < len(s.docAt) {
		return s.docs[s.docAt[n]:s.docAt[n+1]]
	}
	return s.docs[s.docAt[n]:]
}

// Exact adds the messages holding key to set, which is one of this segment's. After an error set is of no use.
func (s *Segment) Exact(key string, set Set) error {
	if len(s.blocks) == 0 {
		return nil
	}
	i := s.blockOf(key)
	entries, err := s.entries(i)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.key == key {
			return s.addPostings(i, []entry{e}, set)
		}
	}
	return nil
}

// Prefix adds the messages holding a key that starts with prefix to set, which is one of this segment's, and gives the
// number of those keys. Above maxKeys it stops counting and leaves set as it was. After an error set is of no use.
func (s *Segment) Prefix(prefix string, maxKeys int, set Set) (keys int, err error) {
	if len(s.blocks) == 0 {
		return 0, nil
	}
	from := s.blockOf(prefix)
	var found [][]entry // of each block, from the first
	for i := from; i < len(s.blocks) && (i == from || strings.HasPrefix(s.blocks[i].first, prefix)); i++ {
		entries, err := s.entries(i)
		if err != nil {
			return 0, err
		}
		lo := sort.Search(len(entries), func(j int) bool { return entries[j].key >= prefix })
		hi := lo
		for hi < len(entries) && strings.HasPrefix(entries[hi].key, prefix) {
			hi++
		}
		if keys += hi - lo; keys > maxKeys {
			return keys, nil
		}
		found = append(found, entries[lo:hi])
	}
	for i, entries := range found {
		if err := s.addPostings(from+i, entries, set); err != nil {
			return 0, err
		}
	}
	return keys, nil
}

// blockOf is the only block that can hold key, or the first one when key is before every key.
func (s *Segment) blockOf(key string) int {
	return max(0, sort.Search(len(s.blocks), func(i int) bool { return s.blocks[i].first > key })-1)
}

// addPostings adds the messages of entries, keys of block i, to set.
func (s *Segment) addPostings(i int, entries []entry, set Set) error {
	if len(entries) == 0 {
		return nil
	}
	post, err := s.postings(i)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := s.numbers(post, e, set.add); err != nil {
			return err
		}
	}
	return nil
}

// entries reads the keys of block i.
func (s *Segment) entries(i int) ([]entry, error) {
	bl := s.blocks[i]
	b, err := s.read(secDict, bl.dictAt, bl.dictLen, bl.dictSum)
	if err != nil {
		return nil, err
	}
	n := blockKeys
	if i == len(s.blocks)-1 {
		n = int(s.keys - uint64(i)*blockKeys)
	}
	entries := make([]entry, n)
	p := parser{b: b}
	var key []byte
	var at int64
	for j := range entries {
		shared := p.uvarint(uint64(len(key)))
		rest := p.bytes(p.uvarint(MaxKeyBytes - shared))
		count := p.uvarint(uint64(len(s.docAt)))
		size := int64(p.uvarint(uint64(bl.postLen - at)))
		key = append(key[:shared], rest...)
		e := entry{key: string(key), count: count, at: at, end: at + size}
		if p.bad || count == 0 || j == 0 && e.key != bl.first || j > 0 && e.key <= entries[j-1].key {
			return nil, corrupt("a dictionary block")
		}
		entries[j] = e
		at += size
	}
	if len(p.b) != 0 || at != bl.postLen || i+1 < len(s.blocks) && entries[n-1].key >= s.blocks[i+1].first {
		return nil, corrupt("a dictionary block's end")
	}
	return entries, nil
}

// postings reads the postings of the keys of block i.
func (s *Segment) postings(i int) ([]byte, error) {
	bl := s.blocks[i]
	return s.read(secPostings, bl.postAt, bl.postLen, bl.postSum)
}

// numbers yields the numbers of the messages holding e, in order, from the postings of its block.
func (s *Segment) numbers(post []byte, e entry, yield func(uint32)) error {
	p := parser{b: post[e.at:e.end]}
	next := uint64(0) // the lowest number that can follow
	for range e.count {
		gap := p.uvarint(uint64(len(s.docAt)) - next)
		if gap == 0 {
			return corrupt("the messages of a key")
		}
		next += gap
		yield(uint32(next - 1))
	}
	if len(p.b) != 0 {
		return corrupt("bytes after the messages of a key")
	}
	return nil
}

// Check reads the whole segment and returns nil when every part is as it was written.
func (s *Segment) Check() error {
	for _, sec := range []int{secPostings, secDict} {
		sum := crc32.New(castagnoli)
		n, err := io.Copy(sum, io.NewSectionReader(s.r, s.offsets[sec], s.lengths[sec]))
		if err != nil {
			return err
		}
		if n != s.lengths[sec] || sum.Sum32() != s.sums[sec] {
			return corrupt("a section's checksum")
		}
	}
	for i := range s.blocks {
		entries, err := s.entries(i)
		if err != nil {
			return err
		}
		post, err := s.postings(i)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := s.numbers(post, e, func(uint32) {}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Segment) section(sec int) ([]byte, error) {
	return s.read(sec, 0, s.lengths[sec], s.sums[sec])
}

// read reads n bytes of a section, from at, whose checksum is sum.
func (s *Segment) read(sec int, at, n int64, sum uint32) ([]byte, error) {
	b, err := readAt(s.r, s.offsets[sec]+at, n)
	if err != nil {
		return nil, err
	}
	if crc32.Checksum(b, castagnoli) != sum {
		return nil, corrupt("a checksum")
	}
	return b, nil
}

func readAt(r io.ReaderAt, at, n int64) ([]byte, error) {
	b := make([]byte, n)
	got, err := r.ReadAt(b, at)
	switch {
	case got == len(b):
		return b, nil
	case errors.Is(err, io.EOF):
		return nil, corrupt("the file ends early")
	}
	return nil, err
}

// parser takes values off the front of b. From the first that is missing or over its limit, bad is set and every
// value is zero.
type parser struct {
	b   []byte
	bad bool
}

func (p *parser) uvarint(limit uint64) uint64 {
	v, n := binary.Uvarint(p.b)
	if p.bad || n <= 0 || v > limit {
		p.bad = true
		return 0
	}
	p.b = p.b[n:]
	return v
}

func (p *parser) bytes(n uint64) []byte {
	if p.bad || n > uint64(len(p.b)) {
		p.bad = true
		return nil
	}
	b := p.b[:n]
	p.b = p.b[n:]
	return b
}
