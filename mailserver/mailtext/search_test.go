// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"fmt"
	"strings"
	"testing"
)

func readerOf(t testing.TB, msg string) *Reader {
	t.Helper()
	m, err := Read(strings.NewReader(msg), int64(len(msg)))
	if err != nil {
		t.Fatal(err)
	}
	return NewReader(m)
}

func TestReaderMeets(t *testing.T) {
	long := strings.Repeat("a", MaxWordBytes+1)
	r := readerOf(t, "From: Ada Lovelace <ada@example.com>\r\nTo: Bo <bo@example.org>\r\nCc: cy@example.net\r\n"+
		"Subject: The annual report\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"+
		"The kvartalsrapport of the the budget is here. A "+long+" b. 東京都 is far.\r\n")
	for _, c := range []struct {
		q    string
		in   []In
		want bool
	}{
		{"kvart", nil, true},
		{"rapport", nil, false}, // inside a word
		{"budget kvart", nil, true},
		{"budget lunch", nil, false},
		{"ada budget", nil, true}, // in two fields
		{"ada budget", []In{InBody}, false},
		{"ada", []In{InTo}, false},
		{"cy@example", []In{InCc}, true},
		{"cy", []In{InBcc}, false},
		{"annual", []In{InSubject}, true},
		{"annual", []In{InBody}, false},
		{"a", nil, true}, // a word of its own
		{"k", nil, false},
		{`"annual report"`, nil, true},
		{`"report annual"`, nil, false},
		{`"annual budget"`, nil, false},
		{`"the budget"`, nil, true}, // after "the the"
		{`"the report"`, nil, false},
		{`"annual rep"`, nil, false}, // a phrase is of whole words
		{`"ada lovelace ada"`, []In{InFrom}, true},
		{`"lovelace bo"`, nil, false}, // of two fields
		{`"a b"`, nil, false},         // the long word is between them
		{long, nil, false},
		{"東京", nil, true},
		{"京東", nil, false},
		{"東都", nil, false},
		{"京都", nil, true},
		{"...", nil, false},
	} {
		cond, err := ParseCondition(c.q, c.in...)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.Meets(cond); got != c.want {
			t.Errorf("%q in %q: %v", c.q, c.in, got)
		}
	}
	if _, err := ParseCondition(strings.Repeat("a ", MaxQueryWords+1)); err == nil {
		t.Error("too many words")
	}
}

// A message the parser refuses meets nothing.
func TestReaderOfNothing(t *testing.T) {
	cond, _ := ParseCondition("a")
	if NewReader(&Message{}).Meets(cond) {
		t.Fatal("it does")
	}
}

// A phrase of the longest query, and the index's limit of words: one it does not hold is not found by reading either.
func TestReaderLimits(t *testing.T) {
	words := strings.TrimSpace(strings.Repeat("a", 1) + strings.Repeat(" b", MaxQueryWords-1))
	phrase, err := ParseCondition(`"` + words + `"`)
	if err != nil {
		t.Fatal(err)
	}
	if !readerOf(t, "\r\nx a "+words+" b\r\n").Meets(phrase) || readerOf(t, "\r\n"+words[:len(words)-2]+"\r\n").Meets(phrase) {
		t.Error("the longest phrase")
	}
	var b strings.Builder
	b.WriteString("Subject: s\r\n\r\n")
	for i := range MaxWords {
		fmt.Fprintf(&b, "w%d ", i)
	}
	r := readerOf(t, b.String())
	for q, want := range map[string]bool{"s": true, fmt.Sprintf("w%d", MaxWords-2): true, fmt.Sprintf("w%d", MaxWords-1): false} {
		if c, _ := ParseCondition(q); r.Meets(c) != want {
			t.Errorf("%q: %v", q, !want)
		}
	}
}
