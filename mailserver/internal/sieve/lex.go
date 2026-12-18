// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The lexical grammar of RFC 5228, section 8.1: identifiers, tags, numbers with a K, M or G quantifier, quoted
// strings, multi-line "text:" strings with dot-stuffing, the punctuation, white space and both forms of comment.
// A bare LF is taken as a line end as well as CRLF, as scripts written in a browser's text area have one.

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokTag
	tokNumber
	tokString
	// tokPunct is one of [ ] ( ) , ; { }
	tokPunct
)

type token struct {
	kind tokKind
	text string // the identifier, the tag without its colon, the string's value, or the punctuation
	num  uint64
	line int
}

// maxNumber is the largest number a script may write, after its quantifier: sizes are compared as int64.
const maxNumber = 1<<62 - 1

type lexer struct {
	src  string
	i    int
	line int
}

func (l *lexer) errorf(format string, a ...any) error {
	return &Error{Line: l.line, Msg: fmt.Sprintf(format, a...)}
}

// next reads the next token, skipping white space and comments.
func (l *lexer) next() (token, error) {
	if err := l.skip(); err != nil {
		return token{}, err
	}
	if l.i >= len(l.src) {
		return token{kind: tokEOF, line: l.line}, nil
	}
	c := l.src[l.i]
	line := l.line
	switch {
	case strings.IndexByte("[](),;{}", c) >= 0:
		l.i++
		return token{kind: tokPunct, text: string(c), line: line}, nil
	case c == '"':
		s, err := l.quoted()
		return token{kind: tokString, text: s, line: line}, err
	case c == ':':
		l.i++
		id := l.ident()
		if id == "" {
			return token{}, l.errorf("a colon is not followed by a tag name")
		}
		return token{kind: tokTag, text: strings.ToLower(id), line: line}, nil
	case c >= '0' && c <= '9':
		return l.number()
	case isAlpha(c) || c == '_':
		id := l.ident()
		if strings.EqualFold(id, "text") && l.i < len(l.src) && l.src[l.i] == ':' {
			l.i++
			s, err := l.multiline()
			return token{kind: tokString, text: s, line: line}, err
		}
		return token{kind: tokIdent, text: strings.ToLower(id), line: line}, nil
	}
	r, _ := utf8.DecodeRuneInString(l.src[l.i:])
	return token{}, l.errorf("unexpected character %s", strconv.QuoteRune(r))
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func (l *lexer) ident() string {
	start := l.i
	for l.i < len(l.src) {
		c := l.src[l.i]
		if !(isAlpha(c) || c == '_' || (l.i > start && c >= '0' && c <= '9')) {
			break
		}
		l.i++
	}
	return l.src[start:l.i]
}

// skip passes white space, "#" comments to the end of the line and "/* */" comments.
func (l *lexer) skip() error {
	for l.i < len(l.src) {
		switch c := l.src[l.i]; {
		case c == '\n':
			l.line++
			l.i++
		case c == ' ' || c == '\t' || c == '\r':
			l.i++
		case c == '#':
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case c == '/' && strings.HasPrefix(l.src[l.i:], "/*"):
			end := strings.Index(l.src[l.i+2:], "*/")
			if end < 0 {
				return l.errorf("a /* comment is not closed")
			}
			l.line += strings.Count(l.src[l.i:l.i+2+end], "\n")
			l.i += end + 4
		default:
			return nil
		}
	}
	return nil
}

// quoted reads a quoted string: a backslash takes the next character as it is (RFC 5228, 2.4.2).
func (l *lexer) quoted() (string, error) {
	l.i++ // the opening quote
	var b strings.Builder
	for l.i < len(l.src) {
		c := l.src[l.i]
		switch c {
		case '"':
			l.i++
			return b.String(), nil
		case '\\':
			if l.i+1 >= len(l.src) {
				return "", l.errorf("a string is not closed")
			}
			l.i++
			c = l.src[l.i]
		}
		if c == '\n' {
			l.line++
		}
		b.WriteByte(c)
		l.i++
	}
	return "", l.errorf("a string is not closed")
}

// multiline reads the rest of a "text:" string: to the end of its first line (white space and an optional
// comment), then lines up to one that is a single dot; a line starting with a dot loses that dot.
func (l *lexer) multiline() (string, error) {
	for l.i < len(l.src) && (l.src[l.i] == ' ' || l.src[l.i] == '\t') {
		l.i++
	}
	if l.i < len(l.src) && l.src[l.i] == '#' {
		for l.i < len(l.src) && l.src[l.i] != '\n' {
			l.i++
		}
	}
	if l.i < len(l.src) && l.src[l.i] == '\r' {
		l.i++
	}
	if l.i >= len(l.src) || l.src[l.i] != '\n' {
		return "", l.errorf("text: is not followed by the end of the line")
	}
	l.i++
	l.line++
	var b strings.Builder
	for l.i < len(l.src) {
		end := strings.IndexByte(l.src[l.i:], '\n')
		if end < 0 {
			break
		}
		line := strings.TrimSuffix(l.src[l.i:l.i+end], "\r")
		l.i += end + 1
		l.line++
		if line == "." {
			return b.String(), nil
		}
		line = strings.TrimPrefix(line, ".")
		b.WriteString(line)
		b.WriteString("\r\n")
	}
	return "", l.errorf("a text: string has no line with a single dot to end it")
}

// number reads a number with an optional K, M or G quantifier (RFC 5228, 2.4.1).
func (l *lexer) number() (token, error) {
	line := l.line
	start := l.i
	for l.i < len(l.src) && l.src[l.i] >= '0' && l.src[l.i] <= '9' {
		l.i++
	}
	n, err := strconv.ParseUint(l.src[start:l.i], 10, 64)
	if err != nil || n > maxNumber {
		return token{}, l.errorf("a number is too large")
	}
	if l.i < len(l.src) {
		var shift uint
		switch l.src[l.i] {
		case 'k', 'K':
			shift = 10
		case 'm', 'M':
			shift = 20
		case 'g', 'G':
			shift = 30
		}
		if shift > 0 {
			l.i++
			if n > maxNumber>>shift {
				return token{}, l.errorf("a number is too large")
			}
			n <<= shift
		}
	}
	if l.i < len(l.src) && (isAlpha(l.src[l.i]) || l.src[l.i] == '_') {
		return token{}, l.errorf("a number runs into a name")
	}
	return token{kind: tokNumber, num: n, line: line}, nil
}
