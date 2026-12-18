package vcard

import (
	"encoding/base64"
	"fmt"
	"strings"
)

// singles are the properties RFC 6350 section 6 allows at most once a card (cardinality *1 or 1); RFC 2426
// allows N, BDAY, PRODID, REV and UID once too.
var singles = []string{"KIND", "N", "BDAY", "ANNIVERSARY", "GENDER", "PRODID", "REV", "UID"}

// kinds are the values of KIND that RFC 6350 section 6.1.4 names; others of the token form are allowed too.
var kinds = map[string]bool{"INDIVIDUAL": true, "GROUP": true, "ORG": true, "LOCATION": true}

// Validate checks a parsed card against the rules of RFC 6350 (version 4.0) or RFC 2426 (version 3.0) that a
// stored card must keep:
//   - VERSION once, 4.0 or 3.0, and first in a 4.0 card;
//   - FN at least once; N once in a 3.0 card and at most once in a 4.0 one; KIND, BDAY, ANNIVERSARY, GENDER,
//     PRODID, REV and UID at most once;
//   - the structure of N (5 components; up to 5 in 3.0), ADR (7; up to 7 in 3.0), GENDER and CLIENTPIDMAP,
//     the value of KIND, BDAY, ANNIVERSARY, REV and UID, and MEMBER only in a card of KIND group;
//   - the parameters VALUE (one token), PREF (1 to 100), PID, and ENCODING, which may only be b (base64,
//     with a value that decodes as such).
//
// Properties of other names (X- and later RFCs) are kept and not checked.
func Validate(c *Card) error {
	if c == nil {
		return &Problem{Path: "VCARD", Reason: "a nil vCard"}
	}
	bad := func(name, format string, a ...any) error {
		path := "VCARD"
		if name != "" {
			path += "/" + name
		}
		return &Problem{Path: path, Reason: fmt.Sprintf(format, a...)}
	}
	versions := c.PropsNamed("VERSION")
	if len(versions) != 1 {
		return bad("VERSION", "%d VERSION properties, not 1", len(versions))
	}
	v := versions[0].Value
	if v != "4.0" && v != "3.0" {
		return bad("VERSION", "a version other than 4.0 or 3.0")
	}
	v4 := v == "4.0"
	if v4 && c.Props[0].Name != "VERSION" {
		return bad("VERSION", "not the first property of a 4.0 card")
	}
	if len(c.PropsNamed("FN")) == 0 {
		return bad("FN", "no FN")
	}
	if !v4 && c.Prop("N") == nil {
		return bad("N", "no N in a 3.0 card")
	}
	for _, name := range singles {
		if n := len(c.PropsNamed(name)); n > 1 {
			return bad(name, "%d %s properties, at most 1", n, name)
		}
	}
	group := false
	if k := c.Prop("KIND"); k != nil {
		kind := strings.ToUpper(k.Value)
		if !kinds[kind] && !validName(kind) {
			return bad("KIND", "not a kind")
		}
		group = kind == "GROUP"
	}
	for i := range c.Props {
		p := &c.Props[i]
		if err := checkParams(p); err != nil {
			return bad(p.Name, "%s", err)
		}
		if err := checkValue(p, v4, group); err != nil {
			return bad(p.Name, "%s", err)
		}
	}
	return nil
}

type reason string

func (r reason) Error() string { return string(r) }

func reasonf(format string, a ...any) error { return reason(fmt.Sprintf(format, a...)) }

func checkParams(p *Property) error {
	for _, prm := range p.Params {
		switch prm.Name {
		case "VALUE":
			if len(prm.Values) != 1 || !validName(prm.Values[0]) {
				return reasonf("VALUE is not one value type")
			}
		case "PREF":
			if len(prm.Values) != 1 {
				return reasonf("PREF is not one number from 1 to 100")
			}
			if n, err := ParseInteger(prm.Values[0]); err != nil || n < 1 || n > 100 {
				return reasonf("PREF is not one number from 1 to 100")
			}
		case "PID":
			for _, id := range prm.Values {
				a, b, dot := strings.Cut(id, ".")
				if _, ok := digits(a); !ok {
					return reasonf("PID is not a list of identifiers")
				}
				if _, ok := digits(b); dot && !ok {
					return reasonf("PID is not a list of identifiers")
				}
			}
		case "ENCODING":
			if len(prm.Values) != 1 || !strings.EqualFold(prm.Values[0], "b") {
				return reasonf("an ENCODING other than b")
			}
			// Some writers leave out the padding; both forms are base64 all the same.
			if !isBase64(p.Value) {
				return reasonf("a value that is not base64")
			}
		}
	}
	return nil
}

// isBase64 is whether s is base64 with or without padding, checked without decoding it into memory.
func isBase64(s string) bool {
	enc := base64.StdEncoding
	if !strings.HasSuffix(s, "=") && len(s)%4 != 0 {
		enc = base64.RawStdEncoding
	}
	// Decoding in chunks keeps the check from allocating the photo it may carry.
	var buf [3 * 1024]byte
	for len(s) > 4*1024 {
		if _, err := enc.Decode(buf[:], []byte(s[:4*1024])); err != nil {
			return false
		}
		s = s[4*1024:]
	}
	_, err := enc.Decode(buf[:], []byte(s))
	return err == nil
}

// structured checks that the value of p has between least and most components.
func structured(p *Property, least, most int) ([][]string, error) {
	comps, err := SplitStructured(p.Value)
	if err != nil {
		return nil, reasonf("too many values")
	}
	if len(comps) < least || len(comps) > most {
		if least == most {
			return nil, reasonf("%d components, not %d", len(comps), least)
		}
		return nil, reasonf("%d components, not %d to %d", len(comps), least, most)
	}
	return comps, nil
}

func checkValue(p *Property, v4, group bool) error {
	vtype, _ := p.Param("VALUE")
	switch p.Name {
	case "N":
		least := 1
		if v4 {
			least = 5
		}
		_, err := structured(p, least, 5)
		return err
	case "ADR":
		least := 1
		if v4 {
			least = 7
		}
		_, err := structured(p, least, 7)
		return err
	case "GENDER":
		comps, err := structured(p, 1, 2)
		if err != nil {
			return err
		}
		if len(comps[0]) != 1 {
			return reasonf("a sex that is a list")
		}
		switch strings.ToUpper(comps[0][0]) {
		case "", "M", "F", "O", "N", "U":
		default:
			return reasonf("a sex other than M, F, O, N, U or none")
		}
	case "CLIENTPIDMAP":
		comps, err := structured(p, 2, 2)
		if err != nil {
			return err
		}
		if n, ok := digits(comps[0][0]); len(comps[0]) != 1 || !ok || n == 0 || comps[1][0] == "" {
			return reasonf("not a source identifier and a URI")
		}
	case "BDAY", "ANNIVERSARY":
		if strings.EqualFold(vtype, "text") {
			return nil
		}
		if _, err := ParseDateAndOrTime(p.Value); err != nil {
			return reasonf("not a date and or time")
		}
	case "REV":
		if _, err := ParseTimestamp(p.Value); err != nil {
			return reasonf("not a timestamp")
		}
	case "UID":
		if p.Value == "" || len(p.Value) > MaxUIDBytes {
			return reasonf("a UID empty or longer than %d bytes", MaxUIDBytes)
		}
	case "MEMBER":
		if !group {
			return reasonf("MEMBER in a card that is not of KIND group")
		}
	}
	return nil
}
