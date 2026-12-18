package vcard

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// ParseReader reads at most MaxBytes from r and parses them as a stream of vCards; a longer stream is refused
// without reading on.
func ParseReader(r io.Reader) ([]*Card, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	return ParseAll(data)
}

// Parse reads exactly one vCard; a stream of more than one is refused.
func Parse(data []byte) (*Card, error) {
	cards, err := ParseAll(data)
	if err != nil {
		return nil, err
	}
	if len(cards) != 1 {
		return nil, &Error{Reason: "more than one vCard"}
	}
	return cards[0], nil
}

// ParseAll reads a stream of one or more vCards, each from BEGIN:VCARD to END:VCARD. Lines end in CRLF or LF
// (exports often use LF); a byte order mark at the start and empty lines between and after the cards are
// allowed, nothing else is outside a card. Names in the returned cards are upper case.
func ParseAll(data []byte) ([]*Card, error) {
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
	lineOffset := 0 // the offset of that line in the stream
	lineNo := 0
	offset := 0 // of the physical line being read
	flush := func() error {
		if start == 0 {
			return nil
		}
		err := p.contentLine(line, start, lineOffset)
		start = 0
		return err
	}
	for len(data) > 0 {
		var phys []byte
		size := len(data) // of the physical line, its line end included
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			phys, data, size = data[:i], data[i+1:], i+1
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
		} else {
			if err := flush(); err != nil {
				return nil, err
			}
			if len(phys) == 0 {
				if p.card != nil {
					return nil, &Error{Line: lineNo, Reason: "an empty line"}
				}
			} else {
				if len(phys) > MaxLineBytes {
					return nil, &Error{Line: lineNo, Reason: fmt.Sprintf("a content line longer than %d bytes", MaxLineBytes)}
				}
				line = append(line[:0], phys...)
				start, lineOffset = lineNo, offset
			}
		}
		offset += size
		// The open card counts from its BEGIN line to the line just read; a BEGIN line is only read when the
		// line after it starts, so the count is checked after that.
		if p.card != nil && offset-p.cardStart > MaxCardBytes {
			return nil, &Error{Line: p.cardLine, Reason: fmt.Sprintf("a vCard larger than %d bytes", MaxCardBytes)}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if p.card != nil {
		return nil, &Error{Reason: "a vCard is not closed with END:VCARD"}
	}
	return p.cards, nil
}

type parser struct {
	cards       []*Card
	card        *Card // the open card, or nil between cards
	cardStart   int   // the offset of its BEGIN line
	cardLine    int   // the line of its BEGIN line
	properties  int
	paramValues int
}

func isNameChar(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-'
}

// validName is a name of the grammar's iana-token or x-name form (or a group) within MaxNameBytes.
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

// isCtl is a control character other than HTAB, which no value may hold (RFC 6350 section 3.3, VALUE-CHAR).
func isCtl(b byte) bool { return b < 0x20 && b != '\t' || b == 0x7f }

// safeChar is a byte of an unquoted parameter value (SAFE-CHAR).
func safeChar(b byte) bool {
	return !isCtl(b) && b != '"' && b != ';' && b != ':' && b != ','
}

// contentLine reads one unfolded line that started on physical line n, at offset at of the stream.
func (p *parser) contentLine(raw []byte, n, at int) error {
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
	group := ""
	if i < len(s) && s[i] == '.' {
		group = s[:i]
		j := i + 1
		for j < len(s) && isNameChar(s[j]) {
			j++
		}
		if j == i+1 {
			return refuse("a group without a property name")
		}
		if j-i-1 > MaxNameBytes {
			return refuse("a name longer than %d bytes", MaxNameBytes)
		}
		s, i = s[i+1:], j-i-1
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
		pi := -1 // the parameter given before under this name
		for k := range params {
			if params[k].Name == pname {
				pi = k
			}
		}
		if pi < 0 {
			if len(params) >= MaxParams {
				return refuse("a property with more than %d parameters", MaxParams)
			}
			params = append(params, Param{Name: pname})
			pi = len(params) - 1
		}
		for {
			if len(params[pi].Values) >= MaxParamValues {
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
			params[pi].Values = append(params[pi].Values, decodeParam(v))
			p.paramValues++
			if pos < len(s) && s[pos] == ',' {
				pos++
				continue
			}
			break
		}
	}
	for x := 0; x < len(value); x++ {
		if isCtl(value[x]) {
			return refuse("a control character in a value")
		}
	}

	switch name {
	case "BEGIN", "END":
		if group != "" || len(params) > 0 {
			return refuse("%s with a group or parameters", name)
		}
		if !strings.EqualFold(value, "VCARD") {
			return refuse("%s of something other than VCARD", name)
		}
		if name == "BEGIN" {
			if p.card != nil {
				return refuse("a vCard inside a vCard")
			}
			if len(p.cards) >= MaxCards {
				return refuse("more than %d vCards", MaxCards)
			}
			p.card = &Card{}
			p.cardLine = n
			p.cardStart = at
			return nil
		}
		if p.card == nil {
			return refuse("END:VCARD without BEGIN:VCARD")
		}
		p.cards = append(p.cards, p.card)
		p.card = nil
		return nil
	}
	if p.card == nil {
		return refuse("a property outside a vCard")
	}
	if p.properties >= MaxProperties {
		return refuse("more than %d properties", MaxProperties)
	}
	if len(p.card.Props) >= MaxCardProperties {
		return refuse("a vCard with more than %d properties", MaxCardProperties)
	}
	p.card.Props = append(p.card.Props, Property{Group: group, Name: name, Params: params, Value: value})
	p.properties++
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
