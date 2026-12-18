package mimeparse

import (
	"bytes"
	"encoding/base64"
	"mime/quotedprintable"
	"strings"
	"testing"
)

// decodeChunks runs the decoder over in, chunk bytes at a time, and returns the output and the defects.
func decodeChunks(enc string, in []byte, chunk int) ([]byte, []string) {
	var out []byte
	var defects []string
	d := newBodyDecoder(enc, func(b []byte) { out = append(out, b...) }, func(name string, _ int64) { defects = append(defects, name) }, make([]byte, 0, outBuffer))
	for i := 0; i < len(in); i += chunk {
		d.write(in[i:min(i+chunk, len(in))], int64(i))
	}
	d.close(int64(len(in)))
	return out, defects
}

func decodeAll(enc, in string) (string, []string) {
	out, defects := decodeChunks(enc, []byte(in), len(in)+1)
	// the result does not depend on how the stream is cut
	for _, chunk := range []int{1, 2, 3, 7} {
		other, otherDefects := decodeChunks(enc, []byte(in), chunk)
		if !bytes.Equal(other, out) || strings.Join(otherDefects, ",") != strings.Join(defects, ",") {
			panic("chunking changed the decoding of " + in)
		}
	}
	return string(out), defects
}

// wrap breaks s into lines of n with CRLF, as a mailer writes base64.
func wrap(s string, n int) string {
	var b strings.Builder
	for len(s) > n {
		b.WriteString(s[:n] + "\r\n")
		s = s[n:]
	}
	b.WriteString(s)
	return b.String()
}

func TestBase64(t *testing.T) {
	// the standard library's encoder is the oracle
	for n := 0; n < 200; n++ {
		payload := bytes.Repeat([]byte{byte(n), 0xff, '\n', 'x'}, n)[:n]
		enc := wrap(base64.StdEncoding.EncodeToString(payload), 76) + "\r\n"
		got, defects := decodeAll("base64", enc)
		if got != string(payload) || len(defects) != 0 {
			t.Fatalf("%d bytes: %q %v", n, got, defects)
		}
	}
	cases := []struct{ in, want, defect string }{
		{"QUJD RA==\t\r\n", "ABCD", ""},
		{"QUJD!RA==", "ABCD", DefectBadBase64},       // ignored, as RFC 2045 6.8 says
		{"QUJDRA", "ABCD", DefectBadBase64Padding},   // no padding: decoded, named
		{"QQ=", "A", DefectBadBase64Padding},         // incomplete group
		{"Q===", "", DefectBadBase64Padding},         // "=" too early
		{"QQ==QUJD", "AABC", DefectBadBase64Padding}, // data after a padded group is decoded and named
		{"QQ=x", "", DefectBadBase64Padding},         // data inside a padded group drops the group
		{"=QUJD", "ABC", DefectBadBase64Padding},     // "=" at the start
		{"QUJD\r\n.\r\n", "ABC", DefectBadBase64},    // a stray dot line
		{"QUJD\x00RA==", "ABCD", DefectBadBase64},    // NUL
		{"", "", ""},
	}
	for _, c := range cases {
		got, defects := decodeAll("base64", c.in)
		if got != c.want || c.defect == "" && len(defects) != 0 || c.defect != "" && (len(defects) == 0 || defects[0] != c.defect) {
			t.Fatalf("%q: %q %v, want %q %s", c.in, got, defects, c.want, c.defect)
		}
	}
}

func TestQuotedPrintable(t *testing.T) {
	cases := []struct{ in, want, defect string }{
		{"plain text\r\n", "plain text\r\n", ""},
		{"caf=C3=A9 and caf=c3=a9\r\n", "café and café\r\n", ""}, // lower case is taken (RFC 2045 6.7, robustness)
		{"a soft=\r\nbreak\r\n", "a softbreak\r\n", ""},
		{"a soft=  \t\r\nbreak with white space\r\n", "a softbreak with white space\r\n", ""},
		{"a soft=\nbreak, LF only\n", "a softbreak, LF only\n", ""},
		{"trailing   \r\nspace\t\r\n", "trailing\r\nspace\r\n", ""}, // white space before a line end is dropped
		{"inner   space stays\r\n", "inner   space stays\r\n", ""},
		{"ends with =", "ends with ", ""}, // a soft break at the end
		{"ends with space   ", "ends with space", ""},
		{"=3D=20=09", "= \t", ""},
		{"bad =G1 here", "bad =G1 here", DefectBadQuotedPrintable},
		{"bad =4 here", "bad =4 here", DefectBadQuotedPrintable},
		{"bad = here", "bad = here", DefectBadQuotedPrintable},
		{"bad =\rX", "bad =\rX", DefectBadQuotedPrintable},
		{"end =4", "end =4", DefectBadQuotedPrintable},
		{"a\rb\r\n", "a\rb\r\n", ""},
	}
	for _, c := range cases {
		got, defects := decodeAll("quoted-printable", c.in)
		if got != c.want || c.defect == "" && len(defects) != 0 || c.defect != "" && (len(defects) == 0 || defects[0] != c.defect) {
			t.Fatalf("%q: %q %v, want %q %s", c.in, got, defects, c.want, c.defect)
		}
	}
	// the standard library's encoder is the oracle, in binary mode so every byte must come back
	for n := 0; n < 300; n++ {
		payload := bytes.Repeat([]byte("Grüße, = \t\r\n\x00x "), n/16+1)[:n]
		var enc bytes.Buffer
		w := quotedprintable.NewWriter(&enc)
		w.Binary = true
		w.Write(payload)
		w.Close()
		got, defects := decodeAll("quoted-printable", enc.String())
		if got != string(payload) || len(defects) != 0 {
			t.Fatalf("%d bytes: %q from %q, %v", n, got, enc.String(), defects)
		}
	}
}

func TestSevenBitAndPassThrough(t *testing.T) {
	if got, defects := decodeAll("", "Grüße"); got != "Grüße" || len(defects) != 4 || defects[0] != DefectEightBitInSevenBit { // one per byte; the list counts them
		t.Fatalf("%q %v", got, defects)
	}
	if _, defects := decodeAll("7bit", "a\xffb\xfe"); len(defects) != 2 {
		t.Fatalf("%v", defects)
	}
	for _, enc := range []string{"8bit", "binary", "x-uuencode"} {
		if got, defects := decodeAll(enc, "Grüße\x00"); got != "Grüße\x00" || len(defects) != 0 {
			t.Fatalf("%s: %q %v", enc, got, defects)
		}
	}
}

func TestCharsetCheck(t *testing.T) {
	cases := []struct {
		charset, in string
		bad         bool
	}{
		{"utf-8", "Grüße ✔ 😀", false},
		{"UTF-8", "a\xc3", true},            // cut at the end
		{"utf-8", "\xc0\x80", true},         // overlong
		{"utf-8", "\xed\xa0\x80", true},     // a surrogate
		{"utf-8", "\xf4\x90\x80\x80", true}, // over U+10FFFF
		{"utf-8", "\xff", true},
		{"us-ascii", "plain", false},
		{"us-ascii", "Gr\xfc\xdfe", true},
		{"iso-8859-1", "Gr\xfc\xdfe\x81", false},
		{"windows-1252", "\x80 \x93quoted\x94", false},
		{"windows-1252", "\x81", true},
		{"koi8-r", "\xff\xfe", false}, // no table: not checked
	}
	for _, c := range cases {
		for _, chunk := range []int{1, len(c.in)} {
			cs := newCharsetCheck(c.charset)
			for i := 0; i < len(c.in); i += chunk {
				cs.write([]byte(c.in[i:min(i+chunk, len(c.in))]))
			}
			if cs.close(); cs.bad != c.bad {
				t.Fatalf("%s %q (chunks of %d): bad %v", c.charset, c.in, chunk, cs.bad)
			}
		}
	}
}

// The parse checks every leaf's body and names what is wrong, in the part it is in.
func TestBodyDefectsInParse(t *testing.T) {
	msg := mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain; charset=us-ascii\r\n\r\nGr\xfc\xdfe\r\n" +
		"--b\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nbad =ZZ and =C3\r\n" +
		"--b\r\nContent-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\nQUJD!\r\nRA=\r\n" +
		"--b\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\nGrüße\r\n" +
		"--b--\r\n"
	m := mustParse(t, msg)
	wantDefect(t, m, DefectEightBitInSevenBit, 1)
	wantDefect(t, m, DefectBadCharsetBytes, 1)
	wantDefect(t, m, DefectBadQuotedPrintable, 2)
	wantDefect(t, m, DefectBadCharsetBytes, 2) // =C3 alone is not UTF-8
	d := wantDefect(t, m, DefectBadBase64, 3)
	if d.Offset != int64(strings.Index(msg, "!")) {
		t.Fatalf("base64 defect at %d", d.Offset)
	}
	wantDefect(t, m, DefectBadBase64Padding, 3)
	for _, d := range m.Defects {
		if d.Part == 4 {
			t.Fatalf("a valid 8bit UTF-8 part has %+v", d)
		}
	}
	// a part with no Content-Type is US-ASCII by default, but only its 7bit encoding is checked, once
	m = mustParse(t, "Subject: x\r\n\r\nGrüße\r\n")
	if len(m.Defects) != 1 || m.Defects[0].Name != DefectEightBitInSevenBit {
		t.Fatalf("%+v", m.Defects)
	}
}

func TestDecodeBody(t *testing.T) {
	msg := mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\n" + wrap(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("0123456789"), 100)), 76) + "\r\n" +
		"--b\r\nContent-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nGr=FC=DFe aus dem B=FCro\r\n" +
		"--b\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString([]byte("aé✔")) + "\r\n" +
		"--b\r\nContent-Type: text/plain; charset=koi8-r\r\nContent-Transfer-Encoding: x-uuencode\r\n\r\nbegin 644\r\n" +
		"--b--\r\n"
	r := strings.NewReader(msg)
	m := mustParse(t, msg)
	b, err := DecodeBody(r, m.Parts[1], MaxDecodeBytes)
	if err != nil || len(b.Data) != 1000 || b.Truncated || string(b.Data[:10]) != "0123456789" {
		t.Fatalf("%v %d %v", err, len(b.Data), b.Truncated)
	}
	if b, _ = DecodeBody(r, m.Parts[1], 25); len(b.Data) != 25 || !b.Truncated {
		t.Fatalf("bounded: %d %v", len(b.Data), b.Truncated)
	}
	text, err := DecodeText(r, m.Parts[2], 1000)
	if err != nil || text.Text != "Grüße aus dem Büro" || text.Charset != "iso-8859-1" || text.Truncated || text.Undecoded {
		t.Fatalf("%+v %v", text, err)
	}
	// a cut inside a character drops it rather than showing U+FFFD
	if text, _ = DecodeText(r, m.Parts[3], 4); text.Text != "aé" || !text.Truncated {
		t.Fatalf("%+v", text)
	}
	if text, _ = DecodeText(r, m.Parts[3], 100); text.Text != "aé✔" {
		t.Fatalf("%+v", text)
	}
	if text, _ = DecodeText(r, m.Parts[4], 100); text.Text != "begin 644" || !text.Undecoded {
		t.Fatalf("%+v", text)
	}
	if _, err := DecodeBody(r, m.Parts[1], MaxDecodeBytes+1); err == nil {
		t.Fatal("max over the ceiling accepted")
	}
	if _, err := DecodeBody(r, Part{Body: Range{0, int64(len(msg)) + 10}}, 100); err == nil {
		t.Fatal("a range past the end decoded")
	}
}

// Decoding a large body for the rules holds one read buffer and the output, never the encoded body.
func TestDecodeMemory(t *testing.T) {
	payload := bytes.Repeat([]byte("decode me "), 200000) // 2 MB
	msg := mimeTop + "Content-Type: application/octet-stream\r\nContent-Transfer-Encoding: base64\r\n\r\n" + wrap(base64.StdEncoding.EncodeToString(payload), 76) + "\r\n"
	r := strings.NewReader(msg)
	m := mustParse(t, msg)
	var b Body
	used := allocated(func() { b, _ = DecodeBody(r, m.Parts[0], 1<<20) })
	if len(b.Data) != 1<<20 || !b.Truncated || used > 4<<20 {
		t.Fatalf("%d bytes, truncated %v, %d allocated", len(b.Data), b.Truncated, used)
	}
}
