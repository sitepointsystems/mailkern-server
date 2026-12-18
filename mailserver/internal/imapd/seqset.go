package imapd

import (
	"slices"
	"strconv"
)

// A sequence set (RFC 9051, 9: sequence-set): numbers and ranges separated by commas, where "*" is the largest
// number in use. It names message sequence numbers or, after UID, UIDs.

// maxSetRanges bounds the parts of one set (docs/MAILSERVER.md section 4: 1,000 items); a command is bounded
// too, but this keeps the work per message small.
const maxSetRanges = 1000

// seqRange is lo:hi as written; 0 stands for "*".
type seqRange struct{ lo, hi uint32 }

type seqSet []seqRange

// seqSet reads a sequence set.
func (p *parser) seqSet() (seqSet, error) {
	var set seqSet
	for {
		lo, err := p.seqNumber()
		if err != nil {
			return nil, err
		}
		hi := lo
		if p.peek() == ':' {
			p.i++
			if hi, err = p.seqNumber(); err != nil {
				return nil, err
			}
		}
		if len(set) == maxSetRanges {
			return nil, errSyntax
		}
		set = append(set, seqRange{lo, hi})
		if p.peek() != ',' {
			return set, nil
		}
		p.i++
	}
}

// seqNumber reads a non-zero 32-bit number or "*" (returned as 0).
func (p *parser) seqNumber() (uint32, error) {
	if p.peek() == '*' {
		p.i++
		return 0, nil
	}
	start := p.i
	for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
		p.i++
	}
	if p.i == start || p.b[start] == '0' || p.i-start > 10 {
		return 0, errSyntax
	}
	n, err := strconv.ParseUint(string(p.b[start:p.i]), 10, 32)
	if err != nil {
		return 0, errSyntax
	}
	return uint32(n), nil
}

// resolved is a set with "*" replaced, as sorted and merged ranges, for membership by binary search.
type resolved [][2]uint32

// resolve replaces "*" by max and orders each range (RFC 9051: 4:2 is 2:4).
func (s seqSet) resolve(max uint32) resolved {
	out := make(resolved, 0, len(s))
	for _, r := range s {
		lo, hi := r.lo, r.hi
		if lo == 0 {
			lo = max
		}
		if hi == 0 {
			hi = max
		}
		if lo > hi {
			lo, hi = hi, lo
		}
		out = append(out, [2]uint32{lo, hi})
	}
	slices.SortFunc(out, func(a, b [2]uint32) int {
		switch {
		case a[0] < b[0]:
			return -1
		case a[0] > b[0]:
			return 1
		}
		return 0
	})
	merged := out[:0]
	for _, r := range out {
		if n := len(merged); n > 0 && uint64(r[0]) <= uint64(merged[n-1][1])+1 {
			merged[n-1][1] = max32(merged[n-1][1], r[1])
			continue
		}
		merged = append(merged, r)
	}
	return merged
}

func max32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

func (r resolved) contains(n uint32) bool {
	i, _ := slices.BinarySearchFunc(r, n, func(rg [2]uint32, n uint32) int {
		switch {
		case rg[1] < n:
			return -1
		case rg[0] > n:
			return 1
		}
		return 0
	})
	return i < len(r) && r[i][0] <= n && n <= r[i][1]
}

// highest is the largest number the set names, 0 when it is empty.
func (r resolved) highest() uint32 {
	if len(r) == 0 {
		return 0
	}
	return r[len(r)-1][1]
}
