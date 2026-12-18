// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"errors"
	"math"
	"unicode"
	"unicode/utf8"
)

// MaxQueryWords bounds the words of one query, those of its phrases included (docs/SEARCH-INDEX.md, 4.9).
const MaxQueryWords = 16

// ErrTooManyWords is the error for a query of more than MaxQueryWords words. Dropping some of them would find
// messages that do not match.
var ErrTooManyWords = errors.New("mailtext: the query has too many words")

// Term is one thing a message must hold to match a query.
type Term struct {
	Words  []string // more than one is a phrase: the words next to each other, in this order
	Prefix bool     // Words has one word, and any word that starts with it matches
}

// ParseQuery reads what a person typed (RFC 8621, 4.4.1; docs/SEARCH-INDEX.md, 4.4). Every term must match. Text
// in double or single quotes is a phrase, with a backslash before a quote or a backslash in it. The words outside
// quotes match as the start of a word, and as the whole word when they have one character; a run of Han, Hiragana
// and Katakana is a phrase of its characters.
//
// A single quote with a letter or digit on its outer side is an apostrophe (don't), and a quote that is never
// closed is punctuation. A query without a letter or digit has no terms. A word longer than MaxWordBytes is kept:
// the index holds no such word, so it finds nothing there.
func ParseQuery(q string) ([]Term, error) {
	p := queryParser{q: q}
	plain := 0 // where the text outside quotes starts
	// Once a quote is found never to be closed, no later one of its kind is either: remembering it keeps the reading
	// of a query of many quotes linear.
	var unclosed [2]bool
	for i := 0; i < len(q); {
		kind := 0
		switch q[i] {
		case '"':
		case '\'':
			kind = 1
		default:
			i++
			continue
		}
		if unclosed[kind] || kind == 1 && wordBefore(q[:i]) {
			i++
			continue
		}
		end := closingQuote(q, i)
		if end < 0 {
			unclosed[kind] = true
			i++
			continue
		}
		if !p.words(plain, i) || !p.phrase(i+1, end) {
			return nil, ErrTooManyWords
		}
		i = end + 1
		plain = i
	}
	if !p.words(plain, len(q)) {
		return nil, ErrTooManyWords
	}
	return p.terms, nil
}

// closingQuote finds the quote that closes the one at open, or -1.
func closingQuote(q string, open int) int {
	for i := open + 1; i < len(q); i++ {
		switch {
		case q[i] == '\\':
			i++
		case q[i] == q[open] && (q[i] == '"' || !wordAfter(q[i+1:])):
			return i
		}
	}
	return -1
}

func wordBefore(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func wordAfter(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

type queryParser struct {
	q     string
	terms []Term
	count int // words so far
}

// words reads q[from:to] as text outside quotes; false when the query has too many words.
func (p *queryParser) words(from, to int) bool {
	runEnd := -1 // where the last term's run of single characters ends, when it is one
	eachToken(p.q[from:to], math.MaxInt, func(t token) bool {
		if p.count++; p.count > MaxQueryWords {
			return false
		}
		word := string(t.word)
		if t.single && t.start == runEnd {
			last := &p.terms[len(p.terms)-1]
			last.Words = append(last.Words, word)
		} else {
			p.terms = append(p.terms, Term{Words: []string{word}, Prefix: utf8.RuneCountInString(word) > 1})
		}
		runEnd = -1
		if t.single {
			runEnd = t.end
		}
		return true
	})
	return p.count <= MaxQueryWords
}

// phrase reads q[from:to] as the text in a pair of quotes. The backslashes can stay: like the quotes they escape,
// they only separate words.
func (p *queryParser) phrase(from, to int) bool {
	var words []string
	eachToken(p.q[from:to], math.MaxInt, func(t token) bool {
		words = append(words, string(t.word))
		p.count++
		return p.count <= MaxQueryWords
	})
	if len(words) > 0 {
		p.terms = append(p.terms, Term{Words: words})
	}
	return p.count <= MaxQueryWords
}
