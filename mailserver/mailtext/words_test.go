// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// wordsOf are the words of s in order, those over the limit marked with "!".
func wordsOf(s string, limit int) []string {
	var out []string
	eachToken(s, limit, func(t token) bool {
		w := string(t.word)
		if t.long {
			w = "!"
		}
		out = append(out, w)
		return true
	})
	return out
}

func TestTokens(t *testing.T) {
	long := strings.Repeat("a", MaxWordBytes)
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{" \t.,-\r\n", nil},
		{"Kvartalsrapport,", []string{"kvartalsrapport"}},
		{"ada.lovelace@example.com", []string{"ada", "lovelace", "example", "com"}},
		{"Q3 2027: 1.250,00", []string{"q3", "2027", "1", "250", "00"}},
		{"Smørrebrød ÆØÅ Ærø", []string{"smørrebrød", "æøå", "ærø"}}, // no folding of accents
		{"don't snake_case", []string{"don", "t", "snake", "case"}},
		{"ΣΊΣΥΦΟΣ МОСКВА", []string{"σίσυφοσ", "москва"}},
		{"Kelvin İx", []string{"kelvin", "ix"}}, // lower cases of fewer bytes
		{"١٢٣ ab٣", []string{"١٢٣", "ab٣"}},
		{"東京タワーtower", []string{"東", "京", "タ", "ワ", "ー", "tower"}},
		{"ひらがな、ｶﾅ", []string{"ひ", "ら", "が", "な", "ｶ", "ﾅ"}},
		{"二〇二七年", []string{"二", "〇", "二", "七", "年"}},
		{"한국어 검색", []string{"한국어", "검색"}}, // Hangul has spaces
		{"a\xffb\xc3", []string{"a", "b"}},
		{long + " " + long + "a b", []string{long, "!", "b"}},
		{strings.Repeat("é", MaxWordBytes/2) + " " + strings.Repeat("é", MaxWordBytes/2) + "e", []string{strings.Repeat("é", MaxWordBytes/2), "!"}},
	} {
		if got := wordsOf(c.in, MaxWordBytes); !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWordSet(t *testing.T) {
	ws := NewWordSet()
	ws.Add(InSubject, "Budget, budget")
	ws.Add(InBody, "the budget "+strings.Repeat("x", MaxWordBytes+1))
	if got, want := ws.Keys(), []string{"b budget", "b the", "s budget"}; !slices.Equal(got, want) || ws.Long != 1 || ws.Dropped != 0 {
		t.Fatalf("%q, want %q; %d long, %d dropped", got, want, ws.Long, ws.Dropped)
	}
}

// At most MaxWords distinct words are held; a word already held is still taken for another field.
func TestWordSetLimit(t *testing.T) {
	var b strings.Builder
	for i := range MaxWords + 5 {
		fmt.Fprintf(&b, "w%d ", i)
	}
	ws := NewWordSet()
	ws.Add(InBody, b.String())
	ws.Add(InSubject, "w0 another")
	keys := ws.Keys()
	if len(keys) != MaxWords+1 || ws.Dropped != 6 || !slices.Contains(keys, "s w0") || slices.Contains(keys, "s another") {
		t.Fatalf("%d keys, %d dropped", len(keys), ws.Dropped)
	}
}

// FuzzTokenize: the words of any text are in lower case, hold only letters and digits, are within the limit, stand in
// the text in order, and are the same words when the text is given in lower case already or with other separators.
func FuzzTokenize(f *testing.F) {
	for _, s := range []string{"Kvartalsrapport, 2027", "ada.lovelace@example.com", "東京タワーtower ー", "Kİẞ", "a\xff\xc3b", "ǅ Ⅰ ͅ", strings.Repeat("long", 20)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var words []string
		at := 0
		eachToken(s, MaxWordBytes, func(tok token) bool {
			w := string(tok.word)
			if tok.start < at || tok.end <= tok.start || tok.end > len(s) {
				t.Fatalf("%q: %q at %d to %d after %d", s, w, tok.start, tok.end, at)
			}
			at = tok.end
			if w == "" || !utf8.ValidString(w) || tok.long != (len(w) > MaxWordBytes) || len(w) > MaxWordBytes+utf8.UTFMax {
				t.Fatalf("%q: %q, long %v", s, w, tok.long)
			}
			if tok.single && utf8.RuneCountInString(w) != 1 {
				t.Fatalf("%q: %q is not one character", s, w)
			}
			for _, r := range w {
				if unicode.ToLower(r) != r || !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unspaced(r) {
					t.Fatalf("%q: %q holds %q", s, w, r)
				}
			}
			if !tok.long && strings.ToLower(s[tok.start:tok.end]) != w {
				t.Fatalf("%q: %q from %q", s, w, s[tok.start:tok.end])
			}
			if !tok.long {
				words = append(words, w)
			}
			return true
		})
		if again := wordsOf(strings.Join(words, "\n"), MaxWordBytes); !slices.Equal(again, words) {
			t.Fatalf("%q: %q, again %q", s, words, again)
		}
		if low := wordsOf(strings.ToLower(s), math.MaxInt); !slices.Equal(low, wordsOf(s, math.MaxInt)) {
			t.Fatalf("%q: %q in lower case", s, low)
		}
		ws := NewWordSet()
		ws.Add(InBody, s)
		if keys := ws.Keys(); !slices.IsSorted(keys) || len(keys) > len(words) || len(words) > 0 && !slices.Contains(keys, Key(InBody, words[0])) {
			t.Fatalf("%q: %q", s, keys)
		}
	})
}

func BenchmarkWords(b *testing.B) {
	text := strings.Repeat("Kvartalsrapport for 2027: the budget of ada.lovelace@example.com, smørrebrød and 1.250,00 more.\r\n", 500)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		NewWordSet().Add(InBody, text)
	}
}
