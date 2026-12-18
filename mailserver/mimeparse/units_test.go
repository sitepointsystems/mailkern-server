package mimeparse

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func describe(addrs []Address) string {
	var out []string
	for _, a := range addrs {
		s := a.Addr
		if a.Name != nil {
			s = a.Name.Decoded + " <" + s + ">"
		}
		if a.Group != "" {
			s = a.Group + ": " + s
		}
		out = append(out, s)
	}
	return strings.Join(out, " | ")
}

func TestAddressLists(t *testing.T) {
	good := []struct{ in, want string }{
		{"a@example.com", "a@example.com"},
		{"Example Shop <orders@example.com>", "Example Shop <orders@example.com>"},
		{`"Quoted, Name" <a@example.com>`, "Quoted, Name <a@example.com>"},
		{`"say \"hi\"" <a@example.com>`, `say "hi" <a@example.com>`},
		{"a@example.com (a comment (nested))", "a@example.com"},
		{"John Q. Public <jqp@example.com>", "John Q. Public <jqp@example.com>"},
		{"<@relay.example.net,@other.example.net:a@example.com>", "a@example.com"},
		{`"quoted local"@example.com`, `"quoted local"@example.com`},
		{"a@[192.0.2.1]", "a@[192.0.2.1]"},
		{"a . b @ example . com", "a.b@example.com"},
		{"Team: a@example.com, B <b@example.com>;, c@example.com", "Team: a@example.com | Team: B <b@example.com> | c@example.com"},
		{"a@example.com,, b@example.com,", "a@example.com | b@example.com"},
		{"=?utf-8?q?Caf=C3=A9?= <cafe@example.com>", "Café <cafe@example.com>"},
		{"=?utf-8?q?One?= =?utf-8?q?Two?= <a@example.com>", "OneTwo <a@example.com>"},
		{`"=?utf-8?q?not_decoded?=" <a@example.com>`, "=?utf-8?q?not_decoded?= <a@example.com>"},
		{"Grüße <a@example.com>", "Grüße <a@example.com>"},
		{"undisclosed-recipients:;", ""},
	}
	for _, c := range good {
		l, ok := parseAddressList(c.in, &textDecoder{}, maxAddresses)
		addrs := l.Addresses
		if !ok || describe(addrs) != c.want {
			t.Fatalf("%q: %v %q, want %q", c.in, ok, describe(addrs), c.want)
		}
	}
	bad := []string{
		"", "   ", "Example Shop", "a@", "@example.com", "a@example.com <b@example.com>", "<a@example.com",
		"a@@example.com", "a..b@example.com", ".a@example.com", "a@example..com", "(unclosed a@example.com",
		"Name <>", "a@example.com; b@example.com", "Team: a@example.com", "Outer: Inner: a@example.com;;",
		"a@[192.0.2.1", "a\x01b@example.com", `"unclosed@example.com`,
		strings.Repeat("(", maxCommentDepth+1) + strings.Repeat(")", maxCommentDepth+1) + "a@example.com",
	}
	for _, in := range bad {
		if l, ok := parseAddressList(in, &textDecoder{}, maxAddresses); ok {
			t.Fatalf("%q parsed as %q", in, describe(l.Addresses))
		}
	}
	// the display name keeps its raw form next to the decoded one
	l, _ := parseAddressList("=?utf-8?q?Caf=C3=A9?= Team <a@example.com>", &textDecoder{}, maxAddresses)
	addrs := l.Addresses
	if n := addrs[0].Name; n.Raw != "=?utf-8?q?Caf=C3=A9?= Team" || n.Decoded != "Café Team" {
		t.Fatalf("name %+v", n)
	}
}

func TestMediaTypes(t *testing.T) {
	mt, res := parseMediaType(`Text/HTML; Charset="UTF-8"; format=flowed`, false)
	if !res.typeOK || !res.paramsOK || mt.Type != "text" || mt.Subtype != "html" || len(mt.Params) != 2 || mt.Params[0] != (Param{Name: "charset", Value: "UTF-8"}) {
		t.Fatalf("%+v %+v", mt, res)
	}
	// RFC 2231: an extended value, sections, both forms side by side
	mt, res = parseMediaType(`attachment; filename="plain.txt"; filename*=iso-8859-1'de'%E4rger.txt; title*0="a "; title*1="b"`, true)
	if !res.paramsOK || res.duplicate || res.continuation || mt.Type != "attachment" {
		t.Fatalf("%+v %+v", mt, res)
	}
	if v, _ := mt.Param("filename"); v != "ärger.txt" || mt.Params[0].Charset != "iso-8859-1" || mt.Params[0].Language != "de" {
		t.Fatalf("filename %+v", mt.Params)
	}
	if v, _ := mt.Param("title"); v != "a b" {
		t.Fatalf("title %q", v)
	}
	// a charset we do not convert stays as written
	mt, res = parseMediaType(`attachment; filename*=koi8-r''%C1%C2`, true)
	if p := mt.Params[0]; p.Value != "%C1%C2" || !p.Undecoded || p.Charset != "koi8-r" || res.continuation {
		t.Fatalf("%+v %+v", mt.Params, res)
	}
	// an empty charset is US-ASCII
	if mt, _ = parseMediaType(`attachment; filename*=''a%20b`, true); mt.Params[0].Value != "a b" {
		t.Fatalf("%+v", mt.Params)
	}
	// sections out of order are joined in order; a bad section number is a defect
	if mt, res = parseMediaType(`x/y; n*1=b; n*0=a; m*01=z`, false); mt.Params[0].Value != "ab" || !res.continuation {
		t.Fatalf("%+v %+v", mt, res)
	}
	// an extended section after a plain section 0 has no charset
	if mt, res = parseMediaType(`x/y; n*0=a; n*1*=%41`, false); mt.Params[0].Value != "a" || !res.continuation {
		t.Fatalf("%+v %+v", mt, res)
	}
	for _, bad := range []string{"", "text", "text/", "/plain", "text/plain/x", "te xt/plain", strings.Repeat("a", maxToken+1) + "/b", "(unclosed text/plain"} {
		if _, res := parseMediaType(bad, false); res.typeOK && res.paramsOK {
			t.Fatalf("%q parsed", bad)
		}
	}
}

// A part keeps a bounded description whatever its fields hold; the boundary is still matched on its full value.
func TestParameterBounds(t *testing.T) {
	var b strings.Builder
	b.WriteString(mimeTop + "Content-Type: multipart/mixed; boundary=\"" + strings.Repeat("q", 300) + "\"")
	for i := 0; i < 20; i++ {
		b.WriteString("; p" + strings.Repeat("x", i) + "=v")
	}
	b.WriteString("\r\n\r\n--" + strings.Repeat("q", 300) + "\r\n\r\nx\r\n--" + strings.Repeat("q", 300) + "--\r\n")
	m := mustParse(t, b.String())
	ct := m.Parts[0].ContentType
	if len(ct.Params) != maxParams || ct.ParamsDropped != 5 || !ct.Params[0].Truncated || len(ct.Params[0].Value) != maxParamValue {
		t.Fatalf("%d params, %d dropped, %+v", len(ct.Params), ct.ParamsDropped, ct.Params[0])
	}
	if len(m.Parts) != 2 || !m.Parts[0].Terminated {
		t.Fatalf("parts %+v", m.Parts)
	}
	wantDefect(t, m, DefectBadBoundary, 0)
}

func TestEncodedWords(t *testing.T) {
	cases := []struct{ in, want string }{
		{"=?utf-8?q?a?= =?utf-8?q?b?=", "ab"},
		{"=?utf-8?q?a?=\t \t=?utf-8?q?b?= c", "ab c"},
		{"x =?utf-8?q?a?= y", "x a y"},
		{"pre=?utf-8?q?a?=", "pre=?utf-8?q?a?="},
		{"=?utf-8?q?a?=post", "=?utf-8?q?a?=post"},
		{"=?ISO-8859-1?Q?Gr=FC=DFe?=", "Grüße"},
		{"=?windows-1252?Q?=80_and_=93quotes=94?=", "€ and “quotes”"},
		{"=?us-ascii?Q?plain?=", "plain"},
		{"=?utf-8*en?q?with_language?=", "with language"},
		{"=?utf-8?b?w6k=?=", "é"},
		{"=?utf-8?x?unknown-encoding?=", "=?utf-8?x?unknown-encoding?="},
		{"=?utf-8?q?has space?=", "=?utf-8?q?has space?="},
		{"=??q?empty-charset?=", "=??q?empty-charset?="},
		{"  keeps  inner  spaces  ", "  keeps  inner  spaces  "},
	}
	for _, c := range cases {
		d := &textDecoder{}
		decodeUnstructured(c.in, d)
		if got := string(d.out); got != c.want || d.bad || d.ctl {
			t.Fatalf("%q: %q (bad %v, ctl %v), want %q", c.in, got, d.bad, d.ctl, c.want)
		}
	}
	// invalid bytes for the charset are marked and replaced
	for _, in := range []string{"=?us-ascii?Q?=E4?=", "=?windows-1252?Q?=81?=", "=?utf-8?B?/w==?=", "=?utf-8?Q?=4?=", "=?utf-8?Q?=ZZ?="} {
		d := &textDecoder{}
		decodeUnstructured(in, d)
		if !d.bad {
			t.Fatalf("%q: not marked bad, decoded %q", in, d.out)
		}
	}
	// an unknown charset is left as written and marked, not a defect of the message
	d := &textDecoder{}
	decodeUnstructured("=?koi8-r?B?wcI=?=", d)
	if string(d.out) != "=?koi8-r?B?wcI=?=" || !d.undecoded || d.bad {
		t.Fatalf("%q %+v", d.out, d)
	}
}

// Decoding stops at MaxDecodedText, on a rune boundary, and says so.
func TestDecodedTextIsBounded(t *testing.T) {
	word := "=?utf-8?b?" + strings.Repeat("4pyU", 15) + "?=" // 15 check marks of three bytes each
	raw := strings.TrimSpace(strings.Repeat(word+" ", 800))  // 58 KB raw, 36 KB decoded
	m := mustParse(t, "Subject: "+raw+"\r\n\r\nb\r\n")
	s := m.Subject
	if !s.Truncated || len(s.Decoded) > MaxDecodedText || !utf8.ValidString(s.Decoded) || s.Raw != raw {
		t.Fatalf("decoded %d bytes, truncated %v", len(s.Decoded), s.Truncated)
	}
}
