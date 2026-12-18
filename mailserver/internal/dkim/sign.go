package dkim

import (
	"bufio"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// SignedHeaders are the fields signed when present (docs/MAILSERVER.md, section 5). From is signed once more
// than it appears, so nobody can add a second From the signature would not cover.
var SignedHeaders = []string{"from", "to", "cc", "subject", "date", "message-id", "mime-version", "content-type", "reply-to"}

const (
	maxKeys        = 4
	maxSelector    = 63
	maxDomain      = 253
	signatureField = "DKIM-Signature"
)

// Key is a signing key: the domain it signs for (d=), its selector (s=) and the private key.
type Key struct {
	Domain   string
	Selector string
	Private  crypto.Signer
}

// Signer adds one DKIM-Signature per key, each independent of the others (RFC 8463 recommends RSA and Ed25519
// together, so a receiver that knows only RSA still verifies one).
type Signer struct {
	keys []signKey
	now  func() time.Time
}

type signKey struct {
	Key
	alg string
}

// NewSigner checks the keys: 1 to 4, each RSA of at least 2048 bits or Ed25519, with a domain and selector
// that are DNS labels.
func NewSigner(keys []Key) (*Signer, error) {
	if len(keys) == 0 || len(keys) > maxKeys {
		return nil, errors.New("dkim: give 1 to 4 keys")
	}
	s := &Signer{now: time.Now}
	for _, k := range keys {
		if !validDomain(k.Domain, maxDomain) || !validDomain(k.Selector, maxSelector*4) || k.Private == nil {
			return nil, errors.New("dkim: a key needs a domain, a selector and a private key")
		}
		alg, err := AlgorithmOf(k.Private)
		if err != nil {
			return nil, err
		}
		s.keys = append(s.keys, signKey{Key{strings.ToLower(k.Domain), strings.ToLower(k.Selector), k.Private}, alg})
	}
	return s, nil
}

// validDomain: dot-separated labels of letters, digits and '-', not starting or ending with '-'.
func validDomain(d string, maxLen int) bool {
	if d == "" || len(d) > maxLen {
		return false
	}
	for _, label := range strings.Split(d, ".") {
		if label == "" || len(label) > maxSelector || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			if c := label[i]; !isAlpha(c) && !(c >= '0' && c <= '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

// Sign reads a message (header section, blank line, body) and returns the DKIM-Signature fields to put in
// front of it, each ending with CRLF. The message itself is not changed or held: the body is hashed as it is
// read.
func (s *Signer) Sign(msg io.Reader) ([]byte, error) {
	br := bufio.NewReaderSize(msg, 32<<10)
	fields, err := readHeader(br)
	if err != nil {
		return nil, err
	}
	bh := sha256.New()
	body := newBodyHasher(Relaxed, bh, -1)
	if _, err := io.Copy(body, br); err != nil {
		return nil, err
	}
	body.finish()
	bodyHash := base64.StdEncoding.EncodeToString(bh.Sum(nil))

	// The fields to sign, bottom-up for repeated names, and their names for h=.
	var names []string
	var signed [][]byte
	for _, name := range SignedHeaders {
		var found [][]byte
		for _, f := range fields {
			if strings.EqualFold(f.name, name) {
				found = append(found, f.raw)
			}
		}
		for i := len(found) - 1; i >= 0; i-- {
			names = append(names, name)
			signed = append(signed, relaxedHeader(found[i]))
		}
		if name == "from" {
			names = append(names, "from") // over-signed: matches no field, so none can be added
		}
	}

	var out strings.Builder
	t := strconv.FormatInt(s.now().Unix(), 10)
	for _, k := range s.keys {
		value := "v=1; a=" + k.alg + "; c=relaxed/relaxed; d=" + k.Domain + "; s=" + k.Selector + "; t=" + t +
			"; h=" + strings.Join(names, ":") + "; bh=" + bodyHash + "; b="
		h := sha256.New()
		for _, f := range signed {
			h.Write(f)
		}
		self := relaxedHeader([]byte(signatureField + ": " + value))
		h.Write(self[:len(self)-2]) // the signature field itself goes in without its CRLF
		digest := h.Sum(nil)
		var sig []byte
		if k.alg == Ed25519SHA256 {
			sig, err = k.Private.Sign(rand.Reader, digest, crypto.Hash(0)) // Ed25519 signs the SHA-256 hash (RFC 8463, 3)
		} else {
			sig, err = k.Private.Sign(rand.Reader, digest, crypto.SHA256)
		}
		if err != nil {
			return nil, err
		}
		out.WriteString(fold(signatureField+": "+value, base64.StdEncoding.EncodeToString(sig)))
	}
	return []byte(out.String()), nil
}

// fold writes the field with each tag on its own line and b= in lines of 64 characters. Relaxed
// canonicalization turns the line breaks back into the single spaces that were signed, and b='s white space
// is removed by the verifier.
func fold(field, b string) string {
	var w strings.Builder
	w.WriteString(strings.ReplaceAll(field, "; ", ";\r\n\t"))
	for len(b) > 64 {
		w.WriteString(b[:64] + "\r\n\t")
		b = b[64:]
	}
	w.WriteString(b + "\r\n")
	return w.String()
}
