// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"html"
	"strings"
	"unicode"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Limits of the text a search reads.
const (
	MaxPartText = 1 << 20 // decoded text read per part
	MaxText     = 4 << 20 // text read per message
)

// Text is the message's text/plain and text/html parts as plain text, within MaxText.
func (m *Message) Text() string {
	if m.Parsed == nil {
		return ""
	}
	var b strings.Builder
	for _, pt := range m.Parsed.Parts {
		t := partType(pt)
		if pt.Kind != mimeparse.KindLeaf || (t != "text/plain" && t != "text/html") || b.Len() >= MaxText {
			continue
		}
		tb, err := mimeparse.DecodeText(m.r, pt, min(MaxPartText, MaxText-b.Len()))
		if err != nil {
			continue
		}
		s := tb.Text
		if t == "text/html" {
			s = HTMLToText(s)
		}
		b.WriteString(s)
		b.WriteByte('\n')
	}
	return b.String()
}

// HTMLToText is the text of an HTML body for a preview or a search: scripts and styles dropped, tags made white
// space, entities decoded. It is not a renderer.
func HTMLToText(s string) string { return htmlToText(s, false) }

// HTMLToLines is HTMLToText with a line break for a paragraph, a div, a table row and a br, for a body shown as
// plain text.
func HTMLToLines(s string) string { return htmlToText(s, true) }

func htmlToText(s string, lines bool) string {
	var b strings.Builder
	// asciiLower keeps every byte offset of s (strings.ToLower makes the Kelvin sign, 3 bytes, the 1-byte "k"), and
	// low is indexed below with offsets taken from s. The tag names compared are ASCII.
	low := asciiLower(s)
	for i := 0; i < len(s); {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+lt])
		i += lt
		for _, skip := range []string{"script", "style"} {
			if strings.HasPrefix(low[i+1:], skip) {
				if end := strings.Index(low[i:], "</"+skip); end >= 0 {
					i += end
				} else {
					i = len(s)
				}
				break
			}
		}
		if i >= len(s) {
			break
		}
		gt := strings.IndexByte(s[i:], '>')
		if gt < 0 {
			break
		}
		if lines && breaksLine(low[i:i+gt]) {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
		i += gt + 1
	}
	return html.UnescapeString(b.String())
}

func breaksLine(tag string) bool {
	for _, p := range []string{"<br", "<p", "</p", "<div", "</div", "<tr"} {
		if strings.HasPrefix(tag, p) {
			return true
		}
	}
	return false
}

// asciiLower lower-cases the ASCII letters of s and leaves every other byte as it is, so the result has the same
// length and the same offsets as s.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// Collapse makes runs of white space one space and trims.
func Collapse(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}
