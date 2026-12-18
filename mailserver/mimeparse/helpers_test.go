package mimeparse

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// crlf turns the LF line ends of a test text into CRLF, as the spool stores messages.
func crlf(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// loadMessage reads testdata/messages/<name> with CRLF line ends.
func loadMessage(t testing.TB, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "messages", name))
	if err != nil {
		t.Fatal(err)
	}
	return []byte(crlf(string(raw)))
}

// parseBytes parses data and checks the invariants of every description.
func writeFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func parseBytes(t testing.TB, data []byte, lim Limits) (*Message, error) {
	t.Helper()
	m, err := Parse(bytes.NewReader(data), int64(len(data)), lim)
	if err == nil {
		checkMessage(t, m, int64(len(data)), lim)
	}
	checkStructure(t, data, lim, m, err)
	return m, err
}

// checkStructure: ParseStructure says what Parse said, without the defects found in bodies.
func checkStructure(t testing.TB, data []byte, lim Limits, m *Message, err error) {
	t.Helper()
	got, gotErr := ParseStructure(bytes.NewReader(data), int64(len(data)), lim)
	if !reflect.DeepEqual(gotErr, err) {
		t.Fatalf("ParseStructure: %v, Parse: %v", gotErr, err)
	}
	if err != nil {
		return
	}
	want := *m
	want.Defects = []Defect{}
	for _, d := range m.Defects {
		switch d.Name {
		case DefectBadBase64, DefectBadBase64Padding, DefectBadQuotedPrintable, DefectEightBitInSevenBit, DefectBadCharsetBytes:
		default:
			want.Defects = append(want.Defects, d)
		}
	}
	if !reflect.DeepEqual(got, &want) {
		t.Fatalf("ParseStructure gave %+v\nwant %+v", got, &want)
	}
}

func mustParse(t testing.TB, s string) *Message {
	t.Helper()
	m, err := parseBytes(t, []byte(s), DefaultLimits())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}

func mustRefuse(t testing.TB, data []byte, lim Limits, name string) *Refusal {
	t.Helper()
	_, err := parseBytes(t, data, lim)
	r, ok := err.(*Refusal)
	if !ok || r.Name != name {
		t.Fatalf("want refusal %s, got %v", name, err)
	}
	return r
}

func defectNames(m *Message) []string {
	var names []string
	for _, d := range m.Defects {
		names = append(names, d.Name)
	}
	return names
}

func findDefect(m *Message, name string, part int) *Defect {
	for i := range m.Defects {
		if m.Defects[i].Name == name && m.Defects[i].Part == part {
			return &m.Defects[i]
		}
	}
	return nil
}

func wantDefect(t testing.TB, m *Message, name string, part int) *Defect {
	t.Helper()
	d := findDefect(m, name, part)
	if d == nil {
		t.Fatalf("want defect %s in part %d, have %v", name, part, defectNames(m))
	}
	return d
}

func wantNoDefects(t testing.TB, m *Message) {
	t.Helper()
	if len(m.Defects) != 0 {
		t.Fatalf("want no defects, have %+v", m.Defects)
	}
}

func body(data []byte, p Part) string { return string(data[p.Body.Start:p.Body.End]) }

func header(data []byte, p Part) string { return string(data[p.Header.Start:p.Header.End]) }

func contentType(p Part) string { return p.ContentType.Type + "/" + p.ContentType.Subtype }

// checkMessage holds for every description: ranges inside the file and inside their parents, a consistent
// tree, the limits kept, and defects listed once per name and part.
func checkMessage(t testing.TB, m *Message, size int64, lim Limits) {
	t.Helper()
	if m.Size != size || len(m.Parts) == 0 || len(m.Parts) > lim.MaxParts+1 {
		t.Fatalf("size %d (file %d), %d parts", m.Size, size, len(m.Parts))
	}
	inFile := func(r Range) bool { return 0 <= r.Start && r.Start <= r.End && r.End <= size }
	for i, p := range m.Parts {
		if p.Index != i || !inFile(p.Header) || !inFile(p.Body) || p.Header.End > p.Body.Start || p.Depth > lim.MaxDepth {
			t.Fatalf("part %d: %+v", i, p)
		}
		if i == 0 {
			if p.Parent != -1 || p.Depth != 0 || p.Header.Start != 0 {
				t.Fatalf("top part: %+v", p)
			}
		} else {
			parent := m.Parts[p.Parent]
			if p.Parent >= i || p.Depth != parent.Depth+1 || p.Header.Start < parent.Body.Start || p.Body.End > parent.Body.End {
				t.Fatalf("part %d outside its parent %d: %+v in %+v", i, p.Parent, p, parent)
			}
		}
		last := p.Body.Start
		for _, c := range p.Children {
			child := m.Parts[c]
			if child.Parent != i || child.Header.Start < last {
				t.Fatalf("child %d of %d out of order", c, i)
			}
			last = child.Body.End
		}
		if (p.Kind == KindMultipart) != (p.Preamble != nil) || len(p.Children) > 0 && p.Kind == KindLeaf || p.Kind == KindMessage && len(p.Children) != 1 {
			t.Fatalf("part %d: kind %s with preamble %v and %d children", i, p.Kind, p.Preamble, len(p.Children))
		}
		if p.Kind == KindMessage {
			// the attached message spans the message part's body exactly
			if inner := m.Parts[p.Children[0]]; inner.Header.Start != p.Body.Start || inner.Body.End != p.Body.End || inner.Index != i+1 {
				t.Fatalf("part %d: attached message %+v in %+v", i, inner, p.Body)
			}
		}
		if p.Lines < 0 || p.Lines > p.Body.End-p.Body.Start+1 {
			t.Fatalf("part %d: %d lines in %+v", i, p.Lines, p.Body)
		}
		for _, r := range []*Range{p.Preamble, p.Epilogue} {
			if r != nil && (!inFile(*r) || r.Start < p.Body.Start || r.End > p.Body.End) {
				t.Fatalf("part %d: preamble or epilogue %+v outside %+v", i, *r, p.Body)
			}
		}
		if len(p.ContentType.Params) > maxParams {
			t.Fatalf("part %d keeps %d parameters", i, len(p.ContentType.Params))
		}
		for _, prm := range p.ContentType.Params {
			if len(prm.Value) > maxParamValue {
				t.Fatalf("part %d keeps a parameter of %d bytes", i, len(prm.Value))
			}
		}
	}
	prev := int64(0)
	for _, f := range m.Fields {
		if f.Range.Start < prev || f.Range.End > m.Parts[0].Header.End || f.Range.Start >= f.Range.End {
			t.Fatalf("field %q at %+v (header %+v)", f.Name, f.Range, m.Parts[0].Header)
		}
		prev = f.Range.End
	}
	seen := map[defectKey]bool{}
	for _, d := range m.Defects {
		k := defectKey{d.Name, d.Part}
		if seen[k] || d.Count < 1 || d.Offset < 0 || d.Offset > size || d.Part < 0 || d.Part >= len(m.Parts) {
			t.Fatalf("defect %+v", d)
		}
		seen[k] = true
	}
}

// sameDescription parses twice and compares: the parse holds no state between calls.
func sameDescription(t testing.TB, data []byte, lim Limits) {
	t.Helper()
	a, errA := Parse(bytes.NewReader(data), int64(len(data)), lim)
	b, errB := Parse(bytes.NewReader(data), int64(len(data)), lim)
	if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(errA, errB) {
		t.Fatalf("two parses differ")
	}
}
