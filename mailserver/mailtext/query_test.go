// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// show writes terms as "kvart*" for the start of a word, "a" for a whole word and "(annual report)" for a phrase.
func show(terms []Term) string {
	var out []string
	for _, t := range terms {
		switch {
		case len(t.Words) > 1:
			out = append(out, "("+strings.Join(t.Words, " ")+")")
		case t.Prefix:
			out = append(out, t.Words[0]+"*")
		default:
			out = append(out, t.Words[0])
		}
	}
	return strings.Join(out, " ")
}

func TestParseQuery(t *testing.T) {
	long := strings.Repeat("a", MaxWordBytes+1)
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{` .,"" '' `, ""},
		{"Kvart", "kvart*"},
		{"budget  2027", "budget* 2027*"},
		{"ada@example", "ada* example*"},
		{"a b1", "a b1*"}, // one character is the whole word
		{"å", "å"},
		{`"Annual Report" 2027`, "(annual report) 2027*"},
		{`'annual report'`, "(annual report)"},
		{`"budget"`, "budget"}, // quotes ask for the word itself
		{`"say \"annual report\" now"`, "(say annual report now)"},
		{`'it\'s here'`, "(it s here)"},
		{`"a 'quoted' word"`, "(a quoted word)"},
		{`'a "quoted" word'`, "(a quoted word)"},
		{`"back\\" slash`, "back slash*"},
		{`"back\" slash`, "back* slash*"}, // the quote is escaped, so never closed
		{`"annual report`, "annual* report*"},
		{`annual"report card"2027`, "annual* (report card) 2027*"},
		{"don't panic", "don* t panic*"},
		{"don't panic, it's fine", "don* t panic* it* s fine*"}, // apostrophes, not a phrase
		{"'don't panic' now", "(don t panic) now*"},
		{`o'brien "annual report"`, "o brien* (annual report)"},
		{"東京", "(東 京)"},
		{"東", "東"},
		{"東京tower大阪", "(東 京) tower* (大 阪)"},
		{"東京、大阪", "(東 京) (大 阪)"},
		{"東京\"大阪\"神戸", "(東 京) (大 阪) (神 戸)"},
		{`"東京 tower"`, "(東 京 tower)"},
		{long, long + "*"},
	} {
		got, err := ParseQuery(c.in)
		if err != nil || show(got) != c.want {
			t.Errorf("%q: %q, %v, want %q", c.in, show(got), err, c.want)
		}
	}
}

func TestParseQueryWordLimit(t *testing.T) {
	some := func(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }
	for _, c := range []struct {
		in string
		ok bool
	}{
		{some(MaxQueryWords), true},
		{some(MaxQueryWords + 1), false},
		{`"` + some(MaxQueryWords) + `"`, true},
		{`"` + some(MaxQueryWords+1) + `"`, false},
		{some(MaxQueryWords-1) + ` "two words"`, false},
		{`"two words" ` + some(MaxQueryWords-1), false},
		{strings.Repeat("東", MaxQueryWords+1), false},
	} {
		terms, err := ParseQuery(c.in)
		if c.ok != (err == nil) || !c.ok && (!errors.Is(err, ErrTooManyWords) || terms != nil) {
			t.Errorf("%q: %q, %v", c.in, show(terms), err)
		}
	}
}

// A query of quotes that are never closed is read in linear time: were each looked for to the end, this one would
// take some 10^12 steps.
func TestParseQueryManyQuotes(t *testing.T) {
	if terms, err := ParseQuery(strings.Repeat(` ' \"`, 1<<20) + " 'a"); err != nil && !errors.Is(err, ErrTooManyWords) {
		t.Fatalf("%q, %v", show(terms), err)
	}
	if terms, err := ParseQuery(strings.Repeat(`\"`, 1<<20)); err != nil || len(terms) != 0 {
		t.Fatalf("%q, %v", show(terms), err)
	}
}

var escaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `'`, `\'`)

// FuzzQuery: any query gives terms within the limits or ErrTooManyWords; what is written from the terms reads back as
// the same terms; and any text put in quotes is the phrase of its words.
func FuzzQuery(f *testing.F) {
	for _, s := range []string{`kvart "annual report" 2027`, `'it\'s here' don't`, `"back\\" a"b'c`, `"open 'half" x'`, "東京tower ー a東", `\"' "`, "\xff\"\xc3\"", strings.Repeat("a ", 17)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		terms, err := ParseQuery(s)
		if err != nil {
			if !errors.Is(err, ErrTooManyWords) || len(wordsOf(s, math.MaxInt)) <= MaxQueryWords {
				t.Fatalf("%q: %v", s, err)
			}
		} else {
			var words, written []string
			for _, term := range terms {
				words = append(words, term.Words...)
				w := strings.Join(term.Words, " ")
				if term.Prefix {
					if len(term.Words) != 1 || utf8.RuneCountInString(w) < 2 {
						t.Fatalf("%q: %+v", s, term)
					}
				} else {
					w = `"` + w + `"`
				}
				written = append(written, w)
			}
			// No word is lost or made up, whatever the quotes.
			if all := wordsOf(s, math.MaxInt); len(words) > MaxQueryWords || !slices.Equal(words, all) {
				t.Fatalf("%q: %q, want the words %q", s, words, all)
			}
			again, err := ParseQuery(strings.Join(written, " "))
			if err != nil || fmt.Sprint(again) != fmt.Sprint(terms) {
				t.Fatalf("%q: %q, again %q, %v", s, show(terms), show(again), err)
			}
		}

		phrase := wordsOf(s, math.MaxInt)
		for _, q := range []string{`"`, `'`} {
			got, err := ParseQuery(q + escaper.Replace(s) + q)
			switch {
			case len(phrase) > MaxQueryWords:
				if !errors.Is(err, ErrTooManyWords) {
					t.Fatalf("%q in %s: %q, %v", s, q, show(got), err)
				}
			case err != nil || len(phrase) == 0 && len(got) != 0:
				t.Fatalf("%q in %s: %q, %v", s, q, show(got), err)
			case len(phrase) > 0 && (len(got) != 1 || got[0].Prefix || !slices.Equal(got[0].Words, phrase)):
				t.Fatalf("%q in %s: %q, want the phrase %q", s, q, show(got), phrase)
			}
		}
	})
}
