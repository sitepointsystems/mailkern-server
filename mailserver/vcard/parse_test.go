package vcard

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

func TestParseSample4(t *testing.T) {
	c := mustParse(t, sample4())
	if len(c.Props) != 18 || c.Version() != "4.0" {
		t.Fatalf("%d properties, version %q", len(c.Props), c.Version())
	}
	n := c.Prop("N")
	if n == nil || n.Value != "Person;Example;Middle,Second;Dr.;Jr." {
		t.Fatalf("N %+v", n)
	}
	tel := c.Prop("TEL")
	if got := tel.ParamValues("TYPE"); !reflect.DeepEqual(got, []string{"voice,cell"}) {
		t.Errorf("a quoted TYPE: %q", got)
	}
	if v, _ := tel.Param("VALUE"); v != "uri" || tel.Value != "tel:+1-555-555-5555" {
		t.Errorf("TEL %+v", tel)
	}
	adr := c.Prop("ADR")
	if l, _ := adr.Param("LABEL"); l != `1 Example Street\nExample City` {
		t.Errorf("LABEL %q", l)
	}
	x := c.Prop("X-NOTE")
	if s, _ := x.Param("X-SAY"); s != `Say "hi"` {
		t.Errorf("RFC 6868 quote: %q", s)
	}
	if s, _ := x.Param("X-BREAK"); s != "line\nbreak" {
		t.Errorf("RFC 6868 line break: %q", s)
	}
	if got := UnescapeText(c.Prop("NOTE").Value); got != "Line one\nLine two, with a comma" {
		t.Errorf("NOTE %q", got)
	}
	if err := Validate(c); err != nil {
		t.Fatal(err)
	}
}

func TestParseSample3(t *testing.T) {
	c := mustParse(t, sample3())
	email := c.Prop("EMAIL")
	if email.Group != "item1" {
		t.Errorf("group %q", email.Group)
	}
	// TYPE given three times is one parameter with three values.
	if len(email.Params) != 1 || !reflect.DeepEqual(email.ParamValues("TYPE"), []string{"INTERNET", "HOME", "pref"}) {
		t.Errorf("params %+v", email.Params)
	}
	if label := c.Prop("X-ABLABEL"); label == nil || label.Group != "item1" {
		t.Errorf("label %+v", label)
	}
	if err := Validate(c); err != nil {
		t.Fatal(err)
	}
}

func TestParseAll(t *testing.T) {
	stream := "\xef\xbb\xbf" + sample4() + "\r\n" + sample3LF + "\n\n"
	cards, err := ParseAll([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 2 || cards[0].Version() != "4.0" || cards[1].Version() != "3.0" {
		t.Fatalf("%d cards", len(cards))
	}
	var e *Error
	if _, err := Parse([]byte(stream)); !errors.As(err, &e) || e.Reason != "more than one vCard" {
		t.Fatalf("Parse of two: %v", err)
	}
	out, err := EncodeAll(cards)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseAll(out)
	if err != nil || !reflect.DeepEqual(again, cards) {
		t.Fatalf("not the same after writing: %v", err)
	}
}

func TestParseLineForms(t *testing.T) {
	c := mustParse(t, wrap("version:4.0\r\nfn:x\r\nGrp-1.x-Thing;x-p=\"a:b;c\",d;Y=:v:w;z\r\nNOTE:\r\n"))
	p := c.Props[2]
	want := Property{Group: "Grp-1", Name: "X-THING", Params: []Param{{Name: "X-P", Values: []string{"a:b;c", "d"}}, {Name: "Y", Values: []string{""}}}, Value: "v:w;z"}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("%+v", p)
	}
	if c.Props[3].Value != "" {
		t.Error("an empty value")
	}
	// Upper and lower case BEGIN and END, LF line ends.
	mustParse(t, "begin:vcard\nVERSION:4.0\nFN:x\nend:VCard\n")
	// No final line end.
	mustParse(t, "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:x\r\nEND:VCARD")
}

func TestUnfold(t *testing.T) {
	// A fold may split a word or a UTF-8 sequence; a tab folds as well as a space.
	c := mustParse(t, wrap("VERSION:4.0\r\nFN:Gr\xc3\r\n \xb6\xc3\x9fe\r\nNOTE:a\r\n\tb\r\n c\r\nTE\r\n L:1\r\n"))
	if c.Prop("FN").Value != "Größe" || c.Prop("NOTE").Value != "abc" || c.Prop("TEL").Value != "1" {
		t.Fatalf("%+v", c.Props)
	}
}

func TestParseRefusals(t *testing.T) {
	long := strings.Repeat("a", MaxLineBytes)
	var manyParams, manyValues strings.Builder
	manyParams.WriteString("X")
	for i := 0; i <= MaxParams; i++ {
		fmt.Fprintf(&manyParams, ";P%d=1", i)
	}
	manyParams.WriteString(":v\r\n")
	manyValues.WriteString("X")
	for i := 0; i <= MaxParamValues; i++ {
		manyValues.WriteString(";TYPE=a") // given again and again, still one parameter
	}
	manyValues.WriteString(":v\r\n")
	cases := []struct {
		name, in, reason string
		line             int
	}{
		{"empty", "", "empty", 0},
		{"blank", " \r\n\r\n", "empty", 0},
		{"not a vcard", "BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n", "other than VCARD", 1},
		{"a property outside", "FN:x\r\n" + minimal(""), "outside a vCard", 1},
		{"a property between", minimal("") + "FN:x\r\n" + minimal(""), "outside a vCard", 5},
		{"not closed", "BEGIN:VCARD\r\nVERSION:4.0\r\n", "not closed", 0},
		{"END alone", "END:VCARD\r\n", "without BEGIN", 1},
		{"nested", wrap("BEGIN:VCARD\r\nEND:VCARD\r\n"), "inside a vCard", 2},
		{"BEGIN with a group", "a.BEGIN:VCARD\r\nEND:VCARD\r\n", "group or parameters", 1},
		{"END with a parameter", "BEGIN:VCARD\r\nEND;X=1:VCARD\r\n", "group or parameters", 2},
		{"an empty line inside", wrap("VERSION:4.0\r\n\r\nFN:x\r\n"), "an empty line", 3},
		{"a fold first", " x\r\n" + minimal(""), "continues no content line", 1},
		{"a fold after a blank", minimal("") + "\r\n x\r\n", "continues no content line", 6},
		{"no name", wrap(":x\r\n"), "without a name", 2},
		{"no colon", wrap("FN\r\n"), "without ':'", 2},
		{"a bad character", wrap("F N:x\r\n"), "unexpected character", 2},
		{"a group alone", wrap("a.:x\r\n"), "group without a property name", 2},
		{"two groups", wrap("a.b.FN:x\r\n"), "unexpected character", 2},
		{"a parameter without a name", wrap("FN;=a:x\r\n"), "parameter without a name", 2},
		{"a parameter without =", wrap("TEL;CELL:1\r\n"), "without '='", 2},
		{"an open quote", wrap("FN;A=\"x:y\r\n"), "closing quote", 2},
		{"text after a quote", wrap("FN;A=\"x\"y:z\r\n"), "unexpected character", 2},
		{"a control character", wrap("FN:a\x00b\r\n"), "control character in a value", 2},
		{"a bare CR", wrap("FN:a\rBEGIN:VCARD\r\n"), "control character in a value", 2},
		{"DEL in a quoted parameter", wrap("FN;A=\"\x7f\":x\r\n"), "control character in a parameter", 2},
		{"not UTF-8", wrap("FN:\xff\r\n"), "not UTF-8", 2},
		{"a split sequence not restored", wrap("FN:\xc3\r\nNOTE:\xb6\r\n"), "not UTF-8", 2},
		{"a long name", wrap(strings.Repeat("X", MaxNameBytes+1) + ":1\r\n"), "name longer", 2},
		{"a long group", wrap(strings.Repeat("g", MaxNameBytes+1) + ".FN:1\r\n"), "name longer", 2},
		{"a long property after a group", wrap("g." + strings.Repeat("X", MaxNameBytes+1) + ":1\r\n"), "name longer", 2},
		{"a long parameter name", wrap("X;" + strings.Repeat("P", MaxNameBytes+1) + "=1:1\r\n"), "name longer", 2},
		{"a long line", wrap("X:" + long + "\r\n"), "content line longer", 2},
		{"a long unfolded line", wrap("X:" + long[:MaxLineBytes/2] + "\r\n " + long[:MaxLineBytes/2] + "\r\n"), "content line longer", 2},
		{"too many parameters", wrap(manyParams.String()), "more than 32 parameters", 2},
		{"too many parameter values", wrap(manyValues.String()), "more than 32 values", 2},
		{"too many in one list", wrap("X;A=" + strings.Repeat(",", MaxParamValues) + ":v\r\n"), "more than 32 values", 2},
		{"too many properties", wrap(strings.Repeat("X:1\r\n", MaxCardProperties+1)), "more than 5000 properties", MaxCardProperties + 2},
		{"too many cards", strings.Repeat("BEGIN:VCARD\r\nEND:VCARD\r\n", MaxCards+1), "more than 10000 vCards", 2*MaxCards + 1},
		{"too large a card", wrap(strings.Repeat("X:"+strings.Repeat("a", 1000)+"\r\n", MaxCardBytes/1000)), "vCard larger than", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseAll([]byte(c.in))
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("got %v", err)
			}
			if !strings.Contains(e.Reason, c.reason) {
				t.Errorf("reason %q, want %q", e.Reason, c.reason)
			}
			if e.Line != c.line {
				t.Errorf("line %d, want %d", e.Line, c.line)
			}
		})
	}
}

func TestParseAtTheLimits(t *testing.T) {
	// Exactly at each limit is still read.
	in := minimal("X:" + strings.Repeat("a", MaxLineBytes-2) + "\r\n" + strings.Repeat("Y:1\r\n", MaxCardProperties-3))
	if _, err := Parse([]byte(in)); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAll([]byte(strings.Repeat(minimal(""), MaxCards))); err != nil {
		t.Fatal(err)
	}
	// A card of exactly MaxCardBytes, line ends included, and one a byte larger.
	lines := strings.Repeat("X:"+strings.Repeat("a", 1000)+"\r\n", 2000)
	pad := MaxCardBytes - len(wrap(lines))
	ok := wrap(lines + "Y:" + strings.Repeat("b", pad-4) + "\r\n")
	if len(ok) != MaxCardBytes {
		t.Fatalf("%d bytes", len(ok))
	}
	if _, err := Parse([]byte(ok)); err != nil {
		t.Fatalf("a card of exactly %d bytes: %v", MaxCardBytes, err)
	}
	if _, err := Parse([]byte(strings.Replace(ok, "Y:", "Y:b", 1))); err == nil {
		t.Fatal("a card one byte over the limit read")
	}
}

func TestParseReader(t *testing.T) {
	if cards, err := ParseReader(strings.NewReader(sample4())); err != nil || len(cards) != 1 {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("X"), MaxBytes+10)
	var e *Error
	if _, err := ParseReader(bytes.NewReader(big)); !errors.As(err, &e) || !strings.Contains(e.Reason, "larger than") {
		t.Fatalf("got %v", err)
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	for _, in := range []string{sample4(), sample3()} {
		c := mustParse(t, in)
		out, err := c.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(out, []byte("BEGIN:VCARD\r\n")) || !bytes.HasSuffix(out, []byte("END:VCARD\r\n")) {
			t.Fatal("no CRLF BEGIN and END")
		}
		for i, l := range bytes.Split(bytes.TrimSuffix(out, []byte("\r\n")), []byte("\r\n")) {
			if len(l) > maxOctets {
				t.Errorf("line %d has %d octets", i+1, len(l))
			}
			if bytes.IndexByte(l, '\n') >= 0 || bytes.IndexByte(l, '\r') >= 0 {
				t.Errorf("line %d has a bare line end", i+1)
			}
		}
		if got := mustParse(t, string(out)); !reflect.DeepEqual(got, c) {
			t.Fatal("not the same after writing")
		}
	}
	out, _ := mustParse(t, sample4()).Encode()
	// A parameter with ',' or ':' is quoted, one with a line break and a quote encoded.
	for _, want := range []string{`TYPE="voice,cell"`, `X-SAY=Say ^'hi^'`, "X-BREAK=line^nbreak"} {
		if !bytes.Contains(bytes.ReplaceAll(out, []byte("\r\n "), nil), []byte(want)) {
			t.Errorf("no %s in:\n%s", want, out)
		}
	}
	out, _ = mustParse(t, sample3()).Encode()
	if !bytes.Contains(out, []byte("item1.EMAIL;TYPE=INTERNET,HOME,pref:")) {
		t.Errorf("group and merged TYPE:\n%s", out)
	}
}

func TestFold(t *testing.T) {
	for _, value := range []string{
		strings.Repeat("a", 500),
		strings.Repeat("ö", 300),
		strings.Repeat("😀", 100) + "x",
		strings.Repeat("a", 73) + "€" + strings.Repeat("b", 100),
	} {
		c := &Card{Props: []Property{{Name: "NOTE", Value: value}}}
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
	for name, c := range map[string]*Card{
		"LF in a value":           {Props: []Property{{Name: "NOTE", Value: "a\nb"}}},
		"CR in a value":           {Props: []Property{{Name: "NOTE", Value: "a\rEND:VCARD"}}},
		"NUL in a parameter":      {Props: []Property{{Name: "X", Params: []Param{{Name: "A", Values: []string{"\x00"}}}}}},
		"CR in a parameter":       {Props: []Property{{Name: "X", Params: []Param{{Name: "A", Values: []string{"a\r"}}}}}},
		"bad property name":       {Props: []Property{{Name: "X:Y", Value: "1"}}},
		"bad group":               {Props: []Property{{Group: "a.b", Name: "X", Value: "1"}}},
		"END as a property":       {Props: []Property{{Name: "end", Value: "VCARD"}}},
		"bad parameter name":      {Props: []Property{{Name: "X", Params: []Param{{Name: "A=B", Values: []string{"1"}}}}}},
		"parameter without value": {Props: []Property{{Name: "X", Params: []Param{{Name: "A"}}}}},
		"value not UTF-8":         {Props: []Property{{Name: "X", Value: "\xff"}}},
		"parameter not UTF-8":     {Props: []Property{{Name: "X", Params: []Param{{Name: "A", Values: []string{"\xff"}}}}}},
	} {
		if _, err := c.Encode(); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	if _, err := (*Card)(nil).Encode(); err == nil {
		t.Error("nil: written")
	}
	if _, err := EncodeAll([]*Card{{}, nil}); err == nil {
		t.Error("nil in a stream: written")
	}
}

func TestErrorTexts(t *testing.T) {
	if got := (&Error{Line: 3, Reason: "x"}).Error(); got != "vcard: refused at line 3: x" {
		t.Error(got)
	}
	if got := (&Error{Reason: "x"}).Error(); got != "vcard: refused: x" {
		t.Error(got)
	}
	if got := (&Problem{Path: "VCARD/N", Reason: "x"}).Error(); got != "vcard: invalid: VCARD/N: x" {
		t.Error(got)
	}
	// A refusal never quotes the card.
	_, err := Parse([]byte(wrap("SECRET-NAME;SECRET=VALUE\r\n")))
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("got %v", err)
	}
	err = Validate(mustParse(t, minimal("UID:\r\nNOTE:SECRET\r\n")))
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("got %v", err)
	}
}

// TestParseMemory bounds what the worst streams of each shape cost to read: at most a small multiple of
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
	perCard := MaxCardProperties
	shapes := map[string]string{
		"short properties":   strings.Repeat(wrap(strings.Repeat("X:\r\n", perCard)), MaxProperties/perCard),
		"grouped properties": strings.Repeat(wrap(strings.Repeat("g.X:\r\n", perCard)), MaxProperties/perCard),
		"empty cards":        strings.Repeat("BEGIN:VCARD\r\nEND:VCARD\r\n", MaxCards),
		"empty param values": strings.Repeat(wrap(strings.Repeat(params.String(), 64)), MaxParamValuesTotal/(64*MaxParams*MaxParamValues)),
		"repeated params":    wrap(strings.Repeat("X"+strings.Repeat(";TYPE=", MaxParamValues)+":\r\n", 5000)),
		"long lines":         strings.Repeat(wrap("X:"+strings.Repeat("a", MaxLineBytes-2)+"\r\n"), MaxBytes/MaxLineBytes-1),
		"carets":             strings.Repeat(wrap(strings.Repeat("X;A="+strings.Repeat("^n", 1000)+":\r\n", 1000)), 4),
	}
	for name, in := range shapes {
		data := []byte(in)
		if len(data) > MaxBytes {
			t.Fatalf("%s: %d bytes, over the limit", name, len(data))
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		cards, err := ParseAll(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, c := range cards {
			_ = Validate(c)
		}
		runtime.ReadMemStats(&after)
		if used := after.TotalAlloc - before.TotalAlloc; used > 16*MaxBytes {
			t.Errorf("%s: %d bytes allocated", name, used)
		}
	}
}
