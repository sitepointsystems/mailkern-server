// Package ical reads and writes iCalendar objects (RFC 5545) strictly and within hard limits (M7.1,
// docs/MAILSERVER.md section 7; work item #456). It is the parser CalDAV, JMAP calendars and the calendar import
// of later slices stand on.
//
// Parse reads one VCALENDAR object into a tree of components and properties. It unfolds the lines (RFC 5545
// section 3.1, restoring a UTF-8 sequence split by a fold), reads every content line by the grammar (names,
// parameters with quoted and RFC 6868 encoded values, the value) and checks that BEGIN and END nest. Every size
// and count is bounded before it is allocated: the object (MaxBytes), a content line (MaxLineBytes), a name
// (MaxNameBytes), the parameters (MaxParams, MaxParamValues, MaxParamValuesTotal), the nesting (MaxDepth), the
// components (MaxComponents) and the properties (MaxProperties, MaxComponentProperties). Anything beyond a limit
// or outside the grammar refuses the whole object with an *Error.
//
// A property keeps its value as written (still escaped), so an object read and written again says the same.
// The typed readers turn a value into its meaning: UnescapeText and SplitText, DateTime, Duration, UTC offset,
// Period and Recur (an RRULE). Validate applies the rules of RFC 5545 section 3.6 that a stored object must
// keep: the required properties and those allowed once, where each known component may sit, and the value of
// every property whose type the RFC fixes. Encode writes the tree back with CRLF and lines folded at 75 octets,
// and refuses a value that would break a line (principle 3 of the design: CR and LF never reach a protocol line).
//
// Since M7.4 (#459): Zones resolves TZIDs (Go's zone database, vendor prefixes, the object's VTIMEZONE compiled
// into a zone, tz.go) and Expand yields the instances of a recurrence set (RRULE, RDATE, EXDATE and overrides,
// with RANGE=THISANDFUTURE, within a work budget, expand.go).
//
// Not here: the CalDAV rules for one stored resource (RFC 4791 section 4.1: one UID, no METHOD), which are
// internal/caldav's, and RFC 7529 (RSCALE, SKIP).
package ical

import "fmt"

// Limits. Each is a constant: an object that needs more is not one we read.
const (
	// MaxBytes is the largest object Parse reads, folds and line ends included.
	MaxBytes = 4 << 20
	// MaxLineBytes is the longest content line, unfolded: room for a todo's description of 64 KiB with every
	// character escaped (docs/TODOS.md).
	MaxLineBytes = 192 << 10
	// MaxNameBytes is the longest component, property or parameter name.
	MaxNameBytes = 64
	// MaxParams is the most parameters one property may have.
	MaxParams = 32
	// MaxParamValues is the most values one parameter may have.
	MaxParamValues = 32
	// MaxParamValuesTotal is the most parameter values an object may have in all.
	MaxParamValuesTotal = 100_000
	// MaxDepth is the deepest components may nest; VCALENDAR is depth 1 and RFC 5545 needs 3.
	MaxDepth = 8
	// MaxComponents is the most components an object may have, VCALENDAR included.
	MaxComponents = 10_000
	// MaxProperties is the most properties an object may have in all.
	MaxProperties = 100_000
	// MaxComponentProperties is the most properties one component may have.
	MaxComponentProperties = 5_000
	// MaxUIDBytes is the longest UID Validate accepts.
	MaxUIDBytes = 1024
	// MaxRecurList is the most values one BYxxx part of a recurrence rule may have.
	MaxRecurList = 400
	// MaxRecurNumber is the largest COUNT or INTERVAL of a recurrence rule.
	MaxRecurNumber = 1_000_000
	// maxDurationDigits is the most digits one number of a duration may have.
	maxDurationDigits = 7
)

// Component is a component (VCALENDAR, VEVENT, VALARM, ...) with its properties and the components inside it,
// in the order they were written. Names are upper case after Parse.
type Component struct {
	Name     string
	Props    []Property
	Children []*Component
}

// Property is one content line. Value is as written: text is still escaped (UnescapeText reads it).
type Property struct {
	Name   string
	Params []Param
	Value  string
}

// Param is one parameter of a property. Values are decoded (quotes removed, RFC 6868 applied).
type Param struct {
	Name   string
	Values []string
}

// Error is an object Parse refused: beyond a limit or outside the grammar. Reason never quotes the object.
type Error struct {
	// Line is the physical line where the content line starts, from 1; 0 when it is about the whole object.
	Line   int
	Reason string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("ical: refused at line %d: %s", e.Line, e.Reason)
	}
	return "ical: refused: " + e.Reason
}

// Problem is a rule of RFC 5545 a parsed object breaks (Validate). Path names the component, such as
// VCALENDAR/VEVENT#2/VALARM#1; Reason never quotes a value.
type Problem struct {
	Path   string
	Reason string
}

func (p *Problem) Error() string { return "ical: invalid: " + p.Path + ": " + p.Reason }

// Prop is the first property called name (upper case), or nil.
func (c *Component) Prop(name string) *Property {
	for i := range c.Props {
		if c.Props[i].Name == name {
			return &c.Props[i]
		}
	}
	return nil
}

// PropsNamed is every property called name (upper case), in order.
func (c *Component) PropsNamed(name string) []*Property {
	var out []*Property
	for i := range c.Props {
		if c.Props[i].Name == name {
			out = append(out, &c.Props[i])
		}
	}
	return out
}

// ChildrenNamed is every component inside c called name (upper case), in order.
func (c *Component) ChildrenNamed(name string) []*Component {
	var out []*Component
	for _, ch := range c.Children {
		if ch.Name == name {
			out = append(out, ch)
		}
	}
	return out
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
