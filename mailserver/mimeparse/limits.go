package mimeparse

import "fmt"

// Limits bounds a parse (docs/MAILSERVER.md section 4, "Limits"). A message that crosses one of them is
// refused: Parse returns a *Refusal, which the SMTP session is to answer with 554 5.6.0 once the pipeline
// runs the parse at the end of DATA (M1.9).
type Limits struct {
	MaxHeaderBytes int // one header section, the blank line that ends it included
	MaxFields      int // header fields in one header section
	MaxFieldBytes  int // one field once unfolded: name, colon and value, without the line breaks
	MaxDepth       int // nesting: the top-level message is depth 0, its body parts depth 1, and so on
	MaxParts       int // body parts below the top-level message, containers included
}

// DefaultLimits are the M1 values of the design.
func DefaultLimits() Limits {
	return Limits{
		MaxHeaderBytes: 1 << 20,
		MaxFields:      1000,
		MaxFieldBytes:  64 << 10,
		MaxDepth:       10,
		MaxParts:       500,
	}
}

// Ceilings are the hard upper bounds a setting may not exceed.
var Ceilings = Limits{
	MaxHeaderBytes: 4 << 20,
	MaxFields:      10000,
	MaxFieldBytes:  1 << 20,
	MaxDepth:       32,
	MaxParts:       5000,
}

// Validate checks every limit against its ceiling.
func (l Limits) Validate() error {
	for _, c := range []struct {
		name       string
		v, ceiling int
	}{
		{"MaxHeaderBytes", l.MaxHeaderBytes, Ceilings.MaxHeaderBytes},
		{"MaxFields", l.MaxFields, Ceilings.MaxFields},
		{"MaxFieldBytes", l.MaxFieldBytes, Ceilings.MaxFieldBytes},
		{"MaxDepth", l.MaxDepth, Ceilings.MaxDepth},
		{"MaxParts", l.MaxParts, Ceilings.MaxParts},
	} {
		if c.v < 1 || c.v > c.ceiling {
			return fmt.Errorf("mimeparse: %s must be between 1 and %d, not %d", c.name, c.ceiling, c.v)
		}
	}
	if l.MaxFieldBytes > l.MaxHeaderBytes {
		return fmt.Errorf("mimeparse: MaxFieldBytes (%d) must not exceed MaxHeaderBytes (%d)", l.MaxFieldBytes, l.MaxHeaderBytes)
	}
	return nil
}
