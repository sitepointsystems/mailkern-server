// Package dkim signs and verifies DomainKeys Identified Mail signatures (RFC 6376) with rsa-sha256 and
// ed25519-sha256 (RFC 8463), on the standard library only (docs/MAILSERVER.md, section 5, "DKIM signing", and
// the authentication table of section 0).
//
// Signing (M2.2) uses relaxed/relaxed canonicalization and signs From, To, Cc, Subject, Date, Message-ID,
// MIME-Version, Content-Type and Reply-To when present, with From over-signed. Verification accepts relaxed and
// simple canonicalization, checks at most MaxSignatures signatures, counts rsa-sha1 as a failure (RFC 8301) and
// reports an l= tag, so the unsigned tail of a body is never taken as signed.
//
// Every input has a bound: the header section (MaxHeaderBytes, MaxHeaderFields), a signature's tags and its h=
// list, a key record, and the RSA key size. The message body is streamed and never held.
package dkim

import (
	"bytes"
	"hash"
	"strings"
)

// Canonicalization algorithms (RFC 6376, section 3.4).
const (
	Simple  = "simple"
	Relaxed = "relaxed"
)

func isWSP(c byte) bool { return c == ' ' || c == '\t' }

// relaxedHeader is a header field in relaxed canonical form (RFC 6376, 3.4.2): the name in lower case, the
// value unfolded, runs of white space made one space, white space around the colon and at the end removed.
func relaxedHeader(raw []byte) []byte {
	colon := bytes.IndexByte(raw, ':')
	if colon < 0 {
		return nil
	}
	name := strings.ToLower(strings.TrimRight(string(raw[:colon]), " \t"))
	var b strings.Builder
	b.Grow(len(raw))
	b.WriteString(name)
	b.WriteByte(':')
	wsp, started := false, false
	for _, c := range raw[colon+1:] {
		switch {
		case c == '\r' || c == '\n':
			// unfolding: the line break goes, the white space after it counts as white space
		case isWSP(c):
			wsp = true
		default:
			if wsp && started {
				b.WriteByte(' ')
			}
			wsp, started = false, true
			b.WriteByte(c)
		}
	}
	b.WriteString("\r\n")
	return []byte(b.String())
}

// canonHeader is a header field in the given canonical form, with its CRLF.
func canonHeader(raw []byte, c string) []byte {
	if c == Relaxed {
		return relaxedHeader(raw)
	}
	if bytes.HasSuffix(raw, crlf) {
		return raw
	}
	return append(append([]byte{}, raw...), crlf...)
}

var crlf = []byte("\r\n")

// bodyHasher canonicalizes a body as it is written (RFC 6376, 3.4.3 and 3.4.4) and hashes the result, at most
// limit bytes of it when limit is not negative (the l= tag). Lines end with CRLF; a bare LF also ends a line.
// It holds no line: only the count of empty lines not yet known to be inside the body and one pending space.
type bodyHasher struct {
	relaxed bool
	h       hash.Hash
	limit   int64 // -1: no l= tag
	n       int64 // canonical bytes produced
	empty   int64 // empty lines seen and not yet written
	started bool  // the current line has content
	wsp     bool  // relaxed: white space pending in the current line
	cr      bool  // a CR was the last byte
	out     []byte
}

func newBodyHasher(c string, h hash.Hash, limit int64) *bodyHasher {
	return &bodyHasher{relaxed: c == Relaxed, h: h, limit: limit, out: make([]byte, 0, 4096)}
}

func (b *bodyHasher) emit(p ...byte) {
	b.out = append(b.out, p...)
	if len(b.out) >= 4096 {
		b.flush()
	}
}

func (b *bodyHasher) flush() {
	p := b.out
	b.n += int64(len(p))
	if b.limit >= 0 {
		room := b.limit - (b.n - int64(len(p)))
		if room < int64(len(p)) {
			p = p[:max(room, 0)]
		}
	}
	b.h.Write(p)
	b.out = b.out[:0]
}

func (b *bodyHasher) content(c byte) {
	if !b.started {
		for ; b.empty > 0; b.empty-- {
			b.emit('\r', '\n')
		}
		b.started = true
	}
	if b.wsp {
		b.emit(' ')
		b.wsp = false
	}
	b.emit(c)
}

func (b *bodyHasher) endLine() {
	if b.started {
		b.emit('\r', '\n')
	} else {
		b.empty++
	}
	b.started, b.wsp = false, false
}

func (b *bodyHasher) Write(p []byte) (int, error) {
	for _, c := range p {
		if b.cr {
			b.cr = false
			if c == '\n' {
				b.endLine()
				continue
			}
			b.content('\r')
		}
		switch {
		case c == '\r':
			b.cr = true
		case c == '\n':
			b.endLine()
		case b.relaxed && isWSP(c):
			b.wsp = true
		default:
			b.content(c)
		}
	}
	return len(p), nil
}

// finish ends the body and returns the canonical length, before any l= limit.
func (b *bodyHasher) finish() int64 {
	if b.cr {
		b.cr = false
		b.content('\r')
	}
	if b.started {
		b.endLine() // a last line without CRLF gets one
	}
	if !b.relaxed && b.n+int64(len(b.out)) == 0 {
		b.emit('\r', '\n') // simple: an empty body is one CRLF
	}
	b.flush()
	return b.n
}
