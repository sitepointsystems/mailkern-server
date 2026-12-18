// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package sieve

import (
	"bytes"
	"html"
	"io"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Mail is a message as the tests read it: its header fields per MIME part, unfolded and with RFC 2047 words
// decoded, its addresses, and its bodies decoded within MaxBodyText bytes. It reads the message through the strict
// parser (package mimeparse) once, and each part's header and each body only when a test asks.
type Mail struct {
	ra     io.ReaderAt
	size   int64
	msg    *mimeparse.Message
	fields map[int][]field
	bodies map[string][]string
}

type field struct {
	name  string // lower case
	value string // as written, without the final line break
}

// MaxBodyText is the most body text the body test reads of one message, after decoding.
const MaxBodyText = 1 << 20

// maxFieldValue bounds one raw field read for a test.
const maxFieldValue = 256 << 10

// NewMail parses the message in the first size bytes of r. A message beyond the parser's limits gives the
// parser's *mimeparse.Refusal: the caller files it as if no rule matched.
func NewMail(r io.ReaderAt, size int64) (*Mail, error) {
	msg, err := mimeparse.Parse(r, size, mimeparse.DefaultLimits())
	if err != nil {
		return nil, err
	}
	return &Mail{ra: r, size: size, msg: msg, fields: map[int][]field{}, bodies: map[string][]string{}}, nil
}

// Size is the message's size in bytes.
func (m *Mail) Size() int64 { return m.size }

// Header is the decoded values of the message's own fields of one name (any case), as the header test reads them.
// The vacation response (package vacation) reads Auto-Submitted, Precedence and the List fields through it.
func (m *Mail) Header(name string) []string {
	return m.headerValues(0, strings.ToLower(name), mimeOpts{})
}

// Addresses are the addresses (local@domain, as written) of the message's own fields of one name (any case).
func (m *Mail) Addresses(name string) []string {
	return m.addresses(0, strings.ToLower(name))
}

// MessageID is the id of the message's Message-ID field without its angle brackets; "" when it has none that is
// valid.
func (m *Mail) MessageID() string {
	if id := m.msg.MessageID; id != nil && id.Valid {
		return id.ID
	}
	return ""
}

// ContentType is the message's own media type in lower case ("text/plain" when it has none).
func (m *Mail) ContentType() string {
	if len(m.msg.Parts) == 0 {
		return "text/plain"
	}
	ct := m.msg.Parts[0].ContentType
	if ct.Type == "" {
		return "text/plain"
	}
	return strings.ToLower(ct.Type + "/" + ct.Subtype)
}

// partFields are a part's raw header fields; part 0 is the message's own header.
func (m *Mail) partFields(part int) []field {
	if f, ok := m.fields[part]; ok {
		return f
	}
	var list []mimeparse.Field
	if part == 0 {
		list = m.msg.Fields
	} else if h, _, err := mimeparse.ParseHeaders(m.ra, m.msg.Parts[part].Header, mimeparse.DefaultLimits()); err == nil {
		list = h.Fields
	}
	out := make([]field, 0, len(list))
	for _, f := range list {
		n := f.Range.End - f.Range.Start
		if n <= 0 || n > maxFieldValue {
			continue
		}
		buf := make([]byte, n)
		if _, err := m.ra.ReadAt(buf, f.Range.Start); err != nil && err != io.EOF {
			continue
		}
		i := bytes.IndexByte(buf, ':')
		if i < 0 {
			continue
		}
		v := bytes.TrimSuffix(bytes.TrimSuffix(buf[i+1:], []byte("\n")), []byte("\r"))
		out = append(out, field{name: strings.ToLower(f.Name), value: string(v)})
	}
	m.fields[part] = out
	return out
}

// parts are the parts a test with these mime options reads: the message, or with :anychild every part.
func (m *Mail) parts(mo mimeOpts) []int {
	if !mo.anychild {
		return []int{0}
	}
	out := make([]int, len(m.msg.Parts))
	for i := range out {
		out[i] = i
	}
	return out
}

// rawValues are the raw values of a part's fields of one name.
func (m *Mail) rawValues(part int, name string) []string {
	var out []string
	for _, f := range m.partFields(part) {
		if f.name == name {
			out = append(out, f.value)
		}
	}
	return out
}

// headerValues are the values the header test compares: decoded text, or with a :mime option the content type's
// type, subtype, both, or the named parameters of Content-Type and Content-Disposition.
func (m *Mail) headerValues(part int, name string, mo mimeOpts) []string {
	if mo.mime && mo.option != "" {
		pt := m.msg.Parts[part]
		switch {
		case name == "content-type" && mo.option != "param":
			typ, sub := pt.ContentType.Type, pt.ContentType.Subtype
			if typ == "" {
				typ, sub = "text", "plain"
			}
			return []string{map[string]string{"type": typ, "subtype": sub, "contenttype": typ + "/" + sub}[mo.option]}
		case mo.option == "param" && (name == "content-type" || name == "content-disposition"):
			mt := &pt.ContentType
			if name == "content-disposition" {
				if pt.Disposition == nil {
					return nil
				}
				mt = pt.Disposition
			}
			var out []string
			for _, p := range mo.params {
				if v, ok := mt.Param(strings.ToLower(p)); ok {
					out = append(out, decodeText(v))
				}
			}
			return out
		}
		return nil
	}
	raw := m.rawValues(part, name)
	out := make([]string, len(raw))
	for i, v := range raw {
		out[i] = decodeText(v)
	}
	return out
}

// addresses are the addresses of a part's fields of one name, as written (local@domain).
func (m *Mail) addresses(part int, name string) []string {
	var out []string
	for _, v := range m.rawValues(part, name) {
		if l := addressList(v); l != nil {
			for _, a := range l.Addresses {
				if a.Addr != "" {
					out = append(out, a.Addr)
				}
			}
		}
	}
	return out
}

// reparse gives a value back to the parser as the value of field name, to decode it the way it decodes the
// message's own fields.
func reparse(name, raw string) *mimeparse.Headers {
	buf := []byte(name + ":" + raw + "\r\n\r\n")
	h, _, err := mimeparse.ParseHeaders(bytes.NewReader(buf), mimeparse.Range{Start: 0, End: int64(len(buf))}, mimeparse.DefaultLimits())
	if err != nil {
		return nil
	}
	return h
}

// decodeText unfolds, decodes RFC 2047 words and trims.
func decodeText(raw string) string {
	if h := reparse("Subject", raw); h != nil && h.Subject != nil {
		return strings.TrimSpace(h.Subject.Decoded)
	}
	return strings.TrimSpace(strings.NewReplacer("\r\n", "", "\n", "", "\r", "").Replace(raw))
}

func addressList(raw string) *mimeparse.AddressList {
	h := reparse("To", raw)
	if h == nil {
		return nil
	}
	return h.To
}

// addressPart is the part of an address the test compares.
func addressPart(addr, part string) string {
	i := strings.LastIndexByte(addr, '@')
	switch part {
	case "localpart":
		if i < 0 {
			return addr
		}
		return addr[:i]
	case "domain":
		if i < 0 {
			return ""
		}
		return addr[i+1:]
	}
	return addr
}

// body is the text the body test compares (RFC 5173): with :text the text parts that are not attachments, HTML
// made text; with :raw the message's body as it is; with :content the parts of the types named, text decoded to
// UTF-8 and others from their transfer encoding. At most MaxBodyText bytes in all.
func (m *Mail) body(transform string, types []string) []string {
	key := transform + "\x00" + strings.Join(types, "\x00")
	if b, ok := m.bodies[key]; ok {
		return b
	}
	var out []string
	room := MaxBodyText
	switch transform {
	case "raw":
		rng := m.msg.Parts[0].Body
		n := min(rng.End-rng.Start, int64(room))
		if n > 0 {
			buf := make([]byte, n)
			if k, err := m.ra.ReadAt(buf, rng.Start); err == nil || err == io.EOF {
				out = append(out, string(buf[:k]))
			}
		}
	default:
		for _, pt := range m.msg.Parts {
			if room <= 0 {
				break
			}
			if pt.Kind != mimeparse.KindLeaf {
				continue
			}
			typ, sub := pt.ContentType.Type, pt.ContentType.Subtype
			if typ == "" {
				typ, sub = "text", "plain"
			}
			if transform == "text" {
				if typ != "text" || (pt.Disposition != nil && pt.Disposition.Type == "attachment") {
					continue
				}
			} else if !contentWanted(types, typ, sub) {
				continue
			}
			var s string
			if typ == "text" {
				tb, err := mimeparse.DecodeText(m.ra, pt, room)
				if err != nil {
					continue
				}
				s = tb.Text
				if sub == "html" && transform == "text" {
					s = htmlToText(s)
				}
			} else {
				b, err := mimeparse.DecodeBody(m.ra, pt, room)
				if err != nil {
					continue
				}
				s = string(b.Data)
			}
			room -= len(s)
			out = append(out, s)
		}
	}
	m.bodies[key] = out
	return out
}

// contentWanted: one of the :content types names the part's: "" every part, "type" every subtype of it,
// "type/subtype" that one.
func contentWanted(types []string, typ, sub string) bool {
	for _, t := range types {
		want, wantSub, hasSub := strings.Cut(t, "/")
		if want == "" || want == typ && (!hasSub || wantSub == sub) {
			return true
		}
	}
	return false
}

// htmlToText is the text of an HTML body for a body test: scripts and styles dropped, tags made white space,
// entities decoded. It is not a renderer.
func htmlToText(s string) string {
	var b strings.Builder
	// asciiLower keeps every byte offset of s: strings.ToLower does not (U+212A, the Kelvin sign, becomes the one byte
	// "k"), and the loop below indexes low with offsets taken from s. The tag names compared are ASCII.
	low := asciiLower(s)
	for i := 0; i < len(s); {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			b.WriteString(s[i:])
			break
		}
		b.WriteString(s[i : i+lt])
		i += lt
		for _, skip := range []string{"script", "style"} {
			if strings.HasPrefix(low[i+1:], skip) {
				if end := strings.Index(low[i:], "</"+skip); end >= 0 {
					i += end
				} else {
					i = len(s)
				}
				break
			}
		}
		if i >= len(s) {
			break
		}
		gt := strings.IndexByte(s[i:], '>')
		if gt < 0 {
			break
		}
		b.WriteByte(' ')
		i += gt + 1
	}
	return html.UnescapeString(b.String())
}
