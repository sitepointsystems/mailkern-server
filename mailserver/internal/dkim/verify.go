package dkim

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// Results, as RFC 8601 names them.
const (
	Pass      = "pass"
	Fail      = "fail"
	PermError = "permerror"
	TempError = "temperror"
	None      = "none"
)

// Result is the outcome of one signature.
type Result struct {
	Status    string
	Reason    string // why it is not pass; never holds key material
	Domain    string // d=
	Selector  string // s=
	Algorithm string // a=
	// BodyLength is the l= tag, or -1 without one. With l=, only that much of the body is signed: whatever
	// follows is not covered, and a reader must not take it as signed.
	BodyLength int64
}

// TempLookupError marks a DNS failure that may pass: the result is temperror, not permerror.
type TempLookupError struct{ Err error }

func (e *TempLookupError) Error() string { return "dkim: key lookup failed: " + e.Err.Error() }
func (e *TempLookupError) Unwrap() error { return e.Err }

// Lookup returns the TXT strings at name (each record's strings already joined). No record is no error and
// an empty answer. A failure that may pass is a *TempLookupError.
type Lookup func(ctx context.Context, name string) ([]string, error)

type sigState struct {
	res      Result
	field    field
	tags     map[string]string
	bodyHash []byte
	sig      []byte
	hc, bc   string
	signed   []string
	body     *bodyHasher
	bh       []byte // computed
}

// Verify checks the first MaxSignatures DKIM-Signature fields of a message read from msg. Without any it
// returns no results. now decides the x= expiry.
func Verify(ctx context.Context, msg io.Reader, lookup Lookup, now time.Time) ([]Result, error) {
	br := bufio.NewReaderSize(msg, 32<<10)
	fields, err := readHeader(br)
	if err != nil {
		return nil, err
	}
	var sigs []*sigState
	for i := range fields {
		if !strings.EqualFold(fields[i].name, signatureField) {
			continue
		}
		if len(sigs) == MaxSignatures {
			break
		}
		sigs = append(sigs, prepare(fields[i], now))
	}
	if len(sigs) == 0 {
		return nil, nil
	}
	// One pass over the body for every signature still in play.
	var writers []io.Writer
	for _, s := range sigs {
		if s.res.Status != "" {
			continue
		}
		limit := int64(-1)
		if s.res.BodyLength >= 0 {
			limit = s.res.BodyLength
		}
		h := sha256.New()
		s.body = newBodyHasher(s.bc, h, limit)
		writers = append(writers, &hashWriter{s: s, h: h})
	}
	if len(writers) > 0 {
		if _, err := io.Copy(io.MultiWriter(writers...), br); err != nil {
			return nil, err
		}
	} else if _, err := io.Copy(io.Discard, br); err != nil {
		return nil, err
	}
	for _, w := range writers {
		hw := w.(*hashWriter)
		n := hw.s.body.finish()
		if hw.s.res.BodyLength > n {
			hw.s.res.Status, hw.s.res.Reason = PermError, "l= is longer than the body"
			continue
		}
		hw.s.bh = hw.h.Sum(nil)
	}

	results := make([]Result, 0, len(sigs))
	for _, s := range sigs {
		if s.res.Status == "" {
			check(ctx, s, fields, lookup)
		}
		results = append(results, s.res)
	}
	return results, nil
}

type hashWriter struct {
	s *sigState
	h interface{ Sum([]byte) []byte }
}

func (w *hashWriter) Write(p []byte) (int, error) { return w.s.body.Write(p) }

// prepare parses a signature's tags; a signature it cannot use gets its result here.
func prepare(f field, now time.Time) *sigState {
	s := &sigState{field: f, res: Result{BodyLength: -1}}
	fail := func(status, reason string) *sigState {
		s.res.Status, s.res.Reason = status, reason
		return s
	}
	colon := bytes.IndexByte(f.raw, ':')
	tags, err := parseTags(string(f.raw[colon+1:]))
	if err != nil {
		return fail(PermError, "the signature's tag list is malformed")
	}
	m := tagMap(tags)
	s.tags = m
	s.res.Domain, s.res.Selector, s.res.Algorithm = strings.ToLower(m["d"]), strings.ToLower(m["s"]), strings.ToLower(m["a"])
	for _, req := range []string{"v", "a", "b", "bh", "d", "h", "s"} {
		if _, ok := m[req]; !ok {
			return fail(PermError, "the signature has no "+req+"= tag")
		}
	}
	if m["v"] != "1" {
		return fail(PermError, "the signature's version is not 1")
	}
	switch s.res.Algorithm {
	case RSASHA256, Ed25519SHA256:
	case "rsa-sha1":
		return fail(Fail, "rsa-sha1 is not accepted (RFC 8301)")
	default:
		return fail(PermError, "unknown algorithm "+s.res.Algorithm)
	}
	s.hc, s.bc = Simple, Simple
	if c, ok := m["c"]; ok {
		hc, bc, two := strings.Cut(strings.ToLower(c), "/")
		if !two {
			bc = Simple
		}
		if hc != Simple && hc != Relaxed || bc != Simple && bc != Relaxed {
			return fail(PermError, "unknown canonicalization "+c)
		}
		s.hc, s.bc = hc, bc
	}
	if !validDomain(s.res.Domain, maxDomain) || !validDomain(s.res.Selector, maxSelector*4) {
		return fail(PermError, "the signature's d= or s= is not a domain name")
	}
	if i, ok := m["i"]; ok {
		at := strings.LastIndexByte(i, '@')
		id := strings.ToLower(i[at+1:])
		if at < 0 || id != s.res.Domain && !strings.HasSuffix(id, "."+s.res.Domain) {
			return fail(PermError, "i= is not in the d= domain")
		}
	}
	for _, n := range strings.Split(stripFWS(m["h"]), ":") {
		if n == "" {
			return fail(PermError, "h= has an empty name")
		}
		s.signed = append(s.signed, n)
	}
	if len(s.signed) > maxSignedFields {
		return fail(PermError, "h= names more than 64 fields")
	}
	if !listHas(stripFWS(m["h"]), "from") {
		return fail(PermError, "h= does not sign From")
	}
	if l, ok := m["l"]; ok {
		n, err := strconv.ParseInt(stripFWS(l), 10, 64)
		if err != nil || n < 0 || len(stripFWS(l)) > 76 {
			return fail(PermError, "l= is not a number")
		}
		s.res.BodyLength = n
	}
	if x, ok := m["x"]; ok {
		exp, err := strconv.ParseInt(stripFWS(x), 10, 64)
		if err != nil {
			return fail(PermError, "x= is not a number")
		}
		if t, ok := m["t"]; ok {
			if ts, err := strconv.ParseInt(stripFWS(t), 10, 64); err == nil && exp < ts {
				return fail(PermError, "x= is before t=")
			}
		}
		if now.Unix() > exp {
			return fail(Fail, "the signature has expired")
		}
	}
	if s.bodyHash, err = base64.StdEncoding.DecodeString(stripFWS(m["bh"])); err != nil || len(s.bodyHash) != sha256.Size {
		return fail(PermError, "bh= is not a SHA-256 hash in base64")
	}
	if s.sig, err = base64.StdEncoding.DecodeString(stripFWS(m["b"])); err != nil || len(s.sig) == 0 {
		return fail(PermError, "b= is not base64")
	}
	return s
}

// check compares the body hash, finds the key and checks the signature over the signed fields.
func check(ctx context.Context, s *sigState, fields []field, lookup Lookup) {
	fail := func(status, reason string) { s.res.Status, s.res.Reason = status, reason }
	if !bytes.Equal(s.bh, s.bodyHash) {
		fail(Fail, "the body hash does not match")
		return
	}
	h := sha256.New()
	used := make([]bool, len(fields))
	for _, name := range s.signed {
		// the last unused instance of the name, from the bottom (RFC 6376, 5.4.2)
		for i := len(fields) - 1; i >= 0; i-- {
			if !used[i] && strings.EqualFold(fields[i].name, name) {
				used[i] = true
				h.Write(canonHeader(fields[i].raw, s.hc))
				break
			}
		}
	}
	self := canonHeader(withoutB(s.field.raw), s.hc)
	h.Write(bytes.TrimSuffix(self, crlf))
	digest := h.Sum(nil)

	if lookup == nil {
		fail(TempError, "no key lookup")
		return
	}
	txts, err := lookup(ctx, s.res.Selector+"._domainkey."+s.res.Domain)
	var temp *TempLookupError
	switch {
	case errors.As(err, &temp):
		fail(TempError, "the key could not be looked up")
		return
	case err != nil || len(txts) == 0:
		fail(PermError, "no key record")
		return
	case len(txts) > 1:
		fail(PermError, "more than one key record")
		return
	}
	rec, err := parseKeyRecord(txts[0])
	if err != nil {
		fail(PermError, err.Error())
		return
	}
	if i, ok := s.tags["i"]; ok && rec.strict && !strings.EqualFold(i[strings.LastIndexByte(i, '@')+1:], s.res.Domain) {
		fail(PermError, "the key requires i= to be d= exactly")
		return
	}
	switch s.res.Algorithm {
	case RSASHA256:
		pub, ok := rec.key.(*rsa.PublicKey)
		if !ok {
			fail(PermError, "the key is not RSA")
			return
		}
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest, s.sig) != nil {
			fail(Fail, "the signature does not verify")
			return
		}
	case Ed25519SHA256:
		pub, ok := rec.key.(ed25519.PublicKey)
		if !ok {
			fail(PermError, "the key is not Ed25519")
			return
		}
		if !ed25519.Verify(pub, digest, s.sig) {
			fail(Fail, "the signature does not verify")
			return
		}
	}
	s.res.Status = Pass
}

// withoutB is the signature field with the value of its b= tag removed and everything else as it was.
func withoutB(raw []byte) []byte {
	colon := bytes.IndexByte(raw, ':')
	value := string(raw[colon+1:])
	tags, err := parseTags(value)
	if err != nil {
		return raw
	}
	for _, t := range tags {
		if t.name == "b" {
			// the value and the white space before it go; the white space after it, and what follows, stay
			out := append([]byte{}, raw[:colon+1+t.start]...)
			rest := value[t.start:t.end]
			trail := len(rest) - len(strings.TrimRight(rest, " \t\r\n"))
			return append(out, value[t.end-trail:]...)
		}
	}
	return raw
}
