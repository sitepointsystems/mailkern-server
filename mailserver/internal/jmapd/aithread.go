// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// The text of a thread for AI assist (#1467, plan #1433 3.1): what Ai/summarize and Ai/draftReply send, built here
// from messages the session may read, never taken from the client.
//
//   - Each message gives its text body: its text/plain parts, or its HTML ones as text (mailtext). No attachment and
//     no other header goes along.
//   - Quoted earlier messages are cut: lines starting with ">", and everything from an "On … wrote:" line (or its
//     equivalent in the languages the webmail offers, or an "Original Message" line) on, since the thread holds
//     those messages themselves.
//   - Only the name and address of each sender go along, so a summary can say who asked what.
//   - The messages go oldest first. Over the limit, the whole is cut from the start, so the oldest text goes first,
//     and truncated says so.

// aiPartRead is the most decoded text read from one part: well over the limit, which counts characters.
const aiPartRead = 1 << 20

// threadMessage is one message's part of the text.
type threadMessage struct {
	From string
	At   time.Time
	Body string
}

// readThreadMessage reads a message's sender and its text body, the quotes cut.
func readThreadMessage(h *store.Handle, m store.Message) (threadMessage, error) {
	om, err := openMessage(h, m)
	if err != nil {
		return threadMessage{}, err
	}
	defer om.close()
	tm := threadMessage{At: m.InternalDate}
	if om.Parsed == nil {
		return tm, nil // beyond the parser's limits: no text
	}
	if raw, ok := mailtext.LastValue(om.Fields, "From"); ok {
		if list := mailtext.AsAddresses(raw); len(list) > 0 {
			a := list[0]
			tm.From = a.Email
			if a.Name != nil {
				tm.From = *a.Name + " <" + a.Email + ">"
			}
		}
	}
	text, _, _ := om.BodyLists()
	var parts []string
	for _, p := range text {
		if p.Type != "text/plain" && p.Type != "text/html" {
			continue
		}
		tb, err := om.textOf(p.Index, aiPartRead)
		if err != nil {
			continue
		}
		s := tb.Text
		if p.Type == "text/html" {
			s = mailtext.HTMLToLines(s)
		}
		parts = append(parts, s)
	}
	tm.Body = cutQuotes(strings.Join(parts, "\n"))
	return tm, nil
}

// buildThread joins the messages, oldest first, and cuts the whole to at most max characters from the start;
// truncated is whether it cut.
func buildThread(msgs []threadMessage, max int) (string, bool) {
	sorted := append([]threadMessage(nil), msgs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].At.Before(sorted[j].At) })
	var b strings.Builder
	for i, m := range sorted {
		if i > 0 {
			b.WriteString("\n\n---\n\n")
		}
		from := strings.TrimSpace(oneLine(m.From))
		if from == "" {
			from = "(unknown sender)"
		}
		b.WriteString("From: ")
		b.WriteString(from)
		b.WriteString("\n\n")
		b.WriteString(strings.TrimSpace(m.Body))
	}
	s := strings.ToValidUTF8(b.String(), "\uFFFD")
	n := utf8.RuneCountInString(s)
	if max < 0 {
		max = 0
	}
	if n <= max {
		return s, false
	}
	// drop the first n-max characters: the oldest text
	drop := n - max
	for i := range s {
		if drop == 0 {
			return s[i:], true
		}
		drop--
	}
	return "", true
}

// oneLine keeps a header value on one line.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s)
}

// quoteEnds are how mail programs end the line that starts a quoted earlier message, lower case: English, Danish
// and Norwegian, Swedish, German, French, Spanish, Italian, Dutch, Finnish, Polish and Portuguese.
var quoteEnds = []string{"wrote:", "skrev:", "schrieb:", "a écrit :", "a écrit:", "escribió:", "ha scritto:", "schreef:", "kirjoitti:", "napisał(a):", "napisał:", "escreveu:"}

// quoteStarts are the separators of a forwarded or quoted original, lower case.
var quoteStarts = []string{"-----original message-----", "-----oprindelig meddelelse-----", "-----ursprüngliche nachricht-----", "-----message d'origine-----", "-----mensaje original-----", "-----ursprungligt meddelande-----", "-----opprinnelig melding-----"}

// maxQuoteHeader is the longest "On … wrote:" line taken as one (two lines joined, when a program wrapped it).
const maxQuoteHeader = 300

// cutQuotes takes out a body's quoted lines, and everything from the start of a quoted earlier message on.
func cutQuotes(body string) string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		next := ""
		if i+1 < len(lines) {
			next = lines[i+1]
		}
		if quoteHeader(line, next) {
			break
		}
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimRight(strings.Join(out, "\n"), " \t\n")
}

// quoteHeader reports whether line (with the next, when a program wrapped it) starts a quoted earlier message.
func quoteHeader(line, next string) bool {
	t := strings.ToLower(strings.TrimSpace(line))
	if t == "" {
		return false
	}
	for _, s := range quoteStarts {
		if strings.HasPrefix(t, s) {
			return true
		}
	}
	if strings.HasPrefix(t, "________________") {
		n := strings.ToLower(strings.TrimSpace(next))
		for _, f := range []string{"from:", "fra:", "von:", "de :", "de:", "från:", "van:"} {
			if strings.HasPrefix(n, f) {
				return true
			}
		}
	}
	// a program's line names a date or an address ("On Mon, 1 Dec 2026 at 10:00, A Person <a@example.com> wrote:"),
	// so the user's own "Here is what I wrote:" is kept; some put the sender after the verb ("Den 1. dec. 2026 kl.
	// 09.00 skrev A Person <a@example.com>:")
	if quoteLine(t) {
		return true
	}
	// the same line wrapped in two: "On Mon, 1 Dec 2026 at 10:00, A Person" / "<a@example.com> wrote:"
	n := strings.ToLower(strings.TrimSpace(next))
	return n != "" && quoteOpener(t) && quoteLine(t+" "+n)
}

// quoteOpeners start the line of a quoted earlier message, lower case, in the languages of quoteEnds.
var quoteOpeners = []string{"on ", "den ", "am ", "le ", "el ", "il ", "op ", "em ", "w dniu "}

func quoteOpener(t string) bool {
	for _, w := range quoteOpeners {
		if strings.HasPrefix(t, w) {
			return true
		}
	}
	return false
}

// quoteLine reports whether a lower-case line is a program's "On … wrote:": at most maxQuoteHeader long, ending in
// ":", naming a date or an address, and ending in the verb or starting as such a line does and holding the verb.
func quoteLine(t string) bool {
	if len(t) > maxQuoteHeader || !strings.HasSuffix(t, ":") || !strings.ContainsAny(t, "0123456789@") {
		return false
	}
	for _, e := range quoteEnds {
		if strings.HasSuffix(t, e) {
			return true
		}
		if quoteOpener(t) && strings.Contains(t, " "+strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(e, ":")), " ")+" ") {
			return true
		}
	}
	return false
}
