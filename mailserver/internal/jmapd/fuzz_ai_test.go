// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// FuzzAIThread: any bodies and senders give a thread text (#1467) that is valid UTF-8, at most the limit in
// characters, keeps no line that starts with ">", says truncated exactly when it cut, and keeps the newest text when it
// does; cutQuotes never grows a body. Never a panic.
func FuzzAIThread(f *testing.F) {
	for _, s := range []struct {
		a, b, from string
		max        int
	}{
		{"Yes.\n\nOn Mon, 1 Dec 2026 at 09:00, One <one@example.com> wrote:\n> Hi", "Shall we?", "A <a@example.org>", 1000},
		{"Ja.\nDen 1. dec. 2026 kl. 09.00 skrev One <one@example.com>:\nGammel", "> only a quote", "", 10},
		{"\xff\xfe broken UTF-8 \r\n> q\r\n", "-----Original Message-----\nFrom: x", "Name\r\nX-Injected: 1", 5},
		{strings.Repeat("ü", 100), "________________________________\nFrom: One", "b@example.org", 0},
	} {
		f.Add(s.a, s.b, s.from, s.max)
	}
	f.Fuzz(func(t *testing.T, a, b, from string, max int) {
		if max < 0 || max > 100_000 {
			max = maxAIThread
		}
		for _, body := range []string{a, b} {
			if cut := cutQuotes(body); len(cut) > len(strings.ReplaceAll(body, "\r\n", "\n")) {
				t.Fatalf("cutQuotes grew %q to %q", body, cut)
			}
		}
		at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		msgs := []threadMessage{{From: from, At: at.Add(time.Hour), Body: cutQuotes(b)}, {From: from, At: at, Body: cutQuotes(a)}}
		full, cut := buildThread(msgs, 1<<30)
		if cut {
			t.Fatal("cut under the limit")
		}
		got, truncated := buildThread(msgs, max)
		if !utf8.ValidString(got) || utf8.RuneCountInString(got) > max {
			t.Fatalf("%d characters, valid %v", utf8.RuneCountInString(got), utf8.ValidString(got))
		}
		if truncated != (utf8.RuneCountInString(full) > max) || !strings.HasSuffix(full, got) {
			t.Fatalf("truncated %v: %q of %q", truncated, got, full)
		}
		if !truncated && got != full {
			t.Fatalf("%q != %q", got, full)
		}
		for _, line := range strings.Split(full, "\n") {
			if strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") && !strings.HasPrefix(line, "From: ") {
				t.Fatalf("a quoted line is kept: %q", line)
			}
		}
	})
}
