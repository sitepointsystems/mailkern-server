// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

// Limits of the words of one message.
const (
	MaxWordBytes = 64     // a longer word is not indexed (base64 runs, long tokens)
	MaxWords     = 20_000 // distinct words, whatever the fields they are in
)

// token is one word of a text.
type token struct {
	word       []byte // lower case; cut short when it is longer than the limit asked for
	long       bool   // longer than the limit
	single     bool   // a character that is a word of its own
	start, end int    // its bytes in the text
}

// eachToken calls yield for every word of s in order, until it returns false. A word is a run of letters and
// digits in lower case, and each character of a script written without spaces between words is a word of its own.
// At most limit bytes and a character of a word are kept. The word is valid until yield returns.
func eachToken(s string, limit int, yield func(token) bool) {
	buf := make([]byte, 0, MaxWordBytes+utf8.UTFMax)
	start, long := -1, false
	flush := func(end int) bool {
		if start < 0 {
			return true
		}
		t := token{word: buf, long: long, start: start, end: end}
		ok := yield(t)
		buf, start, long = buf[:0], -1, false
		return ok
	}
	for i := 0; i < len(s); {
		r, n := rune(s[i]), 1
		var letter, single bool
		if r < utf8.RuneSelf {
			if 'A' <= r && r <= 'Z' {
				r += 'a' - 'A'
			}
			letter = 'a' <= r && r <= 'z' || '0' <= r && r <= '9'
		} else {
			r, n = utf8.DecodeRuneInString(s[i:])
			single = unspaced(r)
			letter = single || unicode.IsLetter(r) || unicode.IsDigit(r)
			r = unicode.ToLower(r)
		}
		if !letter || single {
			if !flush(i) {
				return
			}
		}
		if single {
			buf = utf8.AppendRune(buf, r)
			ok := yield(token{word: buf, single: true, start: i, end: i + n})
			if buf = buf[:0]; !ok {
				return
			}
		} else if letter {
			if start < 0 {
				start = i
			}
			if !long {
				buf = utf8.AppendRune(buf, r)
				long = len(buf) > limit
			}
		}
		i += n
	}
	flush(len(s))
}

// unspaced reports a character of Han, Hiragana or Katakana. The prolonged sound marks are written inside Katakana
// words, but Unicode gives them to no one script.
func unspaced(r rune) bool {
	return r >= 0x2E80 && (unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana) || r == 'ー' || r == 'ｰ')
}

// In is a field the index holds words of: the letter its keys start with.
type In byte

const (
	InBody    In = 'b'
	InSubject In = 's'
	InFrom    In = 'f'
	InTo      In = 't'
	InCc      In = 'c'
	InBcc     In = 'x'
)

var allFields = [...]In{InBody, InSubject, InFrom, InTo, InCc, InBcc}

// Key is a word's key in the index's dictionary: "s budget" for budget in a subject.
func Key(in In, word string) string { return string([]byte{byte(in), ' '}) + word }

// WordSet gathers the distinct words of one message, each once per field it is in.
type WordSet struct {
	Long    int // words over MaxWordBytes, not held
	Dropped int // words met after MaxWords distinct ones, not held

	words map[string]uint8 // a bit for each of allFields
}

// NewWordSet is an empty set.
func NewWordSet() *WordSet { return &WordSet{words: map[string]uint8{}} }

// Add takes the words of text, which is in the field in.
func (ws *WordSet) Add(in In, text string) {
	bit := uint8(1) << slices.Index(allFields[:], in)
	eachToken(text, MaxWordBytes, func(t token) bool {
		if t.long {
			ws.Long++
			return true
		}
		have, held := ws.words[string(t.word)]
		switch {
		case !held && len(ws.words) >= MaxWords:
			ws.Dropped++
		case have&bit == 0:
			ws.words[string(t.word)] = have | bit
		}
		return true
	})
}

// Keys are the keys of every word in every field it is in, sorted.
func (ws *WordSet) Keys() []string {
	keys := make([]string, 0, len(ws.words))
	for w, fields := range ws.words {
		for i, in := range allFields {
			if fields&(1<<i) != 0 {
				keys = append(keys, Key(in, w))
			}
		}
	}
	slices.Sort(keys)
	return keys
}
