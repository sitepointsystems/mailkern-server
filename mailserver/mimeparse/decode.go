package mimeparse

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// MaxDecodeBytes is the ceiling of the max a caller may give DecodeBody and DecodeText: the largest message the
// SMTP server takes (50 MiB).
const MaxDecodeBytes = 50 << 20

// bodyDecoder decodes a body's transfer encoding as a stream, a chunk at a time, into out, and names what is
// wrong through bad with the file offset of the byte. It holds a few bytes of state and an output buffer of
// fixed size, whatever the body.
type bodyDecoder struct {
	enc      string // "base64", "quoted-printable", or anything else for the bytes as they are
	sevenBit bool   // no encoding or 7bit: a byte over 127 is a defect
	out      func([]byte)
	bad      func(name string, off int64)
	buf      []byte

	// base64
	vals     [4]byte
	n, pads  int
	afterPad bool

	// quoted-printable
	state int
	hex   byte
	ws    []byte // white space not yet known to be trailing (and so dropped) or not
	eqWS  []byte // white space after "=", which a line end makes a soft line break
	eqAt  int64
}

const (
	outBuffer = 4 << 10
	maxWS     = 1 << 10 // white space held back before a line end; more is let through, trailing or not
)

// newBodyDecoder makes a decoder; buf, of capacity outBuffer, may be shared by decoders used one after another.
func newBodyDecoder(enc string, out func([]byte), bad func(string, int64), buf []byte) *bodyDecoder {
	return &bodyDecoder{
		enc:      enc,
		sevenBit: enc == "" || enc == "7bit",
		out:      out,
		bad:      bad,
		buf:      buf[:0],
	}
}

func (d *bodyDecoder) emit(b ...byte) {
	for len(b) > 0 {
		n := min(len(b), cap(d.buf)-len(d.buf))
		d.buf = append(d.buf, b[:n]...)
		b = b[n:]
		if len(d.buf) == cap(d.buf) {
			d.flush()
		}
	}
}

func (d *bodyDecoder) flush() {
	if len(d.buf) > 0 {
		d.out(d.buf)
		d.buf = d.buf[:0]
	}
}

// write decodes in, whose first byte is at offset off of the file.
func (d *bodyDecoder) write(in []byte, off int64) {
	switch d.enc {
	case "base64":
		d.base64(in, off)
	case "quoted-printable":
		for i, c := range in {
			d.qp(c, off+int64(i))
		}
	default:
		if d.sevenBit {
			for i, c := range in {
				if c >= 0x80 {
					d.bad(DefectEightBitInSevenBit, off+int64(i))
				}
			}
		}
		d.flush()
		d.out(in)
	}
}

// close ends the body at offset end.
func (d *bodyDecoder) close(end int64) {
	switch d.enc {
	case "base64":
		if d.n > 0 {
			d.bad(DefectBadBase64Padding, end)
			data := d.n - d.pads
			x := uint32(d.vals[0])<<18 | uint32(d.vals[1])<<12 | uint32(d.vals[2])<<6 | uint32(d.vals[3])
			if data >= 2 {
				d.emit(byte(x >> 16))
			}
			if data >= 3 {
				d.emit(byte(x >> 8))
			}
		}
	case "quoted-printable":
		switch d.state {
		case qEqHex:
			d.bad(DefectBadQuotedPrintable, d.eqAt)
			d.emit('=', d.hex)
		case qCR:
			d.emit('\r') // a CR at the very end; the white space before it is trailing
		}
		// "=" or "=" and white space at the end is a soft line break; white space at the end is trailing
	}
	d.flush()
}

var base64Values = func() (t [256]int8) {
	for i := range t {
		t[i] = -1
	}
	for i, c := range "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/" {
		t[c] = int8(i)
	}
	return t
}()

// base64 follows RFC 2045 6.8: line breaks and white space are skipped, other bytes outside the alphabet are
// ignored and named, "=" ends a group. Data after a padded group is decoded too, and named: a decoder that
// stopped there would hide what another one shows.
func (d *bodyDecoder) base64(in []byte, off int64) {
	for i, c := range in {
		switch {
		case c == '\r' || c == '\n' || c == ' ' || c == '\t':
			continue
		case c == '=':
			if d.n < 2 {
				d.bad(DefectBadBase64Padding, off+int64(i))
				continue
			}
			d.vals[d.n] = 0
			d.n++
			d.pads++
		default:
			v := base64Values[c]
			if v < 0 {
				d.bad(DefectBadBase64, off+int64(i))
				continue
			}
			if d.pads > 0 { // data after "=" inside a group: the group is dropped
				d.bad(DefectBadBase64Padding, off+int64(i))
				d.n, d.pads = 0, 0
			} else if d.afterPad {
				d.bad(DefectBadBase64Padding, off+int64(i))
			}
			d.afterPad = false
			d.vals[d.n] = byte(v)
			d.n++
		}
		if d.n == 4 {
			x := uint32(d.vals[0])<<18 | uint32(d.vals[1])<<12 | uint32(d.vals[2])<<6 | uint32(d.vals[3])
			d.emit([]byte{byte(x >> 16), byte(x >> 8), byte(x)}[:3-d.pads]...)
			d.afterPad = d.pads > 0
			d.n, d.pads = 0, 0
		}
	}
}

// The states of the quoted-printable decoder.
const (
	qText  = iota
	qEq    // after "="
	qEqHex // after "=" and one hex digit
	qEqWS  // after "=" and white space
	qEqCR  // after "=", maybe white space, and CR
	qCR    // after a CR in text
)

// qp decodes one byte of quoted-printable (RFC 2045 6.7): "=XX" is a byte, "=" before a line end (with white
// space between) is a soft line break, white space before a line end is dropped. A "=" that is neither is
// kept as written and named. Lower-case hex digits are taken, as the RFC suggests a robust decoder does.
func (d *bodyDecoder) qp(c byte, at int64) {
	switch d.state {
	case qEq:
		switch {
		case isHex(c):
			d.hex, d.state = c, qEqHex
			return
		case c == '\r':
			d.state = qEqCR
			return
		case c == '\n':
			d.state = qText
			return
		case c == ' ' || c == '\t':
			d.eqWS = append(d.eqWS[:0], c)
			d.state = qEqWS
			return
		}
		d.bad(DefectBadQuotedPrintable, d.eqAt)
		d.emit('=')
		d.state = qText
	case qEqHex:
		if isHex(c) {
			h, _ := unhex(d.hex)
			l, _ := unhex(c)
			d.emit(h<<4 | l)
			d.state = qText
			return
		}
		d.bad(DefectBadQuotedPrintable, d.eqAt)
		d.emit('=', d.hex)
		d.state = qText
	case qEqWS:
		switch {
		case c == ' ' || c == '\t':
			if len(d.eqWS) < maxWS {
				d.eqWS = append(d.eqWS, c)
			}
			return
		case c == '\r':
			d.state = qEqCR
			return
		case c == '\n':
			d.state = qText
			return
		}
		d.bad(DefectBadQuotedPrintable, d.eqAt)
		d.emit('=')
		d.emit(d.eqWS...)
		d.state = qText
	case qEqCR:
		if c == '\n' {
			d.state = qText
			return
		}
		d.bad(DefectBadQuotedPrintable, d.eqAt)
		d.emit('=')
		d.emit(d.eqWS...)
		d.eqWS = d.eqWS[:0]
		d.emit('\r')
		d.state = qText
	case qCR:
		d.state = qText
		if c == '\n' {
			d.ws = d.ws[:0]
			d.emit('\r', '\n')
			return
		}
		d.emit(d.ws...)
		d.ws = d.ws[:0]
		d.emit('\r')
	}
	d.eqWS = d.eqWS[:0]
	switch c {
	case '=':
		d.emit(d.ws...)
		d.ws = d.ws[:0]
		d.state, d.eqAt = qEq, at
	case ' ', '\t':
		if len(d.ws) == maxWS {
			d.emit(d.ws...)
			d.ws = d.ws[:0]
		}
		d.ws = append(d.ws, c)
	case '\r':
		d.state = qCR
	case '\n':
		d.ws = d.ws[:0]
		d.emit('\n')
	default:
		d.emit(d.ws...)
		d.ws = d.ws[:0]
		d.emit(c)
	}
}

func isHex(c byte) bool {
	_, ok := unhex(c)
	return ok
}

// charsetCheck says whether a stream of bytes is valid in a charset, without holding any of it.
type charsetCheck struct {
	kind   int
	need   int
	lo, hi byte
	bad    bool
}

const (
	csNone = iota // not checked: a charset whose bytes are all valid, or one we have no table for
	csUTF8
	csASCII
	cs1252
)

func newCharsetCheck(charset string) *charsetCheck {
	switch strings.ToLower(charset) {
	case "utf-8", "utf8":
		return &charsetCheck{kind: csUTF8}
	case "us-ascii", "ascii":
		return &charsetCheck{kind: csASCII}
	case "windows-1252", "cp1252":
		return &charsetCheck{kind: cs1252}
	}
	return &charsetCheck{kind: csNone}
}

func (c *charsetCheck) write(b []byte) {
	if c.bad {
		return
	}
	switch c.kind {
	case csASCII:
		for _, x := range b {
			if x >= 0x80 {
				c.bad = true
				return
			}
		}
	case cs1252:
		for _, x := range b {
			if 0x80 <= x && x <= 0x9f && cp1252[x-0x80] == 0 {
				c.bad = true
				return
			}
		}
	case csUTF8:
		for _, x := range b {
			if !c.utf8(x) {
				c.bad = true
				return
			}
		}
	}
}

// utf8 takes one byte of UTF-8 (RFC 3629): no overlong forms, no surrogates, nothing over U+10FFFF.
func (c *charsetCheck) utf8(x byte) bool {
	if c.need > 0 {
		if x < c.lo || x > c.hi {
			return false
		}
		c.need--
		c.lo, c.hi = 0x80, 0xbf
		return true
	}
	c.lo, c.hi = 0x80, 0xbf
	switch {
	case x < 0x80:
	case 0xc2 <= x && x <= 0xdf:
		c.need = 1
	case x == 0xe0:
		c.need, c.lo = 2, 0xa0
	case 0xe1 <= x && x <= 0xec, x == 0xee, x == 0xef:
		c.need = 2
	case x == 0xed:
		c.need, c.hi = 2, 0x9f
	case x == 0xf0:
		c.need, c.lo = 3, 0x90
	case 0xf1 <= x && x <= 0xf3:
		c.need = 3
	case x == 0xf4:
		c.need, c.hi = 3, 0x8f
	default:
		return false
	}
	return true
}

func (c *charsetCheck) close() {
	if c.need > 0 {
		c.bad = true
	}
}

// declaredCharset is a text part's charset as its Content-Type declares it; "" when there is none.
func declaredCharset(pt *Part) string {
	if pt.ContentType.Type != "text" || pt.ContentType.Defaulted {
		return ""
	}
	cs, _ := pt.ContentType.Param("charset")
	return cs
}

// stream feeds the bytes of rng to d through buf, stopping early when done says so.
func stream(r io.ReaderAt, rng Range, buf []byte, d *bodyDecoder, done func() bool) error {
	for off := rng.Start; off < rng.End && !done(); {
		n := int(min(int64(len(buf)), rng.End-off))
		got, err := r.ReadAt(buf[:n], off)
		if got > 0 {
			d.write(buf[:got], off)
			off += int64(got)
		}
		if err != nil && !(err == io.EOF && off == rng.End) {
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
	d.close(rng.End)
	return nil
}

// checkBodies decodes every leaf as a stream and records its defects: the transfer encoding, 8-bit bytes in a
// 7bit body, and bytes not valid in a text part's declared charset.
func (p *parser) checkBodies(r io.ReaderAt) error {
	buf, out := make([]byte, readBuffer), make([]byte, 0, outBuffer)
	part := 0
	bad := func(name string, off int64) { p.defects.add(name, part, off, "") }
	never := func() bool { return false }
	for i := range p.msg.Parts {
		pt := &p.msg.Parts[i]
		if pt.Kind != KindLeaf || pt.Body.Start == pt.Body.End {
			continue
		}
		part = i
		cs := newCharsetCheck(declaredCharset(pt))
		d := newBodyDecoder(pt.TransferEncoding, cs.write, bad, out)
		if err := stream(r, pt.Body, buf, d, never); err != nil {
			return err
		}
		if cs.close(); cs.bad {
			p.defects.add(DefectBadCharsetBytes, i, pt.Body.Start, "")
		}
	}
	return nil
}

// Body is a part's body decoded from its transfer encoding.
type Body struct {
	Data      []byte
	Truncated bool // the body decodes to more than max bytes; Data holds the first max
	Undecoded bool // a transfer encoding we do not know: Data is the body as it is in the file
}

// DecodeBody decodes the body of part pt of the message in r into at most max bytes. Defects are not reported
// here: Parse has recorded them.
func DecodeBody(r io.ReaderAt, pt Part, max int) (Body, error) {
	if max < 0 || max > MaxDecodeBytes {
		return Body{}, fmt.Errorf("mimeparse: max must be between 0 and %d", MaxDecodeBytes)
	}
	var b Body
	switch pt.TransferEncoding {
	case "", "7bit", "8bit", "binary", "base64", "quoted-printable":
	default:
		b.Undecoded = true
	}
	// no encoding makes a body longer, base64 makes it shorter by a quarter: one allocation of the right size
	size := pt.Body.End - pt.Body.Start
	if pt.TransferEncoding == "base64" {
		size = size/4*3 + 3
	}
	if size > int64(max) { // max is the parameter here, not the built-in
		size = int64(max)
	}
	b.Data = make([]byte, 0, size)
	out := func(chunk []byte) {
		room := max - len(b.Data)
		if len(chunk) > room {
			b.Data = append(b.Data, chunk[:room]...)
			b.Truncated = true
			return
		}
		b.Data = append(b.Data, chunk...)
	}
	d := newBodyDecoder(pt.TransferEncoding, out, func(string, int64) {}, make([]byte, 0, outBuffer))
	if err := stream(r, pt.Body, make([]byte, readBuffer), d, func() bool { return b.Truncated }); err != nil {
		return Body{}, err
	}
	return b, nil
}

// TextBody is a text part's body as UTF-8.
type TextBody struct {
	Text      string
	Charset   string // as declared, "us-ascii" when none is
	Truncated bool   // decoded or converted, the body was longer than max bytes
	Undecoded bool   // a transfer encoding or charset we do not convert; invalid UTF-8 is then U+FFFD
}

// DecodeText decodes a text part's body and converts it to UTF-8, into at most max bytes.
func DecodeText(r io.ReaderAt, pt Part, max int) (TextBody, error) {
	b, err := DecodeBody(r, pt, max)
	if err != nil {
		return TextBody{}, err
	}
	t := TextBody{Charset: "us-ascii", Truncated: b.Truncated, Undecoded: b.Undecoded}
	if cs, ok := pt.ContentType.Param("charset"); ok && cs != "" {
		t.Charset = cs
	}
	data := b.Data
	if cs := strings.ToLower(t.Charset); b.Truncated && (cs == "utf-8" || cs == "utf8") {
		// the cut at max may have split the last character: drop its first bytes rather than show U+FFFD
		for k := 1; k <= 3 && k <= len(data); k++ {
			if utf8.RuneStart(data[len(data)-k]) {
				if !utf8.FullRune(data[len(data)-k:]) {
					data = data[:len(data)-k]
				}
				break
			}
		}
	}
	s, known, _ := toUTF8(t.Charset, data)
	if !known {
		s, t.Undecoded = strings.ToValidUTF8(string(data), "�"), true
	}
	var wasCut bool
	if s, wasCut = cut(s, max); wasCut {
		t.Truncated = true
	}
	t.Text = s
	return t, nil
}

var errNotAMessage = errors.New("mimeparse: the part is neither the top level nor an attached message")
