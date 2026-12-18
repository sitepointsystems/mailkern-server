package mimeparse

import (
	"encoding/base64"
	"strings"
	"unicode/utf8"
)

// MaxDecodedText bounds the decoded form of one header text; a longer decoding is cut and marked Truncated.
const MaxDecodedText = 16 << 10

// Text is a header text with its RFC 2047 encoded words decoded. Raw is the value as written (unfolded, the
// outer white space trimmed); Decoded is what a reader sees.
type Text struct {
	Raw       string `json:"raw"`
	Decoded   string `json:"decoded"`
	Truncated bool   `json:"truncated,omitempty"` // Decoded is cut at MaxDecodedText
	Undecoded bool   `json:"undecoded,omitempty"` // a word in a charset we do not convert is left as written
}

// textDecoder decodes into a bounded buffer and remembers what it met.
type textDecoder struct {
	out       []byte
	truncated bool
	undecoded bool
	bad       bool // an encoded word with invalid encoding or invalid bytes for its charset
	ctl       bool // a decoded control character, replaced by U+FFFD
}

func (d *textDecoder) write(s string) {
	if room := MaxDecodedText - len(d.out); len(s) > room {
		// cut at a rune boundary
		for room > 0 && !utf8.RuneStart(s[room]) {
			room--
		}
		d.out = append(d.out, s[:room]...)
		d.truncated = true
		return
	}
	d.out = append(d.out, s...)
}

func (d *textDecoder) text(raw string) Text {
	return Text{Raw: raw, Decoded: string(d.out), Truncated: d.truncated, Undecoded: d.undecoded}
}

// decodeUnstructured decodes an unstructured field such as Subject (RFC 2047 section 5(1)): encoded words are
// recognised only as whole white-space-delimited words, and the white space between two adjacent encoded
// words is dropped. A word that only looks encoded, or is in a charset we do not convert, is kept as written.
func decodeUnstructured(raw string, d *textDecoder) {
	i := 0
	prevEncoded := false
	pendingSpace := ""
	for i < len(raw) {
		j := i
		for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t') {
			j++
		}
		if j > i {
			pendingSpace = raw[i:j]
			i = j
			continue
		}
		for j < len(raw) && raw[j] != ' ' && raw[j] != '\t' {
			j++
		}
		word := raw[i:j]
		decoded, ok := d.word(word)
		if !(ok && prevEncoded) {
			d.write(pendingSpace)
		}
		if ok {
			d.write(decoded)
		} else {
			d.write(word)
		}
		pendingSpace = ""
		prevEncoded = ok
		i = j
	}
	d.write(pendingSpace)
}

// word decodes one encoded word. ok is false when w is not an encoded word we decode; then the caller keeps w.
func (d *textDecoder) word(w string) (string, bool) {
	if len(w) < 8 || !strings.HasPrefix(w, "=?") || !strings.HasSuffix(w, "?=") {
		return "", false
	}
	inner := w[2 : len(w)-2]
	q1 := strings.IndexByte(inner, '?')
	if q1 <= 0 {
		return "", false
	}
	charset := inner[:q1]
	rest := inner[q1+1:]
	if len(rest) < 2 || rest[1] != '?' {
		return "", false
	}
	enc := rest[0]
	payload := rest[2:]
	if strings.IndexByte(payload, '?') >= 0 {
		return "", false
	}
	if star := strings.IndexByte(charset, '*'); star >= 0 { // RFC 2231 language: =?charset*lang?...
		charset = charset[:star]
	}
	var raw []byte
	var err error
	switch enc {
	case 'B', 'b':
		raw, err = base64.StdEncoding.DecodeString(payload)
	case 'Q', 'q':
		raw, err = decodeQ(payload)
	default:
		return "", false
	}
	if err != nil {
		d.bad = true
		return "", false
	}
	s, known, valid := toUTF8(charset, raw)
	if !known {
		d.undecoded = true
		return "", false
	}
	if !valid {
		d.bad = true
	}
	return d.clean(s), true
}

// clean replaces control characters (TAB excepted) with U+FFFD: a decoded CR or LF must never reach a header
// or protocol line that a later stage writes.
func (d *textDecoder) clean(s string) string {
	ok := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\t' || c == 0x7f {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	d.ctl = true
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 && r != '\t' || r == 0x7f {
			r = utf8.RuneError
		}
		b.WriteRune(r)
	}
	return b.String()
}

type decodeError struct{}

func (decodeError) Error() string { return "invalid encoding" }

// decodeQ decodes the Q encoding of RFC 2047 section 4.2.
func decodeQ(s string) ([]byte, error) {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '_':
			out = append(out, ' ')
		case c == '=':
			if i+2 >= len(s) {
				return nil, decodeError{}
			}
			h, ok1 := unhex(s[i+1])
			l, ok2 := unhex(s[i+2])
			if !ok1 || !ok2 {
				return nil, decodeError{}
			}
			out = append(out, h<<4|l)
			i += 2
		case c > ' ' && c < 0x7f:
			out = append(out, c)
		default:
			return nil, decodeError{}
		}
	}
	return out, nil
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

// cp1252 maps the bytes 0x80 to 0x9F of windows-1252; 0 is a byte the charset does not define.
var cp1252 = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

// toUTF8 converts raw from charset. known is false for a charset we do not convert (the standard library has
// no tables beyond these, and a module is a dependency); valid is false when the bytes are not valid in the
// charset, and then the invalid bytes are U+FFFD in the result.
func toUTF8(charset string, raw []byte) (s string, known, valid bool) {
	switch strings.ToLower(charset) {
	case "utf-8", "utf8":
		if utf8.Valid(raw) {
			return string(raw), true, true
		}
		return strings.ToValidUTF8(string(raw), "�"), true, false
	case "us-ascii", "ascii":
		valid = true
		b := make([]byte, 0, len(raw))
		for _, c := range raw {
			if c >= 0x80 {
				valid = false
				b = utf8.AppendRune(b, utf8.RuneError)
				continue
			}
			b = append(b, c)
		}
		return string(b), true, valid
	case "iso-8859-1", "latin1", "iso8859-1":
		b := make([]byte, 0, len(raw)*2)
		for _, c := range raw {
			b = utf8.AppendRune(b, rune(c))
		}
		return string(b), true, true
	case "windows-1252", "cp1252":
		valid = true
		b := make([]byte, 0, len(raw)*2)
		for _, c := range raw {
			r := rune(c)
			if 0x80 <= c && c <= 0x9f {
				if r = cp1252[c-0x80]; r == 0 {
					r = utf8.RuneError
					valid = false
				}
			}
			b = utf8.AppendRune(b, r)
		}
		return string(b), true, valid
	}
	return "", false, false
}
