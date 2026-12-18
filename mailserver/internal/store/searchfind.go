// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"io"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// maxFindKeys is how many keys of the dictionaries one search looks at, over all its words: the key of a whole word in
// each field and segment, and every key that starts with a typed one. Two letters take some 20,000 keys at 100,000
// messages, so only a filter of very many short words comes near it. Tests lower it.
var maxFindKeys = 4 << 20

// ErrSearchTooBroad is a search whose words are the start of too many others.
var ErrSearchTooBroad = errors.New("store: the words of the search are the start of too many words")

// Found is what the word index says of some messages. It stays good when the index changes.
type Found struct {
	segments []*searchindex.Segment
	sets     [][]searchindex.Set // the messages of each segment that meet each condition
	places   []place             // of each message asked for; segment -1 when the index does not hold it
}

// Find looks up which of the messages, given by their blob ids, meet each of the conditions, as far as the index can
// tell: that a message has the words of a phrase, not their order. A message the index does not hold has to be read
// (mailtext.Reader). After ErrSearchTooBroad there is no answer; with any other error there is one, in which the
// messages of the part that could not be read count as not held.
func (h *Handle) Find(conds []mailtext.Condition, blobs []string) (*Found, error) {
	out := &Found{places: make([]place, len(blobs))}
	for i := range out.places {
		out.places[i].segment = -1
	}
	x, err := h.s.searchOf(h.mb) // after a start often before the indexer has come to it
	if err != nil {
		return out, err
	}
	err = x.look(func(segments []*searchindex.Segment) error {
		budget := maxFindKeys
		var failed error
		usable := make([]bool, len(segments))
		sets := make([][]searchindex.Set, len(segments))
		for i, seg := range segments {
			usable[i] = true
			for _, c := range conds {
				set, err := findIn(seg, c, &budget)
				if errors.Is(err, ErrSearchTooBroad) {
					return err
				}
				if err != nil {
					failed, usable[i] = errors.Join(failed, err), false
					break
				}
				sets[i] = append(sets[i], set)
			}
		}
		out.segments, out.sets = segments, sets
		for i, blob := range blobs {
			if at, ok := x.placeOf(blob); ok && usable[at.segment] {
				out.places[i] = at
			}
		}
		return failed
	})
	if errors.Is(err, ErrSearchTooBroad) {
		return nil, err
	}
	return out, err
}

// findIn is the messages of a segment that have every word of the condition in one of its fields.
func findIn(seg *searchindex.Segment, c mailtext.Condition, budget *int) (searchindex.Set, error) {
	var all searchindex.Set
	for _, t := range c.Terms {
		for _, w := range t.Words {
			set := seg.NewSet()
			for _, in := range c.In {
				key, keys := mailtext.Key(in, w), 1
				var err error
				if t.Prefix {
					keys, err = seg.Prefix(key, *budget, set)
				} else {
					err = seg.Exact(key, set)
				}
				if err != nil {
					return nil, err
				}
				if *budget -= keys; *budget < 0 {
					return nil, ErrSearchTooBroad
				}
			}
			if all == nil {
				all = set
			} else {
				all.Intersect(set)
			}
		}
	}
	if all == nil { // no words: no message
		all = seg.NewSet()
	}
	return all, nil
}

// SearchReader opens a message for the conditions the index leaves open: all of one it does not hold, and the phrases
// of one it does. A message that cannot be read answers as one without a word. done lets go of the file.
func (h *Handle) SearchReader(m Message) (r *mailtext.Reader, done func()) {
	msg := &mailtext.Message{}
	done = func() {}
	if rc, err := h.OpenMessage(m); err == nil {
		done = func() { rc.Close() }
		if ra, ok := rc.(io.ReaderAt); ok {
			if read, err := mailtext.Read(ra, m.Size); err == nil {
				msg = read
			}
		}
	}
	return mailtext.NewReader(msg), done
}

// Held reports whether the index holds message i of those asked for. Only then Meets and Row may be asked.
func (f *Found) Held(i int) bool { return f.places[i].segment >= 0 }

// Meets reports whether message i has the words of condition c.
func (f *Found) Meets(i, c int) bool {
	at := f.places[i]
	return f.sets[at.segment][c].Has(int(at.number))
}

// Row is the summary row of message i.
func (f *Found) Row(i int) searchindex.Row {
	at := f.places[i]
	return f.segments[at.segment].Row(int(at.number))
}
