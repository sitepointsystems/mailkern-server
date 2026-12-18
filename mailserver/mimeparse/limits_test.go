package mimeparse

import (
	"fmt"
	"strings"
	"testing"
)

// field is one header line of exactly n bytes, CRLF included.
func field(name string, n int) string {
	return name + ": " + strings.Repeat("a", n-len(name)-4) + "\r\n"
}

// headerOf builds a header section of exactly size bytes, blank line included, from fields of at most 60000
// bytes.
func headerOf(size int) string {
	var b strings.Builder
	left := size - 2
	for i := 0; left > 0; i++ {
		n := min(left, 60000)
		if left-n < 20 && left > 40000 { // keep the last field long enough to hold a name
			n = left - 20
		}
		b.WriteString(field(fmt.Sprintf("X-Fill-%d", i), n))
		left -= n
	}
	b.WriteString("\r\n")
	return b.String()
}

func TestHeaderSectionLimit(t *testing.T) {
	lim := DefaultLimits()
	exact := headerOf(lim.MaxHeaderBytes) + "body\r\n"
	if len(exact) != lim.MaxHeaderBytes+6 {
		t.Fatalf("test header is %d bytes", len(exact)-6)
	}
	m := mustParse(t, exact)
	if m.Parts[0].Body.Start != int64(lim.MaxHeaderBytes) {
		t.Fatalf("body starts at %d", m.Parts[0].Body.Start)
	}
	wantDefect(t, m, DefectHeaderTooLong, 0)

	over := headerOf(lim.MaxHeaderBytes+1) + "body\r\n"
	r := mustRefuse(t, []byte(over), lim, RefuseHeaderSectionTooLarge)
	if r.Part != 0 || r.Offset != int64(lim.MaxHeaderBytes-1) { // the blank line crosses the limit
		t.Fatalf("refusal %+v", r)
	}
	// no blank line at all: the field that crosses is refused
	r = mustRefuse(t, []byte(strings.TrimSuffix(headerOf(lim.MaxHeaderBytes+40000), "\r\n")), lim, RefuseHeaderSectionTooLarge)
	if r.Offset >= int64(lim.MaxHeaderBytes) {
		t.Fatalf("refused only at %d", r.Offset)
	}
}

func TestFieldCountLimit(t *testing.T) {
	lim := DefaultLimits()
	var b strings.Builder
	for i := 0; i < lim.MaxFields; i++ {
		fmt.Fprintf(&b, "X-Count-%d: %d\r\n", i, i)
	}
	m := mustParse(t, b.String()+"\r\nbody\r\n")
	if len(m.Fields) != lim.MaxFields {
		t.Fatalf("%d fields", len(m.Fields))
	}
	at := b.Len()
	b.WriteString("X-One-More: x\r\n\r\nbody\r\n")
	r := mustRefuse(t, []byte(b.String()), lim, RefuseTooManyHeaderFields)
	if r.Offset != int64(at) {
		t.Fatalf("refused at %d, want %d", r.Offset, at)
	}
}

// folded builds one field of exactly n bytes once unfolded, folded into lines of 900.
func folded(n int) string {
	var b strings.Builder
	b.WriteString("X-Long:")
	size := len("X-Long:")
	for size < n {
		chunk := min(900, n-size)
		b.WriteString(" " + strings.Repeat("b", chunk-1))
		size += chunk
		if size < n {
			b.WriteString("\r\n")
		}
	}
	b.WriteString("\r\n")
	return b.String()
}

func TestFieldLengthLimit(t *testing.T) {
	lim := DefaultLimits()
	m := mustParse(t, "Subject: x\r\n"+folded(lim.MaxFieldBytes)+"\r\nbody\r\n")
	if len(m.Fields) != 2 || findDefect(m, DefectHeaderTooLong, 0) != nil {
		t.Fatalf("fields %+v, defects %v", m.Fields, defectNames(m))
	}
	r := mustRefuse(t, []byte("Subject: x\r\n"+folded(lim.MaxFieldBytes+1)+"\r\nbody\r\n"), lim, RefuseHeaderFieldTooLong)
	if r.Offset != int64(len("Subject: x\r\n")) {
		t.Fatalf("refusal at %d: the field's start", r.Offset)
	}
	// one line, no folding
	mustRefuse(t, []byte(field("X-Line", lim.MaxFieldBytes+3)+"\r\n"), lim, RefuseHeaderFieldTooLong)
	mustParse(t, field("X-Line", lim.MaxFieldBytes+2)+"\r\n")
}

// nested builds multiparts inside each other so that the innermost part, of the given type, is at depth
// levels.
func nested(levels int, leaf string) string {
	var b strings.Builder
	b.WriteString("MIME-Version: 1.0\r\n")
	for d := 0; d < levels; d++ {
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=\"level-%d\"\r\n\r\n--level-%d\r\n", d, d)
	}
	b.WriteString("Content-Type: " + leaf + "\r\n\r\nthe innermost body\r\n")
	for d := levels - 1; d >= 0; d-- {
		fmt.Fprintf(&b, "--level-%d--\r\n", d)
	}
	return b.String()
}

func TestDepthLimit(t *testing.T) {
	lim := DefaultLimits()
	data := nested(lim.MaxDepth, "text/plain")
	m := mustParse(t, data)
	wantNoDefects(t, m)
	leaf := m.Parts[len(m.Parts)-1]
	if leaf.Depth != lim.MaxDepth || body([]byte(data), leaf) != "the innermost body" {
		t.Fatalf("innermost %+v", leaf)
	}
	for _, p := range m.Parts[:len(m.Parts)-1] {
		if !p.Terminated {
			t.Fatalf("part %d not terminated", p.Index)
		}
	}
	r := mustRefuse(t, []byte(nested(lim.MaxDepth+1, "text/plain")), lim, RefuseNestingTooDeep)
	if r.Part != lim.MaxDepth {
		t.Fatalf("refused in part %d", r.Part)
	}
	// an attached message is one level more: the message part, then the message inside it
	m = mustParse(t, nested(lim.MaxDepth-1, "message/rfc822"))
	msg, inner := m.Parts[len(m.Parts)-2], m.Parts[len(m.Parts)-1]
	if msg.Kind != KindMessage || msg.Depth != lim.MaxDepth-1 || inner.Depth != lim.MaxDepth || inner.Parent != msg.Index {
		t.Fatalf("attached message %+v in %+v", inner, msg)
	}
	mustRefuse(t, []byte(nested(lim.MaxDepth, "message/rfc822")), lim, RefuseNestingTooDeep)
	// an attached message whose own body nests too deep is refused like any other part
	deep := "MIME-Version: 1.0\r\nContent-Type: message/rfc822\r\n\r\n" + nested(lim.MaxDepth, "text/plain")
	mustRefuse(t, []byte(deep), lim, RefuseNestingTooDeep)
	mustParse(t, "MIME-Version: 1.0\r\nContent-Type: message/rfc822\r\n\r\n"+nested(lim.MaxDepth-1, "text/plain"))
}

// flat builds one multipart with n tiny parts.
func flat(n int) string {
	var b strings.Builder
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=flat\r\n\r\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "--flat\r\n\r\n%d\r\n", i)
	}
	b.WriteString("--flat--\r\n")
	return b.String()
}

func TestPartsLimit(t *testing.T) {
	lim := DefaultLimits()
	data := flat(lim.MaxParts)
	m := mustParse(t, data)
	if len(m.Parts) != lim.MaxParts+1 || len(m.Parts[0].Children) != lim.MaxParts || body([]byte(data), m.Parts[lim.MaxParts]) != "499" {
		t.Fatalf("%d parts", len(m.Parts))
	}
	r := mustRefuse(t, []byte(flat(lim.MaxParts+1)), lim, RefuseTooManyParts)
	if r.Part != 0 {
		t.Fatalf("refusal %+v", r)
	}
	// containers count as parts too
	small := Limits{MaxHeaderBytes: 4096, MaxFields: 10, MaxFieldBytes: 1024, MaxDepth: 10, MaxParts: 3}
	mustParse(t, nested(3, "text/plain")) // 3 parts below the top
	if _, err := parseBytes(t, []byte(nested(3, "text/plain")), small); err != nil {
		t.Fatal(err)
	}
	mustRefuse(t, []byte(nested(4, "text/plain")), small, RefuseTooManyParts)
}

func TestNULInHeaderIsRefused(t *testing.T) {
	r := mustRefuse(t, []byte("Subject: ok\r\nX-Bad: a\x00b\r\n\r\nbody\r\n"), DefaultLimits(), RefuseNULInHeader)
	if r.Offset != int64(len("Subject: ok\r\n")) {
		t.Fatalf("refusal %+v", r)
	}
	// in a part's header too
	mustRefuse(t, []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\x00\r\n\r\nx\r\n--b--\r\n"), DefaultLimits(), RefuseNULInHeader)
	// a NUL in a body is not the header parser's business
	mustParse(t, "Subject: ok\r\n\r\nbody \x00 here\r\n")
}

func TestLimitsValidate(t *testing.T) {
	if err := DefaultLimits().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Ceilings.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Limits){
		func(l *Limits) { l.MaxHeaderBytes = 0 },
		func(l *Limits) { l.MaxHeaderBytes = Ceilings.MaxHeaderBytes + 1 },
		func(l *Limits) { l.MaxFields = Ceilings.MaxFields + 1 },
		func(l *Limits) { l.MaxFieldBytes = -1 },
		func(l *Limits) { l.MaxDepth = Ceilings.MaxDepth + 1 },
		func(l *Limits) { l.MaxParts = 0 },
		func(l *Limits) { l.MaxFieldBytes, l.MaxHeaderBytes = 2048, 1024 },
	} {
		l := DefaultLimits()
		change(&l)
		if l.Validate() == nil {
			t.Fatalf("%+v accepted", l)
		}
		if _, err := Parse(strings.NewReader("x"), 1, l); err == nil {
			t.Fatalf("Parse ran with %+v", l)
		}
	}
}
