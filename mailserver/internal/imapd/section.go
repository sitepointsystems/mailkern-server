package imapd

import (
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// BODY[section]<partial> (RFC 3501, 6.4.5 and 9: section).

const (
	maxSectionDepth  = 32
	maxPartNumber    = 10000
	maxHeaderFields  = 64
	maxHeaderName    = 128
	maxFieldsSection = 64 << 10 // the bytes HEADER.FIELDS may collect
)

type section struct {
	path    []int    // part numbers; empty for the message itself
	text    string   // "", HEADER, HEADER.FIELDS, HEADER.FIELDS.NOT, TEXT or MIME
	fields  []string // for HEADER.FIELDS (.NOT), as the client wrote them
	partial bool
	start   int64
	count   int64
}

// spec writes the section as the response names it.
func (s section) spec() string {
	var b strings.Builder
	for i, n := range s.path {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.Itoa(n))
	}
	if s.text != "" {
		if len(s.path) > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s.text)
	}
	if len(s.fields) > 0 {
		b.WriteString(" (")
		for i, f := range s.fields {
			if i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(atomOrQuoted(f))
		}
		b.WriteByte(')')
	}
	return b.String()
}

func atomOrQuoted(s string) string {
	for i := 0; i < len(s); i++ {
		if !isAtomChar(s[i]) {
			return quote(s)
		}
	}
	if s == "" {
		return `""`
	}
	return s
}

// section reads what is between "[" and "]", the brackets included, and the partial after it.
func (p *parser) section() (section, error) {
	var s section
	if p.peek() != '[' {
		return s, errSyntax
	}
	p.i++
	for p.peek() >= '1' && p.peek() <= '9' {
		start := p.i
		for p.peek() >= '0' && p.peek() <= '9' {
			p.i++
		}
		n, err := strconv.Atoi(string(p.b[start:p.i]))
		if err != nil || n > maxPartNumber || len(s.path) == maxSectionDepth {
			return s, errSyntax
		}
		s.path = append(s.path, n)
		if p.peek() != '.' {
			break
		}
		p.i++
	}
	if p.peek() != ']' {
		if len(s.path) > 0 && p.b[p.i-1] != '.' {
			return s, errSyntax // "1HEADER"
		}
		start := p.i
		for c := p.peek(); c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '.'; c = p.peek() {
			p.i++
		}
		s.text = strings.ToUpper(string(p.b[start:p.i]))
		switch s.text {
		case "HEADER", "TEXT":
		case "MIME":
			if len(s.path) == 0 {
				return s, errSyntax
			}
		case "HEADER.FIELDS", "HEADER.FIELDS.NOT":
			if p.sp() != nil || p.peek() != '(' {
				return s, errSyntax
			}
			p.i++
			for {
				f, err := p.astring()
				if err != nil || f == "" || len(f) > maxHeaderName || len(s.fields) == maxHeaderFields {
					return s, errSyntax
				}
				s.fields = append(s.fields, f)
				if p.peek() == ')' {
					p.i++
					break
				}
				if p.sp() != nil {
					return s, errSyntax
				}
			}
		default:
			return s, errSyntax
		}
	} else if len(s.path) > 0 && p.i > 0 && p.b[p.i-1] == '.' {
		return s, errSyntax // "1.]"
	}
	if p.peek() != ']' {
		return s, errSyntax
	}
	p.i++
	if p.peek() == '<' {
		p.i++
		a, err := p.number()
		if err == nil && p.peek() == '.' {
			p.i++
			var c int64
			if c, err = p.number(); err == nil && c > 0 && p.peek() == '>' {
				p.i++
				s.partial, s.start, s.count = true, a, c
				return s, nil
			}
		}
		return s, errSyntax
	}
	return s, nil
}

// number reads a 32-bit number.
func (p *parser) number() (int64, error) {
	start := p.i
	for p.peek() >= '0' && p.peek() <= '9' {
		p.i++
	}
	if p.i == start || p.i-start > 10 {
		return 0, errSyntax
	}
	n, err := strconv.ParseInt(string(p.b[start:p.i]), 10, 64)
	if err != nil || n > 1<<32-1 {
		return 0, errSyntax
	}
	return n, nil
}

// piece is part of a section's data: bytes we made, or a range of the message file.
type piece struct {
	b      []byte
	off, n int64
	file   bool
}

func (pc piece) size() int64 {
	if pc.file {
		return pc.n
	}
	return int64(len(pc.b))
}

var errNoSuchPart = errors.New("imapd: no such part")

var crlf = []byte("\r\n")

// sectionData returns the pieces of a section of a message. A part that does not exist gives errNoSuchPart;
// the FETCH answer for it is then an empty string, as RFC 3501 6.4.5 allows.
func sectionData(d *msgData, s section) ([]piece, error) {
	if len(s.path) == 0 && s.text == "" {
		return []piece{{file: true, off: 0, n: d.m.Size}}, nil
	}
	m, err := d.parse()
	if err != nil {
		return nil, err
	}
	cur, isMsg := 0, true
	for _, k := range s.path {
		for {
			pt := &m.Parts[cur]
			if isMsg {
				if pt.Kind == mimeparse.KindMultipart {
					if k > len(pt.Children) {
						return nil, errNoSuchPart
					}
					cur, isMsg = pt.Children[k-1], false
				} else {
					if k != 1 {
						return nil, errNoSuchPart
					}
					isMsg = false
				}
				break
			}
			switch pt.Kind {
			case mimeparse.KindMultipart:
				if k > len(pt.Children) {
					return nil, errNoSuchPart
				}
				cur = pt.Children[k-1]
			case mimeparse.KindMessage:
				// A number below an attached message names a part of that message.
				cur, isMsg = pt.Children[0], true
				continue
			default:
				return nil, errNoSuchPart
			}
			break
		}
	}
	pt := &m.Parts[cur]
	// The header and text of a message: the message itself, or the message a message/rfc822 part holds.
	msgRoot := -1
	switch {
	case isMsg:
		msgRoot = cur
	case pt.Kind == mimeparse.KindMessage:
		msgRoot = pt.Children[0]
	}
	switch s.text {
	case "":
		return []piece{{file: true, off: pt.Body.Start, n: pt.Body.End - pt.Body.Start}}, nil
	case "MIME":
		return []piece{{file: true, off: pt.Header.Start, n: pt.Header.End - pt.Header.Start}, {b: crlf}}, nil
	}
	if msgRoot < 0 {
		return nil, errNoSuchPart
	}
	root := &m.Parts[msgRoot]
	switch s.text {
	case "HEADER":
		return []piece{{file: true, off: root.Header.Start, n: root.Header.End - root.Header.Start}, {b: crlf}}, nil
	case "TEXT":
		return []piece{{file: true, off: root.Body.Start, n: root.Body.End - root.Body.Start}}, nil
	}
	// HEADER.FIELDS and HEADER.FIELDS.NOT: the fields in the order of the message, then the blank line.
	fields := m.Fields
	if msgRoot != 0 {
		h, _, err := mimeparse.ParseHeaders(d.ra, root.Header, mimeparse.DefaultLimits())
		if err != nil {
			return nil, err
		}
		fields = h.Fields
	}
	want := s.text == "HEADER.FIELDS"
	var out []byte
	for _, f := range fields {
		named := false
		for _, n := range s.fields {
			if strings.EqualFold(n, f.Name) {
				named = true
				break
			}
		}
		if named != want {
			continue
		}
		n := f.Range.End - f.Range.Start
		if int64(len(out))+n > maxFieldsSection {
			break
		}
		buf := make([]byte, n)
		if _, err := d.ra.ReadAt(buf, f.Range.Start); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		out = append(out, buf...)
		if !bytes.HasSuffix(out, crlf) {
			out = append(out, crlf...)
		}
	}
	out = append(out, crlf...)
	return []piece{{b: out}}, nil
}

// cut applies a partial <start.count> to the pieces.
func cut(pieces []piece, start, count int64) []piece {
	var out []piece
	pos := int64(0)
	end := start + count
	for _, pc := range pieces {
		n := pc.size()
		lo, hi := max(start, pos), min(end, pos+n)
		if lo < hi {
			if pc.file {
				out = append(out, piece{file: true, off: pc.off + lo - pos, n: hi - lo})
			} else {
				out = append(out, piece{b: pc.b[lo-pos : hi-pos]})
			}
		}
		pos += n
	}
	return out
}
