// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// The reading side of the IMAP4rev1 client (RFC 3501): one response at a time, its literals read in full up to a
// limit, then parsed into values. Only what the import asks for is understood; anything else a server says is read
// and passed over.

// Limits on what a server may send.
const (
	// maxLine is the longest line of a response, literals apart: a SEARCH of a large folder is one long line.
	maxLine = 8 << 20
	// maxSmallLiteral is the longest literal in a response that is not a message (a folder name, a header).
	maxSmallLiteral = 64 << 10
	// maxLiterals is the most literals one response may hold.
	maxLiterals = 64
	// maxDepth is how deep lists may nest.
	maxDepth = 16
)

// errProtocol is a server that does not speak IMAP as it should.
var errProtocol = errors.New("imap: the server's answer is not IMAP")

// response is one response of the server, as read: its text in pieces, each but the last followed by a literal.
type response struct {
	pieces []string
	lits   [][]byte
}

// readResponse reads one response. bigLiteral is the limit of a literal that is a message (BODY[]); others are held
// to maxSmallLiteral. A literal over its limit is an error, and the connection cannot be used after it.
func readResponse(r *bufio.Reader, bigLiteral int64) (*response, error) {
	resp := &response{}
	budget := maxLine
	for {
		line, err := readLine(r, budget)
		if err != nil {
			return nil, err
		}
		budget -= len(line)
		n, ok, err := literalAtEnd(line)
		if err != nil {
			return nil, err
		}
		resp.pieces = append(resp.pieces, line)
		if !ok {
			return resp, nil
		}
		if len(resp.lits) >= maxLiterals {
			return nil, fmt.Errorf("%w: too many literals", errProtocol)
		}
		limit := int64(maxSmallLiteral)
		if bigLiteral > 0 && strings.Contains(strings.ToUpper(line), "BODY[") {
			limit = bigLiteral
		}
		if n > limit {
			return nil, errTooLarge
		}
		lit := make([]byte, n)
		if _, err := io.ReadFull(r, lit); err != nil {
			return nil, err
		}
		resp.lits = append(resp.lits, lit)
	}
}

// errTooLarge is a literal over its limit.
var errTooLarge = errors.New("imap: the server sent more than allowed")

// readLine reads a line up to CRLF (a bare LF is taken too), without it.
func readLine(r *bufio.Reader, limit int) (string, error) {
	var b []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(b)+len(chunk) > limit+2 {
			return "", fmt.Errorf("%w: a line longer than allowed", errProtocol)
		}
		b = append(b, chunk...)
		if err == nil {
			break
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return "", err
	}
	b = bytes.TrimSuffix(b, []byte("\n"))
	b = bytes.TrimSuffix(b, []byte("\r"))
	return string(b), nil
}

// literalAtEnd says whether a line ends in a literal's announcement, {n} or {n+}, and its size.
func literalAtEnd(line string) (int64, bool, error) {
	if !strings.HasSuffix(line, "}") {
		return 0, false, nil
	}
	open := strings.LastIndexByte(line, '{')
	if open < 0 {
		return 0, false, nil
	}
	digits := strings.TrimSuffix(line[open+1:len(line)-1], "+")
	if digits == "" || len(digits) > 12 || strings.Trim(digits, "0123456789") != "" {
		return 0, false, nil // text in braces at the end of a status line, not a literal
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("%w: a bad literal", errProtocol)
	}
	return n, true, nil
}

// kind is the kind of a value in a response.
type kind int

const (
	kAtom kind = iota
	kString
	kNil
	kList
)

// value is one value of a response: an atom (which keeps brackets, as in BODY[]), a string (quoted or a
// literal), NIL, or a parenthesised list.
type value struct {
	k    kind
	s    string
	raw  []byte // a literal's bytes, kept as they came (a message is not copied into a string)
	list []value
}

func (v value) isAtom(s string) bool { return v.k == kAtom && strings.EqualFold(v.s, s) }

// text is an atom's or a string's text, "" for NIL and a list.
func (v value) text() string {
	switch {
	case v.raw != nil:
		return string(v.raw)
	case v.k == kAtom || v.k == kString:
		return v.s
	}
	return ""
}

// bytes is a string's bytes, a literal's without a copy.
func (v value) bytes() []byte {
	if v.raw != nil {
		return v.raw
	}
	if v.k == kString {
		return []byte(v.s)
	}
	return nil
}

// scanner reads values out of a response.
type scanner struct {
	r   *response
	i   int // piece
	pos int // in the piece
}

func newScanner(r *response) *scanner { return &scanner{r: r} }

func (s *scanner) piece() string { return s.r.pieces[s.i] }

// atEnd is true when nothing but spaces is left.
func (s *scanner) atEnd() bool {
	s.skipSpaces()
	return s.i == len(s.r.pieces)-1 && s.pos >= len(s.piece())
}

func (s *scanner) skipSpaces() {
	for s.pos < len(s.piece()) && s.piece()[s.pos] == ' ' {
		s.pos++
	}
}

// word reads an atom up to the next space, without parsing it as a value: a tag, a response's name.
func (s *scanner) word() string {
	s.skipSpaces()
	p := s.piece()
	start := s.pos
	for s.pos < len(p) && p[s.pos] != ' ' {
		s.pos++
	}
	return p[start:s.pos]
}

// rest is what is left of the current piece: the text of a status response.
func (s *scanner) rest() string {
	s.skipSpaces()
	r := s.piece()[s.pos:]
	s.pos = len(s.piece())
	return r
}

// values reads every value up to the end of the response.
func (s *scanner) values() ([]value, error) {
	var out []value
	for !s.atEnd() {
		v, err := s.value(0)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// value reads one value.
func (s *scanner) value(depth int) (value, error) {
	s.skipSpaces()
	p := s.piece()
	if s.pos >= len(p) {
		return value{}, fmt.Errorf("%w: a value is missing", errProtocol)
	}
	switch c := p[s.pos]; c {
	case '(':
		if depth >= maxDepth {
			return value{}, fmt.Errorf("%w: lists nested too deep", errProtocol)
		}
		s.pos++
		list := []value{}
		for {
			s.skipSpaces()
			if s.pos >= len(s.piece()) {
				return value{}, fmt.Errorf("%w: a list that does not end", errProtocol)
			}
			if s.piece()[s.pos] == ')' {
				s.pos++
				return value{k: kList, list: list}, nil
			}
			v, err := s.value(depth + 1)
			if err != nil {
				return value{}, err
			}
			list = append(list, v)
		}
	case '"':
		return s.quoted()
	case '{':
		return s.literal()
	case ')':
		return value{}, fmt.Errorf("%w: a list ends that did not start", errProtocol)
	default:
		start := s.pos
		brackets := 0
		for s.pos < len(p) {
			c := p[s.pos]
			if c == '[' {
				brackets++
			} else if c == ']' && brackets > 0 {
				brackets--
			} else if brackets == 0 && (c == ' ' || c == '(' || c == ')' || c == '"' || c == '{') {
				break
			} else if brackets > 0 && c == ' ' {
				// BODY[HEADER.FIELDS (A B)]: a space inside the brackets belongs to the atom
			} else if c < 0x20 || c == 0x7f {
				return value{}, fmt.Errorf("%w: a control character", errProtocol)
			}
			s.pos++
		}
		a := p[start:s.pos]
		if a == "" {
			return value{}, fmt.Errorf("%w: an empty atom", errProtocol)
		}
		if strings.EqualFold(a, "NIL") {
			return value{k: kNil}, nil
		}
		return value{k: kAtom, s: a}, nil
	}
}

func (s *scanner) quoted() (value, error) {
	p := s.piece()
	var b strings.Builder
	for i := s.pos + 1; i < len(p); i++ {
		switch c := p[i]; c {
		case '\\':
			if i+1 >= len(p) || p[i+1] != '\\' && p[i+1] != '"' {
				return value{}, fmt.Errorf("%w: a bad escape in a string", errProtocol)
			}
			i++
			b.WriteByte(p[i])
		case '"':
			s.pos = i + 1
			return value{k: kString, s: b.String()}, nil
		default:
			b.WriteByte(c)
		}
	}
	return value{}, fmt.Errorf("%w: a string that does not end", errProtocol)
}

// literal takes the literal the current piece announces at its end.
func (s *scanner) literal() (value, error) {
	p := s.piece()
	if _, ok, _ := literalAtEnd(p[s.pos:]); !ok || strings.IndexByte(p[s.pos:], '}') != len(p)-s.pos-1 {
		return value{}, fmt.Errorf("%w: a brace that is not a literal", errProtocol)
	}
	if s.i >= len(s.r.lits) {
		return value{}, fmt.Errorf("%w: a literal that is missing", errProtocol)
	}
	lit := s.r.lits[s.i]
	s.i++
	s.pos = 0
	return value{k: kString, raw: lit}, nil
}

// quote writes s as an IMAP quoted string, or reports that it cannot be one (a control character, 8-bit text, or
// too long): it then goes as a literal.
func quote(s string) (string, bool) {
	if len(s) > 1000 {
		return "", false
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e {
			return "", false
		}
		if c == '"' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String(), true
}
