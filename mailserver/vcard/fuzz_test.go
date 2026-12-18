package vcard

import (
	"reflect"
	"strings"
	"testing"
)

// checkLimits fails when a parsed stream breaks a limit ParseAll promises.
func checkLimits(t *testing.T, cards []*Card) {
	if len(cards) == 0 || len(cards) > MaxCards {
		t.Fatalf("%d cards", len(cards))
	}
	props, values := 0, 0
	for _, c := range cards {
		if len(c.Props) > MaxCardProperties {
			t.Fatalf("a card with %d properties", len(c.Props))
		}
		for _, p := range c.Props {
			props++
			if !validName(p.Name) || p.Name != strings.ToUpper(p.Name) || p.Group != "" && !validName(p.Group) ||
				len(p.Params) > MaxParams || len(p.Value) > MaxLineBytes || p.Name == "BEGIN" || p.Name == "END" {
				t.Fatalf("property %q", p.Name)
			}
			for i, prm := range p.Params {
				values += len(prm.Values)
				if len(prm.Values) == 0 || len(prm.Values) > MaxParamValues || !validName(prm.Name) {
					t.Fatalf("parameter %q with %d values", prm.Name, len(prm.Values))
				}
				for _, other := range p.Params[:i] {
					if other.Name == prm.Name {
						t.Fatalf("parameter %q twice", prm.Name)
					}
				}
			}
		}
	}
	if props > MaxProperties || values > MaxParamValuesTotal {
		t.Fatalf("%d properties, %d parameter values", props, values)
	}
}

// FuzzParse: whatever ParseAll reads stays within the limits, is written by EncodeAll and read back the same,
// and Validate never fails other than with a Problem.
func FuzzParse(f *testing.F) {
	f.Add([]byte(sample4()))
	f.Add([]byte(sample3LF))
	f.Add([]byte(sample4() + "\r\n" + sample3()))
	f.Add([]byte(strings.Replace(sample4(), "Größe", "Gr\xc3\r\n \xb6\xc3\x9fe", 1)))
	f.Add([]byte(wrap("g.X;A=\"a,b\";B=^n^'^^;A=c:v\r\n BEGIN:x\r\n")))
	f.Add([]byte(minimal("KIND:group\r\nMEMBER:urn:a\r\nBDAY:--0229T10-0530\r\nREV:1995-10-31T22:27:10Z\r\nPHOTO;ENCODING=b:QUJD\r\n")))
	f.Fuzz(func(t *testing.T, data []byte) {
		cards, err := ParseAll(data)
		if err != nil {
			if _, ok := err.(*Error); !ok {
				t.Fatalf("not an *Error: %v", err)
			}
			return
		}
		checkLimits(t, cards)
		for _, c := range cards {
			if err := Validate(c); err != nil {
				if _, ok := err.(*Problem); !ok {
					t.Fatalf("not a *Problem: %v", err)
				}
			}
		}
		out, err := EncodeAll(cards)
		if err != nil {
			t.Fatalf("a parsed stream not written: %v", err)
		}
		if len(out) > MaxBytes {
			return // line ends and folds may grow a stream near the limit
		}
		again, err := ParseAll(out)
		if err != nil {
			// Folding adds bytes, so a card near MaxCardBytes may grow past it; nothing else may fail.
			if e, ok := err.(*Error); ok && strings.Contains(e.Reason, "vCard larger than") {
				return
			}
			t.Fatalf("written but not read back: %v\n%q", err, out)
		}
		if !reflect.DeepEqual(again, cards) {
			t.Fatalf("read back differently:\n%q", out)
		}
	})
}

// FuzzValue: the readers of dates, times, timestamps and integers never panic, and what they read is written
// back to a value they read the same.
func FuzzValue(f *testing.F) {
	for _, s := range []string{"19850412", "1985-04", "1985", "--0412", "--04", "---12", "T102200Z", "T-2200",
		"T--00+0130", "19961022T140000-0800", "1953-10-15T23:10:00Z", "1987-09-27T08:30:00-06:00", "+7", "-42"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if d, err := ParseDateAndOrTime(s); err == nil {
			if !d.HasDate() && !d.HasTime() || (d.UTC || d.HasOffset) && !d.HasTime() || d.UTC && d.HasOffset {
				t.Fatalf("%q read as %+v", s, d)
			}
			if d.Month > 12 || d.Day > 31 || d.Hour > 23 || d.Minute > 59 || d.Second > 60 || d.Offset <= -1440 || d.Offset >= 1440 {
				t.Fatalf("%q read as %+v", s, d)
			}
			if again, err := ParseDateAndOrTime(d.String()); err != nil || again != d {
				t.Fatalf("%q written as %q", s, d.String())
			}
		}
		if d, err := ParseTimestamp(s); err == nil {
			if again, err := ParseTimestamp(d.String()); err != nil || again != d {
				t.Fatalf("timestamp %q written as %q", s, d.String())
			}
		}
		_, _ = ParseInteger(s)
	})
}

// FuzzText: a text without control characters but line breaks and tabs is escaped and read back the same,
// and an escaped text holds no line end. A structured value written by JoinStructured is read back the same.
func FuzzText(f *testing.F) {
	f.Add("a, b; c\\ d\nnext")
	f.Add("\\n\\,\\;\\")
	f.Add("ö\r\nü\r")
	f.Add(";;1 Example Street;;;;")
	f.Fuzz(func(t *testing.T, s string) {
		e := EscapeText(s)
		for i := 0; i < len(e); i++ {
			if isCtl(e[i]) {
				t.Fatalf("%q escaped as %q", s, e)
			}
		}
		var clean []byte
		for _, b := range []byte(strings.ReplaceAll(s, "\r\n", "\n")) {
			switch {
			case b == '\r':
				clean = append(clean, '\n')
			case b == '\n' || !isCtl(b):
				clean = append(clean, b)
			}
		}
		if got := UnescapeText(e); got != string(clean) {
			t.Fatalf("%q came back as %q", s, got)
		}
		if list, err := SplitList(e); err == nil && (len(list) != 1 || list[0] != string(clean)) {
			t.Fatalf("%q escaped split as %q", s, list)
		}
		comps, err := SplitStructured(s)
		if err != nil {
			return
		}
		for _, c := range comps {
			for _, v := range c {
				if strings.ContainsAny(v, "\r") {
					return // a CR is written as a line break, so it does not come back as itself
				}
				for i := 0; i < len(v); i++ {
					if isCtl(v[i]) && v[i] != '\n' {
						return
					}
				}
			}
		}
		again, err := SplitStructured(JoinStructured(comps))
		if err != nil || !reflect.DeepEqual(again, comps) {
			t.Fatalf("%q split as %q, joined as %q", s, comps, JoinStructured(comps))
		}
	})
}
