package profilesign

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"time"
)

// Signed is what Verify found in a valid signature.
type Signed struct {
	Content     []byte
	Signer      *x509.Certificate
	Chain       []*x509.Certificate // as carried, the signer first
	SigningTime time.Time
}

// ErrSignature is a SignedData that is not one Sign writes, or whose signature does not hold.
var ErrSignature = errors.New("profilesign: not a valid signature")

// Verify checks a SignedData as Sign writes it: one signer, SHA-256, the content inside, the signed attributes
// with the content type data and the content's digest, and a signature by the key of the certificate the signer
// names. It does not decide whether the certificate is trusted: that is the device's (and x509.Verify's) job.
func Verify(der []byte) (Signed, error) {
	var ci asn1.RawValue
	if rest, err := asn1.Unmarshal(der, &ci); err != nil || len(rest) != 0 || ci.Tag != asn1.TagSequence {
		return Signed{}, ErrSignature
	}
	var ctype asn1.ObjectIdentifier
	rest, err := asn1.Unmarshal(ci.Bytes, &ctype)
	if err != nil || !ctype.Equal(oidSignedData) {
		return Signed{}, ErrSignature
	}
	var wrapped asn1.RawValue
	if rest, err = asn1.Unmarshal(rest, &wrapped); err != nil || len(rest) != 0 || wrapped.Class != asn1.ClassContextSpecific || wrapped.Tag != 0 {
		return Signed{}, ErrSignature
	}
	var sd asn1.RawValue
	if rest, err = asn1.Unmarshal(wrapped.Bytes, &sd); err != nil || len(rest) != 0 || sd.Tag != asn1.TagSequence {
		return Signed{}, ErrSignature
	}
	parts, err := elements(sd.Bytes)
	if err != nil || len(parts) != 5 {
		return Signed{}, ErrSignature
	}
	// parts: version, digestAlgorithms, encapContentInfo, certificates [0], signerInfos
	content, err := encapsulated(parts[2])
	if err != nil {
		return Signed{}, err
	}
	if parts[3].Class != asn1.ClassContextSpecific || parts[3].Tag != 0 {
		return Signed{}, ErrSignature
	}
	certs, err := x509.ParseCertificates(parts[3].Bytes)
	if err != nil || len(certs) == 0 {
		return Signed{}, ErrSignature
	}
	signers, err := elements(parts[4].Bytes)
	if err != nil || len(signers) != 1 {
		return Signed{}, ErrSignature
	}
	si, err := elements(signers[0].Bytes)
	if err != nil || len(si) != 6 {
		return Signed{}, ErrSignature
	}
	// si: version, sid, digestAlgorithm, signedAttrs [0], signatureAlgorithm, signature
	sid, err := elements(si[1].Bytes)
	if err != nil || len(sid) != 2 {
		return Signed{}, ErrSignature
	}
	var signer *x509.Certificate
	for _, c := range certs {
		serial, _ := asn1.Marshal(c.SerialNumber)
		if bytes.Equal(c.RawIssuer, sid[0].FullBytes) && bytes.Equal(serial, sid[1].FullBytes) {
			signer = c
		}
	}
	if signer == nil || !bytes.Equal(si[2].FullBytes, algorithm(oidSHA256, false)) {
		return Signed{}, ErrSignature
	}
	if si[3].Class != asn1.ClassContextSpecific || si[3].Tag != 0 {
		return Signed{}, ErrSignature
	}
	attrs, err := elements(si[3].Bytes)
	if err != nil {
		return Signed{}, ErrSignature
	}
	var digestOK, typeOK bool
	var at time.Time
	want := sha256.Sum256(content)
	for _, a := range attrs {
		var id asn1.ObjectIdentifier
		rest, err := asn1.Unmarshal(a.Bytes, &id)
		if err != nil {
			return Signed{}, ErrSignature
		}
		var values asn1.RawValue
		if _, err := asn1.Unmarshal(rest, &values); err != nil {
			return Signed{}, ErrSignature
		}
		switch {
		case id.Equal(oidMessageDigest):
			var got []byte
			if _, err := asn1.Unmarshal(values.Bytes, &got); err == nil && bytes.Equal(got, want[:]) {
				digestOK = true
			}
		case id.Equal(oidContentType):
			var got asn1.ObjectIdentifier
			if _, err := asn1.Unmarshal(values.Bytes, &got); err == nil && got.Equal(oidData) {
				typeOK = true
			}
		case id.Equal(oidSigningTime):
			_, _ = asn1.Unmarshal(values.Bytes, &at)
		}
	}
	if !digestOK || !typeOK {
		return Signed{}, ErrSignature
	}
	var signature []byte
	if _, err := asn1.Unmarshal(si[5].FullBytes, &signature); err != nil {
		return Signed{}, ErrSignature
	}
	signedAttrs := retag(si[3].FullBytes, 0x31)
	digest := sha256.Sum256(signedAttrs)
	switch pub := signer.PublicKey.(type) {
	case *rsa.PublicKey:
		if !bytes.Equal(si[4].FullBytes, algorithm(oidRSA, true)) || rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], signature) != nil {
			return Signed{}, ErrSignature
		}
	case *ecdsa.PublicKey:
		if !bytes.Equal(si[4].FullBytes, algorithm(oidECDSASHA256, false)) || !ecdsa.VerifyASN1(pub, digest[:], signature) {
			return Signed{}, ErrSignature
		}
	default:
		return Signed{}, ErrSignature
	}
	return Signed{Content: content, Signer: signer, Chain: certs, SigningTime: at}, nil
}

// encapsulated is the content of an EncapsulatedContentInfo of type data.
func encapsulated(v asn1.RawValue) ([]byte, error) {
	var id asn1.ObjectIdentifier
	rest, err := asn1.Unmarshal(v.Bytes, &id)
	if err != nil || !id.Equal(oidData) {
		return nil, ErrSignature
	}
	var wrapped asn1.RawValue
	if rest, err = asn1.Unmarshal(rest, &wrapped); err != nil || len(rest) != 0 || wrapped.Class != asn1.ClassContextSpecific || wrapped.Tag != 0 {
		return nil, fmt.Errorf("%w: no content inside", ErrSignature)
	}
	var content []byte
	if _, err := asn1.Unmarshal(wrapped.Bytes, &content); err != nil {
		return nil, ErrSignature
	}
	return content, nil
}

// elements splits the inside of a SEQUENCE or SET into its elements.
func elements(b []byte) ([]asn1.RawValue, error) {
	var out []asn1.RawValue
	for len(b) > 0 {
		var v asn1.RawValue
		rest, err := asn1.Unmarshal(b, &v)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		b = rest
	}
	return out, nil
}
