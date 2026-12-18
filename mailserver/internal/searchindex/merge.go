// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import (
	"io"
	"math"
)

// Merge writes the messages of segs, in that order, to w as one segment, without those dead reports, and returns
// how many it wrote. The result is, byte for byte, what a Builder given the same messages writes. A message in
// several of segs is taken from the first. With one segment it is a purge.
//
// Everything read is checked, so damage never moves into the new segment: the error is then ErrCorrupt, and Check
// tells which of segs has it. After any error what was written to w is of no use.
func Merge(w io.Writer, segs []*Segment, dead func(ID) bool) (int, error) {
	var docs []byte
	live := map[ID]struct{}{}
	cursors := make([]*cursor, len(segs))
	for i, s := range segs {
		c := &cursor{s: s, numbers: make([]uint32, s.Len())}
		for n := range c.numbers {
			id := s.ID(n)
			if _, ok := live[id]; ok || dead(id) {
				c.numbers[n] = gone
				continue
			}
			c.numbers[n] = uint32(len(live))
			live[id] = struct{}{}
			docs = append(docs, s.doc(n)...)
		}
		if len(live) > maxDocs {
			return 0, errTooManyDocs
		}
		if err := c.load(); err != nil {
			return 0, err
		}
		cursors[i] = c
	}

	sw := newWriter(w, docs, len(live))
	var list postingList
	for {
		least := "" // the first key any of them still has
		for _, c := range cursors {
			if len(c.entries) > 0 && (least == "" || c.entries[0].key < least) {
				least = c.entries[0].key
			}
		}
		if least == "" {
			return len(live), sw.finish()
		}
		list.reset()
		for _, c := range cursors {
			if len(c.entries) == 0 || c.entries[0].key != least {
				continue
			}
			err := c.s.numbers(c.postings, c.entries[0], func(n uint32) {
				if n = c.numbers[n]; n != gone {
					list.add(n)
				}
			})
			if err != nil {
				return 0, err
			}
			if c.entries = c.entries[1:]; len(c.entries) == 0 {
				if err := c.load(); err != nil {
					return 0, err
				}
			}
		}
		if list.count > 0 {
			sw.add(least, &list)
		}
	}
}

// gone is the new number of a message that is left out.
const gone = math.MaxUint32

// cursor goes through the keys of one segment in order.
type cursor struct {
	s        *Segment
	numbers  []uint32 // the new number of each message
	block    int      // the next to load
	entries  []entry  // what is left of the loaded block; empty at the end of the segment
	postings []byte   // of the loaded block
}

func (c *cursor) load() (err error) {
	if c.block == len(c.s.blocks) {
		return nil
	}
	if c.entries, err = c.s.entries(c.block); err != nil {
		return err
	}
	c.postings, err = c.s.postings(c.block)
	c.block++
	return err
}
