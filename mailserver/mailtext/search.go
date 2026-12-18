// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"slices"
	"strings"
)

// Condition is one text condition of a search: every term has to be in one of the fields. The words may be in
// different fields, the words of a phrase are in one. The word index answers it up to the phrases (store.Handle.Find),
// and a Reader answers it whole, the same way.
type Condition struct {
	In    []In
	Terms []Term
}

// ParseCondition reads what a person typed, to be looked for in the fields given, or in all of them without any. A
// text without a letter or digit gives a condition that no message meets.
func ParseCondition(q string, in ...In) (Condition, error) {
	if len(in) == 0 {
		in = allFields[:]
	}
	terms, err := ParseQuery(q)
	return Condition{In: in, Terms: terms}, err
}

// HasPhrase reports whether a message with all the words still has to be read, for their order.
func (c Condition) HasPhrase() bool {
	return slices.ContainsFunc(c.Terms, func(t Term) bool { return len(t.Words) > 1 })
}

// Reader answers conditions from the message itself. It reads of it only what they need, and once.
type Reader struct {
	*Message
	summary    *Summary
	text       *string
	head, body []string // the keys of the header's words, and of all
}

// NewReader is a Reader of m.
func NewReader(m *Message) *Reader { return &Reader{Message: m} }

// Summary is the message's summary.
func (r *Reader) Summary() Summary {
	if r.summary == nil {
		s := r.Message.Summary()
		r.summary = &s
	}
	return *r.summary
}

// Text is the message's text.
func (r *Reader) Text() string {
	if r.text == nil {
		t := r.Message.Text()
		r.text = &t
	}
	return *r.text
}

// keys are the keys the index has of the message, or with body false at least those of its header.
func (r *Reader) keys(body bool) []string {
	if r.body == nil && body {
		ws := headerWords(r.Summary())
		ws.Add(InBody, r.Text())
		r.body = ws.Keys()
	}
	if r.body != nil {
		return r.body
	}
	if r.head == nil {
		r.head = headerWords(r.Summary()).Keys()
	}
	return r.head
}

// Meets reports whether the message meets the condition.
func (r *Reader) Meets(c Condition) bool {
	if len(c.Terms) == 0 {
		return false
	}
	keys := r.keys(slices.Contains(c.In, InBody))
	for _, t := range c.Terms {
		for _, w := range t.Words {
			if !slices.ContainsFunc(c.In, func(in In) bool {
				key := Key(in, w)
				i, exact := slices.BinarySearch(keys, key)
				return exact || t.Prefix && i < len(keys) && strings.HasPrefix(keys[i], key)
			}) {
				return false
			}
		}
	}
	return r.HasPhrases(c)
}

// HasPhrases reports whether the message has each phrase of the condition in one of its fields. The other terms are
// not looked at: it is for a message the index found.
func (r *Reader) HasPhrases(c Condition) bool {
	for _, t := range c.Terms {
		if len(t.Words) > 1 && !slices.ContainsFunc(c.In, func(in In) bool { return hasPhrase(r.field(in), t.Words) }) {
			return false
		}
	}
	return true
}

func (r *Reader) field(in In) string {
	switch in {
	case InBody:
		return r.Text()
	case InSubject:
		return r.Summary().Subject
	case InFrom:
		return r.Summary().From
	case InTo:
		return r.Summary().To
	case InCc:
		return r.Summary().Cc
	}
	return r.Summary().Bcc
}

// hasPhrase reports whether the words, 1 to MaxQueryWords, stand next to each other in text, in their order.
func hasPhrase(text string, words []string) bool {
	found := false
	ends := uint32(0) // bit i: the last words read are words[0] to words[i]
	eachToken(text, MaxWordBytes, func(t token) bool {
		next := uint32(0)
		if !t.long {
			for i, w := range words {
				if (i == 0 || ends&(1<<(i-1)) != 0) && w == string(t.word) {
					next |= 1 << i
				}
			}
		}
		ends = next
		found = ends&(1<<(len(words)-1)) != 0
		return !found
	})
	return found
}
