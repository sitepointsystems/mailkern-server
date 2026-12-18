package ical

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// ParseReader reads at most MaxBytes from r and parses them; a longer object is refused without reading on.
func ParseReader(r io.Reader) (*Component, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads one iCalendar object: BEGIN:VCALENDAR, its content and END:VCALENDAR. Lines end in CRLF or LF
// (exports often use LF); a byte order mark at the start and empty lines after the end are allowed, nothing
// else is. The returned tree's names are upper case.
func Parse(data []byte) (*Component, error) {
	if len(data) > MaxBytes {
		return nil, &Error{Reason: fmt.Sprintf("larger than %d bytes", MaxBytes)}
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, &Error{Reason: "empty"}
	}
	p := &parser{}
	var line []byte // the content line being unfolded
	start := 0      // its first physical line; 0 when there is none
	lineNo := 0
	flush := func() error {
		if start == 0 {
			return nil
		}
		err := p.contentLine(line, start)
		start = 0
		return err
	}
	for len(data) > 0 {
		var phys []byte
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			phys, data = data[:i], data[i+1:]
		} else {
			phys, data = data, nil
		}
		lineNo++
		phys = bytes.TrimSuffix(phys, []byte{'\r'})
		if len(phys) > 0 && (phys[0] == ' ' || phys[0] == '\t') {
			if start == 0 {
				return nil, &Error{Line: lineNo, Reason: "a folded line continues no content line"}
			}
			if len(line)+len(phys)-1 > MaxLineBytes {
				return nil, &Error{Line: start, Reason: fmt.Sprintf("a content line longer than %d bytes", MaxLineBytes)}
			}
			line = append(line, phys[1:]...)
			continue
		}
		if err := flush(); err != nil {
			return nil, err
		}
		if len(phys) == 0 {
			if !p.done {
				return nil, &Error{Line: lineNo, Reason: "an empty line"}
			}
			continue
		}
		if p.done {
			return nil, &Error{Line: lineNo, Reason: "content after END:VCALENDAR"}
		}
		if len(phys) > MaxLineBytes {
			return nil, &Error{Line: lineNo, Reason: fmt.Sprintf("a content line longer than %d bytes", MaxLineBytes)}
		}
		line = append(line[:0], phys...)
		start = lineNo
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if !p.done {
		return nil, &Error{Reason: "the calendar is not closed with END:VCALENDAR"}
	}
	return p.root, nil
}

type parser struct {
	root        *Component
	stack       []*Component
	done        bool
	components  int
	properties  int
	paramValues int
}

func isNameChar(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-'
}

// validName is a name of the grammar's iana-token or x-name form within MaxNameBytes.
func validName(s string) bool {
	if s == "" || len(s) > MaxNameBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isNameChar(s[i]) {
			return false
		}
	}
	return true
}

// isCtl is a control character other than HTAB, which no value may hold (RFC 5545 section 3.1, VALUE-CHAR).
func isCtl(b byte) bool { return b < 0x20 && b != '\t' || b == 0x7f }

// safeChar is a byte of an unquoted parameter value (SAFE-CHAR).
func safeChar(b byte) bool {
	return !isCtl(b) && b != '"' && b != ';' && b != ':' && b != ','
}

func (p *parser) contentLine(raw []byte, n int) error {
	refuse := func(format string, a ...any) error { return &Error{Line: n, Reason: fmt.Sprintf(format, a...)} }
	if !utf8.Valid(raw) {
		return refuse("not UTF-8")
	}
	s := string(raw)
	i := 0
	for i < len(s) && isNameChar(s[i]) {
		i++
	}
	if i == 0 {
		return refuse("a content line without a name")
	}
	if i > MaxNameBytes {
		return refuse("a name longer than %d bytes", MaxNameBytes)
	}
	name := strings.ToUpper(s[:i])
	var params []Param
	pos := i
	var value string
	for {
		if pos >= len(s) {
			return refuse("a content line without ':'")
		}
		if s[pos] == ':' {
			value = s[pos+1:]
			break
		}
		if s[pos] != ';' {
			return refuse("an unexpected character after a name or parameter")
		}
		pos++
		j := pos
		for j < len(s) && isNameChar(s[j]) {
			j++
		}
		if j == pos {
			return refuse("a parameter without a name")
		}
		if j-pos > MaxNameBytes {
			return refuse("a name longer than %d bytes", MaxNameBytes)
		}
		pname := strings.ToUpper(s[pos:j])
		if j >= len(s) || s[j] != '=' {
			return refuse("a parameter without '='")
		}
		pos = j + 1
		var values []string
		for {
			if len(values) >= MaxParamValues {
				return refuse("a parameter with more than %d values", MaxParamValues)
			}
			if p.paramValues >= MaxParamValuesTotal {
				return refuse("more than %d parameter values", MaxParamValuesTotal)
			}
			var v string
			if pos < len(s) && s[pos] == '"' {
				k := strings.IndexByte(s[pos+1:], '"')
				if k < 0 {
					return refuse("a quoted parameter value without its closing quote")
				}
				v = s[pos+1 : pos+1+k]
				for x := 0; x < len(v); x++ {
					if isCtl(v[x]) {
						return refuse("a control character in a parameter value")
					}
				}
				pos += k + 2
			} else {
				k := pos
				for k < len(s) && safeChar(s[k]) {
					k++
				}
				v = s[pos:k]
				pos = k
			}
			values = append(values, decodeParam(v))
			p.paramValues++
			if pos < len(s) && s[pos] == ',' {
				pos++
				continue
			}
			break
		}
		for _, prev := range params {
			if prev.Name == pname {
				return refuse("a parameter given twice")
			}
		}
		if len(params) >= MaxParams {
			return refuse("a property with more than %d parameters", MaxParams)
		}
		params = append(params, Param{Name: pname, Values: values})
	}
	for x := 0; x < len(value); x++ {
		if isCtl(value[x]) {
			return refuse("a control character in a value")
		}
	}

	switch name {
	case "BEGIN", "END":
		if len(params) > 0 {
			return refuse("%s with parameters", name)
		}
		if !validName(value) {
			return refuse("%s without a valid component name", name)
		}
		cname := strings.ToUpper(value)
		if name == "BEGIN" {
			return p.begin(cname, refuse)
		}
		return p.end(cname, refuse)
	}
	if len(p.stack) == 0 {
		return refuse("the object does not begin with BEGIN:VCALENDAR")
	}
	if p.properties >= MaxProperties {
		return refuse("more than %d properties", MaxProperties)
	}
	top := p.stack[len(p.stack)-1]
	if len(top.Props) >= MaxComponentProperties {
		return refuse("a component with more than %d properties", MaxComponentProperties)
	}
	top.Props = append(top.Props, Property{Name: name, Params: params, Value: value})
	p.properties++
	return nil
}

func (p *parser) begin(name string, refuse func(string, ...any) error) error {
	if p.root == nil {
		if name != "VCALENDAR" {
			return refuse("the object does not begin with BEGIN:VCALENDAR")
		}
	} else if name == "VCALENDAR" {
		return refuse("a VCALENDAR inside a component")
	}
	if len(p.stack) >= MaxDepth {
		return refuse("components nested deeper than %d", MaxDepth)
	}
	if p.components >= MaxComponents {
		return refuse("more than %d components", MaxComponents)
	}
	c := &Component{Name: name}
	if p.root == nil {
		p.root = c
	} else {
		top := p.stack[len(p.stack)-1]
		top.Children = append(top.Children, c)
	}
	p.stack = append(p.stack, c)
	p.components++
	return nil
}

func (p *parser) end(name string, refuse func(string, ...any) error) error {
	if len(p.stack) == 0 {
		return refuse("the object does not begin with BEGIN:VCALENDAR")
	}
	if p.stack[len(p.stack)-1].Name != name {
		return refuse("END does not match the open component")
	}
	p.stack = p.stack[:len(p.stack)-1]
	if len(p.stack) == 0 {
		p.done = true
	}
	return nil
}

// decodeParam applies RFC 6868: ^n is a line break, ^' a double quote and ^^ a caret; any other ^ stays.
func decodeParam(v string) string {
	if strings.IndexByte(v, '^') < 0 {
		return v
	}
	var b strings.Builder
	b.Grow(len(v))
	for i := 0; i < len(v); i++ {
		if v[i] == '^' && i+1 < len(v) {
			switch v[i+1] {
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			case '\'':
				b.WriteByte('"')
				i++
				continue
			case '^':
				b.WriteByte('^')
				i++
				continue
			}
		}
		b.WriteByte(v[i])
	}
	return b.String()
}
