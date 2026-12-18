package mimeparse

import (
	"bytes"
	"encoding/base64"
	"mime/quotedprintable"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// Fuzzing (docs/MAILSERVER.md section 0: every parser has a fuzz test). The seed corpus is in testdata/fuzz/
// and a crasher found later is added there for good. Each target runs with small limits, so the fuzzer reaches
// them, and with the defaults.

var fuzzLimits = []Limits{
	{MaxHeaderBytes: 4096, MaxFields: 40, MaxFieldBytes: 1024, MaxDepth: 4, MaxParts: 20},
	DefaultLimits(),
}

func addMessages(f *testing.F) {
	names, err := filepath.Glob(filepath.Join("testdata", "messages", "*.eml"))
	if err != nil || len(names) == 0 {
		f.Fatalf("no test messages: %v", err)
	}
	for _, name := range names {
		raw, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add([]byte(crlf(string(raw))))
	}
}

// fuzzParse parses with each set of limits; only a refusal may stop it. What IMAP and the rules will ask of a
// description must then work on it: the BODYSTRUCTURE, the ENVELOPE of every message in it, and every body
// decoded within its bound.
func fuzzParse(t *testing.T, data []byte, check func(m *Message)) {
	r := bytes.NewReader(data)
	for _, lim := range fuzzLimits {
		m, err := parseBytes(t, data, lim)
		if err != nil {
			if _, ok := err.(*Refusal); !ok {
				t.Fatalf("not a refusal: %v", err)
			}
			continue
		}
		if _, err := m.BodyStructure(r, 0, lim); err != nil {
			t.Fatalf("body structure: %v", err)
		}
		for i, p := range m.Parts {
			if _, err := m.Envelope(r, i, lim); (err == nil) != m.isMessageRoot(i) {
				t.Fatalf("envelope of part %d: %v", i, err)
			}
			const bound = 64
			b, err := DecodeBody(r, p, bound)
			if err != nil || len(b.Data) > bound || b.Truncated && len(b.Data) != bound {
				t.Fatalf("part %d decoded to %d bytes, truncated %v: %v", i, len(b.Data), b.Truncated, err)
			}
			text, err := DecodeText(r, p, bound)
			if err != nil || len(text.Text) > bound || !utf8.ValidString(text.Text) {
				t.Fatalf("part %d text %q: %v", i, text.Text, err)
			}
		}
		check(m)
	}
}

// FuzzDecodeBody feeds the transfer decoders. Arbitrary input never yields more than it had, nor depends on
// where the stream is cut; what the standard library's encoders make comes back exactly, with no defect.
func FuzzDecodeBody(f *testing.F) {
	f.Add([]byte("QUJD\r\nRA=="), uint8(0), uint8(3))
	f.Add([]byte("caf=C3=A9 =\r\nsoft  \r\n=ZZ"), uint8(1), uint8(1))
	f.Add([]byte("Gr\xfc\xdfe"), uint8(2), uint8(7))
	f.Fuzz(func(t *testing.T, in []byte, which, chunk uint8) {
		enc := []string{"base64", "quoted-printable", "7bit"}[int(which)%3]
		whole, defects := decodeChunks(enc, in, len(in)+1)
		cut, cutDefects := decodeChunks(enc, in, int(chunk)%16+1)
		if !bytes.Equal(whole, cut) || len(defects) != len(cutDefects) {
			t.Fatalf("%s %q: %q in one piece, %q in chunks", enc, in, whole, cut)
		}
		if len(whole) > len(in) {
			t.Fatalf("%s %q grew to %q", enc, in, whole)
		}
		// the round trip through the standard library's encoders
		b64 := wrap(base64.StdEncoding.EncodeToString(in), 76) + "\r\n"
		if out, d := decodeChunks("base64", []byte(b64), int(chunk)%16+1); !bytes.Equal(out, in) || len(d) != 0 {
			t.Fatalf("base64 of %q came back as %q, %v", in, out, d)
		}
		var qp bytes.Buffer
		w := quotedprintable.NewWriter(&qp)
		w.Binary = true
		w.Write(in)
		w.Close()
		if out, d := decodeChunks("quoted-printable", qp.Bytes(), int(chunk)%16+1); !bytes.Equal(out, in) || len(d) != 0 {
			t.Fatalf("quoted-printable of %q (%q) came back as %q, %v", in, qp.Bytes(), out, d)
		}
	})
}

// FuzzParseHeader feeds whole messages, most seeds about the header section.
func FuzzParseHeader(f *testing.F) {
	addMessages(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzParse(t, data, func(m *Message) {
			for _, fl := range m.Fields {
				if !bytes.HasPrefix(data[fl.Range.Start:], []byte(fl.Name)) || strings.ContainsAny(fl.Name, ": \t\r\n") {
					t.Fatalf("field %q at %+v", fl.Name, fl.Range)
				}
			}
			// a decoded text never holds a line break the raw text did not
			if s := m.Subject; s != nil && !strings.ContainsAny(s.Raw, "\r\n") && strings.ContainsAny(s.Decoded, "\r\n") {
				t.Fatalf("subject %q decoded to %q", s.Raw, s.Decoded)
			}
			for _, l := range []*AddressList{m.From, m.Sender, m.ReplyTo, m.To, m.Cc} {
				checkAddresses(t, l)
			}
		})
	})
}

// FuzzParseStructure feeds a multipart body under a fixed top-level header with the fuzzed boundary.
func FuzzParseStructure(f *testing.F) {
	f.Add("b", []byte("--b\r\n\r\nx\r\n--b--\r\n"))
	f.Add("outer", []byte("--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n--inner\r\n\r\na\r\n--outer--\r\n"))
	f.Add("m", []byte("--m\r\nContent-Type: message/rfc822\r\n\r\nFrom: a@example.com\r\nContent-Type: multipart/mixed; boundary=n\r\n\r\n--n\r\nContent-Transfer-Encoding: base64\r\n\r\nQUJD\r\n--n--\r\n--m\r\nContent-Type: message/rfc822\r\n\r\nSubject: x\r\n\r\n--m--\r\n"))
	f.Add("q", []byte("--q\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\nGr=C3=BC=\r\n=C3=9Fe =ZZ\r\n--q--\r\n"))
	f.Fuzz(func(t *testing.T, boundary string, body []byte) {
		data := append([]byte("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\""+boundary+"\"\r\n\r\n"), body...)
		fuzzParse(t, data, func(m *Message) {
			for _, p := range m.Parts {
				if p.Terminated && p.Kind != KindMultipart {
					t.Fatalf("part %d terminated as %s", p.Index, p.Kind)
				}
			}
		})
	})
}

func checkAddresses(t *testing.T, l *AddressList) {
	if l == nil {
		return
	}
	for _, a := range l.Addresses {
		if !strings.Contains(a.Addr, "@") || strings.ContainsAny(a.Addr, "\r\n") {
			t.Fatalf("address %q from %q", a.Addr, l.Raw)
		}
		if a.Name != nil && strings.ContainsAny(a.Name.Decoded, "\r\n") {
			t.Fatalf("display name %q from %q", a.Name.Decoded, l.Raw)
		}
	}
}

// FuzzParseAddressList feeds one address field value.
func FuzzParseAddressList(f *testing.F) {
	f.Fuzz(func(t *testing.T, s string) {
		for _, room := range []int{maxAddresses, 2} {
			l, ok := parseAddressList(s, &textDecoder{}, room)
			checkAddresses(t, l)
			if ok && len(l.Addresses) == 0 && len(l.Groups) == 0 && l.Dropped == 0 {
				t.Fatalf("%q: an empty list without a group", s)
			}
			if len(l.Addresses) > room || ok == l.Malformed {
				t.Fatalf("%q: %d kept of room %d, ok %v, %+v", s, len(l.Addresses), room, ok, l)
			}
			for _, g := range l.Groups {
				if g.Start < 0 || g.Count < 0 || g.Start+g.Count > len(l.Addresses) {
					t.Fatalf("%q: group %+v of %d", s, g, len(l.Addresses))
				}
			}
			// the ENVELOPE of the list: groups opened and closed, every address split at its "@"
			open := false
			for _, e := range envelopeAddresses(l) {
				switch {
				case e.Host == nil && e.Mailbox != nil:
					if open {
						t.Fatalf("%q: nested group in the envelope", s)
					}
					open = true
				case e.Host == nil:
					if !open {
						t.Fatalf("%q: a group end without a start", s)
					}
					open = false
				case strings.Contains(*e.Host, "@") && !strings.HasPrefix(*e.Host, "["):
					t.Fatalf("%q: host %q", s, *e.Host)
				}
			}
			if open {
				t.Fatalf("%q: a group left open", s)
			}
		}
	})
}

// FuzzParseMediaType feeds one Content-Type or Content-Disposition value.
func FuzzParseMediaType(f *testing.F) {
	f.Fuzz(func(t *testing.T, s string, disposition bool) {
		mt, res := parseMediaType(s, disposition)
		if !res.typeOK {
			return
		}
		if mt.Type == "" || mt.Type != strings.ToLower(mt.Type) || disposition != (mt.Subtype == "") || len(mt.Params) > maxParams {
			t.Fatalf("%q: %+v", s, mt)
		}
		for _, p := range mt.Params {
			if len(p.Value) > maxParamValue || p.Name == "" || strings.Contains(p.Name, "*") {
				t.Fatalf("%q: parameter %+v", s, p)
			}
		}
	})
}
