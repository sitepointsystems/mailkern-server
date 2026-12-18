package vcard

import (
	"reflect"
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	if got := UnescapeText(`a\, b\; c\\ d\nnext\N\:x\`); got != "a, b; c\\ d\nnext\n:x\\" {
		t.Errorf("unescaped %q", got)
	}
	if got := EscapeText("a, b; c\\ d\r\nnext\rlast\nend\x00\t"); got != `a\, b\; c\\ d\nnext\nlast\nend`+"\t" {
		t.Errorf("escaped %q", got)
	}
	list, err := SplitList(`Ex,Exa\,mple,,\`)
	if err != nil || !reflect.DeepEqual(list, []string{"Ex", "Exa,mple", "", `\`}) {
		t.Errorf("list %q %v", list, err)
	}
	if _, err := SplitList(strings.Repeat(",", MaxListValues-1)); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	if _, err := SplitList(strings.Repeat(",", MaxListValues)); err == nil {
		t.Error("over the limit read")
	}
}

func TestStructured(t *testing.T) {
	got, err := SplitStructured(`Person;Example;Middle,Second;Dr.;Jr\.\; III`)
	want := [][]string{{"Person"}, {"Example"}, {"Middle", "Second"}, {"Dr."}, {"Jr.; III"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%q %v", got, err)
	}
	if JoinStructured(want) != `Person;Example;Middle,Second;Dr.;Jr.\; III` {
		t.Errorf("joined %q", JoinStructured(want))
	}
	got, _ = SplitStructured(";;1 Example Street;;;;")
	if len(got) != 7 || got[2][0] != "1 Example Street" || !reflect.DeepEqual(got[0], []string{""}) {
		t.Errorf("%q", got)
	}
	if _, err := SplitStructured(strings.Repeat(";", MaxListValues)); err == nil {
		t.Error("too many components read")
	}
	if _, err := SplitStructured(strings.Repeat(",", MaxListValues/2) + ";" + strings.Repeat(",", MaxListValues/2)); err == nil {
		t.Error("too many values in all read")
	}
}

func dt(y, mo, d, h, mi, s int) DateAndOrTime {
	return DateAndOrTime{Year: y, Month: mo, Day: d, Hour: h, Minute: mi, Second: s}
}

func TestDateAndOrTime(t *testing.T) {
	utc := func(d DateAndOrTime) DateAndOrTime { d.UTC = true; return d }
	off := func(d DateAndOrTime, m int) DateAndOrTime { d.HasOffset, d.Offset = true, m; return d }
	for in, want := range map[string]DateAndOrTime{
		"19850412":                  dt(1985, 4, 12, -1, -1, -1),
		"1985-04":                   dt(1985, 4, -1, -1, -1, -1),
		"1985":                      dt(1985, -1, -1, -1, -1, -1),
		"--0412":                    dt(-1, 4, 12, -1, -1, -1),
		"--04":                      dt(-1, 4, -1, -1, -1, -1),
		"---12":                     dt(-1, -1, 12, -1, -1, -1),
		"--0229":                    dt(-1, 2, 29, -1, -1, -1),
		"T102200":                   dt(-1, -1, -1, 10, 22, 0),
		"T1022":                     dt(-1, -1, -1, 10, 22, -1),
		"T10":                       dt(-1, -1, -1, 10, -1, -1),
		"T-2200":                    dt(-1, -1, -1, -1, 22, 0),
		"T-22":                      dt(-1, -1, -1, -1, 22, -1),
		"T--00":                     dt(-1, -1, -1, -1, -1, 0),
		"T102200Z":                  utc(dt(-1, -1, -1, 10, 22, 0)),
		"T102200-0800":              off(dt(-1, -1, -1, 10, 22, 0), -480),
		"T10+05":                    off(dt(-1, -1, -1, 10, -1, -1), 300),
		"19961022T140000":           dt(1996, 10, 22, 14, 0, 0),
		"--1022T1400":               dt(-1, 10, 22, 14, 0, -1),
		"---22T14":                  dt(-1, -1, 22, 14, -1, -1),
		"20161231T235960Z":          utc(dt(2016, 12, 31, 23, 59, 60)),
		"1996-04-15":                dt(1996, 4, 15, -1, -1, -1),
		"1953-10-15T23:10:00Z":      utc(dt(1953, 10, 15, 23, 10, 0)),
		"1987-09-27T08:30:00-06:00": off(dt(1987, 9, 27, 8, 30, 0), -360),
		"1604-03-15":                dt(1604, 3, 15, -1, -1, -1),
	} {
		got, err := ParseDateAndOrTime(in)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
			continue
		}
		again, err := ParseDateAndOrTime(got.String())
		if err != nil || again != got {
			t.Errorf("%q written as %q", in, got.String())
		}
	}
	for _, in := range []string{"", "T", "1985-04T10", "1985T10", "--04T10", "19850412T-22", "19850412T--00",
		"19851312", "19850231", "19850229", "--0230", "---32", "T24", "T2360", "T235961", "T1022Z00", "T10+2400",
		"T10+0560", "T10+5", "1985041", "198504121", "--041", "T1", "T10223", "T-2200Z1", "T---00", "1985-4-12",
		"1985-04-1", "T10:22:0", "T-10:22", "abcd", "19850412Z", "T10:22+05:3"} {
		if d, err := ParseDateAndOrTime(in); err == nil {
			t.Errorf("%q read as %+v", in, d)
		}
	}
}

func TestTimestamp(t *testing.T) {
	for _, in := range []string{"20261208T120000Z", "20261208T120000", "2026-12-08T12:00:00Z", "20261208T120000+0130"} {
		if _, err := ParseTimestamp(in); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
	for _, in := range []string{"20261208", "20261208T1200Z", "--1208T120000", "T120000Z", "2026-12T12"} {
		if _, err := ParseTimestamp(in); err == nil {
			t.Errorf("%q read", in)
		}
	}
}

func TestInteger(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "+7": 7, "-42": -42, "999999999999999999": 999999999999999999} {
		if got, err := ParseInteger(in); err != nil || got != want {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"", "+", "-", "1.5", "1e3", "9999999999999999999", " 1"} {
		if _, err := ParseInteger(in); err == nil {
			t.Errorf("%q read", in)
		}
	}
}
