// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Node is a WBXML element as ActiveSync uses it ([MS-ASWBXML]): a name ("Page:Tag"), and either text, opaque data or
// child elements. ActiveSync uses no attributes, entities, string table or processing instructions.
type Node struct {
	Name     string
	Text     string
	Opaque   []byte // set only for OPAQUE content (Base64-free binary, such as MIME); nil otherwise
	Children []*Node
}

// The decoder's limits. A request body is bounded before it reaches Decode (maxBody in handler.go).
const (
	maxDepth  = 32
	maxNodes  = 20000
	maxString = 1 << 20
)

// The global WBXML tokens (WBXML 1.3, 7.1).
const (
	tokSwitchPage = 0x00
	tokEnd        = 0x01
	tokStrI       = 0x03
	tokOpaque     = 0xC3
	tagContent    = 0x40
	tagAttributes = 0x80
)

// The header ActiveSync uses: WBXML 1.3, public id 1 (unknown), UTF-8 (IANA MIBenum 106), an empty string table.
var header = []byte{0x03, 0x01, 0x6A, 0x00}

// ErrWBXML is wrapped by every decoding error.
var ErrWBXML = errors.New("eas: not valid ActiveSync WBXML")

func wbxmlErr(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrWBXML}, args...)...)
}

type decoder struct {
	b     []byte
	i     int
	page  byte
	nodes int
}

// Decode reads one WBXML document with a single root element. Anything it does not know is an error: another
// version or charset, a string table, attributes, a global token other than SWITCH_PAGE, END, STR_I and OPAQUE, a code
// page or token not in codePages, strings that are not UTF-8, more than maxDepth levels or maxNodes elements, and
// bytes after the root element.
func Decode(b []byte) (*Node, error) {
	d := &decoder{b: b}
	if len(b) < 1 || b[0] != 0x03 {
		return nil, wbxmlErr("not WBXML 1.3")
	}
	d.i = 1
	if _, err := d.mbUint(); err != nil { // the public id: ActiveSync sends 1; any value is accepted
		return nil, err
	}
	charset, err := d.mbUint()
	if err != nil {
		return nil, err
	}
	if charset != 0x6A {
		return nil, wbxmlErr("charset %d is not UTF-8", charset)
	}
	strtbl, err := d.mbUint()
	if err != nil {
		return nil, err
	}
	if strtbl != 0 {
		return nil, wbxmlErr("a string table is not used by ActiveSync")
	}
	root, err := d.element(0)
	if err != nil {
		return nil, err
	}
	if d.i != len(d.b) {
		return nil, wbxmlErr("%d bytes after the root element", len(d.b)-d.i)
	}
	return root, nil
}

// mbUint reads a multi-byte unsigned integer of at most 32 bits (five bytes).
func (d *decoder) mbUint() (uint32, error) {
	var v uint64
	for n := 0; n < 5; n++ {
		if d.i >= len(d.b) {
			return 0, wbxmlErr("truncated integer")
		}
		c := d.b[d.i]
		d.i++
		v = v<<7 | uint64(c&0x7F)
		if c&0x80 == 0 {
			if v > 0xFFFFFFFF {
				return 0, wbxmlErr("integer too large")
			}
			return uint32(v), nil
		}
	}
	return 0, wbxmlErr("integer longer than five bytes")
}

// switches reads any SWITCH_PAGE tokens before the next element or content token.
func (d *decoder) switches() error {
	for d.i < len(d.b) && d.b[d.i] == tokSwitchPage {
		if d.i+1 >= len(d.b) {
			return wbxmlErr("truncated SWITCH_PAGE")
		}
		page := d.b[d.i+1]
		if _, ok := codePages[page]; !ok {
			return wbxmlErr("code page %d is not served", page)
		}
		d.page = page
		d.i += 2
	}
	return nil
}

func (d *decoder) element(depth int) (*Node, error) {
	if depth >= maxDepth {
		return nil, wbxmlErr("deeper than %d levels", maxDepth)
	}
	if d.nodes++; d.nodes > maxNodes {
		return nil, wbxmlErr("more than %d elements", maxNodes)
	}
	if err := d.switches(); err != nil {
		return nil, err
	}
	if d.i >= len(d.b) {
		return nil, wbxmlErr("truncated: an element was expected")
	}
	c := d.b[d.i]
	d.i++
	if c&tagAttributes != 0 {
		return nil, wbxmlErr("attributes are not used by ActiveSync")
	}
	name, ok := codePages[d.page].tokens[c&0x3F]
	if !ok || c&0x3F < 0x05 {
		return nil, wbxmlErr("token 0x%02x is not in code page %d", c, d.page)
	}
	n := &Node{Name: codePages[d.page].name + ":" + name}
	if c&tagContent == 0 {
		return n, nil
	}
	var text strings.Builder
	for {
		if err := d.switches(); err != nil {
			return nil, err
		}
		if d.i >= len(d.b) {
			return nil, wbxmlErr("truncated: %s is not closed", n.Name)
		}
		switch d.b[d.i] {
		case tokEnd:
			d.i++
			n.Text = text.String()
			if n.Opaque != nil && (n.Text != "" || len(n.Children) > 0) {
				return nil, wbxmlErr("%s mixes opaque data with other content", n.Name)
			}
			return n, nil
		case tokStrI:
			d.i++
			end := bytes.IndexByte(d.b[d.i:], 0)
			if end < 0 {
				return nil, wbxmlErr("unterminated string")
			}
			s := d.b[d.i : d.i+end]
			d.i += end + 1
			if text.Len()+len(s) > maxString || !utf8.Valid(s) {
				return nil, wbxmlErr("string too long or not UTF-8")
			}
			text.Write(s)
		case tokOpaque:
			d.i++
			l, err := d.mbUint()
			if err != nil {
				return nil, err
			}
			if uint64(l) > uint64(len(d.b)-d.i) {
				return nil, wbxmlErr("opaque data longer than the document")
			}
			if n.Opaque != nil {
				return nil, wbxmlErr("%s has opaque data twice", n.Name)
			}
			n.Opaque = append([]byte{}, d.b[d.i:d.i+int(l)]...)
			d.i += int(l)
		default:
			if g := d.b[d.i]; g < 0x05 || (g&0x3F) < 0x05 {
				return nil, wbxmlErr("global token 0x%02x is not used by ActiveSync", g)
			}
			child, err := d.element(depth + 1)
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, child)
		}
	}
}

// Encode writes n as a WBXML document. Every name must be in codePages and no text may hold a NUL.
func Encode(n *Node) ([]byte, error) {
	var b bytes.Buffer
	b.Write(header)
	page := byte(0)
	if err := encode(&b, n, &page, 0); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func encode(b *bytes.Buffer, n *Node, page *byte, depth int) error {
	if depth >= maxDepth {
		return fmt.Errorf("eas: deeper than %d levels", maxDepth)
	}
	code, ok := tagCodes[n.Name]
	if !ok {
		return fmt.Errorf("eas: unknown element %q", n.Name)
	}
	if code[0] != *page {
		b.Write([]byte{tokSwitchPage, code[0]})
		*page = code[0]
	}
	if n.Text == "" && n.Opaque == nil && len(n.Children) == 0 {
		b.WriteByte(code[1])
		return nil
	}
	b.WriteByte(code[1] | tagContent)
	if n.Text != "" {
		if strings.IndexByte(n.Text, 0) >= 0 || !utf8.ValidString(n.Text) {
			return fmt.Errorf("eas: the text of %s holds a NUL or is not UTF-8", n.Name)
		}
		b.WriteByte(tokStrI)
		b.WriteString(n.Text)
		b.WriteByte(0)
	}
	if n.Opaque != nil {
		b.WriteByte(tokOpaque)
		writeMbUint(b, uint32(len(n.Opaque)))
		b.Write(n.Opaque)
	}
	for _, c := range n.Children {
		if err := encode(b, c, page, depth+1); err != nil {
			return err
		}
	}
	b.WriteByte(tokEnd)
	return nil
}

func writeMbUint(b *bytes.Buffer, v uint32) {
	var tmp [5]byte
	i := len(tmp) - 1
	tmp[i] = byte(v & 0x7F)
	for v >>= 7; v > 0; v >>= 7 {
		i--
		tmp[i] = byte(v&0x7F) | 0x80
	}
	b.Write(tmp[i:])
}

// E builds an element with children; T builds one with text.
func E(name string, children ...*Node) *Node { return &Node{Name: name, Children: children} }

// T builds an element with text.
func T(name, text string) *Node { return &Node{Name: name, Text: text} }

// size is about what n takes encoded.
func (n *Node) size() int {
	if n == nil {
		return 0
	}
	s := 4 + len(n.Text) + len(n.Opaque)
	for _, c := range n.Children {
		s += c.size()
	}
	return s
}

// Child is n's first child named name, or nil.
func (n *Node) Child(name string) *Node {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// ChildText is the text of n's first child named name, or "".
func (n *Node) ChildText(name string) string {
	if c := n.Child(name); c != nil {
		return c.Text
	}
	return ""
}
