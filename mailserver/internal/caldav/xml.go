package caldav

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// The XML namespaces CalDAV speaks.
const (
	nsDAV    = "DAV:"
	nsCalDAV = "urn:ietf:params:xml:ns:caldav"
	nsCS     = "http://calendarserver.org/ns/"
	nsApple  = "http://apple.com/ns/ical/"
)

// Limits of a request body read as XML. Each is a constant: a body that needs more is not one we read.
const (
	// MaxXMLBytes is the largest XML request body (PROPFIND, PROPPATCH, MKCALENDAR, REPORT).
	MaxXMLBytes = 1 << 20
	// MaxXMLDepth is the deepest elements may nest; a calendar-query with a filter on an alarm needs 8.
	MaxXMLDepth = 32
	// MaxXMLElements is the most elements a body may have.
	MaxXMLElements = 20_000
	// MaxXMLText is the most character data one element may hold.
	MaxXMLText = 64 << 10
	// MaxXMLAttrs is the most attributes one element may have.
	MaxXMLAttrs = 16
)

// node is one element of a request body: its name, attributes, the text directly inside it and its children.
type node struct {
	Name     xml.Name
	Attrs    []xml.Attr
	Text     string
	Children []*node
}

var errXML = errors.New("caldav: the request body is not XML we read")

// parseXML reads a request body within the limits above. A document type declaration, a processing instruction
// other than the XML declaration, an entity other than the five XML predefines and anything after the root are
// refused, so no entity expansion and no external reference can happen (encoding/xml reads no DTD either).
func parseXML(data []byte) (*node, error) {
	if len(data) > MaxXMLBytes {
		return nil, errXML
	}
	if !utf8.Valid(data) {
		return nil, errXML
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	d.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		if strings.EqualFold(label, "utf-8") || strings.EqualFold(label, "us-ascii") {
			return r, nil
		}
		return nil, errXML
	}
	var root *node
	var stack []*node
	var text []*strings.Builder
	elements := 0
	for {
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errXML
		}
		switch t := tok.(type) {
		case xml.StartElement:
			elements++
			if elements > MaxXMLElements || len(stack) >= MaxXMLDepth || len(t.Attr) > MaxXMLAttrs || root != nil && len(stack) == 0 {
				return nil, errXML
			}
			n := &node{Name: t.Name, Attrs: t.Attr}
			if len(stack) == 0 {
				root = n
			} else {
				p := stack[len(stack)-1]
				p.Children = append(p.Children, n)
			}
			stack = append(stack, n)
			text = append(text, &strings.Builder{})
		case xml.EndElement:
			// RawToken does not match end tags to start tags; the raw names (prefix and local) must agree.
			if len(stack) == 0 || stack[len(stack)-1].Name != t.Name {
				return nil, errXML
			}
			stack[len(stack)-1].Text = text[len(text)-1].String()
			stack = stack[:len(stack)-1]
			text = text[:len(text)-1]
		case xml.CharData:
			if len(stack) == 0 {
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, errXML
				}
				continue
			}
			b := text[len(text)-1]
			if b.Len()+len(t) > MaxXMLText {
				return nil, errXML
			}
			b.Write(t)
		case xml.Directive:
			return nil, errXML
		case xml.ProcInst:
			if t.Target != "xml" || root != nil {
				return nil, errXML
			}
		case xml.Comment:
		}
	}
	if root == nil || len(stack) != 0 {
		return nil, errXML
	}
	if err := resolveNS(root, map[string]string{"xml": "http://www.w3.org/XML/1998/namespace"}); err != nil {
		return nil, err
	}
	return root, nil
}

// resolveNS turns the prefixes RawToken leaves into namespace URLs, scope by scope. An unknown prefix is refused.
func resolveNS(n *node, scope map[string]string) error {
	local := scope
	copied := false
	for _, a := range n.Attrs {
		if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
			if !copied {
				local = make(map[string]string, len(scope)+2)
				for k, v := range scope {
					local[k] = v
				}
				copied = true
			}
			if a.Name.Space == "xmlns" {
				if a.Value == "" {
					return errXML
				}
				local[a.Name.Local] = a.Value
			} else {
				local[""] = a.Value
			}
		}
	}
	if n.Name.Space != "" {
		ns, ok := local[n.Name.Space]
		if !ok {
			return errXML
		}
		n.Name.Space = ns
	} else {
		n.Name.Space = local[""]
	}
	attrs := n.Attrs[:0]
	for _, a := range n.Attrs {
		if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
			continue
		}
		if a.Name.Space != "" {
			ns, ok := local[a.Name.Space]
			if !ok {
				return errXML
			}
			a.Name.Space = ns
		}
		attrs = append(attrs, a)
	}
	n.Attrs = attrs
	for _, c := range n.Children {
		if err := resolveNS(c, local); err != nil {
			return err
		}
	}
	return nil
}

func (n *node) is(space, local string) bool {
	return n != nil && n.Name.Space == space && n.Name.Local == local
}

// child is the first child called space:local, or nil.
func (n *node) child(space, local string) *node {
	if n == nil {
		return nil
	}
	for _, c := range n.Children {
		if c.is(space, local) {
			return c
		}
	}
	return nil
}

// attr is the value of the attribute local (no namespace).
func (n *node) attr(local string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Space == "" && a.Name.Local == local {
			return a.Value, true
		}
	}
	return "", false
}

// xmlWriter builds a response body. Names are written with the fixed prefixes of prefixFor; any other namespace
// gets its own xmlns on the element.
type xmlWriter struct{ b bytes.Buffer }

var prefixes = map[string]string{nsDAV: "D", nsCalDAV: "C", nsCS: "CS", nsApple: "A"}

func newXMLWriter() *xmlWriter {
	w := &xmlWriter{}
	w.b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	return w
}

// open writes a start tag. The first element (root) carries the namespace declarations.
func (w *xmlWriter) open(name xml.Name, root bool) {
	w.b.WriteByte('<')
	w.name(name)
	if root {
		w.b.WriteString(` xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:CS="http://calendarserver.org/ns/" xmlns:A="http://apple.com/ns/ical/"`)
	}
	w.nsAttr(name)
	w.b.WriteByte('>')
}

func (w *xmlWriter) close(name xml.Name) {
	w.b.WriteString("</")
	w.name(name)
	w.b.WriteByte('>')
}

// empty writes <name/>.
func (w *xmlWriter) empty(name xml.Name) {
	w.b.WriteByte('<')
	w.name(name)
	w.nsAttr(name)
	w.b.WriteString("/>")
}

// text writes <name>escaped text</name>.
func (w *xmlWriter) text(name xml.Name, s string) {
	w.open(name, false)
	w.escape(s)
	w.close(name)
}

// escape writes s as character data or an attribute value: &, <, > and " as entities, CR as &#xD; (so it
// survives the reader's line-end normalisation) and line feeds and tabs as they are, which keeps calendar data
// readable.
func (w *xmlWriter) escape(s string) {
	last := 0
	for i := 0; i < len(s); i++ {
		var esc string
		switch s[i] {
		case '&':
			esc = "&amp;"
		case '<':
			esc = "&lt;"
		case '>':
			esc = "&gt;"
		case '"':
			esc = "&quot;"
		case '\r':
			esc = "&#xD;"
		default:
			continue
		}
		w.b.WriteString(s[last:i])
		w.b.WriteString(esc)
		last = i + 1
	}
	w.b.WriteString(s[last:])
}

func (w *xmlWriter) name(n xml.Name) {
	if p, ok := prefixes[n.Space]; ok {
		w.b.WriteString(p)
		w.b.WriteByte(':')
	} else if n.Space != "" {
		w.b.WriteString("x:")
	}
	w.b.WriteString(n.Local)
}

func (w *xmlWriter) nsAttr(n xml.Name) {
	if _, ok := prefixes[n.Space]; !ok && n.Space != "" {
		w.b.WriteString(` xmlns:x="`)
		w.escape(n.Space)
		w.b.WriteByte('"')
	}
}

// validXMLName reports whether a property name read from a request can be written back: an XML name of at most
// 128 bytes and a namespace of at most 1024 bytes.
func validXMLName(n xml.Name) bool {
	if n.Local == "" || len(n.Local) > 128 || len(n.Space) > 1024 || strings.ContainsAny(n.Local, ":") {
		return false
	}
	for i, r := range n.Local {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= 0x80 && r != utf8.RuneError || i > 0 && (r == '-' || r == '.' || r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func dav(local string) xml.Name    { return xml.Name{Space: nsDAV, Local: local} }
func caldav(local string) xml.Name { return xml.Name{Space: nsCalDAV, Local: local} }
