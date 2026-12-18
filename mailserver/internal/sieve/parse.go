// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"strconv"
	"unicode/utf8"
)

// The syntax of RFC 5228, section 8.2, read into a generic tree (node), which compile.go turns into the commands
// and tests the interpreter runs, checking each against its definition.

// Error is a script that cannot be used: its line (from 1) and what is wrong. Its text is what JMAP's invalidSieve
// error describes.
type Error struct {
	Line int
	Msg  string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return "line " + strconv.Itoa(e.Line) + ": " + e.Msg
	}
	return e.Msg
}

type argKind int

const (
	argTag argKind = iota
	argNumber
	argStrings
)

type arg struct {
	kind argKind
	tag  string
	num  uint64
	strs []string
	list bool // written with brackets
	line int
}

// node is a command or a test as written: its arguments, its tests and, for a command, its block.
type node struct {
	name     string
	line     int
	args     []arg
	tests    []*node
	testList bool // the tests were written as a list in parentheses
	block    []*node
	hasBlock bool
}

type parser struct {
	lx    lexer
	tok   token
	nodes int
}

func (p *parser) advance() error {
	t, err := p.lx.next()
	if err != nil {
		return err
	}
	p.tok = t
	return nil
}

func (p *parser) errorf(format string, a ...any) error {
	e := p.lx.errorf(format, a...).(*Error)
	e.Line = p.tok.line
	return e
}

func (p *parser) punct(c string) bool { return p.tok.kind == tokPunct && p.tok.text == c }

// parseTree reads a whole script into its commands.
func parseTree(src string) ([]*node, error) {
	if len(src) > MaxScriptSize {
		return nil, &Error{Msg: "the script is larger than " + strconv.Itoa(MaxScriptSize) + " bytes"}
	}
	if !utf8.ValidString(src) {
		return nil, &Error{Msg: "the script is not UTF-8"}
	}
	p := &parser{lx: lexer{src: src, line: 1}}
	if err := p.advance(); err != nil {
		return nil, err
	}
	cmds, err := p.commands(0)
	if err != nil {
		return nil, err
	}
	if p.tok.kind != tokEOF {
		return nil, p.errorf("unexpected %s", p.describe())
	}
	return cmds, nil
}

func (p *parser) describe() string {
	switch p.tok.kind {
	case tokEOF:
		return "end of the script"
	case tokPunct:
		return strconv.Quote(p.tok.text)
	case tokTag:
		return "tag :" + p.tok.text
	case tokNumber:
		return "number"
	case tokString:
		return "string"
	}
	return strconv.Quote(p.tok.text)
}

func (p *parser) count() error {
	p.nodes++
	if p.nodes > MaxNodes {
		return p.errorf("the script has more than %d commands and tests", MaxNodes)
	}
	return nil
}

// commands reads commands up to the end of the script or of the block.
func (p *parser) commands(depth int) ([]*node, error) {
	if depth > MaxDepth {
		return nil, p.errorf("blocks nest deeper than %d", MaxDepth)
	}
	var out []*node
	for p.tok.kind == tokIdent {
		if err := p.count(); err != nil {
			return nil, err
		}
		n := &node{name: p.tok.text, line: p.tok.line}
		if err := p.advance(); err != nil {
			return nil, err
		}
		if err := p.arguments(n, depth); err != nil {
			return nil, err
		}
		switch {
		case p.punct(";"):
			if err := p.advance(); err != nil {
				return nil, err
			}
		case p.punct("{"):
			if err := p.advance(); err != nil {
				return nil, err
			}
			block, err := p.commands(depth + 1)
			if err != nil {
				return nil, err
			}
			if !p.punct("}") {
				return nil, p.errorf("expected \"}\", found %s", p.describe())
			}
			if err := p.advance(); err != nil {
				return nil, err
			}
			n.block, n.hasBlock = block, true
		default:
			return nil, p.errorf("expected \";\" or a block after %s, found %s", n.name, p.describe())
		}
		out = append(out, n)
	}
	return out, nil
}

// arguments reads a command's or a test's arguments and then its test or test list.
func (p *parser) arguments(n *node, depth int) error {
	for {
		switch {
		case p.tok.kind == tokTag:
			n.args = append(n.args, arg{kind: argTag, tag: p.tok.text, line: p.tok.line})
		case p.tok.kind == tokNumber:
			n.args = append(n.args, arg{kind: argNumber, num: p.tok.num, line: p.tok.line})
		case p.tok.kind == tokString:
			n.args = append(n.args, arg{kind: argStrings, strs: []string{p.tok.text}, line: p.tok.line})
		case p.punct("["):
			a := arg{kind: argStrings, list: true, line: p.tok.line}
			for {
				if err := p.advance(); err != nil {
					return err
				}
				if p.tok.kind != tokString {
					return p.errorf("expected a string in the list, found %s", p.describe())
				}
				a.strs = append(a.strs, p.tok.text)
				if err := p.advance(); err != nil {
					return err
				}
				if p.punct("]") {
					break
				}
				if !p.punct(",") {
					return p.errorf("expected \",\" or \"]\" in a string list, found %s", p.describe())
				}
			}
			n.args = append(n.args, a)
		default:
			goto tests
		}
		if err := p.advance(); err != nil {
			return err
		}
	}
tests:
	switch {
	case p.tok.kind == tokIdent:
		t, err := p.test(depth + 1)
		if err != nil {
			return err
		}
		n.tests = []*node{t}
	case p.punct("("):
		n.testList = true
		for {
			if err := p.advance(); err != nil {
				return err
			}
			if p.tok.kind != tokIdent {
				return p.errorf("expected a test, found %s", p.describe())
			}
			t, err := p.test(depth + 1)
			if err != nil {
				return err
			}
			n.tests = append(n.tests, t)
			if p.punct(")") {
				break
			}
			if !p.punct(",") {
				return p.errorf("expected \",\" or \")\" in a test list, found %s", p.describe())
			}
		}
		if err := p.advance(); err != nil {
			return err
		}
	}
	return nil
}

func (p *parser) test(depth int) (*node, error) {
	if depth > MaxDepth {
		return nil, p.errorf("tests nest deeper than %d", MaxDepth)
	}
	if err := p.count(); err != nil {
		return nil, err
	}
	n := &node{name: p.tok.text, line: p.tok.line}
	if err := p.advance(); err != nil {
		return nil, err
	}
	if err := p.arguments(n, depth); err != nil {
		return nil, err
	}
	return n, nil
}
