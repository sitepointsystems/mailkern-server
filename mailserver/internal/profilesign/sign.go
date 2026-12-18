// Package profilesign signs an Apple configuration profile (a .mobileconfig) with the mail host's TLS
// certificate (work item #728), so an iPhone, iPad or Mac shows it as "Verified" when the certificate chains to a
// root the device trusts (a Let's Encrypt certificate does). The control plane builds the profile; mk-mail, which
// holds the certificate and its key, signs it on the internal port: the key never leaves mk-mail.
//
// The signature is a CMS SignedData (RFC 5652) in DER with the profile inside (attached content), the format Apple's
// devices read and `openssl smime -sign -outform der -nodetach` writes: SHA-256, the signed attributes content type,
// signing time and message digest (section 11), one signer named by issuer and serial number, and the chain in
// certificates. The key may be RSA (PKCS #1 v1.5, which is deterministic) or ECDSA (P-256, P-384). Standard library
// only: encoding/asn1 has no SET OF ordering of its own, so the DER is written here by hand, tag, length, value.
package profilesign

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sort"
	"time"
)

// MaxContent is the largest profile signed: a profile with three accounts is a few KiB.
const MaxContent = 256 << 10

var (
	oidData          = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 1}
	oidSignedData    = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	oidContentType   = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 3}
	oidMessageDigest = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 4}
	oidSigningTime   = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 5}
	oidSHA256        = asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 2, 1}
	oidRSA           = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}
	oidECDSASHA256   = asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}
)

// ErrNoCertificate is a certificate without a leaf or a key this package can sign with.
var ErrNoCertificate = errors.New("profilesign: no certificate with an RSA or ECDSA key")

// Sign signs content with the certificate's key and returns the CMS SignedData in DER. now is the signing time;
// random is the source for an ECDSA signature (nil: crypto/rand).
func Sign(content []byte, cert *tls.Certificate, now time.Time, random io.Reader) ([]byte, error) {
	if len(content) == 0 || len(content) > MaxContent {
		return nil, fmt.Errorf("profilesign: the content must be 1 to %d bytes", MaxContent)
	}
	if cert == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, ErrNoCertificate
	}
	leaf := cert.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, fmt.Errorf("profilesign: the certificate: %w", err)
		}
	}
	signer, ok := cert.PrivateKey.(crypto.Signer)
	if !ok {
		return nil, ErrNoCertificate
	}
	var sigAlg []byte
	switch signer.Public().(type) {
	case *rsa.PublicKey:
		sigAlg = algorithm(oidRSA, true)
	case *ecdsa.PublicKey:
		sigAlg = algorithm(oidECDSASHA256, false)
	default:
		return nil, ErrNoCertificate
	}
	if random == nil {
		random = rand.Reader
	}
	digest := sha256.Sum256(content)
	attrs := setOf(
		seq(oid(oidContentType), set(oid(oidData))),
		seq(oid(oidSigningTime), set(signingTime(now))),
		seq(oid(oidMessageDigest), set(octets(digest[:]))),
	)
	// The signature covers the attributes as a SET (tag 0x31); in the SignerInfo they are [0] IMPLICIT (0xA0).
	attrsDigest := sha256.Sum256(attrs)
	signature, err := signer.Sign(random, attrsDigest[:], crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("profilesign: signing: %w", err)
	}
	serial, err := asn1.Marshal(leaf.SerialNumber)
	if err != nil {
		return nil, err
	}
	signerInfo := seq(
		integer(1),
		seq(leaf.RawIssuer, serial),
		algorithm(oidSHA256, false),
		retag(attrs, 0xA0),
		sigAlg,
		octets(signature),
	)
	signedData := seq(
		integer(1),
		set(algorithm(oidSHA256, false)),
		seq(oid(oidData), explicit(0, octets(content))),
		tlv(0xA0, bytes.Join(cert.Certificate, nil)), // certificates [0] IMPLICIT, in the order of the chain (leaf first)
		set(signerInfo),
	)
	return seq(oid(oidSignedData), explicit(0, signedData)), nil
}

// signingTime is UTCTime until 2049, GeneralizedTime after (RFC 5652 section 11.3).
func signingTime(t time.Time) []byte {
	t = t.UTC()
	if t.Year() >= 1950 && t.Year() < 2050 {
		return tlv(0x17, []byte(t.Format("060102150405Z")))
	}
	return tlv(0x18, []byte(t.Format("20060102150405Z")))
}

// algorithm is an AlgorithmIdentifier, with NULL parameters for RSA (RFC 3370) and none for SHA-256 and ECDSA.
func algorithm(id asn1.ObjectIdentifier, null bool) []byte {
	if null {
		return seq(oid(id), []byte{0x05, 0x00})
	}
	return seq(oid(id))
}

func oid(id asn1.ObjectIdentifier) []byte {
	b, err := asn1.Marshal(id)
	if err != nil {
		panic(err) // the OIDs above are constants
	}
	return b
}

func integer(n int64) []byte {
	b, err := asn1.Marshal(big.NewInt(n))
	if err != nil {
		panic(err)
	}
	return b
}

func octets(b []byte) []byte { return tlv(0x04, b) }

func seq(parts ...[]byte) []byte { return tlv(0x30, bytes.Join(parts, nil)) }

func set(parts ...[]byte) []byte { return tlv(0x31, bytes.Join(parts, nil)) }

func explicit(n int, b []byte) []byte { return tlv(0xA0|byte(n), b) }

// retag is a DER element with another tag of the same length form (an IMPLICIT tag on a SET).
func retag(der []byte, tag byte) []byte { return append([]byte{tag}, der[1:]...) }

// setOf is a DER SET OF: its elements sorted by their encodings (X.690 11.6).
func setOf(parts ...[]byte) []byte {
	sorted := append([][]byte(nil), parts...)
	sort.Slice(sorted, func(i, j int) bool { return bytes.Compare(sorted[i], sorted[j]) < 0 })
	return set(sorted...)
}

// tlv is one DER element: the tag, the definite length in its shortest form, the value.
func tlv(tag byte, value []byte) []byte {
	n := len(value)
	var length []byte
	switch {
	case n < 0x80:
		length = []byte{byte(n)}
	default:
		var be []byte
		for v := n; v > 0; v >>= 8 {
			be = append([]byte{byte(v)}, be...)
		}
		length = append([]byte{0x80 | byte(len(be))}, be...)
	}
	out := make([]byte, 0, 1+len(length)+n)
	out = append(out, tag)
	out = append(out, length...)
	return append(out, value...)
}
