package spam

import (
	"bytes"
	"html"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of the HTML scan: it is a reading for two rules, not a parser, and gives up quietly past them.
const (
	maxTokens   = 200000
	maxLinks    = 1000
	maxLinkText = 2048
)

type token struct {
	text  []byte // a text token
	tag   string // a tag's name in lower case, "" for text
	end   bool   // a closing tag
	attrs []byte // what follows the tag's name up to ">"
}

// tokens reads HTML as text and tags. Comments, doctypes and processing instructions are skipped, and so is the
// content of script and style.
func tokens(b []byte, each func(token)) {
	for i, n := 0, 0; i < len(b) && n < maxTokens; n++ {
		if b[i] != '<' {
			j := bytes.IndexByte(b[i:], '<')
			if j < 0 {
				j = len(b) - i
			}
			each(token{text: b[i : i+j]})
			i += j
			continue
		}
		if bytes.HasPrefix(b[i:], []byte("<!--")) {
			j := bytes.Index(b[i+4:], []byte("-->"))
			if j < 0 {
				return
			}
			i += 4 + j + 3
			continue
		}
		j := i + 1
		end := j < len(b) && b[j] == '/'
		if end {
			j++
		}
		if j < len(b) && (b[j] == '!' || b[j] == '?') {
			k := bytes.IndexByte(b[j:], '>')
			if k < 0 {
				return
			}
			i = j + k + 1
			continue
		}
		k := j
		for k < len(b) && (b[k] < utf8.RuneSelf && (unicode.IsLetter(rune(b[k])) || unicode.IsDigit(rune(b[k])))) {
			k++
		}
		if k == j { // "<" that starts no tag is text
			each(token{text: b[i : i+1]})
			i++
			continue
		}
		name := strings.ToLower(string(b[j:k]))
		var attrs []byte
		if gt := bytes.IndexByte(b[k:], '>'); gt < 0 {
			attrs, i = b[k:], len(b)
		} else {
			attrs, i = b[k:k+gt], k+gt+1
		}
		each(token{tag: name, end: end, attrs: attrs})
		if !end && (name == "script" || name == "style") {
			i = skipTo(b, i, "</"+name)
		}
	}
}

// skipTo returns the index of the next case-insensitive closing tag, or the end.
func skipTo(b []byte, i int, closing string) int {
	for i < len(b) {
		j := bytes.IndexByte(b[i:], '<')
		if j < 0 {
			return len(b)
		}
		i += j
		if len(b)-i >= len(closing) && strings.EqualFold(string(b[i:i+len(closing)]), closing) {
			return i
		}
		i++
	}
	return i
}

// visibleRunes counts the characters a reader sees in HTML, white space runs counted as one, up to limit.
func visibleRunes(b []byte, limit int) int {
	count, space := 0, true
	tokens(b, func(t token) {
		if t.tag != "" || count >= limit {
			if t.tag != "" {
				space = true
			}
			return
		}
		for _, r := range html.UnescapeString(string(t.text)) {
			if unicode.IsSpace(r) || r == ' ' {
				if !space {
					count++
					space = true
				}
				continue
			}
			count++
			space = false
		}
	})
	return count
}

type link struct{ href, text string }

// links finds the links: each <a> with an href, and the text inside it.
func links(b []byte) []link {
	var out []link
	var cur *link
	tokens(b, func(t token) {
		switch {
		case t.tag == "a" && !t.end:
			if len(out) < maxLinks {
				out = append(out, link{href: attr(t.attrs, "href")})
				cur = &out[len(out)-1]
			} else {
				cur = nil
			}
		case t.tag == "a" && t.end:
			cur = nil
		case t.tag == "" && cur != nil && len(cur.text) < maxLinkText:
			cur.text += html.UnescapeString(string(t.text))
		}
	})
	for i := range out {
		out[i].text = strings.TrimSpace(out[i].text)
	}
	return out
}

// attr returns an attribute's value from a tag's attributes, quoted or not, with its entities decoded.
func attr(attrs []byte, name string) string {
	s := string(attrs)
	lower := strings.ToLower(s)
	for from := 0; from < len(s); {
		i := strings.Index(lower[from:], name)
		if i < 0 {
			return ""
		}
		i += from
		from = i + len(name)
		if i > 0 && !isSpace(s[i-1]) {
			continue
		}
		j := from
		for j < len(s) && isSpace(s[j]) {
			j++
		}
		if j >= len(s) || s[j] != '=' {
			continue
		}
		j++
		for j < len(s) && isSpace(s[j]) {
			j++
		}
		if j >= len(s) {
			return ""
		}
		var v string
		if q := s[j]; q == '"' || q == '\'' {
			end := strings.IndexByte(s[j+1:], q)
			if end < 0 {
				v = s[j+1:]
			} else {
				v = s[j+1 : j+1+end]
			}
		} else {
			end := strings.IndexAny(s[j:], " \t\r\n\f")
			if end < 0 {
				v = s[j:]
			} else {
				v = s[j : j+end]
			}
		}
		return html.UnescapeString(v)
	}
	return ""
}

// isSpace: what separates attributes, the "/" of "<a/href=…>" included.
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '/'
}

// linkHost is the host a link's text or target names: an http or https URL, or one starting with "www.".
// "www." is not part of the host compared, and a host is in lower case.
func linkHost(s string) (string, bool) {
	s = strings.TrimSpace(s)
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
	case strings.HasPrefix(lower, "www."):
		s = "http://" + s
	default:
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), true
}
