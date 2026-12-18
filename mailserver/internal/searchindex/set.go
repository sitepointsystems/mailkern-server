// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import "math/bits"

// Set is a set of one segment's messages, a bit for each number. Only sets of the same segment combine.
type Set []uint64

// NewSet is an empty set of the segment's messages.
func (s *Segment) NewSet() Set { return make(Set, (len(s.docAt)+63)/64) }

func (a Set) add(n uint32) { a[n/64] |= 1 << (n % 64) }

// Has reports whether message n is in the set.
func (a Set) Has(n int) bool { return a[n/64]&(1<<(n%64)) != 0 }

// Union adds the messages of b to a.
func (a Set) Union(b Set) {
	for i := range a {
		a[i] |= b[i]
	}
}

// Intersect leaves in a only the messages that are in b too.
func (a Set) Intersect(b Set) {
	for i := range a {
		a[i] &= b[i]
	}
}

// Len is the number of messages in the set.
func (a Set) Len() int {
	n := 0
	for _, w := range a {
		n += bits.OnesCount64(w)
	}
	return n
}
