package ical

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseSample(t *testing.T) {
	cal := mustParse(t, sample())
	if cal.Name != "VCALENDAR" || len(cal.Children) != 3 {
		t.Fatalf("%s with %d components", cal.Name, len(cal.Children))
	}
	tz := cal.ChildrenNamed("VTIMEZONE")
	if len(tz) != 1 || len(tz[0].Children) != 2 || tz[0].Children[0].Name != "DAYLIGHT" {
		t.Fatalf("time zone: %+v", tz)
	}
	ev := cal.ChildrenNamed("VEVENT")[0]
	if got := UnescapeText(ev.Prop("SUMMARY").Value); got != "Weekly planning, team A" {
		t.Errorf("SUMMARY %q", got)
	}
	if got := UnescapeText(ev.Prop("DESCRIPTION").Value); got != "Agenda:\n1. Status\n2. Größe der Räume" {
		t.Errorf("DESCRIPTION %q", got)
	}
	if got := UnescapeText(ev.Prop("LOCATION").Value); got != "Room 1; second floor" {
		t.Errorf("LOCATION %q", got)
	}
	org := ev.Prop("ORGANIZER")
	if cn, _ := org.Param("CN"); cn != "Organiser, Example" || org.Value != "mailto:organiser@example.com" {
		t.Errorf("ORGANIZER %+v", org)
	}
	att := ev.PropsNamed("ATTENDEE")
	if len(att) != 2 {
		t.Fatalf("%d attendees", len(att))
	}
	if cn, _ := att[1].Param("CN"); cn != `Say "hi"` {
		t.Errorf("RFC 6868 quote: %q", cn)
	}
	if n, _ := att[1].Param("X-NOTE"); n != "line\nbreak" {
		t.Errorf("RFC 6868 line break: %q", n)
	}
	if want := []string{"mailto:a@example.com", "mailto:b@example.com"}; !reflect.DeepEqual(att[1].Params[2].Values, want) {
		t.Errorf("DELEGATED-FROM %q", att[1].Params[2].Values)
	}
	if got := SplitText(ev.Prop("CATEGORIES").Value); !reflect.DeepEqual(got, []string{"Work", "Planning"}) {
		t.Errorf("CATEGORIES %q", got)
	}
	if len(ev.Children) != 1 || ev.Children[0].Name != "VALARM" {
		t.Errorf("alarm: %+v", ev.Children)
	}
	if err := Validate(cal); err != nil {
		t.Fatal(err)
	}
}

func TestParseLineForms(t *testing.T) {
	want := mustParse(t, sample())
	// LF only, as exports often are, a byte order mark, and empty lines after the end.
	for name, in := range map[string]string{
		"lf":                sampleLF,
		"bom":               "\ufeff" + sample(),
		"trailing":          sample() + "\r\n\r\n",
		"no final line end": strings.TrimSuffix(sample(), "\r\n"),
	} {
		if got := mustParse(t, in); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: differs", name)
		}
	}
	// Names are case-insensitive; values keep their case.
	lower := mustParse(t, "begin:vcalendar\r\nversion;value=text:2.0\r\nx-Foo:MiXed\r\nend:VCALENDAR\r\n")
	if lower.Name != "VCALENDAR" || lower.Props[0].Name != "VERSION" || lower.Props[0].Params[0].Name != "VALUE" ||
		lower.Props[1].Name != "X-FOO" || lower.Props[1].Value != "MiXed" {
		t.Errorf("%+v", lower)
	}
}

func TestUnfold(t *testing.T) {
	// A fold may fall inside a UTF-8 sequence (RFC 5545 section 3.1); unfolding restores it. HTAB folds too.
	folded := mustReplace(t, sample(), "2. Größe", "2. Gr\xc3\r\n \xb6\xc3\x9fe")
	folded = mustReplace(t, folded, "SUMMARY:Weekly planning", "SUMMARY:Weekly\r\n\t planning")
	if got := mustParse(t, folded); !reflect.DeepEqual(got, mustParse(t, sample())) {
		t.Fatal("unfolded differently")
	}
}

func TestParseRefusals(t *testing.T) {
	deep := "BEGIN:VCALENDAR\r\n" + strings.Repeat("BEGIN:X-A\r\n", MaxDepth) + strings.Repeat("END:X-A\r\n", MaxDepth) + "END:VCALENDAR\r\n"
	var manyParams strings.Builder
	manyParams.WriteString("X")
	for i := 0; i <= MaxParams; i++ {
		fmt.Fprintf(&manyParams, ";P%d=1", i)
	}
	manyParams.WriteString(":v\r\n")
	var manyProps strings.Builder
	for i := 0; i <= MaxProperties/MaxComponentProperties; i++ {
		manyProps.WriteString("BEGIN:X-C\r\n" + strings.Repeat("X:1\r\n", MaxComponentProperties) + "END:X-C\r\n")
	}
	var fullLine strings.Builder
	fullLine.WriteString("X")
	for j := 0; j < MaxParams; j++ {
		fmt.Fprintf(&fullLine, ";P%d=%sa", j, strings.Repeat("a,", MaxParamValues-1))
	}
	fullLine.WriteString(":v\r\n")
	allValues := strings.Repeat(fullLine.String(), MaxParamValuesTotal/(MaxParams*MaxParamValues)+1)

	cases := []struct {
		name, in, reason string
		line             int
	}{
		{"empty", "", "empty", 0},
		{"blank", "\r\n\r\n", "empty", 0},
		{"not a calendar", "BEGIN:VEVENT\r\nEND:VEVENT\r\n", "does not begin with BEGIN:VCALENDAR", 1},
		{"property first", "VERSION:2.0\r\n", "does not begin with BEGIN:VCALENDAR", 1},
		{"END first", "END:VCALENDAR\r\n", "does not begin with BEGIN:VCALENDAR", 1},
		{"nested calendar", wrap("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n"), "VCALENDAR inside a component", 2},
		{"END mismatch", wrap("BEGIN:VEVENT\r\nEND:VTODO\r\n"), "END does not match", 3},
		{"not closed", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\n", "not closed", 0},
		{"content after the end", wrap("") + "X:1\r\n", "content after END:VCALENDAR", 3},
		{"second calendar", wrap("") + wrap(""), "content after END:VCALENDAR", 3},
		{"empty line", "BEGIN:VCALENDAR\r\n\r\nEND:VCALENDAR\r\n", "an empty line", 2},
		{"fold first", " X\r\n" + wrap(""), "continues no content line", 1},
		{"fold after empty line", wrap("") + "\r\n X\r\n", "continues no content line", 4},
		{"no colon", wrap("VERSION\r\n"), "without ':'", 2},
		{"space in name", wrap("VER SION:2.0\r\n"), "unexpected character", 2},
		{"no name", wrap(":x\r\n"), "without a name", 2},
		{"parameter without name", wrap("X;=a:b\r\n"), "parameter without a name", 2},
		{"parameter without =", wrap("X;A:b\r\n"), "without '='", 2},
		{"unclosed quote", wrap("X;A=\"b:c\r\n"), "closing quote", 2},
		{"text after a quote", wrap("X;A=\"b\"c:d\r\n"), "unexpected character", 2},
		{"quote inside a value", wrap("X;A=b\"c\":d\r\n"), "unexpected character", 2},
		{"NUL in a value", wrap("X:a\x00b\r\n"), "control character in a value", 2},
		{"bare CR in a value", wrap("X:a\rb\r\n"), "control character in a value", 2},
		{"DEL in a value", wrap("X:a\x7fb\r\n"), "control character in a value", 2},
		{"control in a quoted parameter", wrap("X;A=\"a\x01\":b\r\n"), "control character in a parameter value", 2},
		{"control in a parameter", wrap("X;A=a\x01:b\r\n"), "unexpected character", 2},
		{"not UTF-8", wrap("X:\xff\r\n"), "not UTF-8", 2},
		{"broken fold of UTF-8", wrap("X:\xc3\r\n a\r\n"), "not UTF-8", 2},
		{"parameter twice", wrap("X;A=1;a=2:b\r\n"), "given twice", 2},
		{"BEGIN with parameters", "BEGIN;X=1:VCALENDAR\r\nEND:VCALENDAR\r\n", "with parameters", 1},
		{"bad component name", wrap("BEGIN:V EVENT\r\n"), "valid component name", 2},
		{"empty component name", wrap("BEGIN:\r\n"), "valid component name", 2},
		{"too large", wrap(strings.Repeat("X:"+strings.Repeat("a", 1000)+"\r\n", MaxBytes/1000)), "larger than", 0},
		{"line too long", wrap("X:" + strings.Repeat("a", MaxLineBytes) + "\r\n"), "longer than", 2},
		{"folded line too long", wrap("X:a\r\n" + strings.Repeat(" "+strings.Repeat("a", 1000)+"\r\n", MaxLineBytes/1000+1)), "longer than", 2},
		{"name too long", wrap(strings.Repeat("X", MaxNameBytes+1) + ":a\r\n"), "name longer than", 2},
		{"parameter name too long", wrap("X;" + strings.Repeat("P", MaxNameBytes+1) + "=1:a\r\n"), "name longer than", 2},
		{"too deep", deep, "nested deeper than", MaxDepth + 1},
		{"too many components", wrap(strings.Repeat("BEGIN:X-C\r\nEND:X-C\r\n", MaxComponents)), "components", 2 * MaxComponents},
		{"too many properties in a component", wrap(strings.Repeat("X:1\r\n", MaxComponentProperties+1)), "a component with more than", MaxComponentProperties + 2},
		{"too many properties", wrap(manyProps.String()), fmt.Sprintf("more than %d properties", MaxProperties), 0},
		{"too many parameters", wrap(manyParams.String()), "more than 32 parameters", 2},
		{"too many parameter values", wrap("X;A=" + strings.Repeat("a,", MaxParamValues) + "a:b\r\n"), "more than 32 values", 2},
		{"too many parameter values in all", wrap(allValues), "parameter values", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.in))
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("want a refusal, got %v", err)
			}
			if !strings.Contains(e.Reason, c.reason) {
				t.Errorf("reason %q, want %q", e.Reason, c.reason)
			}
			if c.line != 0 && e.Line != c.line {
				t.Errorf("line %d, want %d", e.Line, c.line)
			}
		})
	}
}

func TestParseAtTheLimits(t *testing.T) {
	// Exactly at each limit is still read.
	in := wrap(strings.Repeat("BEGIN:X-A\r\n", MaxDepth-1) + "X:" + strings.Repeat("a", MaxLineBytes-2) + "\r\n" +
		strings.Repeat("END:X-A\r\n", MaxDepth-1))
	if _, err := Parse([]byte(in)); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(wrap(strings.Repeat("X:1\r\n", MaxComponentProperties)))); err != nil {
		t.Fatal(err)
	}
}

func TestParseReader(t *testing.T) {
	if _, err := ParseReader(strings.NewReader(sample())); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("X"), MaxBytes+10)
	var e *Error
	if _, err := ParseReader(bytes.NewReader(big)); !errors.As(err, &e) || !strings.Contains(e.Reason, "larger than") {
		t.Fatalf("got %v", err)
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	cal := mustParse(t, sample())
	out, err := cal.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(out, []byte("END:VCALENDAR\r\n")) {
		t.Fatal("no CRLF end")
	}
	for i, l := range bytes.Split(bytes.TrimSuffix(out, []byte("\r\n")), []byte("\r\n")) {
		if len(l) > maxOctets {
			t.Errorf("line %d has %d octets", i+1, len(l))
		}
		if bytes.IndexByte(l, '\n') >= 0 || bytes.IndexByte(l, '\r') >= 0 {
			t.Errorf("line %d has a bare line end", i+1)
		}
	}
	if got := mustParse(t, string(out)); !reflect.DeepEqual(got, cal) {
		t.Fatal("not the same after writing")
	}
	// A parameter with ':' is quoted, one with a line break and a quote encoded.
	if !bytes.Contains(out, []byte(`CN="Organiser, Example"`)) || !bytes.Contains(out, []byte(`CN=Say ^'hi^'`)) || !bytes.Contains(out, []byte("X-NOTE=line^nbreak")) {
		t.Errorf("parameters:\n%s", out)
	}
}

func TestFold(t *testing.T) {
	for _, value := range []string{
		strings.Repeat("a", 500),
		strings.Repeat("ö", 300),
		strings.Repeat("😀", 100) + "x",
		strings.Repeat("a", 73) + "€" + strings.Repeat("b", 100),
	} {
		c := &Component{Name: "VCALENDAR", Props: []Property{{Name: "DESCRIPTION", Value: value}}}
		out, err := c.Encode()
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(strings.TrimSuffix(string(out), "\r\n"), "\r\n") {
			if len(l) > maxOctets {
				t.Errorf("%d octets", len(l))
			}
			if !utf8.ValidString(l) {
				t.Errorf("a split UTF-8 sequence: %q", l)
			}
		}
		if got := mustParse(t, string(out)); got.Props[0].Value != value {
			t.Error("unfolded differently")
		}
	}
}

func TestEncodeRefuses(t *testing.T) {
	for name, c := range map[string]*Component{
		"LF in a value":           {Name: "VCALENDAR", Props: []Property{{Name: "SUMMARY", Value: "a\nb"}}},
		"CR in a value":           {Name: "VCALENDAR", Props: []Property{{Name: "SUMMARY", Value: "a\rBEGIN:VEVENT"}}},
		"NUL in a parameter":      {Name: "VCALENDAR", Props: []Property{{Name: "X", Params: []Param{{Name: "A", Values: []string{"\x00"}}}}}},
		"CR in a parameter":       {Name: "VCALENDAR", Props: []Property{{Name: "X", Params: []Param{{Name: "A", Values: []string{"a\r"}}}}}},
		"bad property name":       {Name: "VCALENDAR", Props: []Property{{Name: "X:Y", Value: "1"}}},
		"BEGIN as a property":     {Name: "VCALENDAR", Props: []Property{{Name: "begin", Value: "VEVENT"}}},
		"bad component name":      {Name: "VCAL\r\nENDAR"},
		"bad parameter name":      {Name: "VCALENDAR", Props: []Property{{Name: "X", Params: []Param{{Name: "A=B", Values: []string{"1"}}}}}},
		"parameter without value": {Name: "VCALENDAR", Props: []Property{{Name: "X", Params: []Param{{Name: "A"}}}}},
		"value not UTF-8":         {Name: "VCALENDAR", Props: []Property{{Name: "X", Value: "\xff"}}},
		"nil child":               {Name: "VCALENDAR", Children: []*Component{nil}},
	} {
		if _, err := c.Encode(); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	deep := &Component{Name: "VCALENDAR"}
	for c, i := deep, 0; i < MaxDepth; i++ {
		ch := &Component{Name: "X-A"}
		c.Children = []*Component{ch}
		c = ch
	}
	if _, err := deep.Encode(); err == nil {
		t.Error("too deep: written")
	}
}

func TestErrorTexts(t *testing.T) {
	if got := (&Error{Line: 3, Reason: "x"}).Error(); got != "ical: refused at line 3: x" {
		t.Error(got)
	}
	if got := (&Error{Reason: "x"}).Error(); got != "ical: refused: x" {
		t.Error(got)
	}
	// A refusal never quotes the object.
	_, err := Parse([]byte(wrap("SECRET-NAME;SECRET=VALUE\r\n")))
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("got %v", err)
	}
}

// TestParseMemory bounds what the worst objects of each shape cost to read: at most a small multiple of
// MaxBytes, whatever the shape.
func TestParseMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	var params strings.Builder
	params.WriteString("X")
	for j := 0; j < MaxParams; j++ {
		fmt.Fprintf(&params, ";P%d=%s", j, strings.Repeat(",", MaxParamValues-1))
	}
	params.WriteString(":\r\n")
	shapes := map[string]string{
		"short properties":   wrap(strings.Repeat("BEGIN:X-C\r\n"+strings.Repeat("X:\r\n", MaxComponentProperties)+"END:X-C\r\n", MaxProperties/MaxComponentProperties)),
		"empty components":   wrap(strings.Repeat("BEGIN:X\r\nEND:X\r\n", MaxComponents-1)),
		"empty param values": wrap(strings.Repeat(params.String(), MaxParamValuesTotal/(MaxParams*MaxParamValues))),
		"long lines":         wrap(strings.Repeat("X:"+strings.Repeat("a", MaxLineBytes-2)+"\r\n", MaxBytes/MaxLineBytes-1)),
		"carets":             wrap(strings.Repeat("X;A="+strings.Repeat("^n", 1000)+":\r\n", MaxBytes/2010)),
	}
	for name, in := range shapes {
		data := []byte(in)
		if len(data) > MaxBytes {
			t.Fatalf("%s: %d bytes, over the limit", name, len(data))
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		if _, err := Parse(data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		runtime.ReadMemStats(&after)
		if used := after.TotalAlloc - before.TotalAlloc; used > 16*MaxBytes {
			t.Errorf("%s: %d bytes allocated", name, used)
		}
	}
}
