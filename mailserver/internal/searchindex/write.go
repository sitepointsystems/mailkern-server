// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import (
	"bufio"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"maps"
	"slices"
)

var errTooManyDocs = errors.New("searchindex: too many messages for one segment")

// Builder gathers messages in memory and writes them as a segment.
type Builder struct {
	docs  []byte
	ids   map[ID]struct{}
	lists map[string]*postingList
	mem   int64
}

// NewBuilder is a Builder without messages.
func NewBuilder() *Builder {
	return &Builder{ids: map[ID]struct{}{}, lists: map[string]*postingList{}}
}

// Len is the number of messages.
func (b *Builder) Len() int { return len(b.ids) }

// Memory is about how many bytes the messages take in memory.
func (b *Builder) Memory() int64 { return b.mem }

// Add takes one message and its keys, as mailtext.WordSet.Keys gives them. A message it already has, and one with a
// key that is empty or over MaxKeyBytes, is an error and changes nothing.
func (b *Builder) Add(id ID, row Row, keys []string) error {
	if _, ok := b.ids[id]; ok {
		return errors.New("searchindex: the message is already in the segment")
	}
	if len(b.ids) >= maxDocs {
		return errTooManyDocs
	}
	for _, key := range keys {
		if key == "" || len(key) > MaxKeyBytes {
			return errors.New("searchindex: a key is empty or too long")
		}
	}
	n := uint32(len(b.ids))
	b.ids[id] = struct{}{}
	before := len(b.docs)
	b.docs = appendDoc(b.docs, id, row)
	b.mem += int64(len(b.docs)-before) + 2*idBytes
	for _, key := range keys {
		l := b.lists[key]
		if l == nil {
			l = &postingList{}
			b.lists[key] = l
			b.mem += int64(len(key)) + 96 // the list, its first bytes and its place in the map
		}
		if l.next <= n { // a key given twice counts once
			l.add(n)
			b.mem += 2
		}
	}
	return nil
}

// Write writes the segment to w. Syncing and closing are the caller's.
func (b *Builder) Write(w io.Writer) error {
	sw := newWriter(w, b.docs, b.Len())
	for _, key := range slices.Sorted(maps.Keys(b.lists)) {
		sw.add(key, b.lists[key])
	}
	return sw.finish()
}

// postingList is the messages of one key, encoded as in the file.
type postingList struct {
	enc   []byte
	count uint64
	next  uint32 // the lowest number that can follow
}

func (l *postingList) add(n uint32) {
	l.enc = binary.AppendUvarint(l.enc, uint64(n-l.next)+1)
	l.count++
	l.next = n + 1
}

func (l *postingList) reset() { *l = postingList{enc: l.enc[:0]} }

// writer writes a segment's file. The postings go straight to out; the dictionary and the block table, which come
// after them, wait in memory. out keeps its first error until finish.
type writer struct {
	out          *bufio.Writer
	docs         int
	keys         uint64
	lengths      [sections]uint64
	sums         [sections]uint32
	dict, blocks []byte

	// the block being written
	first, last string // its keys
	dictAt      int    // where it starts in dict
	postLen     uint64
	postSum     uint32
}

func newWriter(w io.Writer, docs []byte, n int) *writer {
	sw := &writer{out: bufio.NewWriterSize(w, 64<<10), docs: n}
	sw.out.WriteString(magic)
	sw.write(secDocs, docs)
	return sw
}

func (w *writer) write(sec int, b []byte) {
	w.out.Write(b)
	w.lengths[sec] += uint64(len(b))
	w.sums[sec] = crc32.Update(w.sums[sec], castagnoli, b)
}

// add writes one key. Keys come in order.
func (w *writer) add(key string, l *postingList) {
	shared := 0
	if w.keys%blockKeys == 0 {
		w.endBlock()
		w.first = key
	} else {
		for shared < len(key) && shared < len(w.last) && key[shared] == w.last[shared] {
			shared++
		}
	}
	w.last = key
	w.keys++
	w.dict = binary.AppendUvarint(w.dict, uint64(shared))
	w.dict = binary.AppendUvarint(w.dict, uint64(len(key)-shared))
	w.dict = append(w.dict, key[shared:]...)
	w.dict = binary.AppendUvarint(w.dict, l.count)
	w.dict = binary.AppendUvarint(w.dict, uint64(len(l.enc)))
	w.write(secPostings, l.enc)
	w.postLen += uint64(len(l.enc))
	w.postSum = crc32.Update(w.postSum, castagnoli, l.enc)
}

// endBlock puts the block being written, if there is one, in the block table.
func (w *writer) endBlock() {
	if w.first == "" {
		return
	}
	dict := w.dict[w.dictAt:]
	w.blocks = appendBlock(w.blocks, w.first, uint64(len(dict)), w.postLen, crc32.Checksum(dict, castagnoli), w.postSum)
	w.first, w.dictAt, w.postLen, w.postSum = "", len(w.dict), 0, 0
}

func appendBlock(b []byte, first string, dictLen, postLen uint64, dictSum, postSum uint32) []byte {
	b = binary.AppendUvarint(b, uint64(len(first)))
	b = append(b, first...)
	b = binary.AppendUvarint(b, dictLen)
	b = binary.AppendUvarint(b, postLen)
	b = binary.BigEndian.AppendUint32(b, dictSum)
	return binary.BigEndian.AppendUint32(b, postSum)
}

func (w *writer) finish() error {
	w.endBlock()
	w.write(secDict, w.dict)
	w.write(secBlocks, w.blocks)
	w.out.Write(footer(w.lengths, w.sums, uint32(w.docs), w.keys))
	return w.out.Flush()
}

func footer(lengths [sections]uint64, sums [sections]uint32, docs uint32, keys uint64) []byte {
	b := make([]byte, 0, footerSize)
	for _, n := range lengths {
		b = binary.BigEndian.AppendUint64(b, n)
	}
	for _, sum := range sums {
		b = binary.BigEndian.AppendUint32(b, sum)
	}
	b = binary.BigEndian.AppendUint32(b, docs)
	b = binary.BigEndian.AppendUint64(b, keys)
	b = binary.BigEndian.AppendUint32(b, crc32.Checksum(b, castagnoli))
	return append(b, magic...)
}
