// Package vcard reads and writes vCards (RFC 6350, version 4.0, and RFC 2426, version 3.0, which most
// contact clients still write) strictly and within hard limits (M7.2, docs/MAILSERVER.md section 7; work
// item #457). It is the parser CardDAV, JMAP contacts and the contact import of later slices stand on.
//
// ParseAll reads a stream of one or more vCards, Parse exactly one. Lines are unfolded (RFC 6350 section 3.2,
// restoring a UTF-8 sequence split by a fold) and every content line is read by the grammar of section 3.3: an
// optional group, the name, parameters with quoted and RFC 6868 encoded values, and the value. Every size and
// count is bounded before it is allocated: the stream (MaxBytes), a card (MaxCardBytes), a content line
// (MaxLineBytes), a name or group (MaxNameBytes), the parameters (MaxParams, MaxParamValues,
// MaxParamValuesTotal), the cards (MaxCards) and the properties (MaxProperties, MaxCardProperties). Anything
// beyond a limit or outside the grammar refuses the whole stream with an *Error.
//
// A property keeps its value as written (still escaped), so a card read and written again says the same. The
// typed readers turn a value into its meaning: UnescapeText, SplitList and SplitStructured (N, ADR, ORG,
// GENDER), DateAndOrTime and Timestamp. Validate applies the rules of RFC 6350 section 6 that a stored card
// must keep. Encode writes a card back with CRLF and lines folded at 75 octets, and refuses a value that would
// break a line (principle 3 of the design: CR and LF never reach a protocol line).
//
// Not here: vCard 2.1 (parameters without a name, quoted-printable, character sets other than UTF-8), the
// xCard and jCard forms, and the CardDAV rules for one stored resource (RFC 6352 section 5.1: one vCard with a
// UID); they come with the slices that use them, if ever.
package vcard

import "fmt"

// Limits. Each is a constant: a card that needs more is not one we read.
const (
	// MaxBytes is the largest stream ParseAll reads, folds and line ends included.
	MaxBytes = 8 << 20
	// MaxCardBytes is the largest card, from its BEGIN line to its END line, folds and line ends included.
	// It leaves room for an embedded photo of about a megabyte.
	MaxCardBytes = 2 << 20
	// MaxLineBytes is the longest content line, unfolded.
	MaxLineBytes = 1536 << 10
	// MaxNameBytes is the longest group, property or parameter name.
	MaxNameBytes = 64
	// MaxParams is the most parameters one property may have.
	MaxParams = 32
	// MaxParamValues is the most values one parameter may have, a parameter given more than once included.
	MaxParamValues = 32
	// MaxParamValuesTotal is the most parameter values a stream may have in all.
	MaxParamValuesTotal = 200_000
	// MaxCards is the most cards a stream may have.
	MaxCards = 10_000
	// MaxProperties is the most properties a stream may have in all.
	MaxProperties = 200_000
	// MaxCardProperties is the most properties one card may have.
	MaxCardProperties = 5_000
	// MaxListValues is the most values SplitList and SplitStructured return.
	MaxListValues = 1_000
	// MaxUIDBytes is the longest UID Validate accepts.
	MaxUIDBytes = 1024
)

// Card is one vCard: its properties in the order they were written, BEGIN and END not among them.
type Card struct {
	Props []Property
}

// Property is one content line. Group is as written (groups compare without regard to case), Name upper case
// after Parse. Value is as written: text is still escaped (UnescapeText reads it).
type Property struct {
	Group  string
	Name   string
	Params []Param
	Value  string
}

// Param is one parameter of a property. Its name is upper case after Parse and its values are decoded (quotes
// removed, RFC 6868 applied). A parameter given more than once (TYPE=home;TYPE=voice, as many version 3.0
// writers do) is read as one with all the values, in order.
type Param struct {
	Name   string
	Values []string
}

// Error is a stream Parse refused: beyond a limit or outside the grammar. Reason never quotes the stream.
type Error struct {
	// Line is the physical line where the content line starts, from 1; 0 when it is about the whole stream.
	Line   int
	Reason string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("vcard: refused at line %d: %s", e.Line, e.Reason)
	}
	return "vcard: refused: " + e.Reason
}

// Problem is a rule of RFC 6350 a parsed card breaks (Validate). Path names the property, such as VCARD/N;
// Reason never quotes a value.
type Problem struct {
	Path   string
	Reason string
}

func (p *Problem) Error() string { return "vcard: invalid: " + p.Path + ": " + p.Reason }

// Prop is the first property called name (upper case), or nil.
func (c *Card) Prop(name string) *Property {
	for i := range c.Props {
		if c.Props[i].Name == name {
			return &c.Props[i]
		}
	}
	return nil
}

// PropsNamed is every property called name (upper case), in order.
func (c *Card) PropsNamed(name string) []*Property {
	var out []*Property
	for i := range c.Props {
		if c.Props[i].Name == name {
			out = append(out, &c.Props[i])
		}
	}
	return out
}

// Version is the value of the first VERSION property, or "".
func (c *Card) Version() string {
	if p := c.Prop("VERSION"); p != nil {
		return p.Value
	}
	return ""
}

// Param is the first value of the parameter called name (upper case).
func (p *Property) Param(name string) (string, bool) {
	for _, prm := range p.Params {
		if prm.Name == name && len(prm.Values) > 0 {
			return prm.Values[0], true
		}
	}
	return "", false
}

// ParamValues is every value of the parameter called name (upper case), or nil.
func (p *Property) ParamValues(name string) []string {
	for _, prm := range p.Params {
		if prm.Name == name {
			return prm.Values
		}
	}
	return nil
}
