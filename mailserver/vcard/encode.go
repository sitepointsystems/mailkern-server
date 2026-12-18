package vcard

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// maxOctets is the longest physical line Encode writes, CRLF not counted (RFC 6350 section 3.2).
const maxOctets = 75

// Encode writes c as a vCard: CRLF line ends, lines folded at 75 octets without splitting a UTF-8 sequence,
// parameter values quoted where they must be and RFC 6868 encoded. It refuses a card Parse could not have
// made: a bad group or name, a parameter without values, or a control character in a value (CR and LF above
// all).
func (c *Card) Encode() ([]byte, error) {
	var b bytes.Buffer
	if err := encode(&b, c); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// EncodeAll writes cards one after the other, as a stream ParseAll reads.
func EncodeAll(cards []*Card) ([]byte, error) {
	var b bytes.Buffer
	for _, c := range cards {
		if err := encode(&b, c); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

func encodeErr(format string, a ...any) error {
	return errors.New("vcard: cannot write: " + fmt.Sprintf(format, a...))
}

func encode(b *bytes.Buffer, c *Card) error {
	if c == nil {
		return encodeErr("a nil vCard")
	}
	fold(b, "BEGIN:VCARD")
	var l strings.Builder
	for i := range c.Props {
		p := &c.Props[i]
		if p.Group != "" && !validName(p.Group) {
			return encodeErr("an invalid group")
		}
		if !validName(p.Name) {
			return encodeErr("an invalid property name")
		}
		if n := strings.ToUpper(p.Name); n == "BEGIN" || n == "END" {
			return encodeErr("a property called %s", n)
		}
		l.Reset()
		if p.Group != "" {
			l.WriteString(p.Group)
			l.WriteByte('.')
		}
		l.WriteString(p.Name)
		for _, prm := range p.Params {
			if !validName(prm.Name) {
				return encodeErr("an invalid parameter name")
			}
			if len(prm.Values) == 0 {
				return encodeErr("a parameter without values")
			}
			l.WriteByte(';')
			l.WriteString(prm.Name)
			l.WriteByte('=')
			for j, v := range prm.Values {
				if j > 0 {
					l.WriteByte(',')
				}
				if err := encodeParam(&l, v); err != nil {
					return err
				}
			}
		}
		l.WriteByte(':')
		if !utf8.ValidString(p.Value) {
			return encodeErr("a value that is not UTF-8")
		}
		for x := 0; x < len(p.Value); x++ {
			if isCtl(p.Value[x]) {
				return encodeErr("a control character in a value")
			}
		}
		l.WriteString(p.Value)
		fold(b, l.String())
	}
	fold(b, "END:VCARD")
	return nil
}

// encodeParam writes one parameter value: RFC 6868 for ^, line breaks and double quotes, and quotes around a
// value that holds ';', ':' or ','.
func encodeParam(l *strings.Builder, v string) error {
	if !utf8.ValidString(v) {
		return encodeErr("a parameter value that is not UTF-8")
	}
	quote := strings.ContainsAny(v, ";:,")
	if quote {
		l.WriteByte('"')
	}
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '^':
			l.WriteString("^^")
		case c == '\n':
			l.WriteString("^n")
		case c == '"':
			l.WriteString("^'")
		case isCtl(c):
			return encodeErr("a control character in a parameter value")
		default:
			l.WriteByte(c)
		}
	}
	if quote {
		l.WriteByte('"')
	}
	return nil
}

// fold writes one content line in physical lines of at most maxOctets, each continuation led by a space.
func fold(b *bytes.Buffer, line string) {
	limit := maxOctets
	for len(line) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		b.WriteString(line[:cut])
		b.WriteString("\r\n ")
		line = line[cut:]
		limit = maxOctets - 1
	}
	b.WriteString(line)
	b.WriteString("\r\n")
}
